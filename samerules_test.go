package bites_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The fields of one named type carry one set of rules (ADR 0123). The refusal's whole message is
// a row of refusal_rules_test.go; these tests hold what is compared and what is not.

type (
	Handle string
	Count  int
)

type handleBody struct {
	Body struct {
		Handle bites.Opt[Handle] `validate:"min=3,max=12"`
	}
}

type handleQuery struct {
	Handle Handle `query:"handle" validate:"max=12,min=3" default:"ada" example:"grace"`
}

func sameRulesApp(reg func(a *bites.App)) error {
	a := bites.New(bites.Options{Clock: bitetest.NewClock()})
	reg(a)
	return a.Check()
}

func TestTheSameRulesWrittenInAnotherOrderWithADefaultAndAnOptAreOneSetOfRules(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Post("/handles", ok[handleBody])
	app.Public().Get("/handles", ok[handleQuery])
	c := bitetest.New(t, app)
	c.Get("/handles?handle=ab").Expect(400)
	c.Get("/handles").Expect(200)
}

func TestAListOfTheTypeIsComparedByTheRulesAfterDive(t *testing.T) {
	type dived struct {
		Handles []Handle `query:"h" validate:"max=5,dive,min=3,max=12"`
	}
	type counted struct {
		Body struct {
			Handles []Handle `validate:"max=5"`
		}
	}
	if err := sameRulesApp(func(a *bites.App) {
		a.Public().Post("/handles", ok[handleBody])
		a.Public().Get("/handles", ok[dived])
	}); err != nil {
		t.Fatalf("the rules after dive are the field's rules, so the app is accepted: %v", err)
	}
	err := sameRulesApp(func(a *bites.App) {
		a.Public().Post("/handles", ok[handleBody])
		a.Public().Put("/handles", ok[counted])
	})
	if err == nil || !strings.Contains(err.Error(), "counted.Body.Handles[] (body.handles[]): no rule") {
		t.Fatalf("a list whose elements have no rule is refused beside a field with one, got %v", err)
	}
}

func TestAPlainTypeAndATypeOfTheFrameworkAreNotCompared(t *testing.T) {
	type a1 struct {
		Name string `query:"name" validate:"max=10"`
		N    int    `query:"n" validate:"min=1"`
	}
	type a2 struct {
		Body struct {
			Name string
			N    int `validate:"max=3"`
		}
	}
	if err := sameRulesApp(func(a *bites.App) {
		a.Public().Get("/x", ok[a1])
		a.Public().Post("/x", ok[a2])
	}); err != nil {
		t.Fatalf("string and int are no application's type, so their fields may differ: %v", err)
	}
}

func TestAFormMemberAndASocketMessageAreComparedWithTheBody(t *testing.T) {
	type form struct {
		Form struct {
			Count Count `form:"count" validate:"min=1,max=9"`
		}
	}
	type countBody struct {
		Body struct {
			Count Count `validate:"min=1,max=10"`
		}
	}
	type msg struct {
		Count Count
	}
	err := sameRulesApp(func(a *bites.App) {
		a.Public().Post("/form", ok[form])
		a.Public().Put("/form", ok[countBody])
		a.Public().WebSocket("/ws", func(context.Context, struct{}, *bites.Socket[struct{}]) (bites.Inbox[msg], error) {
			return bites.Inbox[msg]{}, nil
		})
	})
	if err == nil {
		t.Fatal("the fields of Count disagree, but Check accepted the app")
	}
	for _, want := range []string{
		"form.Form.Count (form.count): validate:\"min=1,max=9\"",
		"countBody.Body.Count (body.count): validate:\"min=1,max=10\"",
		"WebSocket /ws: msg.Count (message.count): no rule",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal names %q, got %v", want, err)
		}
	}
}
