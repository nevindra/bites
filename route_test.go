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
)

// Named routes and the typed URL builder (ADR 0107).

type linkShow struct {
	Path  struct{ ID int64 }
	Query struct {
		Expand bites.Opt[bool]
		Tags   []string
		Stages commaList[string]
		Since  bites.Opt[bites.Date]
		Page   int
	}
}

type linkFile struct {
	Path struct {
		Name string
		Rest string
	}
}

type linkFilter struct {
	Query struct {
		Filter map[string]string
	}
}

type linkMixed struct {
	Path   struct{ ID int64 }
	Header struct{ XTrace bites.Opt[string] }
	Body   struct{ Name string }
}

func linkQuiet() bites.Option {
	return bites.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func echoShow(_ context.Context, in linkShow) (string, error) {
	return fmt.Sprintf("%d|%v|%v|%v|%d", in.Path.ID, in.Query.Expand.Or(false), in.Query.Tags, []string(in.Query.Stages), in.Query.Page), nil
}

func echoFile(_ context.Context, in linkFile) (string, error) {
	return in.Path.Name + "|" + in.Path.Rest, nil
}

func echoFilter(_ context.Context, in linkFilter) (string, error) {
	return fmt.Sprint(len(in.Query.Filter), " ", in.Query.Filter["a b"]), nil
}

func nothing(context.Context, struct{}) (string, error) { return "", nil }

func TestARouteBuildsTheURLOfItsPatternWithTheGroupPrefixAndTheQueryTheRouteReads(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	v1 := app.Group("/api").Group("/v1")
	show := v1.Get("/users/{id}", echoShow)
	got, err := show.URL(func(in *linkShow) {
		in.Path.ID = 42
		in.Query.Expand = bites.Some(true)
		in.Query.Tags = []string{"a b", "c&d"}
		in.Query.Stages = commaList[string]{"won", "lost"}
		in.Query.Since = bites.Some(bites.Date{})
		in.Query.Page = 3
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "/api/v1/users/42?expand=true&page=3&since=0001-01-01&stages=won%2Clost&tags=a+b&tags=c%26d"
	if got != want {
		t.Fatalf("URL = %s, want %s", got, want)
	}
	srv := bitetest.Start(t, app)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: got}); r.Status != 200 || !strings.Contains(r.Text(), "42|true|[a b c&d]|[won lost]|3") {
		t.Fatalf("following the URL: %d %s", r.Status, r.Text())
	}
}

func TestARouteURLWorksBeforeTheAppServesAndAnUnsetOptIsLeftOut(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	show := app.Get("/users/{id}", echoShow)
	got, err := show.URL(func(in *linkShow) { in.Path.ID = 7 })
	if err != nil || got != "/users/7?page=0&stages=" {
		t.Fatalf("URL = %q, %v; an Opt that is unset is left out, and a required field is written as its zero value", got, err)
	}
}

func TestAPathValueIsEscapedPerSegmentAndAWildcardKeepsItsSlashes(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	file := app.Get("/files/{name}/{rest...}", echoFile)
	srv := bitetest.Start(t, app)
	for _, tc := range []struct{ name, rest, want string }{
		{"a b", "x/y z/é", "/files/a%20b/x/y%20z/%C3%A9"},
		{"a/b", "p?q#r", "/files/a%2Fb/p%3Fq%23r"},
		{"..", "a/../b", "/files/%2E%2E/a/%2E%2E/b"},
		{"n", "", "/files/n/"},
		{"n", "dir/", "/files/n/dir/"},
	} {
		got, err := file.URL(func(in *linkFile) { in.Path.Name, in.Path.Rest = tc.name, tc.rest })
		if err != nil || got != tc.want {
			t.Errorf("URL(%q, %q) = %q, %v; want %q", tc.name, tc.rest, got, err, tc.want)
			continue
		}
		if r := srv.Do(bitetest.Request{Method: "GET", Target: got}); r.Status != 200 || r.Text() != `"`+tc.name+"|"+tc.rest+`"` {
			t.Errorf("following %s: %d %q, want the values back unchanged", got, r.Status, r.Text())
		}
	}
}

func TestAPathValueTheRouterCannotMatchIsALinkErrorNamingTheField(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	file := app.Get("/files/{name}/{rest...}", echoFile)
	for _, tc := range []struct{ name, rest, want string }{
		{"", "x", "linkFile.Path.Name: is empty"},
		{"n", "/x", "linkFile.Path.Rest: holds an empty segment"},
		{"n", "a//b", "linkFile.Path.Rest: holds an empty segment"},
	} {
		_, err := file.URL(func(in *linkFile) { in.Path.Name, in.Path.Rest = tc.name, tc.rest })
		var le *bites.LinkError
		if !errors.As(err, &le) || !strings.Contains(err.Error(), tc.want) || le.Route != "GET /files/{name}/{rest...}" {
			t.Errorf("(%q, %q): %v, want a *LinkError containing %q", tc.name, tc.rest, err, tc.want)
		}
	}
}

func TestARouteWithPathParametersNeedsAFillAndTheZeroRouteIsNoRoute(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	show := app.Get("/users/{id}", echoShow)
	if _, err := show.URL(nil); err == nil || !strings.Contains(err.Error(), "fill is nil, but the pattern has {id}") {
		t.Fatalf("a nil fill for a route with a path parameter: %v", err)
	}
	home := app.Get("/{$}", nothing)
	if got, err := home.URL(nil); err != nil || got != "/" {
		t.Fatalf("a route with no parameter takes a nil fill: %q, %v", got, err)
	}
	var zero bites.Route[linkShow]
	if _, err := zero.URL(nil); err == nil || !strings.Contains(err.Error(), "the Route is the zero value") {
		t.Fatalf("the zero Route: %v", err)
	}
}

func TestAFillThatSetsAFieldNoURLCarriesIsRefusedNamingTheField(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	mixed := app.Post("/m/{id}", func(context.Context, linkMixed) (string, error) { return "", nil })
	_, err := mixed.URL(func(in *linkMixed) { in.Path.ID = 1; in.Body.Name = "x" })
	if err == nil || !strings.Contains(err.Error(), "linkMixed.Body") || !strings.Contains(err.Error(), "outside Path and Query") {
		t.Fatalf("a fill that sets the Body: %v", err)
	}
	_, err = mixed.URL(func(in *linkMixed) { in.Path.ID = 1; in.Header.XTrace = bites.Some("t") })
	if err == nil || !strings.Contains(err.Error(), "linkMixed.Header") {
		t.Fatalf("a fill that sets a Header: %v", err)
	}
	if got, err := mixed.URL(func(in *linkMixed) { in.Path.ID = 1 }); err != nil || got != "/m/1" {
		t.Fatalf("a fill that sets only the Path: %q, %v", got, err)
	}
}

func TestAMapInTheQueryIsWrittenAsItsMembersAndARequiredEmptyMapIsRefused(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	filter := app.Get("/f", echoFilter)
	got, err := filter.URL(func(in *linkFilter) { in.Query.Filter = map[string]string{"a b": "x&y"} })
	if err != nil || got != "/f?filter%5Ba+b%5D=x%26y" {
		t.Fatalf("URL = %q, %v", got, err)
	}
	srv := bitetest.Start(t, app)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: got}); r.Status != 200 || r.Text() != `"1 x&y"` {
		t.Fatalf("following the URL: %d %q", r.Status, r.Text())
	}
	if _, err := filter.URL(nil); err == nil || !strings.Contains(err.Error(), "a map with no member") {
		t.Fatalf("a required map with no member: %v", err)
	}
	if _, err := filter.URL(func(in *linkFilter) { in.Query.Filter = map[string]string{"a[b]": "x"} }); err == nil || !strings.Contains(err.Error(), `"[" or "]"`) {
		t.Fatalf("a map key with a bracket: %v", err)
	}
}

