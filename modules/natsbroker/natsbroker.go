// Package natsbroker is a realtime.Broker over core NATS publish and subscribe: a realtime.Topics
// made with realtime.NewTopics and this Broker reaches the WebSockets and event streams of every
// instance of an application that shares a NATS server or cluster (ADR 0094).
//
// Delivery is at most once. A message is delivered to each instance that is subscribed and
// connected when the server routes it, once, and to no one else: core NATS keeps nothing for an
// instance that is down, and drops what an instance too slow to read it would otherwise have to
// buffer. The Broker says so when it knows: a connection that dropped and came back, and a
// subscription NATS dropped messages for, each call the gap of the subscriptions they touch (a
// Topics family's GapNotice), so the application tells its clients to read their state again. A Publish made
// while the connection is down returns ErrNotConnected and sends nothing; it is never queued to
// be sent later and out of order. JetStream is not used: the Broker contract has no
// acknowledgement or replay, and durability is what an application's history route is for.
//
// A Topic's name becomes the NATS subject Prefix + "." + name, unchanged, so "room.7" under the
// default prefix is the subject "bites.room.7" and nats sub "bites.>" shows an application's
// traffic. Each instance holds one subscription to "bites.>" and keeps the names with a Topic
// listening, as pg/notify holds one LISTEN, so a Topic that starts listening hears the next message
// with no round trip to wait for; the price is that an instance is sent the messages of the
// names it has no Socket for, and drops them. A name NATS would read differently, one with a wildcard ("*" or ">"), a space or an
// empty part ("a..b"), is refused by Accepts and not escaped, so a key from data cannot reach
// another name's messages and the subject an operator sees is the name the code wrote.
//
// It depends on github.com/nats-io/nats.go. A Broker is a Component (ADR 0079, ADR 0094): give it
// to app.Manage and the app starts Run before it listens, feeds /readyz with Ready (false while the
// connection to the server is down), and calls Close after the drain. There is no go statement to
// write and no readiness callback to wire:
//
//	broker := natsbroker.New(natsbroker.Options{URL: cfg.NatsURL})
//	rooms := realtime.NewTopics("room.", broker, realtime.TopicsOptions[Line]{})
//	app.Manage(broker)
package natsbroker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats.go"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/realtime"
)

// maxName is the longest Topic name carried.
const maxName = 255

// maxPrefix is the longest Options.Prefix.
const maxPrefix = 64

// defaultPrefix is the subject prefix when Options.Prefix is empty.
const defaultPrefix = "bites"

// pendingMsgs and pendingBytes bound what NATS holds for one subject while its deliveries run
// behind: past either, NATS drops the messages that arrive and the Broker tells the subscriptions
// of that subject their gap. They are the nats.go defaults, written down so a library change does
// not change the memory an instance may hold for a subject.
const (
	pendingMsgs  = 65536
	pendingBytes = 64 << 20
)

// ErrClosed is returned by Publish after Close, or after Run ended, and is what the Fail of a
// subscription receives when the Broker ends under it (wrapped with the last error of the NATS
// client when the client closed the connection for good). It wraps realtime.ErrBrokerClosed, so
// errors.Is finds either.
var ErrClosed = fmt.Errorf("natsbroker: the Broker is closed: %w", realtime.ErrBrokerClosed)

// ErrNotConnected is returned by Publish while there is no live connection to a NATS server:
// before Run has connected, while it reconnects, or after the library gave up. Nothing is sent
// and nothing is kept to send later. It is wrapped with the connection's state, so a program
// finds it with errors.Is. It wraps realtime.ErrBrokerDown, so errors.Is finds either, and a handler
// that returns it answers 503.
var ErrNotConnected = fmt.Errorf("natsbroker: not connected to a NATS server: %w", realtime.ErrBrokerDown)

// Options are the settings of New.
type Options struct {
	// URL is the NATS server, such as nats://127.0.0.1:4222, or several of a cluster separated
	// by commas. The scheme is required: nats, tls, ws or wss. User and password or a token in
	// the URL are read by the client, so it is a bites.Secret, which never prints in a log: read
	// it with config.Load into a bites.Secret field, or wrap a string with bites.NewSecret.
	// Required.
	URL bites.Secret
	// Prefix is put before every Topic name to make the NATS subject: Prefix + "." + name.
	// Instances that share Topics use the same one, and applications that share a NATS server use
	// different ones, so a subject permission such as "bites.>" fits one application. Empty means
	// "bites". It is at most 64 bytes, made of parts separated by dots, with no wildcard, space,
	// empty part or leading "$" (reserved by NATS).
	Prefix string
	// ConnectOptions are nats.go options applied to the connection before the Broker's own, for
	// what the Broker does not decide: TLS (nats.RootCAs, nats.ClientCert), credentials
	// (nats.UserCredentials, nats.Nkey, nats.UserInfo, nats.Token) and nats.Name. The Broker sets
	// reconnection (forever, with MinBackoff and MaxBackoff), publish buffering (off), echo (on),
	// ping interval, the write timeout (PublishTimeout, and a reconnect after a failed write) and
	// every handler after yours, so an option of yours for those is replaced.
	ConnectOptions []nats.Option
	// Log receives each lost connection and each retry. Nil means slog.Default().
	Log *slog.Logger
	// MinBackoff and MaxBackoff bound the pause before a reconnect: it starts at MinBackoff,
	// doubles with each attempt up to MaxBackoff, and has 20% of jitter so instances that
	// lost the server together do not return together. It starts over at MinBackoff only once a
	// connection has held for MaxBackoff, so one that drops as soon as it is made is not retried
	// ten times a second. Zero means 100ms and 10s.
	MinBackoff, MaxBackoff time.Duration
	// PublishTimeout bounds one Publish: handing the message to the client and the round trip to
	// the server that confirms it has it. It also bounds one write to the server: a write that does
	// not finish in it, to a server that stopped reading, drops the connection, which is made again.
	// Zero means 5s.
	PublishTimeout time.Duration
	// KeepAlive is how often an idle connection is pinged, so a connection a firewall dropped
	// without a reset is found in at most three periods. Zero means 30s.
	KeepAlive time.Duration
}

