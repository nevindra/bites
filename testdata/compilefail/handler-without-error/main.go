// A handler is func(context.Context, In) (Out, error): one that returns no error does not compile,
// so the route is refused before Registration can see it.
package main

import (
	"context"

	"github.com/nevindra/bites"
)

type Hello struct{ Message string }

func hello(ctx context.Context, in struct{}) Hello { return Hello{Message: "hi"} }

func main() {
	app := bites.New()
	app.Public()
	app.Get("/", hello) // ERROR "hello does not match inferred type .* for func\\(context.Context, In\\) \\(Out, error\\)"
}
