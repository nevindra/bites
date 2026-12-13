package bites_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/seal"
)

// Named routes and the typed URL builder (ADR 0107).

type linkShow struct {
	ID     int64                 `path:"id"`
	Expand bites.Opt[bool]       `query:"expand"`
	Tags   []string              `query:"tags"`
	Stages []string              `query:"stages,comma"`
	Since  bites.Opt[bites.Date] `query:"since"`
	Page   int                   `query:"page"`
}

type linkPaged struct {
	Q      string            `query:"q"`
	Limit  int               `query:"limit" default:"20"`
	Sort   string            `query:"sort" default:"asc"`
	Active bool              `query:"active" default:"true"`
	Quiet  bool              `query:"quiet" default:"false"`
	Since  bites.Opt[string] `query:"since"`
}

type linkFile struct {
	Name string `path:"name"`
	Rest string `path:"rest"`
}

type linkFilter struct {
	Filter map[string]string `query:"filter"`
}

type linkMixed struct {
	ID     int64             `path:"id"`
	XTrace bites.Opt[string] `header:"X-Trace"`
	Body   struct{ Name string }
}

func linkQuiet() bites.Options {
	return bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// linkPanic runs f and returns what it panicked with as text, "" when it did not panic.
func linkPanic(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			if err, ok := r.(error); ok {
				msg = err.Error()
				return
			}
			msg = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}

func echoShow(_ context.Context, in linkShow) (string, error) {
	return fmt.Sprintf("%d|%v|%v|%v|%d", in.ID, in.Expand.Or(false), in.Tags, []string(in.Stages), in.Page), nil
}

func echoFile(_ context.Context, in linkFile) (string, error) {
	return in.Name + "|" + in.Rest, nil
}

func echoFilter(_ context.Context, in linkFilter) (string, error) {
	return fmt.Sprint(len(in.Filter), " ", in.Filter["a b"]), nil
}

func nothing(context.Context, struct{}) (string, error) { return "", nil }

func TestARouteBuildsTheURLOfItsPatternWithTheGroupPrefixAndTheQueryTheRouteReads(t *testing.T) {
	app := bites.New(linkQuiet())

	v1 := app.Public().Group("/api").Group("/v1")
	show := v1.Get("/users/{id}", echoShow)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in linkShow
	in.ID = 42
	in.Expand = bites.Some(true)
	in.Tags = []string{"a b", "c&d"}
	in.Stages = []string{"won", "lost"}
	in.Since = bites.Some(bites.Date{})
	in.Page = 3
	got := show.URL(in)
	want := "/api/v1/users/42?expand=true&page=3&since=0001-01-01&stages=won%2Clost&tags=a+b&tags=c%26d"
	if got != want {
		t.Fatalf("URL = %s, want %s", got, want)
	}
	srv := bitetest.New(t, app)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: got}); r.Status != 200 || !strings.Contains(r.Text(), "42|true|[a b c&d]|[won lost]|3") {
		t.Fatalf("following the URL: %d %s", r.Status, r.Text())
	}
}

func TestARouteURLWorksOnceTheAppIsCheckedBeforeItServesAndAnUnsetOptIsLeftOut(t *testing.T) {
	app := bites.New(linkQuiet())

	show := app.Public().Get("/users/{id}", echoShow)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in linkShow
	in.ID = 7
	if got := show.URL(in); got != "/users/7?page=0&stages=" {
		t.Fatalf("URL = %q; an Opt that is unset is left out, and a required field is written as its zero value", got)
	}
}

