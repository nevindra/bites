package bites

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"reflect"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/wire"
)

// Validators for a JSON answer, and writes that check them (ADR 0089). An OK, a Created or an
// Accepted carries the version of what it sends in its ETag field, and an OK answers a GET with a
// 304 when the client already has it; an IfMatch input field carries the version a write was
// made against, and the handler checks it with the current one before it writes. File does the
// same for its own answers (ADR 0064).

// maxETagVersion is the longest version an ETag may hold: a counter, a timestamp or a hex digest
// of a few dozen bytes fits, and the wire form is built in a buffer on the stack.
const maxETagVersion = 128

// etagKind says what an ETag holds. The zero kind is no tag at all.
type etagKind uint8

const (
	etagNone   etagKind = iota // the zero ETag: no tag is sent
	etagStrong                 // ETagOf
	etagWeak                   // WeakETagOf
	etagBody                   // ETagOfBody: made from the bytes of the body
)

// ETag is the validator of one version of what an answer holds (RFC 9110 section 8.8.3): the
// opaque version a client sends back in If-None-Match to ask "has it changed?" and in If-Match to
// say "change it only if it is still this". It is the ETag field of an OK, a Created and an
// Accepted, and its version is the text an IfMatch.Check compares:
//
//	return bites.OK[Doc]{Body: d, ETag: bites.ETagOf(strconv.FormatInt(d.Version, 10))}, nil
//	...
//	err := in.IfMatch.Check(strconv.FormatInt(cur.Version, 10))
//
// It is made by ETagOf, WeakETagOf or ETagOfBody, and its fields are not exported, so a tag with
// no version cannot be written as a literal. The zero ETag is no tag: the answer sends none. A
// version that cannot be in a tag (empty, longer than 128 bytes, a double quote or a character
// that is not visible) is a logged 500 that says what to change, because it is a value the
// handler computes and Registration cannot see it. Two ETags are equal with == when they hold
// the same version the same way.
type ETag struct {
	version string
	kind    etagKind
}

// ETagOf is the strong tag of version: a record's version counter, its update time, or a digest of
// what the answer shows, any text of 1 to 128 visible characters without a double quote, so "3",
// "2026-11-17T10:00:00Z" and "9f86d0" are all fine. The framework puts it in quotes. A strong tag
// is the one a write can be made conditional on with If-Match. The framework's own gzip weakens a
// strong tag it compresses (ADR 0031).
func ETagOf(version string) ETag { return ETag{version: version, kind: etagStrong} }

// WeakETagOf is the weak tag of version (W/"3"): two answers with it mean the same thing and are
// not necessarily the same bytes. It is for a cache that revalidates a read, never for a write.
// The version is checked as ETagOf's is.
func WeakETagOf(version string) ETag { return ETag{version: version, kind: etagWeak} }

// ETagOfBody asks the framework to make the tag from the JSON it writes: a weak tag of a SHA-256
// of the body, cut to 128 bits, the same on every instance and across restarts, which costs one
// pass over the body and no allocation (ADR 0089). It is the tag to give when the handler has no
// version of its own, for a client that revalidates a read. It cannot be the version of a write,
// because the handler does not know it: give ETagOf(version) when a client will send it back in
// If-Match.
func ETagOfBody() ETag { return ETag{kind: etagBody} }

// appendTo appends the wire form of the tag, W/ and quotes included. The version must have been
// checked with validVersion.
func (e ETag) appendTo(b []byte) []byte {
	if e.kind == etagWeak {
		b = append(b, 'W', '/')
	}
	b = append(b, '"')
	b = append(b, e.version...)
	return append(b, '"')
}

// validVersion reports whether v can be the opaque text of an entity-tag: 1 to maxETagVersion
// bytes, each a visible character (RFC 9110 etagc) and none a double quote.
func validVersion(v string) bool {
	if v == "" || len(v) > maxETagVersion {
		return false
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c == '"' || c < 0x21 || c == 0x7f {
			return false
		}
	}
	return true
}

