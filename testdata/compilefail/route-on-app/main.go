// A route is added to a Router, which says who may call it: app.Public() or app.Require(policy).
// The App has no route methods, so a route that states neither does not compile (ADR 0102).
package main

import (
	"context"

	"github.com/nevindra/bites"
)

type Hello struct{ Message string }

func hello(ctx context.Context, in struct{}) (Hello, error) { return Hello{Message: "hi"}, nil }

func main() {
	app := bites.New()
	app.Get("/", hello) // ERROR "app.Get undefined \\(type \\*bites.App has no field or method Get\\)"
}
