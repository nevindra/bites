package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/nevindra/bites"
)

type HelloIn struct {
	Name string `query:"name" default:"world" validate:"max=64"`
}

type HelloOut struct {
	Message string
}

type UserIn struct {
	ID int64 `path:"id"`
}

type User struct {
	ID   int64
	Name string
}

var users = map[int64]string{1: "Ada", 2: "Grace"}

func hello(ctx context.Context, in HelloIn) (HelloOut, error) {
	return HelloOut{Message: "hello " + in.Name}, nil
}

func getUser(ctx context.Context, in UserIn) (User, error) {
	name, ok := users[in.ID]
	if !ok {
		return User{}, bites.NotFound("no user %d", in.ID)
	}
	return User{ID: in.ID, Name: name}, nil
}

func newApp() *bites.App {
	app := bites.New(bites.Options{})
	api := app.Public()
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
		log.Fatal(err)
	}
}
