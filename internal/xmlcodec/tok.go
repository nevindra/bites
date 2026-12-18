package xmlcodec

import (
	"bytes"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
	"unsafe"
)

// tokKind is the kind of token produced by tokenizer.next.
type tokKind uint8

const (
	tokEOF tokKind = iota
	tokStart
	tokEnd
	tokCharData
	tokComment
	tokProcInst
	tokDirective
)

// rawName is an XML QName broken into prefix (Space) and local name (Local). Its string headers
// borrow directly from the input slice (or pooled scratch) and never escape to user code.
// Its layout matches encoding/xml.Name ({Space, Local string}) so setName can write compile-time
// plan names directly into a struct's XMLName field without importing encoding/xml.
type rawName struct {
	Space string
	Local string
}

// rawAttr is one attribute on the current start tag. Value is a zero-copy slice of the input
// body when no entity decoding or whitespace normalization was needed, or a slice into the
// tokenizer's pooled attrBuf otherwise.
type rawAttr struct {
	Name  rawName
	Value []byte
}

// tokenizer is a zero-allocation streaming pull-tokenizer over an XML 1.0 byte slice.
// It validates UTF-8, XML 1.0 character ranges, names, comments, CDATA, processing instructions
// and the five predefined entities plus numeric character references, and flags any <!...>
// directive (DTD / ENTITY) as tokDirective so the caller can refuse it without expanding anything.
type tokenizer struct {
	src           []byte
	pos           int
	kind          tokKind
	name          rawName
	text          []byte // CharData / CDATA payload or PI target bytes
	attrs         []rawAttr
	attrBuf       []byte // backing buffer for unescaped/normalized attribute values of the current start tag
	charBuf       []byte // backing buffer for unescaped/normalized CharData of the current token
	pendingEnd    rawName
	hasPendingEnd bool
	fromBuf       bool   // true when t.text aliases t.charBuf instead of immutable t.src
	charset       string // non-UTF-8 encoding declared in <?xml ...?>
}

func (t *tokenizer) init(src []byte) {
	t.src = src
	t.pos = 0
	t.kind = tokEOF
	t.name = rawName{}
	t.text = nil
	t.attrs = t.attrs[:0]
	t.attrBuf = t.attrBuf[:0]
	t.charBuf = t.charBuf[:0]
	t.pendingEnd = rawName{}
	t.hasPendingEnd = false
	t.charset = ""
}

func (t *tokenizer) reset() {
	t.src = nil
	t.pos = 0
	t.kind = tokEOF
	t.name = rawName{}
	t.text = nil
	t.pendingEnd = rawName{}
	t.hasPendingEnd = false
	t.charset = ""
	if cap(t.attrs) > maxPooledItems {
		t.attrs = nil
	} else {
		clear(t.attrs[:cap(t.attrs)])
		t.attrs = t.attrs[:0]
	}
	if cap(t.attrBuf) > maxPooled {
		t.attrBuf = nil
	} else {
		t.attrBuf = t.attrBuf[:0]
	}
	if cap(t.charBuf) > maxPooled {
		t.charBuf = nil
	} else {
		t.charBuf = t.charBuf[:0]
	}
}

func bstr(b []byte) string {
	return unsafe.String(unsafe.SliceData(b), len(b))
}

func isXMLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// isValidXMLChar reports whether r is a legal XML 1.0 Char (Fifth Edition §2.2).
func isValidXMLChar(r rune) bool {
	return r == 0x09 || r == 0x0A || r == 0x0D ||
		(r >= 0x20 && r <= 0xD7FF) ||
		(r >= 0xE000 && r <= 0xFFFD) ||
		(r >= 0x10000 && r <= 0x10FFFF)
}

