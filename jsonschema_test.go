package bites

import (
	"reflect"
	"testing"

	"github.com/nevindra/bites/internal/wire"
)

// The codec reads a JSONSchema member by member and by name (wire.SchemaFrom), so a field added to
// one and not the other would be dropped in silence.
func TestJSONSchemaAndJSONPropertyHaveTheFieldsOfTheSchemaTheCodecReads(t *testing.T) {
	for _, pair := range [][2]reflect.Type{
		{reflect.TypeFor[JSONSchema](), reflect.TypeFor[wire.JSONSchema]()},
		{reflect.TypeFor[JSONProperty](), reflect.TypeFor[wire.JSONProperty]()},
	} {
		root, w := pair[0], pair[1]
		if root.NumField() != w.NumField() {
			t.Fatalf("%s has %d fields, %s has %d", root, root.NumField(), w, w.NumField())
		}
		for i := range root.NumField() {
			rf, wf := root.Field(i), w.Field(i)
			if rf.Name != wf.Name || rf.Type.Kind() != wf.Type.Kind() {
				t.Errorf("%s.%s (%s) is %s.%s (%s) in the codec", root, rf.Name, rf.Type.Kind(), w, wf.Name, wf.Type.Kind())
			}
		}
	}
}

func TestASchemaWithPropertiesAndItemsReachesTheCodecWhole(t *testing.T) {
	s := JSONSchema{Type: "object", Nullable: true, Open: true, Properties: []JSONProperty{
		{Name: "tags", Required: true, Schema: JSONSchema{Type: "array", Items: &JSONSchema{Type: "string", Format: "email"}}},
	}}
	want := wire.JSONSchema{Type: "object", Nullable: true, Open: true, Properties: []wire.JSONProperty{
		{Name: "tags", Required: true, Schema: wire.JSONSchema{Type: "array", Items: &wire.JSONSchema{Type: "string", Format: "email"}}},
	}}
	if got := s.wire(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if err := (JSONSchema{}).Check(); err == nil {
		t.Error("the zero JSONSchema passes Check")
	}
}
