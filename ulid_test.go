package bites_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/testulid"
)

type ulidDoc struct {
	ID   bites.ULID
	Text string
}

type ulidPostIn struct {
	Body struct{ Text string }
}

type ulidGetIn struct {
	ID    bites.ULID            `path:"id"`
	After bites.Opt[bites.ULID] `query:"after"`
}

type ulidSetIn struct {
	Body struct{ IDs bites.Opt[[]bites.ULID] }
}

func ulidApp(clk *bitetest.Clock, made *[]bites.ULID) *bites.App {
	app := bites.New(bites.Options{Clock: clk})

	var show bites.Route[ulidGetIn]
	app.Public().Post("/docs", func(ctx context.Context, in ulidPostIn) (bites.Created[ulidDoc], error) {
		d := ulidDoc{ID: bites.NewULID(ctx), Text: in.Body.Text}
		*made = append(*made, d.ID)
		return bites.Created[ulidDoc]{Body: d, Location: show.URL(ulidGetIn{ID: d.ID})}, nil
	})
	show = app.Public().Get("/docs/{id}", func(_ context.Context, in ulidGetIn) (ulidDoc, error) {
		return ulidDoc{ID: in.ID, Text: in.After.Or(bites.ULID{}).String()}, nil
	})
	app.Public().Put("/docs", func(_ context.Context, in ulidSetIn) (bites.NoContent, error) { return bites.NoContent{}, nil })
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Docs", Version: "1"})
	return app
}

func TestAULIDMadeInAHandlerIsStrictlyIncreasingOnAFrozenClockAndCarriesTheClocksMillisecond(t *testing.T) {
	clk := bitetest.NewClock()
	var made []bites.ULID
	srv := bitetest.Start(t, ulidApp(clk, &made))
	for range 3 {
		srv.Do(bitetest.Request{Method: "POST", Target: "/docs", JSON: map[string]string{"text": "x"}})
	}
	clk.Advance(time.Hour)
	srv.Do(bitetest.Request{Method: "POST", Target: "/docs", JSON: map[string]string{"text": "x"}})
	for i := 1; i < len(made); i++ {
		if made[i-1].Compare(made[i]) >= 0 || made[i-1].String() >= made[i].String() {
			t.Fatalf("%s then %s do not sort in the order they were made, as bytes and as text", made[i-1], made[i])
		}
	}
	u := made[3]
	ms := int64(u[0])<<40 | int64(u[1])<<32 | int64(u[2])<<24 | int64(u[3])<<16 | int64(u[4])<<8 | int64(u[5])
	if ms != clk.Now().UnixMilli() {
		t.Fatalf("%s holds %d ms, want the clock's %d", u, ms, clk.Now().UnixMilli())
	}
}

func TestAULIDIsWrittenInUpperCaseAndReadInEitherCaseFromThePathAndTheQuery(t *testing.T) {
	var made []bites.ULID
	srv := bitetest.Start(t, ulidApp(bitetest.NewClock(), &made))
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/docs", JSON: map[string]string{"text": "x"}})
	text := made[0].String()
	if !strings.Contains(string(r.Body), `"id":"`+text+`"`) || text != strings.ToUpper(text) || len(text) != 26 {
		t.Fatalf("the answer %s does not carry %s as 26 upper case characters", r.Body, text)
	}
	got := srv.Do(bitetest.Request{Method: "GET", Target: "/docs/" + strings.ToLower(text) + "?after=" + strings.ToLower(text)})
	if got.Status != 200 || !strings.Contains(string(got.Body), `"id":"`+text+`"`) || !strings.Contains(string(got.Body), `"text":"`+text+`"`) {
		t.Fatalf("GET with the lower case text: %d %s", got.Status, got.Body)
	}
}

