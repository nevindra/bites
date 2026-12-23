package bites

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/wire"
	"github.com/nevindra/bites/internal/xmlcodec"
)

// An Input may have a Validate method (ADR 0021): the checks its tags cannot state, such as "end
// is after start". It runs after decoding has succeeded and before the handler, on the Input the
// framework holds, and the errors it returns are answered in the same 400 as decoding errors
// (ADR 0012):
//
//	func (in *CreateBooking) Validate() error {
//		if !in.Body.End.After(in.Body.Start) {
//			return bites.Invalid(&in.Body.End, "must be after body.start")
//		}
//		return nil
//	}
//
// Validate is declared on the pointer receiver, with the signature func() error; Registration
// refuses anything else. The pointer is what lets Invalid find the field it is given.

// FieldError is one located input error: where in the request, and what is wrong with it. It is
// what Invalid and InvalidAt return and what the 400 lists.
type FieldError struct {
	// Location is in wire names, never Go field names: body.name, query.limit, header.X-Token
	// (a header by the name its tag gives), body.items[2].qty. Invalid finds it from the field's
	// address; InvalidAt takes it as written.
	Location string
	// Message says what was expected. Write it as the framework's own are written: a short
	// sentence about the field, without the client's value in it.
	Message string
	// Rule is the machine-readable code a client branches on, written as the entry's "rule"
	// member; "" when there is none, and then the entry has no "rule". Set it with WithRule, which
	// checks the name.
	Rule string

	// What Invalid knows before the 400 is built: the address it was given, what that points to
	// (which tells a struct from its first field), and whether it was made by Invalid. An Invalid
	// is located when Validate returns, which sets Location.
	at   uintptr
	typ  reflect.Type
	made bool
}

// Error is "<location>: <message>", or, for an Invalid given no field of the Input, what to call
// instead.
func (e *FieldError) Error() string {
	if e.made && e.Location == "" {
		return "bites.Invalid was given a pointer that is not a field of the route's Input (" + e.Message + "): Invalid locates a field through the Input that Validate's pointer receiver points to, so a handler, a Provider or a middleware, which hold a copy, name the field with InvalidAt(\"body.end\", ...) instead"
	}
	return e.Location + ": " + e.Message
}

// WithRule returns a copy that also carries the rule code, written as the "rule" member of the
// entry in the 400: the string a client branches on, where Message is the text a person reads.
// Give it a stable snake_case name that says what is wrong:
//
//	return bites.InvalidAt("body.sku", "no such product").WithRule("unknown_sku")
//
// The name is 1 to 64 bytes, a lower-case letter first, then lower-case letters, digits and
// underscores, and it is not one of the framework's own codes (type, required, length, range,
// items, nonempty, positive, values, readonly, pattern, multiple, members, unique, format), which
// a client reads with bounds a custom check does not send. Any other name panics at this call. A
// second call replaces the first, and the receiver is not changed. On the value Invalid returned
// it keeps the address, so the field is still found.
func (e *FieldError) WithRule(rule string) *FieldError {
	if msg := ruleNameRefusal(rule); msg != "" {
		panic("FieldError.WithRule: " + msg + "\n\tcalled at " + callerWhere())
	}
	c := *e
	c.Rule = rule
	return &c
}

// ruleNameRefusal says why rule cannot be the code of a custom located error, or "" when it can.
func ruleNameRefusal(rule string) string {
	ok := rule != "" && len(rule) <= 64 && 'a' <= rule[0] && rule[0] <= 'z'
	for i := 0; ok && i < len(rule); i++ {
		c := rule[i]
		ok = 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '_'
	}
	if !ok {
		return fmt.Sprintf("%q is not a rule name: use 1 to 64 bytes of lower-case letters, digits and underscores, starting with a letter, such as \"unknown_sku\"", rule)
	}
	if slices.Contains(ruleCodes, any(rule)) {
		return fmt.Sprintf("%q is one of the framework's own rule codes, which a client reads with bounds a custom check does not send: give your own name, such as \"%s_invalid\"", rule, rule)
	}
	return ""
}

