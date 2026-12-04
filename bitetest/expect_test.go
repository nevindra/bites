package bitetest_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/realtime"
)

type noteBody struct {
	Title string `validate:"min=1"`
}

type noteIn struct {
	Body noteBody
}

type noteOut struct {
	ID    int64
	Title string
}

func noteApp() *bites.App {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	app.Public().Post("/notes", func(_ context.Context, in noteIn) (bites.OK[noteOut], error) {
		return bites.OK[noteOut]{Body: noteOut{ID: 1, Title: in.Body.Title}}, nil
	})
	app.Public().Get("/notes/{id}", func(_ context.Context, in struct {
		ID int64 `path:"id"`
	}) (bites.OK[noteOut], error) {
		return bites.OK[noteOut]{Body: noteOut{ID: in.ID, Title: "milk"}, Header: bites.Header{"X-Kind": {"note"}}}, nil
	})
	return app
}

// failing runs f against a Client of app bound to a test that records its failure instead of
// ending, and returns the failure.
func failing(t *testing.T, app *bites.App, f func(c *bitetest.Client)) string {
	t.Helper()
	tb := &exitTB{TB: t}
	c := bitetest.New(t, app)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(c.For(tb))
	}()
	<-done
	return tb.msg
}

func TestExpectPassesOnTheStatusAndFailsNamingTheRequestTheStatusAndTheBody(t *testing.T) {
	c := bitetest.New(t, noteApp())
	if r := c.Get("/notes/7").Expect(200); r.Status != 200 {
		t.Fatalf("Expect returned %d", r.Status)
	}
	msg := failing(t, noteApp(), func(c *bitetest.Client) { c.Get("/notes/7").Expect(201) })
	if !strings.HasPrefix(msg, "bitetest: GET /notes/7 answered 200, want 201\nheader: ") || !strings.HasSuffix(msg, `body: {"id":7,"title":"milk"}`) {
		t.Fatalf("the failure was %q", msg)
	}
}

func TestExpectInvalidPassesWhenTheAnswerIsA400NamingEveryLocationAndFailsOtherwise(t *testing.T) {
	c := bitetest.New(t, noteApp())
	c.Post("/notes", noteBody{}).ExpectInvalid("body.title")
	c.Post("/notes", noteBody{}).ExpectInvalid()

	msg := failing(t, noteApp(), func(c *bitetest.Client) { c.Post("/notes", noteBody{}).ExpectInvalid("body.other") })
	if !strings.Contains(msg, `the 400 of POST /notes names "body.title", want it to name "body.other"`) {
		t.Fatalf("a location the answer does not name: %q", msg)
	}
	msg = failing(t, noteApp(), func(c *bitetest.Client) { c.Post("/notes", noteBody{Title: "milk"}).ExpectInvalid("body.title") })
	if !strings.Contains(msg, `bitetest: POST /notes answered 200, want a 400 naming "body.title"`) {
		t.Fatalf("an answer that is not a 400: %q", msg)
	}
}

func TestExpectHeaderComparesTheFirstValueByAnyCaseOfTheNameAndFailsNamingTheField(t *testing.T) {
	c := bitetest.New(t, noteApp())
	c.Get("/notes/7").ExpectHeader("x-kind", "note")
	msg := failing(t, noteApp(), func(c *bitetest.Client) { c.Get("/notes/7").ExpectHeader("X-Kind", "other") })
	if !strings.Contains(msg, `bitetest: GET /notes/7 answered with X-Kind "note", want "other"`) {
		t.Fatalf("the failure was %q", msg)
	}
}

func TestPostWritesItsBodyAsJSONAndRefusesAStringOrBytesThatWouldBeAJSONString(t *testing.T) {
	c := bitetest.New(t, noteApp())
	if got := bitetest.JSON[noteOut](c.Post("/notes", noteBody{Title: "tea"}).Expect(200)); got.Title != "tea" {
		t.Fatalf("%+v", got)
	}
	for _, body := range []any{`{"title":"tea"}`, []byte(`{"title":"tea"}`)} {
		msg := failing(t, noteApp(), func(c *bitetest.Client) { c.Post("/notes", body) })
		if !strings.Contains(msg, "which would be sent as a JSON string") || !strings.Contains(msg, "bitetest.Request{Method: \"POST\", Target: \"/notes\", Body: ...}") {
			t.Errorf("a %T body: the failure was %q", body, msg)
		}
	}
}

