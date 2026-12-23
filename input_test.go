package bites_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/testuuid"
)

func req(method, target string) bitetest.Request {
	return bitetest.Request{Method: method, Target: target}
}

func jsonReq(method, target, body string) bitetest.Request {
	return bitetest.Request{Method: method, Target: target, Body: []byte(body), Header: map[string][]string{"Content-Type": {"application/json"}}}
}

type rawEcho struct {
	Any   json.RawMessage
	Typed bites.RawJSON[struct{ Bold bool }]
}

func TestARawMessageAndARawJSONTakeNullOverHTTPAndAreEchoedUnchanged(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Public().Post("/echo", func(_ context.Context, in struct{ Body rawEcho }) (rawEcho, error) { return in.Body, nil })
	})
	for _, body := range []string{`{"any":null,"typed":null}`, `{"any":{"a":[1]},"typed":{"bold":true}}`} {
		if r := srv.Do(jsonReq("POST", "/echo", body)); r.Status != 200 || r.Text() != body {
			t.Errorf("%s: %d %s", body, r.Status, r.Text())
		}
	}
	if r := srv.Do(jsonReq("POST", "/echo", `{"any":1,"typed":null,"extra":null}`)); r.Status != 400 {
		t.Errorf("an unknown member that is null: %d %s", r.Status, r.Text())
	}
}

func wantProblem(t *testing.T, r *bitetest.Response, status int, body string) {
	t.Helper()
	if r.Status != status || r.Get("content-type") != "application/problem+json" || r.Text() != body {
		t.Fatalf("got %d %s %s\nwant %d %s", r.Status, r.Get("content-type"), r.Text(), status, body)
	}
}

// echo returns its whole Input as JSON, so a test sees what was decoded.
func echo[In any](_ context.Context, in In) (In, error) { return in, nil }

type Search struct {
	Q        string               `query:"q"`
	Page     int                  `query:"page"`
	PageSize bites.Opt[int]       `query:"page_size"`
	Tags     []string             `query:"tags"`
	Ids      bites.Opt[[]int]     `query:"ids"`
	Since    bites.Opt[time.Time] `query:"since"`
	Ref      bites.Opt[uuid.UUID] `query:"ref"`
	Sort     bites.Opt[Order]     `query:"sort" validate:"oneof=asc desc"`
}

type Order string

func TestQueryValuesAreDecodedByTheTypeOfTheirField(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/search", echo[Search]) })
	r := srv.Do(req("GET", "/search?q=caf%C3%A9+au+lait&page=2&tags=a&tags=b%20c&ids=1&ids=2&since=2026-01-02T03:04:05%2B07:00&ref=6ba7b810-9dad-11d1-80b4-00c04fd430c8&sort=desc&page_size=10"))
	want := `{"q":"café au lait","page":2,"page_size":10,"tags":["a","b c"],"ids":[1,2],"since":"2026-01-02T03:04:05+07:00","ref":"6ba7b810-9dad-11d1-80b4-00c04fd430c8","sort":"desc"}`
	if r.Status != 200 || r.Text() != want {
		t.Fatalf("%d %s\nwant %s", r.Status, r.Text(), want)
	}
}