// writeTagged answers with an OK, a Created or an Accepted whose ETag is not zero (ADR 0089): its
// tag is checked, and for an OK a GET or HEAD whose If-None-Match names it is a 304, before
// anything is encoded when the version was given and after the encode when the tag is made from
// the body. It is not inlined into write, so a route that does not use it carries no extra frame.
//
//go:noinline
func (p *outPlan) writeTagged(a *App, ex *engine.Exchange, src unsafe.Pointer) {
	tag := (*ETag)(unsafe.Add(src, p.etagOff))
	hdr := *(*Header)(unsafe.Add(src, p.hdrOff))
	cookies := *(*[]SetCookie)(unsafe.Add(src, p.cookOff))
	switch {
	case tag.kind != etagBody && !validVersion(tag.version):
		a.internalError(ex, refusalf("%s has the ETag version %q, which cannot be in an entity-tag: it must be 1 to %d visible characters and no double quote (hash it if it is longer)", aWrap(p.wk), clipText(tag.version, 32), maxETagVersion))
		return
	case len(hdr) > 0 && headerValue(hdr, "ETag") != "":
		a.internalError(ex, errETagInHeader(p.wk))
		return
	case p.hasLoc && !p.locationOK(a, ex, src):
		return
	}
	hs := ex.Head().Headers
	method := ex.Head().Method
	read := p.wk == wrapOK && (string(method) == "GET" || string(method) == "HEAD")
	var buf [maxETagVersion + 8]byte
	var wireTag []byte
	if tag.kind != etagBody {
		wireTag = tag.appendTo(buf[:0])
		if read && ifNoneMatchHits(hs, wireTag) {
			a.taggedNotModified(ex, wireTag, hdr, cookies)
			return
		}
	}
	r := ex.Respond(wrapStatus[p.wk])
	jsonType := true
	if err := writeHeaders(r, hdr, &jsonType); err != nil {
		a.internalError(ex, err)
		return
	}
	if p.hasLoc {
		if loc := *(*string)(unsafe.Add(src, p.locOff)); loc != "" {
			r.Header("Location", loc)
		}
	}
	if !a.writeCookies(ex, r, cookies) {
		return
	}
	ctype := "application/json"
	if p.xenc != nil {
		ctype = mediaXML
	}
	if jsonType {
		r.Header("Content-Type", ctype)
	}
	if h := p.sizeHint.Load(); h > 0 {
		r.Reserve(int(h))
	}
	body := r.Body()
	start := len(*body)
	var nb []byte
	var err error
	if p.xenc != nil {
		nb, err = p.xenc.Append(*body, unsafe.Add(src, p.bodyOff))
	} else {
		nb, err = p.enc.Append(*body, unsafe.Add(src, p.bodyOff))
	}
	if err != nil {
		a.internalError(ex, err)
		return
	}
	*body = nb
	p.noteSize(len(nb) - start)
	if tag.kind == etagBody {
		sum := sha256.Sum256(nb[start:])
		wireTag = appendBodyTag(buf[:0], &sum)
		if read && ifNoneMatchHits(hs, wireTag) {
			a.taggedNotModified(ex, wireTag, hdr, cookies)
			return
		}
	}
	r.HeaderBytes("ETag", wireTag)
}

// appendBodyTag appends the weak tag of a body's digest: W/" and the first 16 bytes in unpadded
// base64url and a quote.
func appendBodyTag(b []byte, sum *[sha256.Size]byte) []byte {
	b = append(b, 'W', '/', '"')
	n := len(b)
	b = b[:n+base64.RawURLEncoding.EncodedLen(16)]
	base64.RawURLEncoding.Encode(b[n:], sum[:16])
	return append(b, '"')
}