// Broker implements realtime.Broker over core NATS.
type Broker struct {
	opt    Options
	prefix string // opt.Prefix and the dot

	mu      sync.RWMutex
	names   map[string]*entry
	conn    *nats.Conn
	up      bool // the connection is live, as the client last said
	closed  bool
	refused error       // why the server refused the subscription; nil while it has not
	retry   *time.Timer // the next attempt after a refusal; nil when none is due

	// life is held for reading while a Deliver or a Gap runs and for writing while the
	// subscriptions are ended, so neither runs while or after a Fail does.
	life sync.RWMutex
	evMu sync.Mutex // serializes the telling of the gaps after a lost connection
	// gapMu guards losses and the two counts beside it. Nothing of the client is called under it,
	// since the client calls lose with its own lock held.
	gapMu   sync.Mutex
	losses  []loss                            // lost connections whose gap has not been told, oldest first
	lost    uint64                            // times a loss was recorded
	telling int                               // how many of losses are being told
	owing   atomic.Bool                       // len(losses) > 0; cleared only once the gaps have run
	taken   uint64                            // messages the delivery goroutine has taken up; only it uses it
	handed  atomic.Uint64                     // of those, the ones every Deliver has returned from
	client  atomic.Pointer[nats.Conn]         // for lose, which the client may call before Run has it
	ns      atomic.Pointer[nats.Subscription] // the one subscription
	// beforeSweep, when set by a test, runs in Close before it ends what Run did not.
	beforeSweep func()
	// beforeReport, when set by a test, runs in the error handler before it records what the
	// server refused.
	beforeReport func()

	// denyMu guards what the server refused. The error handler records it and a flush round reads it.
	denyMu   sync.Mutex
	reported error         // the last permission violation the error handler was given
	awaited  error         // the one a flush round waits for the handler to be given, or nil
	reportc  chan struct{} // closed when it is given awaited
	denied   map[string]denial
	denials  atomic.Uint64 // publishes refused so far; denied holds their order

	paceMu sync.Mutex
	pause  time.Duration // the next pause before an attempt; zero means MinBackoff
	since  time.Time     // when the connection that is up was made; zero when its pause was taken

	// dropMu guards what NATS dropped because the deliveries ran behind.
	dropMu   sync.Mutex
	covered  int         // of the dropped messages, those a Gap was told of
	behind   bool        // messages were dropped and no Gap has told of them yet
	behindAt uint64      // the messages queued for delivery when the first of them was seen
	toldAt   time.Time   // the last Gap of dropped messages
	again    *time.Timer // the next look, while toldAt is under a second old

	maxPayload atomic.Int64 // the server's limit, so a Publish reads it without the client's lock

	// flushMu guards the flush rounds. A Publish queues its message in the open round under it; the
	// round's goroutine closes the round to joiners (open = nil) under it, writes its messages and
	// then sends the PING, so a message is confirmed only by a PING sent after it was written. It is
	// never held while the client is called, so a server that stops reading holds up no Publish.
	flushMu  sync.Mutex
	open     *flushRound    // the round that has not sent its PING yet; nil when none
	flushing bool           // a goroutine is running rounds
	rounds   sync.WaitGroup // that goroutine, which Close waits for
	spare    []outgoing     // the queue of a finished round, for the next
	scratch  []byte         // the payload being written; only the goroutine of the rounds uses it
	prefixes []string       // of the Topics made on this Broker, guarded by mu
	// beforePing, when set by a test, runs in the round's goroutine after the round closed to
	// joiners and before its PING is sent.
	beforePing func()

	running   atomic.Bool
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	closeOnce sync.Once
}

// ComponentName is "natsbroker", which makes it a Component of the app.
func (b *Broker) ComponentName() string { return "natsbroker" }

// entry is one name with a subscriber.
type entry struct {
	name string
	subs map[*subscriber]struct{}
}

// loss is a connection that was lost, whose gap is not told yet.
type loss struct {
	at   uint64 // the messages the client had queued for delivery when it was lost
	back bool   // a connection was made again
}

// denial is a publish the server refused.
type denial struct {
	n   uint64 // its place in Broker.denials
	err error
}

type subscriber struct {
	deliver func([]byte)
	gap     func()
	fail    func(error)
	missed  bool // messages may have been lost since it subscribed
}

