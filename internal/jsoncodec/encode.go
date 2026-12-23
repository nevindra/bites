package jsoncodec

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"
	"uuid"

	"github.com/nevindra/bites/internal/wire"
)

type ekind uint8

const (
	eBool ekind = iota + 1
	eInt
	eUint
	eFloat
	eString
	eUUID
	eULID
	eTime
	eDate
	eStruct
	eSlice
	eArray
	eMap
	ePtr
	eOpt
	eNull
	eDelegate
	eUnion // a struct with a Discriminator method (union.go)
)

const (
	eMapGeneric uint8 = iota
	eMapStringString
	eMapStringInt
	eMapStringInt64
	eMapStringFloat64
	eMapStringBool
)

var (
	mapStringStringType  = reflect.TypeFor[map[string]string]()
	mapStringIntType     = reflect.TypeFor[map[string]int]()
	mapStringInt64Type   = reflect.TypeFor[map[string]int64]()
	mapStringFloat64Type = reflect.TypeFor[map[string]float64]()
	mapStringBoolType    = reflect.TypeFor[map[string]bool]()
)

// enode is one node of an encoding plan.
type enode struct {
	kind    ekind
	mapKind uint8
	typ     reflect.Type
	bits    int // int, uint, float: 8, 16, 32 or 64
	size    uintptr

	elem   *enode // slice, array, map, ptr, opt, null
	arrLen int

	fields []efield // struct

	valOff, flagOff uintptr // opt, null

	variants []evariant // union
}

// evariant is one variant of a union: what is written before its members, `{"type":"join"`.
type evariant struct {
	head            []byte
	tagAt           int // where the quoted tag starts in head, so an error can name it
	node            *enode
	valOff, flagOff uintptr
	tag, field      string // for a server-only variant, set only when this plan refuses one
}

type efield struct {
	name      []byte // `"wire_name":`, quoted once at Registration
	off       uintptr
	node      *enode
	typ       reflect.Type
	omitEmpty bool
	omitZero  bool
	zeroer    bool // the type, or a pointer to it, has IsZero
	zeroerPtr bool // only *T has it, so the method could keep the pointer it is given
}

// Encoder is a compiled encoding plan for one type. It is safe for concurrent use.
type Encoder struct {
	root *enode
}

type ecompiler struct {
	opt       Options
	memo      map[reflect.Type]*enode
	baseKey   encKey
	cacheable bool
	bad       wire.Mistakes // of the fields met so far; a plan with any is never used or cached
}

// CompileEncoder builds the plan for t. The error is a Registration refusal reason naming
// the offending field path in Go terms, a wire.Mistakes when there is more than one.
func CompileEncoder(t reflect.Type, o Options) (*Encoder, error) {
	o = o.withDefaults()
	bk, cacheable := encBaseKey(o)
	if cacheable {
		if k, _, _, _ := wire.PresenceOf(t); k == wire.None {
			k := bk
			k.t = t
			if v, ok := encNodeCache.Load(k); ok {
				return &Encoder{root: v.(*enode)}, nil
			}
		}
	}
	c := &ecompiler{opt: o, memo: map[reflect.Type]*enode{}, baseKey: bk, cacheable: cacheable}
	n, err := c.compile(t, typeName(t), false)
	c.bad.Add(err)
	if len(c.bad) > 0 {
		return nil, c.bad.Err()
	}
	if cacheable {
		for kt, kn := range c.memo {
			k := bk
			k.t = kt
			encNodeCache.LoadOrStore(k, kn)
		}
		if pk, _, _, _ := wire.PresenceOf(t); pk == wire.None {
			k := bk
			k.t = t
			encNodeCache.LoadOrStore(k, n)
		}
	}
	return &Encoder{root: n}, nil
}

