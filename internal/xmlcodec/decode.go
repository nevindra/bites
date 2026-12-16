package xmlcodec

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"reflect"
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

type binding struct{ prefix, uri string }

// state is the scratch of one Decode call. It is pooled; what it hands out is copied into the
// slab, so nothing in it reaches user code (ADR 0008).
type state struct {
	d       *xml.Decoder
	plan    *Decoder
	slab    *wire.Slab
	errs    *jsoncodec.Errors
	depth   int
	open    []xml.Name // the raw names of the open elements, to match their end tags
	marks   []int      // len(ns) when each open element started
	ns      []binding
	path    []seg
	text    []byte
	locBuf  []byte
	charset string
	// rd and csr are made once for the pooled state: the reader over the body, and the
	// CharsetReader method value, which would otherwise cost an allocation each per request.
	rd  bytes.Reader
	csr func(string, io.Reader) (io.Reader, error)
}

var statePool = sync.Pool{New: func() any {
	s := new(state)
	s.csr = s.charsetReader
	return s
}}

func (s *state) reset() {
	s.d, s.plan, s.slab, s.errs = nil, nil, nil, nil
	s.rd.Reset(nil) // the body is the request's; the pool keeps no reference to it
	s.depth, s.charset = 0, ""
	s.open, s.marks = emptied(s.open), emptied(s.marks)
	s.ns, s.path = emptied(s.ns), emptied(s.path)
	if cap(s.text) > maxPooled {
		s.text = nil
	}
	if cap(s.locBuf) > maxPooled {
		s.locBuf = nil
	}
	s.text, s.locBuf = s.text[:0], s.locBuf[:0]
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
// value are copies in slab.
func (d *Decoder) Decode(body []byte, dst unsafe.Pointer, slab *wire.Slab, errs *jsoncodec.Errors) error {
	s := statePool.Get().(*state)
	defer func() {
		s.reset()
		statePool.Put(s)
	}()
	s.plan, s.slab, s.errs = d, slab, errs
	s.rd.Reset(bytes.TrimPrefix(body, bom))
	s.d = xml.NewDecoder(&s.rd)
	s.d.CharsetReader = s.csr
	var start xml.StartElement
	for {
		tok, err := s.next()
		if err == io.EOF {
			return &BodyError{Status: 400, Message: msgNoRoot}
		}
		if err != nil {
			return err
		}
		if st, ok := tok.(xml.StartElement); ok {
			start = st
			break
		}
		if cd, ok := tok.(xml.CharData); ok && !isSpace(cd) {
			return s.syntax(errors.New("text before the root element"))
		}
	}
	root := d.root
	space := s.elemSpace(start.Name)
	if start.Name.Local != root.local || (root.space != "" && space != root.space) {
		msg := "expected the element " + root.local
		if root.space != "" {
			msg += " in the namespace " + root.space
		}
		return &BodyError{Status: 400, Message: msg}
	}
	s.setName(root, dst)
	if err := s.structContent(root, dst, &start); err != nil {
		return err
	}
	for {
		tok, err := s.next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.Comment:
		case xml.ProcInst:
			if strings.EqualFold(t.Target, "xml") {
				return s.syntax(errors.New("XML declaration after the root element"))
			}
		case xml.CharData:
			if !isSpace(t) {
				return &BodyError{Status: 400, Message: msgTrailing}
			}
		default:
			return &BodyError{Status: 400, Message: msgTrailing}
		}
	}
}

// charsetReader is called by the tokenizer for an encoding declared other than UTF-8: it records
// the label for the 415 and refuses.
func (s *state) charsetReader(label string, _ io.Reader) (io.Reader, error) {
	s.charset = label
	return nil, errors.New("xmlcodec: only UTF-8 is read")
}

