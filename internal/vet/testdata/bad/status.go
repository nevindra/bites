package bad

import (
	"context"
	"fmt"

	"github.com/nevindra/bites"
)

var errGone = bites.Gone("gone")

type Thing struct {
	ID   int64 `path:"id"`
	Body struct{ A string }
}

func lost(ctx context.Context, in ByID) (bites.NoContent, error) {
	switch in.ID {
	case 1:
		return bites.NoContent{}, bites.NotFound("no %d", in.ID) // want error-status "404"
	case 2:
		return bites.NoContent{}, bites.Conflict("x").WithCode("c") // want error-status "409"
	case 3:
		return bites.NoContent{}, fmt.Errorf("load: %w", errGone) // want error-status "410"
	case 4:
		return bites.NoContent{}, bites.NewError(418, "teapot") // want error-status "418"
	case 5:
		return bites.NoContent{}, bites.BadRequest("x")
	case 6:
		return bites.NoContent{}, bites.Unauthorized("x")
	case 7:
		return bites.NoContent{}, bites.InternalServerError("x")
	}
	return bites.NoContent{}, nil
}

// The closure's returns are not the handler's.
func closure(ctx context.Context, in ByID) (bites.NoContent, error) {
	f := func() error { return bites.NotFound("x") }
	return bites.NoContent{}, f()
}

func forbidden(ctx context.Context, in ByID) (bites.NoContent, error) {
	return bites.NoContent{}, bites.Forbidden("x")
}

func forbiddenOpen(ctx context.Context, in ByID) (bites.NoContent, error) {
	return bites.NoContent{}, bites.Forbidden("x") // want error-status "403"
}

func tooBig(ctx context.Context, in Thing) (bites.NoContent, error) {
	return bites.NoContent{}, bites.PayloadTooLarge("x")
}

func problem(status int, detail string) error {
	return bites.NewError(status, "%s", detail)
}

func goneHelper() error {
	return bites.Gone("gone")
}

// A helper that branches across different statuses is skipped rather than guessing.
func mapDBErr(id int64) error {
	if id == 1 {
		return bites.NotFound("missing")
	}
	return bites.Conflict("duplicate")
}

func viaHelpers(ctx context.Context, in ByID) (bites.NoContent, error) {
	switch in.ID {
	case 1:
		return bites.NoContent{}, problem(409, "dup") // want error-status "409"
	case 2:
		return bites.NoContent{}, goneHelper() // want error-status "410"
	case 3:
		return bites.NoContent{}, bites.NotFound("first") // want error-status "404"
	case 4:
		return bites.NoContent{}, bites.NotFound("second")
	case 5:
		return bites.NoContent{}, mapDBErr(in.ID)
	case 6:
		return bites.NoContent{}, problem(int(in.ID), "dynamic")
	}
	return bites.NoContent{}, nil
}

type Detail struct{ Why string }

func statuses(app *bites.App) {
	public := app.Public()
	public.Get("/lost/{id}", lost)
	public.Get("/stated/{id}", lost, bites.ErrorStatuses(404, 409, 410, 418))
	public.Get("/typed/{id}", lost, bites.ErrorStatus[Detail](409), bites.ErrorStatuses(404, 410, 418))
	shared := []bites.RouteOption{bites.ErrorStatuses(404, 409, 410), bites.ErrorStatuses(418)}
	public.Get("/shared/{id}", lost, shared...)
	public.Get("/hidden/{id}", lost, bites.Undocumented())
	public.Get("/unread/{id}", lost, moreOptions()...)
	public.Get("/closure/{id}", closure)
	app.Require(bites.Authenticated[int]()).Get("/forbidden/{id}", forbidden)
	public.Get("/open/{id}", forbiddenOpen)
	public.Post("/big/{id}", tooBig)
	public.Get("/helpers/{id}", viaHelpers)
}

func moreOptions() []bites.RouteOption { return nil }