// New returns a Broker; it connects nothing until Run. It panics, naming the line that called it,
// when URL is empty or does not name a NATS server with a scheme, Prefix is not a valid subject
// prefix, or a duration is negative.
func New(o Options) *Broker {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("natsbroker.New: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	raw := o.URL.Reveal()
	if raw == "" {
		fail("URL is empty: give the NATS server as a bites.Secret, such as bites.NewSecret(\"nats://127.0.0.1:4222\"), or several of a cluster separated by commas")
	}
	// A URL can hold a user, a password or a token, so no message below repeats it: they name the
	// entry by its place in the list, and the scheme and host that are safe to show.
	entries := strings.Split(raw, ",")
	for i, s := range entries {
		s = strings.TrimSpace(s)
		which := fmt.Sprintf("entry %d of the URL", i+1)
		if len(entries) == 1 {
			which = "the URL"
		}
		u, err := url.Parse(s)
		switch {
		case !strings.Contains(s, "://"):
			fail("%s has no scheme: give nats://host:4222, or tls://, ws:// or wss:// for those transports", which)
		case err != nil:
			fail("%s does not parse as a URL: give nats://host:4222; a user or password that holds @ : / ? # or a space must be percent-encoded", which)
		case u.Scheme != "nats" && u.Scheme != "tls" && u.Scheme != "ws" && u.Scheme != "wss":
			fail("%s has the scheme %q: give nats://host:4222, or tls://, ws:// or wss:// for those transports", which, u.Scheme)
		case u.Hostname() == "":
			fail("%s has no host: give nats://host:4222", which)
		}
	}
	if o.Prefix == "" {
		o.Prefix = defaultPrefix
	}
	if len(o.Prefix) > maxPrefix {
		fail("Prefix is %d bytes, over %d: give a shorter one, such as %q", len(o.Prefix), maxPrefix, defaultPrefix)
	}
	if err := checkSubject("Prefix", o.Prefix); err != nil {
		fail("Prefix %q is not a NATS subject prefix: %v", o.Prefix, err)
	}
	if strings.HasPrefix(o.Prefix, "$") || o.Prefix == "_INBOX" || strings.HasPrefix(o.Prefix, "_INBOX.") {
		fail("Prefix %q begins with a name NATS reserves for the server and JetStream (\"$\", \"_INBOX\"): give one such as %q", o.Prefix, defaultPrefix)
	}
	if o.MinBackoff < 0 || o.MaxBackoff < 0 || o.PublishTimeout < 0 || o.KeepAlive < 0 {
		fail("a duration is negative: give a positive time, or zero for the default")
	}
	if o.MinBackoff == 0 {
		o.MinBackoff = 100 * time.Millisecond
	}
	if o.MaxBackoff == 0 {
		o.MaxBackoff = 10 * time.Second
	}
	if o.MaxBackoff < o.MinBackoff {
		fail("MaxBackoff %v is below MinBackoff %v: give a maximum at least the minimum", o.MaxBackoff, o.MinBackoff)
	}
	if o.PublishTimeout == 0 {
		o.PublishTimeout = 5 * time.Second
	}
	if o.KeepAlive == 0 {
		o.KeepAlive = 30 * time.Second
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	b := &Broker{opt: o, prefix: o.Prefix + ".", names: map[string]*entry{}, done: make(chan struct{})}
	b.ctx, b.cancel = context.WithCancel(context.Background())
	return b
}

// checkSubject reports why s cannot be a NATS subject, or part of one, in words that say what to
// change; what names the thing checked ("the name", "Prefix"). The rule is the same for a Topic's
// name and the Prefix, so a name that passes can never make an invalid subject under any Prefix.
func checkSubject(what, s string) error {
	switch {
	case s == "":
		return fmt.Errorf("%s is empty", what)
	case !utf8.ValidString(s):
		return fmt.Errorf("%s is not valid UTF-8", what)
	}
	for i, r := range s {
		switch {
		case unicode.IsSpace(r) || unicode.IsControl(r):
			return fmt.Errorf("%s has a space or control character (%q at byte %d), which a NATS subject cannot carry: use letters, digits and \".\", \"-\", \"_\", \":\"", what, r, i)
		case r == '*' || r == '>':
			return fmt.Errorf("%s has %q at byte %d, which NATS reads as a wildcard, so it would hear or send other names' messages: remove it, or encode a key that comes from data (hex, or base64.RawURLEncoding) before it is put in a name", what, r, i)
		}
	}
	if strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.Contains(s, "..") {
		return fmt.Errorf("%s has an empty part (a leading, trailing or doubled \".\"), which a NATS subject cannot have: write parts such as \"room.7\"", what)
	}
	return nil
}

// Accepts reports whether name can be carried: not empty, at most 255 bytes, valid UTF-8, with no
// space or control character, no "*" or ">" (NATS wildcards) and no empty part between dots. The
// check is deterministic and the name is never changed, so what Accepts refuses is a Registration
// panic for the name of a realtime.SocketOwners, and an error from the Subscribe, Publish and
// Events of a Topics family for a key.
func (b *Broker) Accepts(name string) error {
	if len(name) > maxName {
		return fmt.Errorf("the name is %d bytes, over %d: use a shorter name, or a shorter key in the family", len(name), maxName)
	}
	return checkSubject("the name", name)
}

func (b *Broker) subject(name string) string { return b.prefix + name }

// ReservePrefix implements realtime.PrefixRegistry: it remembers the prefix of a Topics made on
// this Broker for as long as the Broker lives, and refuses one that begins another's or is begun
// by it, since a key of one family would be a name of the other. NewTopics calls it and panics with
// the error. The families of another process on the same Options.Prefix cannot be seen.
func (b *Broker) ReservePrefix(prefix string) error {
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

// Publish sends payload to every instance subscribed to name, this one included, and returns once
// the NATS server has confirmed it holds the message (a round trip, bounded by PublishTimeout), or
// the reason it did not. It returns by ctx's end or PublishTimeout whatever the server does: an error
// that says "was not sent" means nothing left this process, and one that says "may or may not have
// been routed" means it did. Delivery is at most once: an instance that is not subscribed and connected
// when the server routes the message never gets it. A payload over the server's max_payload
// (1 MiB unless the server is set otherwise) is a *realtime.PayloadError whose Limit is that number,
// and nothing is sent. A subject the account may not publish to is an error that wraps
// nats.ErrPermissionViolation: the server dropped the message. With no live connection it returns
// ErrNotConnected and sends nothing, and after Close, ErrClosed, whatever the payload. A ctx that is already done sends nothing and
// returns its error. payload is not read after Publish returns. Messages of one publisher to one
// name arrive in the order of its Publish calls; on one server every instance hears one order, and
// in a cluster only a publisher's own order is held.
func (b *Broker) Publish(ctx context.Context, name string, payload []byte) error {
	if err := b.Accepts(name); err != nil {
		return fmt.Errorf("natsbroker: %w", err)
	}
	b.mu.RLock()
	nc, closed := b.conn, b.closed
	b.mu.RUnlock()
	if closed {
		return ErrClosed
	}
	if nc == nil {
		return fmt.Errorf("%w: Run has not connected yet: give the Broker to app.Manage, which runs it before the app listens", ErrNotConnected)
	}
	if limit := int(b.maxPayload.Load()); limit > 0 && len(payload) > limit {
		return &realtime.PayloadError{Name: name, Size: len(payload), Limit: limit}
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("natsbroker: publish %q: %w", name, err)
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, b.opt.PublishTimeout)
	defer cancel()
	b.flushMu.Lock()
	if b.ctx.Err() != nil { // Close waits for the rounds: none starts after it
		b.flushMu.Unlock()
		return ErrClosed
	}
	subject, mark := b.subject(name), b.denials.Load()
	r := b.open
	if r == nil {
		r = &flushRound{done: make(chan struct{}), queue: b.spare}
		b.open, b.spare = r, nil
		if !b.flushing {
			b.flushing = true
			b.rounds.Go(func() { b.runRounds(nc) })
		}
	}
	i := len(r.queue)
	r.queue = append(r.queue, outgoing{subject: subject, payload: payload})
	b.flushMu.Unlock()
	select {
	case <-r.done:
		if err := r.failed[i]; err != nil {
			return b.notWritten(parent, nc, name, len(payload), err)
		}
		if r.err != nil {
			if b.isClosed() {
				return ErrClosed
			}
			return fmt.Errorf("natsbroker: publish %q: the server did not confirm the message, which may or may not have been routed: %w: %w", name, down(parent), r.err)
		}
		if d, ok := r.denied[subject]; ok && d.n > mark {
			return fmt.Errorf("natsbroker: publish %q: the server refused the message, which reached no one: give the account permission to publish to %q: %w", name, subject, d.err)
		}
		return nil
	case <-ctx.Done():
		if b.withdraw(r, i) {
			return fmt.Errorf("natsbroker: publish %q: the message was not sent: the connection did not take it in time: %w: %w", name, down(parent), ctx.Err())
		}
		return fmt.Errorf("natsbroker: publish %q: the server did not confirm the message, which may or may not have been routed: %w: %w", name, down(parent), ctx.Err())
	case <-b.ctx.Done():
		b.withdraw(r, i)
		return ErrClosed
	}
}

// notWritten is the error of a Publish whose message the client did not take.
func (b *Broker) notWritten(parent context.Context, nc *nats.Conn, name string, size int, err error) error {
	var st notLive
	var broken net.Error
	switch {
	case b.isClosed():
		return ErrClosed
	case errors.As(err, &st):
		return fmt.Errorf("%w (%s): the message for %q was not sent and is not kept; the client is reconnecting by itself, and Ready says when it is live", ErrNotConnected, nats.Status(st), name)
	case errors.Is(err, nats.ErrMaxPayload):
		return &realtime.PayloadError{Name: name, Size: size, Limit: int(b.maxPayload.Load())}
	case errors.As(err, &broken):
		return fmt.Errorf("natsbroker: publish %q: the write to the server did not finish, so the message may or may not have been routed: %w: %w", name, down(parent), err)
	}
	return fmt.Errorf("natsbroker: publish %q: %w: %w", name, down(parent), err)
}

// notLive is why a message was not written: the connection was in this state.
type notLive nats.Status

func (s notLive) Error() string { return "the connection is " + nats.Status(s).String() }

// outgoing is one message queued in a flush round.
type outgoing struct {
	subject   string
	payload   []byte // the publisher's: not read once withdrawn
	withdrawn bool
}

// flushRound is the messages written before one PING, and its PONG, shared by every Publish that
// queued one. failed, err and denied are set before done is closed.
type flushRound struct {
	done   chan struct{}
	queue  []outgoing    // in the order of the calls; guarded by flushMu
	taken  int           // how many of queue the round has taken to write; guarded by flushMu
	failed map[int]error // by place in queue, the messages the client did not take
	err    error
	denied map[string]denial // by subject, what the server had refused when it confirmed
}

// fail records that message i was not taken by the client. Only the goroutine of the rounds calls
// it, before done is closed.
func (r *flushRound) fail(i int, err error) {
	if r.failed == nil {
		r.failed = map[int]error{}
	}
	r.failed[i] = err
}

// withdraw keeps the round from writing message i, and reports false when the round has taken it
// already. Either way its payload is not read after withdraw returns.
func (b *Broker) withdraw(r *flushRound, i int) bool {
	b.flushMu.Lock()
	defer b.flushMu.Unlock()
	if i < r.taken {
		return false
	}
	r.queue[i].withdrawn = true
	return true
}

// runRounds writes the messages and sends the PINGs, one round at a time, until no Publish is
// waiting for one; it is started by the Publish that finds none running and ends by itself, so the
// Broker owns no goroutine while it is idle, and Close waits for it. A round is bounded by
// PublishTimeout and by Close, not by the context of any one waiter: a waiter that gives up leaves
// the round to the others. Only this goroutine writes to the client, so a write the server does not
// take holds up no Publish past its own deadline.
func (b *Broker) runRounds(nc *nats.Conn) {
	for {
		b.flushMu.Lock()
		r := b.open
		b.open = nil
		if r == nil {
			b.flushing = false
			b.flushMu.Unlock()
			return
		}
		before := b.denials.Load() // refusals of what was published before this round
		b.flushMu.Unlock()
		if b.write(nc, r) {
			if b.beforePing != nil {
				b.beforePing()
			}
			ctx, cancel := context.WithTimeout(b.ctx, b.opt.PublishTimeout)
			r.err = nc.FlushWithContext(ctx)
			if r.err == nil {
				// The server answered the PING, so any refusal of this round's messages has been read.
				// The error handler may not have run for it yet: wait until it has.
				if errors.Is(nc.LastError(), nats.ErrPermissionViolation) {
					r.err = b.awaitReport(ctx, nc)
				}
				r.denied = b.takeDenied(before)
			}
			cancel()
		}
		close(r.done)
	}
}

// write hands the messages of r to the client in order, leaving out those withdrawn, and reports
// whether it took any. Each payload is copied under flushMu first, so its publisher may give up and
// reuse it while the client's write blocks.
func (b *Broker) write(nc *nats.Conn, r *flushRound) (wrote bool) {
	for i := 0; ; i++ {
		b.flushMu.Lock()
		if i == len(r.queue) || b.ctx.Err() != nil {
			break
		}
		r.taken = i + 1
		m := r.queue[i]
		if !m.withdrawn {
			b.scratch = append(b.scratch[:0], m.payload...)
		}
		b.flushMu.Unlock()
		if m.withdrawn {
			continue
		}
		err := b.send(nc, m.subject, b.scratch)
		if err == nil {
			wrote = true
			continue
		}
		r.fail(i, err)
	}
	// flushMu is held. A queue that was taken whole is used again. One that Close cut short is not,
	// and its messages fail: none of them was sent.
	if r.taken == len(r.queue) {
		clear(r.queue)
		b.spare, r.queue = r.queue[:0], nil
	}
	for i := r.taken; i < len(r.queue); i++ {
		r.fail(i, ErrClosed)
	}
	b.flushMu.Unlock()
	if limit := nc.MaxPayload(); limit > 0 {
		b.maxPayload.Store(limit)
	}
	return wrote
}

// send writes one message. A write that fails may leave half a message on the connection, so the
// connection is made again before anything else is written to it.
func (b *Broker) send(nc *nats.Conn, subject string, payload []byte) error {
	if st := nc.Status(); st != nats.CONNECTED {
		return notLive(st)
	}
	err := nc.Publish(subject, payload)
	if err == nil {
		return nil
	}
	if errors.Is(err, nats.ErrReconnectBufExceeded) {
		return notLive(nats.RECONNECTING)
	}
	var broken net.Error
	if errors.As(err, &broken) {
		b.opt.Log.Warn("natsbroker: a write to the NATS server did not finish, so the connection is made again", "err", err, "publish_timeout", b.opt.PublishTimeout)
		_ = nc.ForceReconnect() // fails only for a closed client
	}
	return err
}

// noteRefused records, from the error handler, a permission violation, and which subject it was
// a publish to.
func (b *Broker) noteRefused(err error) {
	subject, published := refusedPublish(err)
	b.denyMu.Lock()
	defer b.denyMu.Unlock()
	if published {
		if b.denied == nil {
			b.denied = map[string]denial{}
		}
		b.denied[subject] = denial{n: b.denials.Add(1), err: err}
	}
	b.reported = err
	if err == b.awaited {
		close(b.reportc)
		b.awaited, b.reportc = nil, nil
	}
}

// refusedPublish is the subject of a permission violation of a publish, as the server words it:
// Permissions Violation for Publish to "subject".
func refusedPublish(err error) (subject string, ok bool) {
	msg := err.Error()
	i := strings.Index(strings.ToLower(msg), "publish to ")
	if i < 0 {
		return "", false
	}
	rest := msg[i+len("publish to "):]
	if q, err := strconv.QuotedPrefix(rest); err == nil {
		if subject, err = strconv.Unquote(q); err == nil {
			return subject, true
		}
	}
	first, _, _ := strings.Cut(rest, " ")
	return strings.Trim(first, `"`), true
}

// awaitReport waits until the error handler has been given the client's last error, when that is
// a permission violation, or ctx ends. The client calls the handler on a goroutine of its own, in
// the order of the errors, so once it has been given that one it has been given every refusal
// before it. The last error is read and awaited under one lock: the handler may run past an error
// read earlier, and would never be given it again. One flush round runs at a time.
func (b *Broker) awaitReport(ctx context.Context, nc *nats.Conn) error {
	b.denyMu.Lock()
	last := nc.LastError()
	if !errors.Is(last, nats.ErrPermissionViolation) || b.reported == last {
		b.denyMu.Unlock()
		return nil
	}
	c := make(chan struct{})
	b.awaited, b.reportc = last, c
	b.denyMu.Unlock()
	select {
	case <-c:
		return nil
	case <-ctx.Done():
		b.denyMu.Lock()
		b.awaited, b.reportc = nil, nil
		b.denyMu.Unlock()
		return fmt.Errorf("the server refused something and the client has not said what: %w", ctx.Err())
	}
}

// takeDenied is what the server has refused, forgetting what was refused of earlier rounds; nil,
// and no allocation, when nothing is.
func (b *Broker) takeDenied(before uint64) map[string]denial {
	b.denyMu.Lock()
	defer b.denyMu.Unlock()
	if len(b.denied) == 0 {
		return nil
	}
	all := maps.Clone(b.denied)
	maps.DeleteFunc(b.denied, func(_ string, d denial) bool { return d.n <= before })
	return all
}

// down is the sentinel a failed Publish wraps: realtime.ErrBrokerDown, unless the caller's own
// context is done, which is the caller giving up and not the server being unreachable.
func down(caller context.Context) error {
	if caller.Err() != nil {
		return caller.Err()
	}
	return realtime.ErrBrokerDown
}

// Subscribe registers sub for name. Nothing is sent to NATS: the one subscription to every name
// of the Prefix is made when the connection is, and the Broker keeps the names with a subscriber,
// so a subscription made while the connection is up hears the next message published to the name.
// A subscription made while the connection is down, or that the connection was lost under, is told
// by sub.Gap once the connection is live: once for a lost connection, after every message that had
// arrived on it and before the first of the next. Every subscription is also told when NATS dropped
// messages because the deliveries ran behind: once, when the messages that were queued at the first
// drop have been delivered, and no sooner than a second after the last such Gap. Messages dropped
// after a Gap are told by the next one. Deliveries run one at a time on a goroutine of the NATS
// client, in the order the server sent them. A name Accepts refuses delivers nothing, is logged at
// Error and ends the subscription with sub.Fail, since a Topic never asks for one. A Broker that
// is closed, or that ends under a subscription (Close, or the NATS client closing the connection
// for good), ends it with sub.Fail(ErrClosed), which wraps realtime.ErrBrokerClosed; a lost
// connection is never a failure, since the client reconnects until Close.
//
// A server that refuses the subscription to every name (a permission violation for the subject, or
// the server's limit of subscriptions) ends every subscription with sub.Fail, with an error that
// wraps realtime.ErrBrokerDown, and so does a Subscribe made while it is refused. Ready is false
// until the server accepts it: the Broker connects again after a pause, so a permission or a limit
// that is mended needs no restart. No Deliver or Gap runs while or after a Fail does, and neither
// may call Close, which waits for the delivery that is running.
func (b *Broker) Subscribe(name string, sub realtime.Subscriber) func() {
	if err := b.Accepts(name); err != nil {
		b.opt.Log.Error("natsbroker: Subscribe for a name Accepts refuses, which delivers nothing; call Accepts first, as realtime.Topics does", "name", name, "err", err)
		if sub.Fail != nil {
			sub.Fail(fmt.Errorf("natsbroker: the name %q is not carried: %w", name, err))
		}
		return func() {}
	}
	s := &subscriber{deliver: sub.Deliver, gap: sub.Gap, fail: sub.Fail}
	if s.deliver == nil {
		s.deliver = func([]byte) {}
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		if s.fail != nil {
			s.fail(ErrClosed)
		}
		return func() {}
	}
	if err := b.refused; err != nil {
		b.mu.Unlock()
		if s.fail != nil {
			s.fail(err)
		}
		return func() {}
	}
	s.missed = b.conn == nil || !b.up
	e := b.names[name]
	if e == nil {
		e = &entry{name: name, subs: map[*subscriber]struct{}{}}
		b.names[name] = e
	}
	e.subs[s] = struct{}{}
	b.mu.Unlock()
	return func() { b.stop(e, s) }
}

func (b *Broker) stop(e *entry, s *subscriber) {
	b.mu.Lock()
	delete(e.subs, s)
	if len(e.subs) == 0 && b.names[e.name] == e {
		delete(b.names, e.name)
	}
	b.mu.Unlock()
}

// dispatch hands a message to the subscribers of its name; one nobody listens to is dropped. A
// gap that is owed is told first: the client may hand over a message of a new connection before it
// reports the reconnect, and a message past those queued when a connection was lost is one of the
// next. The list is copied and the lock released before the calls, because a delivery can close a
// slow Socket, which leaves its Topic, which calls stop. Each subscriber but the last gets a copy
// and the last gets the client's own bytes, so no payload is changed before it is copied.
func (b *Broker) dispatch(nc *nats.Conn, m *nats.Msg) {
	b.taken++
	seq := b.taken
	// Runs after life is let go: the gap of a lost connection follows its last message.
	defer func() {
		b.handed.Store(seq)
		if b.owing.Load() {
			b.catchUp(nc)
		}
		b.tellDropped(nc, 1) // this message still counts as pending
	}()
	name, ok := strings.CutPrefix(m.Subject, b.prefix)
	if !ok {
		return
	}
	b.mu.RLock()
	e := b.names[name]
	owed := false
	if e != nil {
		for s := range e.subs {
			owed = owed || s.missed
		}
	}
	b.mu.RUnlock()
	if b.owing.Load() {
		b.arrived(seq)
		b.catchUp(nc)
	} else if owed {
		b.catchUp(nc)
	}
	if e == nil {
		return
	}
	b.life.RLock()
	defer b.life.RUnlock()
	b.mu.RLock()
	var list []*subscriber
	if e := b.names[name]; e != nil {
		list = make([]*subscriber, 0, len(e.subs))
		for s := range e.subs {
			list = append(list, s)
		}
	}
	b.mu.RUnlock()
	for i, s := range list {
		p := m.Data
		if i < len(list)-1 {
			p = bytes.Clone(m.Data)
		}
		s.deliver(p)
	}
}

// lose records that the connection was lost. The client calls it before each attempt to connect
// again, with its lock held and after it has read all it will of the old connection, so its count
// of messages, less those it dropped, is every message that is queued for dispatch or has been.
// A loss with no message since the last one is the same gap.
func (b *Broker) lose() {
	var at uint64
	if nc := b.client.Load(); nc != nil {
		at = atomic.LoadUint64(&nc.InMsgs)
		if ns := b.ns.Load(); ns != nil {
			if dropped, err := ns.Dropped(); err == nil {
				at -= uint64(dropped)
			}
		}
	}
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
	b.lost++
	if n := len(b.losses); n > b.telling && b.losses[n-1].at == at {
		b.losses[n-1].back = false
	} else {
		b.losses = append(b.losses, loss{at: at})
	}
	b.owing.Store(true)
}

// lossCount is how many times a loss has been recorded.
func (b *Broker) lossCount() uint64 {
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
	return b.lost
}

// confirm records that a connection was made again after every loss, unless one was recorded
// since lossCount gave seen.
func (b *Broker) confirm(seen uint64) {
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
	if b.lost == seen {
		for i := range b.losses {
			b.losses[i].back = true
		}
	}
}

// arrived records that the message seq was taken up: one past what was queued at a loss came on
// a connection made after it.
func (b *Broker) arrived(seq uint64) {
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
	for i := range b.losses {
		if b.losses[i].at < seq {
			b.losses[i].back = true
		}
	}
}

// Ready reports whether the connection to a NATS server is live and the subscriptions are made:
// false before Run has connected, while the client reconnects and while the server refuses the
// subscription, true once it hears. It is what
// makes the Broker a bites.Readier, so an app that was given it with app.Manage fails /readyz while
// this instance cannot hear, and a Topics uses it to tell ErrBrokerDown from another failure. It
// reads a flag and does no I/O.
func (b *Broker) Ready() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.conn != nil && b.up && b.refused == nil
}

// Run connects to NATS and keeps the connection until ctx is done or Close is called, and then
// returns nil. A server that cannot be reached, at the start or later, is retried forever after a
// pause that grows from MinBackoff to MaxBackoff, each failure logged at Warn with the error and
// the pause, and each success at Info; Run does not wait for the first connection, so a program
// that must not serve before it hears reads Ready, which app.Manage feeds to /readyz. A refused
// subscription (see Subscribe) is logged at Error and tried again, and Run goes on. It returns an
// error when called twice, when the options of ConnectOptions are invalid, when the client library
// gives up for good (after two authentication failures, for one), and ErrClosed when Close came
// first, without connecting. When it returns, the Broker is closed: every subscription's Fail is
// called and Publish returns ErrClosed. It is the Broker's Run facet: app.Manage runs it on its own goroutine for the life of the app, so an
// application does not call it.
func (b *Broker) Run(ctx context.Context) error {
	if !b.running.CompareAndSwap(false, true) {
		return errors.New("natsbroker: Run is already running, or has run: one Broker has one connection")
	}
	defer close(b.done)
	if b.isClosed() {
		return ErrClosed
	}
	var nc *nats.Conn
	defer func() { b.shutdown(nc) }()
	closedc := make(chan struct{})
	opts := append(append([]nats.Option{}, b.opt.ConnectOptions...), b.options(closedc)...)
	nc, err := nats.Connect(b.opt.URL.Reveal(), opts...)
	if err != nil {
		return fmt.Errorf("natsbroker: the NATS client could not be started (check URL and ConnectOptions): %w", err)
	}
	b.client.Store(nc)
	// The one subscription to every name is made before the connection counts as live, and the
	// server is asked to confirm it, so a message published after Ready is true is heard.
	ns, err := nc.Subscribe(b.prefix+">", func(m *nats.Msg) { b.dispatch(nc, m) })
	if err != nil {
		return fmt.Errorf("natsbroker: the subscription to %q could not be made: %w", b.prefix+">", err)
	}
	b.ns.Store(ns)
	_ = ns.SetPendingLimits(pendingMsgs, pendingBytes)
	if nc.Status() == nats.CONNECTED {
		fctx, cancel := context.WithTimeout(ctx, b.opt.PublishTimeout)
		_ = nc.FlushWithContext(fctx)
		cancel()
		if last := nc.LastError(); b.subscriptionRefused(last) {
			b.refuse(nc, last) // before attach, so Ready is never true
		}
	}
	b.attach(nc)
	select {
	case <-ctx.Done():
	case <-b.ctx.Done():
	case <-closedc:
		if !b.isClosed() {
			return fmt.Errorf("natsbroker: the NATS client closed the connection for good and this instance hears nothing: %w", nc.LastError())
		}
	}
	return nil
}

// options are the settings the Broker decides, applied after the caller's.
func (b *Broker) options(closedc chan struct{}) []nats.Option {
	log := b.opt.Log
	var closedOnce sync.Once
	return []nats.Option{
		nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1),
		nats.CustomReconnectDelay(func(attempts int) time.Duration {
			wait := b.nextPause() // not from attempts, which starts over at each connection
			log.Warn("natsbroker: no connection to a NATS server, retrying", "attempt", attempts, "retry_in", wait)
			return wait
		}),
		func(o *nats.Options) error {
			// The one call the client makes between reading a lost connection and reading the next.
			theirs := o.ReconnectToServerCB
			o.ReconnectToServerCB = func(servers []nats.Server, info nats.ServerInfo) (*nats.Server, time.Duration) {
				b.lose()
				if theirs != nil {
					return theirs(servers, info)
				}
				return nil, 0
			}
			return nil
		},
		nats.ReconnectBufSize(-1),
		nats.PingInterval(b.opt.KeepAlive),
		// A write to a server that stopped reading holds the client's lock until this ends it, and
		// a write that fails partway leaves the connection unusable.
		nats.FlusherTimeout(b.opt.PublishTimeout),
		nats.ReconnectOnFlusherError(),
		func(o *nats.Options) error { o.NoEcho = false; return nil },
		nats.ConnectHandler(func(nc *nats.Conn) {
			log.Info("natsbroker: connected", "server", nc.ConnectedUrlRedacted(), "prefix", b.opt.Prefix)
			b.connected(nc)
		}),
		nats.ReconnectHandler(func(nc *nats.Conn) {
			log.Info("natsbroker: connected", "server", nc.ConnectedUrlRedacted(), "prefix", b.opt.Prefix)
			b.connected(nc)
		}),
		nats.DisconnectErrHandler(func(nc *nats.Conn, err error) {
			if err != nil {
				if !b.isClosed() {
					log.Warn("natsbroker: the NATS connection was lost", "err", err)
				}
			}
			b.setDown()
		}),
		nats.ReconnectErrHandler(func(_ *nats.Conn, err error) {
			if err != nil {
				log.Warn("natsbroker: could not connect to a NATS server", "err", err)
			}
		}),
		nats.ClosedHandler(func(nc *nats.Conn) {
			b.setDown()
			closedOnce.Do(func() { close(closedc) })
		}),
		nats.ErrorHandler(b.onError),
	}
}

// nextPause is the pause before the next attempt to connect or to be subscribed. It doubles from
// MinBackoff to MaxBackoff, has 20% of jitter, and starts over once a connection has held for
// MaxBackoff.
func (b *Broker) nextPause() time.Duration {
	b.paceMu.Lock()
	defer b.paceMu.Unlock()
	if !b.since.IsZero() && time.Since(b.since) >= b.opt.MaxBackoff {
		b.pause = 0
	}
	b.since = time.Time{}
	p := max(b.pause, b.opt.MinBackoff)
	b.pause = min(p*2, b.opt.MaxBackoff)
	return p + time.Duration(rand.Int64N(int64(p)/5+1))
}

// connected is what the client says when it has a connection, the first or a new one. Once the
// Broker has subscribed, the server is asked to confirm it before the connection counts as live,
// so a refusal is known and a message published after Ready is true is heard.
func (b *Broker) connected(nc *nats.Conn) {
	seen := b.lossCount()
	if limit := nc.MaxPayload(); limit > 0 {
		b.maxPayload.Store(limit)
	}
	b.mu.RLock()
	subscribed := b.conn != nil
	b.mu.RUnlock()
	var flushErr error
	if subscribed {
		ctx, cancel := context.WithTimeout(b.ctx, b.opt.PublishTimeout)
		flushErr = nc.FlushWithContext(ctx)
		cancel()
		if last := nc.LastError(); b.subscriptionRefused(last) {
			b.refuse(nc, last)
			return
		}
	}
	b.mu.Lock()
	b.up = true
	if subscribed && flushErr == nil {
		b.refused = nil
	}
	attached, refused := b.conn != nil, b.refused != nil
	b.mu.Unlock()
	switch {
	case refused && flushErr != nil:
		b.retryLater(nc) // not confirmed either way: ask again
	case !refused:
		// This handler may run after the connection it reports has dropped, which must not count
		// as one that held.
		if flushErr == nil && nc.Status() == nats.CONNECTED {
			b.paceMu.Lock()
			b.since = time.Now()
			b.paceMu.Unlock()
			b.confirm(seen)
		}
		if attached {
			b.catchUp(nc)
		}
	}
}

// setDown records that the connection is not live.
func (b *Broker) setDown() {
	b.mu.Lock()
	b.up = false
	b.mu.Unlock()
}

// subscriptionRefused reports whether err says the server does not take the Broker's one
// subscription: its limit of subscriptions, or a permission violation for that subscription (one
// for a publish is not).
func (b *Broker) subscriptionRefused(err error) bool {
	if errors.Is(err, nats.ErrMaxSubscriptionsExceeded) {
		return true
	}
	return errors.Is(err, nats.ErrPermissionViolation) &&
		strings.Contains(strings.ToLower(err.Error()), strings.ToLower(`subscription to "`+b.prefix+`>"`))
}

// refuse ends every subscription because the server refused the subscription to every name, and
// arranges to connect again, which sends it again.
func (b *Broker) refuse(nc *nats.Conn, cause error) {
	err := fmt.Errorf("natsbroker: the server refused the subscription to %q, so this instance hears nothing: give the account permission to subscribe to it, or raise its limit of subscriptions: %w: %w", b.prefix+">", realtime.ErrBrokerDown, cause)
	b.life.Lock()
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.life.Unlock()
		return
	}
	b.conn, b.refused = nc, err
	failed := b.takeLocked()
	b.mu.Unlock()
	b.life.Unlock()
	b.retryLater(nc)
	for _, f := range failed {
		f(err)
	}
}

