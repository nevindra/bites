package bites_test

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// A domain's own methods whose names are one edit from a rule's but whose shape is not the rule's.
type (
	cartLines []string
	money     int64
)

func (cartLines) Item(i int) string                { return "" }
func (money) Value() (driver.Value, error)         { return nil, nil }
func (m money) Ranges(of []int64) [][2]int64       { return nil }
func (cartLines) Check() error                     { return nil }
func (cartLines) Accepts(kind string) (bool, bool) { return true, true }

type domainNamesIn struct {
	Query struct{ Price bites.Opt[money] }
	Body  struct{ Lines cartLines }
}

func TestAMethodOneEditFromARuleButOfAnotherShapeIsTheDomainsOwnAndIsAccepted(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Post("/cart", func(_ context.Context, in domainNamesIn) (struct{ N int }, error) {
			return struct{ N int }{len(in.Body.Lines)}, nil
		})
	})
	if r := srv.Do(bitetest.Request{Method: "POST", Target: "/cart?price=3", JSON: map[string]any{"lines": []string{"a", "b"}}}); r.Status != 200 || r.Text() != `{"n":2}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}