// InvalidAddress and InvalidMessage are how modules/config finds the field an Invalid was given in
// its own struct, which has no wire names to locate it by: the address Invalid was given and the
// message. They are not for application code; an application reads Location and Message.
func (e *FieldError) InvalidAddress() uintptr { return e.at }

// InvalidMessage returns the message; see InvalidAddress.
func (e *FieldError) InvalidMessage() string { return e.Message }

// Invalid is a located input error for the field field points to, from an Input's Validate method:
// the 400 lists it at the field's wire location (body.end, query.limit, body.lines[2].qty), as it
// lists the decoder's own, so the location cannot drift from the field's name. The message is
// format, formatted with args as fmt.Sprintf does. Several are returned together with errors.Join,
// and the 400 lists each:
//
//	return errors.Join(
//		bites.Invalid(&in.Body.Start, "must be in the future"),
//		bites.Invalid(&in.Body.End, "must be after body.start"),
//	)
//
// field must point into the Input Validate's receiver points to. A handler, a Provider or a
// middleware holds a copy of a value, not that Input, so a pointer it gives is not found: the
// request is then answered 500 with the reason logged. They use InvalidAt.
//
// modules/config's Validate returns the same error and finds the setting by the address of field in
// the struct Load filled (the error's InvalidAddress and InvalidMessage methods).
func Invalid[F any](field *F, format string, args ...any) *FieldError {
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	return &FieldError{Message: msg, at: uintptr(unsafe.Pointer(field)), typ: reflect.TypeFor[F](), made: true}
}

// InvalidAt is a located input error by its wire location (body.sku, query.limit), for a handler,
// a Provider or a middleware that finds a field wrong only after a lookup (a product that does not
// exist): found anywhere in the returned error's tree, it makes the answer the 400 that lists it,
// as from Validate. The message is format, formatted with args as fmt.Sprintf does.
func InvalidAt(location, format string, args ...any) *FieldError {
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	return &FieldError{Location: location, Message: msg}
}

// collectFieldErrors adds every located error found in err's tree (errors.Join, and fmt.Errorf with
// several %w, are trees) to errs, within the cap of ADR 0012, and reports how many it found and
// whether the tree holds an Invalid that was never located, which is a mistake of the code.
func collectFieldErrors(errs *jsoncodec.Errors, err error) (n int, lost bool) {
	switch e := err.(type) {
	case nil:
		return 0, false
	case *FieldError:
		if e == nil {
			return 0, false
		}
		if e.made && e.Location == "" {
			return 0, true
		}
		addRule(errs, e.Location, e.Message, e.Rule, 0, 0)
		return 1, false
	case interface{ Unwrap() []error }:
		for _, c := range e.Unwrap() {
			k, l := collectFieldErrors(errs, c)
			n, lost = n+k, lost || l
		}
		return n, lost
	case interface{ Unwrap() error }:
		return collectFieldErrors(errs, e.Unwrap())
	}
	return 0, false
}

// answerLocated answers err with the 400 of ADR 0012 when its tree holds a located error, and
// reports whether it did. A tree that holds an Invalid that was never located is not answered
// here: the caller answers it as an error with no status, a 500 whose log line says why.
func (a *App) answerLocated(exch *engine.Exchange, err error) bool {
	st := getState()
	defer putState(st)
	if n, lost := collectFieldErrors(&st.errs, err); n == 0 || lost {
		return false
	}
	invalidInput(exch, &st.errs)
	return true
}

// answerInvalid answers the error Validate returned. Field errors are the 400 of ADR 0012; an
// error with none in it is not a located input error, so it is answered as a handler's error
// would be (ADR 0049): the status it carries, or a 500 with no message, logged.
func (a *App) answerInvalid(exch *engine.Exchange, err error) {
	if !a.answerLocated(exch, err) {
		a.answerError(exch, err)
	}
}

var errorType = reflect.TypeFor[error]()

