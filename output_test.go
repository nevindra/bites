package bites_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"mime"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

type none struct{}

type Item struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func TestStatusWrappersSetTheStatusTheLocationTheHeadersAndTheCookies(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/items", func(context.Context, none) (bites.Created[Item], error) {
			return bites.Created[Item]{
				Body:     Item{ID: 7, Name: "x"},
				Location: "/items/7",
				Header:   bites.Header{"Cache-Control": {"no-store"}, "X-Multi": {"a", "b"}},
				Cookies:  []bites.SetCookie{{Name: "sid", Value: "abc", MaxAge: time.Hour}},
			}, nil
		})
		app.Public().Get("/ok", func(context.Context, none) (bites.OK[Item], error) {
			return bites.OK[Item]{Body: Item{ID: 1}, ETag: bites.ETagOf("v1")}, nil
		})
		app.Public().Post("/accepted", func(context.Context, none) (bites.Accepted[Item], error) {
			return bites.Accepted[Item]{Location: "/jobs/1", ETag: bites.WeakETagOf("j1")}, nil
		})
		app.Public().Delete("/items/{id}", func(context.Context, GetUser) (bites.NoContent, error) { return bites.NoContent{}, nil })
		app.Public().Get("/cached", func(context.Context, none) (bites.NotModified, error) {
			return bites.NotModified{Header: bites.Header{"ETag": {`"v1"`}}}, nil
		})
		app.Public().Post("/login", func(context.Context, none) (bites.SeeOther, error) { return bites.SeeOther{Location: "/home"}, nil })
		app.Public().Get("/old", func(context.Context, none) (bites.RedirectPermanent, error) {
			return bites.RedirectPermanent{Location: "/new"}, nil
		})
		app.Public().Get("/now", func(context.Context, none) (bites.Redirect, error) { return bites.Redirect{Location: "/then"}, nil })
	})
	r := srv.Do(req("POST", "/items"))
	if r.Status != 201 || r.Text() != `{"id":7,"name":"x"}` || r.Get("location") != "/items/7" || r.Get("content-type") != "application/json" ||
		r.Get("cache-control") != "no-store" || strings.Join(r.Header["x-multi"], ",") != "a,b" ||
		r.Get("set-cookie") != "sid=abc; Path=/; Max-Age=3600; HttpOnly; Secure; SameSite=Lax" {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
	if r := srv.Do(req("GET", "/ok")); r.Status != 200 || r.Get("etag") != `"v1"` || r.Text() != `{"id":1,"name":""}` {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
	if r := srv.Do(req("POST", "/accepted")); r.Status != 202 || r.Get("location") != "/jobs/1" || r.Get("etag") != `W/"j1"` {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := srv.Do(req("DELETE", "/items/3")); r.Status != 204 || len(r.Body) != 0 || r.Get("content-type") != "" {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Body)
	}
	if r := srv.Do(req("GET", "/cached")); r.Status != 304 || len(r.Body) != 0 || r.Get("etag") != `"v1"` {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Body)
	}
	if r := srv.Do(req("POST", "/login")); r.Status != 303 || r.Get("location") != "/home" || r.Get("content-type") != "" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := srv.Do(req("GET", "/old")); r.Status != 308 || r.Get("location") != "/new" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := srv.Do(req("GET", "/now")); r.Status != 307 || r.Get("location") != "/then" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestARedirectWithAnEmptyLocationIsA500NamingTheRouteAndTheType(t *testing.T) {
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/r", func(context.Context, none) (bites.Redirect, error) { return bites.Redirect{}, nil })
		app.Public().Get("/p", func(context.Context, none) (bites.RedirectPermanent, error) { return bites.RedirectPermanent{}, nil })
		app.Public().Post("/s", func(context.Context, none) (bites.SeeOther, error) { return bites.SeeOther{}, nil })
	})
	wantProblem(t, srv.Do(req("GET", "/r")), 500, `{"title":"Internal Server Error","status":500}`)
	wantProblem(t, srv.Do(req("GET", "/p")), 500, `{"title":"Internal Server Error","status":500}`)
	wantProblem(t, srv.Do(req("POST", "/s")), 500, `{"title":"Internal Server Error","status":500}`)
	for _, want := range []string{"GET /r: a Redirect has an empty Location", "GET /p: a RedirectPermanent has an empty Location", "POST /s: a SeeOther has an empty Location: a redirect names where to go, so set Location"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q: %s", want, logs)
		}
	}
}

func TestAnETagInTheHeaderOfAnOKACreatedOrAnAcceptedIsALogged500NamingTheField(t *testing.T) {
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/ok", func(context.Context, none) (bites.OK[Item], error) {
			return bites.OK[Item]{Header: bites.Header{"Etag": {`"v1"`}}}, nil
		})
		app.Public().Post("/acc", func(context.Context, none) (bites.Accepted[Item], error) {
			out := bites.Accepted[Item]{ETag: bites.ETagOf("2")}
			out.Header.Set("ETag", `"v1"`)
			return out, nil
		})
	})
	wantProblem(t, srv.Do(req("GET", "/ok")), 500, `{"title":"Internal Server Error","status":500}`)
	wantProblem(t, srv.Do(req("POST", "/acc")), 500, `{"title":"Internal Server Error","status":500}`)
	for _, want := range []string{"an OK has an ETag in its Header: give it in the ETag field, as bites.ETagOf(version)", "an Accepted has an ETag in its Header"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q: %s", want, logs)
		}
	}
}

func TestAHeaderTheHandlerSetsCannotBreakTheFramingAndContentTypeReplacesJSON(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/h", func(context.Context, none) (bites.OK[Item], error) {
			return bites.OK[Item]{Header: bites.Header{"Content-Length": {"1"}, "Connection": {"upgrade"}, "Content-Type": {"application/vnd.x+json"}, "X-Evil": {"a\r\nSet-Cookie: pwn=1"}}}, nil
		})
	})
	r := srv.Do(req("GET", "/h"))
	if r.Status != 200 || r.Get("content-type") != "application/vnd.x+json" || r.Get("connection") != "" || r.Get("set-cookie") != "" || len(r.Body) == 0 {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Body)
	}
}

