package bites

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
)

// Header is the response headers a wrapper carries (ADR 0013). The framework adds Date,
// Content-Length and Connection itself, and ignores those names (and Transfer-Encoding) if a
// handler sets them, because two of them would make the response unparseable. A Content-Type
// set here replaces the JSON one.
//
// The zero Header is empty and ready: Set and Add make the map on first use, so
//
//	out := bites.OK[Doc]{Body: d}
//	out.Header.Set("Cache-Control", "no-store")
//
// works, and a wrapper that sets no header allocates nothing for it. A map literal
// (bites.Header{"Cache-Control": {"no-store"}}) is the same value. The type shares its name with
// the header fields of an Input on purpose: both are the header fields of a message, name to
// values, one read from the request and one written in the answer.
type Header map[string][]string

// Set replaces name's values with one, making the map when h is nil.
func (h *Header) Set(name, value string) {
	if *h == nil {
		*h = Header{}
	}
	(*h)[name] = []string{value}
}

// Add appends a value to name, making the map when h is nil.
func (h *Header) Add(name, value string) {
	if *h == nil {
		*h = Header{}
	}
	(*h)[name] = append((*h)[name], value)
}

// SameSite is a cookie's SameSite attribute. The zero value is Lax (ADR 0043).
type SameSite uint8

const (
	// Lax is the default.
	Lax SameSite = iota
	// Strict withholds the cookie from every cross-site request.
	Strict
	// NoSameSite sends the cookie cross-site; browsers require Secure with it.
	NoSameSite
)

// SetCookie is a cookie a response sets, one Set-Cookie header, with the safe defaults of ADR
// 0043: HttpOnly, Secure, SameSite=Lax and Path=/. It is named for the header it becomes, so it is
// not taken for the cookie fields of an Input, which read the name=value pairs a request sends.
// Loosening any of the defaults is written out, so a cookie that browser scripts can read says so
// in the code that sets it. Browsers treat localhost as a secure
// context, so Secure does not get in the way of development over plain HTTP.
type SetCookie struct {
	// Name is the cookie name, which must be a valid token; otherwise the answer is a 500.
	Name string
	// Value is the cookie value; one with a character a cookie cannot carry is a 500.
	Value string
	// Path defaults to "/".
	Path string
	// Domain is the Domain attribute, left out when empty.
	Domain string
	// MaxAge is how long the browser keeps it; zero makes a session cookie and a negative value
	// deletes the cookie now.
	MaxAge time.Duration
	// Expires is the Expires attribute, left out when zero.
	Expires time.Time
	// SameSite defaults to Lax.
	SameSite SameSite
	// NotSecure drops the Secure attribute.
	NotSecure bool
	// NotHttpOnly drops HttpOnly, letting scripts in the page read the cookie.
	NotHttpOnly bool
}

// appendSetCookie renders c as a Set-Cookie value, or says why it cannot be one. A bad name or
// value is the handler's mistake and becomes a 500, never a header that splits the response.
func appendSetCookie(b []byte, c *SetCookie) ([]byte, error) {
	if !validCookieName(c.Name) {
		return b, refusalf("the cookie name %q is not a valid token", c.Name)
	}
	if !validCookieValue(c.Value) {
		return b, refusalf("the value of cookie %s has a character a cookie cannot carry", c.Name)
	}
	if c.SameSite == NoSameSite && c.NotSecure {
		return b, refusalf("cookie %s is SameSite=None and not Secure, which browsers reject", c.Name)
	}
	b = append(b, c.Name...)
	b = append(b, '=')
	b = append(b, c.Value...)
	path := c.Path
	if path == "" {
		path = "/"
	}
	if badCookieAttr(path) || badCookieAttr(c.Domain) {
		return b, refusalf("cookie %s has a Path or Domain with a character a cookie attribute cannot carry", c.Name)
	}
	b = append(b, "; Path="...)
	b = append(b, path...)
	if c.Domain != "" {
		b = append(b, "; Domain="...)
		b = append(b, c.Domain...)
	}
	if !c.Expires.IsZero() {
		b = append(b, "; Expires="...)
		b = append(b, c.Expires.UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")...)
	}
	switch {
	case c.MaxAge < 0:
		b = append(b, "; Max-Age=0"...)
	case c.MaxAge > 0:
		b = append(b, "; Max-Age="...)
		secs := max(int64(c.MaxAge/time.Second), 1)
		b = strconv.AppendInt(b, secs, 10)
	}
	if !c.NotHttpOnly {
		b = append(b, "; HttpOnly"...)
	}
	if !c.NotSecure {
		b = append(b, "; Secure"...)
	}
	switch c.SameSite {
	case Strict:
		b = append(b, "; SameSite=Strict"...)
	case NoSameSite:
		b = append(b, "; SameSite=None"...)
	default:
		b = append(b, "; SameSite=Lax"...)
	}
	return b, nil
}

func validCookieName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isTokenByte(s[i]) {
			return false
		}
	}
	return true
}

