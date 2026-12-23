package bites

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/xmlcodec"
)

type wrapKind uint8

const (
	wrapNone wrapKind = iota // a plain value: 200, JSON
	wrapOK
	wrapCreated
	wrapAccepted
	wrapNoContent
	wrapNotModified
	wrapSeeOther
	wrapRedirect
	wrapRedirectPermanent
	wrapText
	wrapBytes
	wrapFile   // File: a body of a known length from a file (ADR 0043)
	wrapStream // Stream and Events, last: wk >= wrapStream is "a stream" (ADR 0030)
	wrapEvents // server-sent events
)

var wrapStatus = [...]int{wrapOK: 200, wrapCreated: 201, wrapAccepted: 202, wrapNoContent: 204, wrapNotModified: 304, wrapSeeOther: 303, wrapRedirect: 307, wrapRedirectPermanent: 308, wrapText: 200, wrapBytes: 200}

// outPlanSpec holds the immutable compiled fields of an outPlan that are safe to copy from
// outPlanCache without touching per-route runtime state like sizeHint.
type outPlanSpec struct {
	dynamic  bool
	ptr      bool      // the handler returns *T as its whole value: a nil one with a nil error is a mistake, not a null answer
	variants []variant // dynamic: the types the route declared with Returns
	alts     []alt     // a OneOf: its variants, in order (oneof.go)
	oneOf    string    // a OneOf: its name, OneOf2 to OneOf4
	wk       wrapKind
	enc      *jsoncodec.Encoder // the value, or a wrapper's Body, or an Events' T; nil when there is no body or it is XML
	xenc     *xmlcodec.Encoder  // the value or a wrapper's Body when it is an XML struct (ADR 0120); nil otherwise
	events   eventsType         // Events[T]: builds its runner and names T
	bodyOff  uintptr
	hdrOff   uintptr
	cookOff  uintptr
	locOff   uintptr
	statOff  uintptr // Bytes, Stream: where the Status is
	etagOff  uintptr // OK, Created, Accepted: where the ETag is
	ctOff    uintptr // Bytes, File, Stream: where the content type is
	hasLoc   bool
	hasETag  bool
	mustLoc  bool    // the redirects: an empty Location is a logged 500
	route    string  // the route's label, "POST /notes", for the message of such a 500
	funcOff  uintptr // a stream's function
	liveOff  uintptr // a Stream's Live flag
	doneOff  uintptr // a stream's Done
	sizedOff uintptr // a Stream's sized flag
	lenOff   uintptr // a Stream's length, when it is sized
	srcOff   uintptr // File: where the file is (fileSource)
	attOff   uintptr // File, Bytes, Stream: the Attachment name
	hasAtt   bool
}

// outPlan is how an Output type becomes a response (ADR 0009, ADR 0013). A wrapper's status,
// headers and cookies are read at fixed offsets and its body is encoded by a plan compiled for
// the type inside it, so a wrapper costs what a plain value costs. A handler that returns an
// interface (several success statuses) has one plan per type its route declared with Returns,
// all compiled at Registration.
type outPlan struct {
	outPlanSpec
	// sizeHint is the length of this route's last large JSON body, with an eighth of slack, or 0:
	// the next answer reserves it at once rather than growing by doubling (engine.Response.Reserve).
	sizeHint atomic.Int64
}

var wrapperNames = []struct {
	prefix string
	kind   wrapKind
}{
	{"OK[", wrapOK}, {"Created[", wrapCreated}, {"Accepted[", wrapAccepted},
	{"NoContent", wrapNoContent}, {"NotModified", wrapNotModified},
	{"SeeOther", wrapSeeOther}, {"Redirect", wrapRedirect}, {"RedirectPermanent", wrapRedirectPermanent}, {"Text", wrapText}, {"Bytes", wrapBytes},
	{"File", wrapFile}, {"Stream", wrapStream}, {"Events[", wrapEvents},
}

type outPlanKey struct {
	t        reflect.Type
	policy   uint8
	typesKey string
}

var outPlanCache sync.Map // outPlanKey -> *outPlanSpec (template, never mutated)

func (a *App) codecCachePolicy() (uint8, bool) {
	switch reflect.ValueOf(a.naming).Pointer() {
	case wireSnakePtr:
		return 1, true
	case wireCamelPtr:
		return 2, true
	default:
		return 0, false
	}
}

