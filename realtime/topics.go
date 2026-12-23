package realtime

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"log/slog"
	"reflect"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/realtimehook"
)

// Topics is a family of topics named by a key (ADR 0084): a room per id, the frames of one User,
// the activity of one Space, or one topic the code names, whose key is a constant ("lobby"). Each
// key is a topic of its own: the bites.Sockets that Subscribe added, the event streams that Events
// answered and the functions that Listen added, which one Publish to the key reaches on every
// instance. A key is held while it has one of them on this instance and dropped when its last one
// leaves, so a family of a million keys holds only those in use here, and the application keeps
// no map of topics. Publish to a key reaches its Sockets on every instance even when this one has
// none. It is made by NewTopics; the zero value is not usable and its methods return an error that
// says so. It must not be copied, and it is safe for concurrent use.
//
//	rooms := realtime.NewTopics[Frame]("room.", broker, realtime.TopicsOptions[Frame]{})
//	rooms.Subscribe(strconv.FormatInt(in.Room, 10), s) // in the socket's handler
//	rooms.Publish("7", frame)                                // anywhere
//
// A key is taken from what the handler knows (a path parameter its Input checked, the User a
// Provider gave), never from a message a client sent.
type Topics[Out any] struct {
	shards [topicShards]topicShard[Out]
	seed   maphash.Seed
	nkeys  atomic.Int64
	prefix string
	broker Broker // nil for the zero value
	local  bool   // broker is a *LocalBroker: Publish reaches the topic directly, with no encoding
	o      TopicsOptions[Out]
	codec  *payloadCodec
	// used looks once, at the first Socket or event reader, for a broker app.Manage was not given
	// (ADR 0079): NewTopics has no app to do it at Registration.
	used   coreapi.FirstUse
	gapLog atomic.Int64 // when a gap was last logged, in Unix nanoseconds, for a family with no GapNotice
	// failLog is when a subscription ended again after a retry was last logged, as gapLog.
	failLog atomic.Int64
	// skipBufs holds *skipBuf, the scratch a publish filters its Sockets into when one of them has a
	// SubscribeUnless function: the family's and not each key's, so a key does not carry the pool.
	skipBufs sync.Pool
}

// topicShards is how many parts the keys of a Topics are split into, each with its own lock.
const topicShards = 64

type topicShard[Out any] struct {
	mu sync.RWMutex
	m  map[string]*topicEntry[Out]
	_  [64 - 32]byte // avoid false sharing across shards
}

func (ts *Topics[Out]) shard(key string) *topicShard[Out] {
	return &ts.shards[maphash.String(ts.seed, key)&(topicShards-1)]
}

// logDue reports whether a line kept to one a second may be written now, and takes the second.
func (ts *Topics[Out]) logDue(last *atomic.Int64) bool {
	now, then := time.Now().UnixNano(), last.Load()
	return now-then >= int64(time.Second) && last.CompareAndSwap(then, now)
}

// topicEntry is one key of a Topics. pending counts the calls between taking the entry and adding
// their Socket, reader or function, so a topic that is empty for that moment is not dropped under
// them.
type topicEntry[Out any] struct {
	t       *topic[Out]
	pending int
}

