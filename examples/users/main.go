// Command users is the README's taste as a program: a typed route, a 400 that names the field a
// client got wrong, and a route that is refused if its types do not fit its pattern. Run it and try
//
//	curl -i localhost:8080/users/1?expand=true
//	curl -i localhost:8080/users/abc
//	curl -i -X POST localhost:8080/users -H 'Content-Type: application/json' -d '{"name":"Grace"}'
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/nevindra/bites"
)

// GetUser is the Input of the route of one user: the id comes from the path, and ?expand=true is
// read from the query (false when absent).
type GetUser struct {
	ID     int64           `path:"id"`
	Expand bites.Opt[bool] `query:"expand"`
}

// CreateUser is the Input of the route that makes a user: the JSON body is the Body field. A name
// of "" is a 400 naming body.name, and an email is optional.
type CreateUser struct {
	Body struct {
		Name  string `validate:"min=1,max=80"`
		Email bites.Opt[string]
	}
}

// User is what the routes answer. An empty email and a false admin are left off the wire.
type User struct {
	ID    int64
	Name  string
	Email string `json:",omitzero"`
	Admin bool   `json:",omitzero"`
}

// Users stands in for the struct that owns a database pool (ADR 0014): handlers are its methods,
// registered as method values.
type Users struct {
	mu   sync.Mutex
	byID map[int64]User
	show bites.Route[GetUser] // the route of one user, which Create's Location is built from (ADR 0107)
}

// Get answers a user, and as an administrator when ?expand=true asks about user 1.
func (u *Users) Get(ctx context.Context, in GetUser) (User, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	user, ok := u.byID[in.ID]
	if !ok {
		return User{}, bites.NotFound("no such user")
	}
	user.Admin = in.Expand.Or(false) && user.ID == 1
	return user, nil
}

// Create stores a user and answers 201 with the path of the new user as its Location.
func (u *Users) Create(ctx context.Context, in CreateUser) (bites.Created[User], error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	id := int64(len(u.byID) + 1)
	user := User{ID: id, Name: in.Body.Name, Email: in.Body.Email.Or("")}
	u.byID[id] = user
	return bites.NewCreated(user, u.show.URL(GetUser{ID: id})), nil
}

// newApp builds the app without serving it, so a test can check it (ADR 0007).
func newApp() *bites.App {
	app := bites.New()
	// Every route states who may call it (ADR 0102). This demo has no sign-in, so all of them are
	// on the Router anyone may call; an app with accounts adds routes to app.Require(policy).
	public := app.Public()

	users := &Users{byID: map[int64]User{1: {ID: 1, Name: "Ada"}}}

	users.show = public.Get("/users/{id}", users.Get, bites.ErrorStatuses(404))
	public.Post("/users", users.Create)
	return app
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp().ListenAndServe(ctx, ":8080"); err != nil {
		log.Fatal(err)
	}
}