func isTokenByte(c byte) bool {
	if c <= ' ' || c >= 0x7f {
		return false
	}
	return !strings.ContainsRune("()<>@,;:\\\"/[]?={}", rune(c))
}

// validCookieValue allows the cookie-octet range of RFC 6265: no control characters, space,
// double quote, comma, semicolon or backslash.
func validCookieValue(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c >= 0x7f || c == '"' || c == ',' || c == ';' || c == '\\' {
			return false
		}
	}
	return true
}

// The status wrappers (ADR 0013). A handler that returns a plain value answers 200 with it as
// JSON; any other success status, and any response header or cookie, is one of these types.
// Each has Header and Cookies; the registration reads the type, never calls a method on it, so
// the status is known before the first request.

// OK is a 200 with a JSON body and, if given, its ETag, headers and cookies.
//
// A non-zero ETag is sent in the ETag header, and a GET or HEAD whose If-None-Match names it is
// answered 304 with no body, so a client that already has the record does not read it again
// (ADR 0089): when the tag is a version (ETagOf) the 304 is answered before the body is encoded,
// and when it is ETagOfBody after.
type OK[T any] struct {
	// Body is the value written as JSON.
	Body T
	// ETag is the validator of Body, sent in the ETag header; the zero ETag sends none. Make one
	// with ETagOf, WeakETagOf or ETagOfBody.
	ETag ETag
	// Header holds the response headers to send. An ETag here is a logged 500: the ETag field is
	// the one place for it.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
}

// NewOK is an OK of body: the answer of a 200 whose ETag, Header and Cookies are left unset. Set
// them on the value it returns, or write the OK[T] literal. The type argument is inferred from
// body.
//
//	return bites.NewOK(doc), nil
func NewOK[T any](body T) OK[T] { return OK[T]{Body: body} }

// Created is a 201 with a JSON body and, when there is one, the Location of what was made. A
// record that a GET route shows has a Location, built with Route.URL from the typed Route of the
// record, so it cannot drift from the pattern. A record with no route of its own has none, and the
// 201 is sent without the header (ADR 0013).
//
// Return the error before building the Location: Route.URL panics on a value it cannot write, as
// an empty string ID, which is what a failed insert leaves.
//
//	n, err := h.store.Insert(ctx, note)
//	if err != nil {
//		return bites.Created[Note]{}, err
//	}
//	return bites.NewCreated(n, h.show.URL(NoteID{ID: n.ID})), nil
//
// A PUT that creates the record at its own URL gives that URL. ETag, when not zero, is sent in the
// ETag header, never with a 304, since a 201 is the answer to a write.
type Created[T any] struct {
	// Body is the value written as JSON.
	Body T
	// Location is the URL sent in the Location header; empty sends none.
	Location string
	// ETag is the validator of Body, sent in the ETag header; the zero ETag sends none.
	ETag ETag
	// Header holds the response headers to send. An ETag here is a logged 500: the ETag field is
	// the one place for it.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
}

// NewCreated is a Created of body whose Location header is location; "" sends no header. ETag,
// Header and Cookies are left unset: set them on the value it returns, or write the Created[T]
// literal. The type argument is inferred from body. location is evaluated before the handler
// returns, so return an error first when building it needs a record the error did not make.
//
//	return bites.NewCreated(n, h.show.URL(NoteID{ID: n.ID})), nil
func NewCreated[T any](body T, location string) Created[T] {
	return Created[T]{Body: body, Location: location}
}

