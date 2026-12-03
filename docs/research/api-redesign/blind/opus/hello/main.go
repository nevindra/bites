//go:build ignore

// hello serves two public routes: a greeting and a user lookup.
package main

import (
	"cmp"
	"context"
	"log"
	"os"

	"bites.dev/bites"
)

func main() {
	app := newApp()
	if err := app.Run(cmp.Or(os.Getenv("LISTEN"), ":8080")); err != nil {
		log.Fatal(err)
	}
}

func newApp() *bites.App {
	app := bites.New()

	r := app.Public()
	bites.Get(r, "/hello", hello)
	bites.Get(r, "/users/{id}", getUser)

	return app
}

type HelloInput struct {
	Name string `query:"name" default:"world" validate:"max=64"`
}

type Greeting struct {
	Message string `json:"message"`
}

func hello(ctx context.Context, in HelloInput) (Greeting, error) {
	return Greeting{Message: "hello, " + in.Name}, nil
}

type UserInput struct {
	ID int64 `path:"id"`
}

type User struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

var users = map[int64]string{1: "ada", 2: "grace"}

func getUser(ctx context.Context, in UserInput) (User, error) {
	name, ok := users[in.ID]
	if !ok {
		return User{}, bites.NotFound("no user with id %d", in.ID)
	}
	return User{ID: in.ID, Name: name}, nil
}
