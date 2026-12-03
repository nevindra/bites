// Require takes at least one Policy: its first parameter is not variadic, so a Router that
// requires nothing does not compile; app.Public() is the Router anyone may call (ADR 0102).
package main

import (
	"context"

	"github.com/nevindra/bites"
)

type Hello struct{ Message string }

func hello(ctx context.Context, in struct{}) (Hello, error) { return Hello{Message: "hi"}, nil }

func main() {
	app := bites.New()
	app.Require().Get("/", hello) // ERROR "not enough arguments in call to app.Require"
}