func (c *ecompiler) compile(t reflect.Type, path string, inField bool) (*enode, error) {
	if kind, elem, vOff, fOff := wire.PresenceOf(t); kind != wire.None {
		n := &enode{typ: t, valOff: vOff, flagOff: fOff}
		if kind == wire.Optional {
			if !inField {
				return nil, refusal(path, "an Opt can only be a field of a struct, it has no absent value elsewhere")
			}
			if k, _, _, _ := wire.PresenceOf(elem); k == wire.Optional {
				return nil, refusal(path, "an Opt of an Opt is not allowed")
			}
			n.kind = eOpt
		} else {
			if k, _, _, _ := wire.PresenceOf(elem); k != wire.None {
				return nil, refusal(path, "a Null can hold neither an Opt nor a Null, use Opt[Null[T]] for a field that may be absent or null")
			}
			n.kind = eNull
		}
		en, err := c.compile(elem, path, false)
		if err != nil {
			return nil, err
		}
		n.elem = en
		return n, nil
	}
	if n, ok := c.memo[t]; ok {
		return n, nil
	}
	if c.cacheable {
		k := c.baseKey
		k.t = t
		if v, ok := encNodeCache.Load(k); ok {
			return v.(*enode), nil
		}
	}
	switch wire.Canonical(t) {
	case timeType:
		return &enode{kind: eTime, typ: t}, nil
	case uuidType:
		return &enode{kind: eUUID, typ: t}, nil
	case dateType:
		return &enode{kind: eDate, typ: t}, nil
	case ulidType:
		return &enode{kind: eULID, typ: t}, nil
	}
	if msg := wire.DurationRefusal(t); msg != "" && !c.opt.Undescribed {
		return nil, refusal(path, "%s", msg)
	}
	if opaque, err := c.opt.opaque(t, Encoding); err != nil {
		return nil, refusal(path, "%v", err)
	} else if opaque {
		return nil, c.opt.opaqueRefusal(path, t, Encoding)
	}
	if err := checkRawJSON(t, path); err != nil {
		return nil, err
	}
	if elem, ok := wire.RawJSONOf(t); ok {
		if _, err := c.compile(elem, path, false); err != nil {
			return nil, err
		}
	}
	if t.Kind() == reflect.Interface || hasMarshaler(t) || isByteSeq(t) {
		return &enode{kind: eDelegate, typ: t}, nil
	}
	if isUnion(t) {
		tag, vs, err := unionOf(t, c.opt, path)
		if err != nil && vs == nil {
			return nil, err
		}
		c.bad.Add(err)
		n := &enode{kind: eUnion, typ: t}
		c.memo[t] = n
		for _, v := range vs {
			vn, err := c.compile(v.typ, joinPath(path, goFieldName(v.goPath)), false)
			if err != nil {
				c.bad.Add(fieldMistake(t, goFieldName(v.goPath), err))
				continue
			}
			head, _ := jsontext.AppendQuote([]byte{'{'}, tag)
			head = append(head, ':')
			tagAt := len(head)
			head, _ = jsontext.AppendQuote(head, v.tag)
			ev := evariant{head: head, tagAt: tagAt, node: vn, valOff: v.valOff, flagOff: v.flagOff}
			if v.serverOnly && !c.opt.ServerVariants {
				ev.tag, ev.field = v.tag, goFieldName(v.goPath)
			}
			n.variants = append(n.variants, ev)
		}
		return n, nil
	}
	n := &enode{typ: t}
	switch k := t.Kind(); k {
	case reflect.Bool:
		n.kind = eBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n.kind, n.bits = eInt, int(t.Size())*8
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n.kind, n.bits = eUint, int(t.Size())*8
	case reflect.Float32, reflect.Float64:
		n.kind, n.bits = eFloat, int(t.Size())*8
	case reflect.String:
		n.kind = eString
	case reflect.Pointer:
		n.kind = ePtr
		c.memo[t] = n
		en, err := c.compile(t.Elem(), path, false)
		if err != nil {
			delete(c.memo, t)
			return nil, err
		}
		n.elem = en
	case reflect.Struct:
		if err := refuseXML(t, path); err != nil {
			return nil, err
		}
		n.kind = eStruct
		c.memo[t] = n
		specs, err := collectFields(t, c.opt, typeName(t), false)
		c.bad.Add(err)
		for _, sp := range specs {
			fn, err := c.compile(sp.typ, joinPath(path, goFieldName(sp.goPath)), true)
			if err != nil {
				if !sp.ruleError {
					c.bad.Add(sp.mistake(err))
				}
				continue
			}
			name, _ := jsontext.AppendQuote(nil, sp.name)
			name = append(name, ':')
			n.fields = append(n.fields, efield{
				name: name, off: sp.offset, node: fn, typ: sp.typ,
				omitEmpty: sp.omitEmpty, omitZero: sp.omitZero,
				zeroer:    sp.typ.Implements(isZeroerType) || reflect.PointerTo(sp.typ).Implements(isZeroerType),
				zeroerPtr: !sp.typ.Implements(isZeroerType) && reflect.PointerTo(sp.typ).Implements(isZeroerType),
			})
		}
	case reflect.Slice, reflect.Array:
		n.kind = eSlice
		if k == reflect.Array {
			n.kind, n.arrLen = eArray, t.Len()
		}
		c.memo[t] = n
		en, err := c.compile(t.Elem(), path+"[]", false)
		if err != nil {
			delete(c.memo, t)
			return nil, err
		}
		n.elem, n.size = en, t.Elem().Size()
	case reflect.Map:
		if t.Key().Kind() != reflect.String || hasOwnJSON(t.Key()) {
			return nil, refusal(path, "a map key must be a string type, %s is not", t.Key())
		}
		n.kind = eMap
		c.memo[t] = n
		en, err := c.compile(t.Elem(), path+"[key]", false)
		if err != nil {
			delete(c.memo, t)
			return nil, err
		}
		n.elem = en
		switch t {
		case mapStringStringType:
			n.mapKind = eMapStringString
		case mapStringIntType:
			n.mapKind = eMapStringInt
		case mapStringInt64Type:
			n.mapKind = eMapStringInt64
		case mapStringFloat64Type:
			n.mapKind = eMapStringFloat64
		case mapStringBoolType:
			n.mapKind = eMapStringBool
		}
	default:
		return nil, refusal(path, "a field of kind %s cannot be encoded", k)
	}
	return n, nil
}