func TestACookieIsRefusedAs500WhenItsNameOrValueCouldSplitTheHeader(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/c", func(context.Context, none) (bites.NoContent, error) {
			return bites.NoContent{Cookies: []bites.SetCookie{{Name: "a", Value: "b;c"}}}, nil
		})
	})
	wantProblem(t, srv.Do(req("GET", "/c")), 500, `{"title":"Internal Server Error","status":500}`)
}

func TestACookieLoosensItsDefaultsOnlyWhenTheCodeSaysSo(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/c", func(context.Context, none) (bites.NoContent, error) {
			return bites.NoContent{Cookies: []bites.SetCookie{
				{Name: "a", Value: "1"},
				{Name: "b", Value: "2", Path: "/app", Domain: "example.com", SameSite: bites.Strict, NotHttpOnly: true, NotSecure: true},
				{Name: "gone", MaxAge: -1, Expires: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
			}}, nil
		})
	})
	r := srv.WithHeader("Host", "example.com").Do(req("GET", "/c"))
	want := []string{
		"a=1; Path=/; HttpOnly; Secure; SameSite=Lax",
		"b=2; Path=/app; Domain=example.com; SameSite=Strict",
		"gone=; Path=/; Expires=Fri, 02 Jan 2026 03:04:05 GMT; Max-Age=0; HttpOnly; Secure; SameSite=Lax",
	}
	if strings.Join(r.Header["set-cookie"], "\n") != strings.Join(want, "\n") {
		t.Fatalf("%q", r.Header["set-cookie"])
	}
}

func TestTextIsPlainUTF8TextAndBytesIsAnyContentTypeWrittenAsTheyAre(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/t", func(context.Context, none) (bites.Text, error) {
			return bites.Text{Body: "café \"quoted\"\n", Header: bites.Header{"X-A": {"1"}}, Cookies: []bites.SetCookie{{Name: "s", Value: "1"}}}, nil
		})
		app.Public().Get("/b", func(context.Context, none) (bites.Bytes, error) {
			return bites.Bytes{ContentType: "text/csv; charset=utf-8", Body: []byte("a,b\n1,2\n")}, nil
		})
		app.Public().Get("/e", func(context.Context, none) (bites.Text, error) { return bites.Text{}, nil })
		app.Public().Get("/o", func(context.Context, none) (bites.Text, error) {
			return bites.Text{Body: "x", Header: bites.Header{"Content-Type": {"text/markdown"}}}, nil
		})
		app.Public().Get("/d", func(context.Context, none) (any, error) {
			return bites.Bytes{ContentType: "image/png", Body: []byte{0x89, 'P'}}, nil
		}, bites.Returns[bites.Bytes]())
	})
	r := srv.Do(req("GET", "/t"))
	if r.Status != 200 || r.Get("content-type") != "text/plain; charset=utf-8" || r.Text() != "café \"quoted\"\n" ||
		r.Get("x-a") != "1" || r.Get("set-cookie") == "" {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Body)
	}
	if r := srv.Do(req("GET", "/b")); r.Status != 200 || r.Get("content-type") != "text/csv; charset=utf-8" || r.Text() != "a,b\n1,2\n" {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Body)
	}
	if r := srv.Do(req("GET", "/e")); r.Status != 200 || r.Get("content-type") != "text/plain; charset=utf-8" || len(r.Body) != 0 {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Body)
	}
	if r := srv.WithoutContractCheck().Do(req("GET", "/o")); r.Get("content-type") != "text/markdown" || r.Text() != "x" {
		t.Fatalf("%v", r.Header)
	}
	if r := srv.Do(req("GET", "/d")); r.Get("content-type") != "image/png" || string(r.Body) != "\x89P" {
		t.Fatalf("%v %q", r.Header, r.Body)
	}
}

func TestBytesWithAContentTypeThatIsNotATypeAndSubtypeIsA500AndLogged(t *testing.T) {
	for _, ct := range []string{"", "text", "/csv", "text/", "te xt/csv", "text/csv\r\nSet-Cookie: x=1"} {
		srv, logs := startLogged(t, func(app *bites.App) {
			app.Public().Get("/b", func(context.Context, none) (bites.Bytes, error) {
				return bites.Bytes{ContentType: ct, Body: []byte("x")}, nil
			})
		})
		r := srv.Do(req("GET", "/b"))
		wantProblem(t, r, 500, `{"title":"Internal Server Error","status":500}`)
		if !strings.Contains(logs.String(), "a Bytes has the content type") {
			t.Fatalf("%q: log: %s", ct, logs)
		}
	}
}

type Result interface{ isResult() }

type okResult struct{ N int }

func (okResult) isResult() {}

func TestAHandlerThatAnswersSeveralStatusesReturnsAnInterfaceTheWrappersFill(t *testing.T) {
	type either interface{}
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/v", func(_ context.Context, in struct {
			Kind string `query:"kind"`
		}) (either, error) {
			switch in.Kind {
			case "created":
				return bites.Created[Item]{Body: Item{ID: 1}, Location: "/v/1"}, nil
			case "none":
				return bites.NoContent{}, nil
			case "plain":
				return Item{ID: 2}, nil
			case "ptr":
				return &bites.Accepted[Item]{Body: Item{ID: 3}}, nil
			case "nil":
				return nil, nil
			}
			return make(chan int), nil
		}, bites.Returns[bites.Created[Item]](), bites.Returns[bites.NoContent](), bites.Returns[Item](), bites.Returns[bites.Accepted[Item]]())
	})
	cases := map[string]struct {
		status int
		body   string
	}{
		"created": {201, `{"id":1,"name":""}`}, "none": {204, ""}, "plain": {200, `{"id":2,"name":""}`}, "ptr": {202, `{"id":3,"name":""}`},
		"nil": {500, `{"title":"Internal Server Error","status":500}`}, "chan": {500, `{"title":"Internal Server Error","status":500}`},
	}
	for kind, want := range cases {
		r := srv.Do(req("POST", "/v?kind="+kind))
		if r.Status != want.status || r.Text() != want.body {
			t.Errorf("%s: %d %s, want %d %s", kind, r.Status, r.Text(), want.status, want.body)
		}
	}
}

