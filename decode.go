package bites

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/wire"
	"github.com/nevindra/bites/internal/xmlcodec"
)

// reqState is the list of input errors one request collects. It is pooled because the JSON
// codec keeps the list it is given in its own pooled state, which makes a list on the stack
// escape; it never reaches user code (ADR 0008).
type reqState struct{ errs jsoncodec.Errors }

var statePool = sync.Pool{New: func() any { return new(reqState) }}

func getState() *reqState { return statePool.Get().(*reqState) }

func putState(st *reqState) {
	st.errs.Reset()
	statePool.Put(st)
}

// addError records one input error, within the shared cap of ADR 0012.
func addError(errs *jsoncodec.Errors, loc, msg string) { addRule(errs, loc, msg, "", 0, 0) }

// addRule is addError with the rule code of ADR 0012 and, for "length" and "range", its bounds.
func addRule(errs *jsoncodec.Errors, loc, msg, rule string, lo, hi int64) {
	if len(errs.List) >= maxErrors {
		errs.Truncated = true
		return
	}
	errs.List = append(errs.List, jsoncodec.FieldError{Location: loc, Message: msg, Rule: rule, Min: lo, Max: hi})
}

// full reports that errs already lists as many errors as a 400 does, and marks it cut short. A
// caller asks before it builds the location and the message of one more, so what a request full
// of mistakes costs stops growing at the cap.
func full(errs *jsoncodec.Errors) bool {
	if len(errs.List) < maxErrors {
		return false
	}
	errs.Truncated = true
	return true
}

// addRequired records a member the request did not send.
func addRequired(errs *jsoncodec.Errors, loc string) {
	addRule(errs, loc, msgRequired, wire.RuleRequired, 0, 0)
}

// addText records the error a text decoder returned: its sentence and rule, or the generic
// sentence for an error that is not the wire's own.
func addText(errs *jsoncodec.Errors, loc string, err error) {
	var te *wire.TextError
	if errors.As(err, &te) {
		if te.Float || te.Format != "" {
			if len(errs.List) >= maxErrors {
				errs.Truncated = true
				return
			}
			errs.List = append(errs.List, jsoncodec.FieldError{Location: loc, Message: te.Error(), Rule: te.Rule, Min: te.Min, Float: te.Float, MinF: te.MinF, MaxF: te.MaxF, ExMin: te.ExMin, ExMax: te.ExMax, Format: te.Format})
			return
		}
		addRule(errs, loc, te.Error(), te.Rule, te.Min, te.Max)
		return
	}
	addRule(errs, loc, "expected a valid value", wire.RuleType, 0, 0)
}

const (
	msgRequired  = "required"
	msgRepeated  = "sent more than once"
	msgEscape    = "expected a valid percent-encoded value"
	msgUTF8      = "expected valid UTF-8 text"
	msgEmptyKey  = "a query parameter with no name is not accepted"
	msgNested    = "nested too deeply"
	msgUnsupport = "expected a JSON content type"
)

func (p *inputPlan) hasSources() bool {
	return p.path != nil || p.query != nil || p.header != nil || p.cookie != nil || p.body != nil
}

func needState(st *reqState) *reqState {
	if st == nil {
		return getState()
	}
	return st
}

// decode fills the Input at in from the request, in the order of ADR 0048: path, query, header,
// cookie, then the body. Every mistake is collected and answered as one 400; the exceptions are
// the ones about the request's form (415, 413, 408), which are answered at once. It reports
// whether the handler should run.
func (p *inputPlan) decode(a *App, ex *engine.Exchange, ps *router.Params, in unsafe.Pointer, cfg *routeConfig) bool {
	if !p.hasSources() {
		return true
	}
	head := ex.Head()
	var slab *wire.Slab
	if p.needsSlab {
		slab = ex.Slab()
	} else {
		slab = ex.SlabIfUsed() // a zero slab: plain numbers are parsed where they lie, an escape or an error falls back to the heap
	}
	var st *reqState
	if s := p.path; s != nil {
		st = decodePath(s, ps, in, slab, st)
	}
	if s := p.query; s != nil {
		st = decodeQuery(s, head.RawQuery, in, slab, st)
	}
	if s := p.header; s != nil {
		st = decodeHeaders(s, head, in, slab, st)
		if p.ifMatch != nil {
			p.armIfMatch(in, slab)
		}
	}
	if s := p.cookie; s != nil {
		st = decodeCookies(s, head, in, slab, st)
	}
	if b := p.body; b != nil {
		var ok bool
		ok, st = b.read(a, ex, in, st, cfg)
		if !ok {
			if st != nil {
				putState(st)
			}
			return false
		}
	}
	if st != nil {
		hasErr := len(st.errs.List) > 0
		if hasErr {
			invalidInput(ex, &st.errs)
		}
		putState(st)
		return !hasErr
	}
	return true
}

// Each section is decoded in a function of its own, never inlined: a textRun is a couple of
// hundred bytes of counters, and four of them in one frame would push every request's deepest
// call past the 2 KiB a goroutine starts with. A connection whose stack has grown keeps the bigger
// stack while it idles, which is memory per idle connection, a guarded axis (ADR 0003, ADR 0005).

//go:noinline
func decodePath(s *textSection, ps *router.Params, in unsafe.Pointer, slab *wire.Slab, st *reqState) *reqState {
	r := textRun{sec: s, base: unsafe.Add(in, s.off), slab: slab, st: st, phase: 1}
	for pi := 0; pi < ps.N && pi < len(s.pathMap); pi++ {
		if idx := s.pathMap[pi]; idx >= 0 { // -1: a wildcard of the Router's prefix this section does not read
			r.offer(idx, ps.Values[pi])
		}
	}
	return r.st
}

