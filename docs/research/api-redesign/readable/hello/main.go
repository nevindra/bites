//go:build ignore

// Command hello greets a caller by name and answers a user by id.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/nevindra/bites"
)

// Hello is the input of GET /hello: ?name=, "world" when absent, at most 64 characters.
type Hello struct {
	Name string `query:"name" default:"world" validate:"max=64"`
}

type Greeting struct{ Message string }

func hello(ctx context.Context, in Hello) (Greeting, error) {
	return Greeting{Message: "hello " + in.Name}, nil
}

// UserID is the input of GET /users/{id}.
type UserID struct {
	ID int64 `path:"id"`
}

type User struct {
	ID   int64
	Name string
}

var users = map[int64]User{1: {ID: 1, Name: "Ada"}, 2: {ID: 2, Name: "Grace"}}

func getUser(ctx context.Context, in UserID) (User, error) {
	u, ok := users[in.ID]
	if !ok {
		return User{}, bites.NotFound("no user with id %d", in.ID)
	}
	return u, nil
}

// newApp registers every route; a route can only be added to a Router, and a Router only comes
// from app.Public() or app.Require(policy), so a route that states no policy does not compile.
func newApp() *bites.App {
	app := bites.New()
	public := app.Public()
	public.Get("/hello", hello)
	public.Get("/users/{id}", getUser)
	return app
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp().ListenAndServe(ctx, ":8080"); err != nil {
		log.Fatal(err)
	}
}