func TestAStatusErrorIsFoundThroughWrappingAndOnlyItsMessageReachesTheClient(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/e", func(_ context.Context, in struct {
			Kind string `query:"kind"`
		}) (none, error) {
			switch in.Kind {
			case "wrapped":
				return none{}, fmt.Errorf("load user 7 from db host-1: %w", bites.NotFound("no such user"))
			case "joined":
				return none{}, errors.Join(errors.New("log me"), bites.Conflict("name taken"))
			case "member":
				return none{}, bites.Forbidden("not yours").WithCode("owner_only")
			case "bad":
				return none{}, bites.NewError(200, "not an error status")
			case "empty":
				return none{}, bites.NewError(418, "")
			}
			return none{}, errors.New("connection to db-3 refused: password=hunter2")
		})
	})
	cases := map[string]struct {
		status int
		body   string
	}{
		"wrapped": {404, `{"title":"Not Found","status":404,"detail":"no such user"}`},
		"joined":  {409, `{"title":"Conflict","status":409,"detail":"name taken"}`},
		"member":  {403, `{"title":"Forbidden","status":403,"detail":"not yours","code":"owner_only"}`},
		"bad":     {500, `{"title":"Internal Server Error","status":500}`},
		"empty":   {418, `{"title":"Status 418","status":418}`},
		"plain":   {500, `{"title":"Internal Server Error","status":500}`},
	}
	for kind, want := range cases {
		r := srv.Do(req("GET", "/e?kind="+kind))
		if r.Status != want.status || r.Text() != want.body || r.Get("content-type") != "application/problem+json" {
			t.Errorf("%s: %d %s, want %d %s", kind, r.Status, r.Text(), want.status, want.body)
		}
	}
}

func TestAnUnknownErrorIsLoggedWithTheRequestAndNotShown(t *testing.T) {
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/e", func(context.Context, none) (none, error) { return none{}, errors.New("db password=hunter2") })
	})
	r := srv.Do(req("GET", "/e"))
	if strings.Contains(r.Text(), "hunter2") || !strings.Contains(logs.String(), "hunter2") || !strings.Contains(logs.String(), "path=/e") {
		t.Fatalf("body %s\nlog %s", r.Text(), logs)
	}
}

func TestAPanicInAHandlerIsA500AndTheNextRequestIsServed(t *testing.T) {
	srv, _ := startLogged(t, func(app *bites.App) {
		app.Public().Get("/p", func(context.Context, none) (none, error) { panic("boom") })
		app.Public().Get("/ok", func(context.Context, none) (string, error) { return "fine", nil })
	})
	wantProblem(t, srv.Do(req("GET", "/p")), 500, `{"title":"Internal Server Error","status":500}`)
	if r := srv.Do(req("GET", "/ok")); r.Text() != `"fine"` {
		t.Fatalf("%s", r.Text())
	}
}

func TestAClientThatLeavesCancelsTheHandlersContextAndNothingIsLoggedAsAnError(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan error, 1)
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ none) (none, error) {
			close(started)
			<-ctx.Done()
			finished <- ctx.Err()
			return none{}, ctx.Err()
		})
	})
	c := srv.Conn("203.0.113.9:1")
	fmt.Fprint(c, "GET /slow HTTP/1.1\r\nHost: x\r\n\r\n")
	<-started
	c.Close()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ctx.Err() = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler's context was not cancelled")
	}
	time.Sleep(20 * time.Millisecond)
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("a departed client was logged as an error: %s", logs)
	}
}

var _ = bitetest.NewClock

// held is a pointer-shaped type: an interface holds its map directly, with no box to read it from.
type held struct{ M map[string]int }

func TestAnInterfaceReturnIsAnsweredByTheTypeTheRouteDeclaredWhetherReturnedByValueOrPointer(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/v", func(_ context.Context, in struct {
			Kind string `query:"kind"`
		}) (Result, error) {
			switch in.Kind {
			case "value":
				return okResult{N: 1}, nil
			case "ptr":
				return &okResult{N: 2}, nil
			}
			return (*okResult)(nil), nil
		}, bites.Returns[okResult]())
		app.Public().Get("/h", func(context.Context, none) (any, error) {
			return held{M: map[string]int{"a": 1}}, nil
		}, bites.Returns[held]())
	})
	for kind, want := range map[string]string{"value": `{"n":1}`, "ptr": `{"n":2}`} {
		if r := srv.Do(req("GET", "/v?kind="+kind)); r.Status != 200 || r.Text() != want {
			t.Errorf("%s: %d %s", kind, r.Status, r.Text())
		}
	}
	wantProblem(t, srv.Do(req("GET", "/v?kind=nil")), 500, `{"title":"Internal Server Error","status":500}`)
	if r := srv.Do(req("GET", "/h")); r.Status != 200 || r.Text() != `{"m":{"a":1}}` {
		t.Errorf("a type an interface holds directly: %d %s", r.Status, r.Text())
	}
}