func TestEveryInputMistakeIsListedInOneAnswerWithWireNames(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/search", echo[Search]) })
	r := srv.Do(req("GET", "/search?page=x&page_size=&sort=up&since=2026-01-02&tags=a&ids=1&ids=z&q=a&q=b"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.page: expected an integer (and 5 more)","errors":[`+
		`{"location":"query.page","message":"expected an integer","rule":"type"},`+
		`{"location":"query.page_size","message":"expected an integer","rule":"type"},`+
		`{"location":"query.sort","message":"expected one of: asc, desc","rule":"values"},`+
		`{"location":"query.since","message":"expected an RFC 3339 time with an offset","rule":"type"},`+
		`{"location":"query.ids[1]","message":"expected an integer","rule":"type"},`+
		`{"location":"query.q","message":"sent more than once"}]}`)
}

func TestAMissingRequiredQueryFieldIsRequiredAndAMissingOptionalOneIsNot(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/search", echo[Search]) })
	r := srv.Do(req("GET", "/search"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.q: required (and 2 more)","errors":[`+
		`{"location":"query.q","message":"required","rule":"required"},{"location":"query.page","message":"required","rule":"required"},{"location":"query.tags","message":"required","rule":"required"}]}`)
}

func TestAListOfInputErrorsStopsAtTwentyAndSaysItWasTruncated(t *testing.T) {
	type many struct {
		Body []struct{ N int }
	}
	srv := start(t, func(app *bites.App) { app.Public().Post("/many", echo[many]) })
	items := strings.Repeat(`{"N":"x"},`, 30)
	r := srv.Do(jsonReq("POST", "/many", "["+strings.TrimSuffix(items, ",")+"]"))
	if r.Status != 400 || !strings.HasSuffix(r.Text(), `],"truncated":true}`) || strings.Count(r.Text(), `"location"`) != 20 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestTwentyUnknownQueryKeysAreListedWholeAndOneMoreSaysTheListWasTruncated(t *testing.T) {
	type in struct {
		Page bites.Opt[int] `query:"page"`
	}
	srv := start(t, func(app *bites.App) { app.Public().Get("/q", echo[in]) })
	for n, truncated := range map[int]bool{20: false, 21: true, 500: true} {
		r := srv.Do(req("GET", "/q?"+strings.Repeat("a&", n)+"page=1"))
		if r.Status != 400 || strings.Count(r.Text(), `"location"`) != 20 || strings.Contains(r.Text(), `"truncated":true`) != truncated {
			t.Errorf("%d unknown keys: %d %s", n, r.Status, r.Text())
		}
	}
}

func TestPathQueryAndBodyErrorsShareTheCapAndComeInSectionOrder(t *testing.T) {
	type in struct {
		ID   int64 `path:"id"`
		Page int   `query:"page"`
		Body struct{ Items []struct{ Qty int } }
	}
	srv := start(t, func(app *bites.App) { app.Public().Post("/o/{id}", echo[in]) })
	r := srv.Do(jsonReq("POST", "/o/z?page=q", `{"items":[{"qty":1},{"qty":"x"}]}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"path.id: expected an integer (and 2 more)","errors":[`+
		`{"location":"path.id","message":"expected an integer","rule":"type"},`+
		`{"location":"query.page","message":"expected an integer","rule":"type"},`+
		`{"location":"body.items[1].qty","message":"expected an integer","rule":"type"}]}`)
}

func TestAPathParamIsPercentDecodedAndABadEscapeIsA400(t *testing.T) {
	type in struct {
		Name string `path:"name"`
	}
	srv := start(t, func(app *bites.App) { app.Public().Get("/f/{name}", echo[in]) })
	r := srv.Do(req("GET", "/f/a%2Fb+c"))
	if r.Text() != `{"name":"a/b+c"}` {
		t.Fatalf("%s", r.Text())
	}
	wantProblem(t, srv.Do(req("GET", "/f/a%zz")), 400, `{"title":"Bad Request","status":400,"detail":"path.name: expected a valid percent-encoded value","errors":[{"location":"path.name","message":"expected a valid percent-encoded value"}]}`)
}

func TestARestWildcardIsOneStringWithItsSlashes(t *testing.T) {
	type in struct {
		Rest string `path:"rest"`
	}
	srv := start(t, func(app *bites.App) { app.Public().Get("/static/{rest...}", echo[in]) })
	if r := srv.Do(req("GET", "/static/a/b/c.txt")); r.Text() != `{"rest":"a/b/c.txt"}` {
		t.Fatalf("%s", r.Text())
	}
}

func TestHeadersAreMatchedByTheirCanonicalNameInAnyCase(t *testing.T) {
	type in struct {
		RequestID   string            `header:"Request-Id"`
		IfNoneMatch bites.Opt[string] `header:"If-None-Match"`
		Accept      []string          `header:"Accept"`
	}
	srv := start(t, func(app *bites.App) { app.Public().Get("/h", echo[in]) })
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/h", Header: map[string][]string{"x-ignored": {"1"}, "REQUEST-id": {" abc "}}})
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"header.Accept: required","errors":[{"location":"header.Accept","message":"required","rule":"required"}]}`)
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/h", Header: map[string][]string{"Request-Id": {" abc "}, "if-none-match": {`"v1"`}, "Accept": {"text/html"}}})
	if want := `{"request_id":"abc","if_none_match":"\"v1\"","accept":["text/html"]}`; r.Text() != want {
		t.Fatalf("%s\nwant %s", r.Text(), want)
	}
}

func TestAHeaderFieldXAPIKeyIsReadFromXAPIKeyAndItsErrorIsLocatedThere(t *testing.T) {
	type in struct {
		XAPIKey string `header:"X-Api-Key"`
	}
	srv := start(t, func(app *bites.App) { app.Public().Get("/k", echo[in]) })
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/k"})
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"header.X-Api-Key: required","errors":[{"location":"header.X-Api-Key","message":"required","rule":"required"}]}`)
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/k", Header: map[string][]string{"X-API-Key": {"k1"}}})
	if want := `{"xapi_key":"k1"}`; r.Text() != want {
		t.Fatalf("%s\nwant %s", r.Text(), want)
	}
}

func TestACookieIsReadByNameAndARepeatedOneTakesTheFirst(t *testing.T) {
	type in struct {
		SessionID string            `cookie:"session_id"`
		Theme     bites.Opt[string] `cookie:"theme"`
	}
	srv := start(t, func(app *bites.App) { app.Public().Get("/c", echo[in]) })
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/c", Header: map[string][]string{"Cookie": {`theme="dark"; session_id=s1; other=1`}}})
	if want := `{"session_id":"s1","theme":"dark"}`; r.Text() != want {
		t.Fatalf("%s", r.Text())
	}
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/c", Header: map[string][]string{"Cookie": {`session_id=a; session_id=b`}}})
	if want := `{"session_id":"a"}`; !strings.HasPrefix(r.Text(), `{"session_id":"a"`) {
		t.Fatalf("%s, want the first value %s", r.Text(), want)
	}
}

func TestTheNamingPolicyOfTheAppRenamesTheBodyAndATagIsReadAsWritten(t *testing.T) {
	type in struct {
		PageSize int `query:"page_size"`
		Body     struct{ FirstName string }
	}
	srv := startWith(t, func(app *bites.App) { app.Public().Post("/n", echo[in]) }, func(o *bites.Options) { o.Naming = bites.CamelCase })
	r := srv.Do(jsonReq("POST", "/n?page_size=3", `{"firstName":"Ada"}`))
	if want := `{"pageSize":3,"body":{"firstName":"Ada"}}`; r.Text() != want {
		t.Fatalf("%s", r.Text())
	}
	if r := srv.Do(jsonReq("POST", "/n?pageSize=3", `{"firstName":"Ada"}`)); r.Status != 400 {
		t.Fatalf("the policy renamed a tagged field: %d %s", r.Status, r.Text())
	}
}

type named struct {
	Page int `query:"$page"`
}

func TestAQueryTagGivesANameNoNamingPolicyProduces(t *testing.T) {
	type in struct{ named }
	srv := start(t, func(app *bites.App) { app.Public().Get("/w", echo[in]) })
	if r := srv.Do(req("GET", "/w?%24page=4")); r.Text() != `{"page":4}` {
		t.Fatalf("%s", r.Text())
	}
}

type Embedded struct {
	Page int `query:"page"`
}

func TestAnEmbeddedStructOfTaggedFieldsIsInlinedIntoTheInput(t *testing.T) {
	type in struct {
		Embedded
		Q string `query:"q"`
	}
	srv := start(t, func(app *bites.App) { app.Public().Get("/e", echo[in]) })
	if r := srv.Do(req("GET", "/e?page=2&q=x")); r.Status != 200 || !strings.Contains(r.Text(), `"page":2`) {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

type filterNames struct {
	Kind string `query:"k"`
}

type pagingNames struct {
	PerPage int `query:"pp"`
}

type bothNamed struct {
	filterNames
	pagingNames
}

type oneNamed struct {
	pagingNames
	Q string `query:"q"`
}

func TestStructsEmbeddedTwoDeepEachNameTheirOwnFieldsByTheirTags(t *testing.T) {
	type in struct{ bothNamed }
	srv := start(t, func(app *bites.App) { app.Public().Get("/b", echo[in]) })
	if r := srv.Do(req("GET", "/b?k=a&pp=5")); r.Text() != `{"kind":"a","per_page":5}` {
		t.Fatalf("%s", r.Text())
	}
}

func TestAnEmbeddedStructsTaggedFieldsSitBesideTheInputsOwn(t *testing.T) {
	type in struct{ oneNamed }
	srv := start(t, func(app *bites.App) { app.Public().Get("/p", echo[in]) })
	if r := srv.Do(req("GET", "/p?pp=2&q=x")); r.Text() != `{"per_page":2,"q":"x"}` {
		t.Fatalf("%s", r.Text())
	}
}

type Create struct {
	Body struct {
		Name  string
		Email bites.Opt[string]
		Bio   bites.Null[string]
		Items []struct{ Sku string }
	}
}

func TestAJSONBodyIsDecodedWithWireNamesAndPresence(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/c", echo[Create]) })
	r := srv.Do(jsonReq("POST", "/c", `{"name":"Ada","bio":null,"items":[{"sku":"a"},{"sku":"b"}]}`))
	if want := `{"body":{"name":"Ada","bio":null,"items":[{"sku":"a"},{"sku":"b"}]}}`; r.Status != 200 || r.Text() != want {
		t.Fatalf("%d %s\nwant %s", r.Status, r.Text(), want)
	}
	r = srv.Do(jsonReq("POST", "/c", `{"name":"Ada","email":"e","bio":"x","items":[],"extra":1}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.extra: unknown field","errors":[{"location":"body.extra","message":"unknown field"}]}`)
	r = srv.Do(jsonReq("POST", "/c", `{"name":"Ada"`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body: unexpected end of JSON at byte 13","errors":[{"location":"body","message":"unexpected end of JSON at byte 13"}]}`)
	r = srv.Do(jsonReq("POST", "/c", `{"name":null,"bio":null,"items":[]}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"body.name: must not be null","errors":[{"location":"body.name","message":"must not be null"}]}`)
}

func TestARouteMayAcceptUnknownMembers(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/c", echo[Create], bites.AcceptUnknownMembers()) })
	if r := srv.Do(jsonReq("POST", "/c", `{"name":"Ada","bio":null,"items":[],"extra":1}`)); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestABodyWithoutAJSONContentTypeIsA415EvenWhenItIsMissing(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/c", echo[Create]) })
	for name, hdr := range map[string]map[string][]string{"none": nil, "text": {"Content-Type": {"text/plain"}}, "form": {"Content-Type": {"application/x-www-form-urlencoded"}}} {
		r := srv.Do(bitetest.Request{Method: "POST", Target: "/c", Body: []byte(`{}`), Header: hdr})
		wantProblem(t, r, 415, `{"title":"Unsupported Media Type","status":415,"detail":"the body must be sent as application/json"}`)
		_ = name
	}
	for _, ct := range []string{"application/json", "Application/JSON; charset=utf-8", "application/vnd.api+json"} {
		r := srv.Do(bitetest.Request{Method: "POST", Target: "/c", Body: []byte(`{"name":"a","bio":null,"items":[]}`), Header: map[string][]string{"Content-Type": {ct}}})
		if r.Status != 200 {
			t.Errorf("%s: %d %s", ct, r.Status, r.Text())
		}
	}
}

func TestARequiredBodyThatIsNotSentIsA400NamingBody(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/c", echo[Create]) })
	wantProblem(t, srv.Do(req("POST", "/c")), 400, `{"title":"Bad Request","status":400,"detail":"body: required","errors":[{"location":"body","message":"required","rule":"required"}]}`)
}

type Restore struct {
	ID   int64 `path:"id"`
	Body bites.Opt[struct {
		Name bites.Opt[string]
		Note string
	}]
}

func restore(_ context.Context, in Restore) (string, error) {
	b, ok := in.Body.Get()
	if !ok {
		return fmt.Sprintf("%d: no body", in.ID), nil
	}
	return fmt.Sprintf("%d: %s %q", in.ID, b.Name.Or("-"), b.Note), nil
}

func TestAnOptBodyThatIsNotSentIsUnsetAndOneThatIsSentIsReadAsAnyBody(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/spaces/{id}/restore", restore) })
	if r := srv.Do(req("POST", "/spaces/7/restore")); r.Status != 200 || r.Text() != `"7: no body"` {
		t.Fatalf("no body: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(jsonReq("POST", "/spaces/7/restore", `{"name":"ops","note":"back"}`)); r.Status != 200 || r.Text() != `"7: ops \"back\""` {
		t.Fatalf("a body: %d %s", r.Status, r.Text())
	}
	// A body that is sent is the contract of a write: its required fields are still required.
	wantProblem(t, srv.Do(jsonReq("POST", "/spaces/7/restore", `{}`)), 400, `{"title":"Bad Request","status":400,"detail":"body.note: required","errors":[{"location":"body.note","message":"required","rule":"required"}]}`)
	wantProblem(t, srv.Do(bitetest.Request{Method: "POST", Target: "/spaces/7/restore", Body: []byte("x")}), 415, `{"title":"Unsupported Media Type","status":415,"detail":"the body must be sent as application/json"}`)
}

func TestTheAPIDocumentSaysAnOptBodyIsNotRequired(t *testing.T) {
	app := bites.New()

	app.Public().Post("/spaces/{id}/restore", restore)
	app.Public().Post("/c", echo[Create])
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	doc, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Paths map[string]map[string]struct {
			RequestBody struct {
				Required bool
				Content  map[string]struct{ Schema map[string]any }
			}
		}
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	rb := d.Paths["/spaces/{id}/restore"]["post"].RequestBody
	if rb.Required || rb.Content["application/json"].Schema == nil {
		t.Fatalf("an Opt body: %+v", rb)
	}
	if !d.Paths["/c"]["post"].RequestBody.Required {
		t.Fatal("a plain body is no longer required")
	}
}

func TestABodyOverTheRoutesLimitIsA413AndTheConnectionCloses(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/c", echo[Create], bites.MaxBody(10)) })
	r := srv.Do(jsonReq("POST", "/c", `{"name":"Ada","bio":null,"items":[]}`))
	wantProblem(t, r, 413, `{"title":"Content Too Large","status":413,"detail":"request body too large: this route reads at most 10 bytes"}`)
}

func TestTheBodyLimitOfTheAppAppliesToEveryRoute(t *testing.T) {
	srv := startWith(t, func(app *bites.App) { app.Public().Post("/c", echo[Create]) }, func(o *bites.Options) { o.Limits = bites.Limits{MaxBody: 10} })
	if r := srv.Do(jsonReq("POST", "/c", `{"name":"Ada","bio":null,"items":[]}`)); r.Status != 413 {
		t.Fatalf("%d", r.Status)
	}
}

func TestAChunkedBodyIsDecodedLikeAnyOther(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/c", echo[Create]) })
	c := srv.Conn("203.0.113.9:1")
	body := `{"name":"Ada","bio":null,"items":[]}`
	fmt.Fprintf(c, "POST /c HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", len(body), body)
	if r := srv.ReadResponse(c, false); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestABytesBodyIsTheRequestAsSentWhateverItsContentType(t *testing.T) {
	type in struct{ Body []byte }
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/b", func(_ context.Context, in in) (bites.Created[int], error) {
			b := append(in.Body, "!!!!!!!!!!"...) // must not write into the text after it
			return bites.Created[int]{Body: len(b), Location: "/b/1"}, nil
		})
	})
	r := srv.Do(nilNoCT("POST", "/b", "hello"))
	if r.Status != 201 || r.Text() != "15" {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if r := srv.Do(req("POST", "/b")); r.Status != 201 || r.Text() != "10" {
		t.Fatalf("an empty []byte body is allowed: %d %s", r.Status, r.Text())
	}
}

func nilNoCT(method, target, body string) bitetest.Request {
	return bitetest.Request{Method: method, Target: target, Body: []byte(body)}
}

func TestRawKeepsTheExactBytesBesideTheDecodedValue(t *testing.T) {
	type payload struct{ Event string }
	type in struct{ Body bites.Raw[payload] }
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/hook", func(_ context.Context, in in) (map[string]string, error) {
			return map[string]string{"event": in.Body.Value.Event, "raw": string(in.Body.Bytes())}, nil
		})
	})
	raw := `{ "event" :"push" }`
	r := srv.Do(jsonReq("POST", "/hook", raw))
	if want := `{"event":"push","raw":"{ \"event\" :\"push\" }"}`; r.Text() != want {
		t.Fatalf("%s", r.Text())
	}
}

func TestPresenceInAPatchBodyTellsAbsentFromNullFromAValue(t *testing.T) {
	type in struct {
		Body struct {
			Nick bites.Opt[bites.Null[string]]
		}
	}
	srv := start(t, func(app *bites.App) {
		app.Public().Patch("/p", func(_ context.Context, in in) (string, error) {
			v, set := in.Body.Nick.Get()
			switch {
			case !set:
				return "leave", nil
			case v.IsNull():
				return "clear", nil
			}
			s, _ := v.Get()
			return "set " + s, nil
		})
	})
	for body, want := range map[string]string{`{}`: `"leave"`, `{"nick":null}`: `"clear"`, `{"nick":"z"}`: `"set z"`} {
		if r := srv.Do(jsonReq("PATCH", "/p", body)); r.Text() != want {
			t.Errorf("%s: %s, want %s", body, r.Text(), want)
		}
	}
}

func TestAStringInAnInputOutlivesItsRequest(t *testing.T) {
	type in struct {
		Name string `query:"name"`
		Body struct{ Note string }
	}
	var kept []string
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/k", func(_ context.Context, in in) (struct{}, error) {
			kept = append(kept, in.Name, in.Body.Note)
			return struct{}{}, nil
		})
	})
	for i := range 50 {
		srv.Do(jsonReq("POST", fmt.Sprintf("/k?name=n%d", i), fmt.Sprintf(`{"note":"note %d é"}`, i)))
	}
	for i := range 50 {
		if kept[2*i] != fmt.Sprintf("n%d", i) || kept[2*i+1] != fmt.Sprintf("note %d é", i) {
			t.Fatalf("request %d: %q %q", i, kept[2*i], kept[2*i+1])
		}
	}
}

type selfList struct {
	Body struct {
		A struct{ A struct{ Pals []string } }
	}
}

// The connection's goroutine starts with a small stack, which grows while the first requests are
// decoded; a pointer to the Input carried as a uintptr across that move named the old stack, and
// this list came back nil with a 500 for about six requests in nine (unsafe.go, noescape).
func TestAListNestedInTheBodyIsDecodedWhileTheConnectionsStackGrows(t *testing.T) {
	for range 5 {
		srv := start(t, func(app *bites.App) { app.Public().Post("/p", echo[selfList]) })
		for range 3 {
			r := srv.Do(jsonReq("POST", "/p", `{"a":{"a":{"pals":["x","y"]}}}`))
			if r.Status != 200 || r.Text() != `{"body":{"a":{"a":{"pals":["x","y"]}}}}` {
				t.Fatalf("%d %s", r.Status, r.Text())
			}
		}
	}
}

// thirdPartyID stands for another module's uuid type, which the core cannot import: sixteen bytes
// with a text form of 32 hex digits.
type thirdPartyID [16]byte

func (id thirdPartyID) MarshalText() ([]byte, error) { return []byte(hex.EncodeToString(id[:])), nil }
func (id *thirdPartyID) UnmarshalText(b []byte) error {
	if len(b) != 32 {
		return fmt.Errorf("secret %q is not an id", b) // would leak the value if it ever reached the client
	}
	_, err := hex.Decode(id[:], b)
	return err
}

type idIn struct {
	ID     thirdPartyID            `path:"id"`
	Parent bites.Opt[thirdPartyID] `query:"parent"`
	Body   struct{ Owner thirdPartyID }
}

type idOut struct {
	ID    thirdPartyID `json:"id"`
	Owner thirdPartyID `json:"owner"`
}

func idHandler(_ context.Context, in idIn) (idOut, error) {
	return idOut{ID: in.ID, Owner: in.Body.Owner}, nil
}

const sampleHexID = "000102030405060708090a0b0c0d0e0f"

func TestATypeRegisteredWithATextFormatIsReadFromPathQueryAndBodyAndWrittenAsText(t *testing.T) {
	srv := startWith(t, func(app *bites.App) { app.Public().Post("/things/{id}", idHandler) }, func(o *bites.Options) { o.Types = []bites.TypeInfo{bites.TextFormat[thirdPartyID]("uuid")} })
	r := srv.WithoutContractCheck().Do(jsonReq("POST", "/things/"+sampleHexID+"?parent="+sampleHexID, `{"owner":"`+sampleHexID+`"}`))
	if want := `{"id":"` + sampleHexID + `","owner":"` + sampleHexID + `"}`; r.Status != 200 || r.Text() != want {
		t.Fatalf("%d %s\nwant %s", r.Status, r.Text(), want)
	}
}

func TestARegisteredTextTypeThatDoesNotDecodeIsToldTheFormatsSentenceAndNeverItsOwnErrorText(t *testing.T) {
	srv := startWith(t, func(app *bites.App) { app.Public().Post("/things/{id}", idHandler) }, func(o *bites.Options) { o.Types = []bites.TypeInfo{bites.TextFormat[thirdPartyID]("uuid")} })
	r := srv.Do(jsonReq("POST", "/things/short?parent=also-short", `{"owner":"tiny"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"path.id: expected a UUID (and 2 more)","errors":[`+
		`{"location":"path.id","message":"expected a UUID","rule":"type"},`+
		`{"location":"query.parent","message":"expected a UUID","rule":"type"},`+
		`{"location":"body.owner","message":"expected a UUID","rule":"type"}]}`)
}

func TestWithoutARegistrationTheSameTypeSaysExpectedAValidValueAndNamesItsType(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/things/{id}", idHandler) })
	r := srv.Do(jsonReq("POST", "/things/short", `{"owner":"`+sampleHexID+`"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"path.id: expected a valid value of type bites_test.thirdPartyID","errors":[{"location":"path.id","message":"expected a valid value of type bites_test.thirdPartyID","rule":"type"}]}`)
}

func TestARegisteredTextTypeIsDocumentedAsAStringWithItsFormatInRequestsAndResponses(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Public().Post("/things/{id}", idHandler)
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
	}, func(o *bites.Options) { o.Types = []bites.TypeInfo{bites.TextFormat[thirdPartyID]("uuid")} })
	var doc map[string]any
	if err := json.Unmarshal(srv.Do(req("GET", "/openapi.json")).Body, &doc); err != nil {
		t.Fatal(err)
	}
	want := `{"format":"uuid","type":"string"}`
	params, _ := dig(doc, "paths", "/things/{id}", "post", "parameters").([]any)
	for _, p := range params {
		if got := jsonOf(dig(p, "schema")); got != want {
			t.Errorf("%s: %s, want %s", jsonOf(p), got, want)
		}
	}
	if len(params) != 2 {
		t.Fatalf("%d parameters", len(params))
	}
	comps := dig(doc, "components", "schemas")
	if s := jsonOf(comps); !strings.Contains(s, `"owner":{"format":"uuid","type":"string"}`) || !strings.Contains(s, `"id":{"format":"uuid","type":"string"}`) {
		t.Errorf("components: %s", s)
	}
}

func TestADateIsReadFromEverySectionAndWrittenAsYYYYMMDD(t *testing.T) {
	type in struct {
		Day  bites.Date            `path:"day"`
		From bites.Opt[bites.Date] `query:"from"`
		Body struct{ Due bites.Date }
	}
	type out struct {
		Day  bites.Date `json:"day"`
		From string     `json:"from"`
		Due  bites.Date `json:"due"`
	}
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/d/{day}", func(_ context.Context, i in) (out, error) {
			return out{i.Day, i.From.Or(bites.Date{}).String(), i.Body.Due}, nil
		})
	})
	r := srv.Do(jsonReq("POST", "/d/2026-11-03?from=2024-02-29", `{"due":"2027-01-31"}`))
	if want := `{"day":"2026-11-03","from":"2024-02-29","due":"2027-01-31"}`; r.Status != 200 || r.Text() != want {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestADateThatIsATimestampOrImpossibleIsOneFixedSentenceInEverySectionAndQuotesNothing(t *testing.T) {
	type in struct {
		Day  bites.Date `path:"day"`
		From bites.Date `query:"from"`
		Body struct{ Due bites.Date }
	}
	srv := start(t, func(app *bites.App) { app.Public().Post("/d/{day}", echo[in]) })
	r := srv.Do(jsonReq("POST", "/d/2026-02-30?from=2026-11-03T00:00:00Z", `{"due":"hunter2"}`))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"path.day: expected a date as YYYY-MM-DD (and 2 more)","errors":[`+
		`{"location":"path.day","message":"expected a date as YYYY-MM-DD","rule":"type"},`+
		`{"location":"query.from","message":"expected a date as YYYY-MM-DD","rule":"type"},`+
		`{"location":"body.due","message":"expected a date as YYYY-MM-DD","rule":"type"}]}`)
}

func TestADateIsDocumentedAsAStringWithTheDateFormat(t *testing.T) {
	type in struct {
		From bites.Opt[bites.Date] `query:"from"`
	}
	type out struct {
		Due bites.Date `json:"due"`
	}
	doc := docOf(t, func(app *bites.App) {
		app.Public().Get("/d", func(context.Context, in) (out, error) { return out{}, nil })
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
	})
	if got := jsonOf(dig(doc, "paths", "/d", "get", "parameters")); got != `[{"in":"query","name":"from","required":false,"schema":{"format":"date","type":"string"}}]` {
		t.Errorf("parameters %s", got)
	}
	if got := jsonOf(dig(doc, "components", "schemas")); !strings.Contains(got, `"due":{"format":"date","type":"string"}`) {
		t.Errorf("components %s", got)
	}
}

type filterIn struct {
	Kind bites.Opt[string]   `query:"kind"`
	Page bites.Opt[int]      `query:"page"`
	Tags bites.Opt[[]string] `query:"tags"`
}

func rejectingQuery(opts ...bites.RouteOption) func(*bites.App) {
	return func(app *bites.App) { app.Public().Get("/f", echo[filterIn], opts...) }
}

func TestAnUnknownQueryKeyIsA400ByDefaultAndARouteMayAcceptIt(t *testing.T) {
	srv := start(t, rejectingQuery())
	wantProblem(t, srv.Do(req("GET", "/f?knid=government&tags=a")), 400, `{"title":"Bad Request","status":400,"detail":"query.knid: unknown query parameter; did you mean \"kind\"?; this route takes kind, page, tags","errors":[`+
		`{"location":"query.knid","message":"unknown query parameter; did you mean \"kind\"?; this route takes kind, page, tags"}]}`)
	srv = start(t, rejectingQuery(bites.AcceptUnknownQueryKeys()))
	if r := srv.Do(req("GET", "/f?knid=government&tags=a")); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAnUnknownQueryKeyIsA400NamingItWhenTheRouteRejectsThem(t *testing.T) {
	srv := start(t, rejectingQuery(bites.RejectUnknownQueryKeys()))
	r := srv.Do(req("GET", "/f?knid=government&tags=a&kind=x&utm=1&knid=again"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.knid: unknown query parameter; did you mean \"kind\"?; this route takes kind, page, tags (and 2 more)","errors":[`+
		`{"location":"query.knid","message":"unknown query parameter; did you mean \"kind\"?; this route takes kind, page, tags"},`+
		`{"location":"query.utm","message":"unknown query parameter; this route takes kind, page, tags"},`+
		`{"location":"query.knid","message":"unknown query parameter; did you mean \"kind\"?; this route takes kind, page, tags"}]}`)
	if r := srv.Do(req("GET", "/f?kind=x&page=2&tags=a&tags=b")); r.Status != 200 {
		t.Fatalf("known keys are refused: %d %s", r.Status, r.Text())
	}
}

func TestAnUnknownQueryKeyIsReportedOnceEvenWhenTheSectionHasAList(t *testing.T) {
	srv := start(t, rejectingQuery(bites.RejectUnknownQueryKeys()))
	r := srv.Do(req("GET", "/f?tags=a&tags=b&oops=1"))
	if n := strings.Count(r.Text(), `"location":"query.oops"`); r.Status != 400 || n != 1 {
		t.Fatalf("%d, %d reports: %s", r.Status, n, r.Text())
	}
}

func TestAnUnknownQueryKeyIsEchoedOnlyAsTheKeyAndCutAtSixtyFourBytesAndAValueIsNeverEchoed(t *testing.T) {
	srv := start(t, rejectingQuery(bites.RejectUnknownQueryKeys()))
	r := srv.Do(req("GET", "/f?"+strings.Repeat("k", 200)+"=hunter2&caf%C3%A9=hunter2"))
	if strings.Contains(r.Text(), "hunter2") || strings.Contains(r.Text(), strings.Repeat("k", 65)) || !strings.Contains(r.Text(), "query.café") {
		t.Fatalf("%s", r.Text())
	}
}

func TestABrokenPercentEscapeInAQueryKeyIsA400OnlyWhenUnknownKeysAreRejected(t *testing.T) {
	if r := start(t, rejectingQuery(bites.AcceptUnknownQueryKeys())).Do(req("GET", "/f?%zz=1")); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r := start(t, rejectingQuery(bites.RejectUnknownQueryKeys())).Do(req("GET", "/f?%zz=1"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query: expected a valid percent-encoded value","errors":[{"location":"query","message":"expected a valid percent-encoded value"}]}`)
}

func TestARouteThatRejectsUnknownQueryKeysMayBeGivenAnAcceptingOptionAfterItAndTheLastOptionWins(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		reject := []bites.RouteOption{bites.RejectUnknownQueryKeys()}
		g := app.Public().Group("/g")
		g.Get("/strict", echo[filterIn], reject...)
		g.Get("/loose", echo[filterIn], append(reject, bites.AcceptUnknownQueryKeys())...)
	})
	if r := srv.Do(req("GET", "/g/strict?oops=1")); r.Status != 400 {
		t.Errorf("strict: %d", r.Status)
	}
	if r := srv.Do(req("GET", "/g/loose?oops=1")); r.Status != 200 {
		t.Errorf("loose: %d", r.Status)
	}
}

func TestEveryRouteRejectsUnknownKeysByDefaultIncludingOnesWithNoQuerySectionAndARouteMayOptOut(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/f", echo[filterIn])
		app.Public().Get("/none", echo[Empty])
		app.Public().Get("/loose", echo[Empty], bites.AcceptUnknownQueryKeys())
	})
	for target, want := range map[string]int{"/f?oops=1": 400, "/none?oops=1": 400, "/none": 200, "/loose?oops=1": 200, "/f?kind=a": 200} {
		if r := srv.Do(req("GET", target)); r.Status != want {
			t.Errorf("%s: %d %s, want %d", target, r.Status, r.Text(), want)
		}
	}
}

func TestTheAppWideAcceptSwitchIgnoresUnknownKeysOnEveryRouteAndARouteMayRejectThemAgain(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/f", echo[filterIn])
		app.Public().Get("/none", echo[Empty])
		app.Public().Get("/strict", echo[Empty], bites.RejectUnknownQueryKeys())
	}, func(o *bites.Options) { o.AcceptUnknownQueryKeys = true })
	for target, want := range map[string]int{"/f?oops=1": 200, "/none?oops=1": 200, "/strict?oops=1": 400, "/f?kind=a": 200} {
		if r := srv.Do(req("GET", target)); r.Status != want {
			t.Errorf("%s: %d %s, want %d", target, r.Status, r.Text(), want)
		}
	}
}

type accountIn struct {
	UserAccessID bites.Opt[string] `query:"user_access_id"`
	Limit        bites.Opt[int]    `query:"limit"`
}

func queryMessage(t *testing.T, srv *bitetest.Client, target string) string {
	t.Helper()
	r := srv.Do(req("GET", target))
	var p struct{ Errors []struct{ Message string } }
	if err := json.Unmarshal([]byte(r.Text()), &p); err != nil || r.Status != 400 || len(p.Errors) != 1 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	return p.Errors[0].Message
}

func TestAnUnknownQueryKeyThatDiffersOnlyInCaseOrSeparatorsNamesTheDeclaredKey(t *testing.T) {
	srv := start(t, rejectingQuery(bites.RejectUnknownQueryKeys()))
	srv2 := start(t, func(app *bites.App) { app.Public().Get("/f", echo[accountIn], bites.RejectUnknownQueryKeys()) })
	for _, k := range []string{"userAccessId", "user-access-id", "USER_ACCESS_ID", "useraccessid"} {
		want := "unknown query parameter; did you mean \"user_access_id\"?; this route takes user_access_id, limit"
		if got := queryMessage(t, srv2, "/f?"+k+"=1"); got != want {
			t.Errorf("%s: %q", k, got)
		}
	}
	_ = srv
}

func TestAnUnknownQueryKeyFarFromEveryDeclaredOneOnlyListsWhatTheRouteTakes(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/f", echo[accountIn], bites.RejectUnknownQueryKeys()) })
	if got, want := queryMessage(t, srv, "/f?account_id=1"), "unknown query parameter; this route takes user_access_id, limit"; got != want {
		t.Fatalf("%q", got)
	}
	// One edit from a short key is near; a different short word is not.
	if got := queryMessage(t, srv, "/f?limt=1"); !strings.Contains(got, `did you mean "limit"?`) {
		t.Errorf("a missing letter: %q", got)
	}
	if got := queryMessage(t, srv, "/f?lamp=1"); strings.Contains(got, "did you mean") {
		t.Errorf("two edits from a five-letter key is another parameter: %q", got)
	}
}

func TestAnUnknownQueryKeyOnARouteWithoutAQuerySectionSaysItTakesNone(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/f", echo[Empty], bites.RejectUnknownQueryKeys()) })
	if got, want := queryMessage(t, srv, "/f?a=1"), "unknown query parameter; this route takes no query parameters"; got != want {
		t.Fatalf("%q", got)
	}
}

func TestTheListOfDeclaredQueryKeysInAnUnknownKeysMessageIsCapped(t *testing.T) {
	type wide struct {
		A1  bites.Opt[string] `query:"a1"`
		A2  bites.Opt[string] `query:"a2"`
		A3  bites.Opt[string] `query:"a3"`
		A4  bites.Opt[string] `query:"a4"`
		A5  bites.Opt[string] `query:"a5"`
		A6  bites.Opt[string] `query:"a6"`
		A7  bites.Opt[string] `query:"a7"`
		A8  bites.Opt[string] `query:"a8"`
		A9  bites.Opt[string] `query:"a9"`
		A10 bites.Opt[string] `query:"a10"`
	}
	srv := start(t, func(app *bites.App) { app.Public().Get("/f", echo[wide], bites.RejectUnknownQueryKeys()) })
	want := "unknown query parameter; this route takes a1, a2, a3, a4, a5, a6, a7, a8, and 2 more"
	if got := queryMessage(t, srv, "/f?zzzzzzzzzz=1"); got != want {
		t.Fatalf("%q", got)
	}
}

func TestAnUnknownQueryKeyIsReportedOnlyAfterTheRoutesMiddlewareHasLetTheRequestIn(t *testing.T) {
	deny := bites.MiddlewareFunc(func(ctx context.Context, r bites.Request, next bites.Next) (bites.Response, error) {
		if r.Header("Authorization") == "" {
			return bites.Response{}, bites.Unauthorized("sign in")
		}
		return next.Call(ctx), nil
	})
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/f", echo[accountIn], bites.RejectUnknownQueryKeys(), bites.Use(deny))
	})
	r := srv.Do(req("GET", "/f?account_id=1"))
	if r.Status != 401 || strings.Contains(r.Text(), "user_access_id") {
		t.Fatalf("an anonymous client learns no parameter name: %d %s", r.Status, r.Text())
	}
}

// The Inputs of ADR 0041's defaults: a default tag states what an omitted field means.
type (
	dfltPage  int
	dfltOrder string
	dfltMode  string
)

type dfltQuery struct {
	Limit    dfltPage          `query:"limit" validate:"min=1,max=100" default:"50"`
	Sort     dfltOrder         `query:"sort" validate:"oneof=risk due name" default:"risk"`
	Archived bool              `query:"archived" default:"false"`
	Q        bites.Opt[string] `query:"q"`
	Owner    uuid.UUID         `query:"owner"`
}

type dfltIn struct {
	dfltQuery
	AcceptLanguage string `header:"Accept-Language"`
	Theme          string `cookie:"theme"`
}

func (*dfltIn) Validate() error { return nil }

func TestAnOmittedFieldTakesTheDefaultItsTagStatesAndAFieldSentKeepsTheClientsValue(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/x", echo[dfltIn]) })
	owner := "6ba7b810-9dad-11d1-80b4-00c04fd430c8"
	r := srv.Do(req("GET", "/x?owner="+owner+"&header=x"))
	if r.Status != 400 {
		t.Fatalf("the header and cookie have no default, so they are still required: %d %s", r.Status, r.Text())
	}
	hdr := map[string][]string{"Accept-Language": {"en"}, "Cookie": {"theme=dark"}}
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/x?owner=" + owner, Header: hdr})
	want := `{"limit":50,"sort":"risk","archived":false,"owner":"` + owner + `","accept_language":"en","theme":"dark"}`
	if r.Status != 200 || r.Text() != want {
		t.Fatalf("%d %s\nwant %s", r.Status, r.Text(), want)
	}
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/x?owner=" + owner + "&limit=7&sort=due&archived=true&q=a", Header: hdr})
	want = `{"limit":7,"sort":"due","archived":true,"q":"a","owner":"` + owner + `","accept_language":"en","theme":"dark"}`
	if r.Status != 200 || r.Text() != want {
		t.Fatalf("%d %s\nwant %s", r.Status, r.Text(), want)
	}
}

func TestAFieldSentWithABadValueIsA400AndNeverFallsBackToItsDefault(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/x", echo[dfltIn]) })
	hdr := map[string][]string{"Accept-Language": {"en"}, "Cookie": {"theme=dark"}}
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/x?owner=6ba7b810-9dad-11d1-80b4-00c04fd430c8&limit=&sort=up&limit=3", Header: hdr})
	if r.Status != 400 || !strings.Contains(r.Text(), `"location":"query.sort"`) || !strings.Contains(r.Text(), `"location":"query.limit","message":"sent more than once"`) {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/x?owner=6ba7b810-9dad-11d1-80b4-00c04fd430c8&limit=", Header: hdr})
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.limit: expected an integer","errors":[{"location":"query.limit","message":"expected an integer","rule":"type"}]}`)
}

func TestAFieldWithNoDefaultIsStillRequiredBesideOneThatHasOne(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/x", echo[dfltIn]) })
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/x", Header: map[string][]string{"Accept-Language": {"en"}, "Cookie": {"theme=dark"}}})
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"query.owner: required","errors":[{"location":"query.owner","message":"required","rule":"required"}]}`)
}

func TestTheInputsValidateSeesTheDefaultsAlreadyFilledIn(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/x", func(_ context.Context, in dfltValidated) (dfltValidated, error) { return in, nil })
	})
	r := srv.Do(req("GET", "/x"))
	if r.Status != 200 {
		t.Fatalf("Validate saw a zero Limit: %d %s", r.Status, r.Text())
	}
}

type dfltValidated struct {
	dfltLimitOnly
}

type dfltLimitOnly struct {
	Limit dfltPage `query:"limit" validate:"min=1,max=100" default:"25"`
}

func (v *dfltValidated) Validate() error {
	if v.Limit == 0 {
		return fmt.Errorf("limit is zero")
	}
	return nil
}

// A shared offset, and two routes that want different limits: each states its own Limit.
type (
	dfltOffset struct {
		Offset int `query:"offset" default:"0"`
	}
	dfltTwenty struct {
		dfltOffset
		Limit dfltPage `query:"limit" validate:"min=1,max=100" default:"20"`
	}
	dfltHundred struct {
		dfltOffset
		Limit dfltPage `query:"limit" validate:"min=1,max=100" default:"100"`
	}
)

func TestTwoRoutesThatWantDifferentDefaultsEachStateTheFieldAndShareTheRest(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/a", echo[dfltTwenty])
		app.Public().Get("/b", echo[dfltHundred])
	})
	if got := srv.Do(req("GET", "/a")).Text(); got != `{"offset":0,"limit":20}` {
		t.Fatalf("the first route's defaults: %s", got)
	}
	if got := srv.Do(req("GET", "/b")).Text(); got != `{"offset":0,"limit":100}` {
		t.Fatalf("the second route's defaults: %s", got)
	}
}

type dfltForm struct {
	Visibility dfltMode `validate:"min=3,max=8" default:"private"`
	Name       string
}

func TestAFormFieldTakesItsDefaultLikeAQueryField(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/f", func(_ context.Context, in struct{ Form dfltForm }) (struct {
			Form struct{ Visibility, Name string }
		}, error) {
			var out struct {
				Form struct{ Visibility, Name string }
			}
			out.Form.Visibility, out.Form.Name = string(in.Form.Visibility), in.Form.Name
			return out, nil
		})
	})
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/f", Body: []byte("name=a"), Header: map[string][]string{"Content-Type": {"application/x-www-form-urlencoded"}}})
	if r.Status != 200 || r.Text() != `{"form":{"visibility":"private","name":"a"}}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

// spacePath is the path field every route of a space shares, embedded instead of repeated.
type spacePath struct {
	ID int `path:"id"`
}

type renameSpace struct {
	spacePath
	Body struct{ Name string }
}

type SpaceCaller struct{ Name string }

type spaceAs struct {
	spacePath
	SpaceCaller
}

func TestAnInputThatEmbedsAStructOfTaggedFieldsReadsThemAsItsOwnAndAnEmbeddedProvidedTypeStillIsProvided(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Provide(func(context.Context, struct{}) (SpaceCaller, error) { return SpaceCaller{"ada"}, nil })
		app.Public().Get("/spaces/{id}", func(_ context.Context, in spaceAs) (string, error) {
			return fmt.Sprintf("%d %s", in.ID, in.Name), nil
		})
		app.Public().Put("/spaces/{id}", func(_ context.Context, in renameSpace) (string, error) {
			return fmt.Sprintf("%d %s", in.ID, in.Body.Name), nil
		})
	})
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/spaces/7"}); r.Status != 200 || r.Text() != `"7 ada"` {
		t.Fatalf("GET: %d %s", r.Status, r.Text())
	}
	r := srv.Do(bitetest.Request{Method: "PUT", Target: "/spaces/8", Header: map[string][]string{"Content-Type": {"application/json"}}, Body: []byte(`{"name":"x"}`)})
	if r.Status != 200 || r.Text() != `"8 x"` {
		t.Fatalf("PUT: %d %s", r.Status, r.Text())
	}
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/spaces/nope"})
	if r.Status != 400 || !strings.Contains(r.Text(), `"location":"path.id"`) {
		t.Fatalf("a bad id in the shared section: %d %s", r.Status, r.Text())
	}
}

type foreignUUIDIn struct {
	ID testuuid.UUID `path:"id"`
}

func TestAUUIDOfAnotherPackageWithNoFormatIsNamedAtStartWithTheOptionThatGivesItOne(t *testing.T) {
	var logs bytes.Buffer
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})

	h := func(_ context.Context, in foreignUUIDIn) (bites.NoContent, error) { return bites.NoContent{}, nil }
	app.Public().Get("/spaces/{id}", h)
	app.Public().Delete("/spaces/{id}", h)
	srv := bitetest.New(t, app)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/spaces/nope"}); r.Status != 400 || !strings.Contains(r.Text(), "expected a valid value") {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	out := logs.String()
	if strings.Count(out, "a uuid type is read as text with no format") != 1 ||
		!strings.Contains(out, `bites.TextFormat[testuuid.UUID](\"uuid\")`) ||
		!strings.Contains(out, "type=github.com/nevindra/bites/internal/testuuid.UUID") ||
		!strings.Contains(out, `first="GET foreignUUIDIn.ID"`) {
		t.Fatalf("the start-up log does not name the type once with its field and the option:\n%s", out)
	}

	logs.Reset()
	app = bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&logs, nil)), Types: []bites.TypeInfo{bites.TextFormat[testuuid.UUID]("uuid")}})

	app.Public().Get("/spaces/{id}", h)
	srv = bitetest.New(t, app)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/spaces/nope"}); r.Status != 400 || !strings.Contains(r.Text(), "expected a UUID") {
		t.Fatalf("with the format: %d %s", r.Status, r.Text())
	}
	if strings.Contains(logs.String(), "no format") {
		t.Fatalf("a uuid type given a format is still named:\n%s", logs.String())
	}
}