//go:noinline
func decodeQuery(s *textSection, raw []byte, in unsafe.Pointer, slab *wire.Slab, st *reqState) *reqState {
	r := textRun{sec: s, base: unsafe.Add(in, s.off), slab: slab, st: st}
	for r.phase = 0; r.phase < 2; r.phase++ {
		if r.phase == 0 && s.lists == 0 && s.maps == 0 {
			continue
		}
		wire.EachQuery(raw, r.queryPair)
	}
	r.finish()
	return r.st
}

//go:noinline
func decodeHeaders(s *textSection, head *h1.Request, in unsafe.Pointer, slab *wire.Slab, st *reqState) *reqState {
	r := textRun{sec: s, base: unsafe.Add(in, s.off), slab: slab, st: st}
	for r.phase = 0; r.phase < 2; r.phase++ {
		if r.phase == 0 && s.lists == 0 {
			continue
		}
		for i := range head.Headers {
			r.headerLine(&head.Headers[i])
		}
	}
	r.finish()
	return r.st
}

//go:noinline
func decodeCookies(s *textSection, head *h1.Request, in unsafe.Pointer, slab *wire.Slab, st *reqState) *reqState {
	r := textRun{sec: s, base: unsafe.Add(in, s.off), slab: slab, st: st}
	for r.phase = 0; r.phase < 2; r.phase++ {
		if r.phase == 0 && s.lists == 0 {
			continue
		}
		for i := range head.Headers {
			if h := &head.Headers[i]; equalFold(h.Name, "cookie") {
				r.cookieLine(h.Value)
			}
		}
	}
	r.finish()
	return r.st
}

// textRun walks one text section's source (the query, the headers, the cookies) and fills the
// Input. A list is filled in two passes so its backing array is made once, sized to what the
// request sent: the first pass counts, the second decodes (ADR 0003 counts that one allocation).
type textRun struct {
	sec    *textSection
	base   unsafe.Pointer
	slab   *wire.Slab
	st     *reqState
	phase  int
	seen   uint64
	dup    uint64
	counts [maxLists]int32
	filled [maxLists]int32
	bad    uint8 // lists whose Items bound failed: their values are not stored
	badEl  uint8 // lists with an item that did not decode, which Unique does not compare
	data   [maxLists]unsafe.Pointer
	mr     *mapRun // a Query's maps (ADR 0042), made at the first key of one
}

func (r *textRun) errList() *jsoncodec.Errors {
	if r.st == nil {
		r.st = getState()
	}
	return &r.st.errs
}

// refuseText is the 400 for the value of a path, query or form field that has a bad escape, or
// that decodes to bytes that are not UTF-8, as a JSON body's text must not be (ADR 0042). The
// field counts as sent, so it is not also reported missing. A header and a cookie are not
// checked, since Latin-1 bytes from real clients are legal there.
func (r *textRun) refuseText(f *textField, idx int, err error) {
	msg, rule := msgEscape, ""
	if err == nil {
		msg, rule = msgUTF8, wire.RuleType
	}
	r.seen |= uint64(1) << idx
	addRule(r.errList(), f.loc, msg, rule, 0, 0)
}

// offer hands the value raw to field idx. Percent-decoding goes into the slab, once.
func (r *textRun) offer(idx int, raw []byte) {
	f := &r.sec.fields[idx]
	if f.mapT != nil {
		r.mapBare(f, idx)
		return
	}
	if f.list >= 0 && r.phase == 0 {
		if r.sec.kind == secHeader {
			r.counts[f.list] += int32(countHeaderElems(raw))
		} else {
			r.counts[f.list]++
		}
		return
	}
	if r.phase == 0 {
		return
	}
	var s string
	switch r.sec.kind {
	case secPath:
		if r.sec.scalars && len(raw) > 0 && bytes.IndexByte(raw, '%') < 0 {
			s = unsafe.String(unsafe.SliceData(raw), len(raw)) // parsed by the decoder and not kept (ADR 0008)
			break
		}
		v, err := r.slab.Unescape(raw, false)
		if err != nil || !utf8.ValidString(v) {
			r.refuseText(f, idx, err)
			return
		}
		s = v
	case secQuery:
		if r.sec.scalars && len(raw) > 0 && bytes.IndexByte(raw, '%') < 0 && bytes.IndexByte(raw, '+') < 0 {
			s = unsafe.String(unsafe.SliceData(raw), len(raw)) // parsed by the decoder and not kept (ADR 0008)
			break
		}
		v, err := r.slab.Unescape(raw, true)
		if err != nil || !utf8.ValidString(v) {
			r.refuseText(f, idx, err)
			return
		}
		s = v
	case secForm:
		// The body is this request's own and nothing reads it again: decode where it lies.
		v, err := wire.UnescapeInPlace(raw, true)
		if err != nil || !utf8.ValidString(v) {
			r.refuseText(f, idx, err)
			return
		}
		s = v
	default:
		s = r.slab.Copy(bytes.TrimSpace(raw))
	}
	bit := uint64(1) << idx
	if f.list >= 0 && r.sec.kind == secHeader {
		// A header's list is its lines joined with commas (RFC 9110 section 5.3), so a repeated
		// line and a comma inside one line are the same list. Empty elements are ignored (section 5.6.1.2).
		for len(s) > 0 {
			part := s
			if j := strings.IndexByte(s, ','); j >= 0 {
				part, s = s[:j], s[j+1:]
			} else {
				s = ""
			}
			if part = strings.Trim(part, " \t"); part != "" {
				r.listItem(f, bit, part)
			}
		}
		return
	}
	if f.list < 0 {
		if r.seen&bit != 0 {
			if r.sec.kind == secCookie {
				// A browser sends two cookies of one name when one is set on / and one on /app
				// (RFC 6265 section 5.4): the first, the most specific path, is the value.
				return
			}
			if r.dup&bit == 0 {
				r.dup |= bit
				addError(r.errList(), f.loc, msgRepeated)
			}
			return
		}
		r.seen |= bit
		if f.csv {
			r.csv(f, s)
			return
		}
		if err := f.dec(unsafe.Add(r.base, f.off), s); err != nil {
			addText(r.errList(), f.loc, err)
		}
		return
	}
	r.listItem(f, bit, s)
}

