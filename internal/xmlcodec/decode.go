package xmlcodec

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/wire"
)

// The fixed sentences of a request's mistakes. Those a JSON body also has are the JSON codec's
// words, so a client reads one vocabulary (ADR 0012).
const (
	msgRequired = "required"
	msgUnknown  = "unknown field"
	msgReadOnly = "is set by the server: leave it out"
	msgRepeated = "sent more than once"
	msgNotText  = "expected text, not an element"
	msgText     = "expected elements, not text"
	msgNested   = "nested too deeply"
	msgDTD      = "a DTD is refused: send the document without <!DOCTYPE"
	msgTrailing = "only comments and whitespace may follow the root element"
	msgNoRoot   = "expected an XML element"
	maxEchoed   = 64
)

// What a pooled state may keep between requests: a buffer or a stack that one large body grew
// past these is dropped, not pooled, as the engine does with its own buffers.
const (
	maxPooled      = 64 << 10 // bytes of text and of a location
	maxPooledItems = 1024     // entries of the element, namespace and path stacks
)

// indexAt is the most namespace declarations in scope a prefix is looked up in by scanning them.
// Past it they are indexed, so a document that declares many costs a lookup what one that declares
// few does.
const indexAt = 16

// xmlNS is the namespace the prefix xml is bound to by definition, and xmlnsNS the one of
// namespace declarations themselves (XML Namespaces 1.0 §3).
const (
	xmlNS   = "http://www.w3.org/XML/1998/namespace"
	xmlnsNS = "http://www.w3.org/2000/xmlns/"
)

// xsiNS is the namespace of xsi:type, xsi:nil and xsi:schemaLocation, which a client's tooling
// adds and which say nothing a member reads; they are not counted as unknown.
const xsiNS = "http://www.w3.org/2001/XMLSchema-instance"

// BodyError is a mistake that ends decoding: a body that is not well-formed XML, holds a DTD,
// nests too deeply, has the wrong root element or something after it (a 400 at body), or is
// declared in an encoding other than UTF-8 (a 415). Message is a fixed sentence, never the
// client's bytes beyond a clipped encoding label.
type BodyError struct {
	Status  int
	Message string
	cause   error
}

func (e *BodyError) Error() string { return e.Message }

// Unwrap returns the tokenizer's own error, for logs.
func (e *BodyError) Unwrap() error { return e.cause }

// ErrDepth is the cause of the BodyError of a body nested deeper than Options.MaxDepth.
var ErrDepth = errors.New("xmlcodec: XML nested too deeply")

type seg struct {
	name  string
	idx   int
	isIdx bool
}

type binding struct {
	prefix, uri string
	prev        int // the declaration of the same prefix this one hides, or -1; kept once indexed
}

// omitted counts the items of one list, by its member's index, that were decoded and not stored.
type omitted struct {
	idx int
	n   int
}

// state is the scratch of one Decode call. It is pooled; what it hands out is copied into the
// slab, so nothing in it reaches user code (ADR 0008).
type state struct {
	tok   tokenizer
	plan  *Decoder
	slab  *wire.Slab
	errs  *jsoncodec.Errors
	depth int
	open  []rawName // the raw names of the open elements, to match their end tags
	marks []int     // len(ns) when each open element started
	ns    []binding
	// byPrefix is the innermost declaration of each prefix in ns, nil until ns passes indexAt.
	byPrefix map[string]int
	omitted  []omitted       // of the structs being decoded, innermost last
	spare    []reflect.Value // values borrow has made that no list is decoding into
	nsBuf    []byte          // backing buffer for unescaped xmlns attribute values during one Decode
	path     []seg
	text     []byte
	locBuf   []byte
}

var statePool = sync.Pool{New: func() any {
	return new(state)
}}

func (s *state) reset() {
	s.tok.reset()
	s.plan, s.slab, s.errs = nil, nil, nil
	s.depth = 0
	s.open, s.marks = emptied(s.open), emptied(s.marks)
	s.ns, s.path = emptied(s.ns), emptied(s.path)
	s.omitted = emptied(s.omitted)
	// Both hold what was read from this body, and neither is needed by most.
	s.byPrefix, s.spare = nil, nil
	if cap(s.nsBuf) > maxPooled {
		s.nsBuf = nil
	}
	if cap(s.text) > maxPooled {
		s.text = nil
	}
	if cap(s.locBuf) > maxPooled {
		s.locBuf = nil
	}
	s.nsBuf, s.text, s.locBuf = s.nsBuf[:0], s.text[:0], s.locBuf[:0]
}