// gz is body compressed as one gzip member.
func gz(t *testing.T, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	w.Close()
	return b.Bytes()
}

func gzReq(target string, body []byte, encoding string) bitetest.Request {
	return bitetest.Request{Method: "POST", Target: target, Body: body, Header: map[string][]string{"Content-Type": {"application/json"}, "Content-Encoding": {encoding}}}
}

type sheetPaste struct{ Cells []string }

func decompressApp(t *testing.T, opts ...func(*bites.Options)) *bitetest.Client {
	return startWith(t, func(app *bites.App) {
		app.Public().Post("/paste", func(_ context.Context, in struct{ Body sheetPaste }) (int, error) { return len(in.Body.Cells), nil }, bites.Decompress(), bites.MaxBody(1024))
		app.Public().Post("/plain", func(_ context.Context, in struct{ Body sheetPaste }) (int, error) { return len(in.Body.Cells), nil })
	}, opts...)
}

func TestAGzipBodyIsDecodedBeforeTheHandlerWhenTheRouteOptsInAndAnIdentityBodyIsAsBefore(t *testing.T) {
	srv := decompressApp(t)
	if r := srv.Do(gzReq("/paste", gz(t, `{"cells":["a","b","c"]}`), "gzip")); r.Status != 200 || r.Text() != "3" {
		t.Fatalf("a gzip body: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(gzReq("/paste", gz(t, `{"cells":["a"]}`), "GZIP")); r.Status != 200 {
		t.Fatalf("the coding is matched without regard to case: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(gzReq("/paste", []byte(`{"cells":["a","b"]}`), "identity")); r.Status != 200 || r.Text() != "2" {
		t.Fatalf("identity: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(jsonReq("POST", "/paste", `{"cells":["a"]}`)); r.Status != 200 {
		t.Fatalf("no Content-Encoding: %d %s", r.Status, r.Text())
	}
}

func TestTheDecodedSizeIsCountedAgainstMaxBodyAndABombIsA413AtTheLimit(t *testing.T) {
	srv := decompressApp(t)
	cells := `{"cells":["` + strings.Repeat("x", 5000) + `"]}`
	body := gz(t, cells)
	if len(body) >= 1024 {
		t.Fatalf("the test body is %d bytes compressed, not under MaxBody", len(body))
	}
	r := srv.Do(gzReq("/paste", body, "gzip"))
	if r.Status != 413 || !strings.Contains(r.Text(), "over the 1024 bytes this route reads once decoded from gzip") {
		t.Fatalf("a body of 5 KB decoded under MaxBody of 1 KB: %d %s", r.Status, r.Text())
	}
	exact := `{"cells":["` + strings.Repeat("x", 1024-len(`{"cells":[""]}`)) + `"]}`
	if len(exact) != 1024 {
		t.Fatal(len(exact))
	}
	if r := srv.Do(gzReq("/paste", gz(t, exact), "gzip")); r.Status != 200 {
		t.Fatalf("a body of exactly MaxBody decoded: %d %s", r.Status, r.Text())
	}
}

func TestACompressedBodyOnARouteThatDoesNotDecodeIsA415NamingTheCodingAndNeverReachesTheJSONDecoder(t *testing.T) {
	srv := decompressApp(t)
	r := srv.Do(gzReq("/plain", gz(t, `{"cells":["a"]}`), "gzip"))
	if r.Status != 415 || !strings.Contains(r.Text(), "this route does not decode a body sent with Content-Encoding: gzip; send it uncompressed") {
		t.Fatalf("a route with no Decompress: %d %s", r.Status, r.Text())
	}
	r = srv.Do(gzReq("/paste", []byte("whatever"), "br"))
	if r.Status != 415 || r.Get("accept-encoding") != "gzip" || !strings.Contains(r.Text(), "it accepts gzip, or an uncompressed body") {
		t.Fatalf("a coding the route does not list: %d %s %v", r.Status, r.Text(), r.Header)
	}
}

func TestABodyThatIsNotValidInItsCodingIsA400AndASeveralCodingBodyIsUndoneLastFirst(t *testing.T) {
	srv := decompressApp(t)
	if r := srv.Do(gzReq("/paste", []byte("not gzip at all"), "gzip")); r.Status != 400 || !strings.Contains(r.Text(), "the body is not valid gzip") {
		t.Fatalf("a body that is not gzip: %d %s", r.Status, r.Text())
	}
	twice := gz(t, string(gz(t, `{"cells":["a","b"]}`)))
	if r := srv.Do(gzReq("/paste", twice, "gzip, gzip")); r.Status != 200 || r.Text() != "2" {
		t.Fatalf("gzip applied twice: %d %s", r.Status, r.Text())
	}
}

func TestWithDecompressionGivesEveryRouteTheDecodersAndARoutesOwnDecompressWinsAndTheOptionsRefuseMistakes(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Public().Post("/a", func(_ context.Context, in struct{ Body sheetPaste }) (int, error) { return len(in.Body.Cells), nil })
	}, func(o *bites.Options) { o.Decompression = []bites.Decoder{bites.GzipDecoder()} })
	if r := srv.Do(gzReq("/a", gz(t, `{"cells":["a"]}`), "gzip")); r.Status != 200 {
		t.Fatalf("an app-wide gzip: %d %s", r.Status, r.Text())
	}
	for name, f := range map[string]func(){
		"a nil decoder": func() { bites.New(bites.Options{Decompression: []bites.Decoder{nil}}) },
		"a coding twice": func() {
			bites.New(bites.Options{Decompression: []bites.Decoder{bites.GzipDecoder(), bites.GzipDecoder()}})
		},
		"a route with nil": func() {
			a := bites.New()
			a.Public().Post("/x", func(context.Context, struct{ Body sheetPaste }) (int, error) { return 0, nil }, bites.Decompress(nil))
			if err := a.Check(); err != nil {
				panic(err)
			}
		},
		"an upload route": func() {
			a := bites.New()
			a.Public().Post("/x", func(context.Context, struct{ Body bites.Upload }) (int, error) { return 0, nil }, bites.Decompress(), bites.MaxBody(1<<20))
			if err := a.Check(); err != nil {
				panic(err)
			}
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s was not refused at Registration", name)
				}
			}()
			f()
		}()
	}
}