// Accepted is a 202 with a JSON body: the work was taken and is not done. Location, when not
// empty, is sent in the Location header and says where the client asks how the work is going;
// ETag, when not zero, is sent in the ETag header.
type Accepted[T any] struct {
	// Body is the value written as JSON.
	Body T
	// Location is the URL of the work's status, sent in the Location header; empty sends none.
	Location string
	// ETag is the validator of Body, sent in the ETag header; the zero ETag sends none.
	ETag ETag
	// Header holds the response headers to send. An ETag here is a logged 500: the ETag field is
	// the one place for it.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
}

// NewAccepted is an Accepted of body with no Location, ETag, Header or Cookies: set them on the
// value it returns, or write the Accepted[T] literal. The type argument is inferred from body.
//
//	return bites.NewAccepted(job), nil
func NewAccepted[T any](body T) Accepted[T] { return Accepted[T]{Body: body} }

// NoContent is a 204 with no body.
type NoContent struct {
	// Header holds the response headers to send.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
}

// NotModified is a 304 with no body. Put the validators (ETag) the client should keep in Header.
type NotModified struct {
	// Header holds the response headers to send, such as the validators (ETag).
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
}

// The redirects are three types, one per status, so the status is the type and the API document
// states it at Registration (ADR 0013). Each needs a Location; an empty one is a logged 500. 301
// and 302 are not offered: a client may turn the POST they answer into a GET, which 303, 307 and
// 308 each say plainly.

// Redirect is a 307 Temporary Redirect to Location: the client asks there this time, with the
// same method and body.
type Redirect struct {
	// Location is the URL the client is sent to; empty is a logged 500.
	Location string
	// Header holds the response headers to send.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
}

// RedirectPermanent is a 308 Permanent Redirect to Location: the resource has moved, the client
// asks there from now on, with the same method and body.
type RedirectPermanent struct {
	// Location is the URL the client is sent to; empty is a logged 500.
	Location string
	// Header holds the response headers to send.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
}

// SeeOther is a 303 See Other to Location: the client fetches it with a GET, the answer to a
// POST that sends a browser to the page of what it made.
type SeeOther struct {
	// Location is the URL the client is sent to; empty is a logged 500.
	Location string
	// Header holds the response headers to send.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
}

// Text is a 200 with a plain text body, Content-Type text/plain; charset=utf-8 (ADR 0043). The
// body is written as it is, not as a JSON string.
type Text struct {
	// Body is the text, written as it is.
	Body string
	// Header holds the response headers to send.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
}

// Bytes is a body of any content type (ADR 0043): ContentType and the bytes, a 200 unless Status
// says otherwise. The
// content type is a value the handler computes, and Registration sees only the type Bytes, never
// a value, so it cannot be checked there; it is checked per response, and an empty one, or one
// that is not type/subtype or holds a control character, is a 500 and logged, because it can
// only be a mistake. A route whose type is the same on every answer states it with MediaType,
// which puts it in the API document. The bytes are copied into
// the response before the handler's return value is gone.
type Bytes struct {
	// ContentType is the media type of Body, checked per response; an empty one is a 500.
	ContentType string
	// Status is the response status; zero means 200. It must have a body, so 1xx, 204 and 304 are a 500.
	// An error status is for a protocol that fixes the body of its error (RFC 6749's
	// {"error": ...}); an application's own error is returned as an error, which is problem+json.
	// The API document states no status set here, so bitetest reports an error status as drift:
	// a test that means to send one says so with Client.WithoutContractCheck.
	Status int
	// Body is the bytes sent, copied before the handler returns.
	Body []byte
	// Attachment, when it is not empty, makes the answer a download saved under this name: the
	// answer carries Content-Disposition: attachment, with the name written by the standard
	// library's mime.FormatMediaType, which quotes it and encodes a name outside ASCII, a line
	// break or invalid UTF-8 as filename* (RFC 2231), so no name can split the response. Only the
	// part after the last "/" or "\" is used, so a name with a directory in it is saved under
	// its last element; a name with nothing usable left ("dir/", ".", "..") sends
	// "attachment" alone and the browser names the file. A Content-Disposition in Header
	// replaces it (an "inline" one, for instance). Empty sends no Content-Disposition, and the
	// browser shows the body when it can.
	Attachment string
	// Header holds the response headers to send.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
}