// maxEncodeDepth stops a cyclic value (a pointer loop) from overflowing the stack.
const maxEncodeDepth = 1000

var errEncodeDepth = errors.New("jsoncodec: value nests too deeply to encode, is it cyclic?")

// The values JSON cannot hold, each saying what to do about it.
var (
	errNotFinite = errors.New("jsoncodec: NaN and Inf cannot be written as JSON: answer a finite number, or an unset Opt or a Null in its place")
	errBadString = errors.New("jsoncodec: a string is not valid UTF-8: clean it with strings.ToValidUTF8 before answering it")
	errBadKey    = errors.New("jsoncodec: a map key is not valid UTF-8: clean it with strings.ToValidUTF8 before answering it")
)

// locatedError says which member of a value an encoding failed at, in wire names from the value's
// root, as "items[1].ratio". It is built while the error returns, so only an encoding that fails
// pays for it. The names and map keys are the application's own, for its log.
type locatedError struct {
	path []seg // innermost first
	err  error
}

func (e *locatedError) Error() string {
	var b []byte
	for i := len(e.path) - 1; i >= 0; i-- {
		switch g := e.path[i]; {
		case g.isIx:
			b = append(strconv.AppendInt(append(b, '['), int64(g.idx), 10), ']')
		case len(b) > 0:
			b = append(append(b, '.'), g.name...)
		default:
			b = append(b, g.name...)
		}
	}
	return "jsoncodec: at " + string(b) + ": " + strings.TrimPrefix(e.err.Error(), "jsoncodec: ")
}

// Unwrap keeps errors.As finding a *ServerOnlyError.
func (e *locatedError) Unwrap() error { return e.err }

// located adds the step g, outward of those it has, to the path of an encoding error. A value
// that nests too deeply keeps its own error: its path would be a thousand steps.
func located(err error, g seg) error {
	if err == errEncodeDepth {
		return err
	}
	le, ok := err.(*locatedError)
	if !ok {
		le = &locatedError{err: err}
	}
	le.path = append(le.path, g)
	return le
}

// Append encodes the value at src, a *T of the type the plan was compiled for, to dst and
// returns the extended slice. On an error dst is returned as it was passed.
//
// Semantics follow encoding/json/v2's defaults: a nil slice is [], a nil map is {}, nothing
// is HTML-escaped, floats and strings are written by the same routines. An empty Opt is
// left out, a Null that is null is written null, a nil pointer is null.
func (e *Encoder) Append(dst []byte, src unsafe.Pointer) ([]byte, error) {
	out, err := appendValue(dst, e.root, src, 0)
	if err != nil {
		return dst, err
	}
	return out, nil
}