// isNameStartRune reports whether r is an XML 1.0 NameStartChar excluding ':' (an NCName start).
func isNameStartRune(r rune) bool {
	if r < 0x80 {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
	}
	return (r >= 0xC0 && r <= 0xD6) ||
		(r >= 0xD8 && r <= 0xF6) ||
		(r >= 0xF8 && r <= 0x2FF) ||
		(r >= 0x370 && r <= 0x37D) ||
		(r >= 0x37F && r <= 0x1FFF) ||
		(r >= 0x200C && r <= 0x200D) ||
		(r >= 0x2070 && r <= 0x218F) ||
		(r >= 0x2C00 && r <= 0x2FEF) ||
		(r >= 0x3001 && r <= 0xD7FF) ||
		(r >= 0xF900 && r <= 0xFDCF) ||
		(r >= 0xFDF0 && r <= 0xFFFD) ||
		(r >= 0x10000 && r <= 0xEFFFF)
}

// isNameRune reports whether r is an XML 1.0 NameChar excluding ':' (an NCName continuation).
func isNameRune(r rune) bool {
	if r < 0x80 {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.'
	}
	return isNameStartRune(r) || r == 0xB7 || (r >= 0x0300 && r <= 0x036F) || (r >= 0x203F && r <= 0x2040)
}

// isValidNCName reports whether s is a non-empty XML 1.0 NCName (no ':').
func isValidNCName(s string) bool {
	if len(s) == 0 {
		return false
	}
	// Fast ASCII check for the common case.
	c := s[0]
	if c < 0x80 {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
			return false
		}
		i := 1
		for i < len(s) && s[i] < 0x80 {
			b := s[i]
			if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-' || b == '.') {
				return false
			}
			i++
		}
		if i == len(s) {
			return true
		}
		s = s[i:]
		for len(s) > 0 {
			r, sz := utf8.DecodeRuneInString(s)
			if r == utf8.RuneError && sz == 1 || !isNameRune(r) {
				return false
			}
			s = s[sz:]
		}
		return true
	}
	r, sz := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError && sz == 1 || !isNameStartRune(r) {
		return false
	}
	s = s[sz:]
	for len(s) > 0 {
		r, sz = utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && sz == 1 || !isNameRune(r) {
			return false
		}
		s = s[sz:]
	}
	return true
}

// asciiNameStart and asciiNameChar speed up QName scanning for ASCII names.
var asciiNameStart = [128]bool{
	'A': true, 'B': true, 'C': true, 'D': true, 'E': true, 'F': true, 'G': true, 'H': true,
	'I': true, 'J': true, 'K': true, 'L': true, 'M': true, 'N': true, 'O': true, 'P': true,
	'Q': true, 'R': true, 'S': true, 'T': true, 'U': true, 'V': true, 'W': true, 'X': true,
	'Y': true, 'Z': true, '_': true,
	'a': true, 'b': true, 'c': true, 'd': true, 'e': true, 'f': true, 'g': true, 'h': true,
	'i': true, 'j': true, 'k': true, 'l': true, 'm': true, 'n': true, 'o': true, 'p': true,
	'q': true, 'r': true, 's': true, 't': true, 'u': true, 'v': true, 'w': true, 'x': true,
	'y': true, 'z': true,
}

var asciiNameChar = [128]bool{
	'-': true, '.': true,
	'0': true, '1': true, '2': true, '3': true, '4': true, '5': true, '6': true, '7': true, '8': true, '9': true,
	'A': true, 'B': true, 'C': true, 'D': true, 'E': true, 'F': true, 'G': true, 'H': true,
	'I': true, 'J': true, 'K': true, 'L': true, 'M': true, 'N': true, 'O': true, 'P': true,
	'Q': true, 'R': true, 'S': true, 'T': true, 'U': true, 'V': true, 'W': true, 'X': true,
	'Y': true, 'Z': true, '_': true,
	'a': true, 'b': true, 'c': true, 'd': true, 'e': true, 'f': true, 'g': true, 'h': true,
	'i': true, 'j': true, 'k': true, 'l': true, 'm': true, 'n': true, 'o': true, 'p': true,
	'q': true, 'r': true, 's': true, 't': true, 'u': true, 'v': true, 'w': true, 'x': true,
	'y': true, 'z': true,
}