func TestAnInterfaceReturnOfATypeTheRouteDidNotDeclareIsALoggedA500NamingTheDeclaration(t *testing.T) {
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/v", func(context.Context, none) (any, error) { return bites.NoContent{}, nil }, bites.Returns[bites.Created[Item]]())
	})
	wantProblem(t, srv.Do(req("GET", "/v")), 500, `{"title":"Internal Server Error","status":500}`)
	if !strings.Contains(logs.String(), "which its route does not declare: add Returns[bites.NoContent]()") {
		t.Fatalf("log: %s", logs)
	}
}

// ---- Created's Location (ADR 0013, ADR 0107) ----

type createdShow struct {
	ID int64 `path:"id"`
}

func TestACreatedWithAnEmptyLocationIsA201WithNoLocationHeaderAndNothingLogged(t *testing.T) {
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Post("/a", func(_ context.Context, in struct {
			Empty bites.Opt[bool] `query:"empty"`
		}) (bites.Created[User], error) {
			if in.Empty.Or(false) {
				return bites.Created[User]{}, nil
			}
			return bites.Created[User]{Location: "/a/1"}, nil
		})
	})
	if r := srv.Do(bitetest.Request{Method: "POST", Target: "/a"}); r.Status != 201 || r.Get("location") != "/a/1" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/a?empty=true"})
	if r.Status != 201 {
		t.Fatalf("an empty Location is %d, want a 201", r.Status)
	}
	if _, present := r.Header["location"]; present {
		t.Fatalf("no Location header at all: %v", r.Header)
	}
	if strings.Contains(logs.String(), "mistake") || strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("an optional Location is no mistake: %s", logs.String())
	}
}

func TestACreatedWhoseLocationIsBuiltWithRouteURLSendsTheTypedRoutesAddress(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		show := app.Public().Get("/things/{id}", func(context.Context, createdShow) (User, error) { return User{}, nil })
		app.Public().Post("/things", func(context.Context, Empty) (bites.Created[User], error) {
			return bites.Created[User]{Body: User{Name: "ada"}, Location: show.URL(createdShow{ID: 42})}, nil
		})
	})
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/things"})
	if r.Status != 201 || r.Get("location") != "/things/42" || !strings.Contains(r.Text(), "ada") {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
}

func TestACreatedWhoseRouteURLCannotBeBuiltIsALogged500NamingTheLinkError(t *testing.T) {
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Post("/zero", func(context.Context, Empty) (bites.Created[User], error) {
			return bites.Created[User]{Location: bites.Route[createdShow]{}.URL(createdShow{ID: 1})}, nil
		})
	})
	if r := srv.Do(bitetest.Request{Method: "POST", Target: "/zero"}); r.Status != 500 {
		t.Fatalf("/zero: %d", r.Status)
	}
	if want := "bites: URL: the Route is the zero value"; !strings.Contains(logs.String(), want) {
		t.Errorf("log lacks %q: %s", want, logs.String())
	}
}

func TestAnAcceptedSendsItsLocationWhenGivenAndNoneWhenEmpty(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/a", func(context.Context, Empty) (bites.Accepted[User], error) {
			return bites.Accepted[User]{Location: "/jobs/7"}, nil
		})
		app.Public().Post("/b", func(context.Context, Empty) (bites.Accepted[User], error) { return bites.Accepted[User]{}, nil })
	})
	if r := srv.Do(bitetest.Request{Method: "POST", Target: "/a"}); r.Status != 202 || r.Get("location") != "/jobs/7" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := srv.Do(bitetest.Request{Method: "POST", Target: "/b"}); r.Status != 202 || r.Get("location") != "" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestTheZeroHeaderOfAWrapperTakesSetAndAddWithoutPanicking(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/h", func(context.Context, Empty) (bites.OK[User], error) {
			out := bites.OK[User]{Body: User{Name: "ada"}}
			out.Header.Set("Cache-Control", "no-store")
			out.Header.Add("X-Tag", "a")
			out.Header.Add("X-Tag", "b")
			return out, nil
		})
	})
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/h"})
	if r.Status != 200 || r.Get("cache-control") != "no-store" || strings.Join(r.Header["x-tag"], ",") != "a,b" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

// attachmentCases is a download name and the exact Content-Disposition that
// mime.FormatMediaType("attachment", {"filename": name}) writes for it, recorded from the Go
// version this repository builds with. ADR 0043: a download's header is written by the standard
// library, and these are its outputs.
var attachmentCases = []struct{ name, want string }{
	{"report.pdf", `attachment; filename=report.pdf`},
	{"my report.pdf", `attachment; filename="my report.pdf"`},
	{`a"b.pdf`, `attachment; filename="a\"b.pdf"`},
	{`a\b.pdf`, `attachment; filename="a\\b.pdf"`},
	{"a/b.pdf", `attachment; filename="a/b.pdf"`}, // a separator is kept: strip it with path.Base first
	{"laporan-\u00e9.pdf", `attachment; filename*=utf-8''laporan-%C3%A9.pdf`},
	{"\u62a5\u544a.pdf", `attachment; filename*=utf-8''%E6%8A%A5%E5%91%8A.pdf`},
	{"", `attachment; filename=""`},
	{"a\nb.pdf", `attachment; filename*=utf-8''a%0Ab.pdf`}, // a line break is percent-encoded, never raw
	{"a\xffb.pdf", `attachment; filename*=utf-8''a%FFb.pdf`},
}

func TestTheStandardLibraryWritesTheContentDispositionOfADownloadAndParsesItBack(t *testing.T) {
	for _, c := range attachmentCases {
		got := mime.FormatMediaType("attachment", map[string]string{"filename": c.name})
		if got != c.want {
			t.Errorf("FormatMediaType(%q) = %q, want %q", c.name, got, c.want)
		}
		typ, params, err := mime.ParseMediaType(got)
		if err != nil || typ != "attachment" || params["filename"] != c.name {
			t.Errorf("ParseMediaType(%q) = %q %q %v, want attachment %q", got, typ, params["filename"], err, c.name)
		}
	}
	// Format returns "" only for a media type or a parameter name that is not a token, never
	// for a filename value, so with the two constant words of a download it cannot be "".
	for _, c := range []struct {
		typ    string
		params map[string]string
	}{
		{"", map[string]string{"filename": "a"}},
		{"attach ment", map[string]string{"filename": "a"}},
		{"attachment", map[string]string{"file name": "a"}},
	} {
		if got := mime.FormatMediaType(c.typ, c.params); got != "" {
			t.Errorf("FormatMediaType(%q, %v) = %q, want empty", c.typ, c.params, got)
		}
	}
}

