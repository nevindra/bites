package bites_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// ---- Validate (ADR 0021) ----

type Booking struct {
	Body struct {
		Start time.Time
		End   time.Time
		Name  string
	}
}

func (in *Booking) Validate() error {
	var errs []error
	if !in.Body.End.After(in.Body.Start) {
		errs = append(errs, bites.InvalidAt("body.end", "must be after body.start"))
	}
	if in.Body.Name == "root" {
		errs = append(errs, bites.InvalidAt("body.name", "is reserved"))
	}
	return errors.Join(errs...)
}

func TestValidateRunsAfterDecodingAndItsErrorsAreTheSame400WithWireNames(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[Booking]) })
	r := srv.Do(jsonReq("POST", "/b", `{"start":"2026-01-02T00:00:00Z","end":"2026-01-01T00:00:00Z","name":"root"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.end: must be after body.start (and 1 more)","errors":[`+
		`{"location":"body.end","message":"must be after body.start"},`+
		`{"location":"body.name","message":"is reserved"}]}`)
	r = srv.Do(jsonReq("POST", "/b", `{"start":"2026-01-01T00:00:00Z","end":"2026-01-02T00:00:00Z","name":"ada"}`))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestValidateDoesNotRunWhenDecodingFailedSoItNeverSeesAHalfFilledInput(t *testing.T) {
	ran := false
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/b", func(_ context.Context, in spyValidated) (struct{}, error) { return struct{}{}, nil })
	})
	spyRan = &ran
	r := srv.Do(jsonReq("POST", "/b", `{"n":"x"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.n: expected an integer","errors":[{"location":"body.n","message":"expected an integer","rule":"type"}]}`)
	if ran {
		t.Fatal("Validate ran on an Input whose decoding failed")
	}
	if r := srv.Do(jsonReq("POST", "/b", `{"n":1}`)); r.Status != 200 || !ran {
		t.Fatalf("%d, ran=%v", r.Status, ran)
	}
}

var spyRan *bool

type spyValidated struct{ Body struct{ N int } }

func (*spyValidated) Validate() error { *spyRan = true; return nil }

type CheckQuery struct {
	From int `query:"from"`
	To   int `query:"to"`
}

func (in *CheckQuery) Validate() error {
	if in.To < in.From {
		return bites.InvalidAt("query.to", "must not be before query.from")
	}
	return nil
}

func TestValidateReportsALocationInAnySectionAndAWrappedFieldErrorIsFoundToo(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/q", echo[CheckQuery]) })
	wantProblem(t, srv.Do(req("GET", "/q?from=5&to=1")), 400,
		`{"title":"Bad Request","status":400,"detail":"query.to: must not be before query.from","errors":[{"location":"query.to","message":"must not be before query.from"}]}`)
	srv = start(t, func(app *bites.App) {
		app.Public().Get("/w", func(_ context.Context, in wrapsInvalid) (struct{}, error) { return struct{}{}, nil })
	})
	wantProblem(t, srv.Do(req("GET", "/w")), 400,
		`{"title":"Bad Request","status":400,"detail":"query.x: bad","errors":[{"location":"query.x","message":"bad"}]}`)
}

type wrapsInvalid struct {
	X bites.Opt[int] `query:"x"`
}

func (*wrapsInvalid) Validate() error {
	return fmt.Errorf("checking: %w", bites.InvalidAt("query.x", "bad"))
}

type manyErrors struct{}

func (*manyErrors) Validate() error {
	var errs []error
	for i := range 30 {
		errs = append(errs, bites.InvalidAt(fmt.Sprintf("body.items[%d]", i), "no"))
	}
	return errors.Join(errs...)
}

func TestValidateErrorsStopAtTwentyLikeDecodingErrorsDo(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/m", func(_ context.Context, in manyErrors) (struct{}, error) { return struct{}{}, nil })
	})
	r := srv.Do(req("GET", "/m"))
	if r.Status != 400 || strings.Count(r.Text(), `"location"`) != 20 || !strings.Contains(r.Text(), `"truncated":true`) {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

type validateStatus struct{}

func (*validateStatus) Validate() error { return bites.Conflict("the slot is taken") }

type validatePlain struct{}

func (*validatePlain) Validate() error { return errors.New("db is down") }

func TestAValidateErrorWithNoLocationIsAnsweredLikeAHandlerErrorWouldBe(t *testing.T) {
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/s", func(_ context.Context, in validateStatus) (struct{}, error) { return struct{}{}, nil })
		app.Public().Get("/p", func(_ context.Context, in validatePlain) (struct{}, error) { return struct{}{}, nil })
	})
	wantProblem(t, srv.Do(req("GET", "/s")), 409, `{"title":"Conflict","status":409,"detail":"the slot is taken"}`)
	wantProblem(t, srv.Do(req("GET", "/p")), 500, `{"title":"Internal Server Error","status":500}`)
	if !strings.Contains(logs.String(), "db is down") {
		t.Fatalf("log: %s", logs)
	}
}

// ---- a located error from a handler or a Provider (ADR 0012, ADR 0049) ----

type orderItems struct {
	Body struct{ Items []struct{ ProductID int64 } }
}

func TestAHandlerThatReturnsInvalidAnswersThe400ThatNamesTheFieldNotA500(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/orders", func(_ context.Context, in orderItems) (struct{}, error) {
			var errs []error
			for i, it := range in.Body.Items {
				if it.ProductID == 42 {
					errs = append(errs, bites.InvalidAt(fmt.Sprintf("body.items[%d].product_id", i), "names no product"))
				}
			}
			return struct{}{}, fmt.Errorf("checking the items: %w", errors.Join(errs...))
		})
	})
	wantProblem(t, srv.Do(jsonReq("POST", "/orders", `{"items":[{"product_id":1},{"product_id":42}]}`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body.items[1].product_id: names no product","errors":[{"location":"body.items[1].product_id","message":"names no product"}]}`)
}

func TestALocatedErrorJoinedToAStatusErrorIsStillThe400(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/j", func(context.Context, struct{}) (struct{}, error) {
			return struct{}{}, errors.Join(bites.Conflict("taken"), bites.InvalidAt("query.slot", "is taken"))
		})
	})
	wantProblem(t, srv.Do(req("GET", "/j")), 400,
		`{"title":"Bad Request","status":400,"detail":"query.slot: is taken","errors":[{"location":"query.slot","message":"is taken"}]}`)
}

type countOrder struct {
	Body struct {
		N int `validate:"min=1"`
		M int `validate:"min=1"`
	}
}