// validateOf looks for a Validate method on the Input type t and checks it (ADR 0021). It
// reports whether the Input has a usable one: func() error on the pointer receiver.
func validateOf(t reflect.Type) (bool, error) {
	label := inputLabel(t)
	if m, ok := t.MethodByName("Validate"); ok {
		if mt := m.Type; mt.NumIn() != 1 || mt.NumOut() != 1 || mt.Out(0) != errorType {
			return false, refusalf("%s has a Validate method of type %s; it must be func() error on the pointer receiver, func (in *%s) Validate() error", label, trimRecv(mt), label)
		}
		return false, refusalf("%s.Validate has a value receiver, so it would run on a copy, and bites.Invalid(&in.Field, ...) would point into the copy: declare it func (in *%s) Validate() error", label, label)
	}
	if m, ok := reflect.PointerTo(t).MethodByName("Validate"); ok {
		if mt := m.Type; mt.NumIn() != 1 || mt.NumOut() != 1 || mt.Out(0) != errorType {
			return false, refusalf("%s has a Validate method of type %s; it must be func() error, so that it runs after decoding and reports its errors with Invalid", label, trimRecv(mt))
		}
		return true, nil
	}
	return false, nil
}

// validatorOf is the Validate of the Input type In as a function the route calls with the Input
// it holds, or nil when In has none: it runs the method and locates each Invalid it returns.
// Found once at Registration, it is a plain call per request, with no interface to box the
// Input in (ADR 0021, ADR 0003).
func validatorOf[In any](p *inputPlan) func(*In) error {
	if !p.validates {
		return nil
	}
	m, _ := reflect.PointerTo(reflect.TypeFor[In]()).MethodByName("Validate")
	fn := m.Func.Interface().(func(*In) error)
	return func(in *In) error {
		before := uintptr(unsafe.Pointer(in))
		err := fn(in)
		if noError(err) {
			return nil
		}
		if err != nil {
			after := uintptr(unsafe.Pointer(in))
			p.locate(err, before, after, unsafe.Pointer(in))
			if before != after && hasUnlocated(err) {
				// The goroutine's stack moved more than once during Validate, so a field address
				// captured between growths matched neither before nor after. Re-run on a heap
				// copy whose address cannot move while Validate runs.
				heapIn := new(In)
				*heapIn = *in
				if err2 := fn(heapIn); err2 != nil {
					base := uintptr(unsafe.Pointer(heapIn))
					p.locate(err2, base, base, unsafe.Pointer(heapIn))
					return err2
				}
			}
		}
		return err
	}
}

// noError reports whether err is a typed nil *FieldError, or an errors.Join of nothing else,
// which a Validate returns by accident (var e *FieldError; return e): no error.
func noError(err error) bool {
	switch e := err.(type) {
	case nil:
		return true
	case *FieldError:
		return e == nil
	case interface{ Unwrap() []error }:
		cs := e.Unwrap()
		return len(cs) > 0 && !slices.ContainsFunc(cs, func(c error) bool { return !noError(c) })
	}
	return false
}

// hasUnlocated reports whether err's tree still holds an Invalid whose Location was not found.
func hasUnlocated(err error) bool {
	switch e := err.(type) {
	case nil:
		return false
	case *FieldError:
		return e != nil && e.made && e.Location == ""
	case interface{ Unwrap() []error }:
		for _, c := range e.Unwrap() {
			if hasUnlocated(c) {
				return true
			}
		}
	case interface{ Unwrap() error }:
		return hasUnlocated(e.Unwrap())
	}
	return false
}

// fieldSpot is a field of the Input at a fixed place: its offset from the Input, its type, and its
// wire location. A slice member also names its element's spots, for a pointer into its backing
// array.
type fieldSpot struct {
	off   uintptr
	typ   reflect.Type
	loc   string
	elem  *spotGroup // a slice: the spots of one element, offsets from the element, locations relative to the element
	elemT reflect.Type
}

// spotGroup holds the relative spots of a slice's element type, shared across all slices of that
// element type so recursive structs build a finite graph in O(types) instead of O(B^depth).
type spotGroup struct {
	spots    []fieldSpot
	hasSlice bool
}