// downloadCases is an Attachment name and the exact Content-Disposition the answer carries: the
// last element of the name, written by mime.FormatMediaType as attachmentCases records.
var downloadCases = []struct{ name, want string }{
	{"report.pdf", `attachment; filename=report.pdf`},
	{"my report.pdf", `attachment; filename="my report.pdf"`},
	{`a"b.pdf`, `attachment; filename="a\"b.pdf"`},
	{"laporan-\u00e9.pdf", `attachment; filename*=utf-8''laporan-%C3%A9.pdf`},
	{"\u62a5\u544a.pdf", `attachment; filename*=utf-8''%E6%8A%A5%E5%91%8A.pdf`},
	{"a\nb.pdf", `attachment; filename*=utf-8''a%0Ab.pdf`},
	{"a\xffb.pdf", `attachment; filename*=utf-8''a%FFb.pdf`},
	{"reports/q3.pdf", `attachment; filename=q3.pdf`},
	{`C:\exports\q3.pdf`, `attachment; filename=q3.pdf`},
	{"../../etc/passwd", `attachment; filename=passwd`},
	{"dir/", `attachment`},
	{".", `attachment`},
	{"a/..", `attachment`},
}

// oneDisposition fails unless the response carries exactly one Content-Disposition and it is want.
func oneDisposition(t *testing.T, r *bitetest.Response, want string) {
	t.Helper()
	if vs := headerValues(r, "Content-Disposition"); len(vs) != 1 || vs[0] != want {
		t.Errorf("Content-Disposition %q, want exactly one %q (status %d)", vs, want, r.Status)
	}
}

func TestBytesWithAnAttachmentNameIsADownloadOnGetHeadAndGzip(t *testing.T) {
	body := []byte(strings.Repeat("id,title\n42,Plan\n", 200)) // over the 1 KiB gzip floor
	srv := startWith(t, func(app *bites.App) {
		for i, c := range downloadCases {
			app.Public().Get("/b/"+strconv.Itoa(i), func(context.Context, none) (bites.Bytes, error) {
				return bites.Bytes{ContentType: "text/csv; charset=utf-8", Body: body, Attachment: c.name}, nil
			})
		}
	}, func(o *bites.Options) { o.Compression = &bites.Compression{} })
	for i, c := range downloadCases {
		target := "/b/" + strconv.Itoa(i)
		r := srv.Do(bitetest.Request{Method: "GET", Target: target})
		oneDisposition(t, r, c.want)
		if r.Status != 200 || len(r.Body) != len(body) {
			t.Errorf("%s: %d, %d bytes", target, r.Status, len(r.Body))
		}
		oneDisposition(t, srv.Do(bitetest.Request{Method: "HEAD", Target: target}), c.want)
		z := srv.Do(bitetest.Request{Method: "GET", Target: target, Header: map[string][]string{"Accept-Encoding": {"gzip"}}})
		oneDisposition(t, z, c.want)
		if z.Get("content-encoding") != "gzip" {
			t.Errorf("%s: not compressed, so the gzip path was not the one tested: %v", target, z.Header)
		}
	}
}

func TestAContentDispositionInHeaderReplacesTheAttachmentAndAnEmptyAttachmentSendsNone(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/inline", func(context.Context, none) (bites.Bytes, error) {
			return bites.Bytes{ContentType: "application/pdf", Body: []byte("%PDF"), Attachment: "q3.pdf",
				Header: bites.Header{"content-disposition": {`inline; filename="q3.pdf"`}}}, nil
		})
		app.Public().Get("/shown", func(context.Context, none) (bites.Bytes, error) {
			return bites.Bytes{ContentType: "application/pdf", Body: []byte("%PDF")}, nil
		})
	})
	oneDisposition(t, srv.Do(bitetest.Request{Method: "GET", Target: "/inline"}), `inline; filename="q3.pdf"`)
	if vs := headerValues(srv.Do(bitetest.Request{Method: "GET", Target: "/shown"}), "Content-Disposition"); len(vs) != 0 {
		t.Errorf("an empty Attachment sent %q", vs)
	}
}

func TestANilPointerReturnedWithANilErrorIsA500AndAMistakeNotA200Null(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Get("/u/{id}", func(_ context.Context, in GetUser) (*User, error) {
		if in.ID == 1 {
			return &User{ID: 1, Name: "Ada"}, nil
		}
		return nil, nil
	})
	c := bitetest.New(t, app)
	c.ExpectMistake("the handler returned a nil pointer and no error")
	c.Get("/u/1").Expect(200)
	c.Get("/u/2").Expect(500)
}