// readNCName scans one XML NCName (no ':') starting at t.pos.
func (t *tokenizer) readNCName() ([]byte, error) {
	src := t.src
	start := t.pos
	if start >= len(src) {
		return nil, io.ErrUnexpectedEOF
	}
	c := src[start]
	if c < 0x80 {
		if !asciiNameStart[c] {
			return nil, errors.New("expected an XML name")
		}
		i := start + 1
		for i < len(src) {
			b := src[i]
			if b < 0x80 {
				if !asciiNameChar[b] {
					t.pos = i
					return src[start:i], nil
				}
				i++
				continue
			}
			r, sz := utf8.DecodeRune(src[i:])
			if r == utf8.RuneError && sz == 1 {
				t.pos = i
				return nil, errors.New("invalid UTF-8 in XML name")
			}
			if !isNameRune(r) {
				t.pos = i
				return src[start:i], nil
			}
			i += sz
		}
		t.pos = i
		return src[start:i], nil
	}
	r, sz := utf8.DecodeRune(src[start:])
	if r == utf8.RuneError && sz == 1 || !isNameStartRune(r) {
		return nil, errors.New("expected an XML name")
	}
	i := start + sz
	for i < len(src) {
		b := src[i]
		if b < 0x80 {
			if !asciiNameChar[b] {
				break
			}
			i++
			continue
		}
		r, sz = utf8.DecodeRune(src[i:])
		if r == utf8.RuneError && sz == 1 {
			t.pos = i
			return nil, errors.New("invalid UTF-8 in XML name")
		}
		if !isNameRune(r) {
			break
		}
		i += sz
	}
	t.pos = i
	return src[start:i], nil
}

// readQName scans an XML QName (NCName or NCName:NCName).
func (t *tokenizer) readQName() (rawName, error) {
	first, err := t.readNCName()
	if err != nil {
		return rawName{}, err
	}
	if t.pos < len(t.src) && t.src[t.pos] == ':' {
		t.pos++
		second, err := t.readNCName()
		if err != nil {
			return rawName{}, err
		}
		if t.pos < len(t.src) && t.src[t.pos] == ':' {
			return rawName{}, errors.New("unexpected second colon in XML name")
		}
		return rawName{Space: bstr(first), Local: bstr(second)}, nil
	}
	return rawName{Local: bstr(first)}, nil
}

func (t *tokenizer) skipSpace() int {
	src := t.src
	start := t.pos
	i := start
	for i < len(src) && isXMLSpace(src[i]) {
		i++
	}
	t.pos = i
	return i - start
}

// next advances the tokenizer to the next token. It returns io.EOF only when at the end of src.
func (t *tokenizer) next() (tokKind, error) {
	if t.hasPendingEnd {
		t.hasPendingEnd = false
		t.kind = tokEnd
		t.name = t.pendingEnd
		t.pendingEnd = rawName{}
		return tokEnd, nil
	}
	src := t.src
	if t.pos >= len(src) {
		t.kind = tokEOF
		return tokEOF, io.EOF
	}
	if src[t.pos] != '<' {
		return t.readCharData()
	}
	// Starts with '<'.
	if t.pos+1 >= len(src) {
		t.pos = len(src)
		return tokEOF, io.ErrUnexpectedEOF
	}
	switch src[t.pos+1] {
	case '/':
		return t.readEndTag()
	case '!':
		return t.readBang()
	case '?':
		return t.readProcInst()
	default:
		return t.readStartTag()
	}
}

func (t *tokenizer) readStartTag() (tokKind, error) {
	t.pos++ // skip '<'
	name, err := t.readQName()
	if err != nil {
		return tokEOF, err
	}
	t.attrs = t.attrs[:0]
	t.attrBuf = t.attrBuf[:0]
	src := t.src
	for {
		ws := t.skipSpace()
		if t.pos >= len(src) {
			return tokEOF, io.ErrUnexpectedEOF
		}
		c := src[t.pos]
		if c == '>' {
			t.pos++
			t.kind = tokStart
			t.name = name
			return tokStart, nil
		}
		if c == '/' {
			if t.pos+1 >= len(src) {
				t.pos = len(src)
				return tokEOF, io.ErrUnexpectedEOF
			}
			if src[t.pos+1] != '>' {
				return tokEOF, errors.New("expected '>' after '/' in empty-element tag")
			}
			t.pos += 2
			t.kind = tokStart
			t.name = name
			t.pendingEnd = name
			t.hasPendingEnd = true
			return tokStart, nil
		}
		if ws == 0 {
			return tokEOF, errors.New("expected whitespace before attribute")
		}
		aname, err := t.readQName()
		if err != nil {
			return tokEOF, err
		}
		t.skipSpace()
		if t.pos >= len(src) {
			return tokEOF, io.ErrUnexpectedEOF
		}
		if src[t.pos] != '=' {
			return tokEOF, errors.New("expected '=' after attribute name")
		}
		t.pos++
		t.skipSpace()
		val, err := t.readAttrValue()
		if err != nil {
			return tokEOF, err
		}
		t.attrs = append(t.attrs, rawAttr{Name: aname, Value: val})
	}
}

