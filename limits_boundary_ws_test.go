package bites_test

// The rows of the boundary table (limits_boundary_test.go) for the WebSocket numbers.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/ws"
)

// sockets is a route whose test holds its Sockets: /ws echoes text messages, /raw sends bytes.
type sockets struct {
	echo chan *bites.Socket[wsOut]
	raw  chan *bites.Socket[[]byte]
}

func socketApp(t *testing.T, set func(o *bites.Options), opts ...bites.RouteOption) (*bitetest.Client, *bitetest.Clock, sockets) {
	t.Helper()
	s := sockets{echo: make(chan *bites.Socket[wsOut], 256), raw: make(chan *bites.Socket[[]byte], 256)}
	clk := bitetest.NewClock()
	c := boundaryApp(t, func(o *bites.Options) {
		o.Clock = clk
		if set != nil {
			set(o)
		}
	}, func(app *bites.App) {
		app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, out *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			s.echo <- out
			return bites.Inbox[wsMsg]{OnMessage: func(_ context.Context, m wsMsg) error { return out.Send(wsOut{Text: m.Text}) }}, nil
		}, opts...)
		app.Public().WebSocket("/raw", func(_ context.Context, _ struct{}, out *bites.Socket[[]byte]) (bites.Inbox[wsMsg], error) {
			s.raw <- out
			return bites.Inbox[wsMsg]{OnMessage: func(context.Context, wsMsg) error { return nil }}, nil
		}, opts...)
	})
	return c, clk, s
}

// message is a text message of exactly n bytes, n at least 11.
func message(n int) []byte { return []byte(`{"text":"` + strings.Repeat("x", n-11) + `"}`) }

// echoed waits for the echo of message(n).
func echoed(t *testing.T, what string, w *wsc, n int) {
	t.Helper()
	op, p := next(w)
	if op != ws.OpText || len(p) != len(`{"text":""}`)+n-11 {
		t.Errorf("%s: got opcode %d of %d bytes %.100q, want the echo of %d bytes", what, op, len(p), p, n)
	}
}

// next is the next frame that is not a ping of the server's.
func next(w *wsc) (ws.Opcode, []byte) {
	for {
		if op, p := w.next(); op != ws.OpPing {
			return op, p
		}
	}
}

func closedWith(t *testing.T, what string, w *wsc, code uint16) {
	t.Helper()
	op, p := next(w)
	got := 0
	if op == ws.OpClose && len(p) >= 2 {
		got = int(p[0])<<8 | int(p[1])
	}
	if got != int(code) {
		t.Errorf("%s: got opcode %d %.100q, want a Close %d", what, op, p, code)
	}
}

// synced shows the server has read every frame sent before it.
func synced(t *testing.T, w *wsc) {
	t.Helper()
	w.write(true, ws.OpPing, []byte("sync"))
	if op, p := w.next(); op != ws.OpPong {
		t.Fatalf("got opcode %d %.100q, want the pong of the sync", op, p)
	}
}

func socketRows() []boundaryRow {
	var rows []boundaryRow
	rows = append(rows, messageRows()...)
	rows = append(rows, budgetRows()...)
	rows = append(rows, addrRows()...)
	rows = append(rows, heartbeatRows()...)
	return rows
}

