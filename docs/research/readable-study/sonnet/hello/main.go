// Command hello serves a greeting and a user lookup.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/nevindra/bites"
)

// Greet is the input of GET /hello.
type Greet struct {
	Name bites.Opt[string] `query:"name" validate:"max=64"`
}

// Greeting is the answer of GET /hello.
type Greeting struct {
	Message string
}

func greet(ctx context.Context, in Greet) (Greeting, error) {
	return Greeting{Message: "hello " + in.Name.Or("world")}, nil
}

// GetUser is the input of GET /users/{id}.
type GetUser struct {
	ID int64 `path:"id"`
}

// User is a user held in memory.
type User struct {
	ID   int64
	Name string
}

var users = map[int64]string{1: "Ada", 2: "Grace"}

func getUser(ctx context.Context, in GetUser) (User, error) {
	name, ok := users[in.ID]
	if !ok {
		return User{}, bites.NotFound("no user %d", in.ID)
	}
	return User{ID: in.ID, Name: name}, nil
}

func newApp() *bites.App {
	app := bites.New()
	r := app.Public()
	r.Get("/hello", greet)
	r.Get("/users/{id}", getUser)
	return app
}

func main() {
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp().ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}