func (t *tokenizer) readAttrValue() ([]byte, error) {
	src := t.src
	if t.pos >= len(src) {
		return nil, io.ErrUnexpectedEOF
	}
	quote := src[t.pos]
	if quote != '"' && quote != '\'' {
		return nil, errors.New("expected quoted attribute value")
	}
	t.pos++
	start := t.pos
	// Fast path: scan until quote with no '&', '<', '\r', '\n', '\t' and only valid ASCII/UTF-8.
	i := start
	for i < len(src) {
		c := src[i]
		if c == quote {
			t.pos = i + 1
			return src[start:i], nil
		}
		if c == '&' || c == '\r' || c == '\n' || c == '\t' {
			break
		}
		if c == '<' {
			t.pos = i
			return nil, errors.New("'<' is not allowed in an attribute value")
		}
		if c < 0x20 {
			t.pos = i
			return nil, errors.New("illegal control character in attribute value")
		}
		if c >= 0x80 {
			r, sz := utf8.DecodeRune(src[i:])
			if r == utf8.RuneError && sz == 1 {
				t.pos = i
				return nil, errors.New("invalid UTF-8 in attribute value")
			}
			if !isValidXMLChar(r) {
				t.pos = i
				return nil, errors.New("illegal Unicode character in attribute value")
			}
			i += sz
			continue
		}
		i++
	}
	if i >= len(src) {
		t.pos = len(src)
		return nil, io.ErrUnexpectedEOF
	}
	// Slow path: decode into t.attrBuf. Record offset so subsequent appends never alias earlier
	// attributes if attrBuf grows (we re-slice into attrBuf after, wait: if attrBuf reallocates,
	// earlier attrs' Value slices stay valid on the old backing array! So this is completely safe!).
	bufStart := len(t.attrBuf)
	t.attrBuf = append(t.attrBuf, src[start:i]...)
	for i < len(src) {
		c := src[i]
		if c == quote {
			t.pos = i + 1
			return t.attrBuf[bufStart:], nil
		}
		switch c {
		case '<':
			t.pos = i
			return nil, errors.New("'<' is not allowed in an attribute value")
		case '&':
			r, nextPos, err := decodeEntity(src, i)
			if err != nil {
				t.pos = i
				return nil, err
			}
			t.attrBuf = utf8.AppendRune(t.attrBuf, r)
			i = nextPos
		case '\r':
			// XML 1.0 §2.11 + §3.3.3: \r\n -> single space, lone \r -> space.
			if i+1 < len(src) && src[i+1] == '\n' {
				i++
			}
			t.attrBuf = append(t.attrBuf, ' ')
			i++
		case '\n', '\t':
			// XML 1.0 §3.3.3: literal whitespace characters normalize to space in attribute values.
			t.attrBuf = append(t.attrBuf, ' ')
			i++
		default:
			if c < 0x20 {
				t.pos = i
				return nil, errors.New("illegal control character in attribute value")
			}
			if c >= 0x80 {
				r, sz := utf8.DecodeRune(src[i:])
				if r == utf8.RuneError && sz == 1 {
					t.pos = i
					return nil, errors.New("invalid UTF-8 in attribute value")
				}
				if !isValidXMLChar(r) {
					t.pos = i
					return nil, errors.New("illegal Unicode character in attribute value")
				}
				t.attrBuf = append(t.attrBuf, src[i:i+sz]...)
				i += sz
				continue
			}
			t.attrBuf = append(t.attrBuf, c)
			i++
		}
	}
	t.pos = len(src)
	return nil, io.ErrUnexpectedEOF
}

