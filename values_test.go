package bites_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/testulid"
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
		return r.JSON[idNote]()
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
	srv := bitetest.New(t, ulidApp(clk, &made))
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
	srv := bitetest.New(t, ulidApp(bitetest.NewClock(), &made))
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
	srv := bitetest.New(t, ulidApp(bitetest.NewClock(), &made))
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
	srv := bitetest.New(t, app)
	id := bites.NewULID(context.Background()).String()
	r := srv.Do(bitetest.Request{Method: "PUT", Target: "/x", Body: []byte(`{"ids":["` + id + `","` + strings.ToLower(id) + `"]}`), Header: map[string][]string{"Content-Type": {"application/json"}}})
	if r.Status != 400 || !strings.Contains(string(r.Body), `"location":"body.ids[1]"`) || !strings.Contains(string(r.Body), "repeats an earlier item") {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}

type ulidSet []bites.ULID

func TestTheAPIDocumentDescribesAULIDAsAStringOfFormatULIDWithItsPattern(t *testing.T) {
	var made []bites.ULID
	srv := bitetest.New(t, ulidApp(bitetest.NewClock(), &made))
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
	bitetest.New(t, app)
	out := logs.String()
	if strings.Count(out, "a ULID type of another package is read as text with no format") != 1 || !strings.Contains(out, "use bites.ULID") ||
		!strings.Contains(out, `first="GET foreignULIDIn.ID"`) {
		t.Fatalf("the start-up log does not name the type once with its field and bites.ULID:\n%s", out)
	}
}

func TestADateIsMadeReadAndWrittenAsYYYYMMDDAndRefusesADayThatDoesNotExist(t *testing.T) {
	d, err := bites.NewDate(2026, time.February, 28)
	if err != nil || d.String() != "2026-02-28" || d.Year() != 2026 || d.Month() != time.February || d.Day() != 28 {
		t.Fatalf("NewDate: %v %v", d, err)
	}
	if _, err := bites.NewDate(2026, time.February, 30); !errors.Is(err, bites.ErrInvalidDate) {
		t.Errorf("2026-02-30: %v", err)
	}
	p, err := bites.ParseDate("2026-02-28")
	if err != nil || p != d || !p.Equal(d) || p.Compare(d) != 0 {
		t.Errorf("ParseDate: %v %v", p, err)
	}
	if _, err := bites.ParseDate("2026-02-28T00:00:00Z"); !errors.Is(err, bites.ErrInvalidDate) {
		t.Errorf("a timestamp: %v", err)
	}
	var u bites.Date
	if !u.IsZero() || u.String() != "0001-01-01" {
		t.Errorf("the zero Date is %v", u)
	}
	if err := u.UnmarshalText([]byte("2026-02-28")); err != nil || u != d {
		t.Errorf("UnmarshalText: %v %v", u, err)
	}
	if b, _ := d.MarshalText(); string(b) != "2026-02-28" || string(d.AppendText([]byte("x"))) != "x2026-02-28" {
		t.Errorf("MarshalText %s", b)
	}
	if err := u.UnmarshalText([]byte("2026-1-3")); !errors.Is(err, bites.ErrInvalidDate) || u != d {
		t.Errorf("a bad text: %v, and the Date became %v", err, u)
	}
}

func TestADateCountsDaysComparesAndHasMidnightOnlyInAZoneItIsGiven(t *testing.T) {
	due, _ := bites.NewDate(2026, time.March, 1)
	today, err := due.AddDays(3)
	if err != nil || today.String() != "2026-03-04" || today.Sub(due) != 3 || !due.Before(today) || !today.After(due) || today.Compare(due) != 1 {
		t.Errorf("AddDays: %v %v", today, err)
	}
	if _, err := due.AddDays(1 << 30); !errors.Is(err, bites.ErrInvalidDate) {
		t.Errorf("past 9999-12-31: %v", err)
	}
	if got := due.In(nil); !got.Equal(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("In(nil) = %v", got)
	}
	jakarta := time.FixedZone("WIB", 7*3600)
	if got := bites.DateOf(time.Date(2026, 3, 3, 1, 0, 0, 0, jakarta)); got.Day() != 3 {
		t.Errorf("DateOf takes the day in the time's own zone: %v", got)
	}
}

