package bites_test

import (
	"context"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/job"
)

type idNote struct {
	ID   uuid.UUID
	Text string
}

type idNoteIn struct {
	Body struct{ Text string }
}

type idNoteGet struct {
	ID uuid.UUID `path:"id"`
}

// idNotesApp is the shape an application has: a create that gives the row its identifier and a get
// that reads it back from the path.
func idNotesApp(clk *bitetest.Clock, idsMade *[]uuid.UUID) *bites.App {
	app := bites.New(bites.Options{Clock: clk})

	var show bites.Route[idNoteGet]
	app.Public().Post("/notes", func(ctx context.Context, in idNoteIn) (bites.Created[idNote], error) {
		n := idNote{ID: bites.NewID(ctx), Text: in.Body.Text}
		*idsMade = append(*idsMade, n.ID)
		return bites.Created[idNote]{Body: n, Location: show.URL(idNoteGet{ID: n.ID})}, nil
	})
	show = app.Public().Get("/notes/{id}", func(_ context.Context, in idNoteGet) (idNote, error) {
		return idNote{ID: in.ID, Text: "found"}, nil
	})
	return app
}

func TestAnIDMadeInAHandlerCarriesTheMillisecondOfTheAppsClockAndSortsAfterTheEarlierOnes(t *testing.T) {
	clk := bitetest.NewClock()
	var made []uuid.UUID
	srv := bitetest.New(t, idNotesApp(clk, &made))
	create := func() idNote {
		r := srv.Do(bitetest.Request{Method: "POST", Target: "/notes", JSON: map[string]string{"text": "x"}})
		if r.Status != 201 {
			t.Fatalf("status %d: %s", r.Status, r.Body)
		}
		return bitetest.JSON[idNote](r)
	}
	a, b := create(), create()
	clk.Advance(time.Hour)
	c := create()
	if a.ID.Compare(b.ID) >= 0 || b.ID.Compare(c.ID) >= 0 {
		t.Fatalf("ids %s, %s, %s do not sort in the order they were made", a.ID, b.ID, c.ID)
	}
	for _, id := range []uuid.UUID{a.ID, c.ID} {
		if id[6]>>4 != 7 {
			t.Fatalf("%s is version %d, want 7", id, id[6]>>4)
		}
	}
	ms := func(u uuid.UUID) int64 {
		return int64(u[0])<<40 | int64(u[1])<<32 | int64(u[2])<<24 | int64(u[3])<<16 | int64(u[4])<<8 | int64(u[5])
	}
	if got, want := ms(a.ID), clk.Now().Add(-time.Hour).UnixMilli(); got != want {
		t.Fatalf("a holds %d ms, want the clock's %d", got, want)
	}
	if got, want := ms(c.ID), clk.Now().UnixMilli(); got != want {
		t.Fatalf("c holds %d ms, want the clock's %d", got, want)
	}
}

func TestAnIDIsWrittenAsLowercaseHyphenatedTextAndReadBackFromThePath(t *testing.T) {
	clk := bitetest.NewClock()
	var made []uuid.UUID
	srv := bitetest.New(t, idNotesApp(clk, &made))
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/notes", JSON: map[string]string{"text": "x"}})
	text := made[0].String()
	if !strings.Contains(string(r.Body), `"id":"`+text+`"`) || text != strings.ToLower(text) || strings.Count(text, "-") != 4 {
		t.Fatalf("the answer %s does not carry %s as lowercase hyphenated text", r.Body, text)
	}
	got := srv.Do(bitetest.Request{Method: "GET", Target: "/notes/" + text})
	if got.Status != 200 || !strings.Contains(string(got.Body), text) {
		t.Fatalf("GET /notes/%s: %d %s", text, got.Status, got.Body)
	}
}

func TestAnIDInThePathThatIsNotAUUIDIsA400NamingPathID(t *testing.T) {
	var made []uuid.UUID
	srv := bitetest.New(t, idNotesApp(bitetest.NewClock(), &made))
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/notes/42"})
	if r.Status != 400 || !strings.Contains(string(r.Body), `"location":"path.id"`) || !strings.Contains(string(r.Body), "expected a UUID") {
		t.Fatalf("got %d %s, want a 400 naming path.id and saying it expected a UUID", r.Status, r.Body)
	}
}

func TestAnIDOnAContextOfNoAppIsAVersion7OnTheMachinesClockAndStillSorts(t *testing.T) {
	a := bites.NewID(context.Background())
	b := bites.NewID(nil) //nolint:staticcheck // a nil context is documented
	if a[6]>>4 != 7 || b[6]>>4 != 7 || a.Compare(b) >= 0 {
		t.Fatalf("%s then %s: want two version 7 ids in order", a, b)
	}
}

func TestAnIDMadeInAServiceMovesWithTheAppsClockToo(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})

	got := make(chan uuid.UUID, 1)
	app.Manage(job.Worker("ids", func(ctx context.Context) error {
		got <- bites.NewID(ctx)
		<-ctx.Done()
		return ctx.Err()
	}))
	bitetest.New(t, app)
	id := <-got
	ms := int64(id[0])<<40 | int64(id[1])<<32 | int64(id[2])<<24 | int64(id[3])<<16 | int64(id[4])<<8 | int64(id[5])
	if ms != clk.Now().UnixMilli() {
		t.Fatalf("%s holds %d ms, want the clock's %d", id, ms, clk.Now().UnixMilli())
	}
}

// UserID is how an application states one identifier per resource: a struct that embeds the uuid
// promotes its text methods, and the app is told it is a uuid (ADR 0109).
type userID struct{ uuid.UUID }

type userIDIn struct {
	ID userID `path:"id"`
}

func TestAnApplicationsOwnTypePerResourceEmbeddingAUUIDIsReadAsAUUIDOnceRegistered(t *testing.T) {
	app := bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[userID]("uuid")}})

	app.Public().Get("/users/{id}", func(_ context.Context, in userIDIn) (struct{ ID userID }, error) {
		return struct{ ID userID }{in.ID}, nil
	})
	srv := bitetest.New(t, app)
	id := bites.NewID(context.Background()).String()
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/" + id}); r.Status != 200 || !strings.Contains(string(r.Body), id) {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/x"}); r.Status != 400 || !strings.Contains(string(r.Body), `"location":"path.id"`) || !strings.Contains(string(r.Body), "expected a UUID") {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}