// emptied is s with no entries, its popped ones cleared too, or nil when a body grew it past what
// the pool keeps.
func emptied[T any](s []T) []T {
	if cap(s) > maxPooledItems {
		return nil
	}
	clear(s[:cap(s)])
	return s[:0]
}

var bom = []byte("\xef\xbb\xbf")

// Decode reads body into the value at dst, a *T of the type the plan was compiled for. Mistakes
// in a value are appended to errs, located from the root ("Qty", "Line[1].SKU", "@id"), and
// decoding goes on; the returned error is a *BodyError for a mistake that ends it. Strings in the
// value are copies in slab. With a mistake in errs or an error returned, dst holds a partial value
// and must not be used: once a mistake is recorded, lists are read for their mistakes and no
// longer grow.
func (d *Decoder) Decode(body []byte, dst unsafe.Pointer, slab *wire.Slab, errs *jsoncodec.Errors) error {
	s := statePool.Get().(*state)
	defer func() {
		s.reset()
		statePool.Put(s)
	}()
	s.plan, s.slab, s.errs = d, slab, errs
	s.tok.init(bytes.TrimPrefix(body, bom))
	for {
		kind, err := s.next()
		if err == io.EOF {
			return &BodyError{Status: 400, Message: msgNoRoot}
		}
		if err != nil {
			return err
		}
		if kind == tokStart {
			break
		}
		if kind == tokCharData && !isSpace(s.tok.text) {
			return s.syntax(errors.New("text before the root element"))
		}
	}
	root := d.root
	space := s.elemSpace(s.tok.name)
	if s.tok.name.Local != root.local || (root.space != "" && space != root.space) {
		msg := "expected the element " + root.local
		if root.space != "" {
			msg += " in the namespace " + root.space
		}
		return &BodyError{Status: 400, Message: msg}
	}
	s.setName(root, dst)
	if err := s.structContent(root, dst); err != nil {
		return err
	}
	for {
		kind, err := s.next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch kind {
		case tokComment:
		case tokProcInst:
			if strings.EqualFold(bstr(s.tok.text), "xml") {
				return s.syntax(errors.New("XML declaration after the root element"))
			}
		case tokCharData:
			if !isSpace(s.tok.text) {
				return &BodyError{Status: 400, Message: msgTrailing}
			}
		default:
			return &BodyError{Status: 400, Message: msgTrailing}
		}
	}
}

// copyNS returns a string for an xmlns attribute value valid for the whole Decode call without
// allocating on the heap. When v slices into s.tok.src it is used directly; otherwise (unescaped
// entity in attrBuf) it is appended to s.nsBuf.
func (s *state) copyNS(v []byte) string {
	if len(v) == 0 {
		return ""
	}
	if len(s.tok.attrBuf) > 0 {
		base := uintptr(unsafe.Pointer(unsafe.SliceData(s.tok.attrBuf)))
		end := base + uintptr(cap(s.tok.attrBuf))
		p := uintptr(unsafe.Pointer(unsafe.SliceData(v)))
		if p >= base && p < end {
			start := len(s.nsBuf)
			s.nsBuf = append(s.nsBuf, v...)
			return bstr(s.nsBuf[start:])
		}
	}
	return bstr(v)
}

