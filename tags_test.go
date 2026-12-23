package bites_test

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The tags bites lets through (ADR 0021); the ones it refuses are rows of the refusal table.

type tagWithRules struct {
	Body struct {
		Name string `json:"name" validate:"min=3"`
	}
}

func TestAValidateTagIsReadByBitesAndItsRuleIsA400NamingTheField(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/u", echo[tagWithRules]) })
	wantProblem(t, srv.Do(jsonReq("POST", "/u", `{"name":"ab"}`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body.name: must be at least 3 characters","errors":[{"location":"body.name","message":"must be at least 3 characters","rule":"length","min":3}]}`)
	if r := srv.Do(jsonReq("POST", "/u", `{"name":"abc"}`)); r.Status != 200 {
		t.Fatalf("status %d, want 200: %s", r.Status, r.Body)
	}
}

type tagOtherReaders struct {
	Body struct {
		Name  string `json:"name" db:"name" gorm:"column:name" yaml:"name" example:"Ada"`
		Owner tagSelfDecoding
	}
}

// tagSelfDecoding decodes itself, so its fields and their tags are its own.
type tagSelfDecoding struct {
	ID string `validate:"uuid"`
}

func (s *tagSelfDecoding) UnmarshalJSON(b []byte) error { s.ID = string(b); return nil }

func TestTagsAnotherReaderUsesAndTheFieldsOfATypeThatDecodesItselfAreLetThroughOnAJSONBody(t *testing.T) {
	schema := func(o *bites.Options) {
		o.Types = []bites.TypeInfo{bites.JSONSchemaOf[tagSelfDecoding](bites.JSONSchema{Type: "string"})}
	}
	srv := startWith(t, func(app *bites.App) { app.Public().Post("/o", echo[tagOtherReaders]) }, schema)
	if r := srv.WithoutContractCheck().Do(jsonReq("POST", "/o", `{"name":"Ada","owner":"x"}`)); r.Status != 200 {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
}

// A domain's own methods whose names are one edit from a rule's but whose shape is not the rule's.
type (
	cartLines []string
	money     int64
)

func (cartLines) Item(i int) string                { return "" }
func (money) Value() (driver.Value, error)         { return nil, nil }
func (m money) Ranges(of []int64) [][2]int64       { return nil }
func (cartLines) Accepts(kind string) (bool, bool) { return true, true }

type domainNamesIn struct {
	Price bites.Opt[money] `query:"price"`
	Body  struct{ Lines cartLines }
}

func TestAMethodOneEditFromARuleButOfAnotherShapeIsTheDomainsOwnAndIsAccepted(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/cart", func(_ context.Context, in domainNamesIn) (struct{ N int }, error) {
			return struct{ N int }{len(in.Body.Lines)}, nil
		})
	})
	if r := srv.Do(bitetest.Request{Method: "POST", Target: "/cart?price=3", JSON: map[string]any{"lines": []string{"a", "b"}}}); r.Status != 200 || r.Text() != `{"n":2}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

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

type (
	wireAddress struct {
		City    string
		ZipCode bites.Opt[string]
	}
	wireLine struct {
		SKUCode  string
		Quantity int
	}
	wireNode struct {
		NodeID   string
		Children []wireNode
	}
	wireOrder struct {
		OrgUnitID string            `path:"orgUnitId"`
		PageSize  bites.Opt[int]    `query:"pageSize"`
		RequestID bites.Opt[string] `header:"Request-Id"`
		Body      struct {
			ShipTo wireAddress
			Lines  []wireLine
			Tree   wireNode
		}
	}
	wireOrderOut struct{ OrderID string }
)

func wireApp(t *testing.T, pattern string, opts ...func(*bites.Options)) *bites.App {
	t.Helper()
	var o bites.Options
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)

	app.Public().Post(pattern, func(context.Context, wireOrder) (bites.Created[wireOrderOut], error) {
		return bites.Created[wireOrderOut]{}, nil
	})
	return app
}

func wireTable(t *testing.T, app *bites.App) string {
	t.Helper()
	var b bytes.Buffer
	if err := app.WriteWireTable(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestTheWireTableShowsTheNamesTheTagsGiveAndTheNamesACustomPolicyProducedForTheBody(t *testing.T) {
	got := wireTable(t, wireApp(t, "/units/{orgUnitId}/orders", func(o *bites.Options) { o.Naming = bites.CamelCase }))
	for _, want := range []string{
		"POST /units/{orgUnitId}/orders",
		"path          wireOrder.OrgUnitID",
		"orgUnitId",
		"pageSize",
		"Request-Id",
		"body          wireOrder.Body.ShipTo.ZipCode",
		"shipTo.zipCode",
		"lines[].skuCode",
		"wireOrder.Body.Tree.Children[]",
		"(recursive: wireNode)",
		"wireOrder.Body.Lines[].SKUCode",
		"lines[].skuCode",
		"response 201",
		"orderId",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}

func TestTheWireTableFollowsThePolicyTheAppWasBuiltWith(t *testing.T) {
	got := wireTable(t, wireApp(t, "/units/{orgUnitId}/orders"))
	if !strings.Contains(got, "ship_to.zip_code") || strings.Contains(got, "shipTo") {
		t.Errorf("the default policy is not snake_case in\n%s", got)
	}
}

func TestARecursiveTypeIsListedOnceInTheWireTableAndThenNamed(t *testing.T) {
	got := wireTable(t, wireApp(t, "/units/{orgUnitId}/orders"))
	if !strings.Contains(got, "(recursive: wireNode)") {
		t.Errorf("a recursive type is not named in\n%s", got)
	}
}

func TestTheWireTableListsARouteTheDocumentLeavesOut(t *testing.T) {
	app := bites.New()

	app.Public().Get("/hidden/{id}", func(context.Context, struct {
		ID string `path:"id"`
	}) (wireOrderOut, error) {
		return wireOrderOut{}, nil
	}, bites.Undocumented())
	if got := wireTable(t, app); !strings.Contains(got, "GET /hidden/{id}") || !strings.Contains(got, "order_id") {
		t.Errorf("an undocumented route is missing in\n%s", got)
	}
}

func TestTheWireTableSaysAnOptBodyMayBeAbsentAndListsItsFields(t *testing.T) {
	app := bites.New()

	app.Public().Post("/r/{id}", func(context.Context, struct {
		ID   int64 `path:"id"`
		Body bites.Opt[struct{ Name string }]
	}) (bites.NoContent, error) {
		return bites.NoContent{}, nil
	})
	got := wireTable(t, app)
	if !strings.Contains(got, "(may be absent)") || !strings.Contains(got, ".Body.Name") {
		t.Fatalf("%s", got)
	}
}

// An App's limits are its own, though the plans of an Input are kept for the process. inBothOrders
// builds two Apps over one Input, a then b and then b then a, and checks each; each order has an
// Input type of its own (Forward, Backward), since what one order leaves in a cache would be there
// for the other. It is here for the next cache too.
type appOf struct {
	opts  bites.Options
	route []bites.RouteOption
	check func(t *testing.T, app *bites.App)
}

func inBothOrders[Forward, Backward any](t *testing.T, a, b appOf) {
	t.Helper()
	t.Run("a first", func(t *testing.T) { buildAndCheck[Forward](t, a); buildAndCheck[Forward](t, b) })
	t.Run("b first", func(t *testing.T) { buildAndCheck[Backward](t, b); buildAndCheck[Backward](t, a) })
}

func buildAndCheck[In any](t *testing.T, a appOf) {
	t.Helper()
	app := bites.New(a.opts)
	app.Public().Post("/x", func(context.Context, In) (bites.NoContent, error) { return bites.NoContent{}, nil }, a.route...)
	a.check(t, app)
}

type forward struct{}
type backward struct{}

type mapLimitIn[Order any] struct {
	M bites.Opt[map[string]string] `query:"m"`
}

type bigFileIn[Order any] struct {
	Form struct {
		F bites.FormFile `form:"f" validate:"maxsize=20MiB"`
	}
}

func TestTwoAppsWithDifferentMaxFieldsAndTheSameInputEachKeepTheirOwnLimit(t *testing.T) {
	target := "/x?"
	for i := range 8 {
		target += fmt.Sprintf("m[%d]=a&", i)
	}
	limited := func(n, want int) appOf {
		return appOf{opts: bites.Options{Limits: bites.Limits{MaxFields: n}}, check: func(t *testing.T, app *bites.App) {
			r := bitetest.New(t, app).Post(target, nil)
			r.Expect(want)
			if want == 400 && !strings.Contains(r.Text(), "must have at most 5 members") {
				t.Errorf("%s", r.Text())
			}
		}}
	}
	inBothOrders[mapLimitIn[forward], mapLimitIn[backward]](t, limited(5, 400), limited(100, 204))
}

func TestAMaxsizeAboveMaxBodyIsRefusedWhicheverAppRegisteredTheInputFirst(t *testing.T) {
	bounded := func(maxBody int64, refused bool) appOf {
		return appOf{route: []bites.RouteOption{bites.MaxBody(maxBody)}, check: func(t *testing.T, app *bites.App) {
			err := app.Check()
			switch {
			case refused && (err == nil || !strings.Contains(err.Error(), "maxsize is 20971520 bytes, above the route's MaxBody(10485760)")):
				t.Errorf("MaxBody %d: %v", maxBody, err)
			case !refused && err != nil:
				t.Errorf("MaxBody %d: %v", maxBody, err)
			}
		}}
	}
	inBothOrders[bigFileIn[forward], bigFileIn[backward]](t, bounded(10<<20, true), bounded(100<<20, false))
}

type selfDecoding struct{ N int }

func (s *selfDecoding) UnmarshalJSON(b []byte) error {
	s.N = len(b)
	return nil
}

func (s selfDecoding) Validate() error { return nil }

func TestABodyTypeWithUnmarshalJSONAndValidateRegisters(t *testing.T) {
	app := bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[selfDecoding](bites.JSONSchema{Type: "object"})}})
	app.Public().Post("/body", func(context.Context, struct{ Body selfDecoding }) (bites.NoContent, error) {
		return bites.NoContent{}, nil
	})
	app.Public().Post("/nested", func(context.Context, struct{ Body []selfDecoding }) (bites.NoContent, error) {
		return bites.NoContent{}, nil
	})
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
}

type twoFormMistakes struct {
	Form struct {
		A string `form:"a" validate:"mx=3"`
		B *int   `form:"b"`
	}
}

func TestCheckListsEveryMistakeOfTheMembersOfAForm(t *testing.T) {
	app := bites.New(bites.Options{})
	app.Public().Post("/x", func(context.Context, twoFormMistakes) (bites.NoContent, error) { return bites.NoContent{}, nil })
	var errs bites.RegistrationErrors
	if err := app.Check(); !errors.As(err, &errs) || len(errs) != 2 {
		t.Fatalf("%v", err)
	}
}

// mistakesOf is the message of each mistake Check finds in the app reg makes, without the route's
// line.
func mistakesOf(t *testing.T, reg func(a *bites.App)) []string {
	t.Helper()
	err := sameRulesApp(reg)
	var all bites.RegistrationErrors
	if !errors.As(err, &all) {
		var one *bites.RegistrationError
		if !errors.As(err, &one) {
			t.Fatalf("Check returned %v", err)
		}
		all = bites.RegistrationErrors{one}
	}
	out := make([]string, len(all))
	for i, e := range all {
		out[i], _, _ = strings.Cut(e.Error(), "\n\tregistered at ")
	}
	return out
}

// wantMistakes fails t unless got has as many messages as want and one holding each of them.
func wantMistakes(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d mistakes, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(m string) bool { return strings.Contains(m, w) }) {
			t.Errorf("no mistake holds %q:\n%s", w, strings.Join(got, "\n"))
		}
	}
}

type everyBody struct {
	Body struct {
		Name *string
		Kind string `enum:"a,b"`
		Age  int    `validate:"gte=1"`
	}
}

func TestEveryMistakeOfTheMembersOfABodyIsListedByOneCheck(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) { a.Public().Post("/b", ok[everyBody]) })
	wantMistakes(t, got,
		"everyBody.Body.Kind has a enum tag",
		"everyBody.Body.Name: a pointer cannot say",
		`everyBody.Body.Age: validate:"gte=1"`)
}

type (
	deepLeaf struct {
		A int `validate:"gte=1"`
		B chan int
	}
	deepNode struct {
		Kids []deepNode
		C    string `validate:"mx=1"`
	}
	deepBody struct {
		Body struct {
			List  []deepLeaf
			Table map[string]deepLeaf
			Again deepLeaf
			Tree  deepNode
			Named struct {
				D string `validate:"lte=1"`
			}
			Bad []int `validate:"gte=1"`
		}
	}
)

func TestEveryMistakeInsideABodyIsListedOnceAtAnyDepth(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) { a.Public().Post("/d", ok[deepBody]) })
	wantMistakes(t, got,
		`deepLeaf.A: validate:"gte=1"`,
		"a field of kind chan cannot be decoded",
		`deepNode.C: validate:"mx=1"`,
		`D: validate:"lte=1"`,
		`Body.Bad: validate:"gte=1"`)
}

type echoedItem struct {
	A int `validate:"gte=1"`
	B *string
}

type echoedBody struct{ Body echoedItem }

func TestAMistakeOfATypeThatIsTheBodyAndTheAnswerIsListedOnce(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) {
		a.Public().Post("/e", func(context.Context, echoedBody) (echoedItem, error) { return echoedItem{}, nil })
	})
	wantMistakes(t, got, `A: validate:"gte=1"`, "B: a pointer cannot say")
}

type answerItem struct {
	A int `validate:"gte=1"`
	B chan int
	C func()
}

func TestEveryMistakeOfTheMembersOfAnAnswerIsListedByOneCheck(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) {
		a.Public().Get("/o", func(context.Context, struct{}) (answerItem, error) { return answerItem{}, nil })
	})
	wantMistakes(t, got,
		`the output type cannot be written as JSON: answerItem.A: validate:"gte=1"`,
		"answerItem.B: a field of kind chan",
		"answerItem.C: a field of kind func")
}

type everyInputAndAnswer struct {
	Query string `query:"q" validate:"gte=1"`
	Body  struct {
		A int `validate:"gte=1"`
	}
}

func TestTheMistakesOfTheInputAndOfTheAnswerAreListedByOneCheck(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) {
		a.Public().Post("/io", func(context.Context, everyInputAndAnswer) (answerItem, error) { return answerItem{}, nil })
	})
	wantMistakes(t, got, "everyInputAndAnswer.Query", "everyInputAndAnswer.Body.A", "answerItem.A", "answerItem.B", "answerItem.C")
}

type everyForm struct {
	Form struct {
		A string `validate:"gte=1"`
		B int    `validate:"mx=1"`
		C *int
	}
}

type everyMultipart struct {
	Form struct {
		File bites.FormFile `validate:"maxsize=1MB"`
		A    string         `validate:"gte=1"`
		B    int            `validate:"mx=1"`
	}
}

func TestEveryMistakeOfTheMembersOfAFormIsListedByOneCheck(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) { a.Public().Post("/f", ok[everyForm]) })
	wantMistakes(t, got, "everyForm.Form.A", "everyForm.Form.B", "everyForm.Form.C")
	got = mistakesOf(t, func(a *bites.App) { a.Public().Post("/m", ok[everyMultipart]) })
	wantMistakes(t, got, "everyMultipart.Form.File", "everyMultipart.Form.A", "everyMultipart.Form.B")
}

type everyXMLInner struct {
	A int  `xml:"a" validate:"gte=1"`
	B *int `xml:"b"`
}

type everyXMLBody struct {
	XMLName xml.Name      `xml:"doc"`
	One     everyXMLInner `xml:"one"`
	Two     everyXMLInner `xml:"two"`
	C       string        `json:"c"`
}

func TestEveryMistakeInsideAnXMLBodyIsListedOnce(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) {
		a.Public().Post("/x", func(context.Context, struct{ Body everyXMLBody }) (struct{}, error) { return struct{}{}, nil })
	})
	wantMistakes(t, got, "One.A", "One.B", "Body.C")
}

type (
	ruledInner  struct{ N int }
	validatorsA struct{ N int }
	validatorsB struct{ N int }
	twoNested   struct {
		Body struct {
			A validatorsA
			B validatorsB
			C int `validate:"gte=1"`
		}
	}
)

func (validatorsA) Validate() error { return nil }
func (validatorsB) Validate() error { return nil }

func TestEveryValidateNestedInABodyIsListedWithTheMistakesOfItsMembers(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) { a.Public().Post("/v", ok[twoNested]) })
	wantMistakes(t, got, "twoNested.Body.A: validatorsA has a Validate", "twoNested.Body.B: validatorsB has a Validate", `Body.C: validate:"gte=1"`)
}

type (
	socketIn struct {
		A int `validate:"gte=1"`
		B chan int
	}
	socketOut struct {
		C chan int
		D func()
	}
)

func TestEveryMistakeOfASocketsMessagesIsListedByOneCheck(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) {
		a.Public().WebSocket("/w", func(context.Context, struct{}, *bites.Socket[socketOut]) (bites.Inbox[socketIn], error) {
			return bites.Inbox[socketIn]{}, nil
		})
	})
	wantMistakes(t, got, "socketOut.C", "socketOut.D", "socketIn.A", "socketIn.B")
}

type (
	brokenJoin struct {
		Room int `validate:"gte=1"`
	}
	brokenSay   struct{ Text *string }
	brokenFrame struct {
		Join  bites.Opt[brokenJoin]
		Say   bites.Opt[brokenSay]
		Leave int
	}
	brokenUnionBody struct {
		Body struct {
			Frame brokenFrame
		}
	}
	followsFromATag struct {
		Body struct {
			Page int `default:"1"`
			ID   int `query:"id" default:"1"`
		}
	}
)

func (brokenFrame) Discriminator() string { return "type" }

func TestEveryMistakeOfTheVariantsOfAUnionIsListedByOneCheck(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) { a.Public().Post("/u", ok[brokenUnionBody]) })
	wantMistakes(t, got, "brokenFrame.Leave: a field of the union", `brokenJoin.Room: validate:"gte=1"`, "Text: a pointer cannot say")
}

func TestAMemberRefusedForItsTagInTheBodyIsNotRefusedASecondTimeByTheCodec(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) { a.Public().Post("/t", ok[followsFromATag]) })
	wantMistakes(t, got, "followsFromATag.Body.Page has a default tag", "followsFromATag.Body.ID has a query tag")
}

// The shapes a type moved from Huma has: its tags on a Body, on an answer, on what a socket carries
// and on an error's members, and its output struct of headers beside a Body.
type (
	movedLine struct {
		Qty int `json:"qty" minimum:"1" maximum:"9" doc:"How many."`
	}
	movedBody struct {
		Body struct {
			_     struct{}    `json:"-" additionalProperties:"true"`
			ID    string      `json:"id" readOnly:"true"`
			Lines []movedLine `json:"lines"`
		}
	}
	movedAnswer struct {
		State string                 `json:"state" enum:"open,closed" doc:"Where it stands."`
		Name  string                 `json:"name" maxLength:"40"`
		Note  bites.Null[string]     `json:"note" nullable:"true"`
		Raw   bites.RawJSON[movedIn] `json:"raw"`
		Gone  string                 `json:"-" doc:"Never written."`
		At    movedStamp             `json:"at"`
	}
	movedIn struct {
		Kind string `json:"kind" format:"email"`
	}
	movedOutput struct {
		ETag string `header:"ETag"`
		Body movedLine
	}
	movedFrame struct {
		Room string `json:"room" query:"room"`
		Text string `json:"text" minLength:"1"`
	}
	movedDetail struct {
		Left int `json:"left" deprecated:"true"`
	}
	movedXMLAnswer struct {
		XMLName xml.Name `xml:"Order"`
		Qty     int      `xml:"Qty" doc:"How many."`
	}
	// movedStamp writes itself, so its fields and their tags are its own.
	movedStamp struct {
		Unix int64 `doc:"Seconds."`
	}
	echoedInput struct {
		Page  int    `query:"page"`
		Agent string `header:"User-Agent"`
	}
)

func (s movedStamp) MarshalText() ([]byte, error) { return []byte("now"), nil }

func answers[T any](context.Context, struct{}) (T, error) { var v T; return v, nil }

func TestEveryTagAnotherFrameworkReadsInABodyIsRefusedByOneCheck(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) { a.Public().Post("/t", ok[movedBody]) })
	wantMistakes(t, got,
		"movedBody.Body._ has a additionalProperties tag",
		`movedBody.Body.ID has a readOnly tag, which bites does not read: a Body member only the server sends is validate:"readonly"`,
		`movedBody.Body.Lines.Qty has minimum and maximum tags, which bites does not read: a bound is validate:"min=1,max=100"`,
		"movedBody.Body.Lines.Qty has a doc tag, which bites does not read: a field's description is its doc comment, read by bites-doc")
}

func TestATagAnotherFrameworkReadsIsRefusedOnAnAnswerWhereItWouldBeLeftOutOfTheDocument(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) { a.Public().Get("/t", answers[bites.OK[[]movedAnswer]]) })
	wantMistakes(t, got,
		`State has a enum tag, which bites does not read: the values a field may hold are validate:"oneof=draft published"`,
		"State has a doc tag",
		"Name has a maxLength tag, which bites does not read: an answer's bounds are not checked, and the API document does not state them",
		"Note has a nullable tag",
		"Raw.Kind has a format tag")
}

func TestWhatASocketAnEventAnXMLAnswerAndAnErrorCarryRefuseTheTagsOfAnotherFramework(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) {
		a.Public().WebSocket("/ws", func(context.Context, struct{}, *bites.Socket[movedLine]) (bites.Inbox[movedFrame], error) {
			return bites.Inbox[movedFrame]{}, nil
		})
	})
	wantMistakes(t, got, "movedLine.Qty has minimum and maximum tags", "movedLine.Qty has a doc tag",
		"movedFrame.Room has a query tag, but a member of a message takes its name from json",
		`movedFrame.Text has a minLength tag, which bites does not read: a length is validate:"min=1,max=200"`)
	got = mistakesOf(t, func(a *bites.App) { a.Public().Get("/events", answers[bites.Events[movedDetail]]) })
	wantMistakes(t, got, "movedDetail.Left has a deprecated tag")
	got = mistakesOf(t, func(a *bites.App) { a.Public().Get("/xml", answers[movedXMLAnswer]) })
	wantMistakes(t, got, "movedXMLAnswer.Qty has a doc tag")
	got = mistakesOf(t, func(a *bites.App) {
		a.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		a.Public().Get("/err", answers[string], bites.ErrorStatus[movedDetail](409))
	})
	wantMistakes(t, got, "ErrorStatus[movedDetail](409): movedDetail.Left has a deprecated tag")
}

func TestAnOutputStructWithAHeaderFieldBesideItsBodyIsRefusedSinceBothWouldBeJSONMembers(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) { a.Public().Get("/t", answers[*movedOutput]) })
	wantMistakes(t, got, `movedOutput.ETag has header:"ETag" beside a Body, but an answer is written whole as JSON`,
		"movedOutput.Body.Qty has", "movedOutput.Body.Qty has a doc tag")
}

func TestAnInputAnsweredAsItCameKeepsItsSourceTags(t *testing.T) {
	c := start(t, func(app *bites.App) { app.Public().Get("/echo", echo[echoedInput]) })
	r := c.Do(bitetest.Request{Method: "GET", Target: "/echo?page=2", Header: bites.Header{"User-Agent": {"x"}}})
	if r.Status != 200 || r.Text() != `{"page":2,"agent":"x"}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

// The rows of the refusal table for a tag another framework reads, where bites reads no such tag.
type (
	tagReadOnly struct {
		Body struct {
			ID string `json:"id" readOnly:"true"`
		}
	}
	tagDoc struct {
		Body struct {
			ID string `json:"id" doc:"The id."`
		}
	}
	tagEnumAnswer struct {
		State string `json:"state" enum:"open,closed"`
	}
	tagLengthAnswer struct {
		Name string `json:"name" maxLength:"40"`
	}
	tagNearAnswer struct {
		State string `json:"state" validat:"oneof=open closed"`
	}
	tagHeaderAnswer struct {
		ETag string `header:"ETag"`
		Body struct{ Name string }
	}
	tagQueryMessage struct {
		Room string `query:"room"`
	}
)

type (
	droppedRow struct {
		Note  *string           `json:",omitempty"`
		Count bites.Opt[int]    `json:",omitempty"`
		Tags  *[]string         `json:",omitempty"`
		Kind  string            `json:",omitempty"`
		Seen  []string          `json:",omitempty"`
		Meta  map[string]string `json:",omitempty"`
	}
	droppedList struct{ Rows []droppedRow }
	keptRow     struct {
		Note  *string `json:",omitzero"`
		Gone  *string `json:",omitzero"`
		Count bites.Opt[string]
		Due   bites.Null[string]
		Kind  string `json:",omitempty"`
	}
	readRow struct {
		Body struct {
			Nick bites.Opt[string] `json:",omitempty"`
		}
	}
	verbatimRow struct {
		Detail bites.RawJSON[droppedRow] `json:"detail"`
	}
)

func TestEveryOmitEmptyOfAnAnswerIsListedByOneCheck(t *testing.T) {
	got := mistakesOf(t, func(a *bites.App) { a.Public().Get("/a", outOf[droppedList]) })
	wantMistakes(t, got,
		"droppedList.Rows.Note is tagged ,omitempty",
		"droppedList.Rows.Count is tagged ,omitempty",
		"droppedList.Rows.Tags is tagged ,omitempty")
}

func TestOmitEmptyIsLetThroughWhereTheServerWritesNoMemberByIt(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Post("/read", ok[readRow])
	app.Public().Get("/raw", outOf[verbatimRow])
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestAnAnswerTaggedAsTheOmitEmptyRefusalSaysKeepsItsEmptyValues(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Get("/x", func(context.Context, struct{}) (keptRow, error) {
		empty := ""
		return keptRow{Note: &empty, Count: bites.Some(""), Due: bites.NonNull("")}, nil
	})
	got := bitetest.New(t, app).Get("/x").Expect(200).Body
	if want := `{"note":"","count":"","due":""}`; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
