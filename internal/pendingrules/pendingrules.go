// Package pendingrules lets a test that reads a rule tag (validate, pattern, default, example)
// skip while wire.ParseFieldRules is the stub of wave 0, which refuses every rule tag. It is a
// bridge between wave 1B, which reads Inputs as flat tagged structs, and wave 1A, which parses
// the rule tags: once 1A's parser is in, Skip never skips, and the package is deleted with its
// callers' lines.
package pendingrules

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nevindra/bites/internal/wire"
)

// Waiting reports whether the rule tags are still refused by the stub, and why.
func Waiting() (bool, string) {
	probe := reflect.StructField{Name: "N", Type: reflect.TypeFor[int](), Tag: `validate:"min=1"`}
	if _, err := wire.ParseFieldRules(probe, wire.PlaceQuery); err != nil && strings.Contains(err.Error(), "not read yet") {
		return true, "needs wave 1A's rule tags: wire.ParseFieldRules is still the stub"
	}
	return false, ""
}

// Skip skips t while the rule tags are refused by the stub.
func Skip(t testing.TB) {
	t.Helper()
	if waiting, why := Waiting(); waiting {
		t.Skip(why)
	}
}
