package bites_test

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/ws"
	"github.com/nevindra/bites/realtime"
)

type (
	wsIn struct {
		ID int64 `path:"id"`
	}
	wsMsg struct{ Text string }
	wsOut struct {
		Text string `json:"text"`
	}
)

// room is the route most tests use: it echoes each message, and reports how the socket ended.
type room struct {
	closed chan bites.CloseInfo
	socket chan *bites.Socket[wsOut]
}

func newRoom() *room {
	return &room{closed: make(chan bites.CloseInfo, 4), socket: make(chan *bites.Socket[wsOut], 4)}
}

func (e *room) join(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
	e.socket <- s
	return bites.Inbox[wsMsg]{
		OnMessage: func(_ context.Context, m wsMsg) error { return s.Send(wsOut{Text: m.Text}) },
		OnClose:   func(info bites.CloseInfo) { e.closed <- info },
	}, nil
}

func (e *room) waitClosed(t *testing.T) bites.CloseInfo {
	t.Helper()
	select {
	case i := <-e.closed:
		return i
	case <-time.After(5 * time.Second):
		t.Fatal("OnClose was not called in 5 s")
		return bites.CloseInfo{}
	}
}

func (e *room) sock(t *testing.T) *bites.Socket[wsOut] {
	t.Helper()
	select {
	case s := <-e.socket:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the handler was not called in 5 s")
		return nil
	}
}

func TestAMessageSentToAWebSocketRouteIsDecodedAndTheReplyIsAJSONTextFrame(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/7")
	if got, want := w.hdr["sec-websocket-accept"], "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="; got != want {
		t.Fatalf("Sec-WebSocket-Accept %q, want %q", got, want)
	}
	if w.hdr["upgrade"] != "websocket" || !strings.EqualFold(w.hdr["connection"], "upgrade") {
		t.Fatalf("headers %v", w.hdr)
	}
	w.text(`{"text":"hello"}`)
	w.expectText(`{"text":"hello"}`)
	w.text(`{"text":"again \"quoted\""}`)
	w.expectText(`{"text":"again \"quoted\""}`)
}

func TestAnInboxFunctionAnswersOnTheSocketTheHandlerWasGivenAndOnCloseFindsItClosed(t *testing.T) {
	sent := make(chan error, 4)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{
				OnMessage:   func(_ context.Context, m wsMsg) error { return s.Send(wsOut{Text: m.Text}) },
				OnMalformed: func(context.Context, []byte, error) error { return s.Send(wsOut{Text: "malformed"}) },
				OnClose:     func(bites.CloseInfo) { sent <- s.Send(wsOut{Text: "late"}) },
			}, nil
		})
	})
	w := memWS(t, srv, "/rooms/1")
	w.text(`{"text":"hi"}`)
	w.expectText(`{"text":"hi"}`)
	w.text(`not json`)
	w.expectText(`{"text":"malformed"}`)
	srv.Close()
	select {
	case err := <-sent:
		if !errors.Is(err, bites.ErrSocketClosed) {
			t.Fatalf("a Send in OnClose returned %v, want ErrSocketClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnClose was not called")
	}
}

func TestAMessageToASendOnlySocketClosesItWith1003AndTheReasonSaysWhy(t *testing.T) {
	closed := make(chan bites.CloseInfo, 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/feed", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.SendOnly, error) {
			return bites.SendOnly{OnClose: func(info bites.CloseInfo) { closed <- info }}, s.Send(wsOut{Text: "welcome"})
		})
	})
	w := memWS(t, srv, "/feed")
	w.expectText(`{"text":"welcome"}`)
	w.text(`{}`)
	if reason := w.expectClose(1003); reason != "this socket takes no messages" {
		t.Fatalf("close reason %q", reason)
	}
	w.closeWith(1003, "")
	select {
	case info := <-closed:
		if info.Status != bites.CloseUnsupportedData || info.Cause != bites.CauseClientFault {
			t.Fatalf("closed with %+v, want 1003 from a client fault", info)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnClose was not called")
	}
}

func TestTheContextOfAnInboxCallbackAnswersNowAndLoggerFromTheApp(t *testing.T) {
	type seen struct {
		now time.Time
		log *slog.Logger
	}
	got := make(chan seen, 2)
	srv, clk, lb := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ wsIn, _ *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{
				OnMessage: func(ctx context.Context, _ wsMsg) error { got <- seen{bites.Now(ctx), bites.Logger(ctx)}; return nil },
				OnMalformed: func(ctx context.Context, _ []byte, _ error) error {
					got <- seen{bites.Now(ctx), bites.Logger(ctx)}
					return nil
				},
			}, nil
		})
	})
	clk.Advance(90 * time.Minute)
	want := clk.Now()
	w := memWS(t, srv, "/rooms/1")
	for _, frame := range []string{`{"text":"hi"}`, `not json`} {
		w.text(frame)
		select {
		case s := <-got:
			if !s.now.Equal(want) {
				t.Fatalf("Now(ctx) in the callback for %q reads %v, want the app's clock at %v", frame, s.now, want)
			}
			s.log.Info("from the callback")
		case <-time.After(5 * time.Second):
			t.Fatalf("no callback ran for %q", frame)
		}
	}
	if !strings.Contains(lb.String(), "from the callback") {
		t.Fatalf("Logger(ctx) in a callback did not write to the app's logger: %q", lb.String())
	}
}

func TestAWebSocketRouteReturnsARouteThatBuildsItsURL(t *testing.T) {
	app := bites.New()

	r := app.Public().WebSocket("/rooms/{id}", newRoom().join)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in wsIn
	in.ID = 7
	if u := r.URL(in); u != "/rooms/7" {
		t.Fatalf("URL = %q; want /rooms/7", u)
	}
}

func TestAPathParamThatIsNotANumberRefusesTheHandshakeWithA400NamingPathIDAndNoUpgrade(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := handshake(t, srv.Conn("203.0.113.9:4000"), "/rooms/abc")
	want := `{"title":"Bad Request","status":400,"errors":[{"location":"path.id","message":"expected an integer","rule":"type"}]}`
	if w.status != 400 || w.body != want {
		t.Fatalf("%d %s", w.status, w.body)
	}
	select {
	case <-e.socket:
		t.Fatal("the handler ran for a handshake whose Input was refused")
	default:
	}
}

// ---- the handshake ----

func TestFramesSentInTheSameWriteAsTheHandshakeReachTheSocket(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	req := "GET /rooms/7 HTTP/1.1\r\nHost: test\r\nUpgrade: WebSocket\r\nConnection: keep-alive, Upgrade\r\nSec-WebSocket-Key: " + wsKey + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	early := ws.AppendClientFrame([]byte(req), true, ws.OpText, []byte(`{"text":"one"}`), [4]byte{9, 8, 7, 6})
	early = ws.AppendClientFrame(early, true, ws.OpText, []byte(`{"text":"two"}`), [4]byte{9, 8, 7, 6})
	w := rawHandshake(t, srv.Conn("203.0.113.9:4000"), string(early))
	if w.status != 101 {
		t.Fatalf("handshake answered %d %v %s", w.status, w.hdr, w.body)
	}
	w.expectText(`{"text":"one"}`)
	w.expectText(`{"text":"two"}`)
}

func TestAHandshakeThatIsNotAValidWebSocketOpeningIsRefusedWithTheStatusADR0046Gives(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	base := "Host: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + wsKey + "\r\nSec-WebSocket-Version: 13\r\n"
	for _, tc := range []struct {
		name, req string
		status    int
		allow     string
		version   string
	}{
		{"HEAD", "HEAD /rooms/1 HTTP/1.1\r\n" + base + "\r\n", 405, "GET", ""},
		{"a plain GET", "GET /rooms/1 HTTP/1.1\r\nHost: test\r\n\r\n", 400, "", ""},
		{"another version", "GET /rooms/1 HTTP/1.1\r\n" + strings.Replace(base, "Version: 13", "Version: 12", 1) + "\r\n", 426, "", "13"},
		{"no key", "GET /rooms/1 HTTP/1.1\r\nHost: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n\r\n", 400, "", ""},
		{"a body", "GET /rooms/1 HTTP/1.1\r\n" + base + "Content-Length: 2\r\n\r\nhi", 400, "", ""},
	} {
		w := rawHandshake(t, srv.Conn("203.0.113.9:4000"), tc.req)
		if w.status != tc.status || w.hdr["content-type"] != "application/problem+json" {
			t.Fatalf("%s: %d %v %s", tc.name, w.status, w.hdr, w.body)
		}
		if tc.allow != "" && w.hdr["allow"] != tc.allow {
			t.Fatalf("%s: Allow %q", tc.name, w.hdr["allow"])
		}
		if tc.version != "" && w.hdr["sec-websocket-version"] != tc.version {
			t.Fatalf("%s: Sec-WebSocket-Version %q", tc.name, w.hdr["sec-websocket-version"])
		}
		if tc.name != "HEAD" && !strings.Contains(w.body, "WebSocket route /rooms/{id}") {
			t.Fatalf("%s: the detail does not name the route as a WebSocket route: %s", tc.name, w.body)
		}
	}
	if w := rawHandshake(t, srv.Conn("203.0.113.9:4000"), "POST /rooms/1 HTTP/1.1\r\n"+base+"Content-Length: 0\r\n\r\n"); w.status != 405 {
		t.Fatalf("POST: %d", w.status)
	}
}