// ifNoneMatchHits reports whether the request has an If-None-Match that names tag, by the weak
// comparison RFC 9110 section 13.1.2 gives it, or is "*". A header that does not parse names
// nothing.
func ifNoneMatchHits(hs []h1.Header, tag []byte) bool {
	v := validators{etag: tag}
	present, match := v.matchHeader(hs, "if-none-match", false)
	return present && match
}

// taggedNotModified is the 304 of an OK with an ETag: the tag, the headers a cache updates its copy with,
// the cookies, and no body (RFC 9110 section 15.4.5).
func (a *App) taggedNotModified(ex *engine.Exchange, tag []byte, hdr Header, cookies []SetCookie) {
	r := ex.Respond(304)
	needType := false
	writeFileHeaders(r, hdr, true, &needType)
	r.HeaderBytes("ETag", tag)
	a.writeCookies(ex, r, cookies)
}

// clipText cuts s to n bytes for a log line or a message that echoes a handler's own value.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// Limits of an If-Match value, on by default as every limit is (ADR 0024): a client names one
// version, and a list longer than this is an attack on the scan, not a request.
const (
	maxIfMatchBytes = 1024
	maxIfMatchTags  = 16
)

// IfMatch is the If-Match header of a write: the version of the record the client read and means to
// change (RFC 9110 section 13.1.1). It is a field of an Input tagged header:"If-Match", and
// is how a PUT, a PATCH or a DELETE refuses to overwrite an edit the client has not seen:
//
//	type Update struct {
//		ID      int64           `path:"id"`
//		IfMatch bites.IfMatch `header:"If-Match"`
//		Body    Doc
//	}
//
//	cur, err := load(ctx, in.ID) // in a transaction, with the row locked
//	if err != nil { return Doc{}, err }
//	if err := in.IfMatch.Check(strconv.FormatInt(cur.Version, 10)); err != nil {
//		return Doc{}, err // a 428 when the client sent no If-Match, a 412 when it is not the version
//	}
//
// The check and the write must be one atomic step in the store (a row lock, or an UPDATE whose
// WHERE names the version just checked): the framework cannot make them one. A handler that
// accepts a write with no If-Match asks Present first and writes unconditionally when it is false;
// one that never asks either is logged on every success, as a write that was not conditional.
// The zero IfMatch is a request that sent none. A header that is not "*" or a list of entity-tags,
// longer than 1024 bytes, or naming more than 16 tags is a 400 at header.If-Match; a second
// If-Match line is a 400, since the list is sent on one. IfMatch is read only from a field tagged
// header:"If-Match", the field must be named IfMatch, and it may not be an Opt or a list element: all are
// refused at Registration.
type IfMatch struct {
	list string // the header's value, or "" when the request sent none
	seen *byte  // set to 1 when the handler asks Present or Check; nil outside a request
}

// UnmarshalText reads an If-Match value: "*", or one or more entity-tags separated by commas. It
// is what the framework runs on the header, so a test of a handler that builds an IfMatch by hand
// reads it the same way.
func (m *IfMatch) UnmarshalText(b []byte) error {
	list, err := parseIfMatch(string(b))
	if err != nil {
		return err
	}
	m.list = list
	return nil
}

// Present reports whether the request sent an If-Match. A handler that accepts writes with no
// precondition asks this and skips Check when it is false; asking counts as looking at the header,
// so the write is not logged as unchecked.
func (m IfMatch) Present() bool {
	m.touch()
	return m.list != ""
}

func (m IfMatch) touch() {
	if m.seen != nil {
		*m.seen = 1
	}
}