func TestA400ThatListsLocatedErrorsHasADetailMadeFromTheFirstOfThem(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/n", func(context.Context, countOrder) (struct{}, error) { return struct{}{}, nil })
		app.Public().Get("/said", func(_ context.Context, in struct {
			Q string `query:"q"`
		}) (struct{}, error) {
			return struct{}{}, errors.Join(bites.InvalidAt("query.q", "names no %q", in.Q), bites.BadRequest("never sent"))
		})
		app.Public().Get("/nowhere", func(context.Context, struct{}) (struct{}, error) {
			return struct{}{}, bites.InvalidAt("", "the whole order is wrong")
		})
		app.Public().Get("/many", func(context.Context, struct{}) (struct{}, error) {
			var errs []error
			for range 25 {
				errs = append(errs, bites.InvalidAt("body.n", "is wrong"))
			}
			return struct{}{}, errors.Join(errs...)
		})
	})
	one := `{"location":"body.n","message":"expected an integer of at least 1","rule":"range","min":1}`
	two := `{"location":"body.m","message":"expected an integer of at least 1","rule":"range","min":1}`
	wantProblem(t, srv.Do(jsonReq("POST", "/n", `{"n":0,"m":1}`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body.n: expected an integer of at least 1","errors":[`+one+`]}`)
	wantProblem(t, srv.Do(jsonReq("POST", "/n", `{"n":0,"m":0}`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body.n: expected an integer of at least 1 (and 1 more)","errors":[`+one+`,`+two+`]}`)
	wantProblem(t, srv.Do(req("GET", "/said?q=%22x%22%0A")), 400,
		`{"title":"Bad Request","status":400,"detail":"query.q: names no \"\\\"x\\\"\\n\"","errors":[{"location":"query.q","message":"names no \"\\\"x\\\"\\n\""}]}`)
	wantProblem(t, srv.Do(req("GET", "/nowhere")), 400,
		`{"title":"Bad Request","status":400,"detail":"the whole order is wrong","errors":[{"location":"","message":"the whole order is wrong"}]}`)
	r := srv.Do(req("GET", "/many"))
	if want := `{"title":"Bad Request","status":400,"detail":"body.n: is wrong (and more)","errors":[`; r.Status != 400 || !strings.HasPrefix(r.Text(), want) || !strings.HasSuffix(r.Text(), `],"truncated":true}`) {
		t.Fatalf("%d %s\nwant the prefix %s", r.Status, r.Text(), want)
	}
}

type tenant struct{ ID string }

func TestAProviderThatReturnsInvalidAnswersThe400BeforeTheHandlerRuns(t *testing.T) {
	ran := false
	srv := start(t, func(app *bites.App) {
		app.Provide(func(context.Context, struct{}) (tenant, error) {
			return tenant{}, bites.InvalidAt("header.X-Tenant", "names no tenant")
		})
		app.Public().Get("/t", func(_ context.Context, in struct{ T tenant }) (struct{}, error) {
			ran = true
			return struct{}{}, nil
		})
	})
	wantProblem(t, srv.Do(req("GET", "/t")), 400,
		`{"title":"Bad Request","status":400,"detail":"header.X-Tenant: names no tenant","errors":[{"location":"header.X-Tenant","message":"names no tenant"}]}`)
	if ran {
		t.Fatal("the handler ran after its Provider failed")
	}
}

// ---- validate tags and Length (ADR 0021) ----

type nameRange string

type atMost3 string

type exactly4 string

type Constrained struct {
	ID      int64          `path:"id" validate:"min=1"`
	Q       string         `query:"q" validate:"min=1"`
	Limit   bites.Opt[int] `query:"limit" validate:"min=1"`
	Tags    []string       `query:"tags" validate:"dive,min=1"`
	Token   nameRange      `header:"Token" validate:"min=2,max=5"`
	Session string         `cookie:"session" validate:"min=1"`
}

func TestValidateTagsAreCheckedInPathQueryHeaderAndCookieWithWireNames(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/c/{id}", echo[Constrained]) })
	ok := bitesReq("/c/7?q=a&limit=3&tags=x&tags=y", "abc", "s")
	if r := srv.Do(ok); r.Status != 200 || !strings.Contains(r.Text(), `"id":7`) || !strings.Contains(r.Text(), `"token":"abc"`) {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r := srv.Do(bitesReq("/c/0?q=&limit=0&tags=x&tags=&tags=z", "a", ""))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"path.id: expected an integer of at least 1 (and 5 more)","errors":[`+
		`{"location":"path.id","message":"expected an integer of at least 1","rule":"range","min":1},`+
		`{"location":"query.q","message":"must be at least 1 character","rule":"length","min":1},`+
		`{"location":"query.limit","message":"expected an integer of at least 1","rule":"range","min":1},`+
		`{"location":"query.tags[1]","message":"must be at least 1 character","rule":"length","min":1},`+
		`{"location":"header.Token","message":"must be between 2 and 5 characters","rule":"length","min":2,"max":5},`+
		`{"location":"cookie.session","message":"must be at least 1 character","rule":"length","min":1}]}`)
	// A value that is not a number keeps the message of the base type.
	r = srv.Do(bitesReq("/c/x?q=a", "abc", "s"))
	if !strings.Contains(r.Text(), `{"location":"path.id","message":"expected an integer","rule":"type"}`) {
		t.Fatalf("%s", r.Text())
	}
}

func bitesReq(target, token, session string) (r bitetest.Request) {
	r = req("GET", target)
	r.Header = map[string][]string{"Token": {token}, "Cookie": {"session=" + session}}
	return r
}

type Signup struct {
	Body struct {
		Name  string               `validate:"min=1"`
		Nick  atMost3              `validate:"max=3"`
		Code  exactly4             `validate:"len=4"`
		Seats bites.Opt[int]       `validate:"min=1"`
		Opt   bites.Opt[nameRange] `validate:"min=2,max=5"`
	}
}

func TestValidateTagsAreCheckedInAJSONBodyAndReportedWithTheOtherErrors(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/s", echo[Signup]) })
	r := srv.Do(jsonReq("POST", "/s", `{"name":"Ada","nick":"abc","code":"1234","seats":2,"opt":"ab"}`))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = srv.Do(jsonReq("POST", "/s", `{"name":"","nick":"abcd","code":"123","seats":-1,"opt":"a"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.name: must be at least 1 character (and 4 more)","errors":[`+
		`{"location":"body.name","message":"must be at least 1 character","rule":"length","min":1},`+
		`{"location":"body.nick","message":"must be at most 3 characters","rule":"length","min":0,"max":3},`+
		`{"location":"body.code","message":"must be exactly 4 characters","rule":"length","min":4,"max":4},`+
		`{"location":"body.seats","message":"expected an integer of at least 1","rule":"range","min":1},`+

		`{"location":"body.opt","message":"must be between 2 and 5 characters","rule":"length","min":2,"max":5}]}`)
}

func TestALengthIsCountedInCharactersNotBytes(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/s", echo[Signup]) })
	// "日本語" is 3 characters and 9 bytes; Nick allows 3.
	r := srv.Do(jsonReq("POST", "/s", `{"name":"x","nick":"日本語","code":"日本語字"}`))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = srv.Do(jsonReq("POST", "/s", `{"name":"x","nick":"日本語字","code":"日本語字"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.nick: must be at most 3 characters","errors":[{"location":"body.nick","message":"must be at most 3 characters","rule":"length","min":0,"max":3}]}`)
}

func TestARuleFailureNeverEchoesTheClientsValue(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/s", echo[Signup]) })
	long := strings.Repeat("secret", 10000)
	r := srv.Do(jsonReq("POST", "/s", `{"name":"x","nick":"`+long+`","code":"1234"}`))
	if r.Status != 400 || strings.Contains(r.Text(), "secret") || len(r.Text()) > 300 {
		t.Fatalf("%d %d bytes", r.Status, len(r.Text()))
	}
}

type PalList struct {
	Body struct {
		Pals []string `validate:"dive,min=1"`
	}
}

func TestADiveRuleOnAListNamesTheElementThatFails(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/p", echo[PalList]) })
	if r := srv.Do(jsonReq("POST", "/p", `{"pals":["x","y"]}`)); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	wantProblem(t, srv.Do(jsonReq("POST", "/p", `{"pals":["x",""]}`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body.pals[1]: must be at least 1 character","errors":[{"location":"body.pals[1]","message":"must be at least 1 character","rule":"length","min":1}]}`)
}

type mixedValidated struct {
	Body struct {
		Name string `validate:"min=1"`
	}
}

func (in *mixedValidated) Validate() error { return bites.InvalidAt("body.name", "taken") }

func TestARuleFailureStopsTheRequestBeforeValidateRuns(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/m", func(_ context.Context, in mixedValidated) (struct{}, error) { return struct{}{}, nil })
	})
	wantProblem(t, srv.Do(jsonReq("POST", "/m", `{"name":""}`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body.name: must be at least 1 character","errors":[{"location":"body.name","message":"must be at least 1 character","rule":"length","min":1}]}`)
	wantProblem(t, srv.Do(jsonReq("POST", "/m", `{"name":"x"}`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body.name: taken","errors":[{"location":"body.name","message":"taken"}]}`)
}

// ---- Rules carried by an application's own named types ----

type RoomName string

type Guests int

type Contact string

type OwnRules struct {
	Guests Guests             `query:"guests" validate:"min=1,max=6"`
	Cc     bites.Opt[Contact] `query:"cc" validate:"email"`
	Body   struct {
		Room    RoomName  `validate:"min=3,max=8"`
		Contact Contact   `validate:"email"`
		Others  []Contact `validate:"dive,email"`
	}
}

func TestAFieldsLengthRangeAndFormatTagsAreDecodingRulesAt400WithTheirLocations(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[OwnRules]) })
	r := srv.Do(jsonReq("POST", "/b?guests=9&cc=nobody", `{"room":"ab","contact":"x","others":["a@b.co","c"]}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.guests: expected an integer between 1 and 6 (and 4 more)","errors":[`+
		`{"location":"query.guests","message":"expected an integer between 1 and 6","rule":"range","min":1,"max":6},`+
		`{"location":"query.cc","message":"must be an email address","rule":"format","format":"email"},`+
		`{"location":"body.room","message":"must be between 3 and 8 characters","rule":"length","min":3,"max":8},`+
		`{"location":"body.contact","message":"must be an email address","rule":"format","format":"email"},`+
		`{"location":"body.others[1]","message":"must be an email address","rule":"format","format":"email"}]}`)
	r = srv.Do(jsonReq("POST", "/b?guests=2", `{"room":"blue","contact":"a@b.co","others":[]}`))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAFormatThatFailsInABodyTheFastPathWouldTakeIsStillA400(t *testing.T) {
	// A flat body of plain strings is decoded without the tokenizer; a failed format there hands
	// it back, so the answer is the same as for any other body.
	type flat struct {
		Body struct {
			Contact Contact `validate:"email"`
		}
	}
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[flat]) })
	wantProblem(t, srv.Do(jsonReq("POST", "/b", `{"contact":"x"}`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body.contact: must be an email address","errors":[{"location":"body.contact","message":"must be an email address","rule":"format","format":"email"}]}`)
	if r := srv.Do(jsonReq("POST", "/b", `{"contact":"a@b.co"}`)); r.Status != 200 || r.Text() != `{"body":{"contact":"a@b.co"}}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestTheAPIDocumentStatesALengthAndARangeAsTheirBounds(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/b", echo[OwnRules])
	})
	doc := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
	for _, want := range []string{`"maximum":6`, `"minimum":1`, `"maxLength":8`, `"minLength":3`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %s", want)
		}
	}
}

// ---- Items, Format and uuid.UUID (ADR 0021) ----

type Labels []string

type Cap2 []int

type Pair []int

type Mail string

type ListRules struct {
	Tags Labels          `query:"tags" validate:"min=1,max=3"`
	Ids  bites.Opt[Pair] `query:"ids" validate:"len=2"`
	Body struct {
		Labels Labels `validate:"min=1,max=3"`
		Cap    Cap2   `validate:"max=2"`
		Pair   Pair   `validate:"len=2"`
		Mail   Mail   `validate:"email"`
		Ref    uuid.UUID
	}
}

func TestAListWhoseItemsBoundFailsIsA400AtTheListWithTheItemsRuleAndBounds(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[ListRules]) })
	r := srv.Do(jsonReq("POST", "/b?tags=a&tags=b&tags=c&tags=d&ids=1", `{"labels":[],"cap":[1,2,3,4,5],"pair":[1,2],"mail":"a@b.co","ref":"x"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.tags: must have between 1 and 3 items (and 4 more)","errors":[`+
		`{"location":"query.tags","message":"must have between 1 and 3 items","rule":"items","min":1,"max":3},`+
		`{"location":"query.ids","message":"must have exactly 2 items","rule":"items","min":2,"max":2},`+
		`{"location":"body.labels","message":"must have between 1 and 3 items","rule":"items","min":1,"max":3},`+
		`{"location":"body.cap","message":"must have at most 2 items","rule":"items","min":0,"max":2},`+
		`{"location":"body.ref","message":"expected a UUID","rule":"type"}]}`)
	r = srv.Do(jsonReq("POST", "/b?tags=a&ids=1&ids=2", `{"labels":["x"],"cap":[],"pair":[1,2],"mail":"a@b.co","ref":"123e4567-e89b-12d3-a456-426614174000"}`))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAListLongerThanItsItemsBoundIsStoppedWithoutStoringTheRest(t *testing.T) {
	type in struct {
		Body Cap2 `validate:"max=2"`
	}
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/b", func(_ context.Context, in in) (struct{ N int }, error) { return struct{ N int }{len(in.Body)}, nil })
	})
	wantProblem(t, srv.Do(jsonReq("POST", "/b", `[1,2,3,`+strings.Repeat("4,", 1000)+`5]`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body: must have at most 2 items","errors":[{"location":"body","message":"must have at most 2 items","rule":"items","min":0,"max":2}]}`)
}

func TestTheAPIDocumentStatesItemsFormatAndAUUIDAsMinItemsMaxItemsAndFormat(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/b", echo[ListRules])
	})
	doc := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
	for _, want := range []string{`"minItems":1`, `"maxItems":3`, `"maxItems":2`, `"format":"email"`, `"format":"uuid"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %s", want)
		}
	}
}

// ---- Pattern (ADR 0021) ----

type Slug string

type Sku string

type HasDigit string

type PatternRules struct {
	Slug Slug   `query:"slug" pattern:"^[a-z0-9-]+$"`
	Tags []Slug `query:"tags" pattern:"^[a-z0-9-]+$"`
	Body struct {
		Slug  Slug            `pattern:"^[a-z0-9-]+$"`
		Sku   Sku             `validate:"min=4,max=6" pattern:"^[A-Z]+\\d+$"`
		Digit HasDigit        `pattern:"\\d"`
		Maybe bites.Opt[Slug] `pattern:"^[a-z0-9-]+$"`
	}
}

func TestAValueThatDoesNotMatchItsPatternIsA400AtItsLocationWithTheRulePatternAndNoBounds(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[PatternRules]) })
	r := srv.Do(jsonReq("POST", "/b?slug=Bad%20Slug&tags=ok&tags=NOT", `{"slug":"No Way","sku":"AB1","digit":"x","maybe":"UP"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.slug: must match the pattern (and 5 more)","errors":[`+
		`{"location":"query.slug","message":"must match the pattern","rule":"pattern"},`+
		`{"location":"query.tags[1]","message":"must match the pattern","rule":"pattern"},`+
		`{"location":"body.slug","message":"must match the pattern","rule":"pattern"},`+
		`{"location":"body.sku","message":"must be between 4 and 6 characters","rule":"length","min":4,"max":6},`+
		`{"location":"body.digit","message":"must match the pattern","rule":"pattern"},`+
		`{"location":"body.maybe","message":"must match the pattern","rule":"pattern"}]}`)
}

func TestAValueThatMatchesItsPatternAndLengthPassesAndAPatternWithoutAnchorsMatchesAnywhere(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[PatternRules]) })
	r := srv.Do(jsonReq("POST", "/b?slug=a-b&tags=x&tags=y", `{"slug":"ok-1","sku":"AB12","digit":"abc1def"}`))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = srv.Do(jsonReq("POST", "/b?slug=a-b&tags=x", `{"slug":"ok","sku":"abcd","digit":"abc"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.sku: must match the pattern (and 1 more)","errors":[`+
		`{"location":"body.sku","message":"must match the pattern","rule":"pattern"},`+
		`{"location":"body.digit","message":"must match the pattern","rule":"pattern"}]}`)
}

func TestAPatternMessageNeverHoldsTheClientsValueOrThePattern(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[PatternRules]) })
	r := srv.Do(jsonReq("POST", "/b?slug=a&tags=a", `{"slug":"SECRET-VALUE","sku":"ABCD1","digit":"1"}`))
	if s := r.Text(); strings.Contains(s, "SECRET") || strings.Contains(s, "a-z0-9") {
		t.Fatalf("the answer holds the value or the pattern: %s", s)
	}
}

func TestTheAPIDocumentStatesAPatternAsPatternBesideItsLength(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/b", echo[PatternRules])
	})
	doc := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
	for _, want := range []string{`"pattern":"^[a-z0-9-]+$"`, `"pattern":"^[A-Z]+\\d+$"`, `"minLength":4`, `"maxLength":6`, `"pattern":"\\d"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %s", want)
		}
	}
}

// ---- CSV: a list sent as one comma-separated value (ADR 0042) ----

type Stage string

type Stages []Stage

type CSVIn struct {
	Stage []Stage          `query:"stage,comma" validate:"dive,oneof=won lost open"`
	IDs   bites.Opt[[]int] `query:"ids,comma"`
	Name  []string         `query:"name,comma" validate:"dive,min=1"`
}

func csvSrv(t *testing.T) *bitetest.Client {
	return start(t, func(app *bites.App) {
		app.Public().Get("/c", func(_ context.Context, in CSVIn) (struct {
			Stage, Name []string
			N           int
			Set         bool
		}, error) {
			var out struct {
				Stage, Name []string
				N           int
				Set         bool
			}
			for _, s := range in.Stage {
				out.Stage = append(out.Stage, string(s))
			}
			for _, s := range in.Name {
				out.Name = append(out.Name, string(s))
			}
			ids, ok := in.IDs.Get()
			out.N, out.Set = len(ids), ok
			return out, nil
		})
	})
}

func TestACSVQueryValueIsSplitAtCommasAndEachElementIsDecodedByItsType(t *testing.T) {
	srv := csvSrv(t)
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/c?stage=won,lost&name=a,b&ids=1,2,3"})
	if r.Status != 200 || r.Text() != `{"stage":["won","lost"],"name":["a","b"],"n":3,"set":true}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/c?stage=won%2Clost&name=a"})
	if r.Status != 200 || !strings.Contains(r.Text(), `"stage":["won","lost"]`) || !strings.Contains(r.Text(), `"set":false`) {
		t.Fatalf("a percent-encoded comma splits too: %d %s", r.Status, r.Text())
	}
}

func TestAnEmptyCSVValueIsAnEmptyListAndAMissingKeyIsRequired(t *testing.T) {
	srv := csvSrv(t)
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/c?stage=&name=&ids="})
	if r.Status != 200 || r.Text() != `{"stage":[],"name":[],"n":0,"set":true}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/c?name=a"}), 400,
		`{"title":"Bad Request","status":400,"detail":"query.stage: required","errors":[{"location":"query.stage","message":"required","rule":"required"}]}`)
}

func TestACSVElementThatIsWrongNamesItsIndexAndAnEmptyElementIsDecodedNotDropped(t *testing.T) {
	srv := csvSrv(t)
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/c?stage=won,bogus&name=a,,b&ids=1,x"}), 400,
		`{"title":"Bad Request","status":400,"detail":"query.stage[1]: expected one of: won, lost, open (and 2 more)","errors":[`+
			`{"location":"query.stage[1]","message":"expected one of: won, lost, open","rule":"values"},`+
			`{"location":"query.name[1]","message":"must be at least 1 character","rule":"length","min":1},`+
			`{"location":"query.ids[1]","message":"expected an integer","rule":"type"}]}`)
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/c?stage=won,&name=a"}), 400,
		`{"title":"Bad Request","status":400,"detail":"query.stage[1]: expected one of: won, lost, open","errors":[{"location":"query.stage[1]","message":"expected one of: won, lost, open","rule":"values"}]}`)
}

func TestACSVKeySentTwiceIsA400SentMoreThanOnce(t *testing.T) {
	srv := csvSrv(t)
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/c?stage=won&stage=lost&name=a"}), 400,
		`{"title":"Bad Request","status":400,"detail":"query.stage: sent more than once","errors":[{"location":"query.stage","message":"sent more than once"}]}`)
}

type CSVHeaderIn struct {
	XIDs  []int  `header:"X-Ids"`
	Stage Stages `query:"stage,comma" validate:"min=1,max=2,dive,oneof=won lost open"`
}

func TestACSVHeaderTrimsSpacesAroundCommasAndAnItemsBoundOnANamedCSVIsA400(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/h", func(_ context.Context, in CSVHeaderIn) (struct{ N, M int }, error) {
			return struct{ N, M int }{len(in.XIDs), len(in.Stage)}, nil
		})
	})
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/h?stage=won", Header: map[string][]string{"X-Ids": {"1, 2 ,3"}}})
	if r.Status != 200 || r.Text() != `{"n":3,"m":1}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/h?stage=won,lost,open", Header: map[string][]string{"X-Ids": {"1"}}}), 400,
		`{"title":"Bad Request","status":400,"detail":"query.stage: must have between 1 and 2 items","errors":[{"location":"query.stage","message":"must have between 1 and 2 items","rule":"items","min":1,"max":2}]}`)
}

func TestTheAPIDocumentDescribesACSVQueryAsAnArrayInFormStyleWithoutExplode(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/c", func(context.Context, CSVIn) (struct{}, error) { return struct{}{}, nil })
		app.Public().Get("/h", func(context.Context, CSVHeaderIn) (struct{}, error) { return struct{}{}, nil })
	})
	doc := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
	for _, want := range []string{`"explode":false`, `"style":"form"`, `"type":"array"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %s", want)
		}
	}
}

// ---- One-sided bounds: a bound equal to the base type's own limit is not a bound (ADR 0021) ----

type (
	atLeastZero  int64
	atLeastZeroI int
	upTo32       int
	atMostTen    int64
	atLeast12    string
)

type OneSidedIn struct {
	A atLeastZero  `query:"a" validate:"min=0"`
	B atLeastZeroI `query:"b" validate:"min=0"`
	C upTo32       `query:"c" validate:"min=0,max=2147483647"`
	D atMostTen    `query:"d" validate:"max=10"`
	E atLeast12    `query:"e" validate:"min=12"`
}

func TestABoundEqualToTheBaseTypesLimitIsLeftOutOfTheDocument(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/o", echo[OneSidedIn])
	})
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name   string
				Schema map[string]any
			}
		}
	}
	if err := json.Unmarshal([]byte(srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()), &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, p := range doc.Paths["/o"]["get"].Parameters {
		got[p.Name] = p.Schema
	}
	has := func(name, key string) bool { _, ok := got[name][key]; return ok }
	switch {
	case got["a"]["minimum"] != float64(0) || has("a", "maximum"):
		t.Errorf("an int64 Range up to math.MaxInt64 states a minimum only: %v", got["a"])
	case got["b"]["minimum"] != float64(0) || has("b", "maximum"):
		t.Errorf("an int Range up to math.MaxInt states a minimum only: %v", got["b"])
	case got["c"]["maximum"] != float64(math.MaxInt32):
		t.Errorf("math.MaxInt32 is not an int's limit on this platform, so it stays a bound: %v", got["c"])
	case has("d", "minimum") || got["d"]["maximum"] != float64(10):
		t.Errorf("a Range from the type's minimum states a maximum only: %v", got["d"])
	case got["e"]["minLength"] != float64(12) || has("e", "maxLength"):
		t.Errorf("a Length up to math.MaxInt states a minLength only: %v", got["e"])
	}
}

func TestAOneSidedBoundIsAOneSidedSentenceAndAOneSidedMinMax(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/o", echo[OneSidedIn]) })
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/o?a=-1&b=-1&c=-1&d=11&e=short"}), 400,
		`{"title":"Bad Request","status":400,"detail":"query.a: expected an integer of at least 0 (and 4 more)","errors":[`+
			`{"location":"query.a","message":"expected an integer of at least 0","rule":"range","min":0},`+
			`{"location":"query.b","message":"expected an integer of at least 0","rule":"range","min":0},`+
			`{"location":"query.c","message":"expected an integer between 0 and 2147483647","rule":"range","min":0,"max":2147483647},`+
			`{"location":"query.d","message":"expected an integer of at most 10","rule":"range","max":10},`+
			`{"location":"query.e","message":"must be at least 12 characters","rule":"length","min":12}]}`)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/o?a=9223372036854775807&b=0&c=5&d=-9&e=twelve-chars"}); r.Status != 200 {
		t.Fatalf("a value inside a one-sided bound is accepted: %d %s", r.Status, r.Text())
	}
}

func TestACSVParameterIsDocumentedAsAnArrayOfItsElementsWithTheItemsBound(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/c", func(context.Context, CSVIn) (struct{}, error) { return struct{}{}, nil })
		app.Public().Get("/h", func(context.Context, CSVHeaderIn) (struct{}, error) { return struct{}{}, nil })
	})
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []map[string]any
		}
		Components struct{ Schemas map[string]map[string]any }
	}
	if err := json.Unmarshal([]byte(srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()), &doc); err != nil {
		t.Fatal(err)
	}
	param := func(path, name string) map[string]any {
		for _, p := range doc.Paths[path]["get"].Parameters {
			if p["name"] == name {
				return p
			}
		}
		t.Fatalf("no parameter %s on %s", name, path)
		return nil
	}
	schema := func(p map[string]any) map[string]any { return p["schema"].(map[string]any) }
	stage := param("/c", "stage")
	items := schema(stage)["items"].(map[string]any)
	if schema(stage)["type"] != "array" || stage["style"] != "form" || stage["explode"] != false {
		t.Errorf("a plain CSV is an array, form style, no explode: %v", stage)
	}
	if jsonOf(items["enum"]) != `["won","lost","open"]` {
		t.Errorf("the oneof after dive is the enum of the items: %v", items)
	}
	ids := param("/c", "ids")
	if schema(ids)["type"] != "array" || ids["required"] != false || schema(ids)["items"].(map[string]any)["type"] != "integer" {
		t.Errorf("an Opt CSV is an optional array: %v", ids)
	}
	named := param("/h", "stage")
	if s := schema(named); s["type"] != "array" || s["minItems"] != float64(1) || s["maxItems"] != float64(2) {
		t.Errorf("a named CSV states its Items bound: %v", named)
	}
	if h := param("/h", "X-Ids"); schema(h)["type"] != "array" || h["style"] != nil {
		t.Errorf("a header list is an array in the default (simple) style: %v", h)
	}
}

// ---- Range on a float, and the checked formats (ADR 0021) ----

type Money float64

type Discount float64

type NotNegative float64

type Address string

type Link string

type Host string

type V4 string

type V6 string

type Day string

type Moment string

type Ident string

type Quote string

type BoundsIn struct {
	Price Money       `query:"price" validate:"min=0.01,max=1000000"`
	Floor NotNegative `query:"floor" validate:"min=0"`
	Body  struct {
		Amount Money               `validate:"min=0.01,max=1000000"`
		Lines  []Money             `validate:"dive,min=0.01,max=1000000"`
		Extra  bites.Opt[Discount] `validate:"min=0,max=0.5"`
		Mail   Address             `validate:"email"`
		Site   Link                `validate:"uri"`
		Host   Host                `validate:"hostname"`
		V4     V4                  `validate:"ipv4"`
		V6     V6                  `validate:"ipv6"`
		Day    Day                 `validate:"date"`
		At     Moment              `validate:"datetime"`
		ID     Ident               `validate:"uuid"`
		Memo   Quote
	}
}

func TestAFloatRangeIsA400WithTheRangeRuleAndNumericBoundsInEverySection(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[BoundsIn]) })
	r := srv.Do(jsonReq("POST", "/b?price=0&floor=-1", `{"amount":2000000,"lines":[1,0],"extra":0.75,"mail":"a@b.co","site":"a:b","host":"h","v4":"1.2.3.4","v6":"::1","day":"2026-01-01","at":"2026-01-01T00:00:00Z","id":"123e4567-e89b-12d3-a456-426614174000","memo":"m"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.price: expected a number between 0.01 and 1000000 (and 4 more)","errors":[`+
		`{"location":"query.price","message":"expected a number between 0.01 and 1000000","rule":"range","min":0.01,"max":1000000},`+
		`{"location":"query.floor","message":"expected a number of at least 0","rule":"range","min":0},`+
		`{"location":"body.amount","message":"expected a number between 0.01 and 1000000","rule":"range","min":0.01,"max":1000000},`+
		`{"location":"body.lines[1]","message":"expected a number between 0.01 and 1000000","rule":"range","min":0.01,"max":1000000},`+
		`{"location":"body.extra","message":"expected a number between 0 and 0.5","rule":"range","min":0,"max":0.5}]}`)
	if r := srv.Do(jsonReq("POST", "/b?price=19.99&floor=0", `{"amount":0.01,"lines":[1e6],"mail":"a@b.co","site":"a:b","host":"h","v4":"1.2.3.4","v6":"::1","day":"2026-01-01","at":"2026-01-01T00:00:00Z","id":"123e4567-e89b-12d3-a456-426614174000","memo":"m"}`)); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAValueOfACheckedFormatThatIsNotOfIt400sWithTheFormatRuleAndNeverEchoesTheValue(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[BoundsIn]) })
	r := srv.Do(jsonReq("POST", "/b?price=1&floor=0", `{"amount":1,"lines":[],"mail":"SECRET","site":"/relative","host":"a_b","v4":"::1","v6":"1.2.3.4","day":"2026-02-30","at":"yesterday","id":"123","memo":"anything"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.mail: must be an email address (and 7 more)","errors":[`+
		`{"location":"body.mail","message":"must be an email address","rule":"format","format":"email"},`+
		`{"location":"body.site","message":"must be an absolute URI","rule":"format","format":"uri"},`+
		`{"location":"body.host","message":"must be a host name","rule":"format","format":"hostname"},`+
		`{"location":"body.v4","message":"must be an IPv4 address","rule":"format","format":"ipv4"},`+
		`{"location":"body.v6","message":"must be an IPv6 address","rule":"format","format":"ipv6"},`+
		`{"location":"body.day","message":"must be a date (YYYY-MM-DD)","rule":"format","format":"date"},`+
		`{"location":"body.at","message":"must be a date and time (RFC 3339)","rule":"format","format":"date-time"},`+
		`{"location":"body.id","message":"must be a UUID","rule":"format","format":"uuid"}]}`)
	if strings.Contains(r.Text(), "SECRET") {
		t.Error("the client's value was echoed")
	}
	ok := `{"amount":1,"lines":[],"mail":"ada@example.com","site":"https://example.com","host":"api.example.com","v4":"10.0.0.1","v6":"::1","day":"2026-02-28","at":"2026-11-03T10:00:00Z","id":"123e4567-e89b-12d3-a456-426614174000","memo":"anything"}`
	if r := srv.Do(jsonReq("POST", "/b?price=1&floor=0", ok)); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestACheckedFormatInTheQueryIsA400AtTheQueryLocation(t *testing.T) {
	type in struct {
		Email Address `query:"email" validate:"email"`
	}
	srv := start(t, func(app *bites.App) { app.Public().Get("/q", echo[in]) })
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/q?email=nope"}), 400,
		`{"title":"Bad Request","status":400,"detail":"query.email: must be an email address","errors":[{"location":"query.email","message":"must be an email address","rule":"format","format":"email"}]}`)
}

func TestTheAPIDocumentStatesAFloatRangeAsMinimumAndMaximumAndTheFormatsAsTheyWere(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/b", echo[BoundsIn])
	})
	doc := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
	for _, want := range []string{`"maximum":1000000`, `"minimum":0.01`, `"format":"double"`, `"format":"email"`, `"format":"hostname"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %s", want)
		}
	}
	if strings.Contains(doc, `1.7976931348623157e`) {
		t.Error("a bound that is the type's limit was stated")
	}
}

// ---- Exclusive bounds, MultipleOf, Unique and Members (ADR 0021) ----

type Price float64

type Fraction float64

type Capped float64

type Cents float64

type Step int

type EvenWide int64

type Handles []string

type Picks []int

type Scores []float64

type Refs []uuid.UUID

type Settings map[string]string

type StrictIn struct {
	Price Price              `query:"price" validate:"gt=0"`
	Tags  bites.Opt[Handles] `query:"tags" validate:"unique"`
	Body  struct {
		Ratio  Fraction `validate:"gt=0,lt=1"`
		Capped Capped   `validate:"max=1000,gt=0"`
		Cents  Cents    `validate:"multipleof=0.01"`
		Step   Step     `validate:"min=10,max=100,multipleof=5"`
		Wide   EvenWide `validate:"multipleof=2"`
		Opts   Settings `validate:"min=1,max=2"`
		Picks  Picks    `validate:"min=1,max=40,unique"`
		Scores Scores   `validate:"unique"`
		Refs   Refs     `validate:"unique"`
	}
}

const strictOK = `{"ratio":0.5,"capped":1000,"cents":19.99,"step":15,"wide":8,"opts":{"a":"1"},"picks":[3,1,2],"scores":[1,2.5],"refs":["123e4567-e89b-12d3-a456-426614174000"]}`

func TestAFloatEqualToAnExclusiveBoundIs400NamingTheBoundAsExclusive(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[StrictIn]) })
	r := srv.Do(jsonReq("POST", "/b?price=0", `{"ratio":1,"capped":0,"cents":1,"step":10,"wide":2,"opts":{"a":"1"},"picks":[1],"scores":[],"refs":[]}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.price: expected a number greater than 0 (and 2 more)","errors":[`+
		`{"location":"query.price","message":"expected a number greater than 0","rule":"range","exclusive_min":0},`+
		`{"location":"body.ratio","message":"expected a number greater than 0 and less than 1","rule":"range","exclusive_min":0,"exclusive_max":1},`+
		`{"location":"body.capped","message":"expected a number greater than 0 and at most 1000","rule":"range","exclusive_min":0,"max":1000}]}`)
	for _, ok := range []string{`{"ratio":0.0001,"capped":1000}`, `{"ratio":0.9999,"capped":0.001}`} {
		body := strings.Replace(strictOK, `"ratio":0.5,"capped":1000`, strings.Trim(ok, "{}"), 1)
		if r := srv.Do(jsonReq("POST", "/b?price=0.01", body)); r.Status != 200 {
			t.Errorf("%s: %d %s", ok, r.Status, r.Text())
		}
	}
}

func TestAValueThatIsNotAMultipleIs400WithTheMultipleRuleAndTheStepAfterItsRangeIsChecked(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[StrictIn]) })
	r := srv.Do(jsonReq("POST", "/b?price=1", `{"ratio":0.5,"capped":1,"cents":19.995,"step":17,"wide":7,"opts":{"a":"1"},"picks":[1],"scores":[],"refs":[]}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.cents: expected a multiple of 0.01 (and 2 more)","errors":[`+
		`{"location":"body.cents","message":"expected a multiple of 0.01","rule":"multiple","multiple":0.01},`+
		`{"location":"body.step","message":"expected a multiple of 5","rule":"multiple","multiple":5},`+
		`{"location":"body.wide","message":"expected a multiple of 2","rule":"multiple","multiple":2}]}`)
	r = srv.Do(jsonReq("POST", "/b?price=1", `{"ratio":0.5,"capped":1,"cents":1,"step":105,"wide":2,"opts":{"a":"1"},"picks":[1],"scores":[],"refs":[]}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.step: expected an integer between 10 and 100","errors":[{"location":"body.step","message":"expected an integer between 10 and 100","rule":"range","min":10,"max":100}]}`)
	if r := srv.Do(jsonReq("POST", "/b?price=1", strictOK)); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAMultipleOfAFloatToleratesTheErrorOfDecimalDigitsAndNothingBigger(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[StrictIn]) })
	body := func(cents string) *bitetest.Request {
		r := jsonReq("POST", "/b?price=1", strings.Replace(strictOK, `"cents":19.99`, `"cents":`+cents, 1))
		return &r
	}
	for _, c := range []string{"0.3", "0.07", "1.15", "19.99", "1e6", "123456.78", "0"} {
		if r := srv.Do(*body(c)); r.Status != 200 {
			t.Errorf("%s is a whole number of cents: %d %s", c, r.Status, r.Text())
		}
	}
	for _, c := range []string{"0.005", "0.0100000001", "19.995", "1e-20", "0.015"} {
		if r := srv.Do(*body(c)); r.Status != 400 {
			t.Errorf("%s is not a whole number of cents: %d %s", c, r.Status, r.Text())
		}
	}
}