// countHeaderElems is how many elements a header line holds as a list: its non-empty parts
// between commas, trimmed of spaces and tabs.
func countHeaderElems(raw []byte) int {
	n := 0
	for len(raw) > 0 {
		part := raw
		if j := bytes.IndexByte(raw, ','); j >= 0 {
			part, raw = raw[:j], raw[j+1:]
		} else {
			raw = nil
		}
		if len(bytes.Trim(part, " \t")) > 0 {
			n++
		}
	}
	return n
}

// listItem stores one element of a list field: the n-th value of a repeated key, or one element
// of a header's comma list.
func (r *textRun) listItem(f *textField, bit uint64, s string) {
	li := f.list
	if r.bad&(1<<li) != 0 {
		return
	}
	if r.filled[li] == 0 {
		n := int(r.counts[li])
		if f.items != nil && !f.items.OK(n) {
			// Counted before anything is allocated or decoded, so a long list costs nothing.
			r.bad |= 1 << li
			r.seen |= bit
			addRule(r.errList(), f.loc, f.items.Message, wire.RuleItems, int64(f.items.Min), int64(f.items.Max))
			return
		}
		// Grown in place: reflect.MakeSlice would also allocate the slice header it returns.
		v := reflect.NewAt(f.sliceT, unsafe.Add(r.base, f.listOff)).Elem()
		v.Grow(n)
		v.SetLen(n)
		r.data[li] = v.UnsafePointer()
		if f.hasFlag {
			*(*bool)(unsafe.Add(r.base, f.flagOff)) = true
		}
	}
	i := r.filled[li]
	r.filled[li]++
	r.seen |= bit
	if err := f.dec(unsafe.Add(r.data[li], uintptr(i)*f.elemSize), s); err != nil {
		r.badEl |= 1 << li
		errs := r.errList()
		n := len(errs.List)
		addText(errs, f.loc+"["+strconv.Itoa(int(i))+"]", err)
		// A query element with a comma in it is most often a client that wrote a list as one value.
		if r.sec.kind == secQuery && len(errs.List) > n && strings.IndexByte(s, ',') >= 0 {
			errs.List[n].Message += commaHint(strings.TrimPrefix(f.loc, "query."))
		}
	}
	if i+1 == r.counts[li] && r.badEl&(1<<li) == 0 {
		r.unique(f, r.data[li], int(i)+1)
	}
}

// commaHint is added to the refusal of an element that holds a comma, in a query list that is read
// from a repeated key. It names the field by its wire name and never holds what the client sent.
func commaHint(name string) string {
	return "; a list is read from a repeated key (?" + name + "=a&" + name + "=b); to read one comma-separated value, tag the field query:\"" + name + ",comma\""
}

// unique reports the first of the n items at data that repeats an earlier one, when the field's
// type says its items are distinct (ADR 0021). It is asked once the list is complete and every
// item decoded, since an item that failed is left as zero.
func (r *textRun) unique(f *textField, data unsafe.Pointer, n int) {
	if f.items == nil || f.items.Dup == nil {
		return
	}
	if i := f.items.Dup(data, n); i >= 0 {
		addRule(r.errList(), f.loc+"["+strconv.Itoa(i)+"]", wire.UniqueMessage, wire.RuleUnique, 0, 0)
	}
}

// csv fills a comma-separated list from its one value (ADR 0042): the commas are counted first,
// so the backing array is made once, as for a list of repeated keys, and the elements are cut
// from s without a []string in between. An empty value is an empty list, and an empty element
// is decoded as the empty string, not dropped. A header's elements are trimmed of spaces, as
// HTTP's list syntax allows around a comma.
func (r *textRun) csv(f *textField, s string) {
	n := 0
	if s != "" {
		n = strings.Count(s, ",") + 1
	}
	if f.items != nil && !f.items.OK(n) {
		addRule(r.errList(), f.loc, f.items.Message, wire.RuleItems, int64(f.items.Min), int64(f.items.Max))
		return
	}
	v := reflect.NewAt(f.sliceT, unsafe.Add(r.base, f.listOff)).Elem()
	v.Grow(n)
	v.SetLen(n)
	if f.hasFlag {
		*(*bool)(unsafe.Add(r.base, f.flagOff)) = true
	}
	data := v.UnsafePointer()
	bad := false
	for i := 0; i < n; i++ {
		part := s
		if j := strings.IndexByte(s, ','); j >= 0 {
			part, s = s[:j], s[j+1:]
		}
		if r.sec.kind == secHeader {
			part = strings.Trim(part, " \t")
		}
		if err := f.dec(unsafe.Add(data, uintptr(i)*f.elemSize), part); err != nil {
			bad = true
			addText(r.errList(), f.loc+"["+strconv.Itoa(i)+"]", err)
		}
	}
	if !bad {
		r.unique(f, data, n)
	}
}

// finish fills a field the request did not send from its default (ADR 0041) and reports the
// required ones with none (ADR 0041).
func (r *textRun) finish() {
	for i := range r.sec.fields {
		f := &r.sec.fields[i]
		if r.seen&(1<<i) != 0 {
			continue
		}
		if f.hasDef {
			// The default is text, decoded as a sent value would be: no value is shared between
			// requests and the type's own rules run once more (ADR 0041).
			if err := f.dec(unsafe.Add(r.base, f.off), f.def); err != nil {
				addText(r.errList(), f.loc, err)
			}
			continue
		}
		if f.required {
			addRequired(r.errList(), f.loc)
		}
	}
}