// next returns the next token kind, keeping the open elements, their namespaces and the depth. An
// end tag that does not match its start, a DTD, an encoding other than UTF-8 and a body that ends
// inside an element are its errors; io.EOF is returned as it is only outside every element.
func (s *state) next() (tokKind, error) {
	kind, err := s.tok.next()
	if err != nil {
		if s.tok.charset != "" {
			label := s.tok.charset
			if len(label) > maxEchoed {
				label = label[:maxEchoed]
			}
			return tokEOF, &BodyError{Status: 415, Message: "the body must be encoded as UTF-8, not " + strconv.Quote(label), cause: err}
		}
		if err == io.EOF {
			if len(s.open) > 0 {
				return tokEOF, s.syntax(io.ErrUnexpectedEOF)
			}
			return tokEOF, io.EOF
		}
		return tokEOF, s.syntax(err)
	}
	switch kind {
	case tokStart:
		s.depth++
		if s.depth > s.plan.o.MaxDepth {
			return tokEOF, &BodyError{Status: 400, Message: msgNested, cause: ErrDepth}
		}
		s.open = append(s.open, s.tok.name)
		s.marks = append(s.marks, len(s.ns))
		for _, a := range s.tok.attrs {
			switch {
			case a.Name.Space == "" && a.Name.Local == "xmlns":
				val := s.copyNS(a.Value)
				if val == xmlNS || val == xmlnsNS {
					return tokEOF, s.syntax(errors.New("a reserved namespace cannot be bound as the default namespace"))
				}
				s.declare("", val)
			case a.Name.Space == "xmlns":
				val := s.copyNS(a.Value)
				if val == "" {
					// XML Namespaces 1.0 has no way to undeclare a prefix.
					return tokEOF, s.syntax(errors.New("a namespace prefix bound to nothing"))
				}
				if a.Name.Local == "xmlns" || val == xmlnsNS {
					return tokEOF, s.syntax(errors.New("the xmlns prefix and namespace cannot be declared or bound"))
				}
				if a.Name.Local == "xml" && val != xmlNS {
					return tokEOF, s.syntax(errors.New("the xml prefix cannot be bound to another namespace"))
				}
				if a.Name.Local != "xml" && val == xmlNS {
					return tokEOF, s.syntax(errors.New("the xml namespace cannot be bound to another prefix"))
				}
				s.declare(a.Name.Local, val)
			}
		}
		// Checked once every declaration of the element is in scope, since they cover it too.
		if !s.declared(s.tok.name.Space) {
			return tokEOF, s.syntax(errors.New("an undeclared namespace prefix"))
		}
		for _, a := range s.tok.attrs {
			if a.Name.Space != "xmlns" && !s.declared(a.Name.Space) {
				return tokEOF, s.syntax(errors.New("an undeclared namespace prefix"))
			}
		}
	case tokEnd:
		top := len(s.open) - 1
		if top < 0 || s.open[top] != s.tok.name {
			return tokEOF, s.syntax(errors.New("an end tag that does not match its start tag"))
		}
		s.open = s.open[:top]
		// The declarations of the element end with it.
		if s.byPrefix != nil {
			s.unindex(s.marks[top])
		}
		s.ns = s.ns[:s.marks[top]]
		s.marks = s.marks[:top]
		s.depth--
	case tokDirective:
		return tokEOF, &BodyError{Status: 400, Message: msgDTD}
	}
	return kind, nil
}

func (s *state) syntax(cause error) error {
	msg := "invalid XML at byte "
	if errors.Is(cause, io.ErrUnexpectedEOF) {
		msg = "unexpected end of XML at byte "
	}
	return &BodyError{Status: 400, Message: msg + s.tok.offset(), cause: cause}
}

// declare brings the declaration of prefix into scope.
func (s *state) declare(prefix, uri string) {
	s.ns = append(s.ns, binding{prefix: prefix, uri: uri})
	switch {
	case s.byPrefix != nil:
		s.index(len(s.ns) - 1)
	case len(s.ns) > indexAt:
		s.byPrefix = make(map[string]int, 2*indexAt)
		for i := range s.ns {
			s.index(i)
		}
	}
}

// index makes ns[i] the declaration its prefix means.
func (s *state) index(i int) {
	b := &s.ns[i]
	b.prev = -1
	if old, ok := s.byPrefix[b.prefix]; ok {
		b.prev = old
	}
	s.byPrefix[b.prefix] = i
}

// unindex gives each prefix declared from mark on back the meaning its declaration hid.
func (s *state) unindex(mark int) {
	for i := len(s.ns) - 1; i >= mark; i-- {
		if b := s.ns[i]; b.prev >= 0 {
			s.byPrefix[b.prefix] = b.prev
		} else {
			delete(s.byPrefix, b.prefix)
		}
	}
}

func (s *state) lookup(prefix string) *binding {
	if s.byPrefix != nil {
		if i, ok := s.byPrefix[prefix]; ok {
			return &s.ns[i]
		}
		return nil
	}
	for i := len(s.ns) - 1; i >= 0; i-- {
		if s.ns[i].prefix == prefix {
			return &s.ns[i]
		}
	}
	return nil
}

