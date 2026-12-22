package stdhttp_test

// The upgrade path of Handler: the connection of the net/http client is joined to the app's only
// after the app answered 101 to a WebSocket handshake. Whatever else a client sends with an
// Upgrade header is an ordinary request, and what it sends behind it is net/http's to read, so it
// passes the outer mux and its middleware as every request does.

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/servehook"
	"github.com/nevindra/bites/stdhttp"
)

type wsMsg struct{ Text string }

// frontedApp is an app whose /private the net/http front refuses: whatever reaches it came past
// the front. paths returns what the front was asked for, in order.
func frontedApp(t *testing.T) (addr string, paths func() []string, private func() int) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	reached := 0
	app := quietApp()
	pub := app.Public()
	pub.Get("/open", func(context.Context, struct{}) (string, error) { return "open", nil })
	pub.Post("/open", func(_ context.Context, in struct{ Body []byte }) (int, error) { return len(in.Body), nil })
	pub.Get("/private", func(context.Context, struct{}) (string, error) {
		mu.Lock()
		reached++
		mu.Unlock()
		return "private", nil
	})
	pub.WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[wsMsg]) (bites.Inbox[wsMsg], error) {
		return bites.Inbox[wsMsg]{OnMessage: func(_ context.Context, m wsMsg) error { return s.Send(wsMsg{"echo " + m.Text}) }}, nil
	})
	h := stdhttp.Handler(app)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("X-Front", "yes")
		if r.URL.Path == "/private" {
			http.Error(w, "refused by the front", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { srv.Close(); servehook.Close(app) })
	return srv.Listener.Addr().String(),
		func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(seen) },
		func() int { mu.Lock(); defer mu.Unlock(); return reached }
}

func dialRaw(t *testing.T, addr string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	return c, bufio.NewReader(c)
}

const wsKeyLines = "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n"

func TestARequestWithAnUpgradeHeaderThatOpensNoWebSocketLeavesTheNextRequestToTheFront(t *testing.T) {
	const next = "GET /private HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"
	length := "Content-Length: " + strconv.Itoa(len(next)) + "\r\n"
	chunked := strconv.FormatInt(int64(len(next)), 16) + "\r\n" + next + "\r\n0\r\n\r\n"
	for _, tc := range []struct {
		name, first string
		status      int
	}{
		{"an unknown protocol", "GET /open HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: anything\r\n\r\n", 200},
		{"h2c", "GET /open HTTP/1.1\r\nHost: x\r\nConnection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAMAAABkAAQAAP__\r\n\r\n", 200},
		{"h2c with a body", "POST /open HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: h2c\r\nContent-Type: application/octet-stream\r\n" + length + "\r\n" + next, 200},
		{"websocket on a POST with a body", "POST /open HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" + wsKeyLines + "Content-Type: application/octet-stream\r\n" + length + "\r\n" + next, 200},
		{"websocket on a POST with a chunked body", "POST /open HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" + wsKeyLines + "Content-Type: application/octet-stream\r\nTransfer-Encoding: chunked\r\n\r\n" + chunked, 200},
		{"a handshake at a route that is not a WebSocket", "GET /open HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" + wsKeyLines + "\r\n", 200},
		{"a handshake at no route", "GET /none HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" + wsKeyLines + "\r\n", 404},
		{"a handshake with no key", "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n\r\n", 400},
		{"a handshake of another version", "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 8\r\n\r\n", 426},
		{"a handshake with a body", "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" + wsKeyLines + length + "\r\n" + next, 400},
		{"a handshake with a chunked body", "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" + wsKeyLines + "Transfer-Encoding: chunked\r\n\r\n" + chunked, 400},
		{"a handshake of another origin", "GET /ws HTTP/1.1\r\nHost: x\r\nOrigin: https://evil.example\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" + wsKeyLines + "\r\n", 403},
		{"Upgrade with no Connection that names it", "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: keep-alive\r\nUpgrade: websocket\r\n" + wsKeyLines + "\r\n", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, paths, private := frontedApp(t)
			c, br := dialRaw(t, addr)
			io.WriteString(c, tc.first+next)
			res, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			if res.StatusCode != tc.status || res.Header.Get("X-Front") != "yes" {
				t.Fatalf("the first answer: %d %v %q, want %d with what the front added", res.StatusCode, res.Header, body, tc.status)
			}
			if tc.status >= 400 && res.Header.Get("Content-Type") != "application/problem+json" {
				t.Fatalf("a refused handshake is the app's own answer: %v %q", res.Header, body)
			}
			res, err = http.ReadResponse(br, nil)
			if err != nil {
				// A handshake with a body is refused before the body is read, which may close the connection:
				// the second request is then answered by nobody.
				if strings.Contains(tc.name, "handshake with a") && private() == 0 {
					return
				}
				t.Fatalf("the second request had no answer: %v", err)
			}
			body, _ = io.ReadAll(res.Body)
			if res.StatusCode != 403 || !strings.Contains(string(body), "refused by the front") {
				t.Fatalf("the second request was answered %d %q, not by the front", res.StatusCode, body)
			}
			if got := paths(); private() != 0 || len(got) != 2 || got[1] != "GET /private" {
				t.Fatalf("the front saw %q and the app served /private %d times", got, private())
			}
			if rest, _ := io.ReadAll(br); len(rest) != 0 {
				t.Fatalf("bytes after the last answer: %q", rest)
			}
		})
	}
}