func (r *textRun) queryPair(key, value []byte) bool {
	var idx int
	var ok bool
	var name string
	kb, inSlab := key, false
	if bytes.IndexByte(key, '%') < 0 && bytes.IndexByte(key, '+') < 0 {
		if idx, ok = r.sec.lookup(key); !ok && r.sec.strict && r.phase == 1 {
			name = string(key)
		}
	} else if k, err := r.slab.Unescape(key, true); err == nil {
		kb, inSlab = unsafe.Slice(unsafe.StringData(k), len(k)), true
		idx, ok = r.sec.lookup(kb)
		name = k
	} else {
		if (r.sec.strict || r.sec.maps != 0) && r.phase == 1 {
			addError(r.errList(), "query", msgEscape)
		}
		return true
	}
	switch {
	case ok:
		r.offer(idx, value)
	case r.sec.maps != 0 && r.mapPair(kb, inSlab, value):
		// A member of a map, or a key meant for one and written wrongly (ADR 0042).
	case r.sec.strict && r.phase == 1 && !slices.Contains(r.sec.elsewhere, name):
		// Reported in the second pass only, so a list's count pass does not report it twice.
		// Past the cap the scan stops: the answer is a 400 already.
		if full(r.errList()) {
			return false
		}
		if len(kb) == 0 {
			addError(r.errList(), "query", msgEmptyKey)
			return true
		}
		// The key's name is the one thing echoed, cut to 64 bytes as a form's is (ADR 0012).
		key := clipKey(name)
		addError(r.errList(), "query."+key, r.sec.unknownQueryMessage(key))
	}
	return true
}

// headerLine matches a header field against the section's names without allocating: the name is
// lower-cased into a stack buffer and the map is looked up with it.
func (r *textRun) headerLine(h *h1.Header) {
	var buf [64]byte
	if len(h.Name) > len(buf) {
		// A name too long for the stack buffer is compared where it lies: a field may be declared
		// with one, and a client's long header must not cost an allocation.
		for idx, name := range r.sec.keys {
			if equalFold(h.Name, name) {
				r.offer(idx, h.Value)
				return
			}
		}
		return
	}
	for i, c := range h.Name {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf[i] = c
	}
	if idx, ok := r.sec.lookup(buf[:len(h.Name)]); ok {
		r.offer(idx, h.Value)
	}
}

// cookieLine reads one Cookie header: name=value pairs separated by semicolons, a value
// optionally in double quotes (RFC 6265). Values are not percent-decoded. The pair parsing is
// nextCookie, which Request.Cookie shares.
func (r *textRun) cookieLine(line []byte) {
	for len(line) > 0 {
		var name, val []byte
		var ok bool
		name, val, line, ok = nextCookie(line)
		if !ok {
			continue
		}
		if idx, found := r.sec.lookup(name); found {
			r.offer(idx, val)
		}
	}
}

// nextCookie takes the first name=value pair off a Cookie header's value and returns the rest
// after its semicolon. ok is false for a malformed pair (no '=', or an empty name), which the
// caller skips; rest is still where to go on from. White space (space, tab, CR, LF, VT, FF)
// around the pair is trimmed, and one pair of double quotes around the value is removed. It
// serves both the Cookie section (bytes) and Request.Cookie (a string), so the two cannot
// disagree on what a header holds.
func nextCookie[T ~string | ~[]byte](line T) (name, val, rest T, ok bool) {
	pair := line
	for i := 0; i < len(line); i++ {
		if line[i] == ';' {
			pair, rest = line[:i], line[i+1:]
			break
		}
	}
	if len(pair) == len(line) {
		rest = line[len(line):]
	}
	for len(pair) > 0 && isCookieSpace(pair[0]) {
		pair = pair[1:]
	}
	for len(pair) > 0 && isCookieSpace(pair[len(pair)-1]) {
		pair = pair[:len(pair)-1]
	}
	eq := -1
	for i := 0; i < len(pair); i++ {
		if pair[i] == '=' {
			eq = i
			break
		}
	}
	if eq <= 0 {
		return name, val, rest, false
	}
	name, val = pair[:eq], pair[eq+1:]
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		val = val[1 : len(val)-1]
	}
	return name, val, rest, true
}

func isCookieSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\v' || c == '\f'
}

