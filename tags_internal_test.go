package bites

import (
	"reflect"
	"testing"
)

// A malformed tag cannot sit in a test fixture, since go vet refuses the literal; the refusal is
// held here on tagKeys, which every Input field's tag goes through at Registration.
func TestAMalformedTagIsRefusedWithHowToWriteIt(t *testing.T) {
	_, err := tagKeys(reflect.StructTag("query:q"))
	want := "its tag `query:q` is malformed, so Go reads none of it: write key:\"value\" pairs separated by spaces, as path:\"id\" validate:\"min=1\""
	if err == nil || err.Error() != want {
		t.Fatalf("tagKeys(`query:q`) = %v, want %q", err, want)
	}
}