func badCookieAttr(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c == 0x7f || c == ';' {
			return true
		}
	}
	return false
}

// validContentType accepts type/subtype with optional parameters, and nothing that could split
// the header: no control characters, and a token on each side of the slash.
func validContentType(s string) bool {
	slash := strings.IndexByte(s, '/')
	if slash <= 0 || slash == len(s)-1 {
		return false
	}
	semi := strings.IndexByte(s, ';')
	subEnd := len(s)
	if semi >= 0 {
		if semi <= slash+1 {
			return false
		}
		subEnd = semi
	}
	for subEnd > slash+1 && (s[subEnd-1] == ' ' || s[subEnd-1] == '\t') {
		subEnd--
	}
	if subEnd <= slash+1 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < ' ' || c == 0x7f {
			return false
		}
		if (i < slash || (i > slash && i < subEnd)) && !isTokenByte(s[i]) {
			return false
		}
	}
	return true
}

// The sum types a handler returns when it answers with more than one type (ADR 0013). A OneOf
// holds one of its type arguments, chosen with the method of the same letter on any value of
// it, usually the zero one:
//
//	type DocAnswer = bites.OneOf2[bites.OK[Doc], bites.NotModified]
//
//	return DocAnswer{}.B(bites.NotModified{Header: h}), nil
//
// Registration compiles each type argument as if the handler returned it alone, and the API
// document lists each one's status and schema; the compiler checks that the handler returns
// nothing else. The value is held in the OneOf, not boxed, so a OneOf costs what a plain return
// costs. A OneOf with no variant chosen (its zero value) returned with a nil error is a 500, logged
// with the route. Go has no variadic type parameters, so there is one type for each count, up to
// four.

// OneOf2 is the return type of a handler that answers with A or B.
type OneOf2[A, B any] struct {
	which uint8 // 0: none chosen; 1 + the index of the variant otherwise
	a     A
	b     B
}

// A returns a OneOf2 that answers with v.
func (OneOf2[A, B]) A(v A) OneOf2[A, B] { return OneOf2[A, B]{which: 1, a: v} }

// B returns a OneOf2 that answers with v.
func (OneOf2[A, B]) B(v B) OneOf2[A, B] { return OneOf2[A, B]{which: 2, b: v} }

// Value returns the variant o holds, boxed in an interface, or nil when none is chosen. It is for
// a test that calls a handler directly; the engine reads a OneOf without it.
func (o OneOf2[A, B]) Value() any {
	switch o.which {
	case 1:
		return o.a
	case 2:
		return o.b
	}
	return nil
}

// OneOf3 is the return type of a handler that answers with A, B or C.
type OneOf3[A, B, C any] struct {
	which uint8
	a     A
	b     B
	c     C
}

// A returns a OneOf3 that answers with v.
func (OneOf3[A, B, C]) A(v A) OneOf3[A, B, C] { return OneOf3[A, B, C]{which: 1, a: v} }

// B returns a OneOf3 that answers with v.
func (OneOf3[A, B, C]) B(v B) OneOf3[A, B, C] { return OneOf3[A, B, C]{which: 2, b: v} }

// C returns a OneOf3 that answers with v.
func (OneOf3[A, B, C]) C(v C) OneOf3[A, B, C] { return OneOf3[A, B, C]{which: 3, c: v} }

// Value returns the variant o holds, boxed in an interface, or nil when none is chosen.
func (o OneOf3[A, B, C]) Value() any {
	switch o.which {
	case 1:
		return o.a
	case 2:
		return o.b
	case 3:
		return o.c
	}
	return nil
}