// locate sets the location of each Invalid in err's tree that points into the Input. The goroutine's
// stack may have moved while Validate ran, so the address is tried against the Input's place before
// the call and after it. in is the Input after the call.
func (p *inputPlan) locate(err error, before, after uintptr, in unsafe.Pointer) {
	switch e := err.(type) {
	case *FieldError:
		if e == nil || !e.made || e.Location != "" {
			return
		}
		for _, base := range [2]uintptr{after, before} {
			if loc, ok := findSpot(p.spots, base, e.at, e.typ, in, 0); ok {
				e.Location = loc
				return
			}
		}
	case interface{ Unwrap() []error }:
		for _, c := range e.Unwrap() {
			p.locate(c, before, after, in)
		}
	case interface{ Unwrap() error }:
		p.locate(e.Unwrap(), before, after, in)
	}
}

// findSpot finds the spot at address at whose type is typ, base being where the spots' offsets
// count from, and mem where the values are read now (a slice's backing array).
func findSpot(spots []fieldSpot, base, at uintptr, typ reflect.Type, mem unsafe.Pointer, depth int) (string, bool) {
	if depth > 64 {
		return "", false
	}
	// A slice's elements are elsewhere in memory, below or above base, so a pointer below base is
	// still looked for in them.
	if at >= base {
		rel := at - base
		for i := range spots {
			s := &spots[i]
			if rel == s.off && s.typ == typ {
				return s.loc, true
			}
		}
	}
	for i := range spots {
		s := &spots[i]
		if s.elemT == nil {
			continue
		}
		h := (*sliceHeader)(unsafe.Add(mem, s.off))
		size := s.elemT.Size()
		if h.len == 0 || size == 0 || at < uintptr(h.data) || at >= uintptr(h.data)+uintptr(h.len)*size {
			continue
		}
		idx := (at - uintptr(h.data)) / size
		elemAt := uintptr(h.data) + idx*size
		loc := s.loc + "[" + strconv.Itoa(int(idx)) + "]"
		if at == elemAt && typ == s.elemT {
			return loc, true
		}
		if s.elem != nil {
			if sub, ok := findSpot(s.elem.spots, elemAt, at, typ, unsafe.Add(h.data, idx*size), depth+1); ok {
				return loc + sub, true
			}
		}
	}
	for i := range spots {
		s := &spots[i]
		if s.elem == nil || !s.elem.hasSlice {
			continue
		}
		h := (*sliceHeader)(unsafe.Add(mem, s.off))
		size := s.elemT.Size()
		if h.len == 0 || size == 0 {
			continue
		}
		for idx := range h.len {
			elemPtr := unsafe.Add(h.data, uintptr(idx)*size)
			if sub, ok := findSpot(s.elem.spots, uintptr(elemPtr), at, typ, elemPtr, depth+1); ok {
				return s.loc + "[" + strconv.Itoa(idx) + "]" + sub, true
			}
		}
	}
	return "", false
}

type sliceHeader struct {
	data unsafe.Pointer
	len  int
	cap  int
}

