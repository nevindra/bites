//go:build ignore

package main

import (
	"context"

	"bites.dev/bites"
)

// Hello is the whole contract of GET /hello: one optional query parameter.
type Hello struct {
	Name string `query:"name" default:"world" validate:"max=64"`
}

type Greeting struct {
	Message string // wire name "message"
}

func hello(ctx context.Context, in Hello) (Greeting, error) {
	return Greeting{Message: "hello, " + in.Name}, nil
}

type GetUser struct {
	ID int64 `path:"id"`
}

type User struct {
	ID   int64
	Name string
}

var users = map[int64]User{1: {ID: 1, Name: "ada"}}

func getUser(ctx context.Context, in GetUser) (User, error) {
	u, ok := users[in.ID]
	if !ok {
		return User{}, bites.NotFound("user %d does not exist", in.ID)
	}
	return u, nil
}

func newApp(opts ...bites.Option) *bites.App {
	app := bites.New(opts...)
	bites.Get(app, "/hello", hello, bites.Public())
	bites.Get(app, "/users/{id}", getUser, bites.Public())
	return app
}