// OneOf4 is the return type of a handler that answers with A, B, C or D.
type OneOf4[A, B, C, D any] struct {
	which uint8
	a     A
	b     B
	c     C
	d     D
}

// A returns a OneOf4 that answers with v.
func (OneOf4[A, B, C, D]) A(v A) OneOf4[A, B, C, D] { return OneOf4[A, B, C, D]{which: 1, a: v} }

// B returns a OneOf4 that answers with v.
func (OneOf4[A, B, C, D]) B(v B) OneOf4[A, B, C, D] { return OneOf4[A, B, C, D]{which: 2, b: v} }

// C returns a OneOf4 that answers with v.
func (OneOf4[A, B, C, D]) C(v C) OneOf4[A, B, C, D] { return OneOf4[A, B, C, D]{which: 3, c: v} }

// D returns a OneOf4 that answers with v.
func (OneOf4[A, B, C, D]) D(v D) OneOf4[A, B, C, D] { return OneOf4[A, B, C, D]{which: 4, d: v} }

// Value returns the variant o holds, boxed in an interface, or nil when none is chosen.
func (o OneOf4[A, B, C, D]) Value() any {
	switch o.which {
	case 1:
		return o.a
	case 2:
		return o.b
	case 3:
		return o.c
	case 4:
		return o.d
	}
	return nil
}

// alt is one variant of a OneOf: where it sits in the OneOf and its plan.
type alt struct {
	t    reflect.Type
	off  uintptr
	plan *outPlan
}

// isOneOf reports whether t is one of the OneOf types.
func isOneOf(t reflect.Type) bool { return isOwn(t, "OneOf") }

// oneOfName is "OneOf2", "OneOf3" or "OneOf4": the name of a OneOf without its type arguments,
// which the messages name it by.
func oneOfName(t reflect.Type) string { return strings.SplitN(t.Name(), "[", 2)[0] }

// compileOneOf builds the plan of a OneOf (ADR 0013): each variant is compiled as if the handler
// returned it alone, and a variant that could not be a handler's return, or that repeats another,
// is refused.
func (a *App) compileOneOf(t reflect.Type, method string) (*outPlan, error) {
	name := oneOfName(t)
	p := &outPlan{outPlanSpec: outPlanSpec{oneOf: name}}
	var bad mistakes // of the variants' types, each read though an earlier one is refused
	for i := 1; i < t.NumField(); i++ {
		f := t.Field(i)
		vt := f.Type
		letter := string(rune('A' + i - 1))
		label := fmt.Sprintf("variant %s of the %s", letter, name)
		switch {
		case isOneOf(vt):
			return nil, refusalf("%s is itself a %s: list its types in the outer OneOf, which has room for up to four", label, oneOfName(vt))
		case vt.Kind() == reflect.Interface:
			return nil, refusalf("%s is %s, an interface: a OneOf names the concrete types the handler returns", label, vt)
		case vt.Kind() == reflect.Pointer:
			return nil, refusalf("%s is %s, a pointer: name %s, which the OneOf holds by value", label, vt, vt.Elem())
		}
		for j, prev := range p.alts {
			if prev.t == vt {
				return nil, refusalf("variants %c and %s of the %s are both %s: each variant is a different answer, so name each type once", 'A'+j, letter, name, vt)
			}
		}
		vp, err := a.compileOutput(vt)
		if err != nil {
			bad.addNew(reworded(err, func(msg string) string { return fmt.Sprintf("%s, %s: %s", label, vt, msg) }))
			continue
		}
		if vp.wk >= wrapStream && method == "HEAD" {
			return nil, refusalf("%s, %s: a HEAD route cannot return a stream: its answer has no body to stream", label, vt)
		}
		p.alts = append(p.alts, alt{t: vt, off: f.Offset, plan: vp})
	}
	if len(bad) > 0 {
		return nil, bad.err()
	}
	return p, nil
}