// spotsOf lists the fields of the Input at fixed places, with their wire locations: every text
// value, every Form member, and the Body with its members, through nested structs and into the
// elements of slices. It runs at Registration for an Input that has a Validate.
func (c *compiler) spotsOf(p *inputPlan) []fieldSpot {
	var out []fieldSpot
	addTextSpots := func(s *textSection) {
		for _, f := range s.fields {
			sp := fieldSpot{off: s.off + f.off, typ: f.ft, loc: f.loc}
			list := f.list >= 0 || f.csv
			if list && !f.hasFlag {
				sp.elemT = f.sliceT.Elem()
			}
			out = append(out, sp)
			if list && f.hasFlag {
				out = append(out, fieldSpot{off: s.off + f.listOff, typ: f.sliceT, loc: f.loc, elemT: f.sliceT.Elem()})
			}
		}
	}
	for _, s := range []*textSection{p.path, p.query, p.header, p.cookie} {
		if s == nil {
			continue
		}
		addTextSpots(s)
	}
	out = sectionSpots(out, p.inT, 0)
	b := p.body
	if b == nil {
		return out
	}
	switch b.kind {
	case bodyForm, bodyMultipart:
		out = append(out, fieldSpot{off: b.off, typ: fieldTypeAt(p.inT, b.off), loc: "form"})
		addTextSpots(b.form)
	case bodyBytes, bodyUpload, bodyReader:
		out = append(out, fieldSpot{off: b.off, typ: fieldTypeAt(p.inT, b.off), loc: "body"})
	case bodyXML:
		bt := fieldTypeAt(p.inT, b.off)
		if b.opt && bt != nil {
			out = append(out, fieldSpot{off: b.off, typ: bt, loc: "body"})
			_, elem, _, _ := wire.PresenceOf(bt)
			bt = elem
		}
		if sh, err := xmlcodec.Describe(bt, xmlcodec.Options{}); err == nil {
			out = append(out, fieldSpot{off: b.off, typ: bt, loc: "body"})
			out = xmlSpots(out, sh, b.off, "body", map[reflect.Type]*spotGroup{})
		}
	case bodyJSON:
		t := p.inT
		bt := fieldTypeAt(t, b.off)
		if b.opt && bt != nil {
			out = append(out, fieldSpot{off: b.off, typ: bt, loc: "body"})
			_, elem, _, _ := wire.PresenceOf(bt)
			bt = elem
		}
		if bt != nil {
			out = c.jsonSpots(out, bt, b.off, "body", map[reflect.Type]*spotGroup{}, 0)
		}
	case bodyRaw:
		bt := fieldTypeAt(p.inT, b.off)
		out = append(out, fieldSpot{off: b.off, typ: bt, loc: "body"})
		switch {
		case bt == nil:
		case b.xdec != nil:
			if sh, err := xmlcodec.Describe(bt.Field(0).Type, xmlcodec.Options{}); err == nil {
				out = append(out, fieldSpot{off: b.off + b.valOff, typ: bt.Field(0).Type, loc: "body"})
				out = xmlSpots(out, sh, b.off+b.valOff, "body", map[reflect.Type]*spotGroup{})
			}
		default:
			out = c.jsonSpots(out, bt.Field(0).Type, b.off+b.valOff, "body", map[reflect.Type]*spotGroup{}, 0)
		}
	}
	return out
}

// sectionSpots adds the embedded structs of the Input whose fields all come from one source, at
// that source (query, header, body): Invalid(&in.Paging, ...) is located there. One that holds
// fields of several sources has no one location, and an Invalid on it is not found.
func sectionSpots(out []fieldSpot, t reflect.Type, base uintptr) []fieldSpot {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.Anonymous || f.Type.Kind() != reflect.Struct || !holdsSources(f.Type) {
			continue
		}
		if at := sourcesOf(f.Type); len(at) == 1 {
			out = append(out, fieldSpot{off: base + f.Offset, typ: f.Type, loc: at[0]})
		}
		out = sectionSpots(out, f.Type, base+f.Offset)
	}
	return out
}

// sourcesOf names the sources the fields of an embedded struct read, each once.
func sourcesOf(t reflect.Type) []string {
	var out []string
	add := func(s string) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for i := range t.NumField() {
		f := t.Field(i)
		switch {
		case f.Name == "Body":
			add("body")
		case f.Name == "Form":
			add("form")
		}
		for _, k := range sourceKeys {
			if _, ok := f.Tag.Lookup(k); ok {
				add(k)
			}
		}
		if f.Anonymous && f.Type.Kind() == reflect.Struct && holdsSources(f.Type) {
			for _, s := range sourcesOf(f.Type) {
				add(s)
			}
		}
	}
	return out
}

// fieldTypeAt is the type of the field of t at offset off, through embedded structs.
func fieldTypeAt(t reflect.Type, off uintptr) reflect.Type {
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Offset == off && (f.Name == "Body" || f.Name == "Form") {
			return f.Type
		}
		if f.Type.Kind() == reflect.Struct && off >= f.Offset && off < f.Offset+f.Type.Size() && f.Anonymous {
			if r := fieldTypeAt(f.Type, off-f.Offset); r != nil {
				return r
			}
		}
	}
	return nil
}

