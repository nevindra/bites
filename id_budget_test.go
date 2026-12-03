package bites

import (
	"context"
	"testing"
	"uuid"
)

type idBudgetIn struct {
	ID uuid.UUID `path:"id"`
}

type idBudgetOut struct {
	ID   uuid.UUID `json:"id"`
	Next uuid.UUID `json:"next"`
}

type idBudgetPlainIn struct {
	ID string `path:"id"`
}

type idBudgetPlainOut struct {
	ID   string    `json:"id"`
	Next uuid.UUID `json:"next"`
}

// An ID in the path and the next one made in the handler add nothing to the two allocations of a
// typed request (ADR 0003, ADR 0109): the uuid.UUID is decoded in place from the slab, NewID
// allocates nothing, and the answer's uuid.UUID is written from the array.
func TestAUUIDInThePathAndANewIDInTheHandlerStillAllocateTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const id = "0194f5a2-7c3e-7b1d-9a4e-5c6d7e8f9a0b"
	withID := keepAlive(t, memRig(t, func(a *App) {
		a.Public().Get("/notes/{id}", func(ctx context.Context, in idBudgetIn) (idBudgetOut, error) {
			return idBudgetOut{ID: in.ID, Next: NewID(ctx)}, nil
		})
	}), []byte("GET /notes/"+id+" HTTP/1.1\r\nHost: x\r\n\r\n"), "HTTP/1.1 200 OK")
	plain := keepAlive(t, memRig(t, func(a *App) {
		a.Public().Get("/notes/{id}", func(ctx context.Context, in idBudgetPlainIn) (idBudgetPlainOut, error) {
			return idBudgetPlainOut{ID: in.ID, Next: NewID(ctx)}, nil
		})
	}), []byte("GET /notes/"+id+" HTTP/1.1\r\nHost: x\r\n\r\n"), "HTTP/1.1 200 OK")
	t.Logf("allocations per request: uuid.UUID in the path %v, a string in the path %v", withID, plain)
	if withID != 2 || withID > plain {
		t.Fatalf("allocs/request = %v with a uuid.UUID in the path (a string: %v), want exactly 2 and no more than the string", withID, plain)
	}
}

func TestNewIDAndNewULIDAllocateNothingOnARequestsContextAndOnABareOne(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	var rctx context.Context
	c := memRig(t, func(a *App) {
		a.Public().Get("/x", func(ctx context.Context, _ struct{}) (struct{}, error) { rctx = ctx; return struct{}{}, nil })
	})
	keepAlive(t, c, []byte("GET /x HTTP/1.1\r\nHost: x\r\n\r\n"), "HTTP/1.1 200")
	for name, ctx := range map[string]context.Context{"a request's": rctx, "a bare": context.Background()} {
		if got := testing.AllocsPerRun(1000, func() { NewID(ctx) }); got != 0 {
			t.Errorf("NewID on %s context allocates %v, want 0", name, got)
		}
		if got := testing.AllocsPerRun(1000, func() { NewULID(ctx) }); got != 0 {
			t.Errorf("NewULID on %s context allocates %v, want 0", name, got)
		}
	}
}

type ulidBudgetIn struct {
	ID    ULID      `path:"id"`
	After Opt[ULID] `query:"after"`
	Body  struct{ Ref ULID }
}

type ulidBudgetPlainIn struct {
	ID    string      `path:"id"`
	After Opt[string] `query:"after"`
	Body  struct{ Ref string }
}

type ulidBudgetOut struct {
	ID   ULID `json:"id"`
	Next ULID `json:"next"`
}

// A ULID decoded from the path, the query and a JSON body, and written in the answer, costs the
// two allocations of a typed request, as the same fields read as strings do (ADR 0003, ADR 0109).
func TestAULIDInThePathTheQueryAndTheBodyAndAnotherInTheAnswerStillAllocateTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const id = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	body := `{"ref":"` + id + `"}`
	withULID := keepAlive(t, memRig(t, func(a *App) {
		a.Public().Post("/docs/{id}", func(ctx context.Context, in ulidBudgetIn) (ulidBudgetOut, error) {
			return ulidBudgetOut{ID: in.ID, Next: NewULID(ctx)}, nil
		})
	}), post("/docs/"+id+"?after="+id, body), "HTTP/1.1 200 OK")
	plain := keepAlive(t, memRig(t, func(a *App) {
		a.Public().Post("/docs/{id}", func(ctx context.Context, in ulidBudgetPlainIn) (ulidBudgetOut, error) {
			return ulidBudgetOut{Next: NewULID(ctx)}, nil
		})
	}), post("/docs/"+id+"?after="+id, body), "HTTP/1.1 200 OK")
	t.Logf("allocations per request: ULID in path, query and body %v, strings %v", withULID, plain)
	if withULID != 2 || withULID > plain {
		t.Fatalf("allocs/request = %v with a ULID in the path, the query and the body (strings: %v), want exactly 2 and no more", withULID, plain)
	}
}