// writeOneOf answers with the variant the OneOf at src holds, from where it sits in the OneOf: no
// copy and no boxing. A OneOf with none chosen is a logged 500.
func (p *outPlan) writeOneOf(a *App, ex *engine.Exchange, src unsafe.Pointer, ctx context.Context) {
	w := *(*uint8)(src)
	if w == 0 || int(w) > len(p.alts) {
		a.internalError(ex, refusalf("the handler returned a %s with no variant chosen and no error: choose one with the method of its letter, as in %s{}.A(v)", p.oneOf, p.oneOf))
		return
	}
	al := &p.alts[w-1]
	al.plan.write(a, ex, unsafe.Add(src, al.off), ctx)
}

var cleanFindOneOf sync.Map // reflect.Type -> struct{}

// findOneOf returns the first OneOf t holds where JSON would read or write it (t itself, an
// element, an exported field), or nil. A OneOf's fields are unexported, so the codec would write
// it as {} and read any object into a zero one: it is only ever a handler's whole return type.
func findOneOf(t reflect.Type) reflect.Type {
	if _, ok := cleanFindOneOf.Load(t); ok {
		return nil
	}
	seen := map[reflect.Type]bool{}
	if o := findOneOfWalk(t, seen); o != nil {
		return o
	}
	for u := range seen {
		cleanFindOneOf.Store(u, struct{}{})
	}
	return nil
}

func findOneOfWalk(t reflect.Type, seen map[reflect.Type]bool) reflect.Type {
	if isOneOf(t) {
		return t
	}
	if seen[t] {
		return nil
	}
	if _, ok := cleanFindOneOf.Load(t); ok {
		return nil
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return findOneOfWalk(t.Elem(), seen)
	case reflect.Map:
		if o := findOneOfWalk(t.Key(), seen); o != nil {
			return o
		}
		return findOneOfWalk(t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			if f := t.Field(i); f.IsExported() || f.Anonymous {
				if o := findOneOfWalk(f.Type, seen); o != nil {
					return o
				}
			}
		}
	}
	return nil
}

// Conditional and range requests for a File (ADR 0064), read straight from the parsed head: the
// values are views of the engine's read buffer, used while the answer is built and never kept
// (ADR 0008).

// What the preconditions of RFC 9110 section 13.2.2 decided.
const (
	condProceed     = iota // answer as if there were none
	condNotModified        // 304
	condFailed             // 412
)

// validators are what the file offers to compare against: a strong or weak entity tag (quotes
// included, W/ for a weak one) and a modification time in whole seconds, either may be absent.
type validators struct {
	etag    []byte
	mod     time.Time
	hasMod  bool
	isGetOr bool // the method is GET or HEAD
}

// evaluate applies the four preconditions in the order RFC 9110 section 13.2.2 gives them:
// If-Match, else If-Unmodified-Since; then If-None-Match, else If-Modified-Since (GET and HEAD
// only). A header that does not parse is treated as absent, as section 13.1 allows.
func (v *validators) evaluate(hs []h1.Header) int {
	if present, match := v.matchHeader(hs, "if-match", true); present {
		if !match {
			return condFailed
		}
	} else if d, ok := firstHeader(hs, "if-unmodified-since"); ok && v.hasMod {
		if t, ok := parseHTTPDate(d); ok && v.mod.After(t) {
			return condFailed
		}
	}
	if present, match := v.matchHeader(hs, "if-none-match", false); present {
		if match {
			if v.isGetOr {
				return condNotModified
			}
			return condFailed
		}
	} else if d, ok := firstHeader(hs, "if-modified-since"); ok && v.isGetOr && v.hasMod {
		if t, ok := parseHTTPDate(d); ok && !v.mod.After(t) {
			return condNotModified
		}
	}
	return condProceed
}

// matchHeader reports whether the request has the header called name, on one line or several,
// and whether any of its entity-tags names the file's tag: "*" matches any file that exists (and
// this one does), strong comparison for If-Match and weak comparison for If-None-Match (RFC 9110
// section 8.8.3.2). A file with no tag matches only "*".
func (v *validators) matchHeader(hs []h1.Header, name string, strong bool) (present, match bool) {
	for i := range hs {
		if !bytes.EqualFold(hs[i].Name, []byte(name)) {
			continue
		}
		list := hs[i].Value
		if t := bytes.TrimSpace(list); len(t) == 1 && t[0] == '*' {
			return true, true
		}
		rest := list
		n := 0
		matched := false
		for {
			tag, next, ok := nextETag(rest, n > 0)
			if !ok {
				break
			}
			n++
			if len(v.etag) > 0 && etagEqual(tag, v.etag, strong) {
				matched = true
			}
			rest = next
		}
		if n == 0 || len(bytes.Trim(rest, " \t,")) != 0 {
			continue
		}
		present = true
		if matched {
			return true, true
		}
	}
	return present, false
}