// jsonSpots adds the spots of a JSON value of type t at off, located as loc: the value itself, and
// its members by their json names, the way the codec names them. Slice element graphs are memoized
// by element type in memo so branching recursive structs stay O(types) instead of O(B^depth).
func (c *compiler) jsonSpots(out []fieldSpot, t reflect.Type, off uintptr, loc string, memo map[reflect.Type]*spotGroup, depth int) []fieldSpot {
	out = append(out, fieldSpot{off: off, typ: t, loc: loc})
	if depth > 64 {
		return out
	}
	inner := t
	if k, elem, vOff, _ := wire.PresenceOf(t); k != wire.None {
		out = c.jsonSpots(out, elem, off+vOff, loc, memo, depth+1)
		return out
	}
	switch inner.Kind() {
	case reflect.Slice:
		if inner == bytesType || implementsText(inner) {
			return out
		}
		et := inner.Elem()
		last := &out[len(out)-1]
		last.elemT = et
		g := memo[et]
		if g == nil {
			g = &spotGroup{}
			memo[et] = g
			g.spots = c.jsonSpots(nil, et, 0, "", memo, depth+1)[1:]
			for i := range g.spots {
				if g.spots[i].elemT != nil {
					g.hasSlice = true
					break
				}
			}
		}
		last.elem = g
	case reflect.Array:
		if implementsText(inner) || reflect.PointerTo(inner).Implements(jsonUnmarshalerType) || inner.Elem().Kind() == reflect.Uint8 {
			return out
		}
		elemSize := inner.Elem().Size()
		for i := range inner.Len() {
			out = c.jsonSpots(out, inner.Elem(), off+uintptr(i)*elemSize, loc+"["+strconv.Itoa(i)+"]", memo, depth+1)
		}
	case reflect.Struct:
		sh, err := jsoncodec.Describe(inner, jsoncodec.Options{Names: c.a.naming, Formats: c.a.formats, AllowUnknown: true}, jsoncodec.Decoding)
		if err != nil {
			return out
		}
		switch sh.Kind {
		case jsoncodec.KindStruct:
			var addInlined func(st reflect.Type, base uintptr)
			addInlined = func(st reflect.Type, base uintptr) {
				for i := range st.NumField() {
					if f := st.Field(i); jsoncodec.Inlined(f) {
						out = append(out, fieldSpot{off: base + f.Offset, typ: f.Type, loc: loc})
						addInlined(f.Type, base+f.Offset)
					}
				}
			}
			addInlined(inner, off)
			for _, f := range sh.Fields {
				out = c.jsonSpots(out, f.Type, off+f.Offset, loc+"."+f.Name, memo, depth+1)
			}
		case jsoncodec.KindUnion:
			for _, f := range sh.Fields {
				out = c.jsonSpots(out, f.Type, off+f.Offset, loc, memo, depth+1)
			}
		}
	}
	return out
}

// xmlSpots adds the spots of the members of an XML struct at off, located as the XML codec locates
// them: body.Qty, body.@id, body.Line[1].SKU (ADR 0120).
func xmlSpots(out []fieldSpot, sh *xmlcodec.Shape, off uintptr, loc string, memo map[reflect.Type]*spotGroup) []fieldSpot {
	for _, m := range sh.Members {
		mloc := loc + "." + m.Loc
		if m.Text {
			mloc = loc
		}
		at := off + m.Offset
		switch {
		case m.Group:
			out = xmlSpots(out, m.Struct, off, mloc, memo)
			continue
		case m.List:
			sp := fieldSpot{off: at, typ: m.Field, loc: mloc, elemT: m.Value}
			if m.Struct != nil {
				g := memo[m.Value]
				if g == nil {
					g = &spotGroup{}
					memo[m.Value] = g
					g.spots = xmlSpots(nil, m.Struct, 0, "", memo)
					for i := range g.spots {
						if g.spots[i].elemT != nil {
							g.hasSlice = true
							break
						}
					}
				}
				sp.elem = g
			}
			out = append(out, sp)
			continue
		}
		out = append(out, fieldSpot{off: at, typ: m.Field, loc: mloc})
		if k, _, vOff, _ := wire.PresenceOf(m.Field); k == wire.Optional {
			at += vOff
			out = append(out, fieldSpot{off: at, typ: m.Value, loc: mloc})
		}
		if m.Struct != nil {
			out = xmlSpots(out, m.Struct, at, mloc, memo)
		}
	}
	return out
}