// ---- the request view as a field of the Input (ADR 0010) ----

type viewIn struct {
	ID      int64  `path:"id"`
	A       int    `query:"a"`
	Trace   string `header:"X-Trace"`
	Request bites.Request
}

type viewBase struct{ Request bites.Request }

type viewEmbedded struct{ viewBase }

func seeView(r bites.Request) string {
	sid, _ := r.Cookie("sid")
	return strings.Join([]string{r.Method(), r.Path(), r.RawQuery(), r.Host(), r.Header("x-trace"), sid, r.ClientAddr().String()}, "|")
}

func TestARequestFieldOfTheInputIsFilledWithTheRequestViewWithoutAProvider(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/items/{id}", func(_ context.Context, in viewIn) (bites.Text, error) {
			return bites.Text{Body: strconv.FormatInt(in.ID, 10) + " " + in.Trace + " " + seeView(in.Request)}, nil
		})
		app.Public().Get("/alone", func(_ context.Context, in struct{ Request bites.Request }) (bites.Text, error) {
			return bites.Text{Body: in.Request.Method() + " " + in.Request.Path()}, nil
		})
		app.Public().Get("/embedded", func(_ context.Context, in viewEmbedded) (bites.Text, error) {
			return bites.Text{Body: in.Request.Path()}, nil
		})
		app.Public().Get("/both", func(_ context.Context, in struct {
			A bites.Request
			B bites.Request
		}) (bites.Text, error) {
			return bites.Text{Body: in.A.Path() + " " + in.B.Path()}, nil
		})
	})
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/items/7?a=1", Header: map[string][]string{"X-Trace": {"t1"}, "Cookie": {"sid=s9"}}})
	if want := "7 t1 GET|/items/7|a=1|"; r.Status != 200 || !strings.HasPrefix(r.Text(), want) || !strings.Contains(r.Text(), "|t1|s9|") {
		t.Fatalf("%d %q, want it to start %q", r.Status, r.Text(), want)
	}
	if got := srv.Do(req("GET", "/alone")).Text(); got != "GET /alone" {
		t.Fatalf("alone: %q", got)
	}
	if got := srv.Do(req("GET", "/embedded")).Text(); got != "/embedded" {
		t.Fatalf("embedded: %q", got)
	}
	if got := srv.Do(req("GET", "/both")).Text(); got != "/both /both" {
		t.Fatalf("both: %q", got)
	}
}

