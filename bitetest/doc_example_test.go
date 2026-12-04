package bitetest_test

import (
	"context"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

type pkgDocUser struct {
	ID   int64
	Name string
}

type pkgDocGetUser struct {
	ID int64 `path:"id"`
}

type pkgDocCreateUser struct {
	Token string `header:"X-Token"`
	Body  struct{ Name string }
}

func pkgDocGetUserH(ctx context.Context, in pkgDocGetUser) (pkgDocUser, error) {
	return pkgDocUser{ID: in.ID, Name: "Ada"}, nil
}

func pkgDocCreateUserH(ctx context.Context, in pkgDocCreateUser) (bites.Created[pkgDocUser], error) {
	return bites.Created[pkgDocUser]{Body: pkgDocUser{ID: 1, Name: in.Body.Name}, Location: "/users/1"}, nil
}

// The test of the package documentation, compiled and run here so that what `go doc` teaches is
// held by `go test`.
func TestThePackageDocExampleRunsAsItIsWritten(t *testing.T) {
	type User = pkgDocUser
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})
	app.Public().Get("/users/{id}", pkgDocGetUserH)
	app.Public().Post("/users", pkgDocCreateUserH)
	c := bitetest.New(t, app)

	c.Get("/users/7").Expect(200)
	c.Get("/users/abc").Expect(400).ExpectInvalid("path.id")
	user := bitetest.JSON[User](c.Get("/users/7").Expect(200))
	if user.ID != 7 {
		t.Fatalf("user = %+v", user)
	}
	c.WithHeader("X-Token", "t").Post("/users", map[string]any{"name": "Ada"}).Expect(201)
	clk.Advance(time.Minute)

	resp := c.Do(bitetest.Request{Method: "GET", Target: "/users/abc"})
	if resp.Status != 400 {
		t.Fatalf("status = %d", resp.Status)
	}
}