func TestTheWrapperConstructorsAnswerAsTheirLiteralsDo(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/ok", func(context.Context, none) (bites.OK[Item], error) { return bites.NewOK(Item{ID: 1}), nil })
		app.Public().Post("/accepted", func(context.Context, none) (bites.Accepted[Item], error) { return bites.NewAccepted(Item{ID: 2}), nil })
		app.Public().Post("/created", func(context.Context, none) (bites.Created[Item], error) {
			return bites.NewCreated(Item{ID: 3}, "/items/3"), nil
		})
		app.Public().Post("/unrouted", func(context.Context, none) (bites.Created[Item], error) {
			out := bites.NewCreated(Item{ID: 4}, "")
			out.Header.Set("Cache-Control", "no-store")
			return out, nil
		})
	})
	for _, c := range []struct {
		method, target, body, location string
		status                         int
	}{
		{"GET", "/ok", `{"id":1,"name":""}`, "", 200},
		{"POST", "/accepted", `{"id":2,"name":""}`, "", 202},
		{"POST", "/created", `{"id":3,"name":""}`, "/items/3", 201},
		{"POST", "/unrouted", `{"id":4,"name":""}`, "", 201},
	} {
		r := srv.Do(req(c.method, c.target))
		if r.Status != c.status || r.Text() != c.body || r.Get("location") != c.location {
			t.Errorf("%s: %d %q %q", c.target, r.Status, r.Text(), r.Get("location"))
		}
	}
	if got := srv.Do(req("POST", "/unrouted")).Get("cache-control"); got != "no-store" {
		t.Errorf("a header set on the constructed value is sent: %q", got)
	}
}

func TestALocationWithALineBreakCannotSplitTheResponse(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/a", func(context.Context, none) (bites.Created[Item], error) {
			return bites.NewCreated(Item{}, "/a\r\nSet-Cookie: x=1"), nil
		})
	})
	r := srv.Do(req("POST", "/a"))
	if r.Status != 201 || r.Get("set-cookie") != "" || r.Get("location") != "/a  Set-Cookie: x=1" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestSubSecondPositiveCookieMaxAgeEmitsOneSecondAndReservedWithMembersIsSkipped(t *testing.T) {
	type reservedMembers struct {
		Title string `json:"title"`
	}
	srv, _ := startLogged(t, func(app *bites.App) {
		app.Public().Get("/ck", func(context.Context, none) (bites.NoContent, error) {
			return bites.NoContent{Cookies: []bites.SetCookie{{Name: "a", Value: "1", MaxAge: 500 * time.Millisecond}}}, nil
		})
		app.Public().Get("/err", func(context.Context, none) (bites.NoContent, error) {
			return bites.NoContent{}, bites.Conflict("clash").WithMembers(reservedMembers{Title: "dup"})
		})
	})
	r := srv.Do(req("GET", "/ck"))
	if r.Status != 204 || !strings.Contains(r.Get("set-cookie"), "Max-Age=1") {
		t.Fatalf("sub-second cookie: %d %q", r.Status, r.Get("set-cookie"))
	}
	r2 := srv.Do(req("GET", "/err"))
	if r2.Status != 409 || strings.Count(r2.Text(), `"title"`) != 1 {
		t.Fatalf("reserved WithMembers emitted duplicate title: %d %s", r2.Status, r2.Text())
	}
}

// itemAnswer is the return type of a handler with four answers.
type itemAnswer = bites.OneOf4[bites.Created[Item], bites.NoContent, Item, bites.Text]

func TestAOneOfAnswersWithTheVariantTheHandlerChoseAsIfItWereReturnedAlone(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/v", func(_ context.Context, in struct {
			Kind string `query:"kind"`
		}) (itemAnswer, error) {
			switch in.Kind {
			case "created":
				return itemAnswer{}.A(bites.Created[Item]{Body: Item{ID: 1}, Location: "/v/1", Header: bites.Header{"X-A": {"1"}}}), nil
			case "none":
				return itemAnswer{}.B(bites.NoContent{}), nil
			case "plain":
				return itemAnswer{}.C(Item{ID: 2}), nil
			}
			return itemAnswer{}.D(bites.Text{Body: "hi"}), nil
		})
	})
	cases := map[string]struct {
		status      int
		body, ctype string
	}{
		"created": {201, `{"id":1,"name":""}`, "application/json"},
		"none":    {204, "", ""},
		"plain":   {200, `{"id":2,"name":""}`, "application/json"},
		"text":    {200, "hi", "text/plain; charset=utf-8"},
	}
	for kind, want := range cases {
		r := srv.Do(req("POST", "/v?kind="+kind))
		if r.Status != want.status || r.Text() != want.body || r.Get("content-type") != want.ctype {
			t.Errorf("%s: %d %q %s, want %d %q %s", kind, r.Status, r.Get("content-type"), r.Text(), want.status, want.ctype, want.body)
		}
	}
	if r := srv.Do(req("POST", "/v?kind=created")); r.Get("location") != "/v/1" || r.Get("x-a") != "1" {
		t.Errorf("the wrapper's Location and Header: %v", r.Header)
	}
}

func TestAStreamVariantOfAOneOfIsStreamedAsAStreamReturnedAlone(t *testing.T) {
	type answer = bites.OneOf2[bites.NotModified, bites.Stream]
	type fresh struct {
		Fresh bites.Opt[bool] `query:"fresh"`
	}
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/s", func(_ context.Context, in fresh) (answer, error) {
			if in.Fresh.Or(false) {
				return answer{}.A(bites.NotModified{Header: bites.Header{"ETag": {`"v1"`}}}), nil
			}
			return answer{}.B(bites.Stream{ContentType: "text/plain", Write: func(_ context.Context, w *bites.StreamWriter) error {
				_, err := w.Write([]byte("chunk"))
				return err
			}}), nil
		})
	})
	if r := srv.Do(req("GET", "/s")); r.Status != 200 || r.Text() != "chunk" || r.Get("content-type") != "text/plain" {
		t.Errorf("stream: %d %v %s", r.Status, r.Header, r.Text())
	}
	if r := srv.Do(req("GET", "/s?fresh=true")); r.Status != 304 || len(r.Body) != 0 || r.Get("etag") != `"v1"` {
		t.Errorf("not modified: %d %v %s", r.Status, r.Header, r.Text())
	}
}