func TestAListThatRepeatsAnItemIs400AtTheFirstRepeatWithTheUniqueRuleAndNoEcho(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[StrictIn]) })
	r := srv.Do(jsonReq("POST", "/b?price=1&tags=a&tags=SECRET&tags=b&tags=SECRET", strings.Replace(strictOK, `"picks":[3,1,2]`, `"picks":[3,1,3,3]`, 1)))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.tags[3]: repeats an earlier item (and 1 more)","errors":[`+
		`{"location":"query.tags[3]","message":"repeats an earlier item","rule":"unique"},`+
		`{"location":"body.picks[2]","message":"repeats an earlier item","rule":"unique"}]}`)
	if strings.Contains(r.Text(), "SECRET") {
		t.Error("the client's value was echoed")
	}
	// 1 and 1.0 are one number, as in JSON Schema.
	r = srv.Do(jsonReq("POST", "/b?price=1", strings.Replace(strictOK, `"scores":[1,2.5]`, `"scores":[2.5,1,1.0]`, 1)))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.scores[2]: repeats an earlier item","errors":[{"location":"body.scores[2]","message":"repeats an earlier item","rule":"unique"}]}`)
	r = srv.Do(jsonReq("POST", "/b?price=1", strings.Replace(strictOK, `"refs":["123e4567-e89b-12d3-a456-426614174000"]`, `"refs":["123e4567-e89b-12d3-a456-426614174000","123E4567-E89B-12D3-A456-426614174000"]`, 1)))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.refs[1]: repeats an earlier item","errors":[{"location":"body.refs[1]","message":"repeats an earlier item","rule":"unique"}]}`)
	if r := srv.Do(jsonReq("POST", "/b?price=1&tags=a&tags=A&tags=b", strictOK)); r.Status != 200 {
		t.Fatalf("strings differing in case are different: %d %s", r.Status, r.Text())
	}
}