func TestTheZeroOptIsAbsentTheZeroNullIsNullAndSomeAndNonNullHoldEvenTheZeroValue(t *testing.T) {
	var o bites.Opt[int]
	if v, ok := o.Get(); ok || v != 0 || o.IsSet() || o.Or(7) != 7 || o.Ptr() != nil {
		t.Errorf("the zero Opt: Get %v %v, IsSet %v, Or %v, Ptr %v", v, ok, o.IsSet(), o.Or(7), o.Ptr())
	}
	s := bites.Some(0)
	if v, ok := s.Get(); !ok || v != 0 || !s.IsSet() || s.Or(5) != 0 || *s.Ptr() != 0 {
		t.Errorf("Some(0) = %#v", s)
	}
	var n bites.Null[string]
	if v, ok := n.Get(); ok || v != "" || !n.IsNull() {
		t.Errorf("the zero Null: Get %q %v", v, ok)
	}
	if v, ok := bites.NonNull("").Get(); !ok || v != "" || bites.NonNull("").IsNull() {
		t.Errorf("NonNull(\"\") is null")
	}
	if bites.Some(1) != bites.Some(1) || bites.Some(0) == (bites.Opt[int]{}) || bites.NonNull(0) == (bites.Null[int]{}) {
		t.Error("an Opt or a Null compares by presence and value")
	}
}

func TestOptOfAndPtrCrossTheBoundaryOfAPointerWithACopy(t *testing.T) {
	if bites.OptOf[int](nil).IsSet() {
		t.Error("OptOf(nil) is present")
	}
	x := 4
	o := bites.OptOf(&x)
	x = 5
	if v, _ := o.Get(); v != 4 {
		t.Errorf("OptOf kept the pointer: %d", v)
	}
	p := o.Ptr()
	*p = 9
	if v, _ := o.Get(); v != 4 {
		t.Errorf("writing through Ptr changed the Opt: %d", v)
	}
}

func TestNullOfAndPtrCrossTheBoundaryOfAPointerWithACopy(t *testing.T) {
	if !bites.NullOf[int](nil).IsNull() || (bites.Null[int]{}).Ptr() != nil {
		t.Error("NullOf(nil) is the null and the null's Ptr is nil")
	}
	zero := 0
	if n := bites.NullOf(&zero); n.IsNull() || n != bites.NonNull(0) || *n.Ptr() != 0 {
		t.Errorf("a pointer to the zero value is not null: %#v", n)
	}
	x := 4
	n := bites.NullOf(&x)
	x = 5
	if v, _ := n.Get(); v != 4 {
		t.Errorf("NullOf kept the pointer: %d", v)
	}
	p := n.Ptr()
	*p = 9
	if v, _ := n.Get(); v != 4 {
		t.Errorf("writing through Ptr changed the Null: %d", v)
	}
}

func TestAnOptOfANullAtThePointerBoundarySaysWhatNilMeans(t *testing.T) {
	var none *int
	if o := bites.Some(bites.NullOf(none)); !o.IsSet() || !o.Or(bites.NonNull(1)).IsNull() {
		t.Errorf("Some(NullOf(nil)) is a present null: %#v", o)
	}
	var absent bites.Opt[bites.Null[int]]
	if absent.Ptr() != nil {
		t.Error("an absent Opt[Null[T]] has a nil Ptr")
	}
	if p := bites.Some(bites.Null[int]{}).Ptr(); p == nil || p.Ptr() != nil {
		t.Errorf("a present null is a pointer to a Null whose Ptr is nil: %v", p)
	}
}