func TestAOneOfWithNoVariantChosenAndNoErrorIsALogged500NamingTheOneOf(t *testing.T) {
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/v", func(context.Context, none) (bites.OneOf2[Item, bites.NoContent], error) {
			return bites.OneOf2[Item, bites.NoContent]{}, nil
		})
	})
	wantProblem(t, srv.Do(req("GET", "/v")), 500, `{"title":"Internal Server Error","status":500}`)
	if !strings.Contains(logs.String(), "the handler returned a OneOf2 with no variant chosen and no error: choose one with the method of its letter") ||
		!strings.Contains(logs.String(), "path=/v") {
		t.Fatalf("log: %s", logs)
	}
}

func TestAZeroOneOfReturnedWithAnErrorIsAnsweredByTheError(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/v", func(context.Context, none) (bites.OneOf2[Item, bites.NoContent], error) {
			return bites.OneOf2[Item, bites.NoContent]{}, bites.NewError(404, "no such item")
		})
	})
	if r := srv.Do(req("GET", "/v")); r.Status != 404 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestValueReturnsTheVariantChosenAndNilForAZeroOneOf(t *testing.T) {
	var two bites.OneOf2[Item, bites.NoContent]
	var three bites.OneOf3[Item, bites.NoContent, bites.Text]
	var four itemAnswer
	for _, c := range []struct {
		got, want any
	}{
		{two.Value(), nil}, {two.A(Item{ID: 1}).Value(), Item{ID: 1}}, {two.B(bites.NoContent{}).Value(), bites.NoContent{}},
		{three.Value(), nil}, {three.C(bites.Text{Body: "c"}).Value(), bites.Text{Body: "c"}},
		{four.Value(), nil}, {four.D(bites.Text{Body: "d"}).Value(), bites.Text{Body: "d"}},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("Value() = %#v, want %#v", c.got, c.want)
		}
	}
}

// The OneOf and the interface with Returns of the document test: the same answers, said two ways.
type docAnswer = bites.OneOf3[bites.OK[docUser], bites.Created[docUser], docUser]

func TestAOneOfIsDescribedInTheDocumentExactlyAsReturnsDescribesTheSameTypes(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Put("/a/{id}", func(context.Context, GetUser) (docAnswer, error) { return docAnswer{}, nil })
		app.Public().Put("/b/{id}", func(context.Context, GetUser) (any, error) { return nil, nil },
			bites.Returns[bites.OK[docUser]](), bites.Returns[bites.Created[docUser]](), bites.Returns[docUser]())
	})
	a, b := dig(doc, "paths", "/a/{id}", "put", "responses"), dig(doc, "paths", "/b/{id}", "put", "responses")
	if a == nil || jsonOf(a) != jsonOf(b) {
		t.Fatalf("OneOf: %s\nReturns: %s", jsonOf(a), jsonOf(b))
	}
	if dig(a, "201", "headers", "Location") == nil || dig(a, "201", "headers", "Location", "required") != nil || dig(a, "200", "content", "application/json") == nil {
		t.Errorf("%s", jsonOf(a))
	}
}

func TestTwoVariantsOfOneStatusWithDifferentSchemasAreAOneOfInTheDocument(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/v", func(context.Context, none) (bites.OneOf2[docUser, bites.Text], error) {
			return bites.OneOf2[docUser, bites.Text]{}, errors.New("unused")
		})
		app.Public().Get("/w", func(context.Context, none) (bites.OneOf2[docUser, bites.OK[Item]], error) {
			return bites.OneOf2[docUser, bites.OK[Item]]{}, errors.New("unused")
		})
	})
	if c := dig(doc, "paths", "/v", "get", "responses", "200", "content").(map[string]any); c["application/json"] == nil || c["text/plain"] == nil {
		t.Errorf("two media types of one status: %s", jsonOf(c))
	}
	if s := dig(doc, "paths", "/w", "get", "responses", "200", "content", "application/json", "schema", "oneOf"); s == nil {
		t.Errorf("two schemas of one status: %s", jsonOf(dig(doc, "paths", "/w", "get", "responses")))
	}
}

func TestATestThatProvokesAFrameworkMistakeSaysSoWithExpectMistake(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Get("/v", func(context.Context, none) (bites.OneOf2[Item, bites.NoContent], error) {
		return bites.OneOf2[Item, bites.NoContent]{}, nil
	})
	srv := bitetest.New(t, app)
	srv.ExpectMistake("with no variant chosen")
	srv.Get("/v").Expect(500)
}

type unwritable struct {
	Ratio float64                `json:"ratio"`
	Name  string                 `json:"name"`
	Items []unwritable           `json:"items"`
	Price map[string]float64     `json:"price"`
	Tags  map[string]string      `json:"tags"`
	Parts map[string]*unwritable `json:"parts"`
}

func TestAValueJSONCannotHoldIsLoggedWithTheFieldItCameFrom(t *testing.T) {
	nan, latin1 := math.NaN(), "caf\xe9"
	for _, c := range []struct {
		name string
		body unwritable
		want []string
	}{
		{"a struct member", unwritable{Ratio: nan}, []string{"at ratio: NaN and Inf cannot be written as JSON: answer a finite number"}},
		{"a list element", unwritable{Items: []unwritable{{}, {Ratio: math.Inf(1)}}}, []string{"at items[1].ratio: NaN and Inf"}},
		{"a string in a list element", unwritable{Items: []unwritable{{Name: latin1}}}, []string{"at items[0].name: a string is not valid UTF-8: clean it with strings.ToValidUTF8"}},
		{"a float map value", unwritable{Price: map[string]float64{"apple": nan}}, []string{"at price.apple: NaN and Inf"}},
		{"a string map value", unwritable{Tags: map[string]string{"origin": latin1}}, []string{"at tags.origin: a string is not valid UTF-8"}},
		{"a struct map value", unwritable{Parts: map[string]*unwritable{"lid": {Name: latin1}}}, []string{"at parts.lid.name: a string is not valid UTF-8"}},
		{"a map key", unwritable{Tags: map[string]string{latin1: "x"}}, []string{"at tags: a map key is not valid UTF-8"}},
		{"a long map key is clipped", unwritable{Price: map[string]float64{strings.Repeat("k", 200): nan}}, []string{"at price." + strings.Repeat("k", 64) + ": NaN"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, log := startLogged(t, func(a *bites.App) {
				a.Public().Get("/x", func(context.Context, Empty) (unwritable, error) { return c.body, nil })
			})
			if r := srv.Do(req("GET", "/x")); r.Status != 500 || strings.Contains(r.Text(), "apple") {
				t.Fatalf("%d %s", r.Status, r.Text())
			}
			for _, want := range c.want {
				if !strings.Contains(log.String(), want) {
					t.Errorf("the log does not say %q:\n%s", want, log.String())
				}
			}
		})
	}
}