func TestNewFailsTheTestWithEveryMistakeCheckFindsBeforeServing(t *testing.T) {
	app := bites.New()
	app.Public().Get("/a/{id}", func(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil })
	app.Public().Get("/b/{id}", func(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil })
	tb := &exitTB{TB: t}
	done := make(chan struct{})
	go func() { defer close(done); bitetest.New(tb, app) }()
	<-done
	if !strings.HasPrefix(tb.msg, "bitetest.New: the app did not start: ") || !strings.Contains(tb.msg, "/a/{id}") || !strings.Contains(tb.msg, "/b/{id}") {
		t.Fatalf("New named a mistake of one route only, or none: %q", tb.msg)
	}
}

func TestShutdownRunsTheDrainAndStopsTheComponentsOnce(t *testing.T) {
	var stopped atomic.Int32
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Manage(bites.Service{Name: "svc", Start: func(ctx context.Context) error {
		go func() { <-ctx.Done(); stopped.Add(1) }()
		return nil
	}})
	app.Public().Get("/x", func(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil })
	c := bitetest.New(t, app)
	c.Get("/x").Expect(204)
	c.Shutdown()
	deadline := time.Now().Add(5 * time.Second)
	for stopped.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if stopped.Load() != 1 {
		t.Fatalf("the Service's context ended %d times after Shutdown", stopped.Load())
	}
}

func TestKeyIsTheSameNonZeroKeyOnEveryCall(t *testing.T) {
	if bitetest.Key() != bitetest.Key() || bitetest.Key() == (bites.Key{}) {
		t.Fatal("Key is not fixed, or is the zero key, which bites refuses")
	}
}

func TestADialSendsTheCookiesAndHeaderFieldsOfItsClient(t *testing.T) {
	app := bites.New()
	app.Public().WebSocket("/ws", func(_ context.Context, in struct {
		Who bites.Opt[string] `header:"X-Who"`
	}, s *bites.Socket[out]) (bites.Inbox[msg], error) {
		return bites.Inbox[msg]{OnMessage: func(_ context.Context, _ msg) error { return s.Send(out{Text: in.Who.Or("")}) }}, nil
	})
	c := bitetest.New(t, app).WithHeader("X-Who", "ada")
	ws := c.Dial("/ws")
	ws.SendText(`{"text":"x"}`)
	if got := bitetest.Read[out](ws); got.Text != "ada" {
		t.Fatalf("the handshake carried %q", got.Text)
	}
}

func TestAManagedBrokerIsReadyAndTakenAsAComponentByManage(t *testing.T) {
	app := bites.New()
	broker := bitetest.NewBroker()
	app.Manage(broker)
	topics := realtime.NewTopics[out]("t.", broker, realtime.TopicsOptions[out]{})
	_ = topics
	if !broker.Ready() {
		t.Fatal("a Broker is not ready")
	}
	bitetest.New(t, app).Get("/readyz").Expect(200)
}

func TestAResponseBuiltByHandHasNoTestToFailSoItsExpectPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "a Response a test built by hand has no test to fail") {
			t.Fatalf("recovered %v", r)
		}
	}()
	(&bitetest.Response{Status: 200}).Expect(200)
}

type fileForm struct {
	Title string
	Cover bites.FormFile `validate:"maxsize=1MiB"`
}

func TestAFormValueWithAFileFieldIsSentWithoutItAndTheTestLogsWhichWereLeftOut(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Post("/up", func(_ context.Context, in struct{ Form fileForm }) (bites.NoContent, error) {
		return bites.NoContent{}, nil
	})
	rec := &logTB{TB: t}
	c := bitetest.New(t, app)
	c.For(rec).Do(bitetest.Request{Method: "POST", Target: "/up", Form: fileForm{Title: "x"}})
	if !strings.Contains(rec.log, "has file fields (cover) that a value cannot fill") {
		t.Fatalf("the test was not told: %q", rec.log)
	}
}

// logTB keeps what Logf is given.
type logTB struct {
	testing.TB
	log string
}

func (l *logTB) Helper()                         {}
func (l *logTB) Logf(format string, args ...any) { l.log += fmt.Sprintf(format, args...) }