// retryLater connects again after a pause, unless an attempt is already due.
func (b *Broker) retryLater(nc *nats.Conn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.retry != nil {
		return
	}
	wait := b.nextPause()
	b.opt.Log.Error("natsbroker: the server refused the subscription, so this instance hears nothing; connecting again", "err", b.refused, "retry_in", wait)
	b.retry = time.AfterFunc(wait, func() {
		b.mu.Lock()
		b.retry = nil
		closed := b.closed
		b.mu.Unlock()
		if !closed {
			_ = nc.ForceReconnect() // fails only for a closed client, which ends Run
		}
	})
}

// onError is the client's asynchronous error handler. A refused subscription ends every
// subscription. NATS dropping messages because the deliveries ran behind is a gap for every
// subscription, since one subscription carries every name. A permission violation of a publish is
// given to that Publish and logged; any other error (a bad message) is logged.
func (b *Broker) onError(nc *nats.Conn, ns *nats.Subscription, err error) {
	if errors.Is(err, nats.ErrPermissionViolation) {
		if b.beforeReport != nil {
			b.beforeReport()
		}
		b.noteRefused(err)
	}
	if b.subscriptionRefused(err) {
		b.refuse(nc, err)
		return
	}
	if ns == nil || !errors.Is(err, nats.ErrSlowConsumer) {
		b.opt.Log.Warn("natsbroker: NATS reported an error", "err", err)
		return
	}
	// The client reports this again each time it takes a message after dropping one, which is once
	// a message while it is overloaded: tellDropped makes one Warn and one Gap of them.
	b.tellDropped(nc, 0)
}