func (a *App) ensureTypeKeys() {
	if len(a.formats) == 0 && len(a.jsonSchemas) == 0 {
		return
	}
	a.typesKeyOnce.Do(func() {
		a.formatsKeyVal = jsoncodec.FormatsFingerprint(a.formats)
		a.schemasKeyVal = jsoncodec.SchemasFingerprint(a.jsonSchemas)
		a.typesKeyVal = a.formatsKeyVal + "#" + a.schemasKeyVal
	})
}

func (a *App) typesFingerprint() string {
	a.ensureTypeKeys()
	return a.typesKeyVal
}

func (a *App) formatsKey() string {
	a.ensureTypeKeys()
	return a.formatsKeyVal
}

func (a *App) schemasKey() string {
	a.ensureTypeKeys()
	return a.schemasKeyVal
}

// compileOutput builds the plan for the Output type t.
func (a *App) compileOutput(t reflect.Type) (*outPlan, error) {
	if t.Kind() == reflect.Interface {
		return &outPlan{outPlanSpec: outPlanSpec{dynamic: true}}, nil
	}
	pid, cacheable := a.codecCachePolicy()
	var ck outPlanKey
	if cacheable {
		ck = outPlanKey{t: t, policy: pid, typesKey: a.typesFingerprint()}
		if v, ok := outPlanCache.Load(ck); ok {
			return &outPlan{outPlanSpec: *v.(*outPlanSpec)}, nil
		}
	}
	p, err := a.compileOutputUncached(t)
	if err != nil {
		return nil, err
	}
	if cacheable {
		tmpl := p.outPlanSpec
		outPlanCache.LoadOrStore(ck, &tmpl)
	}
	return p, nil
}