// nextETag reads one entity-tag (W/"x" or "x") from a comma-separated list, skipping spaces and
// commas before it. When needComma is true, at least one comma must precede the tag (RFC 9110
// section 13.1.1). An opaque tag may hold commas, so the list is read by its quotes.
func nextETag(b []byte, needComma bool) (tag, rest []byte, ok bool) {
	i := 0
	sawComma := false
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == ',') {
		if b[i] == ',' {
			sawComma = true
		}
		i++
	}
	if needComma && !sawComma {
		return nil, nil, false
	}
	start := i
	if i+1 < len(b) && b[i] == 'W' && b[i+1] == '/' {
		i += 2
	}
	if i >= len(b) || b[i] != '"' {
		return nil, nil, false
	}
	end := bytes.IndexByte(b[i+1:], '"')
	if end < 0 {
		return nil, nil, false
	}
	end += i + 2
	return b[start:end], b[end:], true
}

// etagEqual compares two entity-tags. The strong comparison needs both strong and the same
// opaque tag; the weak one ignores W/.
func etagEqual(a, b []byte, strong bool) bool {
	aw, bw := bytes.HasPrefix(a, []byte("W/")), bytes.HasPrefix(b, []byte("W/"))
	if strong && (aw || bw) {
		return false
	}
	if aw {
		a = a[2:]
	}
	if bw {
		b = b[2:]
	}
	return bytes.Equal(a, b)
}

// validETag reports whether s is an entity-tag a response may carry: W/ or nothing, then a
// quoted string of visible characters without a quote.
func validETag(s string) bool {
	if len(s) >= 2 && s[0] == 'W' && s[1] == '/' {
		s = s[2:]
	}
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return false
	}
	for i := 1; i < len(s)-1; i++ {
		if c := s[i]; c == '"' || c < 0x21 || c == 0x7f {
			return false
		}
	}
	return true
}

// A byte range a request asked for, resolved against the file's size.
const (
	rangeNone          = iota // no Range, one that is not for bytes, one that does not parse, or several: the whole file
	rangeOne                  // one satisfiable range: a 206
	rangeUnsatisfiable        // one range that starts past the end: a 416
)

// parseRange reads a Range header for a file of size bytes (RFC 9110 section 14.2). Only one
// range is answered; a list of more than one is ignored and the whole file sent, which the RFC
// allows (ADR 0064 says why). It returns the offset and length of the part to send.
func parseRange(v []byte, size int64) (kind int, off, n int64) {
	v = bytes.TrimSpace(v)
	if len(v) < 6 || !bytes.EqualFold(v[:6], []byte("bytes=")) {
		return rangeNone, 0, 0
	}
	spec := bytes.TrimSpace(v[6:])
	if bytes.IndexByte(spec, ',') >= 0 || size <= 0 {
		return rangeNone, 0, 0
	}
	dash := bytes.IndexByte(spec, '-')
	if dash < 0 {
		return rangeNone, 0, 0
	}
	first, last := bytes.TrimSpace(spec[:dash]), bytes.TrimSpace(spec[dash+1:])
	if len(first) == 0 { // a suffix: the last n bytes
		k, ok := parseDigits(last)
		if !ok {
			return rangeNone, 0, 0
		}
		if k == 0 || size == 0 {
			return rangeUnsatisfiable, 0, 0
		}
		k = min(k, size)
		return rangeOne, size - k, k
	}
	a, ok := parseDigits(first)
	if !ok {
		return rangeNone, 0, 0
	}
	end := size - 1
	if len(last) > 0 {
		b, ok := parseDigits(last)
		if !ok || b < a {
			return rangeNone, 0, 0
		}
		end = min(b, size-1)
	}
	if a >= size {
		return rangeUnsatisfiable, 0, 0
	}
	return rangeOne, a, end - a + 1
}

