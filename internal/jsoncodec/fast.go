package jsoncodec

import (
	"encoding/binary"
	"encoding/json/jsontext"
	"math/bits"
	"reflect"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"
	"unsafe"
	"uuid"

	"github.com/nevindra/bites/internal/wire"
)

// The fast path decodes common bodies (objects with scalars, UUID/ULID/Date/time.Time, nested
// structs, and slices) without the tokenizer: no pooled state, no Reset, one pass over the bytes.
// It accepts only a strict subset of JSON whose meaning it is sure of (strings of printable ASCII
// with no escape, integers with no fraction or exponent, each member once, every member known,
// every required member present) and gives up on anything else, leaving the tokenizer to decode
// the body again from its first byte. So every error, and every body outside the subset, is
// answered by the one decoder that always was; FuzzTheFastPathAgreesWithTheTokenizer holds the two
// to the same result (docs/research/hotpath-mac at 4d6702c).

var (
	stringType  = reflect.TypeFor[string]()
	intType     = reflect.TypeFor[int]()
	int64Type   = reflect.TypeFor[int64]()
	float64Type = reflect.TypeFor[float64]()
	boolType    = reflect.TypeFor[bool]()
)

// prepareFast reports whether n can be decoded by the fast path. It does not mutate n, so cached
// nodes stay safe for concurrent use.
func prepareFast(n *dnode, undescribed bool) bool {
	if n.kind != dStruct && n.kind != dSlice {
		return false
	}
	seen := map[*dnode]bool{}
	return canFastNode(n, undescribed, seen)
}