type linkCSV struct {
	Query struct{ Stages commaList[string] }
}

type linkOnlyUnmarshal struct{ v string }

func (l *linkOnlyUnmarshal) UnmarshalText(b []byte) error { l.v = string(b); return nil }

type linkNoMarshal struct {
	Query struct{ V linkOnlyUnmarshal }
}

func TestAnElementTheRouteCannotReadBackIsALinkErrorSayingWhatToAdd(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	c := app.Get("/c", func(context.Context, linkCSV) (string, error) { return "", nil })
	if _, err := c.URL(func(in *linkCSV) { in.Query.Stages = commaList[string]{"a,b"} }); err == nil || !strings.Contains(err.Error(), "CSV with an element holding a comma") {
		t.Fatalf("a CSV element with a comma: %v", err)
	}
	n := app.Get("/n", func(context.Context, linkNoMarshal) (string, error) { return "", nil })
	if _, err := n.URL(nil); err == nil || !strings.Contains(err.Error(), "has no MarshalText") {
		t.Fatalf("an UnmarshalText type with no MarshalText: %v", err)
	}
}

func TestASignedRouteHasNoPlainURLAndSignURLMakesTheURLTheRouteChecks(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	other := bites.NewSigner(signKey(2))
	clk := bitetest.NewClock()
	app := bites.New(bites.WithClock(clk), linkQuiet())
	app.Public()
	file := app.Get("/files/{id}", signedHandler, bites.SignedBy(sg))
	open := app.Get("/open/{id}", signedHandler)
	srv := bitetest.Start(t, app)

	if _, err := file.URL(func(in *signedFileIn) { in.Path.ID = 7 }); err == nil || !strings.Contains(err.Error(), "Signer.SignURL") {
		t.Fatalf("a plain URL to a SignedBy route: %v", err)
	}
	u, err := sg.SignURL(file, func(in *signedFileIn) { in.Path.ID = 7; in.Query.Name = bites.Some("a b.pdf") }, signedAt)
	if err != nil {
		t.Fatal(err)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: u}); r.Status != 200 || !strings.Contains(r.Text(), "file 7 a b.pdf") {
		t.Fatalf("following %s: %d %s", u, r.Status, r.Text())
	}
	if _, err := other.SignURL(file, func(in *signedFileIn) { in.Path.ID = 7 }, signedAt); err == nil || !strings.Contains(err.Error(), "another Signer") {
		t.Fatalf("a Signer that does not check the route: %v", err)
	}
	if _, err := sg.SignURL(open, func(in *signedFileIn) { in.Path.ID = 7 }, signedAt); err == nil || !strings.Contains(err.Error(), "not checked by SignedBy") {
		t.Fatalf("a route nothing checks: %v", err)
	}
	if _, err := sg.SignURL(file, func(in *signedFileIn) { in.Path.ID = 7 }, time.Time{}); err == nil || !strings.Contains(err.Error(), "expires") {
		t.Fatalf("Sign's own refusal of a missing expiry comes through: %v", err)
	}
	var zero *bites.Signer
	if _, err := zero.SignURL(file, func(in *signedFileIn) { in.Path.ID = 7 }, signedAt); err == nil {
		t.Fatal("a nil Signer must be refused")
	}
}

