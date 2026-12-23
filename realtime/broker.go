// Package realtime fans a message out to the WebSockets and Server-Sent Events readers that want
// it, on one instance or on every instance of an application (ADR 0047, ADR 0081, ADR 0084).
//
// A Topics is a family of topics named by a key (a room's id, a User's id, or a constant such as
// "lobby" for a topic the code names): Subscribe adds a bites.Socket to a key, Events answers an
// event stream fed by a key, Listen hears a key in the server's own code, and Publish reaches all
// of them. A SocketOwners closes every Socket of one owner, as when the User is signed out. Both
// carry their messages through a Broker: NewLocalBroker for one process, a module
// (modules/pg/notify, modules/natsbroker, modules/redis/broker) for several instances, bitetest.NewBroker in a test.
//
//	rooms := realtime.NewTopics[Line]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[Line]{})
//
//	// a WebSocket route: app.Public().WebSocket("/rooms/{room}", join)
//	func join(ctx context.Context, in struct {
//		Room string `path:"room"`
//	}, s *bites.Socket[Line]) (bites.SendOnly, error) {
//		return bites.SendOnly{}, rooms.Subscribe(in.Room, s) // s now receives what is published to the key
//	}
//
//	// an event-stream route: app.Public().Get("/rooms/{room}/events", watch)
//	func watch(ctx context.Context, in struct {
//		Room string `path:"room"`
//	}) (bites.Events[Line], error) {
//		return rooms.Events(in.Room)
//	}
//
//	err := rooms.Publish("42", Line{Text: "hello"}) // anywhere, reaching every instance of the Broker
package realtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/nevindra/bites"
)

// Broker carries the messages of a Topics or a SocketOwners between the instances of an
// application (ADR 0081). A Topics publishes through its Broker and delivers to its own Sockets
// and readers only what the Broker hands back, so a message reaches every instance by one path,
// the publishing instance's included. NewLocalBroker is the Broker of one process; a module is the
// Broker of several (modules/pg/notify for Postgres LISTEN/NOTIFY, modules/natsbroker for NATS,
// modules/redis/broker for Redis or Valkey publish and subscribe). A Broker is implemented by
// modules and by tests, not called by an application: the server's own
// code hears a key with Topics.Listen, which brings MaxPayload, decoding, the gap notice and the
// log with it.
//
// Every method must be safe for concurrent use. Subscribe and the function it returns must not
// block on the network, and the delivery functions may be called while the Broker holds no lock of
// its own that stop needs: a Topics calls stop from the goroutine of a closing Socket, and deliver
// may do so synchronously when a slow Socket is closed.
//
// The interface is the part every Broker has, and it does not grow: a feature only some Brokers
// have is an optional interface, which a Topics finds with a type assertion on its Broker and which
// a Broker that lacks it need not mention: BrokerReadiness and PrefixRegistry. Subscribe takes a
// Subscriber struct, and not function arguments, for the same reason: a new callback is a new
// field, which a Broker already written ignores. Every capability is stated in this doc and in
// ADR 0081, and a capability a Topics does not look for is one a Broker cannot rely on.
type Broker interface {
	// Accepts reports whether the Broker can carry this name, so a name it cannot carry (too long,
	// a character it refuses) is refused by NewTopics or NewSocketOwners, or is the error of the
	// Subscribe or Publish of the key that makes it, and not lost at the first message. A nil
	// result means any Publish to this name is routed.
	Accepts(name string) error
	// Publish sends payload to every instance subscribed to name, this one included, and returns
	// once the Broker has accepted it, or the reason it did not. It must not truncate: a payload
	// over the Broker's own limit is a *PayloadError, which a program finds with errors.As to tell
	// "publish a reference instead" from a Broker that is down. Its Limit is the most bytes the
	// payload may have for this name, with whatever else the Broker counts (the name, a
	// separator) already taken off, so a program never computes it. A Publish that fails because
	// the Broker cannot reach its server wraps ErrBrokerDown, and one made after the Broker was
	// closed wraps ErrBrokerClosed, so a program finds them with errors.Is and a handler that
	// returns them answers 503; any other failure is any other error.
	Publish(ctx context.Context, name string, payload []byte) error
	// Subscribe starts delivering to s.Deliver every payload published to name, in the order the
	// Broker received them, and returns stop, which ends it; see Subscriber for the callbacks. A
	// connection that dropped and came back is not a failure: the Broker delivers again when it
	// is back and calls s.Gap. A failure that will not mend by itself (the Broker was closed, a
	// credential was revoked) is reported once by s.Fail. Subscribe itself never returns an
	// error, and it must not block on the network. stop is safe to call more than once, and after
	// a Fail.
	Subscribe(name string, s Subscriber) (stop func())
}