func (a *App) compileOutputUncached(t reflect.Type) (*outPlan, error) {
	p := &outPlan{outPlanSpec: outPlanSpec{ptr: t.Kind() == reflect.Pointer}}
	if t.Kind() == reflect.Pointer && isOneOf(t.Elem()) {
		return nil, refusalf("the handler returns a pointer to a %s; a OneOf is returned by value, its variant chosen with the method of its letter", oneOfName(t.Elem()))
	}
	if t.Kind() == reflect.Pointer && isFileType(t.Elem()) {
		return nil, refusalf("the handler returns *File; a File is returned by value, because the answer is built from its fields once")
	}
	if t.Kind() == reflect.Pointer && isStreamType(t.Elem()) {
		return nil, refusalf("the handler returns *%s; a stream is returned by value, because its function and its writer live for one response", streamLabel(t.Elem()))
	}
	opts := jsoncodec.Options{Names: a.naming, Formats: a.formats, FormatsKey: a.formatsKey(), JSONSchemas: a.jsonSchemas, SchemasKey: a.schemasKey()}
	encode := func(et reflect.Type) (*jsoncodec.Encoder, error) {
		if o := findOneOf(et); o != nil {
			return nil, refusalf("the output type %s holds a %s; a OneOf is the handler's whole return type, not a value written as JSON", typeLabel(et), oneOfName(o))
		}
		tags, said := refuseForeignTagsIn(typeLabel(et), et, inAnswer)
		e, err := jsoncodec.CompileEncoder(et, opts)
		err = withTagMistakes(tags, said, err, func(msg string) string { return "the output type cannot be written as JSON: " + msg })
		if err != nil {
			return nil, err
		}
		return e, nil
	}
	encodeXML := func(et reflect.Type) (*xmlcodec.Encoder, error) {
		tags, said := refuseForeignTagsIn(typeLabel(et), et, inOtherAnswer)
		x, err := xmlcodec.CompileEncoder(et)
		err = withTagMistakes(tags, said, err, func(msg string) string { return "the output type cannot be written as XML: " + msg })
		if err != nil {
			return nil, err
		}
		return x, nil
	}
	if t.Kind() == reflect.Struct && t.PkgPath() == ownPkg {
		for _, w := range wrapperNames {
			if t.Name() != w.prefix && !(strings.HasSuffix(w.prefix, "[") && strings.HasPrefix(t.Name(), w.prefix)) {
				continue
			}
			p.wk = w.kind
			if w.kind >= wrapStream {
				f, _ := t.FieldByName("Done")
				p.doneOff = f.Offset
			}
			if w.kind == wrapStream {
				f, _ := t.FieldByName("Write")
				p.funcOff = f.Offset
				if f, ok := t.FieldByName("Live"); ok {
					p.liveOff = f.Offset
				}
				f, _ = t.FieldByName("ContentType")
				p.ctOff = f.Offset
				f, _ = t.FieldByName("sized")
				p.sizedOff = f.Offset
				f, _ = t.FieldByName("length")
				p.lenOff = f.Offset
			}
			if f, ok := t.FieldByName("Header"); ok {
				p.hdrOff = f.Offset
			}
			if f, ok := t.FieldByName("Cookies"); ok {
				p.cookOff = f.Offset
			}
			if f, ok := t.FieldByName("Attachment"); ok {
				p.attOff, p.hasAtt = f.Offset, true
			}
			if w.kind == wrapEvents {
				if err := a.compileEvents(p, t); err != nil {
					return nil, err
				}
				return p, nil
			}
			if f, ok := t.FieldByName("Location"); ok {
				p.locOff, p.hasLoc = f.Offset, true
				p.mustLoc = w.kind != wrapAccepted && w.kind != wrapCreated
			}
			if f, ok := t.FieldByName("Status"); ok {
				p.statOff = f.Offset
			}
			if f, ok := t.FieldByName("ETag"); ok {
				p.etagOff, p.hasETag = f.Offset, true
			}
			if w.kind == wrapFile {
				for name, off := range map[string]*uintptr{"src": &p.srcOff, "ContentType": &p.ctOff} {
					f, _ := t.FieldByName(name)
					*off = f.Offset
				}
				return p, nil
			}
			if w.kind == wrapText || w.kind == wrapBytes {
				// A body that is written as it is, not encoded: no codec plan.
				f, _ := t.FieldByName("Body")
				p.bodyOff = f.Offset
				if cf, ok := t.FieldByName("ContentType"); ok {
					p.ctOff = cf.Offset
				}
				return p, nil
			}
			if f, ok := t.FieldByName("Body"); ok {
				if isOneOf(f.Type) {
					return nil, refusalf("%s is the Body of %s; a OneOf is the whole return type, and each of its variants is a wrapper of its own", oneOfName(f.Type), strings.SplitN(t.Name(), "[", 2)[0])
				}
				if isFileType(f.Type) {
					return nil, refusalf("File is the Body of %s; a File is the whole return type, not the body of a wrapper (its status and headers are its own fields)", strings.SplitN(t.Name(), "[", 2)[0])
				}
				if isStreamType(f.Type) {
					return nil, refusalf("%s is the Body of %s; a stream is the whole return type, not the body of a wrapper (its status and headers are its own fields)", streamLabel(f.Type), strings.SplitN(t.Name(), "[", 2)[0])
				}
				p.bodyOff = f.Offset
				if xmlcodec.IsXML(f.Type) {
					x, err := encodeXML(f.Type)
					if err != nil {
						return nil, err
					}
					p.xenc = x
					return p, nil
				}
				e, err := encode(f.Type)
				if err != nil {
					return nil, err
				}
				p.enc = e
			}
			return p, nil
		}
	}
	if xmlcodec.IsXML(t) {
		x, err := encodeXML(t)
		if err != nil {
			return nil, err
		}
		p.xenc = x
		return p, nil
	}
	e, err := encode(t)
	if err != nil {
		return nil, err
	}
	p.enc = e
	return p, nil
}

// returnType is one Returns[T]() declaration, carrying both its reflect.Type and a generic
// constructor that builds its typed variant without raw interface-word indexing.
type returnType struct {
	t    reflect.Type
	make func(p *outPlan) variant
}

// variant is one type a route declared with Returns (ADR 0013): its plan, found at run time by
// comparing the dynamic type of the interface the handler returned.
type variant struct {
	t       reflect.Type
	ptr     reflect.Type // *t, which a handler may return as well
	plan    *outPlan
	write   func(a *App, ex *engine.Exchange, v any, ctx context.Context) bool
	discard func(a *App, v any)
}