func equalFold(b []byte, lower string) bool {
	if len(b) != len(lower) {
		return false
	}
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

// read reads the body and fills the Body section (ADR 0044). It reports false when it has
// already answered: 415, or the 413, 408 or 400 of a body that could not be read.
func (b *bodyPlan) read(a *App, ex *engine.Exchange, in unsafe.Pointer, st *reqState, cfg *routeConfig) (bool, *reqState) {
	if b.kind == bodyUpload {
		st = needState(st)
		return b.readUpload(a, ex, in, &st.errs, cfg), st
	}
	if b.kind == bodyReader {
		st = needState(st)
		return b.readBodyReader(a, ex, in, &st.errs, cfg), st
	}
	if b.kind == bodyMultipart {
		// The other sections are decoded first, and a mistake in one is answered before a byte of
		// the body is read (so a client that sent Expect: 100-continue never sends it).
		if st != nil && len(st.errs.List) > 0 {
			return true, st
		}
		return b.readMultipart(a, ex, in, st, cfg)
	}
	if b.xdec != nil {
		st = needState(st)
		return b.readXML(ex, in, &st.errs, cfg), st
	}
	head := ex.Head()
	if b.kind == bodyForm {
		return b.readForm(ex, in, st, cfg, a.limits.MaxFields)
	}
	hasBody := head.Chunked || head.ContentLength > 0
	if b.kind != bodyBytes {
		if !hasBody {
			if !b.opt {
				st = needState(st)
				addRequired(&st.errs, "body")
			}
			return true, st
		}
		if msg := jsonContentType(head); msg != "" {
			problem(ex, 415, msg)
			return false, st
		}
	} else if !hasBody && cfg.mounted {
		// A mounted handler that was sent no body gets the request as it was: a Content-Encoding
		// on it has nothing to decode, and net/http would not refuse it (ADR 0019).
		return true, st
	}
	body, err := ex.ReadBody(cfg.maxBody, cfg.bodyTimeout)
	if err != nil {
		var he *h1.Error
		if errors.As(err, &he) {
			problem(ex, he.Status, he.Reason)
		} else {
			problem(ex, 400, "")
		}
		return false, st
	}
	body, ok := decoded(ex, body, cfg)
	if !ok {
		return false, st
	}
	if b.kind != bodyBytes && len(body) == 0 {
		if !b.opt {
			st = needState(st)
			addRequired(&st.errs, "body")
		}
		return true, st
	}
	dst := unsafe.Add(in, b.off)
	if b.kind == bodyBytes {
		// Capped at its length: the slice shares the slab, and a handler that appends must not
		// write into the text after it (ADR 0008).
		*(*[]byte)(dst) = body[:len(body):len(body)]
		return true, st
	}
	val := dst
	if b.kind == bodyRaw {
		val = unsafe.Add(dst, b.valOff)
		*(*[]byte)(unsafe.Add(dst, b.rawOff)) = body[:len(body):len(body)]
	}
	if b.opt {
		*(*bool)(unsafe.Add(in, b.optOff)) = true
	}
	if !b.dec.DecodeFast(body, val, ex.Slab()) {
		st = needState(st)
		errs := &st.errs
		n0 := len(errs.List)
		err = b.dec.DecodeTokens(body, val, ex.Slab(), errs)
		for i := n0; i < len(errs.List); i++ {
			errs.List[i].Location = bodyLocation(errs.List[i].Location)
		}
		if err != nil {
			var se *jsoncodec.SyntaxError
			switch {
			case errors.As(err, &se):
				addError(errs, "body", se.Error())
			case errors.Is(err, jsoncodec.ErrDepth):
				addError(errs, "body", msgNested)
			default:
				addError(errs, "body", "expected valid JSON")
			}
		}
	}
	return true, st
}

// readXML reads an XML Body, or a Raw[T] of an XML struct (ADR 0120), as read reads a JSON one:
// 415 for another media type or a charset other than UTF-8, the 413, 408 or 400 of a body that
// could not be read, and every mistake in a value collected for the one 400. It is a function of
// its own so that the frame of read, which every JSON request runs, does not grow.
//
//go:noinline
func (b *bodyPlan) readXML(ex *engine.Exchange, in unsafe.Pointer, errs *jsoncodec.Errors, cfg *routeConfig) bool {
	head := ex.Head()
	if !(head.Chunked || head.ContentLength > 0) {
		if !b.opt {
			addRequired(errs, "body")
		}
		return true
	}
	if msg := xmlContentType(head); msg != "" {
		problem(ex, 415, msg)
		return false
	}
	body, err := ex.ReadBody(cfg.maxBody, cfg.bodyTimeout)
	if err != nil {
		var he *h1.Error
		if errors.As(err, &he) {
			problem(ex, he.Status, he.Reason)
		} else {
			problem(ex, 400, "")
		}
		return false
	}
	body, ok := decoded(ex, body, cfg)
	if !ok {
		return false
	}
	if len(body) == 0 {
		if !b.opt {
			addRequired(errs, "body")
		}
		return true
	}
	val := unsafe.Add(in, b.off)
	if b.kind == bodyRaw {
		// Capped at its length, as a JSON Raw's: the slice shares the slab (ADR 0008).
		*(*[]byte)(unsafe.Add(val, b.rawOff)) = body[:len(body):len(body)]
		val = unsafe.Add(val, b.valOff)
	}
	if b.opt {
		*(*bool)(unsafe.Add(in, b.optOff)) = true
	}
	n0 := len(errs.List)
	err = b.xdec.Decode(body, val, ex.Slab(), errs)
	for i := n0; i < len(errs.List); i++ {
		errs.List[i].Location = bodyLocation(errs.List[i].Location)
	}
	if err != nil {
		var be *xmlcodec.BodyError
		switch {
		case errors.As(err, &be) && be.Status == 415:
			problem(ex, 415, be.Message)
			return false
		case be != nil:
			addError(errs, "body", be.Message)
		default:
			addError(errs, "body", "expected valid XML")
		}
	}
	return true
}

// xmlContentType checks the Content-Type of an XML body: application/xml, text/xml or any
// type/*+xml, any case, and a charset parameter, when there is one, of UTF-8. It returns the
// detail of the 415, or "" when the body may be read. A missing Content-Type is not accepted, as
// for JSON (ADR 0044).
func xmlContentType(head *h1.Request) string {
	const want = "the body must be sent as application/xml"
	for i := range head.Headers {
		h := &head.Headers[i]
		if !equalFold(h.Name, "content-type") {
			continue
		}
		v, params, _ := bytes.Cut(h.Value, []byte{';'})
		v = bytes.TrimSpace(v)
		typ, sub, hasSlash := bytes.Cut(v, []byte{'/'})
		if !hasSlash || !isTokenBytes(typ) || !isTokenBytes(sub) {
			return want
		}
		if !(equalFold(v, "application/xml") || equalFold(v, "text/xml") || (len(sub) > len("+xml") && equalFold(sub[len(sub)-len("+xml"):], "+xml"))) {
			return want
		}
		return charsetRefusal(params)
	}
	return want
}

func isTokenBytes(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range b {
		if !isTokenByte(c) {
			return false
		}
	}
	return true
}

// charsetRefusal is the detail of the 415 for a charset parameter other than UTF-8 among a
// Content-Type's params (what follows its first ';'), or "" when there is none. It respects
// quoted-string parameter values and allocates nothing unless it refuses.
func charsetRefusal(params []byte) string {
	for len(params) > 0 {
		i, inQuote := 0, false
		for i < len(params) {
			c := params[i]
			if inQuote {
				if c == '\\' && i+1 < len(params) {
					i += 2
					continue
				}
				if c == '"' {
					inQuote = false
				}
			} else if c == '"' {
				inQuote = true
			} else if c == ';' {
				break
			}
			i++
		}
		p := params[:i]
		if i < len(params) {
			params = params[i+1:]
		} else {
			params = nil
		}
		k, val, ok := bytes.Cut(p, []byte{'='})
		if !ok || !equalFold(bytes.TrimSpace(k), "charset") {
			continue
		}
		val = bytes.TrimSpace(val)
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			val = val[1 : len(val)-1]
		}
		if !equalFold(val, "utf-8") {
			return "the body must be encoded as UTF-8, not " + strconv.Quote(string(val[:min(len(val), 64)]))
		}
	}
	return ""
}

