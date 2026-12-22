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
	// A helper that is given nothing of the Input cannot point into it.
	return unrelated()
}

func helperFromHandler(ctx context.Context) error {
	return context.Cause(ctx) // want context-cause "bites.Cause"
}

func nonHTTPWorker(ctx context.Context) error {
	return context.Cause(ctx)
}

func badProvider(ctx context.Context, _ struct{}) (string, error) {
	if err := context.Cause(ctx); err != nil { // want context-cause "bites.Cause"
		return "", err
	}
	return "ok", nil
}

func badMiddleware(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	if err := context.Cause(ctx); err != nil { // want context-cause "bites.Cause"
		return bites.Response{}, err
	}
	return next.Call(ctx), nil
}

func badPolicy(ctx context.Context, _ struct{}) error {
	if err := context.Cause(ctx); err != nil { // want context-cause "bites.Cause"
		return err
	}
	return nil
}

func badCalls(ctx context.Context, in Validated) (bites.NoContent, error) {
	if err := context.Cause(ctx); err != nil { // want context-cause "bites.Cause"
		return bites.NoContent{}, err
	}
	_ = helperFromHandler(ctx)
	if in.Body.Title == "x" {
		return bites.NoContent{}, bites.Invalid(&in.Body.Title, "bad") // want invalid-outside-validate "InvalidAt"
	}
	return bites.NoContent{}, bites.Conflict("dup") // want error-status "409"
}

func callsRoutes(app *bites.App) {
	rate := limit.NewRate(limit.RateOptions{Limit: 10, Period: time.Minute, Burst: 20})
	// First-party Rate and RequestID middleware must not silence 409/403/422 checks.
	app.Use(middleware.RequestID(), rate)
	app.Provide(badProvider)
	app.Require(bites.Allow(badPolicy)).Use(bites.MiddlewareFunc(badMiddleware))
	app.Public().Post("/bad-calls", badCalls)
	_ = nonHTTPWorker
}

func unrelated() error {
	var local string
	return bites.Invalid(&local, "x") // want invalid-outside-validate "InvalidAt"
}

// stray is reached by no Validate.
func stray(v *Validated) error {
	return bites.Invalid(&v.Body.Title, "x") // want invalid-outside-validate "InvalidAt"
}
