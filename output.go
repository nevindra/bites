package bites

import (
	"strconv"
	"strings"
	"time"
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

// Bytes is a 200 with a body of any content type (ADR 0043): ContentType and the bytes. The
// content type is a value the handler computes, and Registration sees only the type Bytes, never
// a value, so it cannot be checked there; it is checked per response, and an empty one, or one
// that is not type/subtype or holds a control character, is a 500 and logged, because it can
// only be a mistake. A route whose type is the same on every answer states it with MediaType,
// which puts it in the API document. The bytes are copied into
// the response before the handler's return value is gone.
type Bytes struct {
	// ContentType is the media type of Body, checked per response; an empty one is a 500.
	ContentType string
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
