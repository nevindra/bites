package xmlcodec

import (
	"encoding"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"time"
	"unicode/utf8"
	"unsafe"
	"uuid"

	"github.com/nevindra/bites/internal/wire"
)

// textEncoder appends the value at p as XML text, escaped.
type textEncoder func(dst []byte, p unsafe.Pointer) ([]byte, error)

var (
	textAppender  = reflect.TypeFor[encoding.TextAppender]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
	uuidType      = reflect.TypeFor[uuid.UUID]()
	ulidType      = reflect.TypeFor[wire.ULID]()
	dateType      = reflect.TypeFor[wire.Date]()
)

// compileText returns the writer of a leaf of type t, which is not an Opt, in the field goPath,
// which the error of a value it cannot write names.
func compileText(t reflect.Type, goPath string) (textEncoder, error) {
	if msg := wire.DurationRefusal(t); msg != "" {
		return nil, errors.New(msg)
	}
	switch t {
	case timeType:
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) {
			return (*time.Time)(p).AppendFormat(dst, time.RFC3339Nano), nil
		}, nil
	case uuidType:
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) {
			return (*uuid.UUID)(p).AppendText(dst)
		}, nil
	case ulidType:
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) {
			return (*wire.ULID)(p).AppendText(dst), nil
		}, nil
	case dateType:
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) {
			return (*wire.Date)(p).AppendText(dst), nil
		}, nil
	}
	if pt := reflect.PointerTo(t); pt.Implements(textAppender) || pt.Implements(textMarshaler) {
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) {
			// Copy onto the heap so a pointer to a caller's stack value (passed via noescape)
			// never escapes into user code.
			cv := reflect.New(t)
			cv.Elem().Set(reflect.NewAt(t, p).Elem())
			v := cv.Interface()
			var b []byte
			var err error
			if a, ok := v.(encoding.TextAppender); ok {
				b, err = a.AppendText(nil)
			} else {
				b, err = v.(encoding.TextMarshaler).MarshalText()
			}
			if err != nil {
				return dst, fmt.Errorf("xmlcodec: %s (%s): %w", goPath, t, err)
			}
			return appendEscaped(dst, b), nil
		}, nil
	}
	switch t.Kind() {
	case reflect.String:
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) {
			s := *(*string)(p)
			return appendEscaped(dst, unsafe.Slice(unsafe.StringData(s), len(s))), nil
		}, nil
	case reflect.Bool:
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) { return strconv.AppendBool(dst, *(*bool)(p)), nil }, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		size := t.Size()
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) {
			var v int64
			switch size {
			case 1:
				v = int64(*(*int8)(p))
			case 2:
				v = int64(*(*int16)(p))
			case 4:
				v = int64(*(*int32)(p))
			default:
				v = *(*int64)(p)
			}
			return strconv.AppendInt(dst, v, 10), nil
		}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		size := t.Size()
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) {
			var v uint64
			switch size {
			case 1:
				v = uint64(*(*uint8)(p))
			case 2:
				v = uint64(*(*uint16)(p))
			case 4:
				v = uint64(*(*uint32)(p))
			default:
				v = *(*uint64)(p)
			}
			return strconv.AppendUint(dst, v, 10), nil
		}, nil
	case reflect.Float32:
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) {
			return appendFloat(dst, float64(*(*float32)(p)), 32, goPath)
		}, nil
	case reflect.Float64:
		return func(dst []byte, p unsafe.Pointer) ([]byte, error) {
			return appendFloat(dst, *(*float64)(p), 64, goPath)
		}, nil
	}
	return nil, fmt.Errorf("%s cannot be written as XML text: give it a MarshalText method", sourceName(t))
}

// appendFloat appends v, refusing NaN and the infinities: the decoder does not read them, and
// Go's spelling of them is not XML Schema's.
func appendFloat(dst []byte, v float64, bits int, goPath string) ([]byte, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return dst, fmt.Errorf("xmlcodec: %s is %v, which is not written as XML: answer a finite number, or make the field an Opt and leave it unset", goPath, v)
	}
	return strconv.AppendFloat(dst, v, 'g', -1, bits), nil
}

// appendEscaped appends b escaped as xml.EscapeText escapes it: the five markup characters, tab,
// newline and carriage return as character references, and a byte that is not valid UTF-8 or a
// character XML does not allow as U+FFFD.
func appendEscaped(dst, b []byte) []byte {
	last := 0
	for i := 0; i < len(b); {
		c := b[i]
		if c < utf8.RuneSelf {
			var esc string
			switch c {
			case '"':
				esc = "&#34;"
			case '\'':
				esc = "&#39;"
			case '&':
				esc = "&amp;"
			case '<':
				esc = "&lt;"
			case '>':
				esc = "&gt;"
			case '\t':
				esc = "&#x9;"
			case '\n':
				esc = "&#xA;"
			case '\r':
				esc = "&#xD;"
			default:
				if c >= 0x20 {
					i++
					continue
				}
				esc = "\uFFFD"
			}
			dst = append(dst, b[last:i]...)
			dst = append(dst, esc...)
			i++
			last = i
			continue
		}
		r, width := utf8.DecodeRune(b[i:])
		if !inCharRange(r) || (r == utf8.RuneError && width == 1) {
			dst = append(dst, b[last:i]...)
			dst = append(dst, "\uFFFD"...)
			i += width
			last = i
			continue
		}
		i += width
	}
	return append(dst, b[last:]...)
}