func TestAnOriginOfAnotherSiteIsRefusedWith403BeforeAnyProviderRunsAndTheRulesOfADR0046Hold(t *testing.T) {
	var providers atomic.Int32
	type origin struct{ User wsUser }
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Provide(func(context.Context, struct{}) (wsUser, error) {
			providers.Add(1)
			return wsUser{Name: "ada"}, nil
		})
		app.Public().WebSocket("/open", func(context.Context, origin, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{}, nil
		})
		app.Public().WebSocket("/listed", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{}, nil
		}, bites.AllowOrigins("https://App.Example.com"))
		app.Public().WebSocket("/any", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{}, nil
		}, bites.AllowAnyOrigin())
	})
	for _, tc := range []struct {
		name, target string
		origin       []string
		status       int
	}{
		{"no Origin is not a browser", "/open", nil, 101},
		{"the same host", "/open", []string{"Origin: http://test"}, 101},
		{"the same host in another case", "/open", []string{"Origin: http://TEST"}, 101},
		{"the default port of the Origin's scheme", "/open", []string{"Origin: https://test:443"}, 101},
		{"another site", "/open", []string{"Origin: https://evil.example"}, 403},
		{"a host that only starts the same", "/open", []string{"Origin: http://test.evil.example"}, 403},
		{"null", "/open", []string{"Origin: null"}, 403},
		{"another port", "/open", []string{"Origin: http://test:3000"}, 403},
		{"a path", "/open", []string{"Origin: http://test/"}, 403},
		{"a ws scheme", "/open", []string{"Origin: ws://test"}, 403},
		{"two Origin headers", "/open", []string{"Origin: http://test", "Origin: http://test"}, 403},
		{"a listed origin, in any case", "/listed", []string{"Origin: https://app.example.com"}, 101},
		{"the route's own host is still allowed beside a list", "/listed", []string{"Origin: http://test"}, 101},
		{"an unlisted origin", "/listed", []string{"Origin: https://app.example.com:8443"}, 403},
		{"AllowAnyOrigin lets another site in", "/any", []string{"Origin: https://evil.example"}, 101},
		{"AllowAnyOrigin lets null in", "/any", []string{"Origin: null"}, 101},
	} {
		before := providers.Load()
		w := handshake(t, srv.Conn("203.0.113.9:4000"), tc.target, tc.origin...)
		if w.status != tc.status {
			t.Fatalf("%s: %d %s", tc.name, w.status, w.body)
		}
		if tc.status == 403 {
			if w.hdr["content-type"] != "application/problem+json" || !strings.Contains(w.body, "WebSocket route "+tc.target) {
				t.Fatalf("%s: %v %s", tc.name, w.hdr, w.body)
			}
			if providers.Load() != before {
				t.Fatalf("%s: a Provider ran for a handshake whose Origin was refused", tc.name)
			}
		}
	}
}

func TestBehindAProxyThatRewritesHostTheOriginIsComparedWithTheForwardedHostItWrote(t *testing.T) {
	h := func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
		return bites.Inbox[wsMsg]{}, nil
	}
	// The proxies of proxies_test.go: balancers are trusted for X-Forwarded-For only, rewriters also
	// for X-Forwarded-Host and X-Forwarded-Prefix.
	trust := func(host bool) func(*bites.Options) {
		return func(o *bites.Options) {
			o.TrustedProxies = bites.TrustedProxies{
				Prefixes:      []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
				ForwardedHost: host, ForwardedPrefix: host,
			}
		}
	}
	rewriters, balancers := trust(true), trust(false)
	for _, tc := range []struct {
		name   string
		opts   []func(*bites.Options)
		peer   string
		extra  []string
		status int
	}{
		{"the forwarded host of a trusted proxy", []func(*bites.Options){rewriters}, "10.0.0.5:4000",
			[]string{"X-Forwarded-Host: chat.example.com", "Origin: https://chat.example.com"}, 101},
		{"the rightmost element, the one the nearest proxy wrote", []func(*bites.Options){rewriters}, "10.0.0.5:4000",
			[]string{"X-Forwarded-Host: evil.example, chat.example.com", "Origin: https://chat.example.com"}, 101},
		{"the Host is still the request's own authority", []func(*bites.Options){rewriters}, "10.0.0.5:4000",
			[]string{"X-Forwarded-Host: chat.example.com", "Origin: http://test"}, 101},
		{"another site behind the same proxy", []func(*bites.Options){rewriters}, "10.0.0.5:4000",
			[]string{"X-Forwarded-Host: chat.example.com", "Origin: https://evil.example"}, 403},
		{"a client that reached the port directly names its own", []func(*bites.Options){rewriters}, "203.0.113.9:4000",
			[]string{"X-Forwarded-Host: evil.example", "Origin: https://evil.example"}, 403},
		{"a proxy trusted for X-Forwarded-For only", []func(*bites.Options){balancers}, "10.0.0.5:4000",
			[]string{"X-Forwarded-Host: evil.example", "Origin: https://evil.example"}, 403},
		{"a forwarded host that is not a host", []func(*bites.Options){rewriters}, "10.0.0.5:4000",
			[]string{"X-Forwarded-Host: evil.example/x", "Origin: https://evil.example"}, 403},
	} {
		srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/open", h) }, tc.opts...)
		if w := handshake(t, srv.Conn(tc.peer), "/open", tc.extra...); w.status != tc.status {
			t.Errorf("%s: %d %s", tc.name, w.status, w.body)
		}
	}
}

func TestTheOriginsSchemeMustMatchTheSchemeATrustedProxyForwarded(t *testing.T) {
	h := func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
		return bites.Inbox[wsMsg]{}, nil
	}
	trust := func(o *bites.Options) {
		o.TrustedProxies = bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, ForwardedHost: true}
	}
	for _, tc := range []struct {
		name, peer string
		extra      []string
		status     int
	}{
		{"an https origin when the proxy says https", "10.0.0.5:4000",
			[]string{"X-Forwarded-Proto: https", "X-Forwarded-Host: chat.example.com", "Origin: https://chat.example.com"}, 101},
		{"an http origin of the same host when the proxy says https", "10.0.0.5:4000",
			[]string{"X-Forwarded-Proto: https", "X-Forwarded-Host: chat.example.com", "Origin: http://chat.example.com"}, 403},
		{"an https origin when the proxy says http", "10.0.0.5:4000",
			[]string{"X-Forwarded-Proto: http", "X-Forwarded-Host: chat.example.com", "Origin: https://chat.example.com"}, 403},
		{"the rightmost element of X-Forwarded-Proto", "10.0.0.5:4000",
			[]string{"X-Forwarded-Proto: http, https", "X-Forwarded-Host: chat.example.com", "Origin: https://chat.example.com"}, 101},
		{"no X-Forwarded-Proto compares no scheme", "10.0.0.5:4000",
			[]string{"X-Forwarded-Host: chat.example.com", "Origin: http://chat.example.com"}, 101},
		{"a header from a peer that is not trusted is ignored", "203.0.113.9:4000",
			[]string{"X-Forwarded-Proto: https", "Origin: http://test"}, 101},
	} {
		srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/open", h) }, trust)
		if w := handshake(t, srv.Conn(tc.peer), "/open", tc.extra...); w.status != tc.status {
			t.Errorf("%s: %d %s", tc.name, w.status, w.body)
		}
	}
}

func TestTheAppsOwnAllowedOriginsApplyToEveryWebSocketRouteAndARoutesOwnReplaceThem(t *testing.T) {
	h := func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
		return bites.Inbox[wsMsg]{}, nil
	}
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/a", h)
		app.Public().Group("/g").WebSocket("/b", h, bites.AllowOrigins("https://other.example"))
	}, func(o *bites.Options) { o.Origins = []string{"https://app.example", "https://other.example"} })
	for target, tc := range map[string]struct {
		origin string
		status int
	}{
		"/a":   {"https://app.example", 101},
		"/g/b": {"https://other.example", 101},
	} {
		if w := handshake(t, srv.Conn("203.0.113.9:4000"), target, "Origin: "+tc.origin); w.status != tc.status {
			t.Fatalf("%s: %d", target, w.status)
		}
	}
	if w := handshake(t, srv.Conn("203.0.113.9:4000"), "/g/b", "Origin: https://app.example"); w.status != 403 {
		t.Fatalf("the group's list replaces the app's: %d", w.status)
	}
}

// ---- before the 101: Providers, middleware, Validate and the handler's error ----

type wsUser struct{ Name string }

type wsAuthIn struct {
	User wsUser
	ID   int64 `path:"id"`
}

func (in *wsAuthIn) Validate() error {
	if in.ID == 13 {
		return bites.InvalidAt("path.id", "unlucky")
	}
	return nil
}

func TestAProviderAnswersAnUnauthenticatedHandshakeWith401AndFillsTheInputOfAnAuthenticatedOne(t *testing.T) {
	var seen atomic.Value
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Provide(func(_ context.Context, req bites.Request) (wsUser, error) {
			if req.Header("Authorization") != "Bearer ok" {
				return wsUser{}, bites.Unauthorized("no token")
			}
			return wsUser{Name: "ada"}, nil
		})
		app.Public().WebSocket("/rooms/{id}", func(_ context.Context, in wsAuthIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			seen.Store(in.User.Name)
			return bites.Inbox[wsMsg]{OnMessage: func(_ context.Context, m wsMsg) error {
				return s.Send(wsOut{Text: in.User.Name + ": " + m.Text})
			}}, nil
		})
	})
	w := handshake(t, srv.Conn("203.0.113.9:4000"), "/rooms/1")
	if w.status != 401 || !strings.Contains(w.body, "no token") {
		t.Fatalf("%d %s", w.status, w.body)
	}
	w = memWS(t, srv, "/rooms/1", "Authorization: Bearer ok")
	w.text(`{"text":"hi"}`)
	w.expectText(`{"text":"ada: hi"}`)
	if seen.Load() != "ada" {
		t.Fatalf("the handler saw %v", seen.Load())
	}
}

func TestAnInputsValidateRunsBeforeTheUpgradeAndItsErrorIsTheAnswer(t *testing.T) {
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Provide(func(context.Context, struct{}) (wsUser, error) { return wsUser{}, nil })
		app.Public().WebSocket("/rooms/{id}", func(context.Context, wsAuthIn, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			t.Error("the handler ran")
			return bites.Inbox[wsMsg]{}, nil
		})
	})
	w := handshake(t, srv.Conn("203.0.113.9:4000"), "/rooms/13")
	if w.status != 400 || !strings.Contains(w.body, `"location":"path.id","message":"unlucky"`) {
		t.Fatalf("%d %s", w.status, w.body)
	}
}

func TestMiddlewareRunsBeforeTheUpgradeCanAddAHeaderToThe101AndCanRefuseIt(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) {
		g := app.Public().Group("/api")
		g.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			if req.Header("X-Deny") != "" {
				return bites.Response{}, bites.Forbidden("denied by middleware")
			}
			res := next.Call(ctx)
			res.AddHeader("X-Seen", "yes")
			return res, nil
		}))
		g.WebSocket("/rooms/{id}", e.join)
	})
	w := memWS(t, srv, "/api/rooms/1")
	if w.hdr["x-seen"] != "yes" {
		t.Fatalf("the 101 lacks the middleware's header: %v", w.hdr)
	}
	w.text(`{"text":"x"}`)
	w.expectText(`{"text":"x"}`)
	if d := handshake(t, srv.Conn("203.0.113.9:4000"), "/api/rooms/1", "X-Deny: 1"); d.status != 403 || !strings.Contains(d.body, "denied by middleware") {
		t.Fatalf("%d %s", d.status, d.body)
	}
}