func TestAWebSocketHandshakeInAConnectionListIsAcceptedAndFramesSentBehindItReachTheSocket(t *testing.T) {
	addr, _, _ := frontedApp(t)
	c, br := dialRaw(t, addr)
	early := append([]byte("GET /ws HTTP/1.1\r\nHost: x\r\nConnection: keep-alive, Upgrade\r\nUpgrade: WebSocket\r\n"+wsKeyLines+"\r\n"), maskedText(`{"text":"one"}`)...)
	c.Write(append(early, maskedText(`{"text":"two"}`)...))
	res, err := http.ReadResponse(br, nil)
	if err != nil || res.StatusCode != 101 || res.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" ||
		!strings.EqualFold(res.Header.Get("Upgrade"), "websocket") || !strings.EqualFold(res.Header.Get("Connection"), "upgrade") {
		t.Fatalf("handshake: %v %+v", err, res)
	}
	for _, want := range []string{`{"text":"echo one"}`, `{"text":"echo two"}`} {
		if op, p := readFrame(t, br); op != 1 || string(p) != want {
			t.Fatalf("frame %d %q, want %q", op, p, want)
		}
	}
	c.Write(maskedText(`{"text":"three"}`))
	if op, p := readFrame(t, br); op != 1 || string(p) != `{"text":"echo three"}` {
		t.Fatalf("frame %d %q", op, p)
	}
}

func TestASocketThatSpeaksFirstAndClosesReachesTheClientAndEndsItsConnection(t *testing.T) {
	app := quietApp()
	app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[wsMsg]) (bites.Inbox[wsMsg], error) {
		for range 20 {
			if err := s.Send(wsMsg{strings.Repeat("a", 60)}); err != nil {
				return bites.Inbox[wsMsg]{}, err
			}
		}
		s.Close(4000, "done")
		return bites.Inbox[wsMsg]{}, nil
	})
	srv := httptest.NewServer(stdhttp.Handler(app))
	t.Cleanup(func() { srv.Close(); servehook.Close(app) })
	c, br := dialRaw(t, srv.Listener.Addr().String())
	io.WriteString(c, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+wsKeyLines+"\r\n")
	if res, err := http.ReadResponse(br, nil); err != nil || res.StatusCode != 101 {
		t.Fatalf("handshake: %v %+v", err, res)
	}
	for i := range 20 {
		if op, p := readFrame(t, br); op != 1 || len(p) != 71 {
			t.Fatalf("frame %d: %d %q", i, op, p)
		}
	}
	op, p := readFrame(t, br)
	if op != 8 || string(p[2:]) != "done" {
		t.Fatalf("close frame %d %q", op, p)
	}
	c.Write([]byte{0x88, 0x82, 0, 0, 0, 0, p[0], p[1]})
	if rest, err := io.ReadAll(br); err != nil || len(rest) != 0 {
		t.Fatalf("the connection ends after the close handshake: %q %v", rest, err)
	}
}

