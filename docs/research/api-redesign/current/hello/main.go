package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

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

func newApp(opts ...bites.Option) *bites.App {
	app := bites.New(opts...)
	app.Public()
	app.Get("/hello", hello)
	app.Get("/users/{id}", getUser)
	return app
}

func main() {
	app := newApp()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, 20*time.Second, func() error { return app.Listen(":8080") }); err != nil {
		log.Fatal(err)
	}
}