func TestAHandlerErrorBeforeTheInboxIsTheAnswerAndTheSocketItWasGivenIsDead(t *testing.T) {
	got := make(chan *bites.Socket[wsOut], 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			got <- s
			return bites.Inbox[wsMsg]{}, bites.Forbidden("room is full")
		})
	})
	w := handshake(t, srv.Conn("203.0.113.9:4000"), "/rooms/1")
	if w.status != 403 || !strings.Contains(w.body, "room is full") || w.hdr["upgrade"] != "" {
		t.Fatalf("%d %v %s", w.status, w.hdr, w.body)
	}
	s := <-got
	if err := s.Send(wsOut{Text: "x"}); !errors.Is(err, bites.ErrSocketClosed) {
		t.Fatalf("Send on the socket of a refused handshake returned %v", err)
	}
	if s.Context().Err() == nil {
		t.Fatal("its context is live")
	}
}

func TestAMessageSentBeforeTheHandlerReturnsGoesOutAfterThe101(t *testing.T) {
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/hello", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			if err := s.Send(wsOut{Text: "welcome"}); err != nil {
				return bites.Inbox[wsMsg]{}, err
			}
			return bites.Inbox[wsMsg]{}, nil
		})
	})
	w := srv.Dial("/hello")
	if got := w.ReadText(); got != `{"text":"welcome"}` {
		t.Fatalf("got %q", got)
	}
}

// ---- the close paths ----

func TestAClientCloseIsAnsweredWithTheSameStatusAndOnCloseSeesItAsTheClients(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := srv.Dial("/rooms/1")
	w.Close(3001, "bye")
	w.ExpectClose(3001)
	w.ExpectEOF()
	info := e.waitClosed(t)
	if info.Status != 3001 || info.Reason != "bye" || !info.Remote {
		t.Fatalf("%+v", info)
	}
	if err := e.sock(t).Send(wsOut{}); !errors.Is(err, bites.ErrSocketClosed) {
		t.Fatalf("a kept Socket returned %v", err)
	}
}

func TestAServerCloseSendsTheStatusWaitsForTheClientsAnswerAndOnCloseSeesItAsTheServers(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	if err := s.Close(1000, "done"); err != nil {
		t.Fatal(err)
	}
	if got := w.expectClose(1000); got != "done" {
		t.Fatalf("reason %q", got)
	}
	if err := s.Send(wsOut{}); !errors.Is(err, bites.ErrSocketClosed) {
		t.Fatalf("Send after Close returned %v", err)
	}
	if err := s.Close(1000, ""); !errors.Is(err, bites.ErrSocketClosed) {
		t.Fatalf("a second Close returned %v", err)
	}
	if s.Context().Err() == nil {
		t.Fatal("the context was not cancelled by Close")
	}
	w.closeWith(1000, "")
	w.expectEOF()
	if info := e.waitClosed(t); info.Status != 1000 || info.Reason != "done" || info.Remote {
		t.Fatalf("%+v", info)
	}
}

func TestACloseWithAStatusAServerMayNotSendOrALongReasonIsRefusedAndClosesNothing(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	for _, code := range []uint16{1005, 1006, 1015, 999, 2000, 5000} {
		if err := s.Close(code, ""); err == nil {
			t.Fatalf("Close(%d) was accepted", code)
		}
	}
	if err := s.Close(1000, strings.Repeat("x", 124)); err == nil {
		t.Fatal("a 124 byte reason was accepted")
	}
	w.text(`{"text":"still open"}`)
	w.expectText(`{"text":"still open"}`)
}

func TestACloseAtClosesTheSocketWhenTheAppsClockReachesTheTimeAndNotBefore(t *testing.T) {
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	if err := s.CloseAt(clk.Now().Add(20*time.Second), bites.CloseUnauthorized, "token expired"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(19 * time.Second)
	w.text(`{"text":"still open"}`)
	w.expectText(`{"text":"still open"}`)
	clk.Advance(2 * time.Second)
	if got := w.expectClose(4401); got != "token expired" {
		t.Fatalf("reason %q", got)
	}
	w.closeWith(4401, "")
	w.expectEOF()
	if info := e.waitClosed(t); info.Status != 4401 || info.Reason != "token expired" || info.Remote {
		t.Fatalf("%+v", info)
	}
}

func TestACloseAtATimeThatHasPassedClosesAtOnceAndOneWithABadStatusIsRefused(t *testing.T) {
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	if err := s.CloseAt(clk.Now().Add(time.Minute), 1006, "x"); err == nil {
		t.Fatal("CloseAt accepted a status a server may not send")
	}
	w.text(`{"text":"still open"}`)
	w.expectText(`{"text":"still open"}`)
	if err := s.CloseAt(clk.Now().Add(-time.Second), bites.CloseUnauthorized, "token expired"); err != nil {
		t.Fatal(err)
	}
	if got := w.expectClose(4401); got != "token expired" {
		t.Fatalf("reason %q", got)
	}
	if err := s.CloseAt(clk.Now().Add(time.Hour), bites.CloseUnauthorized, ""); !errors.Is(err, bites.ErrSocketClosed) && err != nil {
		t.Fatalf("CloseAt on a closing socket returned %v", err)
	}
}

func TestAClientThatNeverAnswersAServerCloseIsDroppedAfterFiveSeconds(t *testing.T) {
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	s.Close(1001, "")
	w.expectClose(1001)
	for range 6 {
		clk.Advance(time.Second)
	}
	w.expectEOF()
	if info := e.waitClosed(t); info.Status != 1001 {
		t.Fatalf("%+v", info)
	}
}

func TestAClientThatLeavesWithoutAClosePutsOnCloseAt1006WithTheError(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	w.c.Close()
	info := e.waitClosed(t)
	if info.Status != 1006 || info.Remote || info.Err == nil {
		t.Fatalf("%+v", info)
	}
}

func TestAPingTheClientNeverAnswersClosesTheSocketAtTheSecondMissedPongWith1008(t *testing.T) {
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := srv.Dial("/rooms/1")
	w.NoAutoPong()
	for range 2 {
		clk.Advance(30 * time.Second)
		w.ReadPing()
	}
	clk.Advance(30 * time.Second)
	w.ExpectClose(1008)
	w.Close(1008, "")
	w.ExpectEOF()
	if info := e.waitClosed(t); info.Status != 1008 || info.Reason != "ping timeout" {
		t.Fatalf("%+v", info)
	}
}

func TestAClientThatAnswersEveryPingKeepsTheSocketOpenAndAnUnsolicitedPongCountsToo(t *testing.T) {
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	for i := range 6 {
		clk.Advance(30 * time.Second)
		op, p := w.next()
		if op != ws.OpPing {
			t.Fatalf("round %d: opcode %d", i, op)
		}
		if i%2 == 0 {
			w.write(true, ws.OpPong, p)
		} else {
			w.write(true, ws.OpPong, nil) // a pong of another payload is still a pong
		}
		// A message after the pong makes sure the server has read it before the clock moves.
		w.text(`{"text":"alive"}`)
		w.expectText(`{"text":"alive"}`)
	}
}

func TestAPingFromTheClientIsAnsweredWithAPongOfTheSamePayload(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := srv.Dial("/rooms/1")
	w.Ping("hello")
	if m, err := w.TryRead(0); err != nil || m.Kind != bitetest.Pong || m.Text() != "hello" {
		t.Fatalf("got a %s %q", m.Kind, m.Data)
	}
}

func TestMoreThan32PingsAtOnceCloseTheSocketWith1008(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	var b []byte
	for range 40 {
		b = ws.AppendClientFrame(b, true, ws.OpPing, nil, [4]byte{1, 2, 3, 4})
	}
	w.c.Write(b)
	for {
		op, p := w.next()
		if op == ws.OpClose {
			if len(p) < 2 || p[0] != 0x03 || p[1] != 0xf0 {
				t.Fatalf("close %v", p)
			}
			break
		}
	}
}

func TestAMessageThatDoesNotDecodeClosesTheSocketWith1007NamingTheFieldUnlessOnMalformedKeepsIt(t *testing.T) {
	kept := make(chan error, 2)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/strict", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{OnMessage: func(_ context.Context, m wsMsg) error { return s.Send(wsOut{Text: m.Text}) }}, nil
		})
		app.Public().WebSocket("/lenient", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{
				OnMessage: func(_ context.Context, m wsMsg) error { return s.Send(wsOut{Text: m.Text}) },
				OnMalformed: func(_ context.Context, raw []byte, err error) error {
					kept <- err
					return s.Send(wsOut{Text: "bad: " + string(raw)})
				},
			}, nil
		})
	})
	w := memWS(t, srv, "/strict")
	w.text(`{"text":5}`)
	if reason := w.expectClose(1007); !strings.Contains(reason, "text") {
		t.Fatalf("the reason %q does not name the field", reason)
	}
	w = memWS(t, srv, "/lenient")
	w.text(`{"text":5}`)
	w.expectText(`{"text":"bad: {\"text\":5}"}`)
	w.text(`not json`)
	w.expectText(`{"text":"bad: not json"}`)
	w.text(`{"text":"fine"}`)
	w.expectText(`{"text":"fine"}`)
	err := <-kept
	var me *bites.MalformedError
	if !errors.Is(err, bites.ErrMalformedMessage) || !errors.As(err, &me) || me.Errors[0].Location != "message.text" {
		t.Fatalf("%v %+v", err, me)
	}
}

func TestASocketThatOnlySendsClosesWith1003WhenTheClientSendsAnyMessage(t *testing.T) {
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/feed", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.SendOnly, error) {
			if err := s.Send(wsOut{Text: "hello"}); err != nil {
				return bites.SendOnly{}, err
			}
			return bites.SendOnly{}, nil
		})
	})
	for _, msg := range []string{`{}`, `not json`} {
		w := memWS(t, srv, "/feed")
		w.expectText(`{"text":"hello"}`)
		w.text(msg)
		if reason := w.expectClose(1003); reason != "this socket takes no messages" {
			t.Fatalf("%q: the reason is %q", msg, reason)
		}
	}
}

