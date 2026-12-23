package bitetest_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/limit"
)

// errorTB records the failures the contract check reports instead of failing the test.
type errorTB struct {
	testing.TB
	msgs []string
}

func (e *errorTB) Helper() {}
func (e *errorTB) Errorf(format string, args ...any) {
	e.msgs = append(e.msgs, fmt.Sprintf(format, args...))
}

type ticket struct {
	State string `json:"state" validate:"oneof=open closed"`
	Email string `json:"email" validate:"email"`
}

type ticketIn struct {
	ID    string `path:"id"`
	State string `query:"state"`
}

func ticketApp() *bites.App {
	app := bites.New()
	app.Public().Get("/tickets/{id}", func(_ context.Context, in ticketIn) (ticket, error) {
		if in.ID == "0" {
			return ticket{}, bites.NotFound("no ticket %s", in.ID)
		}
		state := in.State
		if state == "" {
			state = "open"
		}
		return ticket{State: state, Email: "ada@example.com"}, nil
	})
	rewrite := bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		res.SetStatus(203)
		return res, nil
	})
	app.Public().Get("/rewritten/{id}", func(context.Context, ticketIn) (ticket, error) {
		return ticket{State: "open", Email: "ada@example.com"}, nil
	}, bites.Use(rewrite))
	app.Public().Get("/ticker", func(context.Context, struct{}) (bites.Events[ticket], error) {
		return bites.Events[ticket]{Run: func(_ context.Context, s bites.EventSender[ticket]) error {
			return s.Send(ticket{State: "lost", Email: "ada@example.com"})
		}}, nil
	})
	return app
}

func failuresOf(t *testing.T, target string) []string {
	t.Helper()
	tb := &errorTB{TB: t}
	bitetest.New(t, ticketApp()).For(tb).Get(target)
	return tb.msgs
}

func TestAnAnswerTheDocumentDoesNotDescribeFailsTheTestNamingTheRouteStatusAndPath(t *testing.T) {
	for name, c := range map[string]struct {
		target string
		want   []string
	}{
		"an enum value the output does not list": {"/tickets/1?state=lost", []string{"GET /tickets/1?state=lost answered 200", "body.state", `"lost"`}},
		"a status the route does not state":      {"/rewritten/1", []string{"GET /rewritten/1 answered 203", "status:", "not 203"}},
		"an event whose data is not its type":    {"/ticker", []string{"GET /ticker answered 200", "event[0].data.state"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := failuresOf(t, c.target)
			if len(got) != 1 {
				t.Fatalf("want one failure, got %q", got)
			}
			for _, w := range c.want {
				if !strings.Contains(got[0], w) {
					t.Errorf("want %q in %s", w, got[0])
				}
			}
		})
	}
}

func TestAnAnswerTheDocumentDescribesPassesTheErrorAnswersAmongThem(t *testing.T) {
	for _, target := range []string{
		"/tickets/1",
		"/tickets/0",           // a 404 the route does not state is the document's default response
		"/tickets/1?unknown=1", // a 400 of the framework
		"/nope",                // no route, so nothing to hold it to
	} {
		if got := failuresOf(t, target); len(got) != 0 {
			t.Errorf("%s: %q", target, got)
		}
	}
}

func TestWithoutContractCheckTurnsTheCheckOffForItsClientAndTheClientsMadeFromIt(t *testing.T) {
	tb := &errorTB{TB: t}
	c := bitetest.New(t, ticketApp()).For(tb)
	off := c.WithoutContractCheck()
	off.Get("/rewritten/1").Expect(203)
	off.WithHeader("X-A", "b").Get("/rewritten/1")
	off.Fresh().Get("/rewritten/1")
	if len(tb.msgs) != 0 {
		t.Errorf("an opted-out client checked: %q", tb.msgs)
	}
	c.Get("/rewritten/1")
	if len(tb.msgs) != 1 {
		t.Errorf("the client WithoutContractCheck was called on stopped checking: %q", tb.msgs)
	}
}

type zlibCodec struct{}

func (zlibCodec) Coding() string { return "deflate" }
func (zlibCodec) Encode(dst, src []byte) []byte {
	var b bytes.Buffer
	b.Write(dst)
	w := zlib.NewWriter(&b)
	w.Write(src)
	w.Close()
	return b.Bytes()
}
func (zlibCodec) Decode(dst, src []byte, max int64) ([]byte, error) {
	r, err := zlib.NewReader(bytes.NewReader(src))
	if err != nil {
		return dst, err
	}
	defer r.Close()
	out, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return dst, err
	}
	return append(dst, out...), nil
}