// Check compares the version the client sent with version, the current one of the record the
// handler loaded, and returns nil when they are the same. It returns a 428 problem when the
// request sent no If-Match (the route changes a record only for a client that says which version
// it read), and a 412 when the header names other versions only. "*" matches, because the
// handler calls Check once the record exists; call it after the 404, not before. The comparison
// ignores W/: a proxy or the framework's own gzip weakens a strong tag, and the client sends back
// what it received, so a weak-looking tag must still name the version (ADR 0089 says why this
// departs from RFC 9110's strong comparison). Check never reads the body, and costs one scan of
// a header of at most 1024 bytes.
//
// version is the text of ETag.Version for the same record, and must be 1 to 128 visible characters
// with no double quote; any other is an error that is not a 412, which the handler returns and the
// client sees as a 500.
func (m IfMatch) Check(version string) error {
	m.touch()
	if !validVersion(version) {
		return fmt.Errorf("IfMatch.Check was given the version %q, which cannot be in an entity-tag: it must be 1 to %d visible characters and no double quote", clipText(version, 32), maxETagVersion)
	}
	if m.list == "" {
		return PreconditionRequired("this change is made only to the version you read: send If-Match with the ETag of the record (GET it to get the ETag)")
	}
	if m.list == "*" {
		return nil
	}
	for rest, n := unsafe.Slice(unsafe.StringData(m.list), len(m.list)), 0; ; n++ {
		tag, next, ok := nextETag(rest, n > 0)
		if !ok {
			break
		}
		tag = bytes.TrimPrefix(tag, []byte("W/"))
		if len(tag) == len(version)+2 && string(tag[1:len(tag)-1]) == version {
			return nil
		}
		rest = next
	}
	return PreconditionFailed("the record is no longer the version named in If-Match: GET it again, apply the change to what you read, and send the new ETag")
}

// parseIfMatch checks an If-Match value (RFC 9110 section 13.1.1): "*", or entity-tags separated
// by commas, at most maxIfMatchBytes long and naming at most maxIfMatchTags. A value that is
// anything else is not ignored, as a precondition the recipient cannot read may be: ignoring it
// would make the write unconditional.
func parseIfMatch(s string) (string, error) {
	switch {
	case s == "*":
		return s, nil
	case len(s) > maxIfMatchBytes:
		return "", wire.NewTextError(fmt.Sprintf("expected at most %d bytes", maxIfMatchBytes))
	}
	n := 0
	rest := unsafe.Slice(unsafe.StringData(s), len(s))
	for {
		tag, next, ok := nextETag(rest, n > 0)
		if !ok {
			break
		}
		if !validETag(unsafe.String(unsafe.SliceData(tag), len(tag))) {
			return "", errIfMatchSyntax
		}
		if n++; n > maxIfMatchTags {
			return "", wire.NewTextError(fmt.Sprintf("expected at most %d entity-tags", maxIfMatchTags))
		}
		rest = next
	}
	if n == 0 || len(bytes.Trim(rest, " \t,")) != 0 {
		return "", errIfMatchSyntax
	}
	return s, nil
}

var errIfMatchSyntax = wire.NewTextError(`expected * or entity-tags such as "3" or W/"3", separated by commas`)

// ifMatchType is the type compile gives its own decoder.
var ifMatchType = reflect.TypeFor[IfMatch]()

// armIfMatch gives each IfMatch field of the Input a byte of the request's slab to say the handler
// looked at it, so a handler that declares the field and never asks is told in the log.
func (p *inputPlan) armIfMatch(in unsafe.Pointer, slab *wire.Slab) {
	for _, f := range p.ifMatch {
		flag := slab.Reserve(1)
		flag[0] = 0
		(*IfMatch)(unsafe.Add(in, f.off)).seen = &flag[0]
	}
}

// warnUnchecked logs, for each IfMatch field the handler never asked about, that the write it
// just answered was not conditional (ADR 0089). The answer is not changed: the write has happened.
func (p *inputPlan) warnUnchecked(a *App, ex *engine.Exchange, in unsafe.Pointer) {
	for _, f := range p.ifMatch {
		if m := (*IfMatch)(unsafe.Add(in, f.off)); m.seen != nil && *m.seen == 0 {
			h := ex.Head()
			a.log.Warn("bites: the handler answered without calling Present or Check on "+f.goPath+", so this write was not conditional on the version the client read: call Check with the record's current version before writing",
				"method", string(h.Method), "path", string(h.Path))
		}
	}
}

