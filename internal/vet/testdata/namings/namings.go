// Package namings holds two applications with two naming policies, so which one a route is under
// cannot be said from the source.
package namings

import (
	"context"

	"github.com/nevindra/bites"
)

type Person struct {
	Body struct {
		FirstName string
	}
}

func save(ctx context.Context, in Person) (bites.NoContent, error) {
	switch in.Body.FirstName {
	case "a":
		return bites.NoContent{}, bites.InvalidAt("body.firstName", "x")
	case "b":
		return bites.NoContent{}, bites.InvalidAt("body.first_name", "x")
	}
	return bites.NoContent{}, bites.InvalidAt("body.lastName", "x") // want invalid-at "no member \"lastName\""
}

func newApps() (*bites.App, *bites.App) {
	snake := bites.New()
	snake.Public().Post("/people", save)
	camel := bites.New(bites.Options{Naming: bites.CamelCase})
	camel.Public().Post("/people", save)
	return snake, camel
}