func appendValue(dst []byte, n *enode, p unsafe.Pointer, depth int) ([]byte, error) {
	if depth > maxEncodeDepth {
		return dst, errEncodeDepth
	}
	switch n.kind {
	case eBool:
		if *(*bool)(p) {
			return append(dst, "true"...), nil
		}
		return append(dst, "false"...), nil
	case eInt:
		var v int64
		switch n.bits {
		case 8:
			v = int64(*(*int8)(p))
		case 16:
			v = int64(*(*int16)(p))
		case 32:
			v = int64(*(*int32)(p))
		default:
			v = *(*int64)(p)
		}
		return strconv.AppendInt(dst, v, 10), nil
	case eUint:
		var v uint64
		switch n.bits {
		case 8:
			v = uint64(*(*uint8)(p))
		case 16:
			v = uint64(*(*uint16)(p))
		case 32:
			v = uint64(*(*uint32)(p))
		default:
			v = *(*uint64)(p)
		}
		return strconv.AppendUint(dst, v, 10), nil
	case eFloat:
		if n.bits == 32 {
			return appendFloat(dst, float64(*(*float32)(p)), 32)
		}
		return appendFloat(dst, *(*float64)(p), 64)
	case eString:
		out, err := appendString(dst, *(*string)(p))
		if err != nil {
			return dst, errBadString
		}
		return out, nil
	case eUUID:
		dst = append(dst, '"')
		dst, _ = (*(*uuid.UUID)(p)).AppendText(dst)
		return append(dst, '"'), nil
	case eULID:
		dst = append(dst, '"')
		dst = (*(*wire.ULID)(p)).AppendText(dst)
		return append(dst, '"'), nil
	case eDate:
		dst = append(dst, '"')
		dst = (*(*wire.Date)(p)).AppendText(dst)
		return append(dst, '"'), nil
	case eTime:
		t := *(*time.Time)(p)
		dst = append(dst, '"')
		out, err := t.AppendText(dst)
		if err != nil {
			return dst[:len(dst)-1], err
		}
		return append(out, '"'), nil
	case eUnion:
		var set *evariant
		for i := range n.variants {
			if *(*bool)(unsafe.Add(p, n.variants[i].flagOff)) {
				if set != nil {
					return dst, fmt.Errorf("jsoncodec: the union %s has two variants set, %s and %s: set one", n.typ, set.head[set.tagAt:], n.variants[i].head[n.variants[i].tagAt:])
				}
				set = &n.variants[i]
			}
		}
		if set == nil {
			return dst, fmt.Errorf("jsoncodec: the union %s has no variant set: set the Opt of the one to send", n.typ)
		}
		if set.tag != "" { // only a plan that refuses server-only variants sets it, so no other pays for this
			return dst, &ServerOnlyError{Union: n.typ, Variant: set.tag, Field: set.field}
		}
		start := len(dst)
		dst = append(dst, set.head...)
		mark := len(dst)
		out, err := appendValue(dst, set.node, unsafe.Add(p, set.valOff), depth+1)
		if err != nil {
			return dst[:start], err
		}
		if len(out) == mark+2 { // the variant wrote {}: the head is the whole object
			return append(out[:mark], '}'), nil
		}
		out[mark] = ',' // the variant's own { becomes the comma after the head
		return out, nil
	case ePtr:
		q := *(*unsafe.Pointer)(p)
		if q == nil {
			return append(dst, "null"...), nil
		}
		return appendValue(dst, n.elem, q, depth+1)
	case eNull:
		if !*(*bool)(unsafe.Add(p, n.flagOff)) {
			return append(dst, "null"...), nil
		}
		return appendValue(dst, n.elem, unsafe.Add(p, n.valOff), depth+1)
	case eOpt:
		// Only reachable for an Opt that is set (the struct loop skips an empty one).
		return appendValue(dst, n.elem, unsafe.Add(p, n.valOff), depth+1)
	case eStruct:
		return appendStruct(dst, n, p, depth)
	case eSlice:
		h := (*sliceHeader)(p)
		return appendList(dst, n, h.data, h.len, depth)
	case eArray:
		return appendList(dst, n, p, n.arrLen, depth)
	case eMap:
		return appendMap(dst, n, p, depth)
	case eDelegate:
		return appendDelegate(dst, n, p)
	}
	panic("jsoncodec: unknown plan node")
}