// parseDigits reads a non-negative decimal; a number past what an int64 holds saturates, which
// is past the end of any file.
func parseDigits(b []byte) (int64, bool) {
	if len(b) == 0 {
		return 0, false
	}
	var n int64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		if n > (1<<62)/10 {
			n = 1 << 62
			continue
		}
		n = n*10 + int64(c-'0')
	}
	return n, true
}

// ifRangeHolds reports whether the If-Range value (RFC 9110 section 13.1.5) names the file as it
// is now: an entity-tag compared strongly, or a date equal to its modification time.
func (v *validators) ifRangeHolds(val []byte) bool {
	val = bytes.TrimSpace(val)
	if len(val) > 0 && (val[0] == '"' || bytes.HasPrefix(val, []byte("W/"))) {
		return len(v.etag) > 0 && etagEqual(val, v.etag, true)
	}
	t, ok := parseHTTPDate(val)
	return ok && v.hasMod && t.Equal(v.mod)
}

// firstHeader is the value of the first line of the header called name.
func firstHeader(hs []h1.Header, name string) ([]byte, bool) {
	for i := range hs {
		if bytes.EqualFold(hs[i].Name, []byte(name)) {
			return hs[i].Value, true
		}
	}
	return nil, false
}

var months = [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}

// parseHTTPDate reads an HTTP-date (RFC 9110 section 5.6.7): the IMF-fixdate every sender uses
// is read by hand without allocating, and the two obsolete forms a recipient must accept go
// through time.Parse.
func parseHTTPDate(b []byte) (time.Time, bool) {
	b = bytes.TrimSpace(b)
	// "Sun, 06 Nov 1994 08:49:37 GMT"
	if len(b) == 29 && b[3] == ',' && b[4] == ' ' && b[7] == ' ' && b[11] == ' ' && b[16] == ' ' &&
		b[19] == ':' && b[22] == ':' && b[25] == ' ' && string(b[26:]) == "GMT" {
		day, ok1 := twoDigits(b[5:7])
		year, ok2 := parseDigits(b[12:16])
		hh, ok3 := twoDigits(b[17:19])
		mm, ok4 := twoDigits(b[20:22])
		ss, ok5 := twoDigits(b[23:25])
		mon := -1
		for i, m := range months {
			if string(b[8:11]) == m {
				mon = i
				break
			}
		}
		if !(ok1 && ok2 && ok3 && ok4 && ok5) || mon < 0 || day < 1 || day > 31 || hh > 23 || mm > 59 || ss > 59 {
			return time.Time{}, false
		}
		t := time.Date(int(year), time.Month(mon+1), day, hh, mm, ss, 0, time.UTC)
		if t.Year() != int(year) || int(t.Month()) != mon+1 || t.Day() != day {
			return time.Time{}, false
		}
		return t, true
	}
	s := string(b)
	for _, layout := range [...]string{"Monday, 02-Jan-06 15:04:05 GMT", "Mon Jan _2 15:04:05 2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func twoDigits(b []byte) (int, bool) {
	if len(b) != 2 || b[0] < '0' || b[0] > '9' || b[1] < '0' || b[1] > '9' {
		return 0, false
	}
	return int(b[0]-'0')*10 + int(b[1]-'0'), true
}

// appendETag appends the tag the engine makes for a file that has a modification time (ADR 0064):
// "<nanoseconds since 1970 in hex>-<size in hex>", strong.
func appendETag(b []byte, mod time.Time, size int64) []byte {
	b = append(b, '"')
	b = strconv.AppendInt(b, mod.UnixNano(), 16)
	b = append(b, '-')
	b = strconv.AppendInt(b, size, 16)
	return append(b, '"')
}

// appendHTTPDate appends t as an IMF-fixdate.
func appendHTTPDate(b []byte, t time.Time) []byte {
	return t.UTC().AppendFormat(b, "Mon, 02 Jan 2006 15:04:05 GMT")
}
