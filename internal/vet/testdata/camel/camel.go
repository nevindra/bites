// Package camel is an application that names its members in camelCase.
package camel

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
	if in.Body.FirstName == "a" {
		return bites.NoContent{}, bites.InvalidAt("body.firstName", "x")
	}
	return bites.NoContent{}, bites.InvalidAt("body.first_name", "x") // want invalid-at "has no member \"first_name\"; it has firstName"
}

func newApp() *bites.App {
	app := bites.New(bites.Options{Naming: bites.CamelCase})
	app.Public().Post("/people", save)
	return app
}