func TestAPanicInOnMessageIsRecoveredLoggedAndClosesTheSocketWith1011(t *testing.T) {
	closed := make(chan bites.CloseInfo, 1)
	srv, _, logs := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/boom", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{
				OnMessage: func(context.Context, wsMsg) error { panic("kaput") },
				OnClose:   func(i bites.CloseInfo) { closed <- i },
			}, nil
		})
	})
	w := memWS(t, srv, "/boom")
	w.text(`{"text":"x"}`)
	w.expectClose(1011)
	w.closeWith(1011, "")
	w.expectEOF()
	if i := <-closed; i.Status != 1011 {
		t.Fatalf("%+v", i)
	}
	if !strings.Contains(logs.String(), "kaput") || !strings.Contains(logs.String(), "panic in a WebSocket OnMessage") {
		t.Fatalf("the log does not carry the panic: %s", logs.String())
	}
}

func TestAnErrorFromOnMessageClosesTheSocketWith1011AndAWSErrorChoosesTheStatus(t *testing.T) {
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/err", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{OnMessage: func(context.Context, wsMsg) error { return errors.New("db down") }}, nil
		})
	})
	w := memWS(t, srv, "/err")
	w.text(`{"text":"x"}`)
	if reason := w.expectClose(1011); strings.Contains(reason, "db down") {
		t.Fatalf("the error text reached the client: %q", reason)
	}
}

func TestACloseErrorFromOnMessageClosesTheSocketWithItsStatusAndReasonEvenWrapped(t *testing.T) {
	closed := make(chan bites.CloseInfo, 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/c", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{
				OnMessage: func(context.Context, wsMsg) error {
					return fmt.Errorf("check token: %w", &bites.CloseError{Status: 4001, Reason: "token expired"})
				},
				OnClose: func(i bites.CloseInfo) { closed <- i },
			}, nil
		})
	})
	w := memWS(t, srv, "/c")
	w.text(`{"text":"x"}`)
	if reason := w.expectClose(4001); reason != "token expired" {
		t.Fatalf("reason %q", reason)
	}
	w.closeWith(4001, "")
	w.expectEOF()
	if i := <-closed; i.Status != 4001 || i.Remote {
		t.Fatalf("%+v", i)
	}
}

func TestACloseErrorFromOnMalformedChoosesTheStatusToo(t *testing.T) {
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/m", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{
				OnMessage: func(context.Context, wsMsg) error { return nil },
				OnMalformed: func(context.Context, []byte, error) error {
					return &bites.CloseError{Status: 1003, Reason: "speak JSON"}
				},
			}, nil
		})
	})
	w := memWS(t, srv, "/m")
	w.text(`not json`)
	if reason := w.expectClose(1003); reason != "speak JSON" {
		t.Fatalf("reason %q", reason)
	}
}

func TestACloseErrorWithAStatusAServerMayNotSendClosesWith1011AndIsLogged(t *testing.T) {
	for _, ce := range []bites.CloseError{{Status: 1006}, {Status: 1005}, {Status: 5000}, {Status: 4000, Reason: strings.Repeat("x", 124)}, {Status: 4000, Reason: "\xff"}} {
		srv, _, logs := startWS(t, func(app *bites.App) {
			app.Public().WebSocket("/bad", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
				return bites.Inbox[wsMsg]{OnMessage: func(context.Context, wsMsg) error { return &ce }}, nil
			})
		})
		w := memWS(t, srv, "/bad")
		w.text(`{"text":"x"}`)
		w.expectClose(1011)
		if !strings.Contains(logs.String(), "a CloseError a server may not send") {
			t.Fatalf("%+v: not logged: %s", ce, logs.String())
		}
	}
}

func TestAContextHandedToOnMessageIsCancelledWhenTheSocketStartsToClose(t *testing.T) {
	ctxs := make(chan context.Context, 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/ctx", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{OnMessage: func(ctx context.Context, _ wsMsg) error { ctxs <- ctx; return nil }}, nil
		})
	})
	w := memWS(t, srv, "/ctx")
	w.text(`{"text":"x"}`)
	ctx := <-ctxs
	if ctx.Err() != nil {
		t.Fatal("cancelled while open")
	}
	w.closeWith(1000, "")
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not cancelled by the client's close")
	}
}

func TestAReaderThatFallsMegabyteBehindIsClosedWith1008AndItsQueueIsDropped(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	big := wsOut{Text: strings.Repeat("x", 100<<10)}
	var err error
	sent := 0
	for ; err == nil && sent < 100; sent++ {
		err = s.Send(big)
	}
	if !errors.Is(err, bites.ErrSendQueueFull) || sent < 9 || sent > 13 {
		t.Fatalf("after %d sends of 100 KiB: %v", sent, err)
	}
	for {
		op, p := w.next()
		if op == ws.OpClose {
			if len(p) < 2 || p[0] != 0x03 || p[1] != 0xf0 {
				t.Fatalf("closed with %v, want 1008", p[:2])
			}
			break
		}
	}
	w.closeWith(1008, "")
	w.expectEOF()
	if info := e.waitClosed(t); info.Status != 1008 {
		t.Fatalf("%+v", info)
	}
}

func TestAMessageOverMaxMessageClosesTheSocketWith1009BeforeItIsRead(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join, bites.MaxMessage(1000)) })
	w := memWS(t, srv, "/rooms/1")
	w.text(`{"text":"` + strings.Repeat("x", 980) + `"}`)
	w.expectText(`{"text":"` + strings.Repeat("x", 980) + `"}`)
	w.text(`{"text":"` + strings.Repeat("x", 1000) + `"}`)
	w.expectClose(1009)
}

func TestABinaryFrameToARouteWhoseMessageIsNotBytesClosesTheSocketWith1003(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	w.write(true, ws.OpBinary, []byte(`{"text":"x"}`))
	w.expectClose(1003)
}

func TestARouteWhoseMessageAndSocketAreBytesTakesTextAndBinaryFramesAndSendsBinary(t *testing.T) {
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/raw", func(_ context.Context, _ Empty, s *bites.Socket[[]byte]) (bites.Inbox[[]byte], error) {
			return bites.Inbox[[]byte]{OnMessage: func(_ context.Context, m []byte) error {
				return s.Send(append([]byte("echo:"), m...))
			}}, nil
		})
	})
	w := memWS(t, srv, "/raw")
	w.write(true, ws.OpBinary, []byte{0, 1, 2})
	if op, p := w.next(); op != ws.OpBinary || string(p) != "echo:\x00\x01\x02" {
		t.Fatalf("%d %q", op, p)
	}
	w.text("plain")
	if op, p := w.next(); op != ws.OpBinary || string(p) != "echo:plain" {
		t.Fatalf("%d %q", op, p)
	}
}

func TestARawMessageKeepsTheExactBytesBesideTheDecodedValue(t *testing.T) {
	got := make(chan bites.Raw[wsMsg], 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/signed", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[bites.Raw[wsMsg]], error) {
			return bites.Inbox[bites.Raw[wsMsg]]{OnMessage: func(_ context.Context, m bites.Raw[wsMsg]) error { got <- m; return nil }}, nil
		})
	})
	w := memWS(t, srv, "/signed")
	const body = `{ "text" : "a" }`
	w.text(body)
	m := <-got
	if m.Value.Text != "a" || string(m.Bytes()) != body {
		t.Fatalf("%+v %q", m.Value, m.Bytes())
	}
	w.write(true, ws.OpBinary, []byte(body))
	w.expectClose(1003)
}

// ---- assembly (ADR 0046) ----

func TestAMessageSplitIntoFragmentsAndALargeOneArePutTogetherBeforeTheHandlerSeesThem(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	w.write(false, ws.OpText, []byte(`{"te`))
	w.write(false, ws.OpContinuation, []byte(`xt":"fra`))
	w.write(true, ws.OpContinuation, []byte(`gmented"}`))
	w.expectText(`{"text":"fragmented"}`)
	big := strings.Repeat("0123456789", 5000) // 50,000 bytes: three size classes
	w.text(`{"text":"` + big + `"}`)
	w.expectText(`{"text":"` + big + `"}`)
}

func TestAMessageNotFinishedInMessageTimeoutClosesTheSocketWith1008AndGivesItsMemoryBack(t *testing.T) {
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	w.write(false, ws.OpText, []byte(`{"text":"unfinished`))
	w.write(true, ws.OpPing, []byte("sync")) // the pong shows the server has read the fragment
	if op, _ := w.next(); op != ws.OpPong {
		t.Fatalf("opcode %d", op)
	}
	passMoveAfter(t, clk)
	clk.Advance(31 * time.Second)
	w.expectClose(1008)
	w.closeWith(1008, "")
	w.expectEOF()
	if info := e.waitClosed(t); info.Status != 1008 {
		t.Fatalf("%+v", info)
	}
}

func TestAReassemblyBudgetThatIsSpentClosesTheNextSocketThatSpillsWith1013AndItsEchoIsAccepted(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", e.join, bites.MaxMessage(16<<10))
	}, func(o *bites.Options) { o.Limits = bites.Limits{ReassemblyBudget: 20 << 10} })
	chunk := []byte(strings.Repeat("a", 8000))
	first := memWS(t, srv, "/rooms/1")
	first.write(false, ws.OpText, chunk) // 8,000 bytes: past the free 4 KiB, 16 KiB charged
	// Each socket is read on its own goroutine, so the second's fragment could be read first and
	// take the budget; the pong shows the server has read and charged the first's.
	first.write(true, ws.OpPing, []byte("sync"))
	if op, _ := first.next(); op != ws.OpPong {
		t.Fatalf("opcode %d", op)
	}
	second := memWS(t, srv, "/rooms/2")
	second.write(false, ws.OpText, chunk)
	second.expectClose(1013)
	second.closeWith(1013, "") // the echo of the status the server sent: not a protocol error
	second.expectEOF()
	if info := e.waitClosed(t); info.Status != 1013 || info.Cause != bites.CauseServer {
		t.Fatalf("reassembly budget close reported %+v, want status 1013 and CauseServer", info)
	}
	// The first socket still has its share, and finishing its message gives it back.
	first.write(true, ws.OpContinuation, []byte(`"`))
	first.expectClose(1007) // the 8,001 bytes are not JSON: a decoded message, and a refused one
}

