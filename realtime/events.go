package realtime

import (
	"context"
	"strconv"
	"time"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/engine"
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
// app's Limits.SendQueue (the bound of a Socket's queue), the batch being written included, has
// fallen behind: it is sent the GapNotice of key when the family has one, then a comment that says
// why, its stream ends, and a Warn is logged, so a client never loses messages in silence and its
// EventSource reconnects. What waits on a reader counts against Limits.SendBudget as a Socket's
// queue does, and the reader holding the most ends the same way when the budget refuses a frame.
// The connection of a reader that does not read its end within five seconds is dropped. A
// comment goes out every Limits.HeartbeatInterval (the interval a Socket is pinged at), so a proxy
// does not close an idle stream. A broker that ends the key's subscription for good ends the
// stream too, after what was queued, with a comment. The stream's function returns the context's
// error when its context ends, as when Shutdown cancels it. A message published before the stream
// opened is not sent; the head of the answer goes out with the comment "open", so a client that
// has read the head (bitetest's Client.Events returns then) gets every message published after.
//
// The caller is checked once, before the stream opens, and nothing of the framework's ends the
// stream after that: a SocketOwners and session.Sessions.RevokeOwner close Sockets, not event
// streams. For a key only one User may read, wrap the Run of the Events returned here with a context
// the application cancels at sign-out and when the credential expires.
//
// It returns an error, and no stream, for an empty key, for one the broker does not carry, and on
// a Topics NewTopics did not make: the handler returns it as its answer. TopicsOptions.MaxKeys
// bounds the keys readers hold too, and is checked when the stream starts and not here: a reader of
// a key past it is answered 503, an error wrapping ErrTooManyKeys in the log.
func (ts *Topics[Out]) Events(key string) (bites.Events[Out], error) {
	if err := ts.check(key); err != nil {
		return bites.Events[Out]{}, err
	}
	return bites.Events[Out]{Run: func(ctx context.Context, e bites.EventSender[Out]) error {
		return ts.feed(ctx, key, e)
	}}, nil
}

// feed is the stream of one reader of key: it joins the key, opens the stream, and writes what is
// queued until the client leaves, Shutdown cancels ctx, or the reader's queue ends. The queue is
// the engine's (engine.EventQueue): bounded by the app's Limits.SendQueue and charged to its
// SendBudget, as a Socket's is.
func (ts *Topics[Out]) feed(ctx context.Context, key string, e bites.EventSender[Out]) error {
	ev := realtimehook.EventsOf(e)
	if ev == nil {
		return bites.ErrStreamClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ts.looked(ctx)
	q := engine.NewEventQueue(ev.W, ev.Queue)
	if q == nil {
		return bites.ErrStreamClosed
	}
	defer q.Close()
	var t *topic[Out]
	if err := ts.hold(key, func(tp *topic[Out]) { t = tp; tp.addReader(q, ev) }); err != nil {
		return err
	}
	defer t.removeReader(q)
	defer ts.warnEnded(t, q, ev.Queue)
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
			return ctx.Err()
		case <-tick:
			if err := ev.Comment("keep-alive"); err != nil {
				return err
			}
			timer = clk.AfterFunc(every, fire)
		case <-q.Wake():
			batch, end := q.Take()
			if len(batch) > 0 {
				if err := ev.WriteFrames(batch); err != nil {
					return err
				}
				q.Done(batch)
			}
			switch end {
			case engine.QueueBehind:
				return ts.closeBehind(t, ev, "closed: this reader fell more than "+strconv.FormatInt(ev.Queue, 10)+" bytes behind; messages were dropped; reconnect")
			case engine.QueueOverBudget:
				return ts.closeBehind(t, ev, "closed: the app's send budget was full and this reader held the most; messages were dropped; reconnect")
			case engine.QueueFailed:
				return ev.Comment("closed: the broker ended this topic's subscription; reconnect")
			}
		}
	}
}

// warnEnded logs, once for a stream, that its reader was closed for what it did not read.
func (ts *Topics[Out]) warnEnded(t *topic[Out], q *engine.EventQueue, limit int64) {
	switch q.Ended() {
	case engine.QueueBehind:
		ts.o.Log.Warn("realtime: an event reader fell behind its topic by more than Limits.SendQueue and was closed; its client reconnects", "topic", t.name, "queue", limit)
	case engine.QueueOverBudget:
		ts.o.Log.Warn("realtime: an event reader was closed because Limits.SendBudget, the app's send budget, was full and it held the most; its client reconnects", "topic", t.name)
	}
}

// closeBehind ends the stream of a reader whose queue dropped messages: the GapNotice when the
// family has one, and the comment that says why.
func (ts *Topics[Out]) closeBehind(t *topic[Out], ev *realtimehook.Events, why string) error {
	if ts.o.GapNotice != nil {
		if v, ok := t.notice(); ok {
			f, err := ev.Frame(noescapeP(unsafe.Pointer(&v)))
			if err != nil {
				ts.o.Log.Warn("realtime: the gap notice could not be encoded for an event reader that fell behind, which gets the comment only", "topic", t.name, "err", err)
			} else if err := ev.WriteFrames([][]byte{f}); err != nil {
				return err
			}
		}
	}
	return ev.Comment(why)
}