func TestAUniqueListLongerThanSixteenItemsIsComparedThroughASetAndFindsTheSameRepeat(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[StrictIn]) })
	long := make([]string, 0, 40)
	for i := 0; i < 39; i++ {
		long = append(long, strconv.Itoa(i))
	}
	ok := `[` + strings.Join(long, ",") + `]`
	body := func(picks string) bitetest.Request {
		return jsonReq("POST", "/b?price=1", strings.Replace(strictOK, `"picks":[3,1,2]`, `"picks":`+picks, 1))
	}
	if r := srv.Do(body(ok)); r.Status != 200 {
		t.Fatalf("39 distinct numbers: %d %s", r.Status, r.Text())
	}
	r := srv.Do(body(`[` + strings.Join(long, ",") + `,17]`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.picks[39]: repeats an earlier item","errors":[{"location":"body.picks[39]","message":"repeats an earlier item","rule":"unique"}]}`)
}

func TestAnItemThatDidNotDecodeIsNotComparedSoAZeroIsNotAFalseRepeat(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/b", echo[StrictIn]) })
	r := srv.Do(jsonReq("POST", "/b?price=1", strings.Replace(strictOK, `"picks":[3,1,2]`, `"picks":["x","y"]`, 1)))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.picks[0]: expected an integer (and 1 more)","errors":[`+
		`{"location":"body.picks[0]","message":"expected an integer","rule":"type"},`+
		`{"location":"body.picks[1]","message":"expected an integer","rule":"type"}]}`)
}