// tellDropped tells every subscription of the messages NATS dropped, once the ones that were queued
// when the first drop was seen have been delivered and no sooner than a second after the last such
// Gap. A Gap so told comes after every drop it covers, and a drop after it makes the next. running is
// how many deliveries of the caller's still count as pending. It is called after each delivery and
// from the error handler.
func (b *Broker) tellDropped(nc *nats.Conn, running int) {
	ns := b.ns.Load()
	if ns == nil {
		return
	}
	b.dropMu.Lock()
	dropped, err := ns.Dropped()
	if err != nil || (!b.behind && dropped <= b.covered) {
		b.dropMu.Unlock()
		return
	}
	if !b.behind {
		b.behind = true
		b.behindAt = atomic.LoadUint64(&nc.InMsgs) - uint64(dropped)
		covered := b.covered
		b.dropMu.Unlock() // a log handler is the application's code
		b.opt.Log.Warn("natsbroker: deliveries ran behind and NATS dropped messages; every Topic is told of a gap once the backlog is delivered", "subject", ns.Subject, "dropped", dropped-covered, "pending_limit_messages", pendingMsgs, "pending_limit_bytes", pendingBytes)
		b.dropMu.Lock()
		if !b.behind { // another caller told the Gap meanwhile
			b.dropMu.Unlock()
			return
		}
		if dropped, err = ns.Dropped(); err != nil {
			b.dropMu.Unlock()
			return
		}
	}
	if b.handed.Load() < b.behindAt {
		// The count of what was queued can be one over, so an empty queue is a delivered backlog too.
		if pending, _, err := ns.Pending(); err == nil && pending > running {
			b.dropMu.Unlock()
			return
		}
	}
	if wait := time.Until(b.toldAt.Add(time.Second)); wait > 0 {
		if b.again == nil {
			b.again = time.AfterFunc(wait, func() {
				b.dropMu.Lock()
				b.again = nil
				b.dropMu.Unlock()
				b.tellDropped(nc, 0)
			})
		}
		b.dropMu.Unlock()
		return
	}
	n := dropped - b.covered
	b.behind, b.covered, b.toldAt = false, dropped, time.Now()
	b.dropMu.Unlock()
	b.opt.Log.Info("natsbroker: telling every Topic of a gap for the messages NATS dropped", "dropped", n)
	b.evMu.Lock()
	defer b.evMu.Unlock()
	b.life.RLock()
	defer b.life.RUnlock()
	b.mu.RLock()
	var gaps []func()
	for _, e := range b.names {
		for s := range e.subs {
			if s.gap != nil {
				gaps = append(gaps, s.gap)
			}
		}
	}
	b.mu.RUnlock()
	for _, g := range gaps {
		g()
	}
}

