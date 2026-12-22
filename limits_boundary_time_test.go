package bites_test

// The rows of the boundary table (limits_boundary_test.go) whose number is a time. Each is held on
// a bitetest.Clock: a millisecond before it nothing happens, at a millisecond past it the stated
// answer does, and at math.MaxInt64, which a user writes to say "no limit", nothing happens however
// long it is waited.

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/memconn"
)

const getT = "GET /t HTTP/1.1\r\nHost: t\r\n\r\n"

// forever is how far a clock is moved past a duration of math.MaxInt64.
const forever = 1000 * time.Hour

// clockValue is one value a duration field or option is given in a row.
type clockValue struct {
	set    time.Duration // 0 leaves the default
	stated time.Duration // what the comment says it then is
}

func clockValues(def time.Duration) []clockValue {
	return []clockValue{{0, def}, {time.Second, time.Second}, {2 * def, 2 * def}, {math.MaxInt64, math.MaxInt64}}
}

func (v clockValue) name() string {
	switch v.set {
	case 0:
		return "the default " + v.stated.String()
	case math.MaxInt64:
		return "set to math.MaxInt64"
	}
	return "set to " + v.set.String()
}

// within is called to move the clock to just before the number (false) or just past it (true); it
// reports whether there is a past: none for math.MaxInt64.
func (v clockValue) move(clk *bitetest.Clock, past bool) {
	switch {
	case v.set == math.MaxInt64:
		clk.Advance(forever)
	case past:
		clk.Advance(v.stated + time.Millisecond)
	default:
		clk.Advance(v.stated - time.Millisecond)
	}
}

func (v clockValue) pasts() []bool {
	if v.set == math.MaxInt64 {
		return []bool{false}
	}
	return []bool{false, true}
}

// waitArmed waits until the clock holds a timer for d from start, the proof that the deadline the
// row is about to pass was set. A duration of math.MaxInt64 has no instant to wait for.
func (v clockValue) waitArmed(t *testing.T, clk *bitetest.Clock, start time.Time) {
	t.Helper()
	if v.set == math.MaxInt64 {
		time.Sleep(20 * time.Millisecond)
		return
	}
	waitForTimer(t, clk, start.Add(v.stated))
}

func clockApp(t *testing.T, set func(o *bites.Options), register func(app *bites.App)) (*bitetest.Client, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	c := boundaryApp(t, func(o *bites.Options) {
		o.Clock = clk
		if set != nil {
			set(o)
		}
	}, register)
	clk.Advance(time.Second) // the server's own start is not the instant a deadline counts from
	return c, clk
}

// answerOn reads one answer of conn, or reports that the connection ended without one.
func answerOn(conn net.Conn) string {
	conn.SetReadDeadline(time.Now().Add(100 * 365 * 24 * time.Hour))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return "no answer: " + err.Error()
	}
	return strings.TrimSpace(line)
}

func wantAnswer(t *testing.T, what, got string, past bool, pastHolds string) {
	t.Helper()
	switch {
	case !past && got != "HTTP/1.1 200 OK":
		t.Errorf("%s: got %q, want HTTP/1.1 200 OK", what, got)
	case past && !strings.Contains(got, pastHolds):
		t.Errorf("%s: got %q, want %q", what, got, pastHolds)
	}
}