func makeVariant[T any](p *outPlan) variant {
	return variant{
		t:    reflect.TypeFor[T](),
		ptr:  reflect.TypeFor[*T](),
		plan: p,
		write: func(a *App, ex *engine.Exchange, v any, ctx context.Context) bool {
			if val, ok := v.(T); ok {
				p.write(a, ex, noescapeP(unsafe.Pointer(&val)), ctx)
				return true
			}
			if ptr, ok := v.(*T); ok {
				if ptr == nil {
					return false
				}
				p.write(a, ex, unsafe.Pointer(ptr), ctx)
				return true
			}
			return false
		},
		discard: func(a *App, v any) {
			if val, ok := v.(T); ok {
				p.discardStream(a, unsafe.Pointer(&val))
				return
			}
			if ptr, ok := v.(*T); ok && ptr != nil {
				p.discardStream(a, unsafe.Pointer(ptr))
			}
		},
	}
}

// writeDynamic answers with a value a handler returned as an interface. The plan is found in the
// route's own list of declared types; a type the route did not declare is a logged 500, never
// compiled on the fly.
func (p *outPlan) writeDynamic(a *App, ex *engine.Exchange, v any, ctx context.Context) {
	if v == nil {
		a.internalError(ex, refusalf("the handler returned a nil interface and no error"))
		return
	}
	t := reflect.TypeOf(v)
	for i := range p.variants {
		vr := &p.variants[i]
		if t == vr.t || t == vr.ptr {
			if !vr.write(a, ex, v, ctx) {
				a.internalError(ex, refusalf("the handler returned a nil pointer and no error"))
			}
			return
		}
	}
	a.internalError(ex, refusalf("the handler returned %s, which its route does not declare: add Returns[%s]() to the route's options", t, t))
}

// compileReturns reads the Returns of a route against its output type (ADR 0013): an interface
// output needs each type it may hold declared, and nothing else may declare any.
func (a *App) compileReturns(out *outPlan, t reflect.Type, returns []returnType, method string) error {
	if t.Kind() != reflect.Interface {
		if len(returns) > 0 && isOneOf(t) {
			return refusalf("Returns[%s] is given, but the handler returns a %s, whose type arguments already say what it may return: drop the Returns", returns[0].t, oneOfName(t))
		}
		if len(returns) > 0 {
			return refusalf("Returns[%s] is given, but the handler returns %s, which is not an interface: Returns declares what an interface return may hold", returns[0].t, t)
		}
		return nil
	}
	if len(returns) == 0 {
		return refusalf("the handler returns %s, an interface, and the route has no Returns: declare each type it may return with Returns[T](), so the API description has its statuses and a wrong type is refused now and not answered with a 500", t)
	}
	var bad mistakes // of the declared types, each read though an earlier one is refused
	for _, r := range returns {
		rt := r.t
		switch {
		case rt.Kind() == reflect.Interface:
			return refusalf("Returns[%s] names an interface; declare the concrete types the handler returns", rt)
		case isOneOf(rt):
			return refusalf("Returns[%s] names a OneOf; make the %s the handler's return type, which needs no Returns", rt, oneOfName(rt))
		case rt.Kind() == reflect.Pointer:
			return refusalf("Returns[%s] names a pointer; declare %s, which the handler may return by value or by pointer", rt, rt.Elem())
		case !reflect.PointerTo(rt).Implements(t):
			return refusalf("Returns[%s]: %s does not implement %s, the type the handler returns", rt, rt, t)
		}
		p, err := a.compileOutput(rt)
		if err != nil {
			bad.addNew(reworded(err, func(msg string) string { return fmt.Sprintf("Returns[%s]: %s", rt, msg) }))
			continue
		}
		if p.wk >= wrapStream && method == "HEAD" {
			return refusalf("Returns[%s]: a HEAD route cannot return a stream: its answer has no body to stream", rt)
		}
		out.variants = append(out.variants, r.make(p))
	}
	return bad.err()
}

// nameRoute gives every plan of the output, the variants of a OneOf and the types declared with
// Returns included, the label of its route, which the logged 500 of an empty Location names.
func (p *outPlan) nameRoute(label string) {
	p.route = label
	for i := range p.variants {
		p.variants[i].plan.nameRoute(label)
	}
	for i := range p.alts {
		p.alts[i].plan.nameRoute(label)
	}
}