func appendStruct(dst []byte, n *enode, p unsafe.Pointer, depth int) ([]byte, error) {
	start := len(dst)
	dst = append(dst, '{')
	first := true
	for i := range n.fields {
		f := &n.fields[i]
		fp := unsafe.Add(p, f.off)
		node := f.node
		if node.kind == eOpt {
			if !*(*bool)(unsafe.Add(fp, node.flagOff)) {
				continue
			}
		}
		if f.omitZero && isZero(f, fp) {
			continue
		}
		mark := len(dst)
		if !first {
			dst = append(dst, ',')
		}
		dst = append(dst, f.name...)
		valStart := len(dst)
		var err error
		dst, err = appendValue(dst, node, fp, depth+1)
		if err != nil {
			member, _ := jsontext.AppendUnquote(nil, f.name[:len(f.name)-1]) // f.name is `"name":`
			return dst[:start], located(err, seg{name: string(member)})
		}
		if f.omitEmpty && emptyJSON(dst[valStart:]) {
			dst = dst[:mark]
			continue
		}
		first = false
	}
	return append(dst, '}'), nil
}

// emptyJSON is v2's omitempty test: the value encoded as null, "", {} or [].
func emptyJSON(b []byte) bool {
	switch string(b) {
	case "null", `""`, "{}", "[]":
		return true
	}
	return false
}

// isZero is v2's omitzero test: the type's IsZero method when it has one, else Go's zero
// value. A nil pointer or interface is zero without calling it. Built-in kinds avoid reflect.
func isZero(f *efield, p unsafe.Pointer) bool {
	switch f.node.kind {
	case eTime:
		return (*time.Time)(p).IsZero()
	case eDate:
		return (*wire.Date)(p).IsZero()
	case eULID:
		return (*wire.ULID)(p).IsZero()
	case eUUID:
		return *(*uuid.UUID)(p) == (uuid.UUID{})
	case eOpt: // appendStruct has left an absent one out already
		return false
	case eNull: // by the flag, never through Null's IsZero and reflect
		return !*(*bool)(unsafe.Add(p, f.node.flagOff))
	}
	if !f.zeroer && !f.zeroerPtr {
		switch f.node.kind {
		case eBool:
			return !*(*bool)(p)
		case eInt:
			switch f.node.bits {
			case 8:
				return *(*int8)(p) == 0
			case 16:
				return *(*int16)(p) == 0
			case 32:
				return *(*int32)(p) == 0
			default:
				return *(*int64)(p) == 0
			}
		case eUint:
			switch f.node.bits {
			case 8:
				return *(*uint8)(p) == 0
			case 16:
				return *(*uint16)(p) == 0
			case 32:
				return *(*uint32)(p) == 0
			default:
				return *(*uint64)(p) == 0
			}
		case eFloat:
			if f.node.bits == 32 {
				return *(*float32)(p) == 0 // -0 is omitted too, as v2 omits it
			}
			return *(*float64)(p) == 0
		case eString:
			return *(*string)(p) == ""
		case eSlice:
			return (*sliceHeader)(p).data == nil
		case eMap, ePtr:
			return *(*unsafe.Pointer)(p) == nil
		}
	}
	v := reflect.NewAt(f.typ, noescape(p))
	if f.zeroerPtr {
		// A pointer-receiver method could keep its receiver, and p may be on a stack
		// noescape hid from the compiler, so the method gets a copy (appendDelegate's rule).
		cp := reflect.New(f.typ)
		cp.Elem().Set(v.Elem())
		return cp.Interface().(interface{ IsZero() bool }).IsZero()
	}
	if f.zeroer {
		switch e := v.Elem(); f.typ.Kind() {
		case reflect.Pointer:
			return e.IsNil() || pointeeIsZero(e)
		case reflect.Interface:
			if e.IsNil() || e.Elem().Kind() == reflect.Pointer && e.Elem().IsNil() {
				return true
			}
			return e.Interface().(interface{ IsZero() bool }).IsZero()
		}
		// A value-receiver method is called through a wrapper that copies the value.
		return v.Interface().(interface{ IsZero() bool }).IsZero()
	}
	return v.Elem().IsZero()
}

// pointeeIsZero calls IsZero through the non-nil pointer e, on a copy of what it points at: the
// value may be on a stack, and the method could keep its receiver.
func pointeeIsZero(e reflect.Value) bool {
	cp := reflect.New(e.Type().Elem())
	cp.Elem().Set(e.Elem())
	return cp.Interface().(interface{ IsZero() bool }).IsZero()
}

