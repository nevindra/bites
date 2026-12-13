package bites_test

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/nevindra/bites"
)

// ListNotes pages with defaults and bounds stated as tags, and checks a rule across two fields.
type ListNotes struct {
	Since bites.Opt[string] `query:"since" pattern:"^[0-9]{4}-[0-9]{2}-[0-9]{2}$"`
	Until bites.Opt[string] `query:"until" pattern:"^[0-9]{4}-[0-9]{2}-[0-9]{2}$"`
	Limit int               `query:"limit" default:"50" validate:"min=1,max=100"`
}

// Validate runs after every field has decoded, on the pointer receiver, and names the field.
func (in *ListNotes) Validate() error {
	since, hasSince := in.Since.Get()
	until, hasUntil := in.Until.Get()
	if hasSince && hasUntil && until < since {
		return bites.InvalidAt("query.until", "must not be before query.since")
	}
	return nil
}

func listNotes(ctx context.Context, in ListNotes) ([]Note, error) { return nil, nil }

func deleteNote(ctx context.Context, in GetNote) (bites.NoContent, error) {
	return bites.NoContent{}, nil
}

// onlyAdmins is a policy: it asks for the header it reads as its second parameter, and its error is
// the answer. A missing X-Role is a 400 naming header.X-Role before onlyAdmins runs.
func onlyAdmins(ctx context.Context, d struct {
	Role string `header:"X-Role"`
}) error {
	if d.Role != "admin" {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}

// A route is public, or states the policy that decides who may call it, on its Router.
func ExampleApp_Require() {
	app := bites.New(bites.Options{})
	app.Public().Get("/notes", listNotes)
	admin := app.Require(bites.Allow(onlyAdmins))
	admin.Delete("/notes/{id}", deleteNote)
	if err := app.Check(); err != nil {
		fmt.Println(err)
		return
	}
	for _, r := range app.Routes() {
		fmt.Println(r.Method, r.Pattern)
	}
	// Output:
	// GET /notes
	// DELETE /notes/{id}
}

// Pool is a Component: it checks its database at start and closes it at stop.
type Pool struct{ closed atomic.Bool }

func (p *Pool) ComponentName() string { return "pool" }

func (p *Pool) Check(ctx context.Context) error { return nil }
func (p *Pool) Close() error                    { p.closed.Store(true); return nil }

// Consumer runs until the app stops, and says when it is not ready to take traffic.
type Consumer struct{ connected atomic.Bool }

func (c *Consumer) ComponentName() string { return "consumer" }

func (c *Consumer) Run(ctx context.Context) error {
	c.connected.Store(true)
	<-ctx.Done() // the app is stopping: finish what is in hand and return
	c.connected.Store(false)
	return nil
}

func (c *Consumer) Ready() bool { return c.connected.Load() }

// A Component has a ComponentName and Migrate, Check, Run, Ready or Close methods. The app runs them
// before any route is served, in the order given, and stops them in reverse after the drain.
func ExampleApp_Manage() {
	app := bites.New(bites.Options{})
	app.Manage(&Pool{}, &Consumer{}) // the pool first: it stops last
	app.Public().Get("/notes/{id}", getNote)
	fmt.Println(app.Check())
	// Output: <nil>
}