// next returns the next token, keeping the open elements, their namespaces and the depth. An
// end tag that does not match its start, a DTD, an encoding other than UTF-8 and a body that ends
// inside an element are its errors; io.EOF is returned as it is only outside every element.
func (s *state) next() (xml.Token, error) {
	tok, err := s.d.RawToken()
	if err != nil {
		if s.charset != "" {
			label := s.charset
			if len(label) > maxEchoed {
				label = label[:maxEchoed]
			}
			return nil, &BodyError{Status: 415, Message: "the body must be encoded as UTF-8, not " + strconv.Quote(label), cause: err}
		}
		if err == io.EOF {
			if len(s.open) > 0 {
				return nil, s.syntax(io.ErrUnexpectedEOF)
			}
			return nil, io.EOF
		}
		return nil, s.syntax(err)
	}
	switch t := tok.(type) {
	case xml.StartElement:
		s.depth++
		if s.depth > s.plan.o.MaxDepth {
			return nil, &BodyError{Status: 400, Message: msgNested, cause: ErrDepth}
		}
		s.open = append(s.open, t.Name)
		s.marks = append(s.marks, len(s.ns))
		const (
			xmlNS   = "http://www.w3.org/XML/1998/namespace"
			xmlnsNS = "http://www.w3.org/2000/xmlns/"
		)
		for _, a := range t.Attr {
			switch {
			case a.Name.Space == "" && a.Name.Local == "xmlns":
				if a.Value == xmlNS || a.Value == xmlnsNS {
					return nil, s.syntax(errors.New("a reserved namespace cannot be bound as the default namespace"))
				}
				s.ns = append(s.ns, binding{"", a.Value})
			case a.Name.Space == "xmlns":
				if a.Value == "" {
					// XML Namespaces 1.0 has no way to undeclare a prefix.
					return nil, s.syntax(errors.New("a namespace prefix bound to nothing"))
				}
				if a.Name.Local == "xmlns" || a.Value == xmlnsNS {
					return nil, s.syntax(errors.New("the xmlns prefix and namespace cannot be declared or bound"))
				}
				if a.Name.Local == "xml" && a.Value != xmlNS {
					return nil, s.syntax(errors.New("the xml prefix cannot be bound to another namespace"))
				}
				if a.Name.Local != "xml" && a.Value == xmlNS {
					return nil, s.syntax(errors.New("the xml namespace cannot be bound to another prefix"))
				}
				s.ns = append(s.ns, binding{a.Name.Local, a.Value})
			}
		}
		// Checked once every declaration of the element is in scope, since they cover it too.
		if !s.declared(t.Name.Space) {
			return nil, s.syntax(errors.New("an undeclared namespace prefix"))
		}
		for _, a := range t.Attr {
			if a.Name.Space != "xmlns" && !s.declared(a.Name.Space) {
				return nil, s.syntax(errors.New("an undeclared namespace prefix"))
			}
		}
	case xml.EndElement:
		top := len(s.open) - 1
		if top < 0 || s.open[top] != t.Name {
			return nil, s.syntax(errors.New("an end tag that does not match its start tag"))
		}
		s.open = s.open[:top]
		s.ns = s.ns[:s.marks[top]]
		s.marks = s.marks[:top]
		s.depth--
	case xml.Directive:
		return nil, &BodyError{Status: 400, Message: msgDTD}
	}
	return tok, nil
}

func (s *state) syntax(cause error) error {
	msg := "invalid XML at byte "
	if errors.Is(cause, io.ErrUnexpectedEOF) {
		msg = "unexpected end of XML at byte "
	}
	return &BodyError{Status: 400, Message: msg + strconv.FormatInt(s.d.InputOffset(), 10), cause: cause}
}