// attach hands the connection to the Broker, and tells what is owed a gap if the client has
// already said the connection is live.
func (b *Broker) attach(nc *nats.Conn) {
	if limit := nc.MaxPayload(); limit > 0 {
		b.maxPayload.Store(limit)
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.conn = nc
	up := b.up
	b.mu.Unlock()
	if up {
		b.catchUp(nc)
	}
}

// catchUp tells the gaps that are owed. A lost connection is told to every subscription, once a
// connection was made again and every message that was queued when it was lost has been delivered,
// so no payload from before a loss follows its Gap. With no loss to tell, those made while the
// connection was not live are told, once it is. While a loss waits, nothing is told.
func (b *Broker) catchUp(nc *nats.Conn) {
	b.evMu.Lock()
	defer b.evMu.Unlock()
	handed := b.handed.Load()
	b.gapMu.Lock()
	n := 0
	for n < len(b.losses) && b.losses[n].back && b.losses[n].at <= handed {
		n++
	}
	waiting := n < len(b.losses)
	b.telling = n // a loss from here on is a gap of its own
	b.gapMu.Unlock()
	if n == 0 && (waiting || nc.Status() != nats.CONNECTED) {
		return
	}
	defer func() {
		b.gapMu.Lock()
		defer b.gapMu.Unlock()
		b.losses = slices.Delete(b.losses, 0, n)
		b.telling = 0
		b.owing.Store(len(b.losses) > 0)
	}()
	b.life.RLock()
	defer b.life.RUnlock()
	b.mu.Lock()
	if b.refused != nil {
		b.mu.Unlock()
		return
	}
	var gaps []func()
	for _, e := range b.names {
		for s := range e.subs {
			if n > 0 || s.missed {
				s.missed = false
				if s.gap != nil {
					gaps = append(gaps, s.gap)
				}
			}
		}
	}
	b.mu.Unlock()
	for _, g := range gaps {
		g()
	}
}

func (b *Broker) isClosed() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.closed
}