func TestASocketWhoseClientLeavesOrHalfClosesIsClosedInTheApp(t *testing.T) {
	for _, tc := range []struct {
		name  string
		leave func(*net.TCPConn)
	}{
		{"the client leaves", func(c *net.TCPConn) { c.Close() }},
		{"the client resets", func(c *net.TCPConn) { c.SetLinger(0); c.Close() }},
		{"the client closes its writing half", func(c *net.TCPConn) { c.CloseWrite() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := make(chan bites.CloseInfo, 1)
			app := quietApp()
			app.Public().WebSocket("/ws", func(context.Context, struct{}, *bites.Socket[wsMsg]) (bites.Inbox[wsMsg], error) {
				return bites.Inbox[wsMsg]{OnClose: func(i bites.CloseInfo) { closed <- i }}, nil
			})
			h := stdhttp.Handler(app)
			served := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { defer close(served); h.ServeHTTP(w, r) }))
			t.Cleanup(func() { srv.Close(); servehook.Close(app) })
			c, br := dialRaw(t, srv.Listener.Addr().String())
			io.WriteString(c, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+wsKeyLines+"\r\n")
			if res, err := http.ReadResponse(br, nil); err != nil || res.StatusCode != 101 {
				t.Fatalf("handshake: %v %+v", err, res)
			}
			tc.leave(c.(*net.TCPConn))
			for _, ch := range []func() bool{
				func() bool {
					select {
					case <-closed:
						return true
					case <-time.After(5 * time.Second):
						return false
					}
				},
				func() bool {
					select {
					case <-served:
						return true
					case <-time.After(5 * time.Second):
						return false
					}
				},
			} {
				if !ch() {
					t.Fatal("the socket or the request behind it is still open")
				}
			}
		})
	}
}

func TestASocketOutlivesTheContextAFrontGaveItsHandshake(t *testing.T) {
	app := quietApp()
	app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[wsMsg]) (bites.Inbox[wsMsg], error) {
		return bites.Inbox[wsMsg]{OnMessage: func(_ context.Context, m wsMsg) error { return s.Send(m) }}, nil
	})
	h := stdhttp.Handler(app)
	cancelled := make(chan func(), 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		cancelled <- cancel
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(func() { srv.Close(); servehook.Close(app) })
	c, br := dialRaw(t, srv.Listener.Addr().String())
	io.WriteString(c, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+wsKeyLines+"\r\n")
	if res, err := http.ReadResponse(br, nil); err != nil || res.StatusCode != 101 {
		t.Fatalf("handshake: %v %+v", err, res)
	}
	(<-cancelled)()
	c.Write(maskedText(`{"text":"still"}`))
	if op, p := readFrame(t, br); op != 1 || string(p) != `{"text":"still"}` {
		t.Fatalf("frame %d %q", op, p)
	}
}

func TestAWebSocketHandlerNeverRunsForAResponseWriterThatCannotHijack(t *testing.T) {
	ran := false
	app := quietApp()
	app.Public().WebSocket("/ws", func(context.Context, struct{}, *bites.Socket[wsMsg]) (bites.Inbox[wsMsg], error) {
		ran = true
		return bites.Inbox[wsMsg]{}, nil
	})
	h := stdhttp.Handler(app)
	t.Cleanup(func() { servehook.Close(app) })
	req := httptest.NewRequest("GET", "/ws", nil)
	for k, v := range map[string]string{"Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Version": "13"} {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 501 || ran {
		t.Fatalf("%d %q, the handler ran: %v", rec.Code, rec.Body.String(), ran)
	}
}