func TestAMapOutsideItsMembersBoundIs400AndTheMembersPastTheMaxAreNotStored(t *testing.T) {
	type in struct {
		Body Settings `validate:"min=1,max=2"`
	}
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/b", func(_ context.Context, in in) (struct{ N int }, error) { return struct{ N int }{len(in.Body)}, nil })
	})
	wantProblem(t, srv.Do(jsonReq("POST", "/b", `{}`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body: must have between 1 and 2 members","errors":[{"location":"body","message":"must have between 1 and 2 members","rule":"members","min":1,"max":2}]}`)
	big := new(strings.Builder)
	big.WriteString(`{`)
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(big, `"k%d":"v",`, i)
	}
	big.WriteString(`"z":"v"}`)
	wantProblem(t, srv.Do(jsonReq("POST", "/b", big.String())), 400,
		`{"title":"Bad Request","status":400,"detail":"body: must have between 1 and 2 members","errors":[{"location":"body","message":"must have between 1 and 2 members","rule":"members","min":1,"max":2}]}`)
	if r := srv.Do(jsonReq("POST", "/b", `{"a":"1","b":"2"}`)); r.Status != 200 || !strings.Contains(r.Text(), `"N":2`) && !strings.Contains(r.Text(), `"n":2`) {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestTheAPIDocumentStatesExclusiveBoundsMultipleOfUniqueItemsAndMemberCounts(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/b", echo[StrictIn])
	})
	doc := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
	for _, want := range []string{
		`"exclusiveMinimum":0`, `"exclusiveMaximum":1`, `"maximum":1000`, `"multipleOf":0.01`, `"multipleOf":5`, `"multipleOf":2`,
		`"uniqueItems":true`, `"minProperties":1`, `"maxProperties":2`, `"minItems":1`, `"maxItems":40`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %s", want)
		}
	}
	var d struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name   string
				Schema map[string]any
			}
		}
	}
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatal(err)
	}
	for _, p := range d.Paths["/b"]["post"].Parameters {
		switch p.Name {
		case "price":
			if p.Schema["exclusiveMinimum"] != float64(0) || p.Schema["minimum"] != nil {
				t.Errorf("a Price parameter states exclusiveMinimum and no minimum: %v", p.Schema)
			}
		case "tags":
			if p.Schema["uniqueItems"] != true || p.Schema["minItems"] != nil {
				t.Errorf("a Handles parameter states uniqueItems and no item bound: %v", p.Schema)
			}
		}
	}
}

