package bites_test

import (
	"context"
	"strconv"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
)

type benchOpenAPIAddress struct {
	Street  string `validate:"min=1,max=120"`
	City    string `validate:"min=1,max=80"`
	Country string `pattern:"^[A-Z]{2}$"`
}

type benchOpenAPIUser struct {
	ID      uuid.UUID           `validate:"readonly"`
	Name    string              `validate:"min=1,max=100"`
	Email   string              `validate:"email"`
	Address benchOpenAPIAddress
	Created time.Time `validate:"readonly"`
}

type benchOpenAPIOrderItem struct {
	SKU      string `pattern:"^[A-Z0-9-]{3,20}$"`
	Quantity int    `validate:"min=1,max=1000"`
	Price    int64  `validate:"min=0"`
}

type benchOpenAPIOrder struct {
	ID      uuid.UUID               `validate:"readonly"`
	User    benchOpenAPIUser
	Items   []benchOpenAPIOrderItem `validate:"min=1,max=50"`
	Note    bites.Opt[string]       `validate:"max=500"`
	Created time.Time               `validate:"readonly"`
}

type benchOpenAPICreateOrderIn struct {
	Tenant string `header:"X-Tenant" validate:"min=1,max=32"`
	Body   benchOpenAPIOrder
}

type benchOpenAPIUpdateUserIn struct {
	ID   uuid.UUID `path:"id"`
	Body benchOpenAPIUser
}

type benchOpenAPISearchFormIn struct {
	Form struct {
		Query string `validate:"min=1,max=100"`
		Code  string `pattern:"^[A-Z0-9-]{3,20}$"`
		Limit int    `validate:"min=1,max=100"`
	}
}

func BenchmarkCheckAndOpenAPI200(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		app := bites.New(bites.Options{})
		pub := app.Public()
		pub.OpenAPI("/openapi.json", bites.Info{Title: "Bench", Version: "1.0.0"})
		for i := range 67 {
			p := strconv.Itoa(i)
			pub.Post("/v1/orders-"+p, func(context.Context, benchOpenAPICreateOrderIn) (benchOpenAPIOrder, error) {
				return benchOpenAPIOrder{}, nil
			})
			pub.Put("/v1/users-"+p+"/{id}", func(context.Context, benchOpenAPIUpdateUserIn) (benchOpenAPIUser, error) {
				return benchOpenAPIUser{}, nil
			})
			pub.Post("/v1/search-"+p, func(context.Context, benchOpenAPISearchFormIn) (benchOpenAPIUser, error) {
				return benchOpenAPIUser{}, nil
			})
		}
		if err := app.Check(); err != nil {
			b.Fatal(err)
		}
	}
}