func TestACompressedMessageThatSpillsReassemblyBudgetClosesWith1013AndCauseServer(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", e.join, bites.MaxMessage(16<<10))
	}, func(o *bites.Options) {
		o.Limits = bites.Limits{ReassemblyBudget: 20 << 10}
		o.WebSocketCompression = &bites.WebSocketCompression{MinSize: 64}
	})
	chunk := []byte(strings.Repeat("a", 8000))
	first := memWS(t, srv, "/rooms/1")
	first.write(false, ws.OpText, chunk) // 8,000 bytes: charges 16 KiB, leaving 4 KiB
	first.write(true, ws.OpPing, []byte("sync"))
	if op, _ := first.next(); op != ws.OpPong {
		t.Fatalf("opcode %d", op)
	}
	second := memWS(t, srv, "/rooms/2", offerDeflate)
	// A tiny compressed payload that inflates to ~12 KiB (under MaxMessage=16 KiB, over the 4 KiB left).
	compressed := compressMessage(t, `{"text":"`+strings.Repeat("a", 12000)+`"}`)
	if len(compressed) > 1024 {
		t.Fatalf("compressed payload is %d bytes, expected tiny", len(compressed))
	}
	second.writeCompressed(ws.OpText, compressed)
	second.expectClose(1013)
	second.closeWith(1013, "")
	second.expectEOF()
	if info := e.waitClosed(t); info.Status != 1013 || info.Cause != bites.CauseServer {
		t.Fatalf("compressed reassembly budget close reported %+v, want status 1013 and CauseServer", info)
	}
}

func TestARouteWhoseMaxMessageIsAboveTheReassemblyBudgetIsRefusedAtRegistration(t *testing.T) {
	app := bites.New(bites.Options{Limits: bites.Limits{ReassemblyBudget: 16 << 10}})
	app.Public().WebSocket("/x", newRoom().join, bites.MaxMessage(32<<10))
	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "MaxMessage is 32768 bytes, above the app's reassembly budget of 16384") {
		t.Fatalf("Check returned %v", err)
	}
}

// ---- real connections ----

func serveTCP(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) (addr string, app *bites.App) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	lb := &logBuf{}
	o := bites.Options{Logger: slog.New(slog.NewTextHandler(lb, nil))}
	for _, f := range opts {
		f(&o)
	}
	app = bites.New(o)

	register(app)
	go app.Serve(context.Background(), ln)
	t.Cleanup(func() { bites.CloseForTest(app) })
	return ln.Addr().String(), app
}

func TestAWebSocketOverLoopbackTCPEchoesFragmentsBroadcastsAndClosesCleanly(t *testing.T) {
	e := newRoom()
	topic := realtime.NewTopics[wsOut]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
	addr, _ := serveTCP(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(ctx context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			topic.Subscribe("1", s)
			return e.join(ctx, in, s)
		})
	})
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	w := handshake(t, c, "/rooms/1")
	if w.status != 101 {
		t.Fatalf("%d %s", w.status, w.body)
	}
	for i := range 50 {
		w.text(`{"text":"msg ` + strings.Repeat("y", i) + `"}`)
		w.expectText(`{"text":"msg ` + strings.Repeat("y", i) + `"}`)
	}
	big := strings.Repeat("z", 60000)
	w.text(`{"text":"` + big + `"}`)
	w.expectText(`{"text":"` + big + `"}`)
	w.write(false, ws.OpText, []byte(`{"text":"a`))
	w.write(true, ws.OpContinuation, []byte(`b"}`))
	w.expectText(`{"text":"ab"}`)
	topic.Publish("1", wsOut{Text: "pushed"})
	w.expectText(`{"text":"pushed"}`)
	// Sleep past the engine's move to a fresh goroutine, then talk again.
	time.Sleep(250 * time.Millisecond)
	w.text(`{"text":"after the move"}`)
	w.expectText(`{"text":"after the move"}`)
	w.closeWith(1000, "bye")
	w.expectClose(1000)
	w.expectEOF()
	if info := e.waitClosed(t); info.Status != 1000 || !info.Remote {
		t.Fatalf("%+v", info)
	}
}

func TestAWebSocketOverTLSEchoesAndBroadcastsThroughTheFlusherAlone(t *testing.T) {
	scfg, ccfg := tlsConfigs(t)
	e := newRoom()
	topic := realtime.NewTopics[wsOut]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().WebSocket("/rooms/{id}", func(ctx context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
		topic.Subscribe("1", s)
		return e.join(ctx, in, s)
	})
	go app.Serve(context.Background(), ln, bites.TLS(scfg))
	defer bites.CloseForTest(app)
	c, err := tls.Dial("tcp", ln.Addr().String(), ccfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	w := handshake(t, c, "/rooms/1")
	if w.status != 101 {
		t.Fatalf("%d %s", w.status, w.body)
	}
	for i := range 20 {
		w.text(`{"text":"tls ` + strings.Repeat("y", i) + `"}`)
		w.expectText(`{"text":"tls ` + strings.Repeat("y", i) + `"}`)
	}
	big := strings.Repeat("z", 40000)
	w.text(`{"text":"` + big + `"}`)
	w.expectText(`{"text":"` + big + `"}`)
	topic.Publish("1", wsOut{Text: "pushed"})
	w.expectText(`{"text":"pushed"}`)
	time.Sleep(250 * time.Millisecond)
	w.text(`{"text":"after the move"}`)
	w.expectText(`{"text":"after the move"}`)
	w.closeWith(1000, "")
	w.expectClose(1000)
	if info := e.waitClosed(t); info.Status != 1000 {
		t.Fatalf("%+v", info)
	}
}

func TestShutdownSendsAnOpenWebSocketCloseWith1001AndOnCloseSeesIt(t *testing.T) {
	e := newRoom()
	addr, app := serveTCP(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	w := handshake(t, c, "/rooms/1")
	if w.status != 101 {
		t.Fatal(w.status)
	}
	e.sock(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- bites.ShutdownForTest(app, ctx) }()
	w.expectClose(1001)
	w.closeWith(1001, "")
	w.expectEOF()
	if err := <-done; err != nil {
		t.Fatalf("Shutdown returned %v: the socket answered its Close", err)
	}
	if info := e.waitClosed(t); info.Status != 1001 || info.Remote {
		t.Fatalf("OnClose saw %+v, want status 1001 sent by the server", info)
	}
}

func TestShutdownDropsAWebSocketThatDoesNotAnswerItsCloseAfterTheCloseTimeoutAndOnCloseStillSees1001(t *testing.T) {
	e := newRoom()
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(&logBuf{}, nil))})

	app.Public().WebSocket("/rooms/{id}", e.join)
	srv := bitetest.New(t, app)
	w := memWS(t, srv, "/rooms/1")
	e.sock(t)
	done := make(chan error, 1)
	go func() { done <- bites.ShutdownForTest(app, context.Background()) }()
	w.expectClose(1001)
	waitFor(t, "the close deadline to be armed", func() bool { return clk.Pending() > 0 })
	clk.Advance(6 * time.Second)
	w.expectEOF()
	if err := <-done; err != nil {
		t.Fatalf("Shutdown returned %v", err)
	}
	if info := e.waitClosed(t); info.Status != 1001 {
		t.Fatalf("OnClose saw %+v, want 1001", info)
	}
}

func TestAMessageSentToAWebSocketAfterShutdownBeganIsNotDelivered(t *testing.T) {
	e := newRoom()
	var got atomic.Int32
	addr, app := serveTCP(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{
				OnMessage: func(context.Context, wsMsg) error { got.Add(1); return nil },
				OnClose:   func(info bites.CloseInfo) { e.closed <- info },
			}, nil
		})
	})
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	w := handshake(t, c, "/rooms/1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- bites.ShutdownForTest(app, ctx) }()
	w.expectClose(1001)
	w.text(`{"text":"late"}`)
	w.closeWith(1001, "")
	w.expectEOF()
	<-done
	e.waitClosed(t)
	if got.Load() != 0 {
		t.Fatal("a message sent after the server's Close reached the handler")
	}
}

func TestAWebSocketHandshakeInFlightWhenShutdownStartsOpensAndThenGets1001(t *testing.T) {
	e := newRoom()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	addr, app := serveTCP(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(ctx context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			entered <- struct{}{}
			<-release
			return e.join(ctx, in, s)
		})
	})
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	req := "GET /rooms/1 HTTP/1.1\r\nHost: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + wsKey + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	res := make(chan *wsc, 1)
	go func() { res <- rawHandshake(t, c, req) }()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- bites.ShutdownForTest(app, ctx) }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	w := <-res
	if w.status != 101 {
		t.Fatalf("handshake answered %d", w.status)
	}
	w.expectClose(1001)
	w.closeWith(1001, "")
	if err := <-done; err != nil {
		t.Fatalf("Shutdown returned %v", err)
	}
	if info := e.waitClosed(t); info.Status != 1001 {
		t.Fatalf("OnClose saw %+v", info)
	}
}

var _ = bitetest.NewClock

// A handler that sends and joins a topic, then refuses the handshake, gives both back: the topic
// does not keep the refused socket, and the bytes it queued return to the app's SendBudget, or a
// client could drain the budget with refused handshakes until every socket closed with 1013.
func TestARefusedHandshakeLeavesItsTopicsAndGivesBackTheSendBudgetItsEarlySendsTook(t *testing.T) {
	topic := realtime.NewTopics[wsOut]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
	big := strings.Repeat("x", 400)
	okSock := make(chan *bites.Socket[wsOut], 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/refused", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			s.Send(wsOut{Text: big})
			topic.Subscribe("1", s)
			return bites.Inbox[wsMsg]{}, bites.Forbidden("no")
		})
		app.Public().WebSocket("/ok", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			okSock <- s
			return bites.Inbox[wsMsg]{}, nil
		})
	}, func(o *bites.Options) { o.Limits = bites.Limits{SendBudget: 1000} })
	for range 3 {
		if w := handshake(t, srv.Conn("203.0.113.9:4000"), "/refused"); w.status != 403 {
			t.Fatalf("status %d, want 403", w.status)
		}
	}
	if n := topic.Len("1"); n != 0 {
		t.Fatalf("the topic holds %d refused sockets, want 0", n)
	}
	memWS(t, srv, "/ok")
	if err := (<-okSock).Send(wsOut{Text: strings.Repeat("y", 300)}); err != nil {
		t.Fatalf("a Send of 300 bytes on a healthy socket under a budget of 1000: %v", err)
	}
}