func TestAQueryFieldWithADefaultIsLeftOutWhenItIsTheDefaultOrLeftAtItsZeroAndAFalseBoolIsWritten(t *testing.T) {
	app := bites.New(linkQuiet())
	list := app.Public().Get("/notes", func(context.Context, linkPaged) (string, error) { return "", nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		in   linkPaged
		want string
	}{
		{"an Input with only the required field set", linkPaged{Q: "go"}, "/notes?active=false&q=go"},
		{"every field at the default", linkPaged{Q: "go", Limit: 20, Sort: "asc", Active: true}, "/notes?q=go"},
		{"a value other than the default", linkPaged{Q: "go", Limit: 5, Sort: "desc", Active: true, Quiet: true}, "/notes?limit=5&q=go&quiet=true&sort=desc"},
		{"a required field at its zero is still written", linkPaged{Active: true}, "/notes?q="},
		{"a set Opt is written", linkPaged{Active: true, Since: bites.Some("x")}, "/notes?q=&since=x"},
	} {
		if got := list.URL(c.in); got != c.want {
			t.Errorf("%s: URL = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestARouteURLOfAnAppThatIsNotCheckedYetPanicsWithALinkErrorSayingToCheck(t *testing.T) {
	app := bites.New(linkQuiet())

	show := app.Public().Get("/users/{id}", echoShow)
	var msg string
	var le *bites.LinkError
	func() {
		defer func() {
			r := recover()
			le, _ = r.(*bites.LinkError)
			if le != nil {
				msg = le.Error()
			}
		}()
		show.URL(linkShow{})
	}()
	if le == nil || !strings.Contains(msg, "Check") {
		t.Fatalf("URL before Check: %v, want a *LinkError naming Check", msg)
	}
}

func TestAPathValueIsEscapedPerSegmentAndAWildcardKeepsItsSlashes(t *testing.T) {
	app := bites.New(linkQuiet())

	file := app.Public().Get("/files/{name}/{rest...}", echoFile)
	srv := bitetest.New(t, app)
	for _, tc := range []struct{ name, rest, want string }{
		{"a b", "x/y z/é", "/files/a%20b/x/y%20z/%C3%A9"},
		{"a/b", "p?q#r", "/files/a%2Fb/p%3Fq%23r"},
		{"..", "a/../b", "/files/%2E%2E/a/%2E%2E/b"},
		{"n", "", "/files/n/"},
		{"n", "dir/", "/files/n/dir/"},
	} {
		var in linkFile
		in.Name, in.Rest = tc.name, tc.rest
		got := file.URL(in)
		if got != tc.want {
			t.Errorf("URL(%q, %q) = %q; want %q", tc.name, tc.rest, got, tc.want)
			continue
		}
		if r := srv.Do(bitetest.Request{Method: "GET", Target: got}); r.Status != 200 || r.Text() != `"`+tc.name+"|"+tc.rest+`"` {
			t.Errorf("following %s: %d %q, want the values back unchanged", got, r.Status, r.Text())
		}
	}
}

func TestAPathValueTheRouterCannotMatchIsALinkErrorNamingTheField(t *testing.T) {
	app := bites.New(linkQuiet())

	file := app.Public().Get("/files/{name}/{rest...}", echoFile)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, rest, want string }{
		{"", "x", "linkFile.Name: is empty"},
		{"n", "/x", "linkFile.Rest: holds an empty segment"},
		{"n", "a//b", "linkFile.Rest: holds an empty segment"},
	} {
		var in linkFile
		in.Name, in.Rest = tc.name, tc.rest
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					err, _ = r.(error)
				}
			}()
			file.URL(in)
		}()
		var le *bites.LinkError
		if !errors.As(err, &le) || !strings.Contains(err.Error(), tc.want) || le.Route != "GET /files/{name}/{rest...}" {
			t.Errorf("(%q, %q): %v, want a *LinkError containing %q", tc.name, tc.rest, err, tc.want)
		}
	}
}

func TestARouteWithNoParameterBuildsItsURLFromTheZeroInputAndTheZeroRouteIsNoRoute(t *testing.T) {
	app := bites.New(linkQuiet())

	home := app.Public().Get("/{$}", nothing)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	if got := home.URL(struct{}{}); got != "/" {
		t.Fatalf("a route with no parameter takes the zero Input: %q", got)
	}
	var zero bites.Route[linkShow]
	if msg := linkPanic(func() { zero.URL(linkShow{}) }); !strings.Contains(msg, "the Route is the zero value") {
		t.Fatalf("the zero Route: %q", msg)
	}
}