// declared reports whether a name with this prefix may be written here: it has none, it is xml,
// or a declaration in scope binds it.
func (s *state) declared(prefix string) bool {
	return prefix == "" || prefix == "xml" || s.lookup(prefix) != nil
}

// elemSpace is the namespace of an element's name: its prefix's, or the default namespace in
// scope when it has none.
func (s *state) elemSpace(n rawName) string {
	if n.Space == "xml" {
		return xmlNS
	}
	if b := s.lookup(n.Space); b != nil {
		return b.uri
	}
	return ""
}

// attrSpace is the namespace of an attribute's name: an attribute with no prefix has none.
func (s *state) attrSpace(n rawName) string {
	if n.Space == "" {
		return ""
	}
	return s.elemSpace(n)
}

// ignored reports an attribute no member reads and none is counted as unknown: a namespace
// declaration, or one in the xsi namespace.
func (s *state) ignored(a rawAttr) bool {
	if (a.Name.Space == "" && a.Name.Local == "xmlns") || a.Name.Space == "xmlns" {
		return true
	}
	return a.Name.Space != "" && s.attrSpace(a.Name) == xsiNS
}

func isSpace(b []byte) bool {
	for _, c := range b {
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return false
		}
	}
	return true
}

func trimSpace(b []byte) []byte {
	for len(b) > 0 && isSpace(b[:1]) {
		b = b[1:]
	}
	for len(b) > 0 && isSpace(b[len(b)-1:]) {
		b = b[:len(b)-1]
	}
	return b
}

func clip(n string) string {
	if len(n) <= maxEchoed {
		return n
	}
	i := maxEchoed
	for i > 0 && n[i]&0xC0 == 0x80 {
		i--
	}
	return n[:i]
}

func (s *state) loc(extra string) string {
	b := s.locBuf[:0]
	for _, g := range s.path {
		if g.isIdx {
			b = append(b, '[')
			b = strconv.AppendInt(b, int64(g.idx), 10)
			b = append(b, ']')
			continue
		}
		if len(b) > 0 {
			b = append(b, '.')
		}
		b = append(b, g.name...)
	}
	if extra != "" {
		if len(b) > 0 {
			b = append(b, '.')
		}
		b = append(b, extra...)
	}
	s.locBuf = b
	return string(b)
}

// full reports that the list holds MaxErrors mistakes, and marks it cut short: the mistake at hand
// is dropped. A caller asks before it builds a location or a message for one, so that a mistake
// that is not told costs nothing.
func (s *state) full() bool {
	if len(s.errs.List) < s.plan.o.MaxErrors {
		return false
	}
	s.errs.Truncated = true
	return true
}

func (s *state) fail(extra, msg, rule string) {
	if s.full() {
		return
	}
	s.errs.List = append(s.errs.List, jsoncodec.FieldError{Location: s.loc(extra), Message: msg, Rule: rule})
}

// failAttr records a mistake at the attribute of the current element.
func (s *state) failAttr(name, msg string) {
	if !s.full() {
		s.fail("@"+clip(name), msg, "")
	}
}

// discards reports that what is decoded from here on is never read: a mistake is recorded, so the
// request is answered 400 whatever follows. The rest of a list is then read only for its
// mistakes. A list with the unique rule is still kept while a repeat in it could be reported:
// until one of its items fails, or the list of mistakes is full and already marked cut short.
func (s *state) discards(items *wire.Items, badItem bool) bool {
	return len(s.errs.List) > 0 && (items == nil || items.Dup == nil || badItem || s.errs.Truncated)
}

// borrow returns a zero value of t, by pointer, that no list is decoding into. The caller gives it
// back to s.spare, so lists inside a list share one rather than allocate one each.
func (s *state) borrow(t reflect.Type) reflect.Value {
	for i := len(s.spare) - 1; i >= 0; i-- {
		if v := s.spare[i]; v.Type().Elem() == t {
			s.spare = slices.Delete(s.spare, i, i+1)
			v.Elem().SetZero()
			return v
		}
	}
	return reflect.New(t)
}