func TestSetThroughReflectionMakesAnOptPresentEvenWithTheZeroValue(t *testing.T) {
	var o bites.Opt[int]
	reflect.ValueOf(&o).MethodByName("Set").Call([]reflect.Value{reflect.ValueOf(0)})
	if v, ok := o.Get(); !ok || v != 0 {
		t.Errorf("after Set(0): %v %v", v, ok)
	}
}

func TestAnOptAndANullPrintWhatTheyHoldAndGoStringReadsBackAsTheGoThatMadeThem(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{fmt.Sprint(bites.Opt[int]{}), "<absent>"},
		{fmt.Sprint(bites.Some(3)), "3"},
		{fmt.Sprint(bites.Null[int]{}), "null"},
		{fmt.Sprint(bites.NonNull("x")), "x"},
		{fmt.Sprintf("%#v", bites.Some(3)), "bites.Some(3)"},
		{fmt.Sprintf("%#v", bites.NonNull("x")), `bites.NonNull("x")`},
		{fmt.Sprintf("%#v", bites.Opt[int]{}), "bites.Opt[int]{}"},
		{fmt.Sprintf("%#v", bites.Null[int]{}), "bites.Null[int]{}"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestARawJSONKeepsACopyOfTheBytesAndWritesNullWhenEmpty(t *testing.T) {
	var r bites.RawJSON[map[string]int]
	if b, _ := r.MarshalJSON(); string(b) != "null" {
		t.Errorf("an empty RawJSON writes %s", b)
	}
	in := []byte(`{"a":1}`)
	if err := r.UnmarshalJSON(in); err != nil {
		t.Fatal(err)
	}
	in[2] = 'b'
	if b, _ := r.MarshalJSON(); string(b) != `{"a":1}` {
		t.Errorf("a RawJSON writes %s", b)
	}
}

func TestAKeyIsReadFromSixtyFourHexCharactersOrFromBase64OfThirtyTwoBytes(t *testing.T) {
	raw := bytes.Repeat([]byte{0xab}, 32)
	want := keyOf(0xab)
	for name, text := range map[string]string{
		"hex":               hex.EncodeToString(raw),
		"upper case hex":    strings.ToUpper(hex.EncodeToString(raw)),
		"base64":            base64.StdEncoding.EncodeToString(raw),
		"base64 unpadded":   base64.RawStdEncoding.EncodeToString(raw),
		"base64 url":        base64.URLEncoding.EncodeToString(raw),
		"base64 url no pad": base64.RawURLEncoding.EncodeToString(raw),
	} {
		got, err := bites.ParseKey(text)
		if err != nil || got != want {
			t.Errorf("%s: ParseKey = %v, %v", name, got == want, err)
		}
		var k bites.Key
		if err := k.UnmarshalText([]byte(text)); err != nil || k != want {
			t.Errorf("%s: UnmarshalText = %v, %v", name, k == want, err)
		}
	}
}

func TestAKeyOfTheWrongLengthOrOfZerosOrOfNothingIsRefusedWithAnErrorThatNeverHoldsTheText(t *testing.T) {
	for name, c := range map[string]struct{ text, want string }{
		"empty":              {"", "the key is empty"},
		"sixteen bytes":      {base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 16)), "decodes to 16 bytes"},
		"forty bytes":        {base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 40)), "decodes to 40 bytes"},
		"zeros":              {strings.Repeat("00", 32), "all zeros"},
		"not hex or base64":  {"this is not a key!!", "not 64 hexadecimal characters or base64"},
		"sixty four non hex": {strings.Repeat("zz", 32), "decodes to"},
	} {
		_, err := bites.ParseKey(c.text)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error holding %q", name, err, c.want)
			continue
		}
		if c.text != "" && strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: the error holds the text: %v", name, err)
		}
	}
}