// A slow reader on plain TCP takes inline writes until the kernel's buffer is full, then a queue
// until it overflows, which closes the socket and drops the queue. What reaches the client is
// whole frames and then the Close, never a Close inside a frame's payload. The narrow case of a
// frame cut short inline and its rest still queued when the queue is dropped is driven directly
// in internal/engine/ws_test.go.
func TestASlowReaderClosedForItsQueueReceivesEveryFrameWholeAndThenTheClose(t *testing.T) {
	big := strings.Repeat("x", 64<<10)
	done := make(chan error, 1)
	addr, _ := serveTCP(t, func(app *bites.App) {
		app.Public().WebSocket("/flood", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			go func() {
				for {
					if err := s.Send(wsOut{Text: big}); err != nil {
						done <- err
						return
					}
				}
			}()
			return bites.Inbox[wsMsg]{}, nil
		})
	})
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	w := handshake(t, c, "/flood")
	if w.status != 101 {
		t.Fatalf("status %d", w.status)
	}
	select {
	case <-done: // the queue overflowed: the socket is closing
	case <-time.After(10 * time.Second):
		t.Fatal("the flood never filled the queue")
	}
	var size, frames int
	for {
		r := w.try()
		if r.err != nil {
			t.Fatalf("the connection ended after %d whole frames without a Close: %v", frames, r.err)
		}
		if r.op == ws.OpClose {
			if len(r.p) < 2 || binary.BigEndian.Uint16(r.p) != 1008 {
				t.Fatalf("close payload %q after %d frames, want status 1008", r.p, frames)
			}
			break
		}
		if r.op != ws.OpText || r.p[0] != '{' || r.p[len(r.p)-1] != '}' || (size != 0 && len(r.p) != size) {
			t.Fatalf("frame %d is not a whole message: opcode %v, %d bytes, starts %q", frames, r.op, len(r.p), r.p[:min(len(r.p), 16)])
		}
		size = len(r.p)
		frames++
	}
	t.Logf("%d whole frames of %d bytes, then the close", frames, size)
}

// shutdownSpreadLog opens three sockets on an in-memory app, shuts it down with ctx and returns
// the app's log once Shutdown has said how it spread the Close 1001.
func shutdownSpreadLog(t *testing.T, ctx context.Context, spread time.Duration) string {
	t.Helper()
	e := newRoom()
	lb := &logBuf{}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(lb, nil)), WebSocketCloseSpread: spread})

	app.Public().WebSocket("/rooms/{id}", e.join)
	srv := bitetest.New(t, app)
	for range 3 {
		memWS(t, srv, "/rooms/1")
	}
	go bites.ShutdownForTest(app, ctx)
	waitFor(t, "Shutdown to log its spread", func() bool { return strings.Contains(lb.String(), "Close 1001 spread") })
	return lb.String()
}

func TestWebSocketCloseSpreadSetsTheCeilingOfTheWindowShutdownLogs(t *testing.T) {
	out := shutdownSpreadLog(t, context.Background(), time.Millisecond)
	for _, want := range []string{"sockets=3", "window=1ms", "asked=1ms"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the log lacks %q:\n%s", want, out)
		}
	}
	out = shutdownSpreadLog(t, context.Background(), time.Hour)
	if !strings.Contains(out, "window=3ms") {
		t.Fatalf("a wider ceiling must not widen a window of 1 ms a socket:\n%s", out)
	}
}

func TestWithNoWebSocketCloseSpreadTheWindowIsOneMillisecondASocketAsBefore(t *testing.T) {
	out := shutdownSpreadLog(t, context.Background(), 0)
	if !strings.Contains(out, "window=3ms") || !strings.Contains(out, "asked=3ms") || strings.Contains(out, "cut short") {
		t.Fatalf("the default window changed:\n%s", out)
	}
}

func TestShutdownSaysWhenHalfOfItsContextCutTheGoAwayWindowShorterThanAskedFor(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Millisecond)
	defer cancel()
	out := shutdownSpreadLog(t, ctx, 0)
	for _, want := range []string{"level=WARN", "cut short by half of what is left of Shutdown's context", "asked=3ms"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the log lacks %q:\n%s", want, out)
		}
	}
}

func TestTheStartUpSettingsMarkTheWebSocketCloseSpreadDefaultOrCustom(t *testing.T) {
	for _, tc := range []struct {
		spread        time.Duration
		value, source string
	}{
		{0, "3s", "default"},
		{10 * time.Second, "10s", "custom"},
	} {
		lb := &logBuf{}
		app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(lb, nil)), WebSocketCloseSpread: tc.spread})

		app.Public().WebSocket("/rooms/{id}", newRoom().join)
		bites.StartForTest(app)
		want := `setting="websocket shutdown close spread, at most" value=` + tc.value + " source=" + tc.source
		if !strings.Contains(lb.String(), want) {
			t.Errorf("the settings lack %s:\n%s", want, lb.String())
		}
	}
}

type ruledMsg struct {
	Text string `validate:"min=1,max=5"`
}

func TestAMessageThatBreaksAValidateRuleIsMalformedAndClosesTheSocketWith1007NamingTheField(t *testing.T) {
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/say", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[ruledMsg], error) {
			return bites.Inbox[ruledMsg]{OnMessage: func(_ context.Context, m ruledMsg) error { return s.Send(wsOut{Text: m.Text}) }}, nil
		})
	})
	w := memWS(t, srv, "/say")
	w.text(`{"text":"ok"}`)
	w.expectText(`{"text":"ok"}`)
	w.text(`{"text":"far too long"}`)
	if reason := w.expectClose(1007); !strings.Contains(reason, "message.text") {
		t.Fatalf("the reason %q does not name message.text", reason)
	}
}

// ---- sockets per client address and the send budget (ADR 0037) ----

func TestAnUpgradeThatWouldPassMaxSocketsPerAddrIsA429NamingTheLimitAndAnEndedSocketFreesItsPlace(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) },
		func(o *bites.Options) { o.Limits = bites.Limits{MaxSocketsPerAddr: 2} })
	first := memWS(t, srv, "/rooms/1")
	memWS(t, srv, "/rooms/2")
	refused := handshake(t, srv.Conn("203.0.113.9:4001"), "/rooms/3")
	if refused.status != 429 || !strings.Contains(string(refused.body), "Limits.MaxSocketsPerAddr") || !strings.Contains(string(refused.body), "2 WebSockets") {
		t.Fatalf("third socket of one address: %d %s, want a 429 naming Limits.MaxSocketsPerAddr and the 2", refused.status, refused.body)
	}
	if got := refused.hdr["content-type"]; got != "application/problem+json" {
		t.Fatalf("Content-Type %q, want application/problem+json", got)
	}
	if w := handshake(t, srv.Conn("203.0.113.10:4000"), "/rooms/4"); w.status != 101 {
		t.Fatalf("another address answered %d, want 101: the cap is per address", w.status)
	}
	e.sock(t)
	e.sock(t)
	first.closeWith(1000, "")
	first.expectClose(1000)
	e.waitClosed(t)
	if w := handshake(t, srv.Conn("203.0.113.9:4002"), "/rooms/5"); w.status != 101 {
		t.Fatalf("after a socket ended the same address answered %d, want 101", w.status)
	}
}

func TestAnIPv6ClientCountsAsItsSlash64AndAnotherPrefixIsAnotherClient(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) }, func(o *bites.Options) {
		o.Limits = bites.Limits{MaxSocketsPerAddr: 1}
		o.TrustedProxies = bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}
	})
	from := func(client string) int {
		return handshake(t, srv.Conn("10.0.0.5:4000"), "/rooms/1", "X-Forwarded-For: "+client).status
	}
	if got := from("2001:db8:0:1::1"); got != 101 {
		t.Fatalf("first socket of 2001:db8:0:1::/64: %d, want 101", got)
	}
	if got := from("2001:db8:0:1:ffff::9"); got != 429 {
		t.Fatalf("another address of the same /64: %d, want 429", got)
	}
	if got := from("2001:db8:0:2::1"); got != 101 {
		t.Fatalf("an address of the next /64: %d, want 101", got)
	}
	if got := from("198.51.100.7"); got != 101 {
		t.Fatalf("an IPv4 client of the same app: %d, want 101", got)
	}
}

func TestAHandlerThatRefusesTheHandshakeDoesNotKeepItsPlaceAmongTheSocketsOfItsAddress(t *testing.T) {
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/refused", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{}, bites.Forbidden("no")
		})
		app.Public().WebSocket("/ok", func(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{}, nil
		})
	}, func(o *bites.Options) { o.Limits = bites.Limits{MaxSocketsPerAddr: 1} })
	for range 3 {
		if w := memHandshake(t, srv, "/refused"); w != 403 {
			t.Fatalf("status %d, want 403 every time: a refused handshake must not count", w)
		}
	}
	memWS(t, srv, "/ok")
}

// memHandshake is a handshake from the test's usual address, answered with its status alone.
func memHandshake(t *testing.T, srv *bitetest.Client, target string) int {
	t.Helper()
	return handshake(t, srv.Conn("203.0.113.9:4000"), target).status
}

// The sockets of these tests never read, and an in-memory connection holds 64 KiB: the flusher
// blocks inside the frame that does not fit, so that frame is in flight and the frames sent after
// it stay queued, which the budget counts and a close drops.
func TestAFrameThatWouldPassSendBudgetClosesTheSocketHoldingTheMostAndTheHonestSendersFrameGoesThrough(t *testing.T) {
	hog, honest := newRoom(), newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/hog/{id}", hog.join)
		app.Public().WebSocket("/honest/{id}", honest.join)
	}, func(o *bites.Options) { o.Limits = bites.Limits{SendBudget: 300 << 10} })
	hw := memWS(t, srv, "/hog/1")
	bw := memWS(t, srv, "/honest/1")
	h, b := hog.sock(t), honest.sock(t)
	frame := func(n int) wsOut { return wsOut{Text: strings.Repeat("x", n<<10)} }
	for range 2 {
		if err := h.Send(frame(50)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond) // the flusher writes the frame, or blocks inside it, before the next is sent
	}
	for range 4 {
		if err := h.Send(frame(50)); err != nil {
			t.Fatalf("the hog's send within the budget: %v", err)
		}
	}
	if err := b.Send(frame(60)); err != nil {
		t.Fatalf("the honest socket's frame that the budget refused must go through once the largest queue is closed: %v", err)
	}
	for range 2 {
		if op, _ := hw.next(); op != ws.OpText {
			t.Fatalf("the hog's frames written before the close: got opcode %d", op)
		}
	}
	hw.expectClose(1013)
	hw.closeWith(1013, "")
	if info := hog.waitClosed(t); info.Status != 1013 {
		t.Fatalf("the hog was closed with %+v, want 1013", info)
	}
	if op, p := bw.next(); op != ws.OpText || len(p) < 60<<10 {
		t.Fatalf("honest socket got opcode %d with %d bytes, want its 60 KiB text frame", op, len(p))
	}
	select {
	case info := <-honest.closed:
		t.Fatalf("the honest socket was closed: %+v", info)
	default:
	}
}

