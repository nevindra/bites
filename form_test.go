package bites_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

type formFields struct {
	Name string `validate:"min=1"`
	Tags bites.Opt[[]string]
	Page bites.Opt[int]
	Age  int `validate:"min=1"`
}

type formIn struct{ Form formFields }

type formOut struct {
	Name string   `json:"name"`
	Tags []string `json:"tags"`
	Page int      `json:"page"`
	Set  bool     `json:"set"`
	Age  int      `json:"age"`
}

func formHandler(_ context.Context, in formIn) (formOut, error) {
	p, set := in.Form.Page.Get()
	return formOut{string(in.Form.Name), in.Form.Tags.Or(nil), p, set, int(in.Form.Age)}, nil
}

func formReq(body string) bitetest.Request {
	return bitetest.Request{Method: "POST", Target: "/f", Body: []byte(body),
		Header: map[string][]string{"Content-Type": {"application/x-www-form-urlencoded"}}}
}

func formApp(opts ...bites.RouteOption) func(*bites.App) {
	return func(app *bites.App) { app.Public().Post("/f", formHandler, opts...) }
}

const formOK = `{"name":"Ada Lovelace","tags":["a","b c"],"page":2,"set":true,"age":36}`

func TestAFormBodyIsDecodedLikeAQueryWithListsOptAndValidateTags(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := start(t, formApp())
	r := srv.Do(formReq("name=Ada+Lovelace&tags=a&tags=b%20c&page=2&age=36"))
	if r.Status != 200 || r.Text() != formOK {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = srv.Do(formReq("name=Ada&age=1"))
	if want := `{"name":"Ada","tags":[],"page":0,"set":false,"age":1}`; r.Status != 200 || r.Text() != want {
		t.Fatalf("an absent list and an absent Opt are allowed: %d %s", r.Status, r.Text())
	}
}

func TestAFormBodyMayCarryACharsetAndAnyCaseInItsContentType(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := start(t, formApp())
	q := formReq("name=Ada&age=1")
	q.Header["Content-Type"] = []string{"Application/X-WWW-Form-Urlencoded; charset=UTF-8"}
	if r := srv.Do(q); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAFormFieldThatIsWrongIsA400NamingBodyDotTheField(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := start(t, formApp())
	r := srv.Do(formReq("name=&page=x&age=0&tags=ok"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"errors":[`+
		`{"location":"form.name","message":"must be at least 1 characters","rule":"length","min":1},`+
		`{"location":"form.page","message":"expected an integer","rule":"type"},`+
		`{"location":"form.age","message":"expected an integer of at least 1","rule":"range","min":1}]}`)
	r = srv.Do(formReq("age=3"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"errors":[{"location":"form.name","message":"required","rule":"required"}]}`)
	r = srv.Do(formReq("name=a&age=3&age=4"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"errors":[{"location":"form.age","message":"sent more than once"}]}`)
}

func TestAnEmptyFormBodyIsAFormWithNoFieldsSoRequiredFieldsAreMissing(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := start(t, formApp())
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/f"})
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"errors":[{"location":"form.name","message":"required","rule":"required"},{"location":"form.age","message":"required","rule":"required"}]}`)
}

func TestAFormListElementThatIsWrongNamesItsIndex(t *testing.T) {
	type in struct {
		Form struct{ N []int }
	}
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/f", func(_ context.Context, in in) (int, error) { return len(in.Form.N), nil })
	})
	r := srv.Do(formReq("n=1&n=x&n=3"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"errors":[{"location":"form.n[1]","message":"expected an integer","rule":"type"}]}`)
}

func TestAFormBodyWithAFieldTheTypeDoesNotHaveIsRefusedUnlessTheRouteAcceptsUnknownMembers(t *testing.T) {
	bites.NeedsRuleTags(t)
	r := start(t, formApp()).Do(formReq("name=a&age=1&extra=1&x%20y=2"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"errors":[{"location":"form.extra","message":"unknown field"},{"location":"form.x y","message":"unknown field"}]}`)
	r = start(t, formApp(bites.AcceptUnknownMembers())).Do(formReq("name=a&age=1&extra=1"))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	long := strings.Repeat("k", 100)
	r = start(t, formApp()).Do(formReq("name=a&age=1&" + long + "=1"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"errors":[{"location":"form.`+long[:64]+`","message":"unknown field"}]}`)
}

func TestAFormRouteGivenAnythingButAFormIsA415AndAJSONRouteGivenAFormIsA415(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := start(t, func(app *bites.App) {
		formApp()(app)
		app.Public().Post("/j", func(_ context.Context, in struct{ Body struct{ A string } }) (string, error) { return in.Body.A, nil })
	})
	const want = `{"title":"Unsupported Media Type","status":415,"detail":"the body must be sent as application/x-www-form-urlencoded"}`
	for _, ct := range []string{"application/json", "text/plain", ""} {
		q := formReq("name=a&age=1")
		delete(q.Header, "Content-Type")
		if ct != "" {
			q.Header["Content-Type"] = []string{ct}
		}
		wantProblem(t, srv.Do(q), 415, want)
	}
	// A form with no file field is read as urlencoded only, and its 415 says why multipart is not.
	q := formReq("name=a&age=1")
	q.Header["Content-Type"] = []string{"multipart/form-data; boundary=x"}
	wantProblem(t, srv.Do(q), 415, `{"title":"Unsupported Media Type","status":415,"detail":"the body must be sent as application/x-www-form-urlencoded: this form has no file field, so it is not read as multipart/form-data"}`)
	q = formReq("a=b")
	q.Target = "/j"
	r := srv.Do(q)
	if r.Status != 415 || r.Get("content-type") != "application/problem+json" {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAFormValueWithABadPercentEscapeIsA400NamingTheField(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := start(t, formApp())
	r := srv.Do(formReq("name=%zz&age=1&tags=%4"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"errors":[`+
		`{"location":"form.name","message":"expected a valid percent-encoded value"},`+
		`{"location":"form.tags","message":"expected a valid percent-encoded value"},`+
		`{"location":"form.name","message":"required","rule":"required"}]}`)
	r = srv.Do(formReq("name=a&age=1&%zz=1"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"errors":[{"location":"form","message":"expected a valid percent-encoded value"}]}`)
}

func TestAFormBodyOfAMillionAmpersandsIsA413AndCostsOneScan(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := start(t, formApp())
	r := srv.Do(formReq(strings.Repeat("&", 1_000_000)))
	wantProblem(t, r, 413, `{"title":"Content Too Large","status":413,"detail":"request body has too many fields"}`)
}

func TestAFormFieldRepeatedPastMaxFieldsIsA413AndWithinItIsAList(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := startWith(t, formApp(), func(o *bites.Options) { o.Limits = bites.Limits{MaxFields: 5} })
	r := srv.Do(formReq("name=a&age=1&tags=1&tags=2&tags=3"))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = srv.Do(formReq("name=a&age=1&tags=1&tags=2&tags=3&tags=4"))
	if r.Status != 413 || r.Get("content-type") != "application/problem+json" {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAFormBodyOverMaxBodyIsA413(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := start(t, formApp(bites.MaxBody(16)))
	r := srv.Do(formReq("name=" + strings.Repeat("a", 100) + "&age=1"))
	if r.Status != 413 || r.Get("content-type") != "application/problem+json" {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAFormMemberIsNamedByItsFormTagOrTheNamingPolicy(t *testing.T) {
	type in struct {
		Form formNamed
	}
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/f", func(_ context.Context, in in) (string, error) {
			return in.Form.PageSize + "/" + in.Form.Odd, nil
		})
	})
	r := srv.Do(formReq("page_size=10&x-odd=7"))
	if r.Status != 200 || r.Text() != `"10/7"` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

type formNamed struct {
	PageSize string
	Odd      string `form:"x-odd"`
}

func TestAStringFromAFormBodyOutlivesItsRequest(t *testing.T) {
	bites.NeedsRuleTags(t)
	var kept []string
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/f", func(_ context.Context, in formIn) (struct{}, error) {
			kept = append(kept, string(in.Form.Name), in.Form.Tags.Or(nil)[0])
			return struct{}{}, nil
		})
	})
	srv.Do(formReq("name=Ada+Lovelace&age=1&tags=x%40y"))
	for i := 0; i < 50; i++ {
		srv.Do(formReq("name=ZZZZZZZZZZZ&age=1&tags=QQQQ"))
	}
	if kept[0] != "Ada Lovelace" || kept[1] != "x@y" {
		t.Fatalf("%q", kept)
	}
}
