// Command hello answers a greeting and looks users up in memory.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/nevindra/bites"
)

// Hello is the Input of GET /hello.
type Hello struct {
	Name string `query:"name" default:"world" validate:"max=64"`
}

// Greeting is what GET /hello answers.
type Greeting struct {
	Message string
}

// UserID is the Input of GET /users/{id}.
type UserID struct {
	ID int64 `path:"id"`
}

// User is a user held in memory.
type User struct {
	ID   int64
	Name string
}

var users = map[int64]User{
	1: {ID: 1, Name: "Ada"},
	2: {ID: 2, Name: "Grace"},
}

func hello(ctx context.Context, in Hello) (Greeting, error) {
	return Greeting{Message: "hello " + in.Name}, nil
}

func getUser(ctx context.Context, in UserID) (User, error) {
	u, ok := users[in.ID]
	if !ok {
		return User{}, bites.NotFound("no user %d", in.ID)
	}
	return u, nil
}

func newApp() *bites.App {
	app := bites.New(bites.Options{})
	api := app.Public() // both routes are open to anyone, by decision
	api.Get("/hello", hello)
	api.Get("/users/{id}", getUser)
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
		slog.Error("hello stopped", "err", err)
		os.Exit(1)
	}
}
