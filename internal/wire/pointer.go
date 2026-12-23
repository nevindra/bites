package wire

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
)

// A rule is not read on a pointer (ADR 0041, ADR 0021). The refusal of one says what type takes
// the same tag, since the advice for a type a rule does not fit is to drop it, which would take
// the bound or the enum out of the API document.

// unfitError marks a refusal of a rule that no rewrite of the tag makes fit the type: what is said
// of it on a pointer is said of the pointer too.
type unfitError struct{ error }

// pointerDepth bounds the unwrapping of a type that holds itself (type P *P, type L []*L).
const pointerDepth = 8

// Pointerless is what the rules of a field of type t would be about with no pointer in the way:
// inside an Opt or a Null, without a pointer at the top or in the elements a dive reaches. held
// reports that there was one.
func Pointerless(t reflect.Type) (bare reflect.Type, held bool) {
	inner, _ := ruleTarget(t)
	bare, held = pointerless(inner, 0)
	if !held {
		return t, false
	}
	bare, _ = ruleTarget(bare)
	return bare, true
}

func pointerless(t reflect.Type, depth int) (reflect.Type, bool) {
	if depth == pointerDepth {
		return t, false
	}
	switch t.Kind() {
	case reflect.Pointer:
		e, _ := pointerless(t.Elem(), depth+1)
		return e, true
	case reflect.Slice:
		if e, ok := pointerless(t.Elem(), depth+1); ok {
			return reflect.SliceOf(e), true
		}
	case reflect.Array:
		if e, ok := pointerless(t.Elem(), depth+1); ok {
			return reflect.ArrayOf(t.Len(), e), true
		}
	case reflect.Map:
		if e, ok := pointerless(t.Elem(), depth+1); ok {
			return reflect.MapOf(t.Key(), e), true
		}
	}
	return t, false
}

// pointerlessName is t as it would be declared with no pointer, its Opt and Null kept.
func pointerlessName(t reflect.Type, depth int) string {
	if depth == pointerDepth {
		return PublicName(t)
	}
	switch k, elem, _, _ := PresenceOf(t); k {
	case Optional:
		return "bites.Opt[" + pointerlessName(elem, depth+1) + "]"
	case Nullable:
		return "bites.Null[" + pointerlessName(elem, depth+1) + "]"
	}
	if _, ok := pointerless(t, depth); !ok {
		return PublicName(t)
	}
	switch t.Kind() {
	case reflect.Pointer:
		return pointerlessName(t.Elem(), depth+1)
	case reflect.Slice:
		return "[]" + pointerlessName(t.Elem(), depth+1)
	case reflect.Array:
		return "[" + strconv.Itoa(t.Len()) + "]" + pointerlessName(t.Elem(), depth+1)
	case reflect.Map:
		return "map[" + PublicName(t.Key()) + "]" + pointerlessName(t.Elem(), depth+1)
	}
	return PublicName(t)
}

// PointerAdvice is the type to declare in place of t, which holds a pointer, for a field at place:
// an Opt or a Null for a pointer of its own, as far as place can read them, and the same type with
// the pointer taken out otherwise.
func PointerAdvice(t reflect.Type, place FieldPlace) string {
	if t.Kind() == reflect.Pointer {
		name := pointerlessName(t, 0)
		if k, _, _, _ := PresenceOf(t.Elem()); k != None {
			return name
		}
		switch place {
		case PlaceBody:
			return "bites.Opt[" + name + "] (left out when unset) or bites.Null[" + name + "] (written as null)"
		case PlacePath:
			return name + ", since a path parameter is always present"
		}
		return "bites.Opt[" + name + "] (may be left out)"
	}
	return pointerlessName(t, 0)
}

// onPointer is err, the refusal of the validate and pattern tags of f, said so that following it
// ends on a field bites reads: the type to declare when the tags are right and only the pointer is
// in their way, the tag's own mistake and the pointer together when both are, and err itself when
// the rules fit no better without the pointer.
func onPointer(f reflect.StructField, t reflect.Type, opt bool, place FieldPlace, err error) error {
	vtag, hasV := f.Tag.Lookup(TagValidate)
	ptag, hasP := f.Tag.Lookup(TagPattern)
	bare, held := Pointerless(t)
	if !held || place == PlaceFile || !hasV && !hasP {
		return err
	}
	_, bareErr := parseFieldRules(f, bare, opt, place)
	var unfit unfitError
	if errors.As(bareErr, &unfit) {
		return err
	}
	on := PublicName(f.Type)
	if bareErr != nil {
		return fmt.Errorf("%w; and a rule is not read on %s, which holds a pointer: write %s", bareErr, on, PointerAdvice(f.Type, place))
	}
	tag, keep := "validate:"+strconv.Quote(vtag), "the tag"
	if !hasV {
		tag = "pattern:" + strconv.Quote(ptag)
	} else if hasP {
		keep = "the tags"
	}
	return fmt.Errorf("%s: a rule is not read on %s, which holds a pointer: write %s, and keep %s", tag, on, PointerAdvice(f.Type, place), keep)
}