// Subscriber is what Broker.Subscribe is given: the functions a Broker calls for one subscription.
// A Topics sets all three. A program that calls Subscribe itself (a Broker's own test, a module)
// may leave Gap and Fail nil, which means the Broker ignores that event for this subscription (a
// Broker may still log it). The zero value delivers nothing. None of the three may call the
// Broker's Close, which waits for them.
type Subscriber struct {
	// Deliver is called with every payload published to the name, one call at a time for one
	// subscription, in the Broker's order. Each payload is Deliver's to keep: the Broker gives
	// every call bytes of its own and never changes them afterwards. A nil Deliver is a
	// subscription that hears nothing.
	Deliver func(payload []byte)
	// Gap is called when the Broker may have lost payloads for this subscription (a connection
	// that dropped and came back), once it is delivering again and, for a connection that came back,
	// after the payloads received on the old one and before the first of the new one, so a subscriber
	// that reads its state again is not then given an older payload. It may be called from any
	// goroutine and must not block. Nil means the event is ignored.
	Gap func()
	// Fail is called at most once, from any goroutine (the one of Subscribe included, when the
	// Broker is already closed), when the Broker can no longer deliver this subscription and will
	// not by itself: Close was called, the credential was revoked, the server removed the
	// subscription for good. No Deliver of the subscription is running when it is called, and none
	// starts after: the subscription delivers nothing more, and the Broker does not resubscribe
	// it. The error says why, and wraps ErrBrokerClosed when the Broker was
	// closed. It must not block. A Topics answers it by logging the error at Error, closing the
	// Sockets of the key with bites.CloseInternalError (1011) and ending its event readers; the
	// next Socket or reader to join subscribes again. Nil means the failure is ignored and the
	// subscription is simply dead.
	Fail func(err error)
}

// BrokerReadiness is the optional capability of a Broker that knows whether it can deliver now,
// found by a type assertion on the Broker: modules/pg/notify, modules/natsbroker and modules/redis/broker have it, and a
// Broker that has no connection to keep (LocalBroker, bitetest.Broker) need not. Listening reports
// whether the connection that carries the subscriptions is live. It is how a Topics tells
// ErrBrokerDown from another failure when a Publish fails with an error that does not say; a
// Broker that has Ready (bites.Readier) and no Listening is asked Ready instead, so either one
// says it. It must be safe for concurrent use and must not block.
type BrokerReadiness interface {
	Listening() bool
}

// PrefixRegistry is the optional capability of a Broker that remembers the prefixes of the Topics
// families made on it, found by a type assertion on the Broker: LocalBroker, modules/pg/notify,
// modules/natsbroker and modules/redis/broker have it. NewTopics calls ReservePrefix once, after
// every other check of the family, and panics with what it returns. A Broker without it, as
// bitetest.Broker is, accepts any prefixes: a test that runs two instances in one process on one
// value makes the same family twice.
type PrefixRegistry interface {
	// ReservePrefix remembers prefix for as long as the Broker lives, or returns why it cannot: an
	// error that names both when prefix begins another family's prefix or is begun by one (equal
	// prefixes included), since a key of one family would then be a name of the other. Only the
	// families of this Broker value are compared: what another process or another Broker value
	// publishes cannot be seen. It must be safe for concurrent use.
	ReservePrefix(prefix string) error
}

// A Broker is also a Component when it has a lifetime of its own (ADR 0081, ADR 0079): a Broker with
// a connection to keep has Run(ctx) error, which connects and runs until ctx ends, Ready() bool,
// true while the connection is live, and Close() error, and the application gives it to
// app.Manage, which starts it before the app listens, feeds /readyz with its Ready, and stops it
// after the drain. When Run returns, for any reason, the Broker is closed: every subscription has
// had its Fail and Publish returns an error that wraps ErrBrokerClosed. A Run that starts after
// Close returns such an error and connects nothing. There is no Run to start with a go statement
// and no state callback to wire into the app's readiness:
//
//	broker := notify.New(notify.Options{URL: dsn})
//	rooms := realtime.NewTopics("room.", broker, realtime.TopicsOptions[Line]{})
//	app.Manage(broker)
//
// NewLocalBroker's is ready from the start and has nothing to run, so the same Manage line serves
// it in a test and in a program that runs as one instance.
//
// A Broker the app uses is given to Manage. Check refuses one of the SocketOwners of the sessions
// that was not, and a Topics or a SocketOwners logs one Warn at its first Socket or event reader.
// A LocalBroker is not looked at: it has nothing to run, check or close.