// bodyLocation prefixes a location relative to the body root with the section's name.
func bodyLocation(loc string) string {
	switch {
	case loc == "":
		return "body"
	case loc[0] == '[':
		return "body" + loc
	}
	return "body." + loc
}

// jsonContentType checks the Content-Type of a JSON body: application/json or application/*+json,
// any case and of any length, and a charset parameter, when there is one, of UTF-8 (other
// parameters are ignored). It returns the detail of the 415, or "" when the body may be read. A
// missing Content-Type is not accepted (ADR 0044).
func jsonContentType(head *h1.Request) string {
	const want = "the body must be sent as application/json"
	v := head.ContentType // the first Content-Type line, found as the head was parsed
	var params []byte
	if i := bytes.IndexByte(v, ';'); i >= 0 {
		v, params = v[:i], v[i+1:]
	}
	v = bytes.TrimSpace(v)
	if string(v) != "application/json" { // what nearly every client sends
		const prefix, suffix = "application/", "+json"
		if len(v) <= len(prefix) || !equalFold(v[:len(prefix)], prefix) {
			return want
		}
		sub := v[len(prefix):]
		if !isTokenBytes(sub) || (!equalFold(sub, "json") && !(len(sub) > len(suffix) && equalFold(sub[len(sub)-len(suffix):], suffix))) {
			return want
		}
	}
	return charsetRefusal(params)
}

// answerError writes the answer for an error a handler returned (ADR 0012, ADR 0049). A located
// error (Invalid) anywhere in the chain makes it the 400 that lists them, as from Validate, because
// a handler that finds a field wrong only after a lookup must answer as the decoder would. Otherwise
// the status is looked for through the whole chain (findStatus: a *StatusError or a HasStatus); when
// the chain has none, the app's error mappers are asked (Options.ErrorMapper); anything still without
// one is a 500 with no message, logged with the request.
func (a *App) answerError(ex *engine.Exchange, err error) {
	if a.tryAnswerError(ex, err) {
		return
	}
	a.internalError(ex, err)
}

// tryAnswerError resolves err through the app's standard error path: client cancellation, located
// field errors, *StatusError or HasStatus in the chain, and Options.ErrorMapper. It writes the
// answer and reports true when handled, or reports false when err is unmapped so the caller can
// apply its own fallback (500, or 404 for missing files).
func (a *App) tryAnswerError(ex *engine.Exchange, err error) bool {
	if ex.Context().Cause() == reqctx.ErrClientGone {
		// Nobody is waiting. The engine writes its own 500 if nothing is set; to a closed
		// connection that is a failed write and nothing else.
		return true
	}
	ex.NoteError(err) // told to the Observers as Outcome.Err (ADR 0051)
	if a.answerLocated(ex, err) {
		return true
	}
	if se := findStatus(err); se != nil {
		a.answerStatus(ex, err, se)
		return true
	}
	if se := a.mapError(err); se != nil {
		if se.Status < 400 || se.Status > 599 {
			a.log.Error("bites: an error mapper answered with a status that is not an error status; the answer is a 500", "err", err, "status", se.Status)
			problem(ex, 500, "")
			return true
		}
		a.answerStatus(ex, err, se)
		return true
	}
	return false
}

// answerStatus answers with the status error se that was found in err or mapped from it. A 4xx is
// the client's mistake and the error says so, so it is not logged. A 5xx is ours, so it is logged
// at Error with the whole chain err (the text the wrapping added included, which the client never
// reads), the status, the method and the path (design review 2026-12-06 item 55). A 500 sends no
// message, only its title: a plain error is a 500 with none, and InternalServerError's text, which
// is often an error's, can name a table or a host, so it goes to the log alone (item 54). The
// other 5xx statuses send their message as written: it is the client's to read ("try again in a
// minute").
func (a *App) answerStatus(ex *engine.Exchange, err error, se *StatusError) {
	if se.Status >= 500 && se.Status <= 599 {
		h := ex.Head()
		a.log.Error("bites: handler error", "err", err, "status", se.Status, "method", string(h.Method), "path", string(h.Path))
		if se.Status == 500 && se.Message != "" {
			c := *se
			c.Message = ""
			se = &c
		}
	}
	a.statusAnswer(ex, se)
}

// internalError is the 500 with no detail, and the log line that carries the real reason. When
// the reason is a mistake the framework found in what the handler returned (a OneOf with no
// variant, a Bytes with a bad content type), the line carries mistake=true, which bitetest fails
// a test for (ADR 0027).
func (a *App) internalError(ex *engine.Exchange, err error) {
	h := ex.Head()
	var rf *refusal
	// An Invalid that was never located points into a copy of the Input (a handler, a Provider or a
	// middleware called it), which is the code's mistake and not a failure of the request.
	if errors.As(err, &rf) || holdsLostInvalid(err) {
		a.log.Error("bites: handler error", "err", err, "method", string(h.Method), "path", string(h.Path), "mistake", true)
	} else {
		a.log.Error("bites: handler error", "err", err, "method", string(h.Method), "path", string(h.Path))
	}
	problem(ex, 500, "")
}