type viewMiddleware struct{}

func (viewMiddleware) Serve(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
	return next.Call(ctx), nil
}

func TestARequestFieldIsFilledBesideProvidersValidateAndAppMiddleware(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Use(viewMiddleware{})
		app.Provide(func(_ context.Context, r bites.Request) (viewTenant, error) {
			return viewTenant(r.Header("x-tenant")), nil
		})
		app.Public().Post("/x", func(_ context.Context, in viewChecked) (bites.Text, error) {
			return bites.Text{Body: in.Request.Method() + " " + string(in.Tenant) + " " + in.Body.Name}, nil
		})
	})
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/x", Body: []byte(`{"name":"ada"}`), Header: map[string][]string{"Content-Type": {"application/json"}, "X-Tenant": {"acme"}}})
	if r.Status != 200 || r.Text() != "POST acme ada" {
		t.Fatalf("%d %q", r.Status, r.Text())
	}
}

type viewTenant string

type viewChecked struct {
	Request bites.Request
	Tenant  viewTenant
	Body    struct{ Name string }
}

// Validate sees the view too, since it is filled before the Input is checked.
func (v *viewChecked) Validate() error {
	if v.Request.Method() != "POST" {
		return bites.InvalidAt("body.name", "the request view is empty")
	}
	return nil
}