func messageRows() []boundaryRow {
	const (
		says       = "the most bytes of one WebSocket message, reassembled, 64 KiB; over it the socket is closed with 1009"
		optionSays = "MaxMessage sets the most bytes of one message, reassembled, this WebSocket route accepts; over it the socket is closed with 1009"
	)
	var rows []boundaryRow
	for _, v := range []struct {
		name   string
		limits int // Limits.MaxMessage
		option int // bites.MaxMessage
		at     int
		over   bool
	}{
		{"the default 65536", 0, 0, 64 << 10, true},
		{"set to 11", 11, 0, 11, true},
		{"set to 128 KiB", 128 << 10, 0, 128 << 10, true},
		{"set to the largest value of its type", math.MaxInt, 0, 64<<10 + 1, false},
		{"set to 11", 0, 11, 11, true},
		{"set to 128 KiB", 0, 128 << 10, 128 << 10, true},
	} {
		field, text := "Limits.MaxMessage", says
		if v.option != 0 {
			field, text = "MaxMessage", optionSays
		}
		ways := []string{"one frame", "three fragments"}
		// Compressed, a short message is longer on the wire than MaxMessage, and is refused today
		// though the limit is counted on the inflated message: the compressed rows start where
		// compressing shortens.
		if v.at >= 1000 {
			ways = append(ways, "compressed")
		}
		for _, how := range ways {
			rows = append(rows, boundaryRow{field: field, says: text, name: "a message in " + how + " " + v.name, run: func(t *testing.T) {
				send := func(n int) *wsc {
					var opts []bites.RouteOption
					if v.option != 0 {
						opts = append(opts, bites.MaxMessage(v.option))
					}
					c, _, _ := socketApp(t, func(o *bites.Options) {
						o.Limits.MaxMessage = v.limits
						if v.limits == math.MaxInt {
							o.Limits.ReassemblyBudget = math.MaxInt64
						}
						if how == "compressed" {
							o.WebSocketCompression = &bites.WebSocketCompression{MinSize: math.MaxInt}
						}
					}, opts...)
					var header []string
					if how == "compressed" {
						header = []string{offerDeflate}
					}
					w := memWS(t, c, "/ws", header...)
					m := message(n)
					switch how {
					case "one frame":
						w.write(true, ws.OpText, m)
					case "compressed":
						w.writeCompressed(ws.OpText, compressMessage(t, string(m)))
					default:
						third := len(m) / 3
						w.write(false, ws.OpText, m[:third])
						w.write(false, ws.OpContinuation, m[third:2*third])
						w.write(true, ws.OpContinuation, m[2*third:])
					}
					return w
				}
				what := fmt.Sprintf("%s %s, %s of %d bytes", field, v.name, how, v.at)
				echoed(t, what, send(v.at), v.at)
				if v.over {
					closedWith(t, fmt.Sprintf("%s %s, %s of %d bytes", field, v.name, how, v.at+1), send(v.at+1), 1009)
				}
			}})
		}
	}

	for _, v := range clockValues(30 * time.Second) {
		rows = append(rows, boundaryRow{field: "Limits.MessageTimeout", says: "the time a WebSocket message that did not arrive whole has to finish, 30 s; over it the socket is closed with 1008",
			name: "a message half sent " + v.name(), run: func(t *testing.T) {
				for _, past := range v.pasts() {
					c, clk, _ := socketApp(t, func(o *bites.Options) {
						o.Limits.MessageTimeout = v.set
						// Few pings while the clock is moved, and none unanswered counts against the socket.
						o.Limits.HeartbeatInterval, o.Limits.MissedPongs = 500*time.Second, math.MaxInt
					})
					// The server has run for a while: its offsets are past zero, so a sum with the
					// longest duration wraps if nothing holds it. Moved before the socket opens,
					// so no wait is in progress while the clock moves.
					clk.Advance(time.Second)
					w := memWS(t, c, "/ws")
					m := message(20)
					w.write(false, ws.OpText, m[:5])
					synced(t, w)
					passMoveAfter(t, clk)
					// The wheel of the heartbeats and the read deadline are a second apart at most.
					switch {
					case v.set == math.MaxInt64:
						// Short of the next ping: one written while the clock jumps on can outlive its
						// write deadline, which is the test's doing and not this number's.
						clk.Advance(400 * time.Second)
					case past:
						clk.Advance(v.stated + time.Second)
					default:
						clk.Advance(v.stated - time.Second)
					}
					if past {
						closedWith(t, "MessageTimeout "+v.name()+", past it", w, 1008)
						continue
					}
					w.write(true, ws.OpContinuation, m[5:])
					echoed(t, "MessageTimeout "+v.name()+", before it", w, 20)
				}
			}})
	}
	return rows
}