// shutdown ends the Broker when Run ends: Publish and Subscribe are refused from now on, the
// connection is closed, Ready is false and every subscription's Fail is called. nc is nil when the
// client could not be started.
func (b *Broker) shutdown(nc *nats.Conn) {
	err := ErrClosed
	if nc != nil {
		if last := nc.LastError(); last != nil && !b.ctxDone() {
			err = fmt.Errorf("%w: the last error of the NATS client: %w", ErrClosed, last)
		}
	}
	failed := b.endSubscriptions()
	if nc != nil {
		nc.Close()
	}
	b.setDown()
	for _, f := range failed {
		f(err)
	}
}

// endSubscriptions marks the Broker closed, forgets every subscription and returns their Fail
// functions, to be called outside the locks. It returns once no Deliver or Gap is running, and
// none starts for what it forgot.
func (b *Broker) endSubscriptions() []func(error) {
	b.life.Lock()
	defer b.life.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	if b.retry != nil {
		b.retry.Stop()
		b.retry = nil
	}
	b.dropMu.Lock()
	if b.again != nil {
		b.again.Stop()
		b.again = nil
	}
	b.dropMu.Unlock()
	return b.takeLocked()
}

// takeLocked forgets every subscription and returns their Fail functions. The caller holds life
// for writing and mu.
func (b *Broker) takeLocked() (failed []func(error)) {
	for _, e := range b.names {
		for s := range e.subs {
			if s.fail != nil {
				failed = append(failed, s.fail)
			}
		}
	}
	b.names = map[string]*entry{}
	return failed
}