// ErrBrokerDown is what a Publish through a Broker wraps when the Broker cannot reach its server
// (Postgres is down, the NATS connection is being re-made, Run has not connected yet). Find it
// with errors.Is to tell "retry later" from a message that does not encode or is too large (a
// *PayloadError). A handler that returns it answers 503 problem+json whose detail is "realtime
// messaging is unavailable: try again shortly", so a handler that only has to say so returns the
// error as it is; the error's own text, which names the module and the cause, goes to the log.
// Nothing was sent. A handler that wants other words returns its own bites.ServiceUnavailable.
var ErrBrokerDown error = brokerError{msg: "the broker is down"}

// ErrBrokerClosed is what a Publish wraps after Close was called on the Broker, and the error a
// Subscriber's Fail receives when a Broker is closed under it. It is permanent for that Broker:
// make another, or stop publishing. A handler that returns it answers 503.
var ErrBrokerClosed error = brokerError{msg: "the broker is closed"}

// brokerError is the sentinel type of ErrBrokerDown and ErrBrokerClosed: an error that states its
// HTTP answer (bites.HasStatus), whose message tells a client only that realtime messaging is
// unavailable.
type brokerError struct{ msg string }

func (e brokerError) Error() string                 { return "realtime: " + e.msg }
func (e brokerError) HTTPError() *bites.StatusError { return errBrokerAnswer }

// errBrokerAnswer is the one answer both sentinels give: made once, so stating it allocates nothing.
var errBrokerAnswer = bites.ServiceUnavailable("realtime messaging is unavailable: try again shortly")

// PayloadError is the error of a Publish whose message is larger than the limit that applies to
// it: a Topics' MaxPayload, the limit of the Broker it publishes through (ADR 0081), or, where
// Publish reaches the Sockets itself (a LocalBroker, PublishLocal), Limits.SendQueue. It is
// returned as a *PayloadError, found with errors.As, so a program can tell a message that is too
// large, which it answers by publishing a reference and giving the Topics a Resolve, from a Broker
// that is down, which it retries or reports. Nothing was sent. The zero value is an error about a
// payload of 0 bytes, over a limit of 0, for no name; only a Publish makes one.
type PayloadError struct {
	// Name is the name the payload was published to: a Topics' prefix and key.
	Name string
	// Size is the payload's size in bytes, as encoded; over Limits.SendQueue it is the size of the
	// frame or event a Socket or reader would have been sent, before compression.
	Size int
	// Limit is the most bytes a message of that Size may have: Limits.SendQueue, or the most the
	// payload of this Name may have, the smaller of MaxPayload and,
	// when the Broker has a limit, what it leaves the payload for this Name (a Broker whose limit
	// counts the name and a separator has taken them off already). A payload of Limit bytes is
	// carried; one byte more is this error.
	Limit int

	sendQueue bool // the limit is Limits.SendQueue, of an app whose Sockets and readers hold the key
}

// Error names what was published to, the size, the limit it passed and what to do.
func (e *PayloadError) Error() string {
	if e.sendQueue {
		return fmt.Sprintf("realtime: %q: the message is %d bytes as a socket or an event reader is sent it, over Limits.SendQueue, the %d bytes one of them may have waiting, so none could be sent it: send less, publish a reference the client fetches, or raise Options.Limits.SendQueue", e.Name, e.Size, e.Limit)
	}
	return fmt.Sprintf("realtime: %q: the encoded message is %d bytes, over the limit of %d for this name: send less, or publish a reference and give the Topics a Resolve that reads the whole message on each instance", e.Name, e.Size, e.Limit)
}