// TopicsOptions are the settings of a Topics, given to NewTopics so that no message is delivered
// before them. The zero value is valid.
type TopicsOptions[Out any] struct {
	// Resolve is the function each instance runs on every message delivered to a key, before its
	// Sockets, readers and Listen functions get it: they get what it returns, and false drops the
	// message on this instance. It is given the key the message was published to. It is how a
	// family carries a reference: a message too large for the broker (Postgres takes under 8000
	// bytes) is published as its id, and each instance reads the full message from its database
	// here. It runs on the broker's delivery goroutine, one message after another, so its work must
	// be bounded (a query with a timeout); a panic in it is recovered, logged at Error with the
	// topic's name, and drops that message. When Out is a tagged union (ADR 0083), the reference
	// is best a variant marked with a readonly struct tag: it crosses the broker, Resolve turns it into a
	// variant a client is sent, and a message that still holds it after Resolve, or in a family
	// with no Resolve, is not sent to the Sockets and readers (a Warn names the topic and the
	// variant) while Listen functions get it. PublishLocal does not run it. Nil means a message is
	// delivered as it was published.
	Resolve func(key string, v Out) (Out, bool)
	// GapNotice is the message this instance sends, to every Socket, reader and Listen function of
	// a key it holds, when the broker reports that messages may have been lost (for Postgres, the
	// LISTEN connection dropped and came back), once the family is listening again: usually a
	// message that tells a client to reload its state, and the cue for a cache that Listens to
	// clear itself. It is also the last event a reader of Events gets when it fell too far behind
	// and is closed. It is called with the key, on the broker's goroutine, and must not block; a
	// panic in it is recovered and logged, and nothing is sent. Nil means a gap is logged at Warn,
	// one line a second at most whatever the number of keys, and a reader that fell behind gets a
	// comment only.
	GapNotice func(key string) Out
	// MaxPayload is the largest encoded message in bytes, checked on Publish and on what arrives.
	// Zero means 1 MiB, whatever the Broker accepts: a Broker with a lower limit of its own says so
	// in the *PayloadError of the Publish that goes over it. A family on a LocalBroker encodes
	// nothing and does not check it. Whatever the Broker, a message is also bounded by the app's
	// Limits.SendQueue, the most bytes a Socket or a reader may have waiting (see Publish).
	MaxPayload int
	// Log receives what happens to a message in silence otherwise: one that did not decode, one
	// over MaxPayload, a gap, a reader closed for falling behind. Nil means slog.Default().
	Log *slog.Logger
	// MaxKeys is the most keys the family holds at once on this instance, each a topic in memory:
	// 1,000,000 when zero, a judgement and not a measurement. A Subscribe, SubscribeUnless or
	// Listen that would make a key past it returns an error wrapping ErrTooManyKeys and adds
	// nothing; an Events that would fails when its stream starts, and the client is answered 503.
	// A key already held is always joined. Negative panics.
	MaxKeys int
	// MaxKeysPerSocket is the most topics one Socket is in at once, counted over every family it
	// subscribed to: 256 when zero, a judgement and not a measurement. A Subscribe that would
	// take a Socket past it returns an error wrapping ErrTooManyKeys and adds nothing; a key the
	// Socket is in already is not counted again. Return the error from the handler and the
	// upgrade is refused; a Socket that subscribes from a message should close itself with it.
	// Negative panics. Concurrent Subscribes of one Socket may pass it by a few.
	MaxKeysPerSocket int
}

const (
	defaultMaxKeys          = 1_000_000
	defaultMaxKeysPerSocket = 256
)

// ErrTooManyKeys is wrapped by the error of a Subscribe, SubscribeUnless or Listen that would pass
// TopicsOptions.MaxKeys or MaxKeysPerSocket. The stream of an Events ends with it when it would
// pass MaxKeys: Events itself returns no error for it, since a reader holds its key from the moment
// the stream starts. Keys made from what a client sends let one Socket subscribe without end, so
// the bounds are on by default; test for it with errors.Is. A handler that returns it answers 503,
// and so does the stream, which has sent nothing yet.
var ErrTooManyKeys error = keysError{}

// keysError is the type of ErrTooManyKeys: an error that states its HTTP answer (bites.HasStatus),
// whose message tells a client nothing of the keys or the limit.
type keysError struct{}

func (keysError) Error() string                 { return "realtime: too many topic keys" }
func (keysError) HTTPError() *bites.StatusError { return errKeysAnswer }

// errKeysAnswer is made once, so stating it allocates nothing.
var errKeysAnswer = bites.ServiceUnavailable("too many realtime topics are open: try again later")

