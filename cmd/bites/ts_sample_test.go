package main

import (
	"context"
	"time"

	"github.com/nevindra/bites"
)

// The types below are the shapes of the TypeScript client's tests: each is a case of the mapping.

// Role is an enum: a type with Values.
type Role string

func (Role) Values() []Role { return []Role{"admin", "member"} }

// Address is a nested object with an optional member.
type Address struct {
	Street string
	City   string `json:"city,omitempty"`
}

// User is the answer most routes of the sample give.
type User struct {
	ID       int64
	Name     string
	Email    string `json:"email"`
	Role     Role
	Nickname *string
	Tags     []string
	Meta     map[string]int
	Address  Address
	Born     bites.Date
	Joined   time.Time
}

// Pet is the second variant of an answer with two bodies.
type Pet struct{ Name string }

// sampleStages is a list of stages read as one comma-separated value.
type sampleStages []string

func (sampleStages) CommaSeparated() bool { return true }

type GetUser struct {
	Path  struct{ ID int64 }
	Query struct {
		Expand bites.Opt[bool]
		Stage  bites.Opt[sampleStages]
	}
	Header struct{ TraceID bites.Opt[string] }
}

type CreateUser struct {
	Body struct {
		Name string
		Role Role
		Tags []string
	}
}

// Tick is one event of the stream, and Said and Line the messages of the chat.
type Tick struct{ N int }

type Said struct{ Text string }

type Line struct{ Text string }

type Feed struct{ Path struct{ Room string } }

type Chat struct{ Path struct{ Room string } }

type LookUp struct{ Path struct{ ID int64 } }

// sampleApp registers one route of each shape the generator maps, with handlers a client can
// call: a user with id 404 is not found, one with id 0 is answered with no content.
func sampleApp() *bites.App {
	app := bites.New()
	app.Public()
	app.Get("/users/{id}", func(ctx context.Context, in GetUser) (User, error) {
		if in.Path.ID == 404 {
			return User{}, bites.NotFound("no such user")
		}
		name := "Ada"
		if v, ok := in.Header.TraceID.Get(); ok {
			name = "traced " + v
		}
		if v, ok := in.Query.Stage.Get(); ok {
			name += " " + v[0]
		}
		return User{ID: in.Path.ID, Name: name, Role: "admin", Tags: []string{}}, nil
	})
	app.Post("/users", func(ctx context.Context, in CreateUser) (bites.Created[User], error) {
		return bites.Created[User]{Body: User{ID: 1, Name: in.Body.Name, Role: in.Body.Role, Tags: in.Body.Tags}, Location: "/users/1"}, nil
	})
	app.Get("/look-up/{id}", func(ctx context.Context, in LookUp) (bites.OneOf2[bites.OK[User], bites.NoContent], error) {
		type answer = bites.OneOf2[bites.OK[User], bites.NoContent]
		if in.Path.ID == 0 {
			return answer{}.B(bites.NoContent{}), nil
		}
		return answer{}.A(bites.OK[User]{Body: User{ID: in.Path.ID, Name: "Ada", Role: "member", Tags: []string{}}}), nil
	}, bites.ErrorStatuses(404))
	app.Get("/pets/{id}", func(ctx context.Context, in LookUp) (bites.OneOf2[bites.OK[User], bites.OK[Pet]], error) {
		type answer = bites.OneOf2[bites.OK[User], bites.OK[Pet]]
		return answer{}.B(bites.OK[Pet]{Body: Pet{Name: "Rex"}}), nil
	})
	app.Get("/feed/{room}", func(ctx context.Context, in Feed) (bites.Events[Tick], error) {
		return bites.Events[Tick]{Send: func(ctx context.Context, e bites.EventSender[Tick]) error { return nil }}, nil
	})
	app.WebSocket("/chat/{room}", func(ctx context.Context, in Chat, s *bites.Socket[Line]) (bites.Inbox[Line, Said], error) {
		return bites.Inbox[Line, Said]{}, nil
	})
	app.OpenAPI("/openapi.json", bites.Info{Title: "Sample", Version: "1.2.3"})
	return app
}