type bigTicket struct {
	State string `json:"state" validate:"oneof=open closed"`
	Email string `json:"email" validate:"email"`
	Notes string `json:"notes"`
}

func TestCompressedAnswersWithNonGzipAppEncodersAreContractChecked(t *testing.T) {
	app := bites.New(bites.Options{
		Compression: &bites.Compression{
			Encoders: []bites.Encoder{zlibCodec{}},
		},
	})
	pad := strings.Repeat("a", 1500)
	app.Public().Get("/tickets/{id}", func(_ context.Context, in ticketIn) (bigTicket, error) {
		state := in.State
		if state == "" {
			state = "open"
		}
		return bigTicket{State: state, Email: "ada@example.com", Notes: pad}, nil
	})
	tb := &errorTB{TB: t}
	c := bitetest.New(t, app).For(tb).WithHeader("Accept-Encoding", "deflate")
	r := c.Get("/tickets/1?state=open")
	if r.Get("Content-Encoding") != "deflate" {
		t.Fatalf("Content-Encoding = %q, want deflate (status %d)", r.Get("Content-Encoding"), r.Status)
	}
	if len(tb.msgs) != 0 {
		t.Fatalf("valid deflate answer failed contract check: %q", tb.msgs)
	}
	c.Get("/tickets/1?state=lost")
	if len(tb.msgs) != 1 || !strings.Contains(tb.msgs[0], "body.state") {
		t.Fatalf("invalid deflate answer should fail contract check on body.state, got %q", tb.msgs)
	}
}

type xmlOrder struct {
	XMLName xml.Name `xml:"order"`
	ID      int      `xml:"id,attr"`
	State   string   `xml:"state" validate:"oneof=open closed"`
	Items   []string `xml:"items>item"`
}

func TestXMLAnswersAreContractCheckedAgainstTheAPIDocument(t *testing.T) {
	app := bites.New()
	app.Public().Get("/orders/{id}", func(_ context.Context, in ticketIn) (xmlOrder, error) {
		state := in.State
		if state == "" {
			state = "open"
		}
		return xmlOrder{ID: 7, State: state, Items: []string{"book", "pen"}}, nil
	})
	corrupt := bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		res.SetBody("application/xml; charset=utf-8", "<order><broken>")
		return res, nil
	})
	wrongRoot := bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		res.SetBody("application/xml; charset=utf-8", `<invoice id="7"><state>open</state></invoice>`)
		return res, nil
	})
	app.Public().Get("/corrupt/{id}", func(_ context.Context, _ ticketIn) (xmlOrder, error) {
		return xmlOrder{ID: 7, State: "open"}, nil
	}, bites.Use(corrupt))
	app.Public().Get("/wrongroot/{id}", func(_ context.Context, _ ticketIn) (xmlOrder, error) {
		return xmlOrder{ID: 7, State: "open"}, nil
	}, bites.Use(wrongRoot))

	tb := &errorTB{TB: t}
	c := bitetest.New(t, app).For(tb)
	c.Get("/orders/1?state=open")
	if len(tb.msgs) != 0 {
		t.Fatalf("valid XML answer failed contract check: %q", tb.msgs)
	}
	c.Get("/orders/1?state=lost")
	if len(tb.msgs) != 1 || !strings.Contains(tb.msgs[0], "body.state") {
		t.Fatalf("invalid XML enum should fail on body.state, got %q", tb.msgs)
	}
	tb.msgs = nil
	c.Get("/corrupt/1?state=open")
	if len(tb.msgs) != 1 || !strings.Contains(tb.msgs[0], "it is not XML") {
		t.Fatalf("malformed XML should fail, got %q", tb.msgs)
	}
	tb.msgs = nil
	c.Get("/wrongroot/1?state=open")
	if len(tb.msgs) != 1 || !strings.Contains(tb.msgs[0], "root element is <invoice>, want <order>") {
		t.Fatalf("wrong root element should fail, got %q", tb.msgs)
	}
}

func TestAnEventReadFromAStreamIsHeldToTheDocument(t *testing.T) {
	tb := &errorTB{TB: t}
	bitetest.New(t, ticketApp()).For(tb).Events("/ticker").Next()
	if len(tb.msgs) != 1 || !strings.Contains(tb.msgs[0], "event[0].data.state") {
		t.Errorf("%q", tb.msgs)
	}
}

