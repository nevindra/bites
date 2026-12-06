package bites

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"testing"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
)

// The allocation axis of ADR 0003 for the validators of ADR 0089: an OK with an ETag, its 304, an
// answer whose tag is made from the body, and a write that checks If-Match each cost what a typed
// route costs, and a route that uses none of them is the row it was.

type etagBudgetDoc struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type etagBudgetPut struct {
	ID      int64   `path:"id"`
	IfMatch IfMatch `header:"If-Match"`
	Body    struct{ Title string }
}

func TestAnOKWithAnETagItsMatching304ATagMadeFromTheBodyAndACreatedWithAnETagAllocateOnce(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	c := memRig(t, func(a *App) {
		a.Public().Get("/docs/{id}", func(_ context.Context, in GetPlain) (OK[etagBudgetDoc], error) {
			return OK[etagBudgetDoc]{Body: etagBudgetDoc{ID: in.ID, Title: "Ada"}, ETag: ETagOf("v1")}, nil
		})
		a.Public().Get("/hashed/{id}", func(_ context.Context, in GetPlain) (OK[etagBudgetDoc], error) {
			return OK[etagBudgetDoc]{Body: etagBudgetDoc{ID: in.ID, Title: "Ada"}, ETag: ETagOfBody()}, nil
		})
		a.Public().Post("/docs/{id}", func(_ context.Context, in GetPlain) (Created[etagBudgetDoc], error) {
			return Created[etagBudgetDoc]{Body: etagBudgetDoc{ID: in.ID, Title: "Ada"}, Location: "/docs/42", ETag: ETagOf("v1")}, nil
		})
	})
	for _, row := range []struct{ name, req, status string }{
		{"an OK with the ETag of a version", "GET /docs/42 HTTP/1.1\r\nHost: x\r\n\r\n", "HTTP/1.1 200 OK"},
		{"its 304", "GET /docs/42 HTTP/1.1\r\nHost: x\r\nIf-None-Match: \"v1\"\r\n\r\n", "HTTP/1.1 304 Not Modified"},
		{"an OK whose ETag is made from the body", "GET /hashed/42 HTTP/1.1\r\nHost: x\r\n\r\n", "HTTP/1.1 200 OK"},
		{"a Created with a Location and an ETag", "POST /docs/42 HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\n\r\n", "HTTP/1.1 201 Created"},
	} {
		got := keepAlive(t, c, []byte(row.req), row.status)
		t.Logf("allocations per request, %s: %v", row.name, got)
		if got != 1 {
			t.Errorf("%s: allocs/request = %v, want exactly 1 (ADR 0003: the context; the Input holds no text, so no slab)", row.name, got)
		}
	}
}

func TestAPutThatChecksIfMatchAndAnswersAnOKWithAnETagAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	c := memRig(t, func(a *App) {
		a.Public().Put("/docs/{id}", func(_ context.Context, in etagBudgetPut) (OK[etagBudgetDoc], error) {
			if err := in.IfMatch.Check("v1"); err != nil {
				return OK[etagBudgetDoc]{}, err
			}
			return OK[etagBudgetDoc]{Body: etagBudgetDoc{ID: in.ID, Title: in.Body.Title}, ETag: ETagOf("v2")}, nil
		})
	})
	body := `{"title":"Ada"}`
	put := fmt.Sprintf("PUT /docs/42 HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nIf-Match: \"v1\"\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	got := keepAlive(t, c, []byte(put), "HTTP/1.1 200 OK")
	t.Logf("allocations per request, a PUT that checks If-Match and answers an OK with an ETag: %v", got)
	if got != 2 {
		t.Fatalf("allocs/request = %v, want exactly 2", got)
	}
}

type etagBenchList struct {
	Items []etagBudgetDoc `json:"items"`
}

// BenchmarkETagAnswers is the time axis of ADR 0089, not a guard: the same list answered plain,
// as an OK with the ETag of a version, as an OK whose ETag is made from the body, and as the 304
// of the version, over the in-memory connection, for a body of about 0.8 KB (20 items) and about
// 8 KB (200 items).
func BenchmarkETagAnswers(b *testing.B) {
	for _, n := range []int{20, 200} {
		items := make([]etagBudgetDoc, n)
		for i := range items {
			items[i] = etagBudgetDoc{ID: int64(i), Title: "title number " + strconv.Itoa(i*7919)}
		}
		app := New(Options{Clock: clock.NewFake(time.Now()), Logger: quiet()})

		app.Public().Get("/plain", func(context.Context, struct{}) (etagBenchList, error) { return etagBenchList{items}, nil })
		app.Public().Get("/version", func(context.Context, struct{}) (OK[etagBenchList], error) {
			return OK[etagBenchList]{Body: etagBenchList{items}, ETag: ETagOf("v1")}, nil
		})
		app.Public().Get("/body", func(context.Context, struct{}) (OK[etagBenchList], error) {
			return OK[etagBenchList]{Body: etagBenchList{items}, ETag: ETagOfBody()}, nil
		})
		ln := memconn.Listen(app.clk)
		go app.Serve(context.Background(), ln)
		c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
		if err != nil {
			b.Fatal(err)
		}
		for _, row := range []struct{ name, req string }{
			{"plain", "GET /plain HTTP/1.1\r\nHost: x\r\n\r\n"},
			{"version", "GET /version HTTP/1.1\r\nHost: x\r\n\r\n"},
			{"body", "GET /body HTTP/1.1\r\nHost: x\r\n\r\n"},
			{"version304", "GET /version HTTP/1.1\r\nHost: x\r\nIf-None-Match: \"v1\"\r\n\r\n"},
		} {
			b.Run(fmt.Sprintf("%s/%d", row.name, n), func(b *testing.B) {
				buf := make([]byte, 64<<10)
				c.Write([]byte(row.req))
				want, _ := c.Read(buf)
				for want < 1 {
					want, _ = c.Read(buf)
				}
				// The first read may be a part of the answer: read what is left of it.
				do := func() {
					c.Write([]byte(row.req))
					io.ReadFull(c, buf[:want])
				}
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					do()
				}
			})
		}
		c.Close()
		app.close()
	}
}
