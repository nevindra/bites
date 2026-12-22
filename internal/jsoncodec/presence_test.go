package jsoncodec_test

import (
	"reflect"
	"testing"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/jsoncodec"
)

// The root's Opt and Null have JSON methods for the code outside the codec. The codec takes them
// by their shape and must not start calling those methods.
func TestTheCodecWritesAnOptAndANullWithOmitzeroAsBeforeAndWithoutAllocating(t *testing.T) {
	type row struct {
		Opt   bites.Opt[string]           `json:",omitzero"`
		Null  bites.Null[int]             `json:",omitzero"`
		Patch bites.Opt[bites.Null[bool]] `json:",omitzero"`
		Plain bites.Null[int]
	}
	enc, err := jsoncodec.CompileEncoder(reflect.TypeFor[row](), jsoncodec.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		v    row
		want string
	}{
		{row{}, `{"plain":null}`},
		{row{Opt: bites.Some(""), Null: bites.NonNull(0), Patch: bites.Some(bites.Null[bool]{}), Plain: bites.NonNull(1)}, `{"opt":"","null":0,"patch":null,"plain":1}`},
	} {
		buf := make([]byte, 0, 128)
		got, err := enc.Append(buf, unsafe.Pointer(&c.v))
		if err != nil || string(got) != c.want {
			t.Errorf("wrote %s (%v), want %s", got, err, c.want)
		}
		if n := testing.AllocsPerRun(100, func() { _, _ = enc.Append(buf, unsafe.Pointer(&c.v)) }); n != 0 {
			t.Errorf("%v allocations to write %s, want 0", n, c.want)
		}
	}
}