func TestAFrameThatWouldPassSendBudgetClosesTheSenderWhenItHoldsTheMost(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) },
		func(o *bites.Options) { o.Limits = bites.Limits{SendBudget: 100 << 10} })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	// The first frame is more than the connection holds, so it stays charged until the client reads.
	if err := s.Send(wsOut{Text: strings.Repeat("x", 80<<10)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(wsOut{Text: strings.Repeat("x", 30<<10)}); !errors.Is(err, bites.ErrSendQueueFull) {
		t.Fatalf("a second frame that passes the 100 KiB budget when it holds the most: %v, want ErrSendQueueFull", err)
	}
	for op, _ := w.next(); op != ws.OpClose; op, _ = w.next() {
	}
	w.closeWith(1013, "")
	if info := e.waitClosed(t); info.Status != 1013 {
		t.Fatalf("closed with %+v, want 1013", info)
	}
}

func TestAnInflightHogIsAbortedImmediatelyWithoutKillingHealthySenders(t *testing.T) {
	hog, honest := newRoom(), newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/hog/{id}", hog.join)
		app.Public().WebSocket("/honest/{id}", honest.join)
	}, func(o *bites.Options) { o.Limits = bites.Limits{SendBudget: 120 << 10} })
	_ = memWS(t, srv, "/hog/1")
	h := hog.sock(t)
	var bws []*wsc
	var bs []*bites.Socket[wsOut]
	for i := range 4 {
		bw := memWS(t, srv, fmt.Sprintf("/honest/%d", i))
		bws = append(bws, bw)
		bs = append(bs, honest.sock(t))
	}
	// Send one 100 KiB frame to hog: memconn holds 64 KiB, so all 100 KiB sit inflight in the
	// flusher with zero frames left in hog's queue.
	if err := h.Send(wsOut{Text: strings.Repeat("x", 100<<10)}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)

	// Each honest sender sends 25 KiB: the first evicts the inflight hog immediately (no 5 s wait
	// and no cascade killing the other healthy sockets).
	start := time.Now()
	for i, s := range bs {
		if err := s.Send(wsOut{Text: strings.Repeat("y", 25<<10)}); err != nil {
			t.Fatalf("honest sender %d failed: %v", i, err)
		}
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("honest sends waited %v for inflight hog eviction", elapsed)
	}
	for i, bw := range bws {
		if op, p := bw.next(); op != ws.OpText || len(p) < 25<<10 {
			t.Fatalf("honest %d got opcode %d len %d", i, op, len(p))
		}
	}
	if info := hog.waitClosed(t); info.Status != 1013 || info.Cause != bites.CauseQueueFull {
		t.Fatalf("hog closed with %+v, want status 1013 CauseQueueFull", info)
	}
	select {
	case info := <-honest.closed:
		t.Fatalf("an honest socket was closed: %+v", info)
	default:
	}
}

func TestBlockingOnMessageDoesNotCauseFalsePongTimeout(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	gotSecond := make(chan string, 1)
	closed := make(chan bites.CloseInfo, 1)
	var firstDone atomic.Bool
	srv, clk, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{
				OnMessage: func(_ context.Context, m wsMsg) error {
					if firstDone.CompareAndSwap(false, true) {
						close(entered)
						<-release
						return nil
					}
					gotSecond <- m.Text
					return nil
				},
				OnClose: func(info bites.CloseInfo) { closed <- info },
			}, nil
		})
	}, func(o *bites.Options) {
		o.Limits = bites.Limits{HeartbeatInterval: 2 * time.Second, MissedPongs: 1}
	})
	w := memWS(t, srv, "/rooms/1")
	w.text(`{"text":"slow"}`)
	<-entered
	// Advance clock across several heartbeat intervals while OnMessage is blocking.
	for range 5 {
		clk.Advance(2 * time.Second)
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	select {
	case info := <-closed:
		t.Fatalf("socket closed during blocking OnMessage: %+v", info)
	default:
	}
	w.text(`{"text":"after"}`)
	select {
	case text := <-gotSecond:
		if text != "after" {
			t.Fatalf("second message = %q, want after", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second message never arrived")
	}
}

func TestZeroLengthInitialFragmentArmsMessageTimeoutAndRejectsBinaryImmediately(t *testing.T) {
	t.Run("binary zero-length initial fragment closes with 1003 immediately", func(t *testing.T) {
		e := newRoom()
		srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
		w := memWS(t, srv, "/rooms/1")
		w.write(false, ws.OpBinary, nil)
		w.expectClose(1003)
		w.closeWith(1003, "")
		if info := e.waitClosed(t); info.Status != 1003 || info.Cause != bites.CauseClientFault {
			t.Fatalf("closed with %+v, want 1003 CauseClientFault", info)
		}
	})
	t.Run("text zero-length initial fragment arms MessageTimeout", func(t *testing.T) {
		e := newRoom()
		srv, clk, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) },
			func(o *bites.Options) { o.Limits = bites.Limits{MessageTimeout: 5 * time.Second} })
		w := memWS(t, srv, "/rooms/1")
		w.write(false, ws.OpText, nil)
		// Sync with a Ping so the server has processed the initial fragment and armed MessageTimeout.
		w.write(true, ws.OpPing, []byte("sync"))
		if op, _ := w.next(); op != ws.OpPong {
			t.Fatalf("opcode %d, want pong", op)
		}
		clk.Advance(6 * time.Second)
		w.expectClose(1008)
		w.closeWith(1008, "")
		if info := e.waitClosed(t); info.Status != 1008 || info.Cause != bites.CauseClientFault {
			t.Fatalf("closed with %+v, want 1008 CauseClientFault", info)
		}
	})
}

func TestSocketContextCarriesAppValuesAndBitesCauseReportsWSCloseCause(t *testing.T) {
	e := newRoom()
	srv, clk, lb := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	sctx := s.Context()

	if got, want := bites.Now(sctx), clk.Now(); !got.Equal(want) {
		t.Fatalf("bites.Now(s.Context()) = %v, want fake clock %v", got, want)
	}
	bites.Logger(sctx).Info("socket-ctx-marker")
	if !strings.Contains(lb.String(), "socket-ctx-marker") {
		t.Fatalf("bites.Logger(s.Context()) did not write to app logger: %q", lb.String())
	}
	if err := bites.Cause(sctx); err != nil {
		t.Fatalf("bites.Cause on open socket = %v, want nil", err)
	}
	type k struct{}
	derived := context.WithValue(sctx, k{}, "v")
	if err := s.Close(4001, "kicked"); err != nil {
		t.Fatal(err)
	}
	w.expectClose(4001)
	w.closeWith(4001, "")
	e.waitClosed(t)

	for name, ctx := range map[string]context.Context{"direct": sctx, "derived": derived} {
		cause := bites.Cause(ctx)
		if !errors.Is(cause, bites.ErrSocketClosed) || !strings.Contains(cause.Error(), "4001") {
			t.Fatalf("bites.Cause(%s) = %v, want ErrSocketClosed with status 4001", name, cause)
		}
	}
}

func TestTheStartUpLogListsTheSocketsPerAddressLimitAndSaysWhetherItIsTheDefault(t *testing.T) {
	route := func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", newRoom().join)
	}
	_, _, lb := startWS(t, route)
	_, _, lb2 := startWS(t, route, func(o *bites.Options) { o.Limits = bites.Limits{MaxSocketsPerAddr: 8} })
	for _, tc := range []struct{ log, want string }{
		{lb.String(), "websocket sockets per client address"},
		{lb2.String(), "websocket sockets per client address"},
	} {
		if !strings.Contains(tc.log, tc.want) {
			t.Fatalf("the start-up log has no %q line:\n%s", tc.want, tc.log)
		}
	}
	if !strings.Contains(lb.String(), "value=64") || !strings.Contains(lb2.String(), "value=8") {
		t.Fatalf("the values are not 64 and 8:\n%s\n%s", lb.String(), lb2.String())
	}
}

func TestACloseAtOfASocketThatIsClosingIsErrSocketClosedWhateverTheTime(t *testing.T) {
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	if err := s.Close(1000, ""); err != nil {
		t.Fatal(err)
	}
	w.expectClose(1000)
	for _, at := range []time.Time{clk.Now().Add(time.Hour), clk.Now().Add(-time.Hour)} {
		if err := s.CloseAt(at, bites.CloseUnauthorized, ""); !errors.Is(err, bites.ErrSocketClosed) {
			t.Fatalf("CloseAt(%v) on a closing socket returned %v, want ErrSocketClosed", at, err)
		}
	}
}

func TestACloseAtCalledAgainLeavesTheEarliestTimeToCloseTheSocket(t *testing.T) {
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	for _, c := range []struct {
		in     time.Duration
		reason string
	}{{time.Hour, "late"}, {20 * time.Second, "early"}, {time.Minute, "later again"}} {
		if err := s.CloseAt(clk.Now().Add(c.in), bites.CloseUnauthorized, c.reason); err != nil {
			t.Fatal(err)
		}
	}
	clk.Advance(21 * time.Second)
	if got := w.expectClose(4401); got != "early" {
		t.Fatalf("closed for %q, want the earliest time's reason", got)
	}
}

func TestASocketItsHandlerClosedBeforeTheUpgradeIsDroppedAfterCloseTimeoutWhenTheClientNeverAnswers(t *testing.T) {
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(ctx context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			if err := s.Close(1000, "not today"); err != nil {
				return bites.Inbox[wsMsg]{}, err
			}
			return e.join(ctx, in, s)
		})
	})
	w := memWS(t, srv, "/rooms/1")
	w.expectClose(1000)
	for range 7 { // past CloseTimeout (5s), short of the heartbeat (30s)
		clk.Advance(time.Second)
	}
	w.expectEOF()
}

