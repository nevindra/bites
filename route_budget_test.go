package bites

import (
	"context"
	"testing"
)

type routeBudgetIn struct{ Path struct{ ID int64 } }

func TestBuildingTheURLOfARouteWithOnePathParameterAndNoQueryCostsThreeAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	app := New()
	app.Public()
	show := app.Get("/things/{id}", func(context.Context, routeBudgetIn) (string, error) { return "", nil })
	fill := func(s *routeBudgetIn) { s.Path.ID = 9 }
	if got := testing.AllocsPerRun(1000, func() { _, _ = show.URL(fill) }); got > 3 {
		t.Fatalf("allocations per URL = %v, want at most 3 (ADR 0107)", got)
	}
}