func TestASecretIsNotWrittenByAnEncoderALoggerOrAFormatterAndCanBeReadWithReveal(t *testing.T) {
	type settings struct {
		Token bites.Secret
		Key   bites.Key
		Name  string
	}
	st := settings{Token: bites.NewSecret("hunter2"), Key: keyOf(3), Name: "orders"}
	j, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(j), "hunter2") || !strings.Contains(string(j), `"Token":"[secret]"`) {
		t.Errorf("JSON: %s", j)
	}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	log.Info("settings", "token", st.Token, "key", st.Key, "all", st)
	if strings.Contains(buf.String(), "hunter2") || strings.Contains(buf.String(), "\x03") || !strings.Contains(buf.String(), "[secret]") || !strings.Contains(buf.String(), "[key]") {
		t.Errorf("slog: %s", buf.String())
	}
	if got, _ := st.Token.MarshalText(); string(got) != "[secret]" {
		t.Errorf("MarshalText = %q", got)
	}
	var back bites.Secret
	if err := back.UnmarshalText([]byte("from the environment")); err != nil || back.Reveal() != "from the environment" {
		t.Errorf("UnmarshalText: %v %q", err, back.Reveal())
	}
	if (bites.Secret{}).Reveal() != "" {
		t.Error("the zero Secret is not empty")
	}
}

func TestAKeyIsNotWrittenByAnEncoderAsItsBytes(t *testing.T) {
	type settings struct{ Key bites.Key }
	j, err := json.Marshal(settings{Key: keyOf(3)})
	if err != nil {
		t.Fatal(err)
	}
	if string(j) != `{"Key":"[key]"}` {
		t.Errorf("JSON: %s", j)
	}
	if got, _ := keyOf(3).MarshalText(); string(got) != "[key]" {
		t.Errorf("MarshalText = %q", got)
	}
	if got, _ := json.Marshal(map[bites.Key]int{keyOf(3): 1}); strings.Contains(string(got), "\x03") || !strings.Contains(string(got), "[key]") {
		t.Errorf("a Key as a map key: %s", got)
	}
}

type Join struct{ Room int64 }
type Say struct{ Text string }

// ClientFrame is what a client sends: one of its variants, told apart by "type".
type ClientFrame struct {
	Join bites.Opt[Join]
	Say  bites.Opt[Say]
}

func (ClientFrame) Discriminator() string { return "type" }

type Joined struct{ Room int64 }
type Said struct{ Text, By string }

type ServerFrame struct {
	Joined bites.Opt[Joined]
	Said   bites.Opt[Said]
}

func (ServerFrame) Discriminator() string { return "type" }

func unionApp() *bites.App {
	app := bites.New()

	app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[ServerFrame]) (bites.Inbox[ClientFrame], error) {
		return bites.Inbox[ClientFrame]{OnMessage: func(_ context.Context, f ClientFrame) error {
			var out ServerFrame
			if j, ok := f.Join.Get(); ok {
				out.Joined.Set(Joined{Room: j.Room})
			} else if m, ok := f.Say.Get(); ok {
				out.Said.Set(Said{Text: m.Text, By: "ada"})
			}
			return s.Send(out)
		}}, nil
	})
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	return app
}

func TestASocketReadsAndSendsATaggedUnionAndAnUnknownTagIsAnErrorThatNamesTheTags(t *testing.T) {
	srv := bitetest.New(t, unionApp())
	w := srv.Dial("/ws")
	w.SendText(`{"type":"join","room":7}`)
	if got := w.ReadText(); got != `{"type":"joined","room":7}` {
		t.Fatalf("got %s", got)
	}
	w.SendText(`{"text":"hi","type":"say"}`)
	if got := w.ReadText(); got != `{"type":"said","text":"hi","by":"ada"}` {
		t.Fatalf("got %s", got)
	}
	w.SendText(`{"type":"shout"}`)
	if code, reason := w.ReadClose(); code != 1007 || reason != "malformed message: message.type: expected one of: join, say" {
		t.Fatalf("an unknown tag: %d %q", code, reason)
	}
}

