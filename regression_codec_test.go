package bites_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

type longNames struct {
	Long string `header:"X-Very-Long-Company-Specific-Correlation-Identifier-For-The-Whole-Request-Chain"`
	One  string `header:"X-One"`
}

const longHeader = "x-very-long-company-specific-correlation-identifier-for-the-whole-request-chain"

func TestAHeaderWithANameLongerThan64BytesIsRead(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/h", echo[longNames]) })
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/h", Header: map[string][]string{longHeader: {"abc"}, "x-one": {"1"}, strings.Repeat("y", 100): {"no"}}})
	if r.Status != 200 || !strings.Contains(string(r.Body), "abc") {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
}

type charsetNamed struct {
	Body struct{ Name string }
}

func TestALongVendorMediaTypeIsJSONAndACharsetOtherThanUTF8IsA415(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/n", echo[charsetNamed]) })
	send := func(ct string) *bitetest.Response {
		return srv.Do(bitetest.Request{Method: "POST", Target: "/n", Header: map[string][]string{"content-type": {ct}}, Body: []byte(`{"name":"a"}`)})
	}
	long := "application/vnd." + strings.Repeat("company.", 12) + "resource.v1+json"
	for _, ct := range []string{long, strings.ToUpper(long), "application/json; charset=UTF-8", `application/json;charset="utf-8"; x=1`} {
		if r := send(ct); r.Status != 200 {
			t.Errorf("%s: %d %s", ct, r.Status, r.Body)
		}
	}
	for _, ct := range []string{"application/json; charset=utf-16", "application/json; x=1; Charset=iso-8859-1", long + "; charset=utf-16"} {
		wantProblemContains(t, send(ct), 415, "the body must be encoded as UTF-8, not ")
	}
	wantProblemContains(t, send("text/"+strings.Repeat("a", 100)), 415, "the body must be sent as application/json")
}

func wantProblemContains(t *testing.T, r *bitetest.Response, status int, want string) {
	t.Helper()
	if r.Status != status || !strings.Contains(string(r.Body), want) {
		t.Errorf("%d %s, want %d with %q", r.Status, r.Body, status, want)
	}
}

type unsignedInput struct {
	Port uint16   `query:"port" validate:"min=1,max=1000"`
	Pick []uint16 `query:"pick" validate:"dive,oneof=1 2"`
	Big  uint64   `query:"big" validate:"min=2" default:"5"`
	Step uint     `query:"step" validate:"multipleof=4"`
}

func unsigned(_ context.Context, in unsignedInput) (string, error) { return "ok", nil }

func TestAnUnsignedQueryValueIsHeldToItsRulesAndTheDocumentStatesThem(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/u", unsigned)
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "u", Version: "1"})
	})
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/u?port=8&pick=1&step=8&big=18446744073709551615"}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/u?port=1001&pick=3&big=1&step=6"}), 400,
		`{"title":"Bad Request","status":400,"errors":[`+
			`{"location":"query.port","message":"expected an integer between 1 and 1000","rule":"range","min":1,"max":1000},`+
			`{"location":"query.pick[0]","message":"expected one of: 1, 2","rule":"values"},`+
			`{"location":"query.big","message":"expected an integer of at least 2","rule":"range","min":2},`+
			`{"location":"query.step","message":"expected a multiple of 4","rule":"multiple","multiple":4}]}`)
	doc := string(srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Body)
	for _, want := range []string{`"maximum":1000`, `"minimum":1`, `"multipleOf":4`, `"minimum":2`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %s: %s", want, doc)
		}
	}
}

type schemaField struct{ S bites.JSONSchema }

func TestAStructHoldingAJSONSchemaValueIsNotTakenForARuleMethod(t *testing.T) {
	start(t, func(app *bites.App) { app.Public().Get("/s", out[schemaField]) })
}