func timeRows() []boundaryRow {
	var rows []boundaryRow
	// An hour, so that the handler's deadline is not the timer a row about another one waits for.
	quietHandler := func(o *bites.Options) { o.Limits.HandlerTimeout = time.Hour }

	for _, v := range clockValues(10 * time.Second) {
		rows = append(rows, boundaryRow{field: "Limits.HeadTimeout", says: "time to read a head, 10 s", name: "a head half sent " + v.name(), run: func(t *testing.T) {
			for _, past := range v.pasts() {
				c, clk := clockApp(t, func(o *bites.Options) { quietHandler(o); o.Limits.HeadTimeout = v.set }, func(app *bites.App) { headRoute(app, 0) })
				conn := c.Conn("203.0.113.9:4000")
				start := clk.Now()
				io.WriteString(conn, getT[:10])
				v.waitArmed(t, clk, start)
				v.move(clk, past)
				go io.WriteString(conn, getT[10:])
				wantAnswer(t, "HeadTimeout "+v.name()+", past "+strconv.FormatBool(past), answerOn(conn), past, "no answer")
				conn.Close()
			}
		}})
	}

	for _, v := range clockValues(30 * time.Second) {
		for _, option := range []bool{false, true} {
			if option && v.set == 0 {
				continue
			}
			field := "Limits.BodyTimeout"
			says := "time to read a body per route, 30 s; over it is a 408"
			if option {
				field, says = "BodyTimeout", "BodyTimeout sets how long this route waits for its body; over it is a 408"
			}
			rows = append(rows, boundaryRow{field: field, says: says, name: "a body half sent " + v.name(), run: func(t *testing.T) {
				for _, past := range v.pasts() {
					var opts []bites.RouteOption
					c, clk := clockApp(t, func(o *bites.Options) {
						quietHandler(o)
						if option {
							opts = append(opts, bites.BodyTimeout(v.set))
						} else {
							o.Limits.BodyTimeout = v.set
						}
					}, func(app *bites.App) {
						app.Public().Post("/t", func(_ context.Context, in struct{ Body []byte }) (accepted, error) {
							return accepted{len(in.Body)}, nil
						}, opts...)
					})
					conn := c.Conn("203.0.113.9:4000")
					start := clk.Now()
					io.WriteString(conn, "POST /t HTTP/1.1\r\nHost: t\r\nContent-Length: 4\r\n\r\nab")
					v.waitArmed(t, clk, start)
					v.move(clk, past)
					go io.WriteString(conn, "cd")
					wantAnswer(t, field+" "+v.name()+", past "+strconv.FormatBool(past), answerOn(conn), past, "408")
					conn.Close()
				}
			}})
		}
	}

	for _, v := range clockValues(60 * time.Second) {
		rows = append(rows, boundaryRow{field: "Limits.IdleTimeout", says: "idle keep-alive, 60 s", name: "a connection between requests " + v.name(), run: func(t *testing.T) {
			for _, past := range v.pasts() {
				c, clk := clockApp(t, func(o *bites.Options) { quietHandler(o); o.Limits.IdleTimeout = v.set; o.NoParking = true }, func(app *bites.App) { headRoute(app, 0) })
				conn := c.Conn("203.0.113.9:4000")
				io.WriteString(conn, getT)
				wantStatus(t, "the first request", c.ReadResponse(conn, false), 200, "")
				time.Sleep(20 * time.Millisecond) // the wait for the next request is armed after the answer
				v.move(clk, past)
				go io.WriteString(conn, getT)
				wantAnswer(t, "IdleTimeout "+v.name()+", past "+strconv.FormatBool(past), answerOn(conn), past, "no answer")
				conn.Close()
			}
		}})
	}

	// The body is 1 MiB and an in-memory connection holds 64 KiB, so the write waits for the client.
	for _, v := range []clockValue{{0, 30 * time.Second}, {2 * time.Second, 2 * time.Second}, {time.Minute, time.Minute}, {math.MaxInt64, math.MaxInt64}} {
		rows = append(rows, boundaryRow{field: "Limits.WriteTimeout", says: "write, 30 s", name: "an answer the client does not read " + v.name(), run: func(t *testing.T) {
			for _, past := range v.pasts() {
				const size = 1 << 20
				c, clk := clockApp(t, func(o *bites.Options) { quietHandler(o); o.Limits.WriteTimeout = v.set }, func(app *bites.App) {
					app.Public().Get("/t", func(context.Context, struct{}) ([]byte, error) { return make([]byte, size), nil })
				})
				conn := c.Conn("203.0.113.9:4000")
				start := clk.Now()
				io.WriteString(conn, getT)
				v.waitArmed(t, clk, start)
				v.move(clk, past)
				conn.SetReadDeadline(time.Now().Add(100 * 365 * 24 * time.Hour))
				n, err := io.Copy(io.Discard, io.LimitReader(conn, size))
				switch {
				case !past && (err != nil || n != size):
					t.Errorf("WriteTimeout %s, before it: %d of %d bytes of the answer read, error %v", v.name(), n, size, err)
				case past && n >= size:
					t.Errorf("WriteTimeout %s, past it: the whole answer of %d bytes was read, want the write given up", v.name(), n)
				}
				conn.Close()
			}
		}})
	}

	rows = append(rows, handlerTimeRows()...)
	rows = append(rows, handshakeRows()...)
	rows = append(rows, durationRows()...)
	return rows
}

