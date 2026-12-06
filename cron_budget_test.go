package bites

import (
	"context"
	"testing"
)

func TestARouteBesideACronKeepsTheRequestAllocationsAtTwo(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	var app *App
	c := memRig(t, func(a *App) {
		app = a
		a.Manage(Cron("nightly", "CRON_TZ=UTC 30 2 * * *", func(context.Context) error { return nil }))
		a.Public().Post("/users/{id}", budgetHandler)
	})
	waitComponentsStarted(t, app)
	got := keepAlive(t, c, post("/users/42?expand=true&page=3", typedBody), "HTTP/1.1 200 OK")
	t.Logf("allocations per request, typed JSON POST beside a Cron: %v", got)
	if got != 2 {
		t.Fatalf("allocs/request = %v, want exactly 2 (ADR 0092: a Cron adds nothing to the request path)", got)
	}
}
