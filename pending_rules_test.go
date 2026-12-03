package bites

import (
	"testing"

	"github.com/nevindra/bites/internal/pendingrules"
)

// NeedsRuleTags skips a test that reads a rule tag (validate, pattern, default, example) while
// wire.ParseFieldRules is the stub of wave 0, which refuses every rule tag; it runs once wave 1A's
// parser is in. The ones that need a rule call this first, so the suite says which are waiting
// and none passes by accident.
func NeedsRuleTags(t testing.TB) {
	t.Helper()
	pendingrules.Skip(t)
}
