package bad

import (
	"context"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/middleware"
)

type Validated struct {
	Body struct {
		Title string
	}
}

func (v *Validated) Validate() error {
	if v.Body.Title == "" {
		return bites.Invalid(&v.Body.Title, "must not be empty")
	}
	return nil
}

func badCalls(ctx context.Context, in Validated) (bites.NoContent, error) {
	if err := context.Cause(ctx); err != nil { // want context-cause "bites.Cause"
		return bites.NoContent{}, err
	}
	if in.Body.Title == "x" {
		return bites.NoContent{}, bites.Invalid(&in.Body.Title, "bad") // want invalid-outside-validate "InvalidAt"
	}
	return bites.NoContent{}, bites.Conflict("dup") // want error-status "409"
}

func callsRoutes(app *bites.App) {
	rate := limit.NewRate(limit.RateOptions{Limit: 10, Period: time.Minute, Burst: 20})
	// First-party Rate and RequestID middleware must not silence 409/403/422 checks.
	app.Use(middleware.RequestID(), rate)
	app.Public().Post("/bad-calls", badCalls)
}
