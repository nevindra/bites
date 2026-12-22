// Package broker is a realtime.Broker over Redis or Valkey publish and subscribe: a
// realtime.Topics made with realtime.NewTopics and this Broker reaches the WebSockets and event
// streams of every instance of an application that shares a Redis (ADR 0117).
//
// Delivery is at most once. A message is delivered to each instance whose subscription is live
// when Redis runs the PUBLISH, once, and to no one else: Redis keeps nothing for an instance that
// is disconnected, and closes the connection of a subscriber that reads too slowly (the server's
// client-output-buffer-limit for pubsub, 32 MiB by default). The Broker says so when it knows: a
// subscription connection that dropped and was made again tells every subscription its gap (a
// Topics family's GapNotice), so the application tells its clients to read their state again.
// Streams are not used: the Broker contract has no acknowledgement or replay, and durability is
// what an application's history route is for. One exception to "once" is the client's own: a
// PUBLISH whose reply was lost to a dropped connection is sent again by go-redis (its MaxRetries,
// 3 by default), so an instance may hear it twice; give the client MaxRetries: -1 to rule it out on
// one server (a *redis.ClusterClient sends it again whatever that says, through MaxRedirects).
//
// Set ContextTimeoutEnabled on the client, or go-redis leaves a context's deadline out of its reads
// and writes, and New says so at Warn. Publish returns at PublishTimeout either way: without the
// option it leaves the PUBLISH behind on a goroutine of its own, at 4 more allocations a Publish,
// and that PUBLISH may still be delivered until the client's own timeouts end it.
//
// A Topic's name becomes the Redis channel Prefix + ":" + name, unchanged, so "room.7" under the
// default prefix is the channel "bites:room.7", redis-cli PSUBSCRIBE 'bites:*' shows an
// application's traffic and redis-cli PUBLISH bites:room.7 '"hi"' reaches its Sockets. Each
// instance holds one pattern subscription to "bites:*" on a connection of its own and keeps the
// names with a Topic listening, so a Topic that starts listening hears the next message with no
// round trip to wait for; the price is that an instance is sent the messages of the names it has
// no Socket for, and drops them.
//
// It takes the application's go-redis v9 client (ADR 0093): a *redis.Client for one server or a
// Sentinel group, or a *redis.ClusterClient, where PUBLISH reaches every node; a *redis.Ring is
// refused, since it would publish and subscribe on different servers. Sharded pub/sub (SPUBLISH)
// is not used: it has no pattern subscription. A Broker is a Component (ADR 0079): give it to
// app.Manage and the app starts Run before it listens, feeds /readyz with Ready (false while the
// subscription connection is down), and calls Close after the drain. The client is the
// application's, never closed by the Broker:
//
//	client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
//	events := broker.New(client)
//	rooms := realtime.NewTopics("room.", events, realtime.TopicsOptions[Line]{})
//	app.Manage(events)
package broker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/redis/internal/goredis"
	"github.com/nevindra/bites/realtime"
	"github.com/redis/go-redis/v9"
)

// maxName is the longest Topic name carried.
const maxName = 255

// maxPrefix is the longest Options.Prefix.
const maxPrefix = 64

// defaultPrefix is the channel prefix when Options.Prefix is empty.
const defaultPrefix = "bites"

// DefaultMaxPayload is the largest payload a Publish carries when Options.MaxPayload is zero:
// 1 MiB, the limit of a NATS server and the default MaxPayload of a realtime.Topics.
const DefaultMaxPayload = 1 << 20

// maxMaxPayload is the largest Options.MaxPayload: the 512 MiB of Redis's proto-max-bulk-len.
const maxMaxPayload = 512 << 20

// ErrClosed is returned by Publish after Close, or after Run ended, and is what the Fail of a
// subscription receives when the Broker ends under it. It wraps realtime.ErrBrokerClosed, so
// errors.Is finds either.
var ErrClosed = fmt.Errorf("redis/broker: the Broker is closed: %w", realtime.ErrBrokerClosed)