func TestTheAPIDocumentDescribesAUnionAsOneOfItsNamedVariantComponentsWithTheDiscriminatorMappingEachTag(t *testing.T) {
	doc, err := unionApp().OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Components struct {
			Schemas map[string]struct {
				OneOf []struct {
					Ref string `json:"$ref"`
				}
				Discriminator struct {
					PropertyName string
					Mapping      map[string]string
				}
				Title      string
				Required   []string
				Properties map[string]struct{ Const string }
			}
		}
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	cf, ok := d.Components.Schemas["ClientFrame"]
	if !ok || cf.Discriminator.PropertyName != "type" || len(cf.OneOf) != 2 {
		t.Fatalf("ClientFrame is %+v in %s", cf, doc)
	}
	if cf.OneOf[0].Ref != "#/components/schemas/ClientFrame.Join" || cf.OneOf[1].Ref != "#/components/schemas/ClientFrame.Say" {
		t.Fatalf("the variants are %+v: want a reference to a component named after the union and the tag", cf.OneOf)
	}
	if cf.Discriminator.Mapping["join"] != "#/components/schemas/ClientFrame.Join" || cf.Discriminator.Mapping["say"] != "#/components/schemas/ClientFrame.Say" {
		t.Fatalf("the mapping is %v", cf.Discriminator.Mapping)
	}
	join := d.Components.Schemas["ClientFrame.Join"]
	if join.Title != "join" || join.Properties["type"].Const != "join" || join.Required[0] != "type" || join.Required[1] != "room" {
		t.Fatalf("the join variant is %+v", join)
	}
	if sf := d.Components.Schemas["ServerFrame"]; len(sf.OneOf) != 2 || d.Components.Schemas["ServerFrame.Said"].Properties["type"].Const != "said" {
		t.Fatalf("ServerFrame is %+v", sf)
	}
}

// RefOnly is the one variant of RelayFrame that only servers carry: the reference a Topic
// publishes when a message is too large for its broker.
type RefOnly struct{ ID string }

type RelayFrame struct {
	Said bites.Opt[Said]
	Ref  bites.Opt[RefOnly] `validate:"readonly"`
}

func (RelayFrame) Discriminator() string { return "type" }

func relayApp(register func(app *bites.App), lb *logBuf) *bites.App {
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(lb, nil))})

	register(app)
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	return app
}

func TestTheAPIDocumentOmitsAServerOnlyVariantFromTheUnionAndItsMapping(t *testing.T) {
	app := relayApp(func(app *bites.App) {
		app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[RelayFrame]) (bites.Inbox[RelayFrame], error) {
			return bites.Inbox[RelayFrame]{}, nil
		})
	}, &logBuf{})
	doc, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Components struct {
			Schemas map[string]struct {
				OneOf []struct {
					Ref string `json:"$ref"`
				}
				Discriminator struct{ Mapping map[string]string }
			}
		}
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"RelayFrame.Request", "RelayFrame.Response"} {
		rf := d.Components.Schemas[name]
		if len(rf.OneOf) != 1 || !strings.Contains(rf.OneOf[0].Ref, "RelayFrame.Said") || len(rf.Discriminator.Mapping) != 1 || rf.Discriminator.Mapping["said"] == "" {
			t.Fatalf("%s is %+v: want the one variant said, once in oneOf and once in the mapping, in %s", name, rf, doc)
		}
	}
	if strings.Contains(string(doc), `"ref"`) || strings.Contains(string(doc), "RefOnly") {
		t.Fatalf("the document names the server-only variant: %s", doc)
	}
}