func TestAnInputFieldNoURLCarriesIsNotReadSoAHandlerMayPassItsOwnInput(t *testing.T) {
	app := bites.New(linkQuiet())

	mixed := app.Public().Post("/m/{id}", func(context.Context, linkMixed) (string, error) { return "", nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in linkMixed
	in.ID = 1
	in.Body.Name = "x"
	in.XTrace = bites.Some("t")
	if got := mixed.URL(in); got != "/m/1" {
		t.Fatalf("an Input that sets the Body and a Header: %q, want /m/1", got)
	}
}

func TestAMapInTheQueryIsWrittenAsItsMembersAndARequiredEmptyMapIsRefused(t *testing.T) {
	app := bites.New(linkQuiet())
	filter := app.Public().Get("/f", echoFilter)
	srv := bitetest.New(t, app)
	var in linkFilter
	in.Filter = map[string]string{"a b": "x&y"}
	got := filter.URL(in)
	if got != "/f?filter%5Ba+b%5D=x%26y" {
		t.Fatalf("URL = %q", got)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: got}); r.Status != 200 || r.Text() != `"1 x&y"` {
		t.Fatalf("following the URL: %d %q", r.Status, r.Text())
	}
	if msg := linkPanic(func() { filter.URL(linkFilter{}) }); !strings.Contains(msg, "a map with no member") {
		t.Fatalf("a required map with no member: %q", msg)
	}
	var bad linkFilter
	bad.Filter = map[string]string{"a[b]": "x"}
	if msg := linkPanic(func() { filter.URL(bad) }); !strings.Contains(msg, `"[" or "]"`) {
		t.Fatalf("a map key with a bracket: %q", msg)
	}
}

type linkCSV struct {
	Stages []string `query:"stages,comma"`
}

type linkOnlyUnmarshal struct{ v string }

func (l *linkOnlyUnmarshal) UnmarshalText(b []byte) error { l.v = string(b); return nil }

type linkNoMarshal struct {
	V linkOnlyUnmarshal `query:"v"`
}

func TestAnElementTheRouteCannotReadBackIsALinkErrorSayingWhatToAdd(t *testing.T) {
	app := bites.New(linkQuiet())

	c := app.Public().Get("/c", func(context.Context, linkCSV) (string, error) { return "", nil })
	n := app.Public().Get("/n", func(context.Context, linkNoMarshal) (string, error) { return "", nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in linkCSV
	in.Stages = []string{"a,b"}
	if msg := linkPanic(func() { c.URL(in) }); !strings.Contains(msg, "CSV with an element holding a comma") {
		t.Fatalf("a CSV element with a comma: %q", msg)
	}
	if msg := linkPanic(func() { n.URL(linkNoMarshal{}) }); !strings.Contains(msg, "has no MarshalText") {
		t.Fatalf("an UnmarshalText type with no MarshalText: %q", msg)
	}
}

func TestASignedRouteHasNoPlainURLAndSignURLMakesTheURLTheRouteChecks(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	other := seal.NewSigner(keyOf(2))
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Hosts: []string{"test"}, Logger: linkQuiet().Logger})

	file := app.Require(seal.SignedURL(sg)).Get("/files/{id}", signedHandler)
	open := app.Public().Get("/open/{id}", signedHandler)
	srv := bitetest.New(t, app)

	var seven signedFileIn
	seven.ID = 7
	if msg := linkPanic(func() { file.URL(seven) }); !strings.Contains(msg, "Signer.SignURL") {
		t.Fatalf("a plain URL to a route behind SignedURL: %q", msg)
	}
	named := seven
	named.Name = bites.Some("a b.pdf")
	u, err := sg.SignURL(file, named, signedAt)
	if err != nil {
		t.Fatal(err)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: u}); r.Status != 200 || !strings.Contains(r.Text(), "file 7 a b.pdf") {
		t.Fatalf("following %s: %d %s", u, r.Status, r.Text())
	}
	if _, err := other.SignURL(file, seven, signedAt); err == nil || !strings.Contains(err.Error(), "another Signer") {
		t.Fatalf("a Signer that does not check the route: %v", err)
	}
	if _, err := sg.SignURL(open, seven, signedAt); err == nil || !strings.Contains(err.Error(), "not behind SignedURL") {
		t.Fatalf("a route nothing checks: %v", err)
	}
	if _, err := sg.SignURL(file, seven, time.Time{}); err == nil || !strings.Contains(err.Error(), "expires") {
		t.Fatalf("Sign's own refusal of a missing expiry comes through: %v", err)
	}
	var zero *seal.Signer
	if _, err := zero.SignURL(file, seven, signedAt); err == nil {
		t.Fatal("a nil Signer must be refused")
	}
}