// ifMatchField compiles an IfMatch field of a Header section: the field is the If-Match header,
// which a request may leave out (ask Present), decoded by the framework's own parser and not by
// UnmarshalText, so the value is kept as the slab holds it and costs no copy (ADR 0089).
func (c *compiler) ifMatchField(kind secKind, tf textField, name string) (textField, error) {
	switch {
	case kind != secHeader:
		where := map[secKind]string{secPath: "Path", secQuery: "Query", secCookie: "Cookie", secForm: "Form", secMultipart: "Form"}[kind]
		return tf, refusalf("%s is an IfMatch, which is the If-Match header, so it belongs in the Header section and not in a %s section", tf.goPath, where)
	case !equalFold([]byte(name), "if-match"):
		return tf, refusalf("%s is an IfMatch but its wire name is %q: an IfMatch reads the If-Match header, so name the field IfMatch and give it no other wire name", tf.goPath, name)
	}
	tf.required, tf.ifMatch = false, true
	tf.dec = func(dst unsafe.Pointer, s string) error {
		list, err := parseIfMatch(s)
		if err != nil {
			return err
		}
		(*IfMatch)(dst).list = list
		return nil
	}
	tf.typ = ifMatchType
	return tf, nil
}

// taggedMask reports which success statuses of the plan, or a variant of it, may carry an ETag:
// bit 0 is 200 (OK, which may also answer 304), bit 1 is 201 (Created), bit 2 is 202 (Accepted).
func (p *outPlan) taggedMask() uint8 {
	var mask uint8
	if p.hasETag {
		switch p.wk {
		case wrapOK:
			mask |= 1 << 0
		case wrapCreated:
			mask |= 1 << 1
		case wrapAccepted:
			mask |= 1 << 2
		}
	}
	for i := range p.variants {
		mask |= p.variants[i].plan.taggedMask()
	}
	for i := range p.alts {
		mask |= p.alts[i].plan.taggedMask()
	}
	return mask
}

// statedValidators adds to a route's responses what the validators of ADR 0089 send and answer:
// the ETag an OK, a Created or an Accepted may carry, on its success status, and a 304 on a GET or
// HEAD route that may answer an OK; and the 412 and 428 that an IfMatch field makes the handler's
// Check return. The tag is a value of the handler's, so the header is stated as optional; the
// Check itself is the handler's, so the statuses are stated from the type of the field.
func statedValidators(responses map[string]any, method string, in *inputPlan, out *outPlan) {
	var mask uint8
	if out != nil {
		mask = out.taggedMask()
	}
	if mask != 0 {
		etag := map[string]any{
			"description": "The version of the body, when the answer has one: send it back in If-None-Match to ask whether it changed, and in If-Match to change this version only.",
			"schema":      map[string]any{"type": "string"},
		}
		for i, st := range []string{"200", "201", "202"} {
			if mask&(1<<i) == 0 {
				continue
			}
			r, ok := responses[st].(map[string]any)
			if !ok {
				continue
			}
			hs, _ := r["headers"].(map[string]any)
			if hs == nil {
				hs = map[string]any{}
				r["headers"] = hs
			}
			if _, given := hs["ETag"]; !given {
				hs["ETag"] = etag
			}
		}
		if mask&(1<<0) != 0 && (method == "GET" || method == "HEAD") {
			if _, ok := responses["304"]; !ok {
				responses["304"] = map[string]any{
					"description": "Not Modified: the If-None-Match names the current ETag, so the client's copy is the answer and no body is sent.",
					"headers":     map[string]any{"ETag": etag},
				}
			}
		}
	}
	if in != nil && len(in.ifMatch) > 0 {
		for _, st := range []string{"412", "428"} {
			if _, ok := responses[st]; !ok {
				responses[st] = map[string]any{"$ref": "#/components/responses/Error"}
			}
		}
	}
}