// ---- Invalid by the field's address (decision D3 of the readable API) ----

type invPaging struct {
	Limit int `query:"limit"`
}

type invIn struct {
	invPaging
	ID    int64  `path:"id"`
	Token string `header:"X-Token"`
	Body  struct {
		Start, End int
		Ship       struct{ City string }
		Lines      []struct{ Qty int }
	}
}

// invWhich names the field each request asks Validate to find wrong.
var invWhich = map[string]func(in *invIn) error{
	"id":    func(in *invIn) error { return bites.Invalid(&in.ID, "is %s", "taken") },
	"limit": func(in *invIn) error { return bites.Invalid(&in.Limit, "too many") },
	"token": func(in *invIn) error { return bites.Invalid(&in.Token, "expired") },
	"end":   func(in *invIn) error { return bites.Invalid(&in.Body.End, "must be after body.start") },
	"city":  func(in *invIn) error { return bites.Invalid(&in.Body.Ship.City, "unserved") },
	"body":  func(in *invIn) error { return bites.Invalid(&in.Body, "is incoherent") },
	"qty":   func(in *invIn) error { return bites.Invalid(&in.Body.Lines[1].Qty, "is %d", in.Body.Lines[1].Qty) },
	"two": func(in *invIn) error {
		return errors.Join(bites.Invalid(&in.Body.Start, "a"), bites.Invalid(&in.Body.End, "b"))
	},
	"copy": func(in *invIn) error { c := *in; return bites.Invalid(&c.Body.End, "lost") },
}

