package bites

import (
	"context"
	"testing"
)

type routeBudgetIn struct {
	ID int64 `path:"id"`
}

func TestBuildingTheURLOfARouteWithOnePathParameterAndNoQueryCostsThreeAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	app := New()

	show := app.Public().Get("/things/{id}", func(context.Context, routeBudgetIn) (string, error) { return "", nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in routeBudgetIn
	in.ID = 9
	if got := testing.AllocsPerRun(1000, func() { _ = show.URL(in) }); got > 3 {
		t.Fatalf("allocations per URL = %v, want at most 3 (ADR 0107)", got)
	}
}
