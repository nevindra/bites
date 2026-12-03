package wire

import "reflect"

// PublicPath is the import path of the root package, which declares the value types an
// application holds as types of its own, so that go doc lists their methods: Opt, Null, RawJSON,
// Date, ULID, NonEmpty, PositiveInt, PositiveInt64 and JSONSchema. This package cannot import it,
// so the decoders, the encoders and the API document know those types by path and name, as they
// know a generic Opt[T], whose instantiations have no reflect-visible origin. Nothing outside this
// repository can declare a type in that package, so the name is as exact as a reflect.Type.
//
// The types of the same names in this package are their twins for this tree's own tests and the
// implementation the root types call (Date and ULID); no value of one reaches an application.
const PublicPath = "github.com/nevindra/bites"

// twins maps the name of each root value type that is not generic to this package's twin.
var twins = map[string]reflect.Type{
	"Date":          dateType,
	"ULID":          ulidType,
	"NonEmpty":      nonEmptyType,
	"PositiveInt":   positiveIntType,
	"PositiveInt64": positive64Type,
}

// Canonical is the twin in this package of a root value type that is not generic (Date, ULID,
// NonEmpty, PositiveInt, PositiveInt64), and t itself for any other type. A compiler switches on
// Canonical(t) where it once switched on t, and keeps t for the node it builds. The twin has the
// same kind and size, which is checked, so a decoder may write one through a pointer to the other.
func Canonical(t reflect.Type) reflect.Type {
	if t == nil || t.PkgPath() != PublicPath {
		return t
	}
	if w, ok := twins[t.Name()]; ok && w.Kind() == t.Kind() && w.Size() == t.Size() {
		return w
	}
	return t
}

// isPresenceStruct reports whether t is a struct of this package or of the root package whose
// instantiated name starts with prefix: Opt[, Null[ or RawJSON[.
func isPresenceStruct(t reflect.Type, prefix string) bool {
	if t == nil || t.Kind() != reflect.Struct || t.NumField() != 2 {
		return false
	}
	if p := t.PkgPath(); p != wirePkgPath && p != PublicPath {
		return false
	}
	n := t.Name()
	return len(n) > len(prefix) && n[:len(prefix)] == prefix
}