// oauthError is a protocol's own error body, the shape RFC 6749 fixes.
const oauthError = `{"error":"invalid_grant"}`

type statusSeen struct {
	mu     sync.Mutex
	status []int
}

func (s *statusSeen) Start(ctx context.Context, _ bites.Request) context.Context { return ctx }

func (s *statusSeen) End(_ context.Context, _ bites.Request, out bites.Outcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = append(s.status, out.Status)
}

func TestABytesWithAStatusIsSentWithItItsLengthItsHeadersItsCookiesAndItsAttachment(t *testing.T) {
	seen := &statusSeen{}
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/token", func(context.Context, none) (bites.Bytes, error) {
			return bites.Bytes{Status: 400, ContentType: "application/json", Body: []byte(oauthError), Attachment: "e.json",
				Header: bites.Header{"Cache-Control": {"no-store"}}, Cookies: []bites.SetCookie{{Name: "s", Value: "1"}}}, nil
		})
		app.Public().Get("/zero", func(context.Context, none) (bites.Bytes, error) {
			return bites.Bytes{ContentType: "text/plain", Body: []byte("x")}, nil
		})
		app.Public().Get("/one", func(context.Context, none) (bites.OneOf2[bites.Bytes, bites.NoContent], error) {
			return bites.OneOf2[bites.Bytes, bites.NoContent]{}.A(bites.Bytes{Status: 503, ContentType: "text/plain", Body: []byte("later")}), nil
		})
	}, func(o *bites.Options) { o.Observers = []bites.Observer{seen} }).WithoutContractCheck()

	for _, method := range []string{"GET", "HEAD"} {
		r := srv.Do(req(method, "/token"))
		srv.WaitEnded() // the Observer sees a request end after its client has the answer
		body := oauthError
		if method == "HEAD" {
			body = ""
		}
		if r.Status != 400 || r.Text() != body || r.Get("content-length") != strconv.Itoa(len(oauthError)) || r.Get("content-type") != "application/json" ||
			r.Get("cache-control") != "no-store" || r.Get("set-cookie") == "" || r.Get("content-disposition") != `attachment; filename=e.json` {
			t.Errorf("%s: %d %v %q", method, r.Status, r.Header, r.Text())
		}
	}
	if r := srv.Do(req("GET", "/zero")); r.Status != 200 || r.Text() != "x" {
		t.Errorf("a zero Status: %d %q", r.Status, r.Text())
	}
	srv.WaitEnded()
	if r := srv.Do(req("GET", "/one")); r.Status != 503 || r.Text() != "later" {
		t.Errorf("a Bytes in a OneOf: %d %q", r.Status, r.Text())
	}
	srv.WaitEnded()
	seen.mu.Lock()
	defer seen.mu.Unlock()
	if !slices.Equal(seen.status, []int{400, 400, 200, 503}) {
		t.Errorf("an Observer, which the access log and a span are, saw %v", seen.status)
	}
}

func TestABytesWithAStatusIsCompressedAsAnyBodyIs(t *testing.T) {
	body := []byte(strings.Repeat(oauthError, 100))
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/b", func(context.Context, none) (bites.Bytes, error) {
			return bites.Bytes{Status: 400, ContentType: "application/json", Body: body}, nil
		})
	}, func(o *bites.Options) { o.Compression = &bites.Compression{} }).WithoutContractCheck()
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/b", Header: map[string][]string{"Accept-Encoding": {"gzip"}}})
	if r.Status != 400 || r.Get("content-encoding") != "gzip" || r.Get("content-length") != strconv.Itoa(len(r.Body)) || len(r.Body) >= len(body) {
		t.Errorf("%d %v, %d bytes", r.Status, r.Header, len(r.Body))
	}
}

func TestABytesWithAStatusThatHasNoBodyIsALogged500(t *testing.T) {
	for _, status := range []int{-1, 99, 100, 101, 199, 204, 304, 600} {
		srv, logs := startLogged(t, func(app *bites.App) {
			app.Public().Get("/b", func(context.Context, none) (bites.Bytes, error) {
				return bites.Bytes{Status: status, ContentType: "text/plain", Body: []byte("never sent")}, nil
			})
		})
		wantProblem(t, srv.Do(req("GET", "/b")), 500, `{"title":"Internal Server Error","status":500}`)
		if want := fmt.Sprintf("a Bytes has status %d; it must be a status that has a body, 200 to 599 except 204 and 304", status); !strings.Contains(logs.String(), want) {
			t.Errorf("%d: log: %s", status, logs)
		}
	}
	for _, status := range []int{200, 206, 599} {
		srv := start(t, func(app *bites.App) {
			app.Public().Get("/b", func(context.Context, none) (bites.Bytes, error) {
				return bites.Bytes{Status: status, ContentType: "text/plain", Body: []byte("x")}, nil
			})
		}).WithoutContractCheck()
		if r := srv.Do(req("GET", "/b")); r.Status != status || r.Text() != "x" {
			t.Errorf("%d: %d %q", status, r.Status, r.Text())
		}
	}
}