// setsStatus reports whether the handler can answer with a status of its own choosing: it returns
// a Bytes or a Stream, alone, in a OneOf or among the types of its Returns.
func (p *outPlan) setsStatus() bool {
	return p.wk == wrapBytes || p.wk == wrapStream ||
		slices.ContainsFunc(p.alts, func(al alt) bool { return al.plan.setsStatus() }) ||
		slices.ContainsFunc(p.variants, func(v variant) bool { return v.plan.setsStatus() })
}

// write answers with the value at src, a *T of the type the plan was compiled for. ctx is the
// context the handler received, which a stream's function receives too.
func (p *outPlan) write(a *App, ex *engine.Exchange, src unsafe.Pointer, ctx context.Context) {
	if p.ptr && *(*unsafe.Pointer)(src) == nil {
		// return nil, nil: a forgotten not-found would be a 200 with a body of null, which a client
		// reads as success (design review 2026-12-06 item 60).
		a.internalError(ex, refusalf("the handler returned a nil pointer and no error: return a value, or an error such as bites.NotFound(...) when there is nothing to return"))
		return
	}
	if p.alts != nil {
		p.writeOneOf(a, ex, src, ctx)
		return
	}
	if p.wk == wrapFile {
		p.writeFile(a, ex, src, ctx)
		return
	}
	if p.hasETag && (*ETag)(unsafe.Add(src, p.etagOff)).kind != etagNone {
		p.writeTagged(a, ex, src)
		return
	}
	if p.wk >= wrapStream {
		p.writeStream(a, ex, src, ctx)
		return
	}
	status := 200
	if p.wk != wrapNone {
		status = wrapStatus[p.wk]
		if p.hasLoc && !p.locationOK(a, ex, src) {
			return
		}
	}
	raw := p.wk == wrapText || p.wk == wrapBytes
	ctype := "text/plain; charset=utf-8"
	if p.wk == wrapBytes {
		var err error
		if status, err = p.ownStatus(src); err != nil {
			a.internalError(ex, err)
			return
		}
		ctype = *(*string)(unsafe.Add(src, p.ctOff))
		if !validContentType(ctype) {
			a.internalError(ex, refusalf("a Bytes has the content type %q, which is not type/subtype", ctype))
			return
		}
	}
	r := ex.Respond(status)
	jsonType := true
	if p.wk != wrapNone {
		hdr := *(*Header)(unsafe.Add(src, p.hdrOff))
		jsonType = p.enc != nil || p.xenc != nil || raw
		if p.hasETag && len(hdr) > 0 && headerValue(hdr, "ETag") != "" {
			a.internalError(ex, errETagInHeader(p.wk))
			return
		}
		if err := writeHeaders(r, hdr, &jsonType); err != nil {
			a.internalError(ex, err)
			return
		}
		if p.hasAtt {
			writeAttachment(r, hdr, *(*string)(unsafe.Add(src, p.attOff)))
		}
		if p.hasLoc {
			if loc := *(*string)(unsafe.Add(src, p.locOff)); loc != "" {
				r.Header("Location", loc)
			}
		}
		if !a.writeCookies(ex, r, *(*[]SetCookie)(unsafe.Add(src, p.cookOff))) {
			return
		}
	}
	if raw {
		if jsonType {
			r.Header("Content-Type", ctype)
		}
		body := r.Body()
		if p.wk == wrapText {
			r.Reserve(len(*(*string)(unsafe.Add(src, p.bodyOff))))
			*body = append(*body, *(*string)(unsafe.Add(src, p.bodyOff))...)
		} else { // Bytes
			r.Reserve(len(*(*[]byte)(unsafe.Add(src, p.bodyOff))))
			*body = append(*body, *(*[]byte)(unsafe.Add(src, p.bodyOff))...)
		}
		return
	}
	if p.xenc != nil {
		p.writeXML(a, ex, r, src, jsonType)
		return
	}
	if p.enc == nil {
		return
	}
	if jsonType {
		r.SetJSON()
	}
	if h := p.sizeHint.Load(); h > 0 {
		r.Reserve(int(h))
	}
	body := r.Body()
	start := len(*body)
	nb, err := p.enc.Append(*body, unsafe.Add(src, p.bodyOff))
	if err != nil {
		a.internalError(ex, err)
		return
	}
	*body = nb
	p.noteSize(len(nb) - start)
}