func handlerTimeRows() []boundaryRow {
	const (
		says       = "how long a typed route's handler may run, 30 s; the request's context is cancelled at the deadline; a route with a Body gets HandlerTimeout plus its BodyTimeout"
		optionSays = "Timeout is the deadline of one route's handler"
	)
	var rows []boundaryRow
	for _, v := range clockValues(30 * time.Second) {
		for _, kind := range []string{"no body", "a body", "the Timeout option"} {
			if kind == "the Timeout option" && v.set == 0 {
				continue
			}
			field, text := "Limits.HandlerTimeout", says
			if kind == "the Timeout option" {
				field, text = "Timeout", optionSays
			}
			rows = append(rows, boundaryRow{field: field, says: text, name: "a handler with " + kind + " " + v.name(), run: func(t *testing.T) {
				for _, past := range v.pasts() {
					entered, cancelled, release := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
					wait := func(ctx context.Context) (accepted, error) {
						entered <- struct{}{}
						select {
						case <-ctx.Done():
							close(cancelled)
							return accepted{}, ctx.Err()
						case <-release:
							return accepted{}, nil
						}
					}
					c, clk := clockApp(t, func(o *bites.Options) {
						if kind != "the Timeout option" {
							o.Limits.HandlerTimeout = v.set
						}
						if kind == "a body" {
							o.Limits.BodyTimeout = time.Second
						}
					}, func(app *bites.App) {
						switch kind {
						case "no body":
							app.Public().Get("/t", func(ctx context.Context, _ struct{}) (accepted, error) { return wait(ctx) })
						case "a body":
							app.Public().Post("/t", func(ctx context.Context, _ struct{ Body []byte }) (accepted, error) { return wait(ctx) })
						default:
							app.Public().Get("/t", func(ctx context.Context, _ struct{}) (accepted, error) { return wait(ctx) }, bites.Timeout(v.set))
						}
					})
					// The deadline of a route with a body is its handler's and its body's.
					at := v
					if kind == "a body" && v.set != math.MaxInt64 {
						at.stated += time.Second
					}
					conn := c.Conn("203.0.113.9:4000")
					if kind == "a body" {
						io.WriteString(conn, "POST /t HTTP/1.1\r\nHost: t\r\nContent-Length: 1\r\n\r\nx")
					} else {
						io.WriteString(conn, getT)
					}
					answered := make(chan string, 1)
					go func() { answered <- answerOn(conn) }()
					select {
					case <-entered:
					case got := <-answered:
						t.Fatalf("%s %s: the handler did not run: %s", field, v.name(), got)
					}
					at.move(clk, past)
					select {
					case <-cancelled:
						if !past {
							t.Errorf("%s %s: the context was cancelled a millisecond before the deadline", field, v.name())
						}
					case <-time.After(20 * time.Millisecond):
						if past {
							t.Errorf("%s %s: the context was not cancelled a millisecond past the deadline", field, v.name())
						}
						close(release)
					}
					wantAnswer(t, field+" "+v.name()+", past "+strconv.FormatBool(past), <-answered, past, "503")
					conn.Close()
				}
			}})
		}
	}
	return rows
}