type linkCreate struct{ Body struct{ Name string } }

type linkShown struct{ Path struct{ ID int64 } }

func TestACreatedLocationIsTheURLOfTheRouteThatShowsTheNewThing(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	show := app.Get("/things/{id}", func(context.Context, linkShown) (string, error) { return "", nil })
	app.Post("/things", func(_ context.Context, in linkCreate) (bites.Created[string], error) {
		loc, err := show.URL(func(s *linkShown) { s.Path.ID = 9 })
		return bites.Created[string]{Body: in.Body.Name, Location: loc}, err
	})
	srv := bitetest.Start(t, app)
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/things", Header: map[string][]string{"Content-Type": {"application/json"}}, Body: []byte(`{"name":"x"}`)})
	if r.Status != 201 || r.Get("Location") != "/things/9" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

type linkKinds struct {
	Path  struct{ ID uuid.UUID }
	Query struct {
		At    time.Time
		Ratio float64
		Mode  linkMode
		Big   uint8
		Flag  bool
	}
}

type linkMode string

func (linkMode) Values() []linkMode { return []linkMode{"fast", "slow"} }

type linkSpace struct{ Path struct{ Space string } }

type linkEmbedded struct {
	linkSpace
	Query struct{ Page int }
}

func TestEveryTextTypeAFieldMayHaveIsWrittenInTheFormTheRouteReadsBack(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	var got linkKinds
	k := app.Get("/k/{id}", func(_ context.Context, in linkKinds) (string, error) { got = in; return "", nil })
	id := uuid.MustParse("0b9ac1a2-7a43-4a35-9f3f-0a3b6f1d9c11")
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.FixedZone("", 7*3600))
	u, err := k.URL(func(in *linkKinds) {
		in.Path.ID, in.Query.At, in.Query.Ratio, in.Query.Mode, in.Query.Big, in.Query.Flag = id, at, 0.25, "fast", 200, true
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := bitetest.Start(t, app)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: u}); r.Status != 200 {
		t.Fatalf("following %s: %d %s", u, r.Status, r.Text())
	}
	if got.Path.ID != id || !got.Query.At.Equal(at) || got.Query.Ratio != 0.25 || got.Query.Mode != "fast" || got.Query.Big != 200 || !got.Query.Flag {
		t.Fatalf("the route read %+v back from %s", got, u)
	}
}

func TestAnInputThatEmbedsASectionStructGivesItsPathParametersToTheRoute(t *testing.T) {
	app := bites.New(linkQuiet())
	app.Public()
	e := app.Get("/s/{space}", func(_ context.Context, in linkEmbedded) (string, error) { return in.Path.Space, nil })
	u, err := e.URL(func(in *linkEmbedded) { in.Path.Space = "a b"; in.Query.Page = 2 })
	if err != nil || u != "/s/a%20b?page=2" {
		t.Fatalf("%q, %v", u, err)
	}
}