// omittedAt is the count of the list idx of the struct whose counts start at mark, or nil when
// every item of it is stored.
func (s *state) omittedAt(mark, idx int) *omitted {
	for i := mark; i < len(s.omitted); i++ {
		if s.omitted[i].idx == idx {
			return &s.omitted[i]
		}
	}
	return nil
}

// items is how many items the body has sent for the list m, whose slice is at p.
func (s *state) items(m *member, p unsafe.Pointer, mark int) int {
	n := (*sliceHeader)(p).len
	if o := s.omittedAt(mark, m.idx); o != nil {
		n += o.n
	}
	return n
}

// failText records the error a text decoder returned, with its rule and bounds.
func (s *state) failText(extra string, err error) {
	if s.full() {
		return
	}
	var te *wire.TextError
	if !errors.As(err, &te) {
		s.fail(extra, "expected a valid value", wire.RuleType)
		return
	}
	s.errs.List = append(s.errs.List, jsoncodec.FieldError{Location: s.loc(extra), Message: te.Error(), Rule: te.Rule, Min: te.Min, Max: te.Max, Float: te.Float, MinF: te.MinF, MaxF: te.MaxF, ExMin: te.ExMin, ExMax: te.ExMax, Format: te.Format})
}

// setName fills a struct's XMLName with the name the plan expects, which is the name it read.
// rawName has the exact same layout as encoding/xml.Name ({Space, Local string}).
func (s *state) setName(n *node, base unsafe.Pointer) {
	if n.hasName {
		*(*rawName)(unsafe.Add(base, n.nameOff)) = rawName{Space: n.space, Local: n.local}
	}
}

// decodeText decodes raw into the leaf m at dst, located at extra.
func (s *state) decodeText(m *member, dst unsafe.Pointer, raw []byte, extra string) {
	if s.errs.Truncated {
		return // the request is refused and no further mistake is told, so nothing reads the value
	}
	if m.trim {
		raw = trimSpace(raw)
	}
	var str string
	if m.keep {
		str = s.slab.Copy(raw)
	} else {
		str = unsafe.String(unsafe.SliceData(raw), len(raw))
	}
	if err := m.dec(dst, str); err != nil {
		s.failText(extra, err)
	}
}

// skip reads to the end of the element whose start was just read.
func (s *state) skip() error {
	depth := len(s.open)
	for len(s.open) >= depth {
		if _, err := s.next(); err != nil {
			return err
		}
	}
	return nil
}

// leafText reads the text of the element whose start was just read, up to its end: the text is
// returned as a byte slice (zero-copy when a single CharData token precedes the end tag, or
// buffered in s.text[from:] when split across multiple CharData/CDATA/comment tokens). A child
// element is a mistake at the element, and is skipped; mixed reports one, and then the text is
// not the element's value and is not to be decoded.
func (s *state) leafText() (raw []byte, from int, mixed bool, err error) {
	if !s.plan.o.AllowUnknown {
		for _, a := range s.tok.attrs {
			if !s.ignored(a) {
				s.failAttr(a.Name.Local, msgUnknown)
			}
		}
	}
	from = len(s.text)
	var single []byte
	haveSingle := false
	buffered := false
	for {
		kind, err := s.next()
		if err != nil {
			return nil, from, mixed, err
		}
		switch kind {
		case tokCharData:
			if !buffered {
				if !haveSingle && !s.tok.fromBuf {
					single = s.tok.text
					haveSingle = true
				} else {
					if haveSingle {
						s.text = append(s.text, single...)
					}
					s.text = append(s.text, s.tok.text...)
					buffered = true
				}
			} else {
				s.text = append(s.text, s.tok.text...)
			}
		case tokStart:
			if !mixed {
				s.fail("", msgNotText, wire.RuleType)
				mixed = true
			}
			if err := s.skip(); err != nil {
				return nil, from, mixed, err
			}
		case tokEnd:
			if buffered {
				return s.text[from:], from, mixed, nil
			}
			return single, from, mixed, nil
		}
	}
}

type sliceHeader struct {
	data     unsafe.Pointer
	len, cap int
}

// noescape hides a pointer from escape analysis.
//
//go:noinline
func noescape(p unsafe.Pointer) unsafe.Pointer {
	x := uintptr(p)
	return *(*unsafe.Pointer)(unsafe.Pointer(&x))
}