func TestErrorStatus400ContractAcceptsValidation400AndValidTyped400AndRejectsBrokenTyped400(t *testing.T) {
	type oauthErr struct {
		Error    string `validate:"oneof=authorization_pending slow_down"`
		Interval int    `validate:"min=1"`
	}
	type pollIn struct {
		Body struct {
			DeviceCode string `validate:"min=1"`
		}
	}
	app := bites.New()
	app.Public().Post("/device/token", func(_ context.Context, in pollIn) (bites.NoContent, error) {
		switch in.Body.DeviceCode {
		case "pending":
			return bites.NoContent{}, bites.BadRequest("pending").WithMembers(oauthErr{Error: "authorization_pending", Interval: 5})
		case "broken":
			return bites.NoContent{}, bites.BadRequest("broken").WithMembers(oauthErr{Error: "bogus", Interval: 0})
		default:
			return bites.NoContent{}, nil
		}
	}, bites.ErrorStatus[oauthErr](400))

	tb := &errorTB{TB: t}
	c := bitetest.New(t, app).For(tb)
	c.Post("/device/token", map[string]any{}) // validation 400
	if len(tb.msgs) != 0 {
		t.Fatalf("validation 400 should pass contract check, got %q", tb.msgs)
	}
	c.Post("/device/token", map[string]any{"device_code": "pending"}) // valid typed 400
	if len(tb.msgs) != 0 {
		t.Fatalf("valid typed 400 should pass contract check, got %q", tb.msgs)
	}
	c.Post("/device/token", map[string]any{"device_code": "broken"}) // invalid typed 400
	if len(tb.msgs) != 1 {
		t.Fatalf("broken typed 400 should fail contract check, got %q", tb.msgs)
	}
}

type multiTypeVal struct{ raw string }

func (m multiTypeVal) MarshalJSON() ([]byte, error) { return []byte(m.raw), nil }
func (multiTypeVal) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{Types: []string{"number", "string"}}
}

type oneOfVal struct{ raw string }

func (o oneOfVal) MarshalJSON() ([]byte, error) { return []byte(o.raw), nil }
func (oneOfVal) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{OneOf: []bites.JSONSchema{
		{Type: "string", Format: "date-time"},
		{Type: "integer"},
	}}
}

func TestContractCheckValidatesCustomJSONSchemaTypesAndOneOf(t *testing.T) {
	type out struct {
		Amount multiTypeVal
		When   oneOfVal
	}
	type in struct {
		Kind string `query:"kind"`
	}
	app := bites.New()
	app.Public().Get("/multi", func(_ context.Context, q in) (out, error) {
		switch q.Kind {
		case "num":
			return out{Amount: multiTypeVal{"42.5"}, When: oneOfVal{"1700000000"}}, nil
		case "str":
			return out{Amount: multiTypeVal{`"42.5"`}, When: oneOfVal{`"2026-12-17T00:00:00Z"`}}, nil
		case "bad-type":
			return out{Amount: multiTypeVal{"true"}, When: oneOfVal{"1700000000"}}, nil
		default:
			return out{Amount: multiTypeVal{"1"}, When: oneOfVal{`"not-a-timestamp"`}}, nil
		}
	})

	tb := &errorTB{TB: t}
	c := bitetest.New(t, app).For(tb)
	c.Get("/multi?kind=num")
	c.Get("/multi?kind=str")
	if len(tb.msgs) != 0 {
		t.Fatalf("valid Types/OneOf answers failed contract check: %q", tb.msgs)
	}
	c.Get("/multi?kind=bad-type")
	if len(tb.msgs) != 1 || !strings.Contains(tb.msgs[0], "body.amount") {
		t.Fatalf("boolean for Types:[number,string] should fail on body.amount, got %q", tb.msgs)
	}
	tb.msgs = nil
	c.Get("/multi?kind=bad-oneof")
	if len(tb.msgs) != 1 || !strings.Contains(tb.msgs[0], "body.when") {
		t.Fatalf("invalid string for OneOf should fail on body.when, got %q", tb.msgs)
	}
}