func TestSendRefusesAServerOnlyVariantNamingItAndSendsNothing(t *testing.T) {
	var sendErr error
	app := relayApp(func(app *bites.App) {
		app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[RelayFrame]) (bites.Inbox[RelayFrame], error) {
			return bites.Inbox[RelayFrame]{OnMessage: func(_ context.Context, f RelayFrame) error {
				var out RelayFrame
				out.Ref.Set(RefOnly{ID: "n1"})
				sendErr = s.Send(out)
				var ok RelayFrame
				ok.Said.Set(Said{Text: "after"})
				return s.Send(ok)
			}}, nil
		})
	}, &logBuf{})
	srv := bitetest.New(t, app)
	w := srv.Dial("/ws")
	w.SendText(`{"type":"said","text":"hi","by":"x"}`)
	if got := w.ReadText(); got != `{"type":"said","text":"after","by":""}` {
		t.Fatalf("the first frame the client got is %s: the server-only variant must send nothing", got)
	}
	if sendErr == nil || !strings.Contains(sendErr.Error(), "the union bites_test.RelayFrame has its server-only variant ref (field Ref) set") {
		t.Fatalf("Send returned %v", sendErr)
	}
	w.SendText(`{"type":"ref","id":"n1"}`)
	if code, reason := w.ReadClose(); code != 1007 || !strings.HasSuffix(reason, "expected one of: said") {
		t.Fatalf("a client that sends the server-only tag: %d %q", code, reason)
	}
}

func TestAnAnswerHoldingAServerOnlyVariantIsA500WithTheReasonLoggedAndNothingSent(t *testing.T) {
	lb := &logBuf{}
	app := relayApp(func(app *bites.App) {
		app.Public().Get("/relay", func(context.Context, Empty) (RelayFrame, error) {
			var out RelayFrame
			out.Ref.Set(RefOnly{ID: "n1"})
			return out, nil
		})
	}, lb)
	srv := bitetest.New(t, app)
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/relay"})
	if r.Status != 500 || strings.Contains(r.Text(), "n1") {
		t.Fatalf("answered %d %s", r.Status, r.Text())
	}
	srv.Close()
	if !strings.Contains(lb.String(), "server-only variant ref") {
		t.Fatalf("the reason was not logged: %s", lb.String())
	}
}

// presenceRow holds an Opt and a Null in each of their states, outside the app's codec.
type presenceRow struct {
	Nick    bites.Opt[string]
	Age     bites.Null[int]
	Tags    bites.Opt[[]string]
	Labels  bites.Opt[map[string]int]
	Blob    bites.Null[[]byte]
	Profile bites.Opt[presenceProfile]
	Patch   bites.Opt[bites.Null[string]] `json:",omitzero"`
}

type presenceProfile struct {
	Name string
	Born bites.Date
}

var jsonPackages = []struct {
	name      string
	marshal   func(any) ([]byte, error)
	unmarshal func([]byte, any) error
}{
	{"encoding/json", json.Marshal, json.Unmarshal},
	{"encoding/json/v2", func(v any) ([]byte, error) { return jsonv2.Marshal(v) }, func(b []byte, v any) error { return jsonv2.Unmarshal(b, v) }},
}

func TestAnOptAndANullWrittenAndReadBackAreEqualInEachState(t *testing.T) {
	born, _ := bites.ParseDate("2001-02-03")
	for _, c := range []struct {
		name string
		row  presenceRow
	}{
		{"absent and null", presenceRow{}},
		{"set to the zero value", presenceRow{Nick: bites.Some(""), Age: bites.NonNull(0), Profile: bites.Some(presenceProfile{})}},
		{"set", presenceRow{Nick: bites.Some("ace"), Age: bites.NonNull(36), Tags: bites.Some([]string{"a"}), Labels: bites.Some(map[string]int{"a": 1}),
			Blob: bites.NonNull([]byte("hi")), Profile: bites.Some(presenceProfile{Name: "<Ada>", Born: born})}},
		{"a PATCH field that is null", presenceRow{Patch: bites.Some(bites.Null[string]{})}},
		{"a PATCH field with a value", presenceRow{Patch: bites.Some(bites.NonNull(""))}},
	} {
		for _, p := range jsonPackages {
			t.Run(c.name+" with "+p.name, func(t *testing.T) {
				b, err := p.marshal(c.row)
				if err != nil {
					t.Fatal(err)
				}
				// What is read over is replaced: an absent value does not keep the old one.
				got := presenceRow{Nick: bites.Some("old"), Age: bites.NonNull(1)}
				if err := p.unmarshal(b, &got); err != nil {
					t.Fatalf("reading %s: %v", b, err)
				}
				if !reflect.DeepEqual(got, c.row) {
					t.Errorf("wrote %s\nread  %#v\nwant  %#v", b, got, c.row)
				}
			})
		}
	}
}