func (t *tokenizer) readEndTag() (tokKind, error) {
	t.pos += 2 // skip "</"
	name, err := t.readQName()
	if err != nil {
		return tokEOF, err
	}
	t.skipSpace()
	if t.pos >= len(t.src) {
		return tokEOF, io.ErrUnexpectedEOF
	}
	if t.src[t.pos] != '>' {
		return tokEOF, errors.New("expected '>' at end of closing tag")
	}
	t.pos++
	t.kind = tokEnd
	t.name = name
	return tokEnd, nil
}

func (t *tokenizer) readBang() (tokKind, error) {
	src := t.src
	rest := src[t.pos:]
	// Comment: <!-- ... -->
	if bytes.HasPrefix(rest, []byte("<!--")) {
		i := t.pos + 4
		for i < len(src) {
			c := src[i]
			if c == '-' && i+1 < len(src) && src[i+1] == '-' {
				if i+2 >= len(src) {
					t.pos = len(src)
					return tokEOF, io.ErrUnexpectedEOF
				}
				if src[i+2] != '>' {
					t.pos = i
					return tokEOF, errors.New("'--' is not allowed inside an XML comment")
				}
				t.pos = i + 3
				t.kind = tokComment
				return tokComment, nil
			}
			if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
				t.pos = i
				return tokEOF, errors.New("illegal control character in comment")
			}
			if c >= 0x80 {
				r, sz := utf8.DecodeRune(src[i:])
				if r == utf8.RuneError && sz == 1 || !isValidXMLChar(r) {
					t.pos = i
					return tokEOF, errors.New("invalid character in comment")
				}
				i += sz
				continue
			}
			i++
		}
		t.pos = len(src)
		return tokEOF, io.ErrUnexpectedEOF
	}
	// CDATA: <![CDATA[ ... ]]>
	if bytes.HasPrefix(rest, []byte("<![CDATA[")) {
		start := t.pos + 9
		i := start
		hasCR := false
		for i < len(src) {
			c := src[i]
			if c == ']' && i+2 < len(src) && src[i+1] == ']' && src[i+2] == '>' {
				t.pos = i + 3
				t.kind = tokCharData
				if !hasCR {
					t.text = src[start:i]
					t.fromBuf = false
					return tokCharData, nil
				}
				t.charBuf = normalizeCR(t.charBuf[:0], src[start:i])
				t.text = t.charBuf
				t.fromBuf = true
				return tokCharData, nil
			}
			if c == '\r' {
				hasCR = true
				i++
				continue
			}
			if c < 0x20 && c != '\t' && c != '\n' {
				t.pos = i
				return tokEOF, errors.New("illegal control character in CDATA")
			}
			if c >= 0x80 {
				r, sz := utf8.DecodeRune(src[i:])
				if r == utf8.RuneError && sz == 1 || !isValidXMLChar(r) {
					t.pos = i
					return tokEOF, errors.New("invalid character in CDATA")
				}
				i += sz
				continue
			}
			i++
		}
		t.pos = len(src)
		return tokEOF, io.ErrUnexpectedEOF
	}
	// Any other <!...> is a directive (such as <!DOCTYPE ...>) which is refused immediately.
	t.kind = tokDirective
	return tokDirective, nil
}