// A Bytes states its status at run time, as a Stream does, so the document lists neither's 400: the
// two are reported alike, and a test that means to send one says so.
func TestABytesAndAStreamWithAnErrorStatusAreBothContractDriftUntilTheTestSaysItMeansThem(t *testing.T) {
	body := []byte(`{"error":"invalid_grant"}`)
	app := bites.New()
	app.Public().Get("/bytes", func(context.Context, struct{}) (bites.Bytes, error) {
		return bites.Bytes{Status: 400, ContentType: "application/json", Body: body}, nil
	}, bites.ErrorStatuses(400), bites.MediaType("application/json"))
	app.Public().Get("/stream", func(context.Context, struct{}) (bites.Stream, error) {
		return bites.Stream{Status: 400, ContentType: "application/json", Write: func(_ context.Context, w *bites.StreamWriter) error {
			_, err := w.Write(body)
			return err
		}}, nil
	}, bites.ErrorStatuses(400), bites.MediaType("application/json"))

	tb := &errorTB{TB: t}
	c := bitetest.New(t, app).For(tb)
	c.Get("/bytes").Expect(400)
	c.Get("/stream").Expect(400)
	if len(tb.msgs) != 2 {
		t.Fatalf("want one report each, got %q", tb.msgs)
	}
	for _, m := range tb.msgs {
		if !strings.Contains(m, "header.Content-Type: the document states application/problem+json for this status, and the answer is application/json") {
			t.Errorf("%s", m)
		}
		if !strings.Contains(m, "is stated on the route with bites.ErrorBody[T](400)") || strings.Contains(m, "ErrorStatuses") {
			t.Errorf("the advice is one that does not fix it: %s", m)
		}
	}
	tb.msgs = nil
	c.WithoutContractCheck().Get("/bytes").Expect(400)
	if len(tb.msgs) != 0 {
		t.Errorf("%q", tb.msgs)
	}
}

type idIn struct {
	ID string `path:"id"`
}

// oauthError is the body RFC 6749 fixes for the error of a token endpoint.
type oauthError struct {
	Error            string            `json:"error"`
	ErrorDescription bites.Opt[string] `json:"error_description"`
}

type accessToken struct {
	AccessToken string `json:"access_token"`
}

type tokenIn struct {
	Form struct {
		GrantType string `form:"grant_type"`
	}
}

type tokenOut = bites.OneOf2[accessToken, bites.Bytes]

func oauthAnswer(status int, body string) (tokenOut, error) {
	return tokenOut{}.B(bites.Bytes{Status: status, ContentType: "application/json; charset=utf-8", Body: []byte(body)}), nil
}

func oauthApp(opts ...bites.RouteOption) *bites.App {
	app := bites.New()
	app.Public().Post("/token", func(_ context.Context, in tokenIn) (tokenOut, error) {
		switch in.Form.GrantType {
		case "password":
			return oauthAnswer(400, `{"error":"invalid_grant"}`)
		case "client_credentials":
			return oauthAnswer(401, `{"error":"invalid_client","error_description":"no such client"}`)
		case "wrong-shape":
			return oauthAnswer(400, `{"error":7}`)
		case "misspelled":
			return oauthAnswer(400, `{"Error":"invalid_grant"}`)
		case "unstated":
			return oauthAnswer(403, `{"error":"access_denied"}`)
		case "html":
			return tokenOut{}.B(bites.Bytes{Status: 400, ContentType: "text/html", Body: []byte("no")}), nil
		}
		return tokenOut{}.A(accessToken{AccessToken: "t"}), nil
	}, opts...)
	return app
}

var oauthBodies = []bites.RouteOption{bites.ErrorBody[oauthError](400), bites.ErrorBody[oauthError](401)}

func TestAStatedErrorBodyPassesBesideTheFrameworksOwnProblem(t *testing.T) {
	c := bitetest.New(t, oauthApp(oauthBodies...))
	grant := func(g string) *bitetest.Response {
		return c.PostForm("/token", bitetest.Form{"grant_type": g})
	}
	grant("password").Expect(400)
	grant("client_credentials").Expect(401)
	grant("refresh_token").Expect(200)
	c.PostForm("/token", bitetest.Form{"nope": "1"}).Expect(400)
}

