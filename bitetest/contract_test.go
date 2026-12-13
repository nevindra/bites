package bitetest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// errorTB records the failures the contract check reports instead of failing the test.
type errorTB struct {
	testing.TB
	msgs []string
}

func (e *errorTB) Helper() {}
func (e *errorTB) Errorf(format string, args ...any) {
	e.msgs = append(e.msgs, fmt.Sprintf(format, args...))
}

type ticket struct {
	State string `json:"state" validate:"oneof=open closed"`
	Email string `json:"email" validate:"email"`
}

type ticketIn struct {
	ID    string `path:"id"`
	State string `query:"state"`
}

func ticketApp() *bites.App {
	app := bites.New()
	app.Public().Get("/tickets/{id}", func(_ context.Context, in ticketIn) (ticket, error) {
		if in.ID == "0" {
			return ticket{}, bites.NotFound("no ticket %s", in.ID)
		}
		state := in.State
		if state == "" {
			state = "open"
		}
		return ticket{State: state, Email: "ada@example.com"}, nil
	})
	rewrite := bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		res.SetStatus(203)
		return res, nil
	})
	app.Public().Get("/rewritten/{id}", func(context.Context, ticketIn) (ticket, error) {
		return ticket{State: "open", Email: "ada@example.com"}, nil
	}, bites.Use(rewrite))
	app.Public().Get("/ticker", func(context.Context, struct{}) (bites.Events[ticket], error) {
		return bites.Events[ticket]{Run: func(_ context.Context, s bites.EventSender[ticket]) error {
			return s.Send(ticket{State: "lost", Email: "ada@example.com"})
		}}, nil
	})
	return app
}

func failuresOf(t *testing.T, target string) []string {
	t.Helper()
	tb := &errorTB{TB: t}
	bitetest.New(t, ticketApp()).For(tb).Get(target)
	return tb.msgs
}

func TestAnAnswerTheDocumentDoesNotDescribeFailsTheTestNamingTheRouteStatusAndPath(t *testing.T) {
	for name, c := range map[string]struct {
		target string
		want   []string
	}{
		"an enum value the output does not list": {"/tickets/1?state=lost", []string{"GET /tickets/1?state=lost answered 200", "body.state", `"lost"`}},
		"a status the route does not state":      {"/rewritten/1", []string{"GET /rewritten/1 answered 203", "status:", "not 203"}},
		"an event whose data is not its type":    {"/ticker", []string{"GET /ticker answered 200", "event[0].data.state"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := failuresOf(t, c.target)
			if len(got) != 1 {
				t.Fatalf("want one failure, got %q", got)
			}
			for _, w := range c.want {
				if !strings.Contains(got[0], w) {
					t.Errorf("want %q in %s", w, got[0])
				}
			}
		})
	}
}

func TestAnAnswerTheDocumentDescribesPassesTheErrorAnswersAmongThem(t *testing.T) {
	for _, target := range []string{
		"/tickets/1",
		"/tickets/0",           // a 404 the route does not state is the document's default response
		"/tickets/1?unknown=1", // a 400 of the framework
		"/nope",                // no route, so nothing to hold it to
	} {
		if got := failuresOf(t, target); len(got) != 0 {
			t.Errorf("%s: %q", target, got)
		}
	}
}

func TestWithoutContractCheckTurnsTheCheckOffForItsClientAndTheClientsMadeFromIt(t *testing.T) {
	tb := &errorTB{TB: t}
	c := bitetest.New(t, ticketApp()).For(tb)
	off := c.WithoutContractCheck()
	off.Get("/rewritten/1").Expect(203)
	off.WithHeader("X-A", "b").Get("/rewritten/1")
	off.Fresh().Get("/rewritten/1")
	if len(tb.msgs) != 0 {
		t.Errorf("an opted-out client checked: %q", tb.msgs)
	}
	c.Get("/rewritten/1")
	if len(tb.msgs) != 1 {
		t.Errorf("the client WithoutContractCheck was called on stopped checking: %q", tb.msgs)
	}
}

func TestAnEventReadFromAStreamIsHeldToTheDocument(t *testing.T) {
	tb := &errorTB{TB: t}
	bitetest.New(t, ticketApp()).For(tb).Events("/ticker").Next()
	if len(tb.msgs) != 1 || !strings.Contains(tb.msgs[0], "event[0].data.state") {
		t.Errorf("%q", tb.msgs)
	}
}