func appendList(dst []byte, n *enode, data unsafe.Pointer, count int, depth int) ([]byte, error) {
	start := len(dst)
	dst = append(dst, '[')
	for i := range count {
		if i > 0 {
			dst = append(dst, ',')
		}
		var err error
		dst, err = appendValue(dst, n.elem, unsafe.Add(data, uintptr(i)*n.size), depth+1)
		if err != nil {
			return dst[:start], located(err, seg{idx: i, isIx: true})
		}
	}
	return append(dst, ']'), nil
}

// appendMap writes the members in key order, so equal maps encode to equal bytes. Common
// map[string]V shapes take typed fast paths with a stack key buffer for <= 16 keys (0 allocs).
func appendMap(dst []byte, n *enode, p unsafe.Pointer, depth int) ([]byte, error) {
	switch n.mapKind {
	case eMapStringString:
		return appendMapStringString(dst, *(*map[string]string)(p))
	case eMapStringInt:
		return appendMapStringInt(dst, *(*map[string]int)(p))
	case eMapStringInt64:
		return appendMapStringInt64(dst, *(*map[string]int64)(p))
	case eMapStringFloat64:
		return appendMapStringFloat64(dst, *(*map[string]float64)(p))
	case eMapStringBool:
		return appendMapStringBool(dst, *(*map[string]bool)(p))
	}
	mv := reflect.NewAt(n.typ, noescape(p)).Elem()
	ln := mv.Len()
	if ln == 0 {
		return append(dst, "{}"...), nil
	}
	type mapKV struct {
		k string
		v reflect.Value
	}
	var entryBuf [16]mapKV
	entries := entryBuf[:0]
	if ln > len(entryBuf) {
		entries = make([]mapKV, 0, ln)
	}
	iter := mv.MapRange()
	for iter.Next() {
		entries = append(entries, mapKV{k: iter.Key().String(), v: iter.Value()})
	}
	slices.SortFunc(entries, func(a, b mapKV) int {
		switch {
		case a.k < b.k:
			return -1
		case a.k > b.k:
			return 1
		}
		return 0
	})
	start := len(dst)
	tmp := reflect.New(n.typ.Elem())
	dst = append(dst, '{')
	for i, e := range entries {
		if i > 0 {
			dst = append(dst, ',')
		}
		var err error
		dst, err = appendString(dst, e.k)
		if err != nil {
			return dst[:start], errBadKey
		}
		dst = append(dst, ':')
		tmp.Elem().Set(e.v)
		dst, err = appendValue(dst, n.elem, tmp.UnsafePointer(), depth+1)
		if err != nil {
			return dst[:start], located(err, seg{name: clipName(e.k)})
		}
	}
	return append(dst, '}'), nil
}

func appendMapStringString(dst []byte, m map[string]string) ([]byte, error) {
	if len(m) == 0 {
		return append(dst, "{}"...), nil
	}
	var keyBuf [16]string
	keys := keyBuf[:0]
	if len(m) > len(keyBuf) {
		keys = make([]string, 0, len(m))
	}
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	start := len(dst)
	dst = append(dst, '{')
	for i, k := range keys {
		if i > 0 {
			dst = append(dst, ',')
		}
		var err error
		dst, err = appendString(dst, k)
		if err != nil {
			return dst[:start], errBadKey
		}
		dst = append(dst, ':')
		dst, err = appendString(dst, m[k])
		if err != nil {
			return dst[:start], located(errBadString, seg{name: clipName(k)})
		}
	}
	return append(dst, '}'), nil
}

func appendMapStringInt(dst []byte, m map[string]int) ([]byte, error) {
	if len(m) == 0 {
		return append(dst, "{}"...), nil
	}
	var keyBuf [16]string
	keys := keyBuf[:0]
	if len(m) > len(keyBuf) {
		keys = make([]string, 0, len(m))
	}
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	start := len(dst)
	dst = append(dst, '{')
	for i, k := range keys {
		if i > 0 {
			dst = append(dst, ',')
		}
		var err error
		dst, err = appendString(dst, k)
		if err != nil {
			return dst[:start], errBadKey
		}
		dst = append(dst, ':')
		dst = strconv.AppendInt(dst, int64(m[k]), 10)
	}
	return append(dst, '}'), nil
}

