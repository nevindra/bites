//go:build ignore

package main

import (
	"context"

	"github.com/nevindra/bites"
)

// Name is at most 64 characters.
type Name string

func (Name) Length() (min, max int) { return 0, 64 }

type Hello struct {
	Query struct{ Name bites.Opt[Name] }
}

type Greeting struct{ Message string }

func hello(ctx context.Context, in Hello) (Greeting, error) {
	return Greeting{Message: "hello " + string(in.Query.Name.Or("world"))}, nil
}

type GetUser struct {
	Path struct{ ID int64 }
}

type User struct {
	ID   int64
	Name string
}

var users = map[int64]User{1: {ID: 1, Name: "Ada"}, 2: {ID: 2, Name: "Grace"}}

func getUser(ctx context.Context, in GetUser) (User, error) {
	u, ok := users[in.Path.ID]
	if !ok {
		return User{}, bites.NotFound("no such user")
	}
	return u, nil
}

// T6: scope options are given at construction, so there is no app.Public() call and no order rule.
func newApp(context.Context, bites.Process) (*bites.App, error) {
	app := bites.New(bites.Public())
	app.Get("/hello", hello)
	app.Get("/users/{id}", getUser)
	return app, nil
}

// T1: Main installs SIGINT and SIGTERM handling (its doc says so), serves on :8080 when no Listen
// component was added (and logs that it did), drains for 25 s, and exits non-zero on an error.
func main() { bites.Main(newApp) }