func TestAnErrorBodyThatIsNotTheStatedOneFailsTheTestNamingTheMember(t *testing.T) {
	for grant, c := range map[string]struct {
		status int
		want   []string
	}{
		"wrong-shape": {400, []string{"body.error", "ErrorBody[T](400) says"}},
		"misspelled":  {400, []string{`the required member "error" is missing`, "ErrorBody[T](400) says"}},
		"unstated":    {403, []string{"the document states application/problem+json", "bites.ErrorBody[T](403)"}},
		"html":        {400, []string{"application/json or application/problem+json", "text/html", "bites.ErrorBody[T](400)"}},
	} {
		t.Run(grant, func(t *testing.T) {
			tb := &errorTB{TB: t}
			bitetest.New(t, oauthApp(oauthBodies...)).For(tb).PostForm("/token", bitetest.Form{"grant_type": grant}).Expect(c.status)
			if len(tb.msgs) != 1 {
				t.Fatalf("want one report, got %q", tb.msgs)
			}
			for _, w := range c.want {
				if !strings.Contains(tb.msgs[0], w) {
					t.Errorf("the report does not say %q: %s", w, tb.msgs[0])
				}
			}
		})
	}
}

// The status holds the protocol's body alone, so a problem returned with it is not one of them,
// although +json answers are otherwise held to an application/json entry.
func TestAProblemIsNotHeldToTheStatedBodyOfAStatus(t *testing.T) {
	type loose struct {
		Title bites.Opt[string] `json:"title"`
	}
	app := bites.New()
	app.Public().Get("/x", func(context.Context, struct{}) (bites.Bytes, error) {
		return bites.Bytes{}, bites.Conflict("spent")
	}, bites.ErrorBody[loose](409))
	tb := &errorTB{TB: t}
	bitetest.New(t, app).For(tb).Get("/x").Expect(409)
	if len(tb.msgs) != 1 || !strings.Contains(tb.msgs[0], "the document states application/json for this status, and the answer is application/problem+json") {
		t.Errorf("%q", tb.msgs)
	}
}

// A rate limit's 429, a status the handler also states with ErrorStatus, and the 500 and 503 the
// framework answers on any route all keep the problem beside the body.
func TestAnErrorBodySharesItsStatusWithEveryProblemThatCanAnswerIt(t *testing.T) {
	type stale struct {
		Version int `json:"version"`
	}
	rate := limit.NewRate(limit.RateOptions{Name: "token", Limit: 1, Period: time.Minute})
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Public().Get("/limited", func(context.Context, struct{}) (bites.Bytes, error) {
		return bites.Bytes{Status: 429, ContentType: "application/json", Body: []byte(`{"error":"slow_down"}`)}, nil
	}, bites.Use(rate), bites.ErrorBody[oauthError](429))
	app.Public().Get("/stale/{id}", func(_ context.Context, in idIn) (bites.Stream, error) {
		switch in.ID {
		case "panic":
			panic("boom")
		case "typed":
			return bites.Stream{}, bites.BadRequest("stale").WithMembers(stale{Version: 2})
		}
		return bites.Stream{Status: 400, ContentType: "application/json", Write: func(_ context.Context, w *bites.StreamWriter) error {
			_, err := w.Write([]byte(`{"error":"invalid_request"}`))
			return err
		}}, nil
	}, bites.ErrorStatus[stale](400), bites.ErrorBody[oauthError](400), bites.ErrorBody[oauthError](500), bites.ErrorBody[oauthError](503))
	c := bitetest.New(t, app)
	c.Get("/limited").Expect(429)
	c.Get("/limited").Expect(429)
	c.Get("/stale/1").Expect(400)
	c.Get("/stale/typed").Expect(400)
	c.Get("/stale/panic").Expect(500)
}

type oauthXML struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
}

func TestAnErrorBodyWithAnXMLNameIsStatedAndCheckedAsXML(t *testing.T) {
	app := bites.New()
	app.Public().Get("/object/{id}", func(_ context.Context, in idIn) (bites.Bytes, error) {
		body := "<Error><Code>NoSuchKey</Code></Error>"
		if in.ID == "bad" {
			body = "<Fault/>"
		}
		return bites.Bytes{Status: 404, ContentType: "application/xml", Body: []byte(body)}, nil
	}, bites.ErrorBody[oauthXML](404))
	c := bitetest.New(t, app)
	c.Get("/object/1").Expect(404)
	tb := &errorTB{TB: t}
	c.For(tb).Get("/object/bad").Expect(404)
	if len(tb.msgs) != 1 || !strings.Contains(tb.msgs[0], "root element is <Fault>, want <Error>") {
		t.Errorf("%q", tb.msgs)
	}
}
