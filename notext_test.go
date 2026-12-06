package bites_test

import (
	"context"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

type noTextIn struct {
	ID int64 `path:"id"`
	N  int   `query:"n"`
}

func TestAGETWhoseInputHoldsNoTextStillAnswersABadNumberAndAPercentEscapeByName(t *testing.T) {
	app := bites.New()
	app.Public().Get("/users/{id}", func(_ context.Context, in noTextIn) (struct{}, error) { return struct{}{}, nil })
	c := bitetest.New(t, app)
	c.Get("/users/abc?n=1").Expect(400).ExpectInvalid("path.id")
	c.Get("/users/42?n=x").Expect(400).ExpectInvalid("query.n")
	c.Get("/users/42?n=%31%32").Expect(200)
	c.Get("/users/%34%32?n=1").Expect(200)
	c.Get("/users/42?n=%zz").Expect(400).ExpectInvalid("query.n")
}
