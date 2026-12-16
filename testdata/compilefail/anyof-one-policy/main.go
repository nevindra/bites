// AnyOf chooses among two or more policies: its first two parameters are not variadic, so calling
// AnyOf with zero or one Policy does not compile (ADR 0102).
package main

import (
	"github.com/nevindra/bites"
)

func main() {
	tok := bites.BearerToken(bites.NewSecret("t"))
	_ = bites.AnyOf()    // ERROR "not enough arguments in call to bites.AnyOf"
	_ = bites.AnyOf(tok) // ERROR "not enough arguments in call to bites.AnyOf"
}