func (t *tokenizer) readProcInst() (tokKind, error) {
	t.pos += 2 // skip "<?"
	target, err := t.readNCName()
	if err != nil {
		return tokEOF, err
	}
	src := t.src
	if t.pos >= len(src) {
		return tokEOF, io.ErrUnexpectedEOF
	}
	// Must be followed by whitespace or "?>".
	bodyStart := t.pos
	if !(src[t.pos] == '?' && t.pos+1 < len(src) && src[t.pos+1] == '>') {
		if !isXMLSpace(src[t.pos]) {
			return tokEOF, errors.New("expected whitespace after processing instruction target")
		}
		t.skipSpace()
		bodyStart = t.pos
	}
	i := bodyStart
	for i < len(src) {
		c := src[i]
		if c == '?' && i+1 < len(src) && src[i+1] == '>' {
			body := src[bodyStart:i]
			t.pos = i + 2
			t.kind = tokProcInst
			t.text = target
			if len(target) == 3 && (target[0] == 'x' || target[0] == 'X') && (target[1] == 'm' || target[1] == 'M') && (target[2] == 'l' || target[2] == 'L') {
				if err := t.checkXMLDecl(body); err != nil {
					return tokEOF, err
				}
			}
			return tokProcInst, nil
		}
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			t.pos = i
			return tokEOF, errors.New("illegal control character in processing instruction")
		}
		if c >= 0x80 {
			r, sz := utf8.DecodeRune(src[i:])
			if r == utf8.RuneError && sz == 1 || !isValidXMLChar(r) {
				t.pos = i
				return tokEOF, errors.New("invalid character in processing instruction")
			}
			i += sz
			continue
		}
		i++
	}
	t.pos = len(src)
	return tokEOF, io.ErrUnexpectedEOF
}

// checkXMLDecl inspects an <?xml ...?> declaration for a declared encoding other than UTF-8.
func (t *tokenizer) checkXMLDecl(body []byte) error {
	i := 0
	for i < len(body) {
		for i < len(body) && isXMLSpace(body[i]) {
			i++
		}
		if i >= len(body) {
			break
		}
		kstart := i
		for i < len(body) && body[i] < 0x80 && asciiNameChar[body[i]] {
			i++
		}
		if i == kstart {
			return errors.New("invalid attribute in XML declaration")
		}
		key := body[kstart:i]
		for i < len(body) && isXMLSpace(body[i]) {
			i++
		}
		if i >= len(body) || body[i] != '=' {
			return errors.New("expected '=' in XML declaration")
		}
		i++
		for i < len(body) && isXMLSpace(body[i]) {
			i++
		}
		if i >= len(body) || (body[i] != '"' && body[i] != '\'') {
			return errors.New("expected quoted value in XML declaration")
		}
		q := body[i]
		i++
		vstart := i
		for i < len(body) && body[i] != q {
			i++
		}
		if i >= len(body) {
			return errors.New("unterminated value in XML declaration")
		}
		val := body[vstart:i]
		i++
		if string(key) == "encoding" && !strings.EqualFold(bstr(val), "utf-8") {
			t.charset = string(val)
			return errors.New("xmlcodec: only UTF-8 is read")
		}
	}
	return nil
}

func (t *tokenizer) readCharData() (tokKind, error) {
	src := t.src
	start := t.pos
	i := start
	// Fast path: scan until '<' with no '&' and no '\r'.
	for i < len(src) {
		c := src[i]
		if c == '<' {
			t.pos = i
			t.kind = tokCharData
			t.text = src[start:i]
			t.fromBuf = false
			return tokCharData, nil
		}
		if c == '&' || c == '\r' {
			break
		}
		if c == ']' && i+2 < len(src) && src[i+1] == ']' && src[i+2] == '>' {
			t.pos = i
			return tokEOF, errors.New("']]>' is not allowed in character data")
		}
		if c < 0x20 && c != '\t' && c != '\n' {
			t.pos = i
			return tokEOF, errors.New("illegal control character in character data")
		}
		if c >= 0x80 {
			r, sz := utf8.DecodeRune(src[i:])
			if r == utf8.RuneError && sz == 1 {
				t.pos = i
				return tokEOF, errors.New("invalid UTF-8 in character data")
			}
			if !isValidXMLChar(r) {
				t.pos = i
				return tokEOF, errors.New("illegal Unicode character in character data")
			}
			i += sz
			continue
		}
		i++
	}
	if i >= len(src) {
		t.pos = len(src)
		t.kind = tokCharData
		t.text = src[start:i]
		t.fromBuf = false
		return tokCharData, nil
	}
	// Slow path: entity decoding and/or \r normalization into t.charBuf.
	buf := append(t.charBuf[:0], src[start:i]...)
	for i < len(src) {
		c := src[i]
		if c == '<' {
			break
		}
		switch c {
		case '&':
			r, nextPos, err := decodeEntity(src, i)
			if err != nil {
				t.pos = i
				return tokEOF, err
			}
			buf = utf8.AppendRune(buf, r)
			i = nextPos
		case '\r':
			if i+1 < len(src) && src[i+1] == '\n' {
				i++
			}
			buf = append(buf, '\n')
			i++
		case ']':
			if i+2 < len(src) && src[i+1] == ']' && src[i+2] == '>' {
				t.pos = i
				return tokEOF, errors.New("']]>' is not allowed in character data")
			}
			buf = append(buf, ']')
			i++
		default:
			if c < 0x20 && c != '\t' && c != '\n' {
				t.pos = i
				return tokEOF, errors.New("illegal control character in character data")
			}
			if c >= 0x80 {
				r, sz := utf8.DecodeRune(src[i:])
				if r == utf8.RuneError && sz == 1 {
					t.pos = i
					return tokEOF, errors.New("invalid UTF-8 in character data")
				}
				if !isValidXMLChar(r) {
					t.pos = i
					return tokEOF, errors.New("illegal Unicode character in character data")
				}
				buf = append(buf, src[i:i+sz]...)
				i += sz
				continue
			}
			buf = append(buf, c)
			i++
		}
	}
	t.charBuf = buf
	t.pos = i
	t.kind = tokCharData
	t.text = buf
	t.fromBuf = true
	return tokCharData, nil
}