func budgetRows() []boundaryRow {
	var rows []boundaryRow
	// A message of 8000 bytes is held in 16 KiB, so a budget of n of those holds n sockets.
	for _, v := range []struct {
		name   string
		budget int64
		fit    int
		over   bool
	}{
		{"set to 32 KiB", 32 << 10, 2, true},
		{"set to 64 KiB", 64 << 10, 4, true},
		{"set to the largest value of its type", math.MaxInt64, 8, false},
	} {
		rows = append(rows, boundaryRow{field: "Limits.ReassemblyBudget", says: "the memory all WebSockets together may hold for messages being assembled, 64 MiB; the socket that would pass it is closed with 1013",
			name: "sockets assembling at once " + v.name, run: func(t *testing.T) {
				c, _, _ := socketApp(t, func(o *bites.Options) {
					o.Limits.ReassemblyBudget = v.budget
					o.Limits.MaxMessage = 16 << 10
				})
				chunk := message(8011)[:8000]
				hold := func() *wsc {
					w := memWS(t, c, "/ws")
					w.write(false, ws.OpText, chunk)
					return w
				}
				for i := range v.fit {
					w := hold()
					w.write(true, ws.OpPing, []byte("sync"))
					if op, p := w.next(); op != ws.OpPong {
						t.Errorf("ReassemblyBudget %d, socket %d of %d: got opcode %d %.100q, want the message held", v.budget, i+1, v.fit, op, p)
					}
				}
				if v.over {
					closedWith(t, fmt.Sprintf("ReassemblyBudget %d, socket %d", v.budget, v.fit+1), hold(), 1013)
				}
			}})
	}

	const queueSays = "the bytes one WebSocket's send queue holds, 1 MiB; the socket whose queue would pass it is closed with 1008; a frame of exactly SendQueue bytes is sent, and one byte more is refused (ADR 0037)"
	const budgetSays = "the bytes queued to be sent on all WebSockets and event readers of a topic together, 64 MiB; a frame that would pass it closes the socket holding the most with 1013"
	// payload is the payload of a frame of n bytes: its header is 2, 4 or 10 bytes.
	payload := func(n int) []byte {
		switch {
		case n-2 <= 125:
			return make([]byte, n-2)
		case n-4 <= math.MaxUint16:
			return make([]byte, n-4)
		}
		return make([]byte, n-10)
	}
	for _, v := range []struct {
		field, says, name string
		set               int64
		at                int
		over              bool
	}{
		{"Limits.SendQueue", queueSays, "the default 1048576", 0, 1 << 20, true},
		{"Limits.SendQueue", queueSays, "set to 1000", 1000, 1000, true},
		{"Limits.SendQueue", queueSays, "set to 2 MiB", 2 << 20, 2 << 20, true},
		{"Limits.SendQueue", queueSays, "set to the largest value of its type", math.MaxInt64, 1<<20 + 1, false},
		{"Limits.SendBudget", budgetSays, "set to 1000", 1000, 1000, true},
		{"Limits.SendBudget", budgetSays, "set to 128 KiB", 128 << 10, 128 << 10, true},
		{"Limits.SendBudget", budgetSays, "set to the largest value of its type", math.MaxInt64, 1<<20 + 1, false},
	} {
		budget := v.field == "Limits.SendBudget"
		rows = append(rows, boundaryRow{field: v.field, says: v.says, name: "one frame " + v.name, run: func(t *testing.T) {
			send := func(n int) (error, *wsc) {
				c, _, s := socketApp(t, func(o *bites.Options) {
					if budget {
						o.Limits.SendBudget = v.set
						o.Limits.SendQueue = math.MaxInt64
						return
					}
					o.Limits.SendQueue = v.set
					if v.set == math.MaxInt64 {
						o.Limits.SendBudget = math.MaxInt64
					}
				})
				w := memWS(t, c, "/raw")
				return (<-s.raw).Send(payload(n)), w
			}
			err, w := send(v.at)
			if err != nil {
				t.Fatalf("%s %s: Send of a frame of %d bytes: %v", v.field, v.name, v.at, err)
			}
			if op, p := w.next(); op != ws.OpBinary || len(p) != len(payload(v.at)) {
				t.Errorf("%s %s: the frame of %d bytes arrived as opcode %d of %d bytes", v.field, v.name, v.at, op, len(p))
			}
			if !v.over {
				return
			}
			err, w = send(v.at + 1)
			if err == nil {
				t.Fatalf("%s %s: Send of a frame of %d bytes: nil, want an error", v.field, v.name, v.at+1)
			}
			if budget {
				if !errors.Is(err, bites.ErrSendQueueFull) {
					t.Errorf("%s %s: %v, want ErrSendQueueFull", v.field, v.name, err)
				}
				closedWith(t, v.field+" "+v.name+", one byte past", w, 1013)
			}
		}})
	}
	return rows
}