func TestTheAPIDocumentSaysNothingOfARequestField(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/x/{id}", func(context.Context, viewIn) (bites.NoContent, error) { return bites.NoContent{}, nil })
		app.Public().Get("/alone", func(context.Context, struct{ Request bites.Request }) (bites.NoContent, error) {
			return bites.NoContent{}, nil
		})
		app.Public().Get("/empty", func(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil })
	})
	if got := jsonOf(dig(doc, "paths")); strings.Contains(got, "Request") || strings.Contains(got, "request\"") {
		t.Fatalf("the document names the request view: %s", got)
	}
	if p := dig(doc, "paths", "/alone", "get", "parameters"); p != nil {
		t.Fatalf("a Request field is no parameter: %s", jsonOf(p))
	}
	if got, want := jsonOf(dig(doc, "paths", "/alone", "get", "responses")), jsonOf(dig(doc, "paths", "/empty", "get", "responses")); got != want {
		t.Fatalf("a Request field alone states the answers of an empty Input:\n%s\n%s", got, want)
	}
}

func TestAWebSocketInputsRequestFieldIsFilledAtTheHandshake(t *testing.T) {
	seen := make(chan string, 1)
	srv := start(t, func(app *bites.App) {
		app.Public().WebSocket("/ws", func(_ context.Context, in struct{ Request bites.Request }, s *bites.Socket[string]) (bites.SendOnly, error) {
			seen <- in.Request.Path() + " " + in.Request.Header("x-trace")
			return bites.SendOnly{}, nil
		})
	})
	ws := srv.WithHeader("X-Trace", "t1").Dial("/ws")
	defer ws.Close(1000, "")
	if got := <-seen; got != "/ws t1" {
		t.Fatalf("%q", got)
	}
}

// ---- A map in the query: filter[name]=x, the deepObject style (ADR 0042) ----

// filterKey checks the keys of a map itself: a map's keys have no rule tag, so a key type that
// allows only some keys decodes itself (ADR 0021).
type filterKey string

func (k *filterKey) UnmarshalText(b []byte) error {
	if s := string(b); s == "name" || s == "age" {
		*k = filterKey(s)
		return nil
	}
	return errors.New("not a filter")
}

type shortFilter map[string]string

type (
	MapIn struct {
		Filter map[string]string `query:"filter"`
		Page   int               `query:"page"`
	}
	MapOptIn struct {
		Filter bites.Opt[map[string]int] `query:"filter"`
	}
	MapKeysIn struct {
		Filter map[filterKey]string `query:"filter"`
	}
	MapBoundIn struct {
		Filter shortFilter `query:"filter" validate:"min=1,max=2"`
	}
	MapTypedIn struct {
		Range bites.Opt[map[string]bites.Date] `query:"range"`
	}
	MapTwoIn struct {
		Filter map[string]string `query:"filter"`
		Sort   map[string]string `query:"sort"`
	}
)

// The inputs the refusal table of refusal_test.go registers for a map.
type (
	mapItems map[string]string
	MapPath  struct {
		ID map[string]string `path:"id"`
	}
	MapHeader struct {
		XFilter map[string]string `header:"X-Filter"`
	}
	MapCookie struct {
		Filter map[string]string `cookie:"filter"`
	}
	MapForm struct {
		Form struct{ Filter map[string]string }
	}
	MapIntKey struct {
		Filter map[int]string `query:"filter"`
	}
	MapOfOpt struct {
		Filter map[string]bites.Opt[int] `query:"filter"`
	}
	MapOfList struct {
		Filter map[string][]string `query:"filter"`
	}
	MapOfStruct struct {
		Filter map[string]struct{ A int } `query:"filter"`
	}
	MapDefault struct{ mapDefaultQuery }
	MapItems   struct {
		Filter mapItems `query:"filter" validate:"unique"`
	}
	MapTooMany struct {
		A map[string]string `query:"a"`
		B map[string]string `query:"b"`
		C map[string]string `query:"c"`
		D map[string]string `query:"d"`
		E map[string]string `query:"e"`
	}
)

type mapDefaultQuery struct {
	Filter map[string]string `query:"filter" default:"a"`
}

func (mapItems) Items() (int, int) { return 1, 2 }

func mapSrv(t *testing.T, opts ...func(*bites.Options)) *bitetest.Client {
	return startWith(t, func(app *bites.App) {
		app.Public().Get("/m", func(_ context.Context, in MapIn) (map[string]string, error) { return in.Filter, nil })
		app.Public().Get("/o", func(_ context.Context, in MapOptIn) (struct {
			N   int
			Set bool
			Sum int
		}, error) {
			m, ok := in.Filter.Get()
			sum := 0
			for _, v := range m {
				sum += v
			}
			return struct {
				N   int
				Set bool
				Sum int
			}{len(m), ok, sum}, nil
		})
		app.Public().Get("/k", func(_ context.Context, in MapKeysIn) (map[string]string, error) {
			out := map[string]string{}
			for k, v := range in.Filter {
				out[string(k)] = v
			}
			return out, nil
		})
		app.Public().Get("/b", func(_ context.Context, in MapBoundIn) (shortFilter, error) { return in.Filter, nil })
		app.Public().Get("/t", func(_ context.Context, in MapTypedIn) (int, error) { m, _ := in.Range.Get(); return len(m), nil })
		app.Public().Get("/2", func(_ context.Context, in MapTwoIn) (map[string]string, error) {
			out := map[string]string{}
			for k, v := range in.Filter {
				out["f."+k] = v
			}
			for k, v := range in.Sort {
				out["s."+k] = v
			}
			return out, nil
		})
	}, opts...)
}

func getMap(srv *bitetest.Client, target string) *bitetest.Response {
	return srv.Do(bitetest.Request{Method: "GET", Target: target})
}