// trimRecv prints a method's type without its receiver: func() string.
func trimRecv(mt reflect.Type) string {
	in := make([]reflect.Type, 0, mt.NumIn())
	for i := 1; i < mt.NumIn(); i++ {
		in = append(in, mt.In(i))
	}
	out := make([]reflect.Type, mt.NumOut())
	for i := range out {
		out[i] = mt.Out(i)
	}
	return reflect.FuncOf(in, out, mt.IsVariadic()).String()
}

var cleanNestedValidate sync.Map // reflect.Type -> struct{}

// nestedRule is a type below a Body or a Form that has a Validate method, and where it is.
type nestedRule struct {
	path string
	t    reflect.Type
}

// nestedValidate returns each type below t that has a Validate method, with the Go path of the
// first place it is met. Only the Input's Validate runs, so one on a type nested in a Body or a
// Form would be skipped in silence (design review 2026-12-06 item 18). A type that decodes itself
// is not looked into: it reads its own value, Validate included if it wants.
func nestedValidate(t reflect.Type, path string) []nestedRule {
	if _, ok := cleanNestedValidate.Load(t); ok {
		return nil
	}
	seen := map[reflect.Type]bool{}
	var found []nestedRule
	nestedValidateWalk(t, path, seen, &found)
	if len(found) == 0 {
		for u := range seen {
			cleanNestedValidate.Store(u, struct{}{})
		}
	}
	return found
}

func nestedValidateWalk(t reflect.Type, path string, seen map[reflect.Type]bool, found *[]nestedRule) {
	if seen[t] {
		return
	}
	if _, ok := cleanNestedValidate.Load(t); ok {
		return
	}
	seen[t] = true
	if k, elem, _, _ := wire.PresenceOf(t); k != wire.None {
		nestedValidateWalk(elem, path, seen, found)
		return
	}
	if selfDecodes(t) {
		return
	}
	if t.Kind() != reflect.Pointer && hasValidate(t) {
		*found = append(*found, nestedRule{path, t})
		return
	}
	switch t.Kind() {
	case reflect.Pointer:
		nestedValidateWalk(t.Elem(), path, seen, found)
	case reflect.Slice, reflect.Array:
		nestedValidateWalk(t.Elem(), path+"[]", seen, found)
	case reflect.Map:
		nestedValidateWalk(t.Elem(), path+"[key]", seen, found)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() && !f.Anonymous {
				continue
			}
			nestedValidateWalk(f.Type, path+"."+f.Name, seen, found)
		}
	}
}

// selfDecodes reports whether a JSON Body of type t is read by a method of t's own.
func selfDecodes(t reflect.Type) bool {
	return t.Kind() != reflect.Interface && (reflect.PointerTo(t).Implements(jsonUnmarshalerType) || reflect.PointerTo(t).Implements(textUnmarshalerType))
}

// hasValidate reports whether a type has a Validate method of any kind, which nothing would call
// on a Body or a Form.
func hasValidate(t reflect.Type) bool {
	if _, ok := t.MethodByName("Validate"); ok {
		return true
	}
	_, ok := reflect.PointerTo(t).MethodByName("Validate")
	return ok
}

// checkLocations logs, as a mistake of the code, each InvalidAt location in err that the route's
// Input does not have (ADR 0012): the 400 still lists it, so the client is answered, but a test
// through bitetest fails on the line with mistake=true. It runs on the error path only and finds
// nothing in an error that holds no located error.
func (r *wireRoute) checkLocations(a *App, err error) {
	var walk func(error)
	walk = func(err error) {
		switch e := err.(type) {
		case nil:
		case *FieldError:
			if e != nil && !e.made && r.lacks(a, e.Location) {
				a.log.Error("bites: InvalidAt was given a location the route's Input does not have; the 400 lists it, but no client can find that field: use a location of the Input (body.sku, query.limit, path.id), as WriteWireTable prints them",
					"location", e.Location, "route", r.method+" "+r.pattern, "mistake", true)
			}
		case interface{ Unwrap() []error }:
			for _, c := range e.Unwrap() {
				walk(c)
			}
		case interface{ Unwrap() error }:
			walk(e.Unwrap())
		}
	}
	walk(err)
}