// LocalBroker is the Broker of one process: what is published is delivered to the subscriptions
// of this process only, at once, on the publisher's goroutine. It is how a Topics or a
// SocketOwners of an application that runs as one instance is made, and the Broker of a test that
// needs no second instance (bitetest.NewBroker is the one that has a peer). A Topics or a
// SocketOwners given a LocalBroker does not encode its messages at all: Publish hands the value to
// the Sockets, the readers and the functions of the key as it was published (Resolve still runs on
// it), so MaxPayload is not checked and a message costs what a frame costs. Its Publish and
// Subscribe also carry bytes, for a program that calls them itself. The zero value is not usable:
// make one with NewLocalBroker. It is safe for concurrent use.
type LocalBroker struct {
	mu       sync.Mutex // guards what follows
	subs     map[string]map[*localSub]struct{}
	prefixes []string // of the Topics made on this Broker
}

// ComponentName is "localbroker", which makes it a Component of the app.
func (b *LocalBroker) ComponentName() string { return "localbroker" }

// localBacklog is the most payloads one subscription of a LocalBroker holds while its Deliver
// runs, a judgement and not a measurement. Past it a payload is dropped and Gap is called.
const localBacklog = 1024

// localSub is one subscription of a LocalBroker, whose Deliver runs one call at a time.
type localSub struct {
	s    Subscriber
	name string

	mu            sync.Mutex // guards what follows; never held while Deliver or Gap runs
	ring          [][]byte   // ring buffer of payloads published while Deliver ran, len <= localBacklog
	head, count   int        // index of oldest queued payload and number of queued payloads
	ahead         int        // while lost, how many queued payloads were published before the first drop
	busy, stopped bool
	lost          bool // a payload was dropped and Gap has not been called for it
}

// deliver gives p to the subscription's Deliver, or leaves it for the goroutine already running
// Deliver, which gives it next.
func (ls *localSub) deliver(p []byte) {
	ls.mu.Lock()
	switch {
	case ls.stopped:
		ls.mu.Unlock()
		return
	case ls.busy && ls.count >= localBacklog:
		first := !ls.lost
		if first {
			ls.lost, ls.ahead = true, ls.count
		}
		ls.mu.Unlock()
		if first {
			slog.Default().Warn("realtime: a subscription of a LocalBroker fell behind and lost messages: its Deliver is slower than what is published to it, so hand the work off there or publish less", "name", ls.name, "waiting", localBacklog)
		}
		return
	case ls.busy:
		ls.push(p)
		ls.mu.Unlock()
		return
	}
	ls.busy = true
	var warnDrop bool
	if ls.count > 0 { // left by a Deliver that panicked
		if ls.count >= localBacklog {
			if !ls.lost {
				ls.lost, ls.ahead = true, ls.count
				warnDrop = true
			}
		} else {
			ls.push(p)
		}
		p = nil
	}
	done := false
	defer func() {
		if !done { // Deliver or Gap panicked, which reaches this Publish; the next one goes on
			ls.mu.Lock()
			ls.busy = false
			ls.mu.Unlock()
		}
	}()
	if warnDrop {
		ls.mu.Unlock()
		slog.Default().Warn("realtime: a subscription of a LocalBroker fell behind and lost messages: its Deliver is slower than what is published to it, so hand the work off there or publish less", "name", ls.name, "waiting", localBacklog)
		ls.mu.Lock()
	}
	for {
		// The Gap goes where the loss was: after what was queued before the first drop, including
		// when a prior Deliver panicked with a Gap already due.
		if ls.lost && ls.ahead == 0 && !ls.stopped {
			ls.lost = false
			if ls.s.Gap != nil {
				ls.mu.Unlock()
				ls.s.Gap()
				ls.mu.Lock()
			}
		}
		if ls.stopped {
			break
		}
		if p == nil {
			if ls.count == 0 {
				break
			}
			p = ls.next()
		}
		cur := p
		p = nil
		ls.mu.Unlock()
		ls.s.Deliver(cur)
		ls.mu.Lock()
	}
	done = true
	clear(ls.ring)
	ls.busy, ls.ring, ls.head, ls.count = false, nil, 0, 0
	ls.mu.Unlock()
}

// push appends p to the ring buffer; the caller holds ls.mu and has checked ls.count < localBacklog.
func (ls *localSub) push(p []byte) {
	if ls.count == len(ls.ring) {
		n := min(max(len(ls.ring)*2, 8), localBacklog)
		grown := make([][]byte, n)
		first := copy(grown, ls.ring[ls.head:])
		copy(grown[first:], ls.ring[:ls.head])
		ls.ring = grown
		ls.head = 0
	}
	ls.ring[(ls.head+ls.count)%len(ls.ring)] = p
	ls.count++
}