func canFastNode(n *dnode, undescribed bool, seen map[*dnode]bool) bool {
	switch n.kind {
	case dBool, dInt, dUint, dFloat, dString, dEnum, dUUID, dULID, dDate, dTime:
		return true
	case dOpt, dNull:
		return canFastNode(n.elem, undescribed, seen)
	case dSlice:
		if seen[n] { // a list that is its own element (type Tree []Tree)
			return true
		}
		seen[n] = true
		return canFastNode(n.elem, undescribed, seen)
	case dStruct:
		if len(n.fields) == 0 || len(n.fields) > 64 {
			return false
		}
		if seen[n] {
			return true
		}
		seen[n] = true
		for _, f := range n.fields {
			k := f.node
			if k.kind == dOpt {
				k = k.elem
			}
			if !canFastNode(k, undescribed, seen) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// decodeFast decodes body into dst when it is inside the subset, and reports whether it did.
// When it gives up dst may hold some members; the tokenizer then stores every member the body
// has, and the fast path never stores one the body lacks, so what it left is overwritten.
func (d *Decoder) decodeFast(body []byte, dst unsafe.Pointer, slab *wire.Slab) bool {
	i := skipSpace(body, 0)
	var ok bool
	if d.root.kind == dSlice {
		i, ok = fastSlice(d.root, body, i, dst, slab, 0, d.opt.MaxDepth)
	} else {
		i, ok = fastStruct(d.root, body, i, dst, slab, 0, d.opt.MaxDepth)
	}
	if !ok {
		return false
	}
	return skipSpace(body, i) == len(body)
}

func fastStruct(n *dnode, body []byte, i int, dst unsafe.Pointer, slab *wire.Slab, depth, maxDepth int) (int, bool) {
	depth++
	if depth > maxDepth {
		return i, false
	}
	if i >= len(body) || body[i] != '{' {
		return i, false
	}
	i = skipSpace(body, i+1)
	var seen uint64
	if i < len(body) && body[i] == '}' {
		i++
	} else {
		for {
			if i >= len(body) || body[i] != '"' {
				return i, false
			}
			end, ok := plainString(body, i+1)
			if !ok {
				return i, false
			}
			fi := n.lookup(body[i+1 : end])
			if fi < 0 || seen&(1<<fi) != 0 {
				return i, false
			}
			seen |= 1 << fi
			i = skipSpace(body, end+1)
			if i >= len(body) || body[i] != ':' {
				return i, false
			}
			i = skipSpace(body, i+1)
			f := &n.fields[fi]
			if f.readOnly {
				return i, false // the tokenizer answers it with a 400 naming it
			}
			vn, p := f.node, unsafe.Add(dst, f.off)
			var flag *bool
			if vn.kind == dOpt {
				flag = (*bool)(unsafe.Add(p, vn.flagOff))
				p, vn = unsafe.Add(p, vn.valOff), vn.elem
			}
			if i, ok = fastValue(vn, body, i, p, slab, depth, maxDepth); !ok {
				return i, false
			}
			if flag != nil {
				*flag = true
			}
			i = skipSpace(body, i)
			if i >= len(body) {
				return i, false
			}
			if body[i] == '}' {
				i++
				break
			}
			if body[i] != ',' {
				return i, false
			}
			i = skipSpace(body, i+1)
		}
	}
	if seen&n.fastReq != n.fastReq {
		return i, false
	}
	return i, true
}

func fastSlice(n *dnode, body []byte, i int, dst unsafe.Pointer, slab *wire.Slab, depth, maxDepth int) (int, bool) {
	depth++
	if depth > maxDepth {
		return i, false
	}
	if i >= len(body) || body[i] != '[' {
		return i, false
	}
	i = skipSpace(body, i+1)
	hdr := (*sliceHeader)(dst)
	dirty := hdr.cap
	cnt := 0
	if i < len(body) && body[i] == ']' {
		i++
	} else {
		var sv reflect.Value
		elemKind := n.elem.kind
		for {
			if n.items != nil && cnt >= n.items.Max {
				return i, false
			}
			if cnt == hdr.cap {
				if !sv.IsValid() {
					sv = reflect.NewAt(n.typ, noescape(dst)).Elem()
				}
				sv.SetLen(cnt)
				sv.Grow(max(cnt, 4))
			}
			hdr.len = cnt + 1
			elem := unsafe.Add(hdr.data, uintptr(cnt)*n.size)
			if cnt < dirty {
				if elemKind == dStruct || elemKind == dSlice || elemKind == dNull || elemKind == dOpt {
					if !sv.IsValid() {
						sv = reflect.NewAt(n.typ, noescape(dst)).Elem()
					}
					sv.Index(cnt).SetZero()
				}
			}
			var ok bool
			i, ok = fastValue(n.elem, body, i, elem, slab, depth, maxDepth)
			if !ok {
				return i, false
			}
			cnt++
			i = skipSpace(body, i)
			if i >= len(body) {
				return i, false
			}
			if body[i] == ']' {
				i++
				break
			}
			if body[i] != ',' {
				return i, false
			}
			i = skipSpace(body, i+1)
		}
	}
	if hdr.data == nil {
		hdr.data = unsafe.Pointer(&emptyBase)
	}
	hdr.len = cnt
	if n.items != nil {
		if cnt < n.items.Min {
			return i, false
		}
		if n.items.Dup != nil && n.items.Dup(hdr.data, cnt) >= 0 {
			return i, false
		}
	}
	return i, true
}

// fastValue stores the value at b[i:] in p, as n says, and returns the index after it. A value
// the next byte does not end (a number followed by '.', "truex") is refused by the caller, which
// wants space, ',' or '}'/']' there.
func fastValue(n *dnode, b []byte, i int, p unsafe.Pointer, slab *wire.Slab, depth, maxDepth int) (int, bool) {
	if i >= len(b) {
		return i, false
	}
	switch n.kind {
	case dNull:
		if len(b)-i >= 4 && string(b[i:i+4]) == "null" {
			*(*bool)(unsafe.Add(p, n.flagOff)) = false
			return i + 4, true
		}
		end, ok := fastValue(n.elem, b, i, unsafe.Add(p, n.valOff), slab, depth, maxDepth)
		if !ok {
			return i, false
		}
		*(*bool)(unsafe.Add(p, n.flagOff)) = true
		return end, true
	case dString, dEnum:
		if b[i] != '"' {
			return i, false
		}
		s, next, ok := fastString(b, i+1, slab)
		if !ok {
			return i, false
		}
		if n.kind == dEnum {
			for _, e := range n.vals {
				if s == e {
					*(*string)(p) = e // the listed string, as the tokenizer's path stores
					return next, true
				}
			}
			return i, false
		}
		if n.con.Kind != wire.ConNone && !n.con.OKString(s) {
			return i, false
		}
		*(*string)(p) = s
		return next, true
	case dBool:
		if len(b)-i >= 4 && string(b[i:i+4]) == "true" {
			*(*bool)(p) = true
			return i + 4, true
		}
		if len(b)-i >= 5 && string(b[i:i+5]) == "false" {
			*(*bool)(p) = false
			return i + 5, true
		}
		return i, false
	case dInt:
		v, end, ok := fastInt(b, i, n.bits)
		if !ok || (n.con.Kind != wire.ConNone && !n.con.OKInt(v)) || (n.ivals != nil && !slices.Contains(n.ivals, v)) {
			return i, false
		}
		switch n.bits {
		case 8:
			*(*int8)(p) = int8(v)
		case 16:
			*(*int16)(p) = int16(v)
		case 32:
			*(*int32)(p) = int32(v)
		default:
			*(*int64)(p) = v
		}
		return end, true
	case dUint:
		v, end, ok := fastUint(b, i, n.bits)
		if !ok || (n.con.Kind != wire.ConNone && !n.con.OKUint(v)) || (n.uvals != nil && !slices.Contains(n.uvals, v)) {
			return i, false
		}
		switch n.bits {
		case 8:
			*(*uint8)(p) = uint8(v)
		case 16:
			*(*uint16)(p) = uint16(v)
		case 32:
			*(*uint32)(p) = uint32(v)
		default:
			*(*uint64)(p) = v
		}
		return end, true
	case dFloat:
		end := numberEnd(b, i)
		if end < 0 {
			return i, false
		}
		v, err := strconv.ParseFloat(asString(b[i:end]), n.bits)
		if err != nil {
			return i, false
		}
		if n.bits == 32 {
			v = float64(float32(v))
		}
		if n.con.Kind != wire.ConNone && !n.con.OKFloat(v) {
			return i, false
		}
		if n.bits == 32 {
			*(*float32)(p) = float32(v)
		} else {
			*(*float64)(p) = v
		}
		return end, true
	case dUUID:
		if b[i] != '"' {
			return i, false
		}
		end, ok := plainString(b, i+1)
		if !ok {
			return i, false
		}
		var u uuid.UUID
		if u.UnmarshalText(b[i+1:end]) != nil {
			return i, false
		}
		*(*uuid.UUID)(p) = u
		return end + 1, true
	case dULID:
		if b[i] != '"' {
			return i, false
		}
		end, ok := plainString(b, i+1)
		if !ok {
			return i, false
		}
		u, err := wire.ParseULID(asString(b[i+1 : end]))
		if err != nil {
			return i, false
		}
		*(*wire.ULID)(p) = u
		return end + 1, true
	case dDate:
		if b[i] != '"' {
			return i, false
		}
		end, ok := plainString(b, i+1)
		if !ok {
			return i, false
		}
		d, err := wire.ParseDate(asString(b[i+1 : end]))
		if err != nil {
			return i, false
		}
		*(*wire.Date)(p) = d
		return end + 1, true
	case dTime:
		if b[i] != '"' {
			return i, false
		}
		end, ok := plainString(b, i+1)
		if !ok {
			return i, false
		}
		t, ok := wire.ParseRFC3339(b[i+1 : end])
		if !ok {
			return i, false
		}
		*(*time.Time)(p) = t
		return end + 1, true
	case dStruct:
		return fastStruct(n, b, i, p, slab, depth, maxDepth)
	case dSlice:
		return fastSlice(n, b, i, p, slab, depth, maxDepth)
	}
	return i, false
}

// fastInt parses a signed JSON integer -?(0|[1-9][0-9]*) fitting in bitSize bits in a single pass.
func fastInt(b []byte, i, bitSize int) (int64, int, bool) {
	neg := false
	if b[i] == '-' {
		neg = true
		i++
		if i >= len(b) {
			return 0, i, false
		}
	}
	c := b[i]
	if c == '0' {
		return 0, i + 1, true
	}
	if c < '1' || c > '9' {
		return 0, i, false
	}
	maxVal := uint64(1)<<(bitSize-1) - 1
	if neg {
		maxVal++
	}
	cutoff := maxVal / 10
	u := uint64(c - '0')
	for i++; i < len(b); i++ {
		d := b[i] - '0'
		if d > 9 {
			break
		}
		if u > cutoff {
			return 0, i, false
		}
		u = u*10 + uint64(d)
		if u > maxVal {
			return 0, i, false
		}
	}
	if neg {
		return -int64(u), i, true
	}
	return int64(u), i, true
}

// fastUint parses an unsigned JSON integer (0|[1-9][0-9]*) fitting in bitSize bits in a single pass.
func fastUint(b []byte, i, bitSize int) (uint64, int, bool) {
	c := b[i]
	if c == '0' {
		return 0, i + 1, true
	}
	if c < '1' || c > '9' {
		return 0, i, false
	}
	var maxVal uint64
	if bitSize == 64 {
		maxVal = ^uint64(0)
	} else {
		maxVal = uint64(1)<<bitSize - 1
	}
	cutoff := maxVal / 10
	u := uint64(c - '0')
	for i++; i < len(b); i++ {
		d := b[i] - '0'
		if d > 9 {
			break
		}
		if u > cutoff {
			return 0, i, false
		}
		u = u*10 + uint64(d)
		if u > maxVal {
			return 0, i, false
		}
	}
	return u, i, true
}

// skipSpace returns the index of the first byte at or after i that is not JSON whitespace.
func skipSpace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// fastString reads a JSON string starting right after the opening '"' at b[i:]. Printable ASCII
// without escapes uses the SWAR fast path; valid multi-byte UTF-8 points directly into b with no
// copy; escaped strings unquote on the stack and copy into slab.
func fastString(b []byte, i int, slab *wire.Slab) (string, int, bool) {
	start := i
	if i+8 <= len(b) {
		if m := specialIn(binary.LittleEndian.Uint64(b[i:])); m != 0 {
			j := i + bits.TrailingZeros64(m)>>3
			if b[j] == '"' {
				return asString(b[start:j]), j + 1, true
			}
			i = j
			goto slow
		}
		i += 8
	}
	if i = plainRun(b, i); i < len(b) && b[i] == '"' {
		return asString(b[start:i]), i + 1, true
	}
slow:
	hasEscape := false
	for i < len(b) {
		c := b[i]
		if c == '"' {
			if !hasEscape {
				return asString(b[start:i]), i + 1, true
			}
			s, ok := fastUnquote(b[start-1:i+1], slab)
			return s, i + 1, ok
		}
		if c == '\\' {
			hasEscape = true
			i += 2
			continue
		}
		if c < 0x20 {
			return "", 0, false
		}
		if c < utf8.RuneSelf {
			i++
			continue
		}
		r, w := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && w == 1 {
			return "", 0, false
		}
		i += w
	}
	return "", 0, false
}

//go:noinline
func fastUnquote(raw []byte, slab *wire.Slab) (string, bool) {
	if slab == nil {
		return "", false
	}
	var stackBuf [256]byte
	unq, err := jsontext.AppendUnquote(stackBuf[:0], raw)
	if err != nil {
		return "", false
	}
	if len(unq) == 0 {
		return "", true
	}
	return slab.Copy(unq), true
}

// plainString returns the index of the quote that closes the string whose content starts at i,
// when every byte before it is printable ASCII and none is a backslash: then the content is the
// string's value, with nothing to unescape and nothing to check as UTF-8.
func plainString(b []byte, i int) (int, bool) {
	// A string shorter than eight bytes ends in its first word: found here, inlined.
	if i+8 <= len(b) {
		if m := specialIn(binary.LittleEndian.Uint64(b[i:])); m != 0 {
			if j := i + bits.TrailingZeros64(m)>>3; b[j] == '"' {
				return j, true
			}
			return 0, false
		}
		i += 8
	}
	if i = plainRun(b, i); i < len(b) && b[i] == '"' {
		return i, true
	}
	return 0, false
}

// intEnd returns the end of the integer -?(0|[1-9][0-9]*) at b[i:], or -1.
func intEnd(b []byte, i int) int {
	if i < len(b) && b[i] == '-' {
		i++
	}
	if i >= len(b) {
		return -1
	}
	if b[i] == '0' {
		return i + 1
	}
	if b[i] < '1' || b[i] > '9' {
		return -1
	}
	for i++; i < len(b) && b[i] >= '0' && b[i] <= '9'; i++ {
	}
	return i
}

// numberEnd returns the end of the JSON number at b[i:], fraction and exponent included, or -1.
func numberEnd(b []byte, i int) int {
	i = intEnd(b, i)
	if i < 0 {
		return -1
	}
	if i < len(b) && b[i] == '.' {
		j := i + 1
		for j < len(b) && b[j] >= '0' && b[j] <= '9' {
			j++
		}
		if j == i+1 {
			return -1
		}
		i = j
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		j := i + 1
		if j < len(b) && (b[j] == '+' || b[j] == '-') {
			j++
		}
		k := j
		for k < len(b) && b[k] >= '0' && b[k] <= '9' {
			k++
		}
		if k == j {
			return -1
		}
		i = k
	}
	return i
}