// Options are the settings of NewWith. The zero Options is New's: the prefix "bites", a payload
// limit of 1 MiB and the default timings.
type Options struct {
	// Prefix is put before every Topic name to make the Redis channel: Prefix + ":" + name.
	// Instances that share Topics use the same one, and applications that share a Redis use
	// different ones. Empty means "bites". It is at most 64 bytes of valid UTF-8 with no space or
	// control character, no ":" (so two prefixes never share a channel) and none of "*?[]\" (which
	// a pattern subscription reads as a glob).
	Prefix string
	// MaxPayload is the largest payload, in bytes, a Publish carries; one byte more is a
	// *realtime.PayloadError and nothing is sent. Redis has no small limit of its own, but a
	// message larger than a subscriber's output buffer (client-output-buffer-limit pubsub, 32 MiB
	// hard and 8 MiB for 60 seconds by default) makes the server close that subscriber's
	// connection, so keep it well under. Zero means DefaultMaxPayload (1 MiB); at most 512 MiB.
	MaxPayload int
	// Log receives each lost connection and each retry. Nil means slog.Default().
	Log *slog.Logger
	// MinBackoff and MaxBackoff bound the pause before the subscription connection is made again:
	// it starts at MinBackoff, doubles with each attempt up to MaxBackoff, and has 20% of
	// jitter so instances that lost the server together do not return together. It starts over
	// at MinBackoff only once a subscription has stayed up for MaxBackoff, so one that drops as
	// soon as it is confirmed is not retried ten times a second. Zero means 100ms and 10s.
	MinBackoff, MaxBackoff time.Duration
	// PublishTimeout bounds one Publish: the round trip in which Redis runs the PUBLISH. A Publish
	// that reaches it is a realtime.ErrBrokerDown, and the message may or may not have been
	// delivered. Zero means 5s.
	PublishTimeout time.Duration
	// KeepAlive is the period of the watchdog of the subscription connection: after a period in
	// which nothing was read it sends a PING, and after another with still nothing it takes the
	// connection as lost, so a connection a firewall dropped without a reset is found in at most
	// three periods. The read itself has no deadline, so a message that arrives slowly is never cut.
	// It also bounds the wait for Redis to confirm the subscription. Zero means 30s.
	KeepAlive time.Duration
}

// Broker implements realtime.Broker over Redis publish and subscribe. Make one with New or
// NewWith; the zero value is not usable. It is safe for concurrent use.
type Broker struct {
	c       redis.UniversalClient
	opt     Options
	prefix  string // opt.Prefix and the colon
	pattern string // prefix and the glob
	bounded bool   // c ends a command at its context's deadline, so Publish calls it directly

	mu     sync.RWMutex
	names  map[string]*entry
	ps     *redis.PubSub // the subscription connection of the current attempt, which Close closes
	up     bool          // the pattern subscription is confirmed on a live connection
	closed bool
	// refused is why Redis does not take the pattern subscription, nil while it does or has not
	// said; a Subscribe made meanwhile fails with it.
	refused  error
	prefixes []string // of the Topics made on this Broker
	// beforeSweep, when set by a test, runs in Close before it ends what Run did not.
	beforeSweep func()

	running   atomic.Bool
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	closeOnce sync.Once
}

// ComponentName is "redisbroker/<prefix>" ("redisbroker/bites" by default), what the log and the
// errors of the app call the Broker, which makes it a Component of the app.
func (b *Broker) ComponentName() string { return "redisbroker/" + b.opt.Prefix }

// entry is one name with a subscriber.
type entry struct {
	name string
	subs map[*subscriber]struct{}
}

type subscriber struct {
	deliver func([]byte)
	gap     func()
	fail    func(error)
	missed  bool // messages may have been lost since it subscribed
}

// New returns a Broker over client, the application's, with the default Options; it connects
// nothing until Run, and never closes the client. It panics, naming the line that called it, when
// client is nil or a *redis.Ring.
func New(client redis.UniversalClient) *Broker { return newBroker("New", client, Options{}) }