type linkCreate struct{ Body struct{ Name string } }

type linkShown struct {
	ID int64 `path:"id"`
}

func TestACreatedLocationIsTheURLOfTheRouteThatShowsTheNewThing(t *testing.T) {
	app := bites.New(linkQuiet())

	show := app.Public().Get("/things/{id}", func(context.Context, linkShown) (string, error) { return "", nil })
	app.Public().Post("/things", func(_ context.Context, in linkCreate) (bites.Created[string], error) {
		var s linkShown
		s.ID = 9
		return bites.Created[string]{Body: in.Body.Name, Location: show.URL(s)}, nil
	})
	srv := bitetest.New(t, app)
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/things", Header: map[string][]string{"Content-Type": {"application/json"}}, Body: []byte(`{"name":"x"}`)})
	if r.Status != 201 || r.Get("Location") != "/things/9" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

type linkKinds struct {
	ID    uuid.UUID `path:"id"`
	At    time.Time `query:"at"`
	Ratio float64   `query:"ratio"`
	Mode  linkMode  `query:"mode" validate:"oneof=fast slow"`
	Big   uint8     `query:"big"`
	Flag  bool      `query:"flag"`
}

type linkMode string

type linkSpace struct {
	Space string `path:"space"`
}

type linkEmbedded struct {
	linkSpace
	Page int `query:"page"`
}

func TestEveryTextTypeAFieldMayHaveIsWrittenInTheFormTheRouteReadsBack(t *testing.T) {
	app := bites.New(linkQuiet())

	var got linkKinds
	k := app.Public().Get("/k/{id}", func(_ context.Context, in linkKinds) (string, error) { got = in; return "", nil })
	id := uuid.MustParse("0b9ac1a2-7a43-4a35-9f3f-0a3b6f1d9c11")
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.FixedZone("", 7*3600))
	srv := bitetest.New(t, app)
	var kin linkKinds
	kin.ID, kin.At, kin.Ratio, kin.Mode, kin.Big, kin.Flag = id, at, 0.25, "fast", 200, true
	u := k.URL(kin)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: u}); r.Status != 200 {
		t.Fatalf("following %s: %d %s", u, r.Status, r.Text())
	}
	if got.ID != id || !got.At.Equal(at) || got.Ratio != 0.25 || got.Mode != "fast" || got.Big != 200 || !got.Flag {
		t.Fatalf("the route read %+v back from %s", got, u)
	}
}

func TestAnInputThatEmbedsASectionStructGivesItsPathParametersToTheRoute(t *testing.T) {
	app := bites.New(linkQuiet())

	e := app.Public().Get("/s/{space}", func(_ context.Context, in linkEmbedded) (string, error) { return in.Space, nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in linkEmbedded
	in.Space = "a b"
	in.Page = 2
	if u := e.URL(in); u != "/s/a%20b?page=2" {
		t.Fatalf("%q", u)
	}
}
func signedHandler(_ context.Context, in signedFileIn) (string, error) {
	return fmt.Sprintf("file %d %s", in.ID, in.Name.Or("")), nil
}

type signedFileIn struct {
	ID   int64             `path:"id"`
	Name bites.Opt[string] `query:"name"`
}