// inCharRange is the Char production of XML 1.0.
func inCharRange(r rune) bool {
	return r == 0x09 || r == 0x0A || r == 0x0D || r >= 0x20 && r <= 0xD7FF || r >= 0xE000 && r <= 0xFFFD || r >= 0x10000 && r <= 0x10FFFF
}

// Append appends the value at src, a *T of the type the plan was compiled for, as an XML
// document: its root element, in its namespace, with no XML declaration. On an error it returns
// dst as long as it was, with nothing of the document in it.
func (e *Encoder) Append(dst []byte, src unsafe.Pointer) ([]byte, error) {
	start := len(dst)
	dst, err := appendElement(dst, e.root, src, e.root.space, e.root.local, "", true)
	if err != nil {
		return dst[:start], err
	}
	return dst, nil
}

// appendElement writes the struct n at base as the element local. space is its namespace and
// inherited the default namespace of its parent: a different one is declared on the element.
func appendElement(dst []byte, n *node, base unsafe.Pointer, space, local, inherited string, root bool) ([]byte, error) {
	dst = append(dst, '<')
	dst = append(dst, local...)
	if space != inherited || (root && space != "") {
		dst = append(dst, ` xmlns="`...)
		dst = appendEscaped(dst, []byte(space))
		dst = append(dst, '"')
	}
	var err error
	for _, m := range n.attrs {
		p := unsafe.Add(base, m.off)
		if m.opt {
			if !*(*bool)(unsafe.Add(p, m.flagOff)) {
				continue
			}
			p = unsafe.Add(p, m.valOff)
		}
		dst = append(dst, ' ')
		switch m.space {
		case "":
		case xmlNS:
			// Bound to xml by definition, and to no other prefix (XML Namespaces 1.0 §3).
			dst = append(dst, "xml:"...)
		default:
			dst = append(dst, "xmlns:"...)
			dst = append(dst, m.nsAttr...)
			dst = append(dst, `="`...)
			dst = appendEscaped(dst, []byte(m.space))
			dst = append(dst, `" `...)
			dst = append(dst, m.nsAttr...)
			dst = append(dst, ':')
		}
		dst = append(dst, m.local...)
		dst = append(dst, `="`...)
		if dst, err = m.enc(dst, p); err != nil {
			return dst, err
		}
		dst = append(dst, '"')
	}
	dst = append(dst, '>')
	if dst, err = appendContent(dst, n, base, space); err != nil {
		return dst, err
	}
	dst = append(dst, "</"...)
	dst = append(dst, local...)
	return append(dst, '>'), nil
}

// appendContent writes the text and the child elements of the struct n at base, in field order.
func appendContent(dst []byte, n *node, base unsafe.Pointer, space string) ([]byte, error) {
	var err error
	if m := n.text; m != nil {
		p := unsafe.Add(base, m.off)
		if m.opt {
			if !*(*bool)(unsafe.Add(p, m.flagOff)) {
				p = nil
			} else {
				p = unsafe.Add(p, m.valOff)
			}
		}
		if p != nil {
			if dst, err = m.enc(dst, p); err != nil {
				return dst, err
			}
		}
	}
	for _, m := range n.elems {
		p := unsafe.Add(base, m.off)
		childSpace := space
		if m.space != "" {
			childSpace = m.space
		}
		switch m.kind {
		case mLeaf:
			if m.opt {
				if !*(*bool)(unsafe.Add(p, m.flagOff)) {
					continue
				}
				p = unsafe.Add(p, m.valOff)
			}
			dst = openTag(dst, m.local, childSpace, space)
			if dst, err = m.enc(dst, p); err != nil {
				return dst, err
			}
			dst = closeTag(dst, m.local)
		case mStruct:
			if m.opt {
				if !*(*bool)(unsafe.Add(p, m.flagOff)) {
					continue
				}
				p = unsafe.Add(p, m.valOff)
			}
			if dst, err = appendElement(dst, m.sub, p, childSpace, m.local, space, false); err != nil {
				return dst, err
			}
		case mGroup:
			// The a of a>b is written only when something inside it is.
			mark := len(dst)
			dst = openTag(dst, m.local, childSpace, space)
			inner := len(dst)
			if dst, err = appendContent(dst, m.sub, base, childSpace); err != nil {
				return dst, err
			}
			if len(dst) == inner {
				dst = dst[:mark]
				continue
			}
			dst = closeTag(dst, m.local)
		case mList, mStructList:
			hdr := (*sliceHeader)(p)
			for i := range hdr.len {
				ep := unsafe.Add(hdr.data, uintptr(i)*m.elemSize)
				if m.kind == mList {
					dst = openTag(dst, m.local, childSpace, space)
					if dst, err = m.enc(dst, ep); err != nil {
						return dst, err
					}
					dst = closeTag(dst, m.local)
					continue
				}
				if dst, err = appendElement(dst, m.sub, ep, childSpace, m.local, space, false); err != nil {
					return dst, err
				}
			}
		}
	}
	return dst, nil
}

func openTag(dst []byte, local, space, inherited string) []byte {
	dst = append(dst, '<')
	dst = append(dst, local...)
	if space != inherited {
		dst = append(dst, ` xmlns="`...)
		dst = appendEscaped(dst, []byte(space))
		dst = append(dst, '"')
	}
	return append(dst, '>')
}

func closeTag(dst []byte, local string) []byte {
	dst = append(dst, "</"...)
	dst = append(dst, local...)
	return append(dst, '>')
}