func TestAULIDThatIsNotOneIsA400NamingTheFieldInThePathTheQueryAndTheBody(t *testing.T) {
	var made []bites.ULID
	srv := bitetest.Start(t, ulidApp(bitetest.NewClock(), &made))
	good := bites.NewULID(context.Background()).String()
	for name, c := range map[string]struct {
		req      bitetest.Request
		location string
	}{
		"path":  {bitetest.Request{Method: "GET", Target: "/docs/42"}, `"location":"path.id"`},
		"query": {bitetest.Request{Method: "GET", Target: "/docs/" + good + "?after=0194f5a2-7c3e-7b1d-9a4e-5c6d7e8f9a0b"}, `"location":"query.after"`},
		"body":  {bitetest.Request{Method: "PUT", Target: "/docs", Body: []byte(`{"ids":["` + good + `","nope"]}`), Header: map[string][]string{"Content-Type": {"application/json"}}}, `"location":"body.ids[1]"`},
	} {
		r := srv.Do(c.req)
		if r.Status != 400 || !strings.Contains(string(r.Body), c.location) || !strings.Contains(string(r.Body), "expected a ULID") {
			t.Errorf("%s: %d %s, want a 400 at %s saying it expected a ULID", name, r.Status, r.Body, c.location)
		}
	}
}

func TestAListOfULIDsMayBeRequiredToBeDistinct(t *testing.T) {
	type in struct {
		Body struct {
			IDs ulidSet `validate:"unique"`
		}
	}
	app := bites.New()

	app.Public().Put("/x", func(_ context.Context, _ in) (bites.NoContent, error) { return bites.NoContent{}, nil })
	srv := bitetest.Start(t, app)
	id := bites.NewULID(context.Background()).String()
	r := srv.Do(bitetest.Request{Method: "PUT", Target: "/x", Body: []byte(`{"ids":["` + id + `","` + strings.ToLower(id) + `"]}`), Header: map[string][]string{"Content-Type": {"application/json"}}})
	if r.Status != 400 || !strings.Contains(string(r.Body), `"location":"body.ids[1]"`) || !strings.Contains(string(r.Body), "repeats an earlier item") {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}

type ulidSet []bites.ULID

func TestTheAPIDocumentDescribesAULIDAsAStringOfFormatULIDWithItsPattern(t *testing.T) {
	var made []bites.ULID
	srv := bitetest.Start(t, ulidApp(bitetest.NewClock(), &made))
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"})
	var doc map[string]any
	if err := json.Unmarshal(r.Body, &doc); err != nil {
		t.Fatal(err)
	}
	text := string(r.Body)
	want := `"format":"ulid"`
	if strings.Count(text, want) < 3 || !strings.Contains(text, `"pattern":"^[0-7][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{25}$"`) || !strings.Contains(text, `"maxLength":26`) {
		t.Fatalf("the document does not describe the ULID in the path, the query and the body as format ulid with its pattern:\n%s", text)
	}
}

func TestAULIDCannotBeRegisteredWithATextFormatBecauseTheCoreReadsAndDescribesIt(t *testing.T) {
	defer func() {
		msg := ""
		if r := recover(); r != nil {
			msg = r.(error).Error()
		}
		if !strings.Contains(msg, `TextFormat[ULID]: bites.ULID is read, written and described by the core as format "ulid"`) {
			t.Fatalf("got %q", msg)
		}
	}()
	bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[bites.ULID]("ulid")}})
}

type foreignULIDIn struct {
	ID testulid.ULID `path:"id"`
}

func TestAULIDOfAnotherPackageIsNamedAtStartWithBitesULIDAsTheWayToGetOne(t *testing.T) {
	var logs bytes.Buffer
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})

	app.Public().Get("/docs/{id}", func(_ context.Context, in foreignULIDIn) (bites.NoContent, error) { return bites.NoContent{}, nil })
	bitetest.Start(t, app)
	out := logs.String()
	if strings.Count(out, "a ULID type of another package is read as text with no format") != 1 || !strings.Contains(out, "use bites.ULID") ||
		!strings.Contains(out, `first="GET foreignULIDIn.ID"`) {
		t.Fatalf("the start-up log does not name the type once with its field and bites.ULID:\n%s", out)
	}
}