// holdsLostInvalid reports whether err's tree holds an Invalid that was never located.
func holdsLostInvalid(err error) bool {
	switch e := err.(type) {
	case *FieldError:
		return e != nil && e.made && e.Location == ""
	case interface{ Unwrap() []error }:
		for _, c := range e.Unwrap() {
			if holdsLostInvalid(c) {
				return true
			}
		}
	case interface{ Unwrap() error }:
		return holdsLostInvalid(e.Unwrap())
	}
	return false
}

type mapKind uint8

const (
	mapKindGeneric mapKind = iota
	mapKindStringString
	mapKindStringInt
	mapKindStringInt64
)

// mapField is what a text field that is a map in a Query adds (ADR 0042): `filter[name]=x` fills
// map[K]V, the OpenAPI deepObject style. The key is decoded by K's own text decoding and the value
// by V's, so a K whose UnmarshalText accepts only some keys lists the keys that are allowed. The zero value is every other field.
type mapField struct {
	mapT, keyT, valT reflect.Type
	mapIdx           int // the index in the section's maps
	mapKind          mapKind
	keyDec           wire.TextDecoder
	members          *wire.Members // the bound on the members: the type's Members, or MaxFields
	pairT            reflect.Type  // struct{ K; V }: one scratch for a member's key and value
	pairV            uintptr       // where V is in pairT
}

// mapRun is the state of a Query's maps for one request. It is made when the first key of a map
// arrives, so a request with no map member allocates nothing for it.
type mapRun struct {
	counts [maxMaps]int32          // members sent for each map, counted in the first pass
	bad    uint8                   // maps whose count broke the bound: their members are not stored
	pair   [maxMaps]unsafe.Pointer // the scratch key and value of each map, made at its first member
}

// mapPair offers one query key to the maps of the section. It reports whether the key belongs to
// one: its name, up to the first bracket, is a map's wire name. Such a key is never an unknown key,
// even when its brackets are wrong, since the client plainly meant the map and silence would look
// like a filter that worked. kb is the key percent-decoded, in the slab when inSlab and otherwise
// still the request head's own bytes.
func (r *textRun) mapPair(kb []byte, inSlab bool, value []byte) bool {
	i := bytes.IndexAny(kb, "[]")
	if i <= 0 {
		return false
	}
	idx, ok := r.sec.lookup(kb[:i])
	if !ok || r.sec.fields[idx].mapT == nil {
		return false
	}
	f := &r.sec.fields[idx]
	rest := kb[i:]
	inner, good := mapMember(rest)
	if r.mr == nil {
		r.mr = new(mapRun)
	}
	if r.phase == 0 {
		if good {
			r.mr.counts[f.mapIdx]++
		}
		return true
	}
	r.seen |= uint64(1) << idx
	if !good {
		r.mapMalformed(f, kb, rest)
		return true
	}
	var ks string
	if inSlab {
		ks = unsafe.String(&inner[0], len(inner))
	} else {
		ks = r.slab.Copy(inner)
	}
	r.mapMember(f, ks, value)
	return true
}

// mapMember cuts the key out of `[key]`: one name in one pair of brackets, never empty, never
// holding a bracket of its own. A nested key (`[a][b]`) is not a member.
func mapMember(rest []byte) (inner []byte, ok bool) {
	n := len(rest)
	if n < 3 || rest[0] != '[' || rest[n-1] != ']' {
		return nil, false
	}
	inner = rest[1 : n-1]
	if bytes.IndexAny(inner, "[]") >= 0 {
		return nil, false
	}
	return inner, true
}

// mapMalformed is the 400 for a key of a map written wrongly. It names the key as sent, cut to 64
// bytes (ADR 0012), and what to send instead.
func (r *textRun) mapMalformed(f *textField, kb, rest []byte) {
	if len(r.errList().List) >= maxErrors {
		r.errList().Truncated = true
		return
	}
	want := f.wire + "[key]"
	var msg string
	switch {
	case bytes.Contains(rest, []byte("][")):
		msg = "nested keys are not supported: send one key in brackets, as " + want
	case len(rest) == 2 && rest[0] == '[':
		msg = "expected a key between the brackets, as " + want
	default:
		msg = "expected the form " + want
	}
	addError(r.errList(), "query."+clipKey(string(kb)), msg)
}

// mapBare is the 400 for the name of a map sent with no brackets, `?filter=x`.
func (r *textRun) mapBare(f *textField, idx int) {
	if r.phase == 0 {
		return
	}
	bit := uint64(1) << idx
	if r.seen&bit != 0 {
		return
	}
	r.seen |= bit
	addError(r.errList(), f.loc, "expected the form "+f.wire+"[key]")
}

// mapMember adds one member to its map, decoding the key and the value by their types. The map is
// made at its first member, sized to the count of the first pass, and only after that count has
// been held to the bound, so a client that sends ten thousand members costs a count and one error.
func (r *textRun) mapMember(f *textField, ks string, value []byte) {
	mr := r.mr
	bit := uint8(1) << f.mapIdx
	if mr.bad&bit != 0 {
		return
	}
	if !utf8.ValidString(ks) {
		// Named by the map, never by the key: the key is the value the client sent.
		addRule(r.errList(), f.loc, msgUTF8, wire.RuleType, 0, 0)
		return
	}
	switch f.mapKind {
	case mapKindStringString:
		r.mapMemberStringString(f, bit, ks, value)
		return
	case mapKindStringInt:
		r.mapMemberStringInt(f, bit, ks, value)
		return
	case mapKindStringInt64:
		r.mapMemberStringInt64(f, bit, ks, value)
		return
	}
	m := reflect.NewAt(f.mapT, unsafe.Add(r.base, f.listOff)).Elem()
	if m.IsNil() {
		if n := int(mr.counts[f.mapIdx]); !f.members.OK(n) {
			mr.bad |= bit
			addRule(r.errList(), f.loc, f.members.Message, wire.RuleMembers, int64(f.members.Min), int64(f.members.Max))
			return
		} else {
			m.Set(reflect.MakeMapWithSize(f.mapT, n))
		}
		if f.hasFlag {
			*(*bool)(unsafe.Add(r.base, f.flagOff)) = true
		}
		mr.pair[f.mapIdx] = reflect.New(f.pairT).UnsafePointer()
	}
	if r.st != nil && len(r.st.errs.List) >= maxErrors {
		r.st.errs.Truncated = true
		return
	}
	kp := mr.pair[f.mapIdx]
	vp := unsafe.Add(kp, f.pairV)
	key := reflect.NewAt(f.keyT, kp).Elem()
	val := reflect.NewAt(f.valT, vp).Elem()
	key.SetZero()
	val.SetZero()
	if err := f.keyDec(kp, ks); err != nil {
		addText(r.errList(), f.mapLoc(ks), err)
		return
	}
	v, ok := r.mapValue(f, ks, value)
	if !ok {
		return
	}
	if err := f.dec(vp, v); err != nil {
		addText(r.errList(), f.mapLoc(ks), err)
		return
	}
	n := m.Len()
	m.SetMapIndex(key, val)
	if m.Len() == n {
		r.mapDuplicate(f, ks)
	}
}