// decodeEntity parses one predefined XML entity (&amp;, &lt;, &gt;, &quot;, &apos;) or numeric
// character reference (&#...; / &#x...;) starting at src[pos] == '&'.
func decodeEntity(src []byte, pos int) (rune, int, error) {
	semi := -1
	limit := min(len(src), pos+16)
	for j := pos + 1; j < limit; j++ {
		if src[j] == ';' {
			semi = j
			break
		}
	}
	if semi < 0 {
		return 0, pos, errors.New("unterminated entity reference")
	}
	name := src[pos+1 : semi]
	if len(name) == 0 {
		return 0, pos, errors.New("empty entity reference")
	}
	if name[0] == '#' {
		var u uint64
		var err error
		if len(name) > 1 && name[1] == 'x' {
			if len(name) == 2 {
				return 0, pos, errors.New("empty hex character reference")
			}
			u, err = parseHexRef(name[2:])
		} else {
			if len(name) == 1 {
				return 0, pos, errors.New("empty decimal character reference")
			}
			u, err = parseDecRef(name[1:])
		}
		if err != nil || u > 0x10FFFF || !isValidXMLChar(rune(u)) {
			return 0, pos, errors.New("invalid character reference")
		}
		return rune(u), semi + 1, nil
	}
	switch bstr(name) {
	case "amp":
		return '&', semi + 1, nil
	case "lt":
		return '<', semi + 1, nil
	case "gt":
		return '>', semi + 1, nil
	case "quot":
		return '"', semi + 1, nil
	case "apos":
		return '\'', semi + 1, nil
	}
	return 0, pos, errors.New("unknown entity reference")
}

func parseDecRef(b []byte) (uint64, error) {
	var v uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, errors.New("invalid decimal digit")
		}
		v = v*10 + uint64(c-'0')
		if v > 0x10FFFF {
			return 0, errors.New("character reference out of range")
		}
	}
	return v, nil
}

func parseHexRef(b []byte) (uint64, error) {
	var v uint64
	for _, c := range b {
		var d uint64
		switch {
		case c >= '0' && c <= '9':
			d = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint64(c-'A') + 10
		default:
			return 0, errors.New("invalid hex digit")
		}
		v = v<<4 | d
		if v > 0x10FFFF {
			return 0, errors.New("character reference out of range")
		}
	}
	return v, nil
}

func normalizeCR(dst, src []byte) []byte {
	for i := 0; i < len(src); i++ {
		if src[i] == '\r' {
			if i+1 < len(src) && src[i+1] == '\n' {
				i++
			}
			dst = append(dst, '\n')
			continue
		}
		dst = append(dst, src[i])
	}
	return dst
}

// formatOffset formats t.pos for syntax errors.
func (t *tokenizer) offset() string {
	return strconv.Itoa(t.pos)
}