// grow appends a zero element to the slice of m at p and returns its address.
func grow(m *member, p unsafe.Pointer) unsafe.Pointer {
	hdr := (*sliceHeader)(p)
	n := hdr.len
	if n > 0 && n < hdr.cap {
		hdr.len = n + 1
		return unsafe.Add(hdr.data, uintptr(n)*m.elemSize)
	}
	sv := reflect.NewAt(m.ft, noescape(p)).Elem()
	if n == hdr.cap {
		sv.Grow(max(n, 4))
	} else {
		// n == 0 && hdr.cap > 0: caller may have passed a reused backing array.
		hdr.len = hdr.cap
		sv.Clear()
	}
	hdr.len = n + 1
	return unsafe.Add(hdr.data, uintptr(n)*m.elemSize)
}

// structContent reads the attributes and the content of the current start element into the
// struct (or group) n whose fields count from base, up to the element's end tag.
func (s *state) structContent(n *node, base unsafe.Pointer) error {
	var seen, over, badList uint64
	mark := len(s.omitted)
	allow := s.plan.o.AllowUnknown
	for _, a := range s.tok.attrs {
		if s.ignored(a) {
			continue
		}
		m := n.attr(s.attrSpace(a.Name), a.Name.Local)
		switch {
		case m == nil:
			if !allow {
				s.failAttr(a.Name.Local, msgUnknown)
			}
			continue
		case seen&(1<<m.idx) != 0:
			s.fail(m.loc, msgRepeated, "")
			continue
		}
		seen |= 1 << m.idx
		if m.readOnly {
			s.fail(m.loc, msgReadOnly, wire.RuleReadOnly)
			continue
		}
		s.decodeText(m, unsafe.Add(base, m.off), a.Value, m.loc)
	}
	from := len(s.text)
	toldText := false
	for {
		kind, err := s.next()
		if err != nil {
			return err
		}
		switch kind {
		case tokCharData:
			switch {
			case n.text != nil:
				s.text = append(s.text, s.tok.text...)
			case !toldText && !isSpace(s.tok.text):
				s.fail("", msgText, wire.RuleType)
				toldText = true
			}
		case tokStart:
			m := n.elem(s.elemSpace(s.tok.name), s.tok.name.Local)
			if m == nil {
				if !allow {
					s.fail(clip(s.tok.name.Local), msgUnknown, "")
				}
				if err := s.skip(); err != nil {
					return err
				}
				continue
			}
			list := m.kind == mList || m.kind == mStructList
			if !list && seen&(1<<m.idx) != 0 {
				s.fail(m.loc, msgRepeated, "")
				if err := s.skip(); err != nil {
					return err
				}
				continue
			}
			seen |= 1 << m.idx
			if m.readOnly {
				s.fail(m.loc, msgReadOnly, wire.RuleReadOnly)
				if err := s.skip(); err != nil {
					return err
				}
				continue
			}
			if list && m.items != nil && s.items(m, unsafe.Add(base, m.off), mark) >= m.items.Max {
				// Past the most the type allows: the rest is skipped unstored, so a hostile list
				// costs no memory beyond the bound, and finish reports the count.
				over |= 1 << m.idx
				if err := s.skip(); err != nil {
					return err
				}
				continue
			}
			beforeErrs, beforeTrunc := len(s.errs.List), s.errs.Truncated
			if list {
				err = s.item(m, base, mark, badList&(1<<m.idx) != 0)
			} else {
				err = s.member(m, base)
			}
			if err != nil {
				return err
			}
			if list && (len(s.errs.List) > beforeErrs || (s.errs.Truncated && !beforeTrunc)) {
				badList |= 1 << m.idx
			}
		case tokEnd:
			if m := n.text; m != nil {
				raw := s.text[from:]
				switch {
				case m.readOnly:
					if len(trimSpace(raw)) > 0 {
						s.fail(m.loc, msgReadOnly, wire.RuleReadOnly)
					}
				case m.opt && len(trimSpace(raw)) == 0:
				default:
					s.decodeText(m, unsafe.Add(base, m.off), raw, "")
				}
				s.text = s.text[:from]
			}
			s.finish(n, base, seen, over, badList, mark)
			s.omitted = s.omitted[:mark]
			return nil
		}
	}
}