// NewWith is New with the settings of o. It panics, naming the line that called it, when client
// is nil or a *redis.Ring, when Prefix is not a valid prefix, when MaxPayload is negative or over
// 512 MiB, when a duration is negative, or when MaxBackoff is below MinBackoff.
func NewWith(client redis.UniversalClient, o Options) *Broker {
	return newBroker("NewWith", client, o)
}

func newBroker(fn string, client redis.UniversalClient, o Options) *Broker {
	_, file, line, _ := runtime.Caller(2)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("redis/broker.%s: %s\n\tregistered at %s", fn, fmt.Sprintf(format, args...), where))
	}
	if client == nil || nilPointer(client) {
		fail("client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: \"localhost:6379\", ContextTimeoutEnabled: true})")
	}
	if _, ok := client.(*redis.Ring); ok {
		fail("client is a *redis.Ring, which sends a PUBLISH to the shard of its channel and the pattern subscription to the shard of the pattern, so messages would be lost: give a *redis.Client of one of its servers, or a *redis.ClusterClient")
	}
	if o.Prefix == "" {
		o.Prefix = defaultPrefix
	}
	if err := checkPrefix(o.Prefix); err != nil {
		fail("Prefix %q %v", o.Prefix, err)
	}
	switch {
	case o.MaxPayload < 0:
		fail("MaxPayload is %d: give a positive number of bytes, or zero for %d (1 MiB)", o.MaxPayload, DefaultMaxPayload)
	case o.MaxPayload > maxMaxPayload:
		fail("MaxPayload is %d, over the %d bytes Redis accepts in a message (proto-max-bulk-len): give at most that, and keep it under the subscribers' client-output-buffer-limit", o.MaxPayload, maxMaxPayload)
	case o.MaxPayload == 0:
		o.MaxPayload = DefaultMaxPayload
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
	b := &Broker{c: client, opt: o, prefix: o.Prefix + ":", names: map[string]*entry{}, done: make(chan struct{})}
	honoured, known := goredis.Deadlines(client)
	b.bounded = honoured
	if known && !honoured {
		o.Log.Warn("redis/broker: "+goredis.DeadlineWarning+"; Publish still returns at PublishTimeout, by leaving the PUBLISH behind on a goroutine of its own", "broker", b.ComponentName())
	}
	b.pattern = b.prefix + "*"
	b.ctx, b.cancel = context.WithCancel(context.Background())
	return b
}

// nilPointer reports whether v is a nil pointer held in an interface, which is not == nil.
func nilPointer(v any) bool {
	r := reflect.ValueOf(v)
	return r.Kind() == reflect.Pointer && r.IsNil()
}

