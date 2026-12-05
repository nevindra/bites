package realtime

import (
	"context"
	"strconv"
	"sync"
	"time"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/realtimehook"
)

// Events returns the Server-Sent Events answer of key: an Events[Out] whose stream gets, as one
// event each, the messages of key a Socket of it would get, until the client leaves or Shutdown
// ends it (ADR 0030). A handler returns it as it is:
//
//	func (c *Chat) Watch(ctx context.Context, in struct {
//		Room string `path:"room"`
//	}) (bites.Events[Line], error) {
//		return c.rooms.Events(in.Room)
//	}
//
// The stream is held to what a Socket is held to (ADR 0037, ADR 0038). It joins the key when it
// opens and sends the comment "open" at once, so the client's EventSource fires its open event and
// every message published after that reaches it. Each message is encoded once for every reader of
// the key on this instance, with the app's naming, and queued; a reader whose queue would pass the
// app's Limits.SendQueue (the bound of a Socket's queue) has fallen behind: it is sent the
// GapNotice of key when the family has one, then a comment that says why, its stream ends, and a
// Warn is logged, so a client never loses messages in silence and its EventSource reconnects. A
// comment goes out every Limits.HeartbeatInterval (the interval a Socket is pinged at), so a proxy
// does not close an idle stream. A broker that ends the key's subscription for good ends the
// stream too, with a comment. A message published before the stream opened is not sent; the head
// of the answer goes out with the comment "open", so a client that has read the head (bitetest's
// Client.Events returns then) gets every message published after.
//
// It returns an error, and no stream, for an empty key, for one the broker does not carry, and on
// a Topics NewTopics did not make: the handler returns it as its answer.
func (ts *Topics[Out]) Events(key string) (bites.Events[Out], error) {
	if err := ts.check(key); err != nil {
		return bites.Events[Out]{}, err
	}
	return bites.Events[Out]{Run: func(ctx context.Context, e bites.EventSender[Out]) error {
		return ts.feed(ctx, key, e)
	}}, nil
}

// The ways a reader ends other than its client leaving.
const (
	readerOpen   uint8 = iota
	readerBehind       // its queue would have passed Limits.SendQueue
	readerFailed       // the broker ended the key's subscription for good
)

// reader is one event stream of a key: the frames a publish queued for it, bounded in bytes by the
// app's Limits.SendQueue, and the signal that wakes its stream.
type reader struct {
	ev    *realtimehook.Events
	mu    sync.Mutex
	q     [][]byte
	spare [][]byte // the queue the stream last wrote, given back so a push reuses it
	bytes int64
	state uint8
	wake  chan struct{} // capacity 1: a publish never blocks on it
}

// push queues f, or marks the reader behind when f would pass its bound, and wakes it. It never
// blocks.
func (r *reader) push(f []byte) {
	r.mu.Lock()
	switch {
	case r.state != readerOpen:
	case r.bytes+int64(len(f)) > r.ev.Queue:
		r.state, r.q, r.bytes = readerBehind, nil, 0
	default:
		r.q = append(r.q, f)
		r.bytes += int64(len(f))
	}
	r.mu.Unlock()
	r.signal()
}

// end marks the reader ended for why, when it is still open, and wakes it.
func (r *reader) end(why uint8) {
	r.mu.Lock()
	if r.state == readerOpen {
		r.state, r.q, r.bytes = why, nil, 0
	}
	r.mu.Unlock()
	r.signal()
}

func (r *reader) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// take returns what is queued and the reader's state, and starts the next queue in the spare one,
// so a reader that keeps up queues into two slices it reuses and allocates nothing a message.
func (r *reader) take() ([][]byte, uint8) {
	r.mu.Lock()
	defer r.mu.Unlock()
	q, st := r.q, r.state
	r.q, r.spare, r.bytes = r.spare, nil, 0
	return q, st
}

// giveBack keeps q, written, as the spare queue, its frames dropped for the collector.
func (r *reader) giveBack(q [][]byte) {
	clear(q)
	r.mu.Lock()
	if r.spare == nil && r.state == readerOpen {
		r.spare = q[:0]
	}
	r.mu.Unlock()
}

// feed is the stream of one reader of key: it joins the key, opens the stream, and writes what is
// queued until the client leaves, Shutdown cancels ctx, or the reader ends.
func (ts *Topics[Out]) feed(ctx context.Context, key string, e bites.EventSender[Out]) error {
	ev := realtimehook.EventsOf(e)
	if ev == nil {
		return bites.ErrStreamClosed
	}
	r := &reader{ev: ev, wake: make(chan struct{}, 1)}
	var t *topic[Out]
	if err := ts.hold(key, func(tp *topic[Out]) { t = tp; tp.addReader(r) }); err != nil {
		return err
	}
	defer t.removeReader(r)
	if err := ev.Comment("open"); err != nil {
		return err
	}
	every, clk := ev.KeepAlive, ev.Clock
	if every <= 0 {
		every = 30 * time.Second
	}
	if clk == nil {
		clk = clock.Real()
	}
	// The keep-alive is timed on the app's clock, so a test moves it; the timer fires into a
	// channel the loop below reads, and is armed again after each comment.
	tick := make(chan struct{}, 1)
	fire := func() {
		select {
		case tick <- struct{}{}:
		default:
		}
	}
	timer := clk.AfterFunc(every, fire)
	defer func() { timer.Stop() }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick:
			if err := ev.Comment("keep-alive"); err != nil {
				return err
			}
			timer = clk.AfterFunc(every, fire)
		case <-r.wake:
			q, st := r.take()
			if len(q) > 0 {
				if err := ev.WriteFrames(q); err != nil {
					return err
				}
				r.giveBack(q)
			}
			switch st {
			case readerBehind:
				return ts.closeBehind(t, ev)
			case readerFailed:
				return ev.Comment("closed: the broker ended this topic's subscription; reconnect")
			}
		}
	}
}

// closeBehind ends the stream of a reader that fell behind: the GapNotice when the family has one,
// a comment that says why, and a Warn.
func (ts *Topics[Out]) closeBehind(t *topic[Out], ev *realtimehook.Events) error {
	ts.o.Log.Warn("realtime: an event reader fell behind its topic by more than Limits.SendQueue and was closed; its client reconnects", "topic", t.name, "queue", ev.Queue)
	if ts.o.GapNotice != nil {
		if v, ok := t.notice(); ok {
			if f, err := ev.Frame(noescapeP(unsafe.Pointer(&v))); err == nil {
				if err := ev.WriteFrames([][]byte{f}); err != nil {
					return err
				}
			}
		}
	}
	return ev.Comment("closed: this reader fell more than " + strconv.FormatInt(ev.Queue, 10) + " bytes behind; messages were dropped; reconnect")
}