func appendMapStringInt64(dst []byte, m map[string]int64) ([]byte, error) {
	if len(m) == 0 {
		return append(dst, "{}"...), nil
	}
	var keyBuf [16]string
	keys := keyBuf[:0]
	if len(m) > len(keyBuf) {
		keys = make([]string, 0, len(m))
	}
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	start := len(dst)
	dst = append(dst, '{')
	for i, k := range keys {
		if i > 0 {
			dst = append(dst, ',')
		}
		var err error
		dst, err = appendString(dst, k)
		if err != nil {
			return dst[:start], errBadKey
		}
		dst = append(dst, ':')
		dst = strconv.AppendInt(dst, m[k], 10)
	}
	return append(dst, '}'), nil
}

func appendMapStringFloat64(dst []byte, m map[string]float64) ([]byte, error) {
	if len(m) == 0 {
		return append(dst, "{}"...), nil
	}
	var keyBuf [16]string
	keys := keyBuf[:0]
	if len(m) > len(keyBuf) {
		keys = make([]string, 0, len(m))
	}
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	start := len(dst)
	dst = append(dst, '{')
	for i, k := range keys {
		if i > 0 {
			dst = append(dst, ',')
		}
		var err error
		dst, err = appendString(dst, k)
		if err != nil {
			return dst[:start], errBadKey
		}
		dst = append(dst, ':')
		dst, err = appendFloat(dst, m[k], 64)
		if err != nil {
			return dst[:start], located(err, seg{name: clipName(k)})
		}
	}
	return append(dst, '}'), nil
}

func appendMapStringBool(dst []byte, m map[string]bool) ([]byte, error) {
	if len(m) == 0 {
		return append(dst, "{}"...), nil
	}
	var keyBuf [16]string
	keys := keyBuf[:0]
	if len(m) > len(keyBuf) {
		keys = make([]string, 0, len(m))
	}
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	start := len(dst)
	dst = append(dst, '{')
	for i, k := range keys {
		if i > 0 {
			dst = append(dst, ',')
		}
		var err error
		dst, err = appendString(dst, k)
		if err != nil {
			return dst[:start], errBadKey
		}
		dst = append(dst, ':')
		dst = strconv.AppendBool(dst, m[k])
	}
	return append(dst, '}'), nil
}

// appendDelegate hands the value to encoding/json/v2, which runs the type's own methods (or
// the dynamic type of an interface). The value is copied first so that p is never given to
// code outside this package.
func appendDelegate(dst []byte, n *enode, p unsafe.Pointer) ([]byte, error) {
	cp := reflect.New(n.typ)
	cp.Elem().Set(reflect.NewAt(n.typ, noescape(p)).Elem())
	var arg any = cp.Interface() // a pointer, so pointer-receiver methods are found
	if n.typ.Kind() == reflect.Interface {
		arg = cp.Elem().Interface() // the dynamic value; nil is null
	}
	// Deterministic writes the members of a map under any in key order, as ADR 0015 says.
	out, err := jsonv2.Marshal(arg, jsonv2.Deterministic(true))
	if err != nil {
		return dst, fmt.Errorf("jsoncodec: %s: %w", n.typ, err)
	}
	return append(dst, out...), nil
}

// appendFloat writes f as v2 does: the shortest digits that read back, 'f' notation unless
// the magnitude is under 1e-6 or at least 1e21 (then 'e' with the exponent's leading zero
// removed). It is the rule of ECMAScript's Number-to-String, which RFC 8785 adopted.
func appendFloat(dst []byte, f float64, bits int) ([]byte, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return dst, errNotFinite
	}
	abs := math.Abs(f)
	format := byte('f')
	if abs != 0 {
		if bits == 64 && (abs < 1e-6 || abs >= 1e21) || bits == 32 && (float32(abs) < 1e-6 || float32(abs) >= 1e21) {
			format = 'e'
		}
	}
	dst = strconv.AppendFloat(dst, f, format, -1, bits)
	if format == 'e' {
		// Clean up e-09 to e-9.
		n := len(dst)
		if n >= 4 && dst[n-4] == 'e' && dst[n-3] == '-' && dst[n-2] == '0' {
			dst[n-2] = dst[n-1]
			dst = dst[:n-1]
		}
	}
	return dst, nil
}