func TestAMapInTheQueryIsFilledFromNameAndKeyInBrackets(t *testing.T) {
	srv := mapSrv(t)
	r := getMap(srv, "/m?filter[name]=x&page=2&filter[age]=3")
	if r.Status != 200 || r.Text() != `{"age":"3","name":"x"}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAPercentEncodedBracketAndAUnicodeKeyAreTheSameKeyAsWritten(t *testing.T) {
	srv := mapSrv(t)
	r := getMap(srv, "/m?filter%5Bname%5D=x&filter%5B%E5%90%8D%E5%89%8D%5D=%E5%A4%AA%E9%83%8E&filter[a+b]=c%20d&page=1")
	if r.Status != 200 || r.Text() != `{"a b":"c d","name":"x","名前":"太郎"}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAMemberWithNoValueOrAnEmptyOneIsTheEmptyString(t *testing.T) {
	srv := mapSrv(t)
	r := getMap(srv, "/m?filter[a]&filter[b]=&page=1")
	if r.Status != 200 || r.Text() != `{"a":"","b":""}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAMapNobodySentIsA400RequiredAndAnOptMapIsUnset(t *testing.T) {
	srv := mapSrv(t)
	wantProblem(t, getMap(srv, "/m?page=1"), 400,
		`{"title":"Bad Request","status":400,"detail":"query.filter: required","errors":[{"location":"query.filter","message":"required","rule":"required"}]}`)
	r := getMap(srv, "/o")
	if r.Status != 200 || r.Text() != `{"n":0,"set":false,"sum":0}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = getMap(srv, "/o?filter[a]=2&filter[b]=5")
	if r.Status != 200 || r.Text() != `{"n":2,"set":true,"sum":7}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAMemberIsDecodedByTheValuesTypeAndTheBadOneIsLocatedByItsKey(t *testing.T) {
	srv := mapSrv(t)
	wantProblem(t, getMap(srv, "/o?filter[a]=1&filter[b]=x&filter[c]=y"), 400,
		`{"title":"Bad Request","status":400,"detail":"query.filter[b]: expected an integer (and 1 more)","errors":[`+
			`{"location":"query.filter[b]","message":"expected an integer","rule":"type"},`+
			`{"location":"query.filter[c]","message":"expected an integer","rule":"type"}]}`)
	wantProblem(t, getMap(srv, "/t?range[from]=2026-01-01&range[to]=2026-02-30"), 400,
		`{"title":"Bad Request","status":400,"detail":"query.range[to]: expected a date as YYYY-MM-DD","errors":[{"location":"query.range[to]","message":"expected a date as YYYY-MM-DD","rule":"type"}]}`)
	if r := getMap(srv, "/t?range[from]=2026-01-01&range[to]=2026-02-03"); r.Text() != "2" {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAMemberSentTwiceIsA400SentMoreThanOnceNamedOnce(t *testing.T) {
	srv := mapSrv(t)
	wantProblem(t, getMap(srv, "/m?filter[a]=1&filter[a]=2&filter[b]=3&filter[a]=4&page=1"), 400,
		`{"title":"Bad Request","status":400,"detail":"query.filter[a]: sent more than once","errors":[{"location":"query.filter[a]","message":"sent more than once"}]}`)
}

func TestAKeyTypeThatDecodesItselfListsTheKeysThatAreAllowed(t *testing.T) {
	srv := mapSrv(t)
	if r := getMap(srv, "/k?filter[name]=x&filter[age]=3"); r.Status != 200 || r.Text() != `{"age":"3","name":"x"}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	wantProblem(t, getMap(srv, "/k?filter[name]=x&filter[nmae]=y"), 400,
		`{"title":"Bad Request","status":400,"detail":"query.filter[nmae]: expected a valid value of type bites_test.filterKey","errors":[{"location":"query.filter[nmae]","message":"expected a valid value of type bites_test.filterKey","rule":"type"}]}`)
}

func TestABoundOnTheMembersOfANamedMapIsA400BeforeAnythingIsStored(t *testing.T) {
	srv := mapSrv(t)
	wantProblem(t, getMap(srv, "/b?filter[a]=1&filter[b]=2&filter[c]=3"), 400,
		`{"title":"Bad Request","status":400,"detail":"query.filter: must have between 1 and 2 members","errors":[{"location":"query.filter","message":"must have between 1 and 2 members","rule":"members","min":1,"max":2}]}`)
	if r := getMap(srv, "/b?filter[a]=1&filter[b]=2"); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAMapWithMoreMembersThanTheLimitIsA400WithNoMapBuiltAndThePairsOverTheHeadAre431(t *testing.T) {
	srv := mapSrv(t)
	var q strings.Builder
	for i := 0; i < 101; i++ {
		q.WriteString("&filter[k" + strconv.Itoa(i) + "]=v")
	}
	wantProblem(t, getMap(srv, "/m?page=1"+q.String()), 400,
		`{"title":"Bad Request","status":400,"detail":"query.filter: must have at most 100 members","errors":[{"location":"query.filter","message":"must have at most 100 members","rule":"members","min":0,"max":100}]}`)
	q.Reset()
	for i := 0; i < 10000; i++ {
		q.WriteString("&filter[k" + strconv.Itoa(i) + "]=v")
	}
	if r := getMap(srv, "/m?page=1"+q.String()); r.Status != 431 {
		t.Fatalf("10,000 members are %d, want the 431 of the head limit: %s", r.Status, r.Text())
	}
	big := mapSrv(t, func(o *bites.Options) { o.Limits = bites.Limits{MaxHead: 1 << 20} })
	r := getMap(big, "/m?page=1"+q.String())
	if r.Status != 400 || strings.Count(r.Text(), `"location"`) != 1 || !strings.Contains(r.Text(), "must have at most 100 members") {
		t.Fatalf("10,000 members in a big head are one error, got %d %s", r.Status, r.Text())
	}
}

func TestBracketsInTheWrongPlaceAreA400NamingTheKeyAndWhatToSend(t *testing.T) {
	srv := mapSrv(t)
	for _, c := range []struct{ target, loc, msg string }{
		{"/m?page=1&filter[=x", "query.filter[", "expected the form filter[key]"},
		{"/m?page=1&filter]=x", "query.filter]", "expected the form filter[key]"},
		{"/m?page=1&filter[]=x", "query.filter[]", "expected a key between the brackets, as filter[key]"},
		{"/m?page=1&filter[a][b]=x", "query.filter[a][b]", "nested keys are not supported: send one key in brackets, as filter[key]"},
		{"/m?page=1&filter[a]b=x", "query.filter[a]b", "expected the form filter[key]"},
		{"/m?page=1&filter[a[b]=x", "query.filter[a[b]", "expected the form filter[key]"},
		{"/m?page=1&filter=x", "query.filter", "expected the form filter[key]"},
		{"/m?page=1&filter", "query.filter", "expected the form filter[key]"},
		{"/m?page=1&filter%5Ba%5D%5Bb%5D=x", "query.filter[a][b]", "nested keys are not supported: send one key in brackets, as filter[key]"},
	} {
		r := getMap(srv, c.target)
		want := `{"title":"Bad Request","status":400,"detail":"` + c.loc + `: ` + c.msg + `","errors":[{"location":"` + c.loc + `","message":"` + c.msg + `"}]}`
		if r.Status != 400 || r.Text() != want {
			t.Errorf("%s:\n got %d %s\nwant %s", c.target, r.Status, r.Text(), want)
		}
	}
}

func TestAKeyThatIsNotTheMapsNameIsAnUnknownKeyAsBefore(t *testing.T) {
	srv := mapSrv(t, func(o *bites.Options) { o.AcceptUnknownQueryKeys = true })
	if r := getMap(srv, "/m?page=1&filters[a]=x&[a]=y&other[b]=z&filter[a]=1"); r.Status != 200 || r.Text() != `{"a":"1"}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	strict := mapSrv(t)
	wantProblem(t, getMap(strict, "/m?page=1&filter[a]=1&filters[a]=x"), 400,
		`{"title":"Bad Request","status":400,"detail":"query.filters[a]: unknown query parameter; this route takes filter[key], page","errors":[{"location":"query.filters[a]","message":"unknown query parameter; this route takes filter[key], page"}]}`)
}

func TestAHostileKeyIsEchoedCutTo64BytesOnAValidRuneBoundary(t *testing.T) {
	srv := mapSrv(t)
	key := strings.Repeat("名", 40)
	r := getMap(srv, "/m?page=1&filter["+key+"][b]=x")
	var p struct{ Errors []struct{ Location string } }
	if err := json.Unmarshal([]byte(r.Text()), &p); err != nil || r.Status != 400 || len(p.Errors) != 1 {
		t.Fatalf("%d %s %v", r.Status, r.Text(), err)
	}
	if n := len(strings.TrimPrefix(p.Errors[0].Location, "query.")); n > 64 || strings.ContainsRune(p.Errors[0].Location, '\uFFFD') {
		t.Fatalf("the location is %d bytes: %q", n, p.Errors[0].Location)
	}
	r = getMap(srv, "/m?page=1&filter[%ff][%fe]=x")
	if err := json.Unmarshal([]byte(r.Text()), &p); err != nil || r.Status != 400 {
		t.Fatalf("a key that is not UTF-8 is still answered as JSON: %d %q %v", r.Status, r.Text(), err)
	}
	r = getMap(srv, "/o?filter[%ff%fe]=1&filter[%ff]=2")
	if r.Status != 400 || !strings.Contains(r.Text(), `{"location":"query.filter","message":"expected valid UTF-8 text","rule":"type"}`) {
		t.Fatalf("a key that is not UTF-8 is named by its map: %d %s", r.Status, r.Text())
	}
}

func TestTwoMapsInOneQueryAreFilledApart(t *testing.T) {
	srv := mapSrv(t)
	r := getMap(srv, "/2?filter[a]=1&sort[a]=2&filter[b]=3")
	if r.Status != 200 || r.Text() != `{"f.a":"1","f.b":"3","s.a":"2"}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	wantProblem(t, getMap(srv, "/2?filter[a]=1"), 400,
		`{"title":"Bad Request","status":400,"detail":"query.sort: required","errors":[{"location":"query.sort","message":"required","rule":"required"}]}`)
}

func TestAMapIsDocumentedAsADeepObjectWithTheValuesSchemaTheKeysAndTheBound(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/m", func(context.Context, MapIn) (struct{}, error) { return struct{}{}, nil })
		app.Public().Get("/k", func(context.Context, MapKeysIn) (struct{}, error) { return struct{}{}, nil })
		app.Public().Get("/b", func(context.Context, MapBoundIn) (struct{}, error) { return struct{}{}, nil })
		app.Public().Get("/o", func(context.Context, MapOptIn) (struct{}, error) { return struct{}{}, nil })
	})
	var doc struct {
		Paths map[string]map[string]struct{ Parameters []map[string]any }
	}
	if err := json.Unmarshal([]byte(srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()), &doc); err != nil {
		t.Fatal(err)
	}
	param := func(path string) map[string]any {
		for _, p := range doc.Paths[path]["get"].Parameters {
			if p["name"] == "filter" {
				return p
			}
		}
		t.Fatalf("no filter on %s", path)
		return nil
	}
	schema := func(p map[string]any) map[string]any { return p["schema"].(map[string]any) }
	m := param("/m")
	if m["style"] != "deepObject" || m["explode"] != true || m["required"] != true || m["in"] != "query" {
		t.Errorf("a map is a deepObject with explode: %v", m)
	}
	if s := schema(m); s["type"] != "object" || s["additionalProperties"].(map[string]any)["type"] != "string" || s["maxProperties"] != float64(100) || s["propertyNames"] != nil {
		t.Errorf("an object of strings, at most 100 members, any key: %v", s)
	}
	k := schema(param("/k"))
	if pn, _ := k["propertyNames"].(map[string]any); pn == nil {
		t.Errorf("a key type of its own states the keys' schema: %v", k)
	}
	b := schema(param("/b"))
	if b["minProperties"] != float64(1) || b["maxProperties"] != float64(2) {
		t.Errorf("a Members bound is minProperties and maxProperties: %v", b)
	}
	o := param("/o")
	if o["required"] != false || schema(o)["additionalProperties"].(map[string]any)["type"] != "integer" {
		t.Errorf("an Opt map is optional: %v", o)
	}
}

func TestEveryMemberOfAMapSeenByTheHandlerLivesPastTheRequest(t *testing.T) {
	var kept map[string]string
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/m", func(_ context.Context, in MapIn) (int, error) { kept = in.Filter; return len(kept), nil })
	})
	getMap(srv, "/m?page=1&filter[alpha]=one&filter[beta]=two")
	getMap(srv, "/m?page=1&filter[alpha]=XXX&filter[beta]=YYY")
	var keys []string
	for k, v := range kept {
		keys = append(keys, k+"="+v)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "alpha=XXX,beta=YYY" {
		t.Fatalf("%v", keys)
	}
}

var _ = bites.Opt[int]{}

type fixedFilterQuery struct {
	Name string `query:"filter[name]"`
	Age  int    `query:"filter[age]"`
}

func TestKeysKnownInAdvanceWithTheirOwnTypesAreFieldsNamedWithTheBrackets(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/f", func(_ context.Context, in struct{ fixedFilterQuery }) (fixedFilterQuery, error) {
			return in.fixedFilterQuery, nil
		})
	})
	if r := getMap(srv, "/f?filter[name]=x&filter%5Bage%5D=3"); r.Status != 200 || r.Text() != `{"name":"x","age":3}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

type commaHintIn struct {
	Status []string `query:"status" validate:"dive,oneof=active inactive"`
	IDs    []int64  `query:"ids"`
	Tags   []string `query:"tags,comma" validate:"dive,oneof=a b"`
}

func TestAnElementWithACommaInARepeatedKeyListSaysToTagTheFieldComma(t *testing.T) {
	app := bites.New()
	app.Public().Get("/x", func(context.Context, commaHintIn) (bites.NoContent, error) { return bites.NoContent{}, nil })
	c := bitetest.New(t, app)

	body := c.Get("/x?status=active,inactive&ids=1%2C2&tags=a").Expect(400).Text()
	for _, want := range []string{
		`expected one of: active, inactive; a list is read from a repeated key (?status=a&status=b); to read one comma-separated value, tag the field query:\"status,comma\"`,
		`expected an integer; a list is read from a repeated key (?ids=a&ids=b); to read one comma-separated value, tag the field query:\"ids,comma\"`,
	} {
		if !strings.Contains(strings.ReplaceAll(body, `\u0026`, "&"), want) {
			t.Errorf("the answer %s does not contain %s", body, want)
		}
	}

	// No hint without a comma, or for a field that already splits at one.
	plain := c.Get("/x?status=gone&ids=1&tags=a,c").Expect(400).Text()
	if strings.Contains(plain, "repeated key") {
		t.Errorf("a hint where none helps: %s", plain)
	}
}