func TestOnMalformedIsGivenBytesThatEndAtTheirLengthSoAnAppendWritesNowhereElse(t *testing.T) {
	spare := make(chan int, 2)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{
				OnMessage: func(context.Context, wsMsg) error { return nil },
				OnMalformed: func(_ context.Context, raw []byte, _ error) error {
					spare <- cap(raw) - len(raw)
					return nil
				},
			}, nil
		})
	})
	w := memWS(t, srv, "/rooms/1")
	w.text(`{"text":1}`)                                                    // whole in one read
	w.write(false, ws.OpText, []byte(`{"text":`+strings.Repeat(" ", 6000))) // assembled in a larger buffer
	w.write(true, ws.OpContinuation, []byte(`1}`))
	for i := range 2 {
		select {
		case n := <-spare:
			if n != 0 {
				t.Fatalf("message %d: OnMalformed was given %d bytes of capacity past its length", i+1, n)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("OnMalformed was not called for message %d", i+1)
		}
	}
}

func TestAHandshakeWithAnEmptyOriginHeaderIsA403(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := handshake(t, srv.Conn("203.0.113.9:4000"), "/rooms/1", "Origin:")
	if w.status != 403 {
		t.Fatalf("a handshake with an empty Origin was answered %d, want 403: it is not the request's own origin and not a listed one", w.status)
	}
}

type oneText struct{ Text string }

func TestAOneFieldMessageAndInputReachTheSocketWithTheirValues(t *testing.T) {
	got := make(chan string, 3)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/one/{id}", func(_ context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[oneText], error) {
			got <- strconv.FormatInt(in.ID, 10)
			return bites.Inbox[oneText]{OnMessage: func(_ context.Context, m oneText) error { got <- m.Text; return nil }}, nil
		})
		app.Public().WebSocket("/raw/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[bites.Raw[oneText]], error) {
			return bites.Inbox[bites.Raw[oneText]]{OnMessage: func(_ context.Context, m bites.Raw[oneText]) error { got <- m.Value.Text; return nil }}, nil
		})
	})
	expect := func(want string) {
		t.Helper()
		select {
		case v := <-got:
			if v != want {
				t.Fatalf("got %q, want %q", v, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%q never arrived", want)
		}
	}
	// Two sockets have no order between them, so the second sends after the first was read.
	memWS(t, srv, "/one/7").text(`{"text":"a"}`)
	expect("7")
	expect("a")
	memWS(t, srv, "/raw/8").text(`{"text":"b"}`)
	expect("b")
}

// joinOnTCP serves the route on a loopback listener and opens one socket.
func joinOnTCP(t *testing.T, o bites.Options, h func(context.Context, wsIn, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error)) *wsc {
	t.Helper()
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	app := bites.New(o)
	app.Public().WebSocket("/rooms/{id}", h)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Serve(ctx, ln) }()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); cancel(); <-done })
	w := handshake(t, c, "/rooms/1")
	if w.status != 101 {
		t.Fatalf("handshake answered %d %s", w.status, w.body)
	}
	return w
}

func TestAnErrorReturnedByOnMessageOrOnMalformedIsLoggedOnceAtErrorWithTheRouteAndTheSocketClosesWith1011(t *testing.T) {
	const line = "bites: a WebSocket handler returned an error; the socket is closed with 1011"
	fail := errors.New("the database is down")
	for name, c := range map[string]struct {
		send   string
		err    error
		status uint16
		logged int
	}{
		"a plain error of OnMessage":      {`{"text":"x"}`, fail, 1011, 1},
		"a plain error of OnMalformed":    {`not json`, fail, 1011, 1},
		"a CloseError no server may send": {`{"text":"x"}`, fmt.Errorf("%w: %w", fail, &bites.CloseError{Status: 1005}), 1011, 0}, // logged on a line of its own
		"a CloseError the handler chose":  {`{"text":"x"}`, fmt.Errorf("%w: %w", fail, &bites.CloseError{Status: 4001, Reason: "no"}), 4001, 0},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, lb := startWS(t, func(app *bites.App) {
				app.Public().WebSocket("/rooms/{id}", func(context.Context, wsIn, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
					return bites.Inbox[wsMsg]{
						OnMessage:   func(context.Context, wsMsg) error { return c.err },
						OnMalformed: func(context.Context, []byte, error) error { return c.err },
					}, nil
				})
			})
			w := memWS(t, srv, "/rooms/1")
			w.text(c.send)
			if reason := w.expectClose(c.status); strings.Contains(reason, "database") {
				t.Fatalf("the error's text was sent to the client: %q", reason)
			}
			w.closeWith(c.status, "")
			w.expectEOF()
			got := lb.String()
			if n := strings.Count(got, line); n != c.logged {
				t.Fatalf("logged %d times, want %d: %s", n, c.logged, got)
			}
			if c.logged > 0 && !(strings.Contains(got, "level=ERROR") && strings.Contains(got, "the database is down") && strings.Contains(got, "route=/rooms/{id}")) {
				t.Fatalf("the line does not give the error and the route at Error: %s", got)
			}
		})
	}
}

// An error returned once the socket is closing changed nothing, so nothing is logged for it.
func TestAnErrorReturnedByOnMessageAfterTheSocketStartedToCloseIsNotLogged(t *testing.T) {
	srv, _, lb := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{OnMessage: func(ctx context.Context, _ wsMsg) error {
				s.Close(4002, "enough")
				return s.Send(wsOut{Text: "late"})
			}}, nil
		})
	})
	w := memWS(t, srv, "/rooms/1")
	w.text(`{"text":"x"}`)
	w.expectClose(4002)
	w.closeWith(4002, "")
	w.expectEOF()
	if strings.Contains(lb.String(), "returned an error") {
		t.Fatalf("logged: %s", lb.String())
	}
}

func TestOnMessagesContextIsCancelledWhenTheClientClosesItsConnectionWhileTheHandlerRuns(t *testing.T) {
	// How the handler comes to wait on the context: asking the one it is given, or one derived from
	// the Socket's before the message came.
	for name, early := range map[string]bool{"the context it is given": false, "a context derived in the handshake's handler": true} {
		for _, transport := range []string{"tcp", "memory"} {
			t.Run(name+" over "+transport, func(t *testing.T) {
				if transport == "tcp" && runtime.GOOS != "linux" {
					t.Skip("a socket is watched while its handler runs with epoll, which is Linux's")
				}
				entered, cause, ended := make(chan struct{}, 1), make(chan error, 1), make(chan bites.CloseInfo, 1)
				lb := &logBuf{}
				join := func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
					var derived context.Context
					if early {
						var cancel context.CancelFunc
						derived, cancel = context.WithCancel(s.Context())
						context.AfterFunc(derived, cancel)
					}
					return bites.Inbox[wsMsg]{
						OnMessage: func(ctx context.Context, m wsMsg) error {
							if m.Text != "wait" {
								return ctx.Err()
							}
							if early {
								ctx = derived
							}
							entered <- struct{}{}
							select {
							case <-ctx.Done():
								cause <- bites.Cause(ctx)
								return fmt.Errorf("reading the answer: %w", ctx.Err())
							case <-time.After(5 * time.Second):
								cause <- errors.New("not cancelled in 5 s")
								return nil
							}
						},
						OnClose: func(info bites.CloseInfo) { ended <- info },
					}, nil
				}
				log := slog.New(slog.NewTextHandler(lb, nil))
				var w *wsc
				if transport == "tcp" {
					w = joinOnTCP(t, bites.Options{Logger: log}, join)
				} else {
					app := bites.New(bites.Options{Logger: log})
					app.Public().WebSocket("/rooms/{id}", join)
					w = memWS(t, bitetest.New(t, app), "/rooms/1")
				}
				w.text(`{"text":"before"}`) // a message handled before leaves nothing cancelled
				if transport == "tcp" {
					time.Sleep(300 * time.Millisecond) // the socket parks, and is watched again for the next message
				}
				w.text(`{"text":"wait"}`)
				<-entered
				w.c.Close()
				if err := <-cause; !errors.Is(err, bites.ErrClientGone) {
					t.Fatalf("the context's cause is %v, want ErrClientGone", err)
				}
				info := <-ended
				if info.Cause != bites.CauseLost || info.Status != 1006 || !errors.Is(info.Err, bites.ErrClientGone) || !errors.Is(info.Err, context.Canceled) {
					t.Fatalf("OnClose was told %+v, want a lost connection and both errors", info)
				}
				if strings.Contains(lb.String(), "returned an error") {
					t.Fatalf("a client that left is no failure of the handler's: %s", lb.String())
				}
			})
		}
	}
}

// The heartbeat goes on while OnMessage blocks, so a proxy keeps the connection and a peer that is
// gone without a word fails the write. The answers wait until the handler returns, however many they
// are, and are not taken for a flood.
func TestTheServerPingsAClientWhileOnMessageBlocksAndTheWaitingPongsDoNotCloseTheSocket(t *testing.T) {
	const intervals = 80 // more than the 32 control frames a client may send at once
	entered, release := make(chan struct{}), make(chan struct{})
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(ctx context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			inbox, err := e.join(ctx, in, s)
			echo := inbox.OnMessage
			inbox.OnMessage = func(ctx context.Context, m wsMsg) error {
				if m.Text == "block" {
					close(entered)
					<-release
				}
				return echo(ctx, m)
			}
			return inbox, err
		})
	}, func(o *bites.Options) { o.Limits = bites.Limits{HeartbeatInterval: 2 * time.Second, MissedPongs: 1} })
	w := memWS(t, srv, "/rooms/1")
	w.text(`{"text":"block"}`)
	<-entered
	for i := range intervals {
		clk.Advance(2 * time.Second)
		if op, _ := w.next(); op != ws.OpPing {
			t.Fatalf("interval %d: got opcode %d, want a ping", i, op)
		}
		w.write(true, ws.OpPong, nil)
	}
	close(release)
	w.expectText(`{"text":"block"}`)
	w.text(`{"text":"after"}`)
	w.expectText(`{"text":"after"}`)
	select {
	case info := <-e.closed:
		t.Fatalf("closed: %+v", info)
	default:
	}
}

// The guide's presence recipe: a socket that ends tells the room, though its context has ended.
func TestTheCleanupOfOnCloseFinishesOnAContextMadeWithWithoutCancel(t *testing.T) {
	type left struct{ socket, detached error }
	got := make(chan left, 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{OnClose: func(bites.CloseInfo) {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(s.Context()), 5*time.Second)
				defer cancel()
				got <- left{s.Context().Err(), ctx.Err()}
			}}, nil
		})
	})
	w := memWS(t, srv, "/rooms/1")
	w.closeWith(1000, "")
	if l := <-got; l.socket == nil || l.detached != nil {
		t.Fatalf("in OnClose the socket's context says %v and the detached one %v, want an error and nil", l.socket, l.detached)
	}
}
