package bites

import "fmt"

// Opt is a value that may be absent (ADR 0041): the zero Opt is absent, Some(v) is present, and
// OptOf(p) is absent for a nil p. It is a field type, in every section of an Input and in an
// Output, where an absent Opt is left out of the JSON; as a list element or a map value it is
// refused, since absence means nothing there. Opt[Null[T]] is the PATCH field: absent leaves the
// stored value, null clears it. It is comparable when T is. In the API document an Opt field is
// not required.
type Opt[T any] struct {
	// The value comes first and the flag second: the decoders read both offsets by field index
	// and write a request's value in place, with no reflect call per request.
	value T
	set   bool
}

// Some returns an Opt that is present and holds v.
func Some[T any](v T) Opt[T] { return Opt[T]{value: v, set: true} }

// OptOf returns an Opt that is absent when p is nil and holds a copy of *p otherwise; a pointer
// to the zero value is present. It is for the boundary with a service that speaks *T, and Opt.Ptr
// is the way back; an Input still cannot hold a pointer (ADR 0041).
func OptOf[T any](p *T) Opt[T] {
	if p == nil {
		return Opt[T]{}
	}
	return Opt[T]{value: *p, set: true}
}

// Get returns the value and whether it was sent. When it was not, the value is T's zero.
func (o Opt[T]) Get() (T, bool) {
	if !o.set {
		var zero T
		return zero, false
	}
	return o.value, true
}

// IsSet reports whether the value was sent.
func (o Opt[T]) IsSet() bool { return o.set }

// Or returns the value, or def when it was not sent.
func (o Opt[T]) Or(def T) T {
	if o.set {
		return o.value
	}
	return def
}

// Ptr returns nil when the value was not sent, and a pointer to a copy of it otherwise. The copy
// is the caller's: writing through it changes nothing in the Opt.
func (o Opt[T]) Ptr() *T {
	if !o.set {
		return nil
	}
	v := o.value
	return &v
}

// Set makes o present and holding v, even when v is T's zero. It is for code that fills an Opt
// through reflection, such as modules/config and modules/pg, which cannot call the generic Some
// for a type known only at run time (reflect.Value.Addr().MethodByName("Set")) and, as modules,
// use the exported API only (ADR 0070). Application code builds an Opt with Some or OptOf.
func (o *Opt[T]) Set(v T) {
	o.value = v
	o.set = true
}

// String prints the value, or "<absent>".
func (o Opt[T]) String() string {
	if !o.set {
		return "<absent>"
	}
	return fmt.Sprint(o.value)
}

// GoString prints a form that reads back as the Go that made it: bites.Some(v), or the zero Opt.
func (o Opt[T]) GoString() string {
	if !o.set {
		return fmt.Sprintf("%T{}", o)
	}
	return fmt.Sprintf("bites.Some(%#v)", o.value)
}

// Null is a value that may be sent as null (ADR 0041): the zero Null is null, which is also what
// the decoder leaves for a JSON null, and NonNull(v) holds a value. A required field sent as null
// is a 400 unless its type is Null; a Null in Path, Query, Header or Cookie is refused, since text
// has no null. In an Output a null Null is written as null. It is comparable when T is.
type Null[T any] struct {
	value T
	valid bool
}

// NonNull returns a Null that holds v. There is no constructor for the null: the zero Null is it.
func NonNull[T any](v T) Null[T] { return Null[T]{value: v, valid: true} }

// Get returns the value, and false when it is null. When null, the value is T's zero.
func (n Null[T]) Get() (T, bool) {
	if !n.valid {
		var zero T
		return zero, false
	}
	return n.value, true
}

// IsNull reports whether the value is null.
func (n Null[T]) IsNull() bool { return !n.valid }

// String prints the value, or "null".
func (n Null[T]) String() string {
	if !n.valid {
		return "null"
	}
	return fmt.Sprint(n.value)
}

// GoString prints a form that reads back as the Go that made it: bites.NonNull(v), or the zero
// Null.
func (n Null[T]) GoString() string {
	if !n.valid {
		return fmt.Sprintf("%T{}", n)
	}
	return fmt.Sprintf("bites.NonNull(%#v)", n.value)
}