// ctxDone reports whether Run is ending because Close was called, which is no error of the client.
func (b *Broker) ctxDone() bool { return b.ctx.Err() != nil }

// Close stops Run and waits for it to return, which closes the connection and ends every
// subscription (each one's Fail is called with ErrClosed). Publish returns ErrClosed afterwards,
// Subscribe ends its subscription with Fail, and a Run that has not started returns ErrClosed
// without connecting. No goroutine of the Broker's is left running. It is safe to call more than
// once, and returns nil. A Deliver or a Gap must not call it.
func (b *Broker) Close() error {
	b.closeOnce.Do(func() {
		// closed is set before running is read, so a Run this does not wait for sees it.
		b.mu.Lock()
		b.closed = true
		b.mu.Unlock()
		b.cancel()
		// A Publish starts the goroutine of the rounds under flushMu and only while ctx is not
		// done, so once flushMu has been held here none starts.
		b.flushMu.Lock()
		b.flushMu.Unlock() //nolint:staticcheck // the empty critical section is the barrier
		b.rounds.Wait()
		if b.running.Load() {
			<-b.done
		}
		if b.beforeSweep != nil {
			b.beforeSweep()
		}
		// Run's shutdown ended the subscriptions it knew; this ends any left (Run never started, or
		// returned early because the Broker was closed).
		for _, f := range b.endSubscriptions() {
			f(ErrClosed)
		}
	})
	return nil
}

var (
	_ realtime.Broker = (*Broker)(nil)
	_ bites.Runner    = (*Broker)(nil)
	_ bites.Readier   = (*Broker)(nil)
	_ io.Closer       = (*Broker)(nil)
)