func addrRows() []boundaryRow {
	const says = "the most WebSockets one client address may hold open at once, 64; the upgrade that would pass it is answered 429 before it"
	var rows []boundaryRow
	for _, v := range []struct {
		name string
		set  int
		open int
		over bool
	}{
		{"the default 64", 0, 64, true},
		{"set to 1", 1, 1, true},
		{"set to 128", 128, 128, true},
		{"set to the largest value of its type", math.MaxInt, 65, false},
	} {
		rows = append(rows, boundaryRow{field: "Limits.MaxSocketsPerAddr", says: says, name: "sockets of one address " + v.name, run: func(t *testing.T) {
			c, _, _ := socketApp(t, func(o *bites.Options) { o.Limits.MaxSocketsPerAddr = v.set })
			open := func(i int) (int, net.Conn) {
				conn := c.Conn("203.0.113.9:" + strconv.Itoa(4000+i))
				return handshake(t, conn, "/ws").status, conn
			}
			for i := range v.open {
				if status, _ := open(i); status != 101 {
					t.Fatalf("MaxSocketsPerAddr %d: socket %d answered %d, want 101", v.set, i+1, status)
				}
			}
			if v.over {
				if status, _ := open(v.open); status != 429 {
					t.Errorf("MaxSocketsPerAddr %d: socket %d answered %d, want 429", v.set, v.open+1, status)
				}
			}
		}})
	}
	return rows
}

func heartbeatRows() []boundaryRow {
	var rows []boundaryRow
	// quiet reports whether the server sends nothing for a while.
	quiet := func(w *bitetest.WS) bool {
		_, err := w.TryRead(20 * time.Millisecond)
		return err != nil
	}
	// The engine's timer wheel holds at most 511 s, and pings that often for a longer interval: the
	// rows stop under it, so there is none for math.MaxInt64.
	for _, v := range clockValues(30 * time.Second)[:3] {
		if v.set == time.Second {
			v = clockValue{2 * time.Second, 2 * time.Second} // the wheel ticks once a second
		}
		rows = append(rows, boundaryRow{field: "Limits.HeartbeatInterval", says: "how often the server pings a WebSocket, 30 s", name: "the first ping " + v.name(), run: func(t *testing.T) {
			c, clk, _ := socketApp(t, func(o *bites.Options) { o.Limits.HeartbeatInterval = v.set })
			w := c.Dial("/ws")
			w.NoAutoPong()
			// A socket's place on the wheel is up to a tick either side of its interval.
			clk.Advance(v.stated - time.Second - time.Millisecond)
			if !quiet(w) {
				t.Errorf("HeartbeatInterval %s: a frame a second before the interval", v.name())
			}
			clk.Advance(2*time.Second + time.Millisecond)
			if f, err := w.TryRead(0); err != nil || f.Kind != bitetest.Ping {
				t.Errorf("HeartbeatInterval %s: a second past the interval, got %v %v, want a ping", v.name(), f.Kind, err)
			}
		}})
	}

	const missedSays = "how many pings in a row may go unanswered before the socket is closed, 2"
	const interval = 2 * time.Second
	for _, v := range []struct {
		name   string
		set    int
		missed int
		over   bool
	}{
		{"the default 2", 0, 2, true},
		{"set to 1", 1, 1, true},
		{"set to 4", 4, 4, true},
		{"set to the largest value of its type", math.MaxInt, 10, false},
	} {
		rows = append(rows, boundaryRow{field: "Limits.MissedPongs", says: missedSays, name: "a client that answers no ping " + v.name, run: func(t *testing.T) {
			c, clk, _ := socketApp(t, func(o *bites.Options) {
				o.Limits.HeartbeatInterval, o.Limits.MissedPongs = interval, v.set
			})
			w := c.Dial("/ws")
			w.NoAutoPong()
			for i := range v.missed {
				clk.Advance(interval)
				if f, err := w.TryRead(0); err != nil || f.Kind != bitetest.Ping {
					t.Fatalf("MissedPongs %d: after %d unanswered pings, got %v %v, want ping %d", v.set, i, f.Kind, err, i+1)
				}
			}
			clk.Advance(interval)
			f, err := w.TryRead(0)
			switch {
			case err != nil:
				t.Fatalf("MissedPongs %d: after %d unanswered pings: %v", v.set, v.missed, err)
			case v.over && (f.Kind != bitetest.Close || f.Code != 1008):
				t.Errorf("MissedPongs %d: after %d unanswered pings got %v %d, want a Close 1008", v.set, v.missed, f.Kind, f.Code)
			case !v.over && f.Kind != bitetest.Ping:
				t.Errorf("MissedPongs %d: after %d unanswered pings got %v %d, want another ping", v.set, v.missed, f.Kind, f.Code)
			}
		}})
	}
	return rows
}