// next takes the oldest waiting payload; the caller holds ls.mu and has seen that ls.count > 0.
func (ls *localSub) next() []byte {
	p := ls.ring[ls.head]
	ls.ring[ls.head] = nil
	ls.head = (ls.head + 1) % len(ls.ring)
	ls.count--
	if ls.count == 0 {
		ls.head = 0
	}
	if ls.ahead > 0 {
		ls.ahead--
	}
	return p
}

// NewLocalBroker returns a Broker of this process only.
func NewLocalBroker() *LocalBroker {
	return &LocalBroker{subs: map[string]map[*localSub]struct{}{}}
}

// Accepts accepts any name that is not empty.
func (b *LocalBroker) Accepts(name string) error {
	if name == "" {
		return errors.New("realtime: the name is empty")
	}
	return nil
}

// Publish delivers a copy of payload to every subscription of name in this process, one after
// another, on the calling goroutine, and returns nil, or Accepts' error for an empty name. A
// subscription's Deliver runs one call at a time: while it runs, a Publish from another goroutine,
// or from that Deliver itself, leaves the payload for it and returns, and the goroutine running
// Deliver gives it next. At most 1024 payloads wait for one subscription: a Publish past that
// still returns nil, that subscription does not get the payload, a Warn says so, and its Gap is
// called after the payloads that were already waiting, once however many were dropped until then.
// A payload still waiting when stop is called is dropped.
func (b *LocalBroker) Publish(_ context.Context, name string, payload []byte) error {
	if err := b.Accepts(name); err != nil {
		return err
	}
	b.mu.Lock()
	subs := make([]*localSub, 0, len(b.subs[name]))
	for s := range b.subs[name] {
		subs = append(subs, s)
	}
	b.mu.Unlock()
	for _, s := range subs {
		if s.s.Deliver != nil {
			s.deliver(bytes.Clone(payload))
		}
	}
	return nil
}

// Subscribe adds s to name until stop is called. A LocalBroker never fails, so Fail is never
// called, and it loses a payload only when more than 1024 wait for s, which calls Gap.
func (b *LocalBroker) Subscribe(name string, s Subscriber) (stop func()) {
	ls := &localSub{s: s, name: name}
	b.mu.Lock()
	if b.subs == nil {
		b.subs = map[string]map[*localSub]struct{}{}
	}
	set := b.subs[name]
	if set == nil {
		set = map[*localSub]struct{}{}
		b.subs[name] = set
	}
	set[ls] = struct{}{}
	b.mu.Unlock()
	return func() {
		ls.mu.Lock()
		ls.stopped = true
		clear(ls.ring)
		ls.ring, ls.head, ls.count = nil, 0, 0
		ls.mu.Unlock()
		b.mu.Lock()
		if set := b.subs[name]; set != nil {
			delete(set, ls)
			if len(set) == 0 {
				delete(b.subs, name)
			}
		}
		b.mu.Unlock()
	}
}

// ReservePrefix implements PrefixRegistry: it remembers the prefix of a Topics made on this
// Broker and refuses one that begins, or is begun by, the prefix of another.
func (b *LocalBroker) ReservePrefix(prefix string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.prefixes {
		if strings.HasPrefix(p, prefix) || strings.HasPrefix(prefix, p) {
			return fmt.Errorf("the prefix %q and the prefix %q of another Topics on this Broker begin one with the other, so a key of one family is a name of the other: give each family a prefix that no other family's prefix begins with, such as \"room.\" and \"lobby.\", or make the family once and share it", prefix, p)
		}
	}
	b.prefixes = append(b.prefixes, prefix)
	return nil
}

// Ready reports true: a LocalBroker has no connection to lose, so it is ready from the moment it
// is made. It is what lets app.Manage(broker) take a LocalBroker as it takes a Broker with a
// connection, so the program does not change when the Broker does.
func (b *LocalBroker) Ready() bool { return true }

var (
	_ Broker         = (*LocalBroker)(nil)
	_ PrefixRegistry = (*LocalBroker)(nil)
	_ bites.Readier  = (*LocalBroker)(nil)
)
