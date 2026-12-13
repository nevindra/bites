// Manage takes Components, so a value with no lifetime to manage does not compile, and neither
// does a type with a Run and no ComponentName (ADR 0079).
package main

import (
	"context"

	"github.com/nevindra/bites"
)

type consumer struct{}

func (consumer) Run(context.Context) error { return nil }

func main() {
	app := bites.New()
	app.Manage(42)                                         // ERROR "does not implement bites.Component \\(missing method ComponentName\\)"
	app.Manage(func(context.Context) error { return nil }) // ERROR "does not implement bites.Component \\(missing method ComponentName\\)"
	app.Manage(consumer{})                                 // ERROR "consumer does not implement bites.Component \\(missing method ComponentName\\)"
}