// mapValue percent-decodes the value of the member ks, as text checks a field's.
func (r *textRun) mapValue(f *textField, ks string, value []byte) (string, bool) {
	v, err := r.slab.Unescape(value, true)
	switch {
	case err != nil:
		addError(r.errList(), f.mapLoc(ks), msgEscape)
	case !utf8.ValidString(v):
		addRule(r.errList(), f.mapLoc(ks), msgUTF8, wire.RuleType, 0, 0)
	default:
		return v, true
	}
	return "", false
}

func (r *textRun) mapDuplicate(f *textField, ks string) {
	// A key sent twice is refused, never first-wins or last-wins (ADR 0042), and said once.
	loc := f.mapLoc(ks)
	list := r.errList().List
	for i := range list {
		if list[i].Location == loc {
			return
		}
	}
	addError(r.errList(), loc, msgRepeated)
}

func (r *textRun) mapMemberStringString(f *textField, bit uint8, ks string, value []byte) {
	mp := (*map[string]string)(unsafe.Add(r.base, f.listOff))
	if *mp == nil {
		n := int(r.mr.counts[f.mapIdx])
		if !f.members.OK(n) {
			r.mr.bad |= bit
			addRule(r.errList(), f.loc, f.members.Message, wire.RuleMembers, int64(f.members.Min), int64(f.members.Max))
			return
		}
		*mp = make(map[string]string, n)
		if f.hasFlag {
			*(*bool)(unsafe.Add(r.base, f.flagOff)) = true
		}
	}
	if r.st != nil && len(r.st.errs.List) >= maxErrors {
		r.st.errs.Truncated = true
		return
	}
	v, ok := r.mapValue(f, ks, value)
	if !ok {
		return
	}
	var val string
	if err := f.dec(noescapeP(unsafe.Pointer(&val)), v); err != nil {
		addText(r.errList(), f.mapLoc(ks), err)
		return
	}
	m := *mp
	if _, dup := m[ks]; dup {
		m[ks] = val
		r.mapDuplicate(f, ks)
		return
	}
	m[ks] = val
}

func (r *textRun) mapMemberStringInt(f *textField, bit uint8, ks string, value []byte) {
	mp := (*map[string]int)(unsafe.Add(r.base, f.listOff))
	if *mp == nil {
		n := int(r.mr.counts[f.mapIdx])
		if !f.members.OK(n) {
			r.mr.bad |= bit
			addRule(r.errList(), f.loc, f.members.Message, wire.RuleMembers, int64(f.members.Min), int64(f.members.Max))
			return
		}
		*mp = make(map[string]int, n)
		if f.hasFlag {
			*(*bool)(unsafe.Add(r.base, f.flagOff)) = true
		}
	}
	if r.st != nil && len(r.st.errs.List) >= maxErrors {
		r.st.errs.Truncated = true
		return
	}
	v, ok := r.mapValue(f, ks, value)
	if !ok {
		return
	}
	var val int
	if err := f.dec(noescapeP(unsafe.Pointer(&val)), v); err != nil {
		addText(r.errList(), f.mapLoc(ks), err)
		return
	}
	m := *mp
	if _, dup := m[ks]; dup {
		m[ks] = val
		r.mapDuplicate(f, ks)
		return
	}
	m[ks] = val
}

func (r *textRun) mapMemberStringInt64(f *textField, bit uint8, ks string, value []byte) {
	mp := (*map[string]int64)(unsafe.Add(r.base, f.listOff))
	if *mp == nil {
		n := int(r.mr.counts[f.mapIdx])
		if !f.members.OK(n) {
			r.mr.bad |= bit
			addRule(r.errList(), f.loc, f.members.Message, wire.RuleMembers, int64(f.members.Min), int64(f.members.Max))
			return
		}
		*mp = make(map[string]int64, n)
		if f.hasFlag {
			*(*bool)(unsafe.Add(r.base, f.flagOff)) = true
		}
	}
	if r.st != nil && len(r.st.errs.List) >= maxErrors {
		r.st.errs.Truncated = true
		return
	}
	v, ok := r.mapValue(f, ks, value)
	if !ok {
		return
	}
	var val int64
	if err := f.dec(noescapeP(unsafe.Pointer(&val)), v); err != nil {
		addText(r.errList(), f.mapLoc(ks), err)
		return
	}
	m := *mp
	if _, dup := m[ks]; dup {
		m[ks] = val
		r.mapDuplicate(f, ks)
		return
	}
	m[ks] = val
}

// mapLoc is where a member is in a 400: query.filter[name], the key cut to 64 bytes (ADR 0012).
func (f *textField) mapLoc(key string) string {
	return f.loc + "[" + clipKey(key) + "]"
}
