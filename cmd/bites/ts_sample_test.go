package main

import (
	"context"
	"time"

	"github.com/nevindra/bites"
)

// The types below are the shapes of the TypeScript client's tests: each is a case of the mapping.

// Role is an enum: each field of it states its values with validate:"oneof=admin member".
type Role string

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
	Role     Role   `validate:"oneof=admin member"`
	Nickname *string
	Tags     []string
	Meta     map[string]int
	Address  Address
	Born     bites.Date
	Joined   time.Time
}

// Pet is the second variant of an answer with two bodies.
type Pet struct{ Name string }

type GetUser struct {
	ID      int64               `path:"id"`
	Expand  bites.Opt[bool]     `query:"expand"`
	Stage   bites.Opt[[]string] `query:"stage,comma"`
	TraceID bites.Opt[string]   `header:"Trace-Id"`
}

type CreateUser struct {
	Body struct {
		Name string
		Role Role `validate:"oneof=admin member"`
		Tags []string
	}
}

// Tick is one event of the stream, and Said and Line the messages of the chat.
type Tick struct{ N int }

type Said struct{ Text string }

type Line struct{ Text string }

type Feed struct {
	Room string `path:"room"`
}

type Chat struct {
	Room string `path:"room"`
}

type LookUp struct {
	ID int64 `path:"id"`
}

// PutBlob takes the body as bytes of any type, which the document states as */*.
type PutBlob struct{ Body []byte }

// sampleApp registers one route of each shape the generator maps, with handlers a client can
// call: a user with id 404 is not found, one with id 0 is answered with no content.
func sampleApp() *bites.App {
	app := bites.New()

	app.Public().Get("/users/{id}", func(ctx context.Context, in GetUser) (User, error) {
		if in.ID == 404 {
			return User{}, bites.NotFound("no such user")
		}
		name := "Ada"
		if v, ok := in.TraceID.Get(); ok {
			name = "traced " + v
		}
		if v, ok := in.Stage.Get(); ok {
			name += " " + v[0]
		}
		return User{ID: in.ID, Name: name, Role: "admin", Tags: []string{}}, nil
	})
	app.Public().Post("/users", func(ctx context.Context, in CreateUser) (bites.Created[User], error) {
		return bites.Created[User]{Body: User{ID: 1, Name: in.Body.Name, Role: in.Body.Role, Tags: in.Body.Tags}, Location: "/users/1"}, nil
	})
	app.Public().Get("/look-up/{id}", func(ctx context.Context, in LookUp) (bites.OneOf2[bites.OK[User], bites.NoContent], error) {
		type answer = bites.OneOf2[bites.OK[User], bites.NoContent]
		if in.ID == 0 {
			return answer{}.B(bites.NoContent{}), nil
		}
		return answer{}.A(bites.OK[User]{Body: User{ID: in.ID, Name: "Ada", Role: "member", Tags: []string{}}}), nil
	}, bites.ErrorStatuses(404))
	app.Public().Get("/pets/{id}", func(ctx context.Context, in LookUp) (bites.OneOf2[bites.OK[User], bites.OK[Pet]], error) {
		type answer = bites.OneOf2[bites.OK[User], bites.OK[Pet]]
		return answer{}.B(bites.OK[Pet]{Body: Pet{Name: "Rex"}}), nil
	})
	app.Public().Get("/feed/{room}", func(ctx context.Context, in Feed) (bites.Events[Tick], error) {
		return bites.Events[Tick]{Run: func(ctx context.Context, e bites.EventSender[Tick]) error { return nil }}, nil
	})
	// Bytes, Stream and File answers and a raw body, none with a MediaType: the document says */*.
	app.Public().Put("/blobs", func(ctx context.Context, in PutBlob) (bites.Bytes, error) {
		return bites.Bytes{ContentType: "application/octet-stream", Body: in.Body}, nil
	})
	app.Public().Get("/exports", func(ctx context.Context, in struct{}) (bites.Stream, error) {
		return bites.Stream{ContentType: "text/csv", Write: func(ctx context.Context, w *bites.StreamWriter) error { return nil }}, nil
	})
	app.Public().Get("/manual", func(ctx context.Context, in struct{}) (bites.File, error) {
		return bites.FileBytes("manual.pdf", []byte("x"), time.Time{}), nil
	})
	app.Public().WebSocket("/chat/{room}", func(ctx context.Context, in Chat, s *bites.Socket[Line]) (bites.Inbox[Said], error) {
		return bites.Inbox[Said]{}, nil
	})
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Sample", Version: "1.2.3"})
	return app
}