type treeNode struct {
	Name     string     `json:"name"`
	Children []treeNode `json:"children" validate:"max=50"`
}

type optTreeNode struct {
	Name     string                   `json:"name"`
	Children bites.Opt[[]optTreeNode] `json:"children" validate:"max=50"`
}

type mapTreeNode struct {
	Meta map[string]string `json:"meta"`
	Kids []mapTreeNode     `json:"kids" validate:"max=50"`
}

type keyedTreeNode struct {
	Kids map[string]keyedTreeNode `json:"kids" validate:"max=3"`
}

func TestARecursiveBodyWhoseOwnListOrMapHasARulePassesCheckAndDecodesANestedBody(t *testing.T) {
	srv := start(t, func(a *bites.App) {
		a.Public().Post("/list", func(_ context.Context, in struct{ Body []treeNode }) (int, error) {
			return len(in.Body[0].Children[0].Children), nil
		})
		a.Public().Post("/member", func(_ context.Context, in struct {
			Body struct {
				All []treeNode `json:"all"`
			}
		}) (int, error) {
			return len(in.Body.All[0].Children), nil
		})
		a.Public().Post("/opt", func(_ context.Context, in struct{ Body []optTreeNode }) (int, error) {
			return len(in.Body[0].Children.Or(nil)), nil
		})
		a.Public().Post("/map-member", func(_ context.Context, in struct{ Body []mapTreeNode }) (int, error) {
			return len(in.Body[0].Kids), nil
		})
		a.Public().Post("/keyed", func(_ context.Context, in struct{ Body map[string]keyedTreeNode }) (int, error) {
			return len(in.Body["a"].Kids), nil
		})
	})
	for path, body := range map[string]string{
		"/list":       `[{"name":"a","children":[{"name":"b","children":[{"name":"c","children":[]}]}]}]`,
		"/member":     `{"all":[{"name":"a","children":[{"name":"b","children":[]}]}]}`,
		"/opt":        `[{"name":"a","children":[{"name":"b"}]}]`,
		"/map-member": `[{"meta":{},"kids":[{"meta":{},"kids":[]}]}]`,
		"/keyed":      `{"a":{"kids":{"b":{"kids":{}}}}}`,
	} {
		r := srv.Do(bitetest.Request{Method: "POST", Target: path, Header: map[string][]string{"Content-Type": {"application/json"}}, Body: []byte(body)})
		if r.Status != 200 || r.Text() != "1" {
			t.Errorf("%s: %d %s", path, r.Status, r.Text())
		}
	}
}

type (
	cycList       []cycList
	cycMap        map[string]cycMap
	cycListOfMaps []cycMapOfLists
	cycMapOfLists map[string]cycListOfMaps
)

func TestABodyTypeThatIsItsOwnListOrMapIsDecodedAndWrittenBack(t *testing.T) {
	type members struct {
		Tree cycList           `json:"tree"`
		Keys bites.Opt[cycMap] `json:"keys"`
		Many map[string]cycMap `json:"many"`
		Mix  cycListOfMaps     `json:"mix"`
	}
	srv := start(t, func(a *bites.App) {
		a.Public().Post("/list", func(_ context.Context, in struct{ Body cycList }) (cycList, error) { return in.Body, nil })
		a.Public().Post("/map", func(_ context.Context, in struct{ Body cycMap }) (cycMap, error) { return in.Body, nil })
		a.Public().Post("/members", func(_ context.Context, in struct{ Body members }) (members, error) { return in.Body, nil })
	})
	for path, body := range map[string]string{
		"/list":    `[[[]],[]]`,
		"/map":     `{"a":{"b":{}},"c":{}}`,
		"/members": `{"tree":[[]],"keys":{"a":{}},"many":{"a":{}},"mix":[{"a":[{}]}]}`,
	} {
		if r := srv.Do(jsonReq("POST", path, body)); r.Status != 200 || r.Text() != body {
			t.Errorf("%s: %d %s", path, r.Status, r.Text())
		}
	}
	deep := strings.Repeat("[", 100) + strings.Repeat("]", 100)
	wantProblem(t, srv.Do(jsonReq("POST", "/list", deep)), 400,
		`{"title":"Bad Request","status":400,"detail":"body: nested too deeply","errors":[{"location":"body","message":"nested too deeply"}]}`)
}

// A compressed body is small on the wire and large decoded, so what a list of it costs once the
// request is already refused is what a client can be made to pay with a few bytes.
func TestAGzipBodyThatFailsAllocatesNoMoreForTheLengthOfItsList(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are not meaningful under the race detector")
	}
	type item struct{ A, B, C, D string }
	const limit = 1 << 20
	srv := startWith(t, func(app *bites.App) {
		app.Public().Post("/items", func(context.Context, struct{ Body struct{ Items []item } }) (int, error) { return 0, nil },
			bites.Decompress(), bites.MaxBody(limit))
	})
	n := (limit - 64) / len("{},")
	small := gz(t, `{"items":[`+strings.Repeat("{},", n)+`{}]}`)
	if len(small) > 4<<10 {
		t.Fatalf("the body is %d bytes on the wire", len(small))
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r := srv.Do(gzReq("/items", small, "gzip"))
	runtime.ReadMemStats(&after)
	if r.Status != 400 || !strings.Contains(r.Text(), `"truncated":true`) {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	// The decoded body itself, once or twice over, and no list of 64-byte items beside it.
	if got := after.TotalAlloc - before.TotalAlloc; got > 8*limit {
		t.Errorf("%d bytes on the wire allocate %d", len(small), got)
	}
}

// A text value of a path, a query or a form is UTF-8, as the text of a JSON body is; a header
// value keeps the bytes it was sent with, since Latin-1 is legal there.

type utf8Query struct {
	S    string                       `query:"s"`
	Tags bites.Opt[[]string]          `query:"tags"`
	CSV  bites.Opt[[]string]          `query:"csv,comma"`
	M    bites.Opt[map[string]string] `query:"m"`
	N    bites.Opt[map[string]int]    `query:"n"`
}

type utf8Path struct {
	ID string `path:"id"`
}

type utf8Form struct {
	Form struct {
		Name string              `form:"name"`
		Tags bites.Opt[[]string] `form:"tags"`
	}
}

func multipartText(name, value string) bitetest.Request {
	body := "--b\r\nContent-Disposition: form-data; name=\"" + name + "\"\r\n\r\n" + value + "\r\n--b--\r\n"
	return bitetest.Request{Method: "POST", Target: "/mp", Body: []byte(body), Header: map[string][]string{"Content-Type": {"multipart/form-data; boundary=b"}}}
}

type utf8Multipart struct {
	Form struct {
		Name  bites.Opt[string]         `form:"name"`
		Tags  bites.Opt[[]string]       `form:"tags"`
		Photo bites.Opt[bites.FormFile] `form:"photo" validate:"maxsize=1KiB"`
	}
}

func utf8App(app *bites.App) {
	app.Public().Get("/q", echo[utf8Query])
	app.Public().Get("/p/{id}", echo[utf8Path])
	app.Public().Post("/f", func(_ context.Context, in utf8Form) (bites.NoContent, error) { return bites.NoContent{}, nil })
	app.Public().Post("/mp", func(_ context.Context, in utf8Multipart) (bites.NoContent, error) { return bites.NoContent{}, nil })
}

func wantUTF8Problem(t *testing.T, r *bitetest.Response, loc string) {
	t.Helper()
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"`+loc+`: expected valid UTF-8 text","errors":[{"location":"`+loc+`","message":"expected valid UTF-8 text","rule":"type"}]}`)
}

func TestAQueryValueThatIsNotValidUTF8IsA400NamingIt(t *testing.T) {
	c := start(t, utf8App)
	for target, loc := range map[string]string{
		"/q?s=%FF%FEabc":         "query.s",
		"/q?s=\xff":              "query.s",
		"/q?s=a&tags=a&tags=%FF": "query.tags",
		"/q?s=a&csv=a,%FF":       "query.csv",
	} {
		wantUTF8Problem(t, c.Do(req("GET", target)), loc)
	}
}

func TestAMapKeyOrValueThatIsNotValidUTF8IsA400NamingIt(t *testing.T) {
	c := start(t, utf8App)
	for target, loc := range map[string]string{
		"/q?s=a&m[%FF]=1":  "query.m",
		"/q?s=a&m[k]=%FF":  "query.m[k]",
		"/q?s=a&n[%FF]=1":  "query.n",
		"/q?s=a&n[k]=%FF1": "query.n[k]",
	} {
		wantUTF8Problem(t, c.Do(req("GET", target)), loc)
	}
}

func TestAPathValueThatIsNotValidUTF8IsA400NamingIt(t *testing.T) {
	wantUTF8Problem(t, start(t, utf8App).Do(req("GET", "/p/%FF")), "path.id")
}

func TestAUrlencodedFormValueThatIsNotValidUTF8IsA400NamingIt(t *testing.T) {
	c := start(t, utf8App)
	for body, loc := range map[string]string{"name=%ff": "form.name", "name=\xff": "form.name", "name=a&tags=%ff": "form.tags"} {
		r := c.Do(bitetest.Request{Method: "POST", Target: "/f", Body: []byte(body), Header: map[string][]string{"Content-Type": {"application/x-www-form-urlencoded"}}})
		wantUTF8Problem(t, r, loc)
	}
}

func TestAMultipartTextPartThatIsNotValidUTF8IsA400NamingIt(t *testing.T) {
	c := start(t, utf8App)
	wantUTF8Problem(t, c.Do(multipartText("name", "\xff")), "form.name")
	wantUTF8Problem(t, c.Do(multipartText("tags", "\xff")), "form.tags")
}

func TestAHeaderValueWithALatin1ByteStillReachesTheHandler(t *testing.T) {
	var got string
	c := start(t, func(app *bites.App) {
		app.Public().Get("/h", func(_ context.Context, in struct {
			Name string `header:"X-Name"`
		}) (bites.NoContent, error) {
			got = in.Name
			return bites.NoContent{}, nil
		})
	})
	c.Do(bitetest.Request{Method: "GET", Target: "/h", Header: map[string][]string{"X-Name": {"Jos\xe9"}}}).Expect(204)
	if got != "Jos\xe9" {
		t.Errorf("got %q", got)
	}
}

func TestABadEscapeReportsOneErrorForTheField(t *testing.T) {
	c := start(t, utf8App)
	wantProblem(t, c.Do(req("GET", "/q?s=%zz")), 400, `{"title":"Bad Request","status":400,"detail":"query.s: expected a valid percent-encoded value","errors":[{"location":"query.s","message":"expected a valid percent-encoded value"}]}`)
	r := c.Do(bitetest.Request{Method: "POST", Target: "/f", Body: []byte("name=%zz"), Header: map[string][]string{"Content-Type": {"application/x-www-form-urlencoded"}}})
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"form.name: expected a valid percent-encoded value","errors":[{"location":"form.name","message":"expected a valid percent-encoded value"}]}`)
}

func TestAnEmptyQueryKeyIsA400(t *testing.T) {
	c := start(t, utf8App)
	for _, target := range []string{"/q?=x&s=a", "/q?s=a&="} {
		wantProblem(t, c.Do(req("GET", target)), 400, `{"title":"Bad Request","status":400,"detail":"query: a query parameter with no name is not accepted","errors":[{"location":"query","message":"a query parameter with no name is not accepted"}]}`)
	}
}