func (in *invIn) Validate() error { return invWhich[in.Token](in) }

func invServer(t *testing.T) (*bitetest.Client, *logBuf) {
	return startLogged(t, func(app *bites.App) {
		app.Public().Post("/o/{id}", func(context.Context, invIn) (bites.NoContent, error) { return bites.NoContent{}, nil })
	})
}

func invReq(which string) bitetest.Request {
	r := jsonReq("POST", "/o/1?limit=5", `{"start":1,"end":2,"ship":{"city":"x"},"lines":[{"qty":1},{"qty":7}]}`)
	r.Header["X-Token"] = []string{which}
	return r
}

func TestInvalidGivenAFieldsAddressIsA400AtThatFieldsWireLocation(t *testing.T) {
	srv, _ := invServer(t)
	for which, want := range map[string]struct{ loc, detail string }{
		"id":    {`{"location":"path.id","message":"is taken"}`, "path.id: is taken"},
		"limit": {`{"location":"query.limit","message":"too many"}`, "query.limit: too many"},
		"token": {`{"location":"header.X-Token","message":"expired"}`, "header.X-Token: expired"},
		"end":   {`{"location":"body.end","message":"must be after body.start"}`, "body.end: must be after body.start"},
		"city":  {`{"location":"body.ship.city","message":"unserved"}`, "body.ship.city: unserved"},
		"body":  {`{"location":"body","message":"is incoherent"}`, "body: is incoherent"},
		"qty":   {`{"location":"body.lines[1].qty","message":"is 7"}`, "body.lines[1].qty: is 7"},
		"two":   {`{"location":"body.start","message":"a"},{"location":"body.end","message":"b"}`, "body.start: a (and 1 more)"},
	} {
		wantProblem(t, srv.Do(invReq(which)), 400, `{"title":"Bad Request","status":400,"detail":"`+want.detail+`","errors":[`+want.loc+`]}`)
	}
}

func TestInvalidGivenAnAddressOutsideTheInputIsA500ThatLogsToUseInvalidAt(t *testing.T) {
	srv, lb := invServer(t)
	r := srv.Do(invReq("copy"))
	if r.Status != 500 || strings.Contains(r.Text(), "lost") {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if log := lb.String(); !strings.Contains(log, "is not a field of the route's Input (lost)") || !strings.Contains(log, "InvalidAt") {
		t.Fatalf("the log does not say to use InvalidAt:\n%s", log)
	}
}

func TestInvalidFromAHandlerHoldingACopyIsA500AndInvalidAtFromItIsA400(t *testing.T) {
	srv, _ := startLogged(t, func(app *bites.App) {
		app.Public().Get("/h", func(_ context.Context, in struct {
			Q string `query:"q"`
		}) (bites.NoContent, error) {
			if in.Q == "at" {
				return bites.NoContent{}, bites.InvalidAt("query.q", "names no %s", "thing")
			}
			return bites.NoContent{}, bites.Invalid(&in.Q, "names nothing")
		})
	})
	wantProblem(t, srv.Do(req("GET", "/h?q=at")), 400, `{"title":"Bad Request","status":400,"detail":"query.q: names no thing","errors":[{"location":"query.q","message":"names no thing"}]}`)
	if r := srv.Do(req("GET", "/h?q=x")); r.Status != 500 {
		t.Fatalf("an Invalid a handler gives is not located: %d %s", r.Status, r.Text())
	}
}

func TestAnInvalidAtLocationTheRouteLacksIsStillThe400ButLogsAMistakeThatFailsTheTest(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Get("/h", func(_ context.Context, in struct {
		Q string `query:"q"`
	}) (bites.NoContent, error) {
		return bites.NoContent{}, bites.InvalidAt("query.qq", "names no thing")
	})
	c := bitetest.New(t, app)
	c.ExpectMistake("InvalidAt was given a location the route's Input does not have")
	wantProblem(t, c.Do(req("GET", "/h?q=a")), 400, `{"title":"Bad Request","status":400,"detail":"query.qq: names no thing","errors":[{"location":"query.qq","message":"names no thing"}]}`)
}

func TestInvalidAtLocationsThatTheInputHasAreNeverAMistake(t *testing.T) {
	type in struct {
		ID   int64    `path:"id"`
		Tags []string `query:"tags"`
		Auth string   `header:"X-Token"`
		Body struct {
			Items []struct{ ProductID int64 }
			Meta  map[string]struct{ N int }
			Ship  struct{ City string }
		}
	}
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Post("/o/{id}", func(context.Context, in) (bites.NoContent, error) {
		return bites.NoContent{}, errors.Join(
			bites.InvalidAt("path.id", "a"), bites.InvalidAt("query.tags", "b"), bites.InvalidAt("query.tags[1]", "c"),
			bites.InvalidAt("header.x-token", "d"), bites.InvalidAt("body", "e"), bites.InvalidAt("body.items[3].product_id", "f"),
			bites.InvalidAt("body.items[3]", "g"), bites.InvalidAt("body.meta.anything.n", "h"), bites.InvalidAt("body.ship.city", "i"),
		)
	})
	c := bitetest.New(t, app)
	rq := jsonReq("POST", "/o/1?tags=a", `{"items":[],"meta":{},"ship":{"city":"x"}}`)
	rq.Header["X-Token"] = []string{"t"}
	r := c.Do(rq)
	if r.Status != 400 || strings.Count(r.Text(), `"location"`) != 9 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestInvalidFromAHandlerIsA500AndLogsAMistakeThatFailsTheTest(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Get("/h", func(_ context.Context, in struct {
		Q string `query:"q"`
	}) (bites.NoContent, error) {
		return bites.NoContent{}, bites.Invalid(&in.Q, "names nothing")
	})
	c := bitetest.New(t, app)
	c.ExpectMistake("is not a field of the route's Input")
	c.Get("/h?q=x").Expect(500)
}

// ---- a rule on a located error of the application's own (ADR 0012) ----

type skuOrder struct {
	Body struct {
		SKU string
		Qty int
	}
}

func (in *skuOrder) Validate() error {
	if in.Body.Qty == 13 {
		return bites.Invalid(&in.Body.Qty, "is unlucky").WithRule("unlucky_qty")
	}
	return nil
}

func TestAnInvalidAtWithARuleCarriesItAsTheRuleMemberOfItsEntry(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/sku", func(context.Context, struct{}) (struct{}, error) {
			return struct{}{}, errors.Join(
				bites.InvalidAt("query.sku", "no such product").WithRule("unknown_sku"),
				bites.InvalidAt("query.q", "is bad"))
		})
	})
	wantProblem(t, srv.Do(req("GET", "/sku")), 400, `{"title":"Bad Request","status":400,"detail":"query.sku: no such product (and 1 more)","errors":[`+
		`{"location":"query.sku","message":"no such product","rule":"unknown_sku"},`+
		`{"location":"query.q","message":"is bad"}]}`)
}

func TestAnInvalidWithARuleFromValidateIsLocatedByItsFieldAndKeepsTheRule(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/o", echo[skuOrder]) })
	wantProblem(t, srv.Do(jsonReq("POST", "/o", `{"sku":"a","qty":13}`)), 400,
		`{"title":"Bad Request","status":400,"detail":"body.qty: is unlucky","errors":[{"location":"body.qty","message":"is unlucky","rule":"unlucky_qty"}]}`)
}

func TestWithRuleReturnsACopyAndTheOriginalKeepsItsRule(t *testing.T) {
	base := bites.InvalidAt("body.x", "bad")
	ruled := base.WithRule("first").WithRule("second")
	if base.Rule != "" || ruled.Rule != "second" || ruled.Location != "body.x" {
		t.Fatalf("base %q, ruled %q at %q", base.Rule, ruled.Rule, ruled.Location)
	}
}

func TestWithRulePanicIsNotARegistrationError(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic")
		}
		if _, ok := r.(*bites.RegistrationError); ok {
			t.Fatalf("WithRule panicked with *RegistrationError at runtime: %v", r)
		}
	}()
	bites.InvalidAt("body.x", "bad").WithRule("Bad Rule")
}