// NewTopics returns a Topics whose key k is the broker name prefix+k on every instance, so every
// instance must use the same prefix and Out type, and the prefix must not begin another name the
// broker carries. broker is NewLocalBroker() for an application of one process. It panics with a
// *bites.RegistrationError, naming the line, when prefix is empty, broker is nil, Out cannot be
// encoded as JSON, MaxPayload, MaxKeys or MaxKeysPerSocket is negative, or the broker is a
// PrefixRegistry that already holds a prefix that begins prefix or is begun by it: make each
// family once. A key the broker does not accept is the error of the Subscribe, Events, Listen or
// Publish that names it.
func NewTopics[Out any](prefix string, broker Broker, o TopicsOptions[Out]) *Topics[Out] {
	label := "realtime.NewTopics"
	if prefix != "" {
		label += fmt.Sprintf(" %q", prefix)
	}
	switch {
	case prefix == "":
		refuse(label, "the prefix is empty: give the start every instance puts before a key, such as \"room.\", so the names of this family are not those of another")
	case broker == nil:
		refuse(label, "the broker is nil: give the Broker this family publishes through, realtime.NewLocalBroker() for an application of one process")
	case o.MaxPayload < 0:
		refuse(label, "MaxPayload is %d, which is not a limit: give a positive number of bytes, or zero for 1 MiB", o.MaxPayload)
	case o.MaxKeys < 0:
		refuse(label, "MaxKeys is %d, which is not a limit: give a positive number of keys, or zero for 1,000,000", o.MaxKeys)
	case o.MaxKeysPerSocket < 0:
		refuse(label, "MaxKeysPerSocket is %d, which is not a limit: give a positive number of keys, or zero for 256", o.MaxKeysPerSocket)
	}
	pc, err := payloadCodecOf(reflect.TypeFor[Out]())
	if err != nil {
		refuse(label, "%v", err)
	}
	if o.MaxPayload == 0 {
		o.MaxPayload = defaultMaxPayload
	}
	if o.MaxKeys == 0 {
		o.MaxKeys = defaultMaxKeys
	}
	if o.MaxKeysPerSocket == 0 {
		o.MaxKeysPerSocket = defaultMaxKeysPerSocket
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	// Last, so a family refused for another reason holds no prefix.
	if r, ok := broker.(PrefixRegistry); ok {
		if err := r.ReservePrefix(prefix); err != nil {
			refuse(label, "%v", err)
		}
	}
	_, local := broker.(*LocalBroker)
	return &Topics[Out]{seed: maphash.MakeSeed(), prefix: prefix, broker: broker, local: local, o: o, codec: pc}
}

// errZeroTopics is the error of every method of a Topics that NewTopics did not make.
var errZeroTopics = errors.New("realtime: this Topics was not made by NewTopics: make it with realtime.NewTopics(prefix, broker, options), with realtime.NewLocalBroker() for an application of one process")

// looked holds the broker to app.Manage, at a use that has a context of an app. A LocalBroker has
// nothing to run, check or close, so it is not looked at (ADR 0079).
func (ts *Topics[Out]) looked(ctx context.Context) {
	if !ts.local {
		ts.used.Check(ctx, ts.broker, "realtime.NewTopics: Broker")
	}
}

// check returns why key cannot name a topic of the family, or nil.
func (ts *Topics[Out]) check(key string) error {
	if ts == nil || ts.broker == nil {
		return errZeroTopics
	}
	if key == "" {
		return fmt.Errorf("realtime: Topics %q: the key is empty: give the id the topic is for, such as a room's, or a constant such as \"lobby\"", ts.prefix)
	}
	if ts.local {
		return nil // a LocalBroker carries any name that is not empty
	}
	if err := ts.broker.Accepts(ts.prefix + key); err != nil {
		return fmt.Errorf("realtime: Topics %q: the broker does not carry the key %q: %w", ts.prefix, key, err)
	}
	return nil
}

// hold makes the topic of key if it has none and calls add with it, the topic kept from being
// dropped until add has run.
func (ts *Topics[Out]) hold(key string, add func(t *topic[Out])) error {
	if err := ts.check(key); err != nil {
		return err
	}
	sh := ts.shard(key)
	sh.mu.Lock()
	e := sh.m[key]
	if e == nil {
		for {
			cur := ts.nkeys.Load()
			if cur >= int64(ts.o.MaxKeys) {
				sh.mu.Unlock()
				return fmt.Errorf("%w: Topics %q already holds %d keys, which is TopicsOptions.MaxKeys: a key made from what a client sends lets it make topics without end, so bound what the key can be (a room id the handler checked), or raise MaxKeys", ErrTooManyKeys, ts.prefix, cur)
			}
			if ts.nkeys.CompareAndSwap(cur, cur+1) {
				break
			}
		}
		e = ts.entry(sh, key)
	}
	e.pending++
	sh.mu.Unlock()
	// Outside the shard's lock: a Socket that has ended leaves its topic at once, and leaving
	// takes that lock to drop the topic.
	add(e.t)
	sh.mu.Lock()
	e.pending--
	ts.dropIfEmpty(sh, key, e)
	sh.mu.Unlock()
	return nil
}

// entry makes the topic of key; the caller holds sh.mu and has reserved a slot in ts.nkeys.
func (ts *Topics[Out]) entry(sh *topicShard[Out], key string) *topicEntry[Out] {
	t := &topic[Out]{ts: ts, key: key, name: ts.prefix + key}
	e := &topicEntry[Out]{t: t}
	t.onEmpty = func() {
		sh.mu.Lock()
		ts.dropIfEmpty(sh, key, e)
		sh.mu.Unlock()
	}
	if sh.m == nil {
		sh.m = map[string]*topicEntry[Out]{}
	}
	sh.m[key] = e
	return e
}

// dropIfEmpty forgets the topic of key when nothing is in it or joining it; the caller holds sh.mu.
func (ts *Topics[Out]) dropIfEmpty(sh *topicShard[Out], key string, e *topicEntry[Out]) {
	if sh.m[key] == e && e.pending == 0 && e.t.count() == 0 {
		delete(sh.m, key)
		ts.nkeys.Add(-1)
		if len(sh.m) == 0 {
			sh.m = nil // a map does not shrink: an empty shard gives back what its busiest moment took
		}
	}
}

// lookup is the topic of key on this instance, or nil.
func (ts *Topics[Out]) lookup(key string) *topic[Out] {
	if ts == nil || ts.broker == nil {
		return nil
	}
	sh := ts.shard(key)
	sh.mu.RLock()
	e := sh.m[key]
	sh.mu.RUnlock()
	if e == nil {
		return nil
	}
	return e.t
}

// Subscribe adds s to the topic of key, every message of it reaching s; the topic is made if this
// is its first subscriber. Subscribing twice, or a Socket that never opened or has closed, does
// nothing, and subscribing a Socket that SubscribeUnless added takes its function away. A Socket
// leaves every key it is in when it closes. It returns an error, and subscribes nothing, for an
// empty key, for one the broker does not carry, and on a Topics NewTopics did not make: return it
// from the handler and the upgrade is refused.
func (ts *Topics[Out]) Subscribe(key string, s *bites.Socket[Out]) error {
	return ts.subscribe(key, s, nil)
}

// SubscribeUnless adds s to the topic of key with a function that decides, for each message,
// whether s is left out: skip returns true and s does not get that message, which the others still
// get. It is for what differs from one Socket to the next on a key they share, such as the people
// a User muted or blocked: skip reads the User's current state, so muting needs no new
// subscription. The message is still encoded and framed once for every Socket that gets it.
//
// skip runs for each message on the goroutine that delivers (the broker's), outside the topic's
// lock, so it must be quick and must not block; it must not change v. A panic in skip is recovered
// and logged at Error, and s does not get that message: a filter that fails leaves the Socket out
// rather than letting through what it was meant to hold back. Calling it again replaces the
// function, and Subscribe takes it away. It returns Subscribe's errors, and panics when skip is
// nil: use Subscribe.
func (ts *Topics[Out]) SubscribeUnless(key string, s *bites.Socket[Out], skip func(v Out) bool) error {
	if skip == nil {
		panic("realtime: Topics.SubscribeUnless: skip is nil: give the function that leaves this socket out of a message, or use Subscribe for every message")
	}
	return ts.subscribe(key, s, skip)
}

func (ts *Topics[Out]) subscribe(key string, s *bites.Socket[Out], skip func(Out) bool) error {
	if err := ts.check(key); err != nil {
		return err
	}
	c := realtimehook.SocketOf(s)
	if c == nil {
		return nil // a Socket that never opened has nothing to deliver to
	}
	ts.looked(s.Context())
	if n := c.W.Joined(); n >= ts.o.MaxKeysPerSocket {
		if t := ts.lookup(key); t == nil || !t.has(c) {
			return fmt.Errorf("%w: this Socket is in %d topics, which is TopicsOptions.MaxKeysPerSocket of Topics %q: a key made from what a client sends lets one Socket subscribe without end, so bound what the keys can be, or raise MaxKeysPerSocket", ErrTooManyKeys, n, ts.prefix)
		}
	}
	return ts.hold(key, func(t *topic[Out]) { t.subscribe(c, skip) })
}

// Unsubscribe removes s from the topic of key; the topic is dropped when s was its last subscriber.
func (ts *Topics[Out]) Unsubscribe(key string, s *bites.Socket[Out]) {
	c := realtimehook.SocketOf(s)
	if c == nil {
		return
	}
	if t := ts.lookup(key); t != nil {
		t.unsubscribe(c) // leaving drops the topic, which takes the family's lock
	}
}

// Listen calls fn with every message the topic of key delivers, until the stop it returns is
// called: every message the broker delivers from any instance, this one's included, after
// Resolve, and the GapNotice of a gap. It is how the server's own code hears one key without a
// Socket, as a cache that drops its entry on every instance when one of them publishes its key.
// The topic of key is held while fn listens, as it is for a Socket.
//
// fn runs on the goroutine that delivers and must not block: the broker's, one message after
// another, so a slow fn holds back every later message of the key on this instance (on a
// LocalBroker it is the goroutine that called Publish, so two Publish calls at once call fn at
// once). Every function, Socket and reader gets the same value, so fn must not change what a
// slice or map in it holds. A panic in fn is recovered and logged at Error with the topic's name,
// and the next message still reaches it. stop may be called more than once and from any
// goroutine, fn included; a message being delivered while stop runs may still reach fn, and none
// that is delivered after it returns does. Listen returns Subscribe's errors, and listens to
// nothing, and panics when fn is nil.
func (ts *Topics[Out]) Listen(key string, fn func(Out)) (stop func(), err error) {
	if fn == nil {
		panic("realtime: Topics.Listen: fn is nil: give the function that receives each message of the key")
	}
	err = ts.hold(key, func(t *topic[Out]) { stop = t.listen(fn) })
	return stop, err
}

// Publish sends v to the Sockets, readers and functions of key on every instance, this one's
// included, whether or not any has one: through the broker, so it returns what the broker says (it
// may block for the broker's round trip, bounded by the broker's own timeout), and a message
// published here and by another instance arrives in one order everywhere (ADR 0081). On a
// LocalBroker it reaches this instance's Sockets of key at once, Resolve run on it, and never
// blocks: a Socket whose queue is full is closed (ADR 0037) and does not hold the others. Calls at
// once from many goroutines reach every Socket and reader of the key in one order there too, and
// the functions of Listen at once. A key with none anywhere is no error. Neither is a message that still holds a server-only variant after
// Resolve, whichever the Broker: no Socket or reader is sent it, a Warn names the topic and the
// variant, and the functions of Listen get it. It returns an error for an empty key, for one the broker does not
// carry, on a Topics NewTopics did not make, and the encoding's: a *PayloadError over MaxPayload,
// and an error wrapping ErrBrokerDown or ErrBrokerClosed that a handler returns as a 503.
//
// A message larger than Limits.SendQueue, as the frame or event a Socket or reader is sent and
// before compression, reaches no Socket and no reader, and closes none. On a LocalBroker Publish
// returns a *PayloadError and nobody gets it. Through another Broker, Publish has returned when an
// instance finds it: that instance logs a Warn with the size and the limit, and its functions of
// Listen get the message.
func (ts *Topics[Out]) Publish(key string, v Out) error {
	// A key held here was checked when it was made, and its topic knows its name: publishing to
	// it costs no check and no concatenation.
	t := ts.lookup(key)
	if t == nil {
		if err := ts.check(key); err != nil {
			return err
		}
	}
	if ts.local {
		if t == nil {
			return nil
		}
		v, ok := t.resolve(v)
		if !ok {
			return nil
		}
		err := t.publishLocal(v)
		if err != nil {
			// Other Brokers answer nil for this and say it where they deliver (deliverValue), so
			// development and production behave alike. errors.As only now: its target escapes.
			var so *jsoncodec.ServerOnlyError
			if errors.As(err, &so) {
				t.warnServerOnly(so)
				return nil
			}
		}
		return err
	}
	var name string
	if t != nil {
		name = t.name
	} else {
		name = ts.prefix + key
	}
	return publishThrough(ts.broker, name, ts.o.MaxPayload, ts.codec.enc, noescapeP(unsafe.Pointer(&v)))
}

// PublishLocal sends v to this instance's Sockets, readers and functions of key only, never
// through the broker and without Resolve, with Publish's guarantees of one frame and no blocking.
// It is for a message about this instance. A key with none here is no error; an empty key, or one
// the broker does not carry, is Publish's error, and a message over Limits.SendQueue is its
// *PayloadError, whatever the Broker.
func (ts *Topics[Out]) PublishLocal(key string, v Out) error {
	if ts == nil || ts.broker == nil {
		return errZeroTopics
	}
	if t := ts.lookup(key); t != nil {
		return t.publishLocal(v)
	}
	return ts.check(key) // a key nothing can be in is an error, as it is for Publish
}

// Len is the number of Sockets of key on this instance; readers and functions are not counted, and
// neither are the Sockets other instances hold. Who is in a room is the application's own table,
// written when a Socket joins and in its OnClose.
func (ts *Topics[Out]) Len(key string) int {
	if t := ts.lookup(key); t != nil {
		return t.len()
	}
	return 0
}

// Keys is the number of keys held on this instance, each a topic in memory.
func (ts *Topics[Out]) Keys() int {
	if ts == nil {
		return 0
	}
	return int(ts.nkeys.Load())
}