// checkPrefix reports why p cannot be a channel prefix, in words that say what to change.
func checkPrefix(p string) error {
	switch {
	case len(p) > maxPrefix:
		return fmt.Errorf("is %d bytes, over %d: give a shorter one, such as %q", len(p), maxPrefix, defaultPrefix)
	case !utf8.ValidString(p):
		return errors.New("is not valid UTF-8: give letters, digits and \".\", \"-\", \"_\"")
	}
	for i, r := range p {
		switch {
		case unicode.IsSpace(r) || unicode.IsControl(r):
			return fmt.Errorf("has a space or control character (%q at byte %d): give letters, digits and \".\", \"-\", \"_\"", r, i)
		case r == ':':
			return fmt.Errorf("has \":\" at byte %d, which the Broker puts between the prefix and the name, so the channels of two prefixes could meet: give one such as \"myapp\" or \"myapp.realtime\"", i)
		case strings.ContainsRune(`*?[]\`, r):
			return fmt.Errorf("has %q at byte %d, which the pattern subscription %q would read as a glob and so hear other channels: remove it", r, i, p+":*")
		}
	}
	return nil
}

// Accepts reports whether name can be carried: not empty, at most 255 bytes, valid UTF-8 and with
// no control character (a newline, a NUL). A Redis channel carries any bytes; the rule keeps a
// name what a log and redis-cli show as written, and is never stricter than pg/notify's, so a name
// that works on Postgres works here. The name is never changed. What Accepts refuses is a
// Registration panic for the name of a realtime.SocketOwners, and an error from the Subscribe,
// Publish and Events of a Topics family for a key.
func (b *Broker) Accepts(name string) error {
	switch {
	case name == "":
		return errors.New("the name is empty")
	case len(name) > maxName:
		return fmt.Errorf("the name is %d bytes, over %d: use a shorter name, or a shorter key in the family", len(name), maxName)
	case !utf8.ValidString(name):
		return errors.New("the name is not valid UTF-8: encode a key that comes from data (hex, or base64.RawURLEncoding) before it is put in a name")
	}
	for i, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("the name has a control character (%q at byte %d), which a log and redis-cli would not show as written: remove it, or encode a key that comes from data (hex, or base64.RawURLEncoding)", r, i)
		}
	}
	return nil
}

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

// Publish sends payload to every instance subscribed to name, this one included, with one PUBLISH
// on the application's client, and returns once Redis has run it (a round trip, bounded by
// PublishTimeout), or the reason it did not. Delivery is at most once: an instance whose
// subscription is not live when Redis runs the PUBLISH never gets the message. A payload over
// MaxPayload is a *realtime.PayloadError whose Limit is MaxPayload (Redis counts the payload only,
// so nothing is taken off for the name), and nothing is sent. It does not wait for Run: the client
// publishes on its own pool, so a Publish before Run has subscribed reaches the other instances.
// A failure to reach Redis, or an answer that says the server cannot take writes now (LOADING,
// READONLY, MASTERDOWN, TRYAGAIN, CLUSTERDOWN), wraps realtime.ErrBrokerDown; any other answer of
// the server (NOPERM) is an error of its own, and a caller whose context ended gets that context's
// error. After Close it returns ErrClosed, whatever the payload. Messages of one publisher that waits for each Publish
// arrive in its order; on one server every instance hears one order for a name.
func (b *Broker) Publish(ctx context.Context, name string, payload []byte) error {
	if err := b.Accepts(name); err != nil {
		return fmt.Errorf("redis/broker: %w", err)
	}
	if b.isClosed() {
		return ErrClosed
	}
	if len(payload) > b.opt.MaxPayload {
		return &realtime.PayloadError{Name: name, Size: len(payload), Limit: b.opt.MaxPayload}
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, b.opt.PublishTimeout)
	defer cancel()
	if err := b.publish(ctx, b.prefix+name, payload); err != nil {
		switch {
		case parent.Err() != nil:
			return fmt.Errorf("redis/broker: PUBLISH %q: %w", name, parent.Err())
		case serverAnswer(err) && !unavailable(err):
			return fmt.Errorf("redis/broker: PUBLISH %q: Redis refused it: %w", name, err)
		}
		return fmt.Errorf("redis/broker: PUBLISH %q: %w: %w", name, realtime.ErrBrokerDown, err)
	}
	return nil
}

// publish sends one PUBLISH and returns by the end of ctx. A client that does not honour a
// context's deadline would hold the caller for its own timeouts, so there the command runs on a
// goroutine, with a copy of the payload since it may outlive the call.
func (b *Broker) publish(ctx context.Context, channel string, payload []byte) error {
	if b.bounded {
		return b.c.Publish(ctx, channel, payload).Err()
	}
	own := bytes.Clone(payload)
	done := make(chan error, 1)
	go func() { done <- b.c.Publish(ctx, channel, own).Err() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// serverAnswer reports whether err is an answer of the server rather than a failure to reach it.
func serverAnswer(err error) bool {
	var re redis.Error
	return errors.As(err, &re)
}

// unavailable reports whether a server's answer says it cannot take the command now but will.
func unavailable(err error) bool {
	msg := err.Error()
	for _, p := range []string{"LOADING", "READONLY", "MASTERDOWN", "TRYAGAIN", "CLUSTERDOWN"} {
		if strings.HasPrefix(msg, p) {
			return true
		}
	}
	return false
}

// Subscribe registers sub for name. Nothing is sent to Redis: the one pattern subscription to
// every name of the Prefix is made by Run, and the Broker keeps the names with a subscriber, so a
// subscription made while the subscription connection is up hears the next message published to
// the name. A subscription made while it is down, or that it was lost under, is told by sub.Gap
// once the pattern subscription is confirmed again. Deliveries run one at a time on Run's
// goroutine, in the order Redis sent them, so a Deliver that blocks holds every name of the
// instance and, past the server's output buffer, makes Redis close the connection (a gap). A name
// Accepts refuses delivers nothing, is logged at Error and ends the subscription with sub.Fail,
// since a Topic never asks for one. A Broker that is closed, or whose Run ended, ends it with
// sub.Fail(ErrClosed), which wraps realtime.ErrBrokerClosed. While Redis refuses the pattern
// subscription (see Run) it ends it with sub.Fail and an error that wraps realtime.ErrBrokerDown. A
// lost connection is never a failure, since Run makes it again until it ends. Neither a Deliver nor a Gap may call Close,
// which waits for Run to return.
func (b *Broker) Subscribe(name string, sub realtime.Subscriber) func() {
	if err := b.Accepts(name); err != nil {
		b.opt.Log.Error("redis/broker: Subscribe for a name Accepts refuses, which delivers nothing; call Accepts first, as realtime.Topics does", "name", name, "err", err)
		if sub.Fail != nil {
			sub.Fail(fmt.Errorf("redis/broker: the name %q is not carried: %w", name, err))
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
	s.missed = !b.up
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

// dispatch hands a message to the subscribers of its name; one nobody listens to is dropped. The
// list is copied and the lock released first, because a delivery can close a slow Socket, which
// leaves its Topic, which calls stop. Each subscriber gets bytes of its own, copied from the
// client's string.
func (b *Broker) dispatch(channel, payload string) {
	name, ok := strings.CutPrefix(channel, b.prefix)
	if !ok {
		return
	}
	var small [4]*subscriber
	list := small[:0]
	b.mu.RLock()
	if e := b.names[name]; e != nil {
		for s := range e.subs {
			list = append(list, s)
		}
	}
	b.mu.RUnlock()
	for _, s := range list {
		s.deliver([]byte(payload))
	}
}

// Ready reports whether the pattern subscription is confirmed by Redis on a live connection: false
// before Run has subscribed and while it makes the connection again, true once it hears. It is
// what makes the Broker a bites.Readier, so an app that was given it with app.Manage fails /readyz
// while this instance cannot hear, and a Topics uses it to tell ErrBrokerDown from another
// failure. It reads a flag and does no I/O.
func (b *Broker) Ready() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.up
}

// Run holds the pattern subscription on a connection of its own until ctx is done or Close is
// called, and then returns nil. A connection that cannot be made, that drops, or that does not
// answer the watchdog's PING (see Options.KeepAlive) is made again after a pause that grows from MinBackoff to
// MaxBackoff, each failure logged at Warn with the error and retry_in, and each confirmed
// subscription at Info; Run does not wait for the first one, so a program that must not serve
// before it hears reads Ready, which app.Manage feeds to /readyz. When Redis refuses the
// subscription (NOPERM, NOAUTH or WRONGPASS), every subscription's Fail is called with an error
// that wraps realtime.ErrBrokerDown, a later Subscribe fails at once, Ready stays false, and Run
// keeps asking after the same growing pause, logging each refusal at Error, so it recovers once the
// user is permitted again. It returns an error when called
// twice, when the application closed the client (redis.ErrClosed), which no retry mends, and
// ErrClosed when Close came first, without connecting. When it returns, the Broker is closed:
// every subscription's Fail is called with ErrClosed. It is the
// Broker's Run facet: app.Manage runs it on its own goroutine for the life of the app, so an
// application does not call it.
func (b *Broker) Run(ctx context.Context) error {
	if !b.running.CompareAndSwap(false, true) {
		return errors.New("redis/broker: Run is already running, or has run: one Broker has one subscription connection")
	}
	defer close(b.done)
	if b.isClosed() {
		return ErrClosed
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	// A Receive blocked on the connection does not watch ctx, so the end of ctx or a Close closes
	// the connection under it.
	go func() {
		select {
		case <-b.ctx.Done():
		case <-ctx.Done():
		}
		stop()
		// Closed outside the lock: go-redis may be dialing again inside the PubSub, and a
		// Subscribe must not wait for that.
		b.mu.RLock()
		ps := b.ps
		b.mu.RUnlock()
		if ps != nil {
			_ = ps.Close()
		}
	}()
	defer b.shutdown()
	pause := b.opt.MinBackoff
	for ctx.Err() == nil {
		since, err := b.listen(ctx)
		b.setUp(false)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, redis.ErrClosed) {
			return fmt.Errorf("redis/broker: the application's Redis client is closed, so this instance hears nothing: close the client after the app has stopped, which closes the Broker first: %w", err)
		}
		if !since.IsZero() && time.Since(since) >= b.opt.MaxBackoff {
			pause = b.opt.MinBackoff
		}
		wait := pause + time.Duration(rand.Int64N(int64(pause)/5+1))
		if refusal(err) {
			err = b.refuse(err)
			b.opt.Log.Error("redis/broker: Redis refused the subscription, so this instance hears nothing; asking again", "err", err, "pattern", b.pattern, "retry_in", wait)
		} else {
			b.opt.Log.Warn("redis/broker: the subscription connection to Redis ended, retrying", "err", err, "pattern", b.pattern, "retry_in", wait)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		pause = min(pause*2, b.opt.MaxBackoff)
	}
	return nil
}

// refusal reports whether Redis answered that this user may not have the subscription, which
// asking again does not change until somebody changes the user.
func refusal(err error) bool {
	var re redis.Error
	if !errors.As(err, &re) {
		return false
	}
	msg := re.Error()
	return strings.HasPrefix(msg, "NOPERM") || strings.HasPrefix(msg, "NOAUTH") || strings.HasPrefix(msg, "WRONGPASS")
}

// refuse ends every subscription because Redis refused the pattern subscription to every name, and
// returns the error they were ended with, which a Subscribe fails with until one is confirmed. It
// runs on Run's goroutine, between connections, so no Deliver runs beside a Fail.
func (b *Broker) refuse(cause error) error {
	err := fmt.Errorf("redis/broker: Redis refused the subscription to %q, so this instance hears nothing: give the user PSUBSCRIBE and the channel pattern (ACL: +psubscribe &%s): %w: %w", b.pattern, b.pattern, realtime.ErrBrokerDown, cause)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return err
	}
	b.refused = err
	failed := b.takeLocked()
	b.mu.Unlock()
	for _, f := range failed {
		f(err)
	}
	return err
}

// takeLocked forgets every subscription and returns their Fail functions; the caller holds b.mu.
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

// listen holds one subscription connection until it fails; since is when the subscription was
// confirmed, zero if it never was.
func (b *Broker) listen(ctx context.Context) (since time.Time, err error) {
	ps := b.c.PSubscribe(ctx) // no patterns yet: dial and send PSUBSCRIBE explicitly below so errors are not swallowed
	b.mu.Lock()
	if ctx.Err() != nil {
		b.mu.Unlock()
		_ = ps.Close()
		return since, ctx.Err()
	}
	b.ps = ps
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.ps = nil
		b.mu.Unlock()
		_ = ps.Close()
	}()
	subCtx, subCancel := context.WithTimeout(ctx, b.opt.KeepAlive)
	err = ps.PSubscribe(subCtx, b.pattern)
	subCancel()
	if err != nil {
		return since, err
	}
	// Pass a cancelled, deadline-free context to ReceiveTimeout once the connection is open:
	// go-redis reads from the open connection with no extra deadline, and if the connection drops,
	// its internal releaseConnWithLock reconnect attempt aborts immediately instead of dialing
	// Redis with zero backoff behind listen's back.
	noReconnect, cancelNoReconnect := context.WithCancel(context.Background())
	cancelNoReconnect()
	// The subscription counts only once Redis confirms it: a message published after Ready is
	// true is heard.
	for {
		msg, err := ps.ReceiveTimeout(noReconnect, b.opt.KeepAlive)
		if err != nil {
			if timeout(err) {
				return since, fmt.Errorf("Redis did not confirm PSUBSCRIBE %s within %v: %w", b.pattern, b.opt.KeepAlive, err)
			}
			return since, err
		}
		if s, ok := msg.(*redis.Subscription); ok && s.Kind == "psubscribe" && s.Channel == b.pattern {
			break
		}
	}
	since = time.Now()
	b.setUp(true)
	b.opt.Log.Info("redis/broker: subscribed", "pattern", b.pattern)
	// The read waits with no deadline: a deadline that ends inside a message would cut it. A
	// watchdog sends a PING when nothing was read for KeepAlive while the read waits, and closes the
	// connection when nothing came by the next period, which ends the read.
	var reads atomic.Int64
	var delivering, silent atomic.Bool
	done := make(chan struct{})
	defer close(done)
	pingTimeout := min(b.opt.KeepAlive, 5*time.Second)
	go func() {
		tick := time.NewTicker(b.opt.KeepAlive)
		defer tick.Stop()
		seen, pinged := reads.Load(), false
		for {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			if n := reads.Load(); n != seen || delivering.Load() {
				seen, pinged = n, false
				continue
			}
			if !pinged {
				pctx, pcancel := context.WithTimeout(ctx, pingTimeout)
				perr := ps.Ping(pctx)
				pcancel()
				if perr == nil {
					pinged = true
					continue
				}
			}
			b.setUp(false)
			silent.Store(true)
			_ = ps.Close()
			return
		}
	}()
	for {
		msg, err := ps.ReceiveTimeout(noReconnect, 0)
		reads.Add(1)
		if err != nil {
			b.setUp(false)
			if silent.Load() {
				return since, fmt.Errorf("Redis did not answer a PING on the subscription connection within %v, so the connection is taken as lost: %w", b.opt.KeepAlive, err)
			}
			return since, err
		}
		if m, ok := msg.(*redis.Message); ok {
			delivering.Store(true)
			b.dispatch(m.Channel, m.Payload)
			delivering.Store(false)
		}
	}
}

// timeout reports whether err is a read that waited its time out, which on an idle connection is
// not a failure.
func timeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// setUp records whether the subscription is live. A connection that dropped makes every
// subscription owed a gap, which is told, on Run's goroutine and before any message of the new
// connection, once the subscription is confirmed again.
func (b *Broker) setUp(up bool) {
	b.mu.Lock()
	b.up = up
	if up {
		b.refused = nil
	}
	var gaps []func()
	for _, e := range b.names {
		for s := range e.subs {
			switch {
			case !up:
				s.missed = true
			case s.missed:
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

// shutdown ends the Broker when Run ends: Publish and Subscribe are refused from now on, Ready is
// false and every subscription's Fail is called.
func (b *Broker) shutdown() {
	b.setUp(false)
	for _, f := range b.endSubscriptions() {
		f(ErrClosed)
	}
}

// endSubscriptions marks the Broker closed, forgets every subscription and returns their Fail
// functions, to be called outside the lock.
func (b *Broker) endSubscriptions() (failed []func(error)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return b.takeLocked()
}

// Close stops Run and waits for it to return, which closes the subscription connection and ends
// every subscription (each one's Fail is called with ErrClosed). Publish returns ErrClosed
// afterwards, Subscribe ends its subscription with Fail, and a Run that has not started returns
// ErrClosed without connecting. The client is the application's and stays open. It is safe to
// call more than once, and returns nil. A Deliver or a Gap must not call it.
func (b *Broker) Close() error {
	b.closeOnce.Do(func() {
		// closed is set before running is read, so a Run this does not wait for sees it.
		b.mu.Lock()
		b.closed = true
		b.mu.Unlock()
		b.cancel()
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