//go:noinline
func growStack(depth int) int {
	var buf [2048]byte
	buf[0] = byte(depth)
	if depth <= 0 {
		return int(buf[0])
	}
	return int(buf[0]) + growStack(depth-1)
}

type stackGrowIn struct {
	Body struct {
		A int `json:"a"`
		B int `json:"b"`
		C int `json:"c"`
	}
}

func (in *stackGrowIn) Validate() error {
	e1 := bites.Invalid(&in.Body.A, "bad a")
	_ = growStack(2) // grow stack from ~2 KiB -> 8 KiB
	e2 := bites.Invalid(&in.Body.B, "bad b")
	_ = growStack(12) // grow stack again -> 32+ KiB
	e3 := bites.Invalid(&in.Body.C, "bad c")
	return errors.Join(e1, e2, e3)
}

func TestAnInvalidAcrossMultipleStackGrowthsInValidateIsStillLocatedAs400(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/grow", echo[stackGrowIn])
	})
	// Run each request on a fresh connection/goroutine so its stack starts small and grows twice
	// during Validate().
	r := srv.Do(jsonReq("POST", "/grow", `{"a":1,"b":2,"c":3}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.a: bad a (and 2 more)","errors":[`+
		`{"location":"body.a","message":"bad a"},`+
		`{"location":"body.b","message":"bad b"},`+
		`{"location":"body.c","message":"bad c"}]}`)
}

type optBodyAndSliceIn struct {
	Tags []string `query:"tags"`
	Body bites.Opt[struct {
		Pair [2]string `json:"pair"`
	}]
}

func (in *optBodyAndSliceIn) Validate() error {
	var errs []error
	if len(in.Tags) > 1 {
		errs = append(errs, bites.Invalid(&in.Tags[1], "bad tag"))
	}
	if b, ok := in.Body.Get(); ok {
		_ = b
		errs = append(errs, bites.Invalid(&in.Body, "bad whole body"))
	}
	return errors.Join(errs...)
}

func TestInvalidLocatesOptBodyAndQuerySliceElementsAndRefusesOptOptBody(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/opt", echo[optBodyAndSliceIn])
	})
	r := srv.Do(jsonReq("POST", "/opt?tags=ok&tags=bad", `{"pair":["a","b"]}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.tags[1]: bad tag (and 1 more)","errors":[`+
		`{"location":"query.tags[1]","message":"bad tag"},`+
		`{"location":"body","message":"bad whole body"}]}`)
	// Zero-byte chunked body leaves Opt[Body] unset instead of failing JSON syntax.
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	fmt.Fprint(c, "POST /opt?tags=ok HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n")
	if cr := srv.ReadResponse(c, false); cr.Status != 200 {
		t.Fatalf("0-byte chunked Opt[Body]: %d %s", cr.Status, cr.Text())
	}
	// Opt[Opt[T]] on Body is refused at Check.
	app := bites.New(bites.Options{})
	app.Public().Post("/bad", func(context.Context, struct {
		Body bites.Opt[bites.Opt[struct{ A int }]]
	}) (struct{}, error) {
		return struct{}{}, nil
	})
	if err := app.Check(); err == nil {
		t.Fatal("expected Opt[Opt[T]] Body to be refused")
	}
}

type recursiveFilterNode struct {
	Field string                `json:"field"`
	And   []recursiveFilterNode `json:"and"`
	Or    []recursiveFilterNode `json:"or"`
	Not   []recursiveFilterNode `json:"not"`
	Else  []recursiveFilterNode `json:"else"`
}

type recursiveFilterIn struct {
	Body recursiveFilterNode
}

func (in *recursiveFilterIn) Validate() error {
	if len(in.Body.And) > 0 && len(in.Body.And[0].Or) > 1 && in.Body.And[0].Or[1].Field == "" {
		return bites.Invalid(&in.Body.And[0].Or[1].Field, "field is required")
	}
	return nil
}

func TestRecursiveValidatedInputRegistersFastAndLocatesDeepNestedFields(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/filter", echo[recursiveFilterIn])
	})
	body := `{"field":"root","and":[{"field":"a","and":[],"or":[{"field":"ok","and":[],"or":[],"not":[],"else":[]},{"field":"","and":[],"or":[],"not":[],"else":[]}],"not":[],"else":[]}],"or":[],"not":[],"else":[]}`
	r := srv.Do(jsonReq("POST", "/filter", body))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.and[0].or[1].field: field is required","errors":[{"location":"body.and[0].or[1].field","message":"field is required"}]}`)
}

func BenchmarkCheckRecursiveValidatedInput(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		app := bites.New(bites.Options{})
		app.Public().Post("/filter", echo[recursiveFilterIn])
		if err := app.Check(); err != nil {
			b.Fatal(err)
		}
	}
}

// Invalid locates a field through any address inside the Input, not only the scalar ones.

type spotPaging struct {
	Limit int `query:"limit" default:"10"`
	Page  int `query:"page" default:"1"`
}

type SpotPick struct {
	spotWhich
	spotPaging
	Tags []string            `query:"tags,comma"`
	More bites.Opt[[]string] `query:"more,comma"`
	Form struct{ Name string }
}

type spotWhich struct {
	Which string `query:"which"`
}

func (in *SpotPick) Validate() error {
	switch in.Which {
	case "tags":
		return bites.Invalid(&in.Tags[1], "bad")
	case "more":
		v, _ := in.More.Get()
		return bites.Invalid(&v[1], "bad")
	case "paging":
		return bites.Invalid(&in.spotPaging, "bad")
	case "form":
		return bites.Invalid(&in.Form, "bad")
	}
	return nil
}

type SpotBytes struct{ Body []byte }

func (in *SpotBytes) Validate() error { return bites.Invalid(&in.Body, "bad") }

type spotPayload struct{ Name string }

type SpotRaw struct{ Body bites.Raw[spotPayload] }

func (in *SpotRaw) Validate() error { return bites.Invalid(&in.Body, "bad") }

func TestInvalidOnTheFormAByteBodyARawBodyAnElementOfACommaListAndAnEmbeddedSectionIsA400AtItsLocation(t *testing.T) {
	c := start(t, func(app *bites.App) {
		app.Public().Post("/pick", func(_ context.Context, _ SpotPick) (bites.NoContent, error) { return bites.NoContent{}, nil })
		app.Public().Post("/bytes", func(_ context.Context, _ SpotBytes) (bites.NoContent, error) { return bites.NoContent{}, nil })
		app.Public().Post("/raw", func(_ context.Context, _ SpotRaw) (bites.NoContent, error) { return bites.NoContent{}, nil })
	})
	form := func(target string) bitetest.Request {
		return bitetest.Request{Method: "POST", Target: target, Body: []byte("name=a"), Header: map[string][]string{"Content-Type": {"application/x-www-form-urlencoded"}}}
	}
	for which, loc := range map[string]string{"tags": "query.tags[1]", "more": "query.more[1]", "paging": "query", "form": "form"} {
		c.Do(form("/pick?which=" + which + "&tags=a,b&more=a,b")).Expect(400).ExpectInvalid(loc)
	}
	c.Do(bitetest.Request{Method: "POST", Target: "/bytes", Body: []byte("x")}).Expect(400).ExpectInvalid("body")
	c.Do(jsonReq("POST", "/raw", `{"name":"a"}`)).Expect(400).ExpectInvalid("body")
}

type typedNil struct {
	N int `query:"n"`
}

func (*typedNil) Validate() error {
	var e *bites.FieldError
	return e
}

type typedNilJoined struct {
	N int `query:"n"`
}

func (in *typedNilJoined) Validate() error {
	var e *bites.FieldError
	if in.N == 1 {
		return errors.Join(e, bites.Invalid(&in.N, "bad"))
	}
	return errors.Join(e, e)
}

func TestAValidateThatReturnsATypedNilFieldErrorIsNoError(t *testing.T) {
	c := start(t, func(app *bites.App) {
		app.Public().Get("/nil", func(_ context.Context, _ typedNil) (bites.NoContent, error) { return bites.NoContent{}, nil })
		app.Public().Get("/joined", func(_ context.Context, _ typedNilJoined) (bites.NoContent, error) { return bites.NoContent{}, nil })
	})
	c.Get("/nil?n=1").Expect(204)
	c.Get("/joined?n=2").Expect(204)
	c.Get("/joined?n=1").Expect(400).ExpectInvalid("query.n")
}