func (s *state) lookup(prefix string) *binding {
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
func (s *state) elemSpace(n xml.Name) string {
	if n.Space == "xml" {
		return xmlNS
	}
	if b := s.lookup(n.Space); b != nil {
		return b.uri
	}
	return ""
}

// attrSpace is the namespace of an attribute's name: an attribute with no prefix has none.
func (s *state) attrSpace(n xml.Name) string {
	if n.Space == "" {
		return ""
	}
	return s.elemSpace(n)
}

// ignored reports an attribute no member reads and none is counted as unknown: a namespace
// declaration, or one in the xsi namespace.
func (s *state) ignored(a xml.Attr) bool {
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

func (s *state) add(e jsoncodec.FieldError) {
	if len(s.errs.List) >= s.plan.o.MaxErrors {
		s.errs.Truncated = true
		return
	}
	s.errs.List = append(s.errs.List, e)
}

func (s *state) fail(extra, msg, rule string) {
	s.add(jsoncodec.FieldError{Location: s.loc(extra), Message: msg, Rule: rule})
}

// failText records the error a text decoder returned, with its rule and bounds.
func (s *state) failText(extra string, err error) {
	var te *wire.TextError
	if !errors.As(err, &te) {
		s.fail(extra, "expected a valid value", wire.RuleType)
		return
	}
	s.add(jsoncodec.FieldError{Location: s.loc(extra), Message: te.Error(), Rule: te.Rule, Min: te.Min, Max: te.Max, Float: te.Float, MinF: te.MinF, MaxF: te.MaxF, ExMin: te.ExMin, ExMax: te.ExMax, Format: te.Format})
}

// setName fills a struct's XMLName with the name the plan expects, which is the name it read.
func (s *state) setName(n *node, base unsafe.Pointer) {
	if n.hasName {
		*(*xml.Name)(unsafe.Add(base, n.nameOff)) = xml.Name{Space: n.space, Local: n.local}
	}
}

// decodeText decodes raw into the leaf m at dst, located at extra.
func (s *state) decodeText(m *member, dst unsafe.Pointer, raw []byte, extra string) {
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
// s.text[from:]. A child element is a mistake at the element, and is skipped; mixed reports one,
// and then the text is not the element's value and is not to be decoded.
func (s *state) leafText(start *xml.StartElement) (from int, mixed bool, err error) {
	if !s.plan.o.AllowUnknown {
		for _, a := range start.Attr {
			if !s.ignored(a) {
				s.fail("@"+clip(a.Name.Local), msgUnknown, "")
			}
		}
	}
	from = len(s.text)
	for {
		tok, err := s.next()
		if err != nil {
			return from, mixed, err
		}
		switch t := tok.(type) {
		case xml.CharData:
			s.text = append(s.text, t...)
		case xml.StartElement:
			if !mixed {
				s.fail("", msgNotText, wire.RuleType)
				mixed = true
			}
			if err := s.skip(); err != nil {
				return from, mixed, err
			}
		case xml.EndElement:
			return from, mixed, nil
		}
	}
}

type sliceHeader struct {
	data     unsafe.Pointer
	len, cap int
}

// grow appends a zero element to the slice of m at p and returns its address.
func grow(m *member, p unsafe.Pointer) unsafe.Pointer {
	hdr := (*sliceHeader)(p)
	sv := reflect.NewAt(m.ft, p).Elem()
	n := hdr.len
	if n == hdr.cap {
		sv.Grow(max(n, 4))
	}
	sv.SetLen(n + 1)
	sv.Index(n).SetZero()
	return unsafe.Add(hdr.data, uintptr(n)*m.elemSize)
}

// structContent reads the attributes and the content of the element start into the struct (or
// group) n whose fields count from base, up to the element's end tag.
func (s *state) structContent(n *node, base unsafe.Pointer, start *xml.StartElement) error {
	var seen, over, badList uint64
	allow := s.plan.o.AllowUnknown
	for _, a := range start.Attr {
		if s.ignored(a) {
			continue
		}
		m := n.attr(s.attrSpace(a.Name), a.Name.Local)
		switch {
		case m == nil:
			if !allow {
				s.fail("@"+clip(a.Name.Local), msgUnknown, "")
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
		s.decodeAttr(m, unsafe.Add(base, m.off), a.Value)
	}
	from := len(s.text)
	toldText := false
	for {
		tok, err := s.next()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.CharData:
			switch {
			case n.text != nil:
				s.text = append(s.text, t...)
			case !toldText && !isSpace(t):
				s.fail("", msgText, wire.RuleType)
				toldText = true
			}
		case xml.StartElement:
			m := n.elem(s.elemSpace(t.Name), t.Name.Local)
			if m == nil {
				if !allow {
					s.fail(clip(t.Name.Local), msgUnknown, "")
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
			if list && m.items != nil && (*sliceHeader)(unsafe.Add(base, m.off)).len >= m.items.Max {
				// Past the most the type allows: the rest is skipped unstored, so a hostile list
				// costs no memory beyond the bound, and finish reports the count.
				over |= 1 << m.idx
				if err := s.skip(); err != nil {
					return err
				}
				continue
			}
			beforeErrs, beforeTrunc := len(s.errs.List), s.errs.Truncated
			if err := s.member(m, base, &t); err != nil {
				return err
			}
			if list && (len(s.errs.List) > beforeErrs || (s.errs.Truncated && !beforeTrunc)) {
				badList |= 1 << m.idx
			}
		case xml.EndElement:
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
			s.finish(n, base, seen, over, badList)
			return nil
		}
	}
}

// decodeAttr decodes an attribute's value, located at the member.
func (s *state) decodeAttr(m *member, dst unsafe.Pointer, v string) {
	if m.trim {
		v = strings.Trim(v, " \t\r\n")
	}
	// The value is a string the tokenizer made for this attribute alone: it is kept as it is.
	if err := m.dec(dst, v); err != nil {
		s.failText(m.loc, err)
	}
}

// member reads the element start, which m reads, into the struct at base.
func (s *state) member(m *member, base unsafe.Pointer, start *xml.StartElement) error {
	p := unsafe.Add(base, m.off)
	switch m.kind {
	case mLeaf:
		s.path = append(s.path, seg{name: m.loc})
		from, mixed, err := s.leafText(start)
		if err != nil {
			return err
		}
		if !mixed {
			s.decodeText(m, p, s.text[from:], "")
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
		if err := s.structContent(m.sub, p, start); err != nil {
			return err
		}
		s.path = s.path[:len(s.path)-1]
	case mGroup:
		s.path = append(s.path, seg{name: m.loc})
		if err := s.structContent(m.sub, base, start); err != nil {
			return err
		}
		s.path = s.path[:len(s.path)-1]
	case mList, mStructList:
		idx := (*sliceHeader)(p).len
		elem := grow(m, p)
		s.path = append(s.path, seg{name: m.loc}, seg{idx: idx, isIdx: true})
		if m.kind == mList {
			from, mixed, err := s.leafText(start)
			if err != nil {
				return err
			}
			if !mixed {
				s.decodeText(m, elem, s.text[from:], "")
			}
			s.text = s.text[:from]
		} else {
			s.setName(m.sub, elem)
			if err := s.structContent(m.sub, elem, start); err != nil {
				return err
			}
		}
		s.path = s.path[:len(s.path)-2]
	}
	return nil
}

// finish reports what the struct n at base lacks once its element has ended: a required member
// not sent, and a list outside its count or with a repeated item.
func (s *state) finish(n *node, base unsafe.Pointer, seen, over, badList uint64) {
	for _, m := range n.all {
		switch {
		case m.kind == mGroup && seen&(1<<m.idx) == 0:
			s.path = append(s.path, seg{name: m.loc})
			s.finish(m.sub, base, 0, 0, 0)
			s.path = s.path[:len(s.path)-1]
		case m.kind == mList || m.kind == mStructList:
			hdr := (*sliceHeader)(unsafe.Add(base, m.off))
			if m.items == nil {
				continue
			}
			if over&(1<<m.idx) != 0 || hdr.len < m.items.Min {
				s.add(jsoncodec.FieldError{Location: s.loc(m.loc), Message: m.items.Message, Rule: wire.RuleItems, Min: int64(m.items.Min), Max: int64(m.items.Max)})
				continue
			}
			if m.items.Dup != nil && hdr.len > 1 && badList&(1<<m.idx) == 0 {
				if i := m.items.Dup(hdr.data, hdr.len); i >= 0 {
					s.add(jsoncodec.FieldError{Location: s.loc(m.loc + "[" + strconv.Itoa(i) + "]"), Message: wire.UniqueMessage, Rule: wire.RuleUnique})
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