// member reads the current start element, which m reads and is no list, into the struct at base.
func (s *state) member(m *member, base unsafe.Pointer) error {
	p := unsafe.Add(base, m.off)
	switch m.kind {
	case mLeaf:
		s.path = append(s.path, seg{name: m.loc})
		raw, from, mixed, err := s.leafText()
		if err != nil {
			return err
		}
		if !mixed {
			s.decodeText(m, p, raw, "")
		}
		s.text = s.text[:from]
		s.path = s.path[:len(s.path)-1]
	case mStruct:
		if m.opt {
			*(*bool)(unsafe.Add(p, m.flagOff)) = true
			p = unsafe.Add(p, m.valOff)
		}
		s.setName(m.sub, p)
		s.path = append(s.path, seg{name: m.loc})
		if err := s.structContent(m.sub, p); err != nil {
			return err
		}
		s.path = s.path[:len(s.path)-1]
	case mGroup:
		s.path = append(s.path, seg{name: m.loc})
		if err := s.structContent(m.sub, base); err != nil {
			return err
		}
		s.path = s.path[:len(s.path)-1]
	}
	return nil
}

// item reads the current start element, one item of the list m, into the struct at base, whose
// omitted counts start at mark. badItem says an earlier item of the list failed.
func (s *state) item(m *member, base unsafe.Pointer, mark int, badItem bool) error {
	p := unsafe.Add(base, m.off)
	idx := s.items(m, p, mark)
	var (
		elem  unsafe.Pointer
		spare reflect.Value
	)
	if s.discards(m.items, badItem) {
		// The list does not grow for a request that is already refused: every further item goes
		// into the same value, so a hostile list costs no memory past its first mistake.
		if o := s.omittedAt(mark, m.idx); o != nil {
			o.n++
		} else {
			s.omitted = append(s.omitted, omitted{idx: m.idx, n: 1})
		}
		spare = s.borrow(m.ft.Elem())
		elem = spare.UnsafePointer()
	} else {
		elem = grow(m, p)
	}
	s.path = append(s.path, seg{name: m.loc}, seg{idx: idx, isIdx: true})
	if m.kind == mList {
		raw, from, mixed, err := s.leafText()
		if err != nil {
			return err
		}
		if !mixed {
			s.decodeText(m, elem, raw, "")
		}
		s.text = s.text[:from]
	} else {
		s.setName(m.sub, elem)
		if err := s.structContent(m.sub, elem); err != nil {
			return err
		}
	}
	s.path = s.path[:len(s.path)-2]
	if spare.IsValid() {
		s.spare = append(s.spare, spare)
	}
	return nil
}

// finish reports what the struct n at base lacks once its element has ended: a required member
// not sent, and a list outside its count or with a repeated item.
func (s *state) finish(n *node, base unsafe.Pointer, seen, over, badList uint64, mark int) {
	for _, m := range n.all {
		switch {
		case m.kind == mGroup && seen&(1<<m.idx) == 0:
			s.path = append(s.path, seg{name: m.loc})
			s.finish(m.sub, base, 0, 0, 0, len(s.omitted))
			s.path = s.path[:len(s.path)-1]
		case m.kind == mList || m.kind == mStructList:
			hdr := (*sliceHeader)(unsafe.Add(base, m.off))
			if m.items == nil {
				continue
			}
			count := s.items(m, unsafe.Pointer(hdr), mark)
			if over&(1<<m.idx) != 0 || count < m.items.Min {
				if !s.full() {
					s.errs.List = append(s.errs.List, jsoncodec.FieldError{Location: s.loc(m.loc), Message: m.items.Message, Rule: wire.RuleItems, Min: int64(m.items.Min), Max: int64(m.items.Max)})
				}
				continue
			}
			// Items are left out only when a repeat could no longer be reported.
			if m.items.Dup != nil && hdr.len > 1 && hdr.len == count && badList&(1<<m.idx) == 0 {
				if i := m.items.Dup(hdr.data, hdr.len); i >= 0 && !s.full() {
					s.fail(m.loc+"["+strconv.Itoa(i)+"]", wire.UniqueMessage, wire.RuleUnique)
				}
			}
		case m.required && seen&(1<<m.idx) == 0:
			if m.text {
				continue // the text of an element is there, empty, whenever the element is
			}
			s.fail(m.loc, msgRequired, wire.RuleRequired)
		}
	}
}