func handshakeRows() []boundaryRow {
	var rows []boundaryRow
	for _, v := range clockValues(10 * time.Second) {
		rows = append(rows, boundaryRow{field: "Limits.HandshakeTimeout", says: "the time a TLS handshake may take, 10 s; over it the connection is closed", name: "a handshake started late " + v.name(), run: func(t *testing.T) {
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"t"}}
			der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
			if err != nil {
				t.Fatal(err)
			}
			for _, past := range v.pasts() {
				clk := bitetest.NewClock()
				app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.DiscardHandler), Limits: bites.Limits{HandshakeTimeout: v.set, HandlerTimeout: time.Hour}})
				headRoute(app, 0)
				ln := memconn.Listen(clk)
				ctx, stop := context.WithCancel(context.Background())
				served := make(chan error, 1)
				go func() {
					served <- app.Serve(ctx, ln, bites.TLS(&tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}))
				}()
				before := clk.Pending()
				raw, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
				if err != nil {
					t.Fatal(err)
				}
				// The deadline of the handshake sets a timer for its reads and one for its writes.
				waitFor(t, "the handshake's deadline", func() bool { return clk.Pending() >= before+2 })
				v.move(clk, past)
				raw.SetDeadline(time.Now().Add(100 * 365 * 24 * time.Hour))
				conn := tls.Client(raw, &tls.Config{InsecureSkipVerify: true})
				got := "no answer"
				if err := conn.Handshake(); err == nil {
					go io.WriteString(conn, getT)
					line, _ := bufio.NewReader(conn).ReadString('\n')
					got = strings.TrimSpace(line)
				}
				if !past && got != "HTTP/1.1 200 OK" {
					t.Errorf("HandshakeTimeout %s, before it: got %q, want HTTP/1.1 200 OK", v.name(), got)
				}
				if past && got != "no answer" {
					t.Errorf("HandshakeTimeout %s, past it: got %q, want the connection closed", v.name(), got)
				}
				raw.Close()
				ln.Close()
				stop()
				clk.Advance(time.Minute)
				<-served
			}
		}})
	}
	return rows
}

// durationRows are the numbers of Options that are times.
func durationRows() []boundaryRow {
	const graceSays = "it must be at least twice ShutdownDelay; zero is 25 s"
	var rows []boundaryRow
	refuses := func(o bites.Options) (refused bool) {
		defer func() { refused = recover() != nil }()
		o.Logger = slog.New(slog.DiscardHandler)
		bites.New(o)
		return false
	}
	const huge = time.Duration(math.MaxInt64)
	for _, v := range []struct {
		name         string
		delay, grace time.Duration
		refused      bool
	}{
		{"a delay of half the default grace", 12500 * time.Millisecond, 0, false},
		{"a delay past half the default grace", 12500*time.Millisecond + 1, 0, true},
		{"a grace of twice the delay", time.Second, 2 * time.Second, false},
		{"a grace a nanosecond short of twice the delay", time.Second, 2*time.Second - 1, true},
		{"a delay and a grace of math.MaxInt64", huge, huge, true},
		{"a delay a nanosecond past half of math.MaxInt64", huge/2 + 1, huge, true},
		{"a delay of half of math.MaxInt64", huge / 2, huge, false},
	} {
		rows = append(rows, boundaryRow{field: "Options.ShutdownGrace", says: graceSays, name: v.name, run: func(t *testing.T) {
			if got := refuses(bites.Options{ShutdownDelay: v.delay, ShutdownGrace: v.grace}); got != v.refused {
				t.Errorf("ShutdownDelay %v, ShutdownGrace %v: refused %v, want %v", v.delay, v.grace, got, v.refused)
			}
		}})
	}
	return rows
}
