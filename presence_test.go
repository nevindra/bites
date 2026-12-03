package bites_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/nevindra/bites"
)

func TestTheZeroOptIsAbsentTheZeroNullIsNullAndSomeAndNonNullHoldEvenTheZeroValue(t *testing.T) {
	var o bites.Opt[int]
	if v, ok := o.Get(); ok || v != 0 || o.IsSet() || o.Or(7) != 7 || o.Ptr() != nil {
		t.Errorf("the zero Opt: Get %v %v, IsSet %v, Or %v, Ptr %v", v, ok, o.IsSet(), o.Or(7), o.Ptr())
	}
	s := bites.Some(0)
	if v, ok := s.Get(); !ok || v != 0 || !s.IsSet() || s.Or(5) != 0 || *s.Ptr() != 0 {
		t.Errorf("Some(0) = %#v", s)
	}
	var n bites.Null[string]
	if v, ok := n.Get(); ok || v != "" || !n.IsNull() {
		t.Errorf("the zero Null: Get %q %v", v, ok)
	}
	if v, ok := bites.NonNull("").Get(); !ok || v != "" || bites.NonNull("").IsNull() {
		t.Errorf("NonNull(\"\") is null")
	}
	if bites.Some(1) != bites.Some(1) || bites.Some(0) == (bites.Opt[int]{}) || bites.NonNull(0) == (bites.Null[int]{}) {
		t.Error("an Opt or a Null compares by presence and value")
	}
}

func TestOptOfAndPtrCrossTheBoundaryOfAPointerWithACopy(t *testing.T) {
	if bites.OptOf[int](nil).IsSet() {
		t.Error("OptOf(nil) is present")
	}
	x := 4
	o := bites.OptOf(&x)
	x = 5
	if v, _ := o.Get(); v != 4 {
		t.Errorf("OptOf kept the pointer: %d", v)
	}
	p := o.Ptr()
	*p = 9
	if v, _ := o.Get(); v != 4 {
		t.Errorf("writing through Ptr changed the Opt: %d", v)
	}
}

func TestSetThroughReflectionMakesAnOptPresentEvenWithTheZeroValue(t *testing.T) {
	var o bites.Opt[int]
	reflect.ValueOf(&o).MethodByName("Set").Call([]reflect.Value{reflect.ValueOf(0)})
	if v, ok := o.Get(); !ok || v != 0 {
		t.Errorf("after Set(0): %v %v", v, ok)
	}
}

func TestAnOptAndANullPrintWhatTheyHoldAndGoStringReadsBackAsTheGoThatMadeThem(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{fmt.Sprint(bites.Opt[int]{}), "<absent>"},
		{fmt.Sprint(bites.Some(3)), "3"},
		{fmt.Sprint(bites.Null[int]{}), "null"},
		{fmt.Sprint(bites.NonNull("x")), "x"},
		{fmt.Sprintf("%#v", bites.Some(3)), "bites.Some(3)"},
		{fmt.Sprintf("%#v", bites.NonNull("x")), `bites.NonNull("x")`},
		{fmt.Sprintf("%#v", bites.Opt[int]{}), "bites.Opt[int]{}"},
		{fmt.Sprintf("%#v", bites.Null[int]{}), "bites.Null[int]{}"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestARawJSONKeepsACopyOfTheBytesAndWritesNullWhenEmpty(t *testing.T) {
	var r bites.RawJSON[map[string]int]
	if b, _ := r.MarshalJSON(); string(b) != "null" {
		t.Errorf("an empty RawJSON writes %s", b)
	}
	in := []byte(`{"a":1}`)
	if err := r.UnmarshalJSON(in); err != nil {
		t.Fatal(err)
	}
	in[2] = 'b'
	if b, _ := r.MarshalJSON(); string(b) != `{"a":1}` {
		t.Errorf("a RawJSON writes %s", b)
	}
}