func TestASetOptOrAValidNullHoldingANilSliceOrMapIsWrittenEmptyAndReadBackSet(t *testing.T) {
	type row struct {
		List  bites.Opt[[]string]
		Map   bites.Null[map[string]int]
		Bytes bites.Opt[[]byte]
		Raw   bites.Opt[json.RawMessage]
	}
	in := row{List: bites.Some([]string(nil)), Map: bites.NonNull(map[string]int(nil)), Bytes: bites.Some([]byte(nil)), Raw: bites.Some(json.RawMessage(`{"a":1}`))}
	for _, p := range jsonPackages {
		b, err := p.marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"List":[],"Map":{},"Bytes":"","Raw":{"a":1}}`; string(b) != want {
			t.Errorf("%s wrote %s, want %s", p.name, b, want)
		}
		var got row
		if err := p.unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if _, valid := got.Map.Get(); !got.List.IsSet() || !valid || !got.Bytes.IsSet() {
			t.Errorf("%s read %s as %#v", p.name, b, got)
		}
	}
}

func TestOptAndNullWithOmitzeroLeaveAnAbsentValueOutOfTheJSONAndWithoutItWriteNull(t *testing.T) {
	type omitted struct {
		Opt   bites.Opt[string]             `json:",omitzero"`
		Null  bites.Null[int]               `json:",omitzero"`
		Patch bites.Opt[bites.Null[string]] `json:",omitzero"`
	}
	type kept struct {
		Opt   bites.Opt[string]
		Null  bites.Null[int]
		Patch bites.Opt[bites.Null[string]]
	}
	for _, p := range jsonPackages {
		for _, c := range []struct {
			v    any
			want string
		}{
			{omitted{}, `{}`},
			{omitted{Opt: bites.Some(""), Null: bites.NonNull(0), Patch: bites.Some(bites.Null[string]{})}, `{"Opt":"","Null":0,"Patch":null}`},
			{kept{}, `{"Opt":null,"Null":null,"Patch":null}`},
		} {
			if b, err := p.marshal(c.v); err != nil || string(b) != c.want {
				t.Errorf("%s wrote %s (%v), want %s", p.name, b, err, c.want)
			}
		}
	}
}

func TestAnOptReadFromTheWrongJSONIsAnErrorAndKeepsWhatItHeld(t *testing.T) {
	for _, p := range jsonPackages {
		o, n := bites.Some(1), bites.NonNull(1)
		if err := p.unmarshal([]byte(`"x"`), &o); err == nil || o != bites.Some(1) {
			t.Errorf("%s: an Opt[int] read a string: %v, %#v", p.name, err, o)
		}
		if err := p.unmarshal([]byte(`"x"`), &n); err == nil || n != bites.NonNull(1) {
			t.Errorf("%s: a Null[int] read a string: %v, %#v", p.name, err, n)
		}
	}
}

func TestASecretReadBackFromItsOwnTextIsRefused(t *testing.T) {
	s := bites.NewSecret("hunter2")
	text, err := s.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	var back bites.Secret
	if err := back.UnmarshalText(text); err == nil || !strings.Contains(err.Error(), "never written") {
		t.Fatalf("the mask was read as a value: %q, %v", back.Reveal(), err)
	}
	b, _ := json.Marshal(struct{ Token bites.Secret }{s})
	var v struct{ Token bites.Secret }
	if err := json.Unmarshal(b, &v); err == nil {
		t.Fatalf("a Secret came back from its JSON as %q", v.Token.Reveal())
	}
}