// ownStatus is the status a Bytes or a Stream states for itself in its Status field: 200 for
// zero, and otherwise one that has a body.
func (p *outPlan) ownStatus(src unsafe.Pointer) (int, error) {
	st := *(*int)(unsafe.Add(src, p.statOff))
	if st == 0 {
		return 200, nil
	}
	if st < 200 || st > 599 || st == 204 || st == 304 {
		return 0, refusalf("%s has status %d; it must be a status that has a body, 200 to 599 except 204 and 304", aWrap(p.wk), st)
	}
	return st, nil
}

// mediaXML is the Content-Type of an XML answer (ADR 0120).
const mediaXML = "application/xml; charset=utf-8"

// writeXML writes the XML Body of an answer whose status and headers are written. ownType is
// false when the handler's Header gave a Content-Type of its own.
//
//go:noinline
func (p *outPlan) writeXML(a *App, ex *engine.Exchange, r *engine.Response, src unsafe.Pointer, ownType bool) {
	if ownType {
		r.Header("Content-Type", mediaXML)
	}
	if h := p.sizeHint.Load(); h > 0 {
		r.Reserve(int(h))
	}
	body := r.Body()
	start := len(*body)
	nb, err := p.xenc.Append(*body, unsafe.Add(src, p.bodyOff))
	if err != nil {
		a.internalError(ex, err)
		return
	}
	*body = nb
	p.noteSize(len(nb) - start)
}

// locationOK checks the Location of a redirect before anything is written: an empty one is a
// logged 500 naming the route, since a redirect names where to go. A Created and an Accepted send
// their Location only when they have one (ADR 0013). It reports whether the answer may go on.
func (p *outPlan) locationOK(a *App, ex *engine.Exchange, src unsafe.Pointer) bool {
	if !p.mustLoc || *(*string)(unsafe.Add(src, p.locOff)) != "" {
		return true
	}
	a.internalError(ex, refusalf("%s: %s has an empty Location: a redirect names where to go, so set Location", p.route, aWrap(p.wk)))
	return false
}

// aWrap is the Go name of a wrapper kind with its article, "an OK", "a Created", for a message.
func aWrap(k wrapKind) string {
	for _, w := range wrapperNames {
		if w.kind == k {
			name := strings.TrimSuffix(w.prefix, "[")
			if strings.ContainsRune("AEIOU", rune(name[0])) {
				return "an " + name
			}
			return "a " + name
		}
	}
	return "a value"
}

// errETagInHeader is the logged 500 of an OK, a Created or an Accepted that carries an ETag in its
// Header: the ETag field is the one place, so the tag is checked and answered with a 304.
func errETagInHeader(k wrapKind) error {
	return refusalf("%s has an ETag in its Header: give it in the ETag field, as bites.ETagOf(version), so it is checked and a GET is answered 304 when the client has it", aWrap(k))
}

// largeBody is the size from which a JSON body's length is remembered: the scratch's own buffer
// holds anything smaller.
const largeBody = 32 << 10

// noteSize keeps the hint near the length of the last body, written only when it moves by more
// than an eighth, so a route whose answers are alike does not write the shared word each time.
func (p *outPlan) noteSize(n int) {
	h := p.sizeHint.Load()
	want := int64(0)
	if n >= largeBody {
		want = int64(n + n/8)
	}
	if d := want - h; d > h/8 || -d > h/8 {
		p.sizeHint.Store(want)
	}
}

// writeHeaders writes a wrapper's Header in name order. The engine leaves out, and logs, the
// names it owns and those that are not tokens (engine.Response.Header), and a
// Content-Type of the handler's replaces the JSON one (jsonType is then cleared).
func writeHeaders(r *engine.Response, h Header, jsonType *bool) error {
	n := len(h)
	if n == 0 {
		return nil
	}
	if n == 1 {
		for k, vs := range h {
			if strings.EqualFold(k, "content-type") {
				*jsonType = false
			}
			for _, v := range vs {
				r.Header(k, v)
			}
		}
		return nil
	}
	var stack [8]string
	names := stack[:0]
	if n > len(stack) {
		names = make([]string, 0, n)
	}
	for k := range h {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		if strings.EqualFold(k, "content-type") {
			*jsonType = false
		}
		for _, v := range h[k] {
			r.Header(k, v)
		}
	}
	return nil
}
