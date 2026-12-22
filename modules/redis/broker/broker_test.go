package broker_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/redis/broker"
	"github.com/nevindra/bites/realtime"
	"github.com/redis/go-redis/v9"
)

// redisURL is the Redis or Valkey the integration tests use. They are skipped without it, with a
// message naming the variable, so a run with no server says what it left out.
func redisURL(t testing.TB) string {
	t.Helper()
	u := os.Getenv("BITES_REDIS_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_REDIS_URL names no Redis or Valkey, so this test that needs one is skipped; for example BITES_REDIS_URL=redis://127.0.0.1:56379/0")
		}
		t.Skip("BITES_REDIS_URL names no Redis or Valkey, so this test that needs one is skipped; for example BITES_REDIS_URL=redis://127.0.0.1:56379/0")
	}
	return u
}

// newClient returns a client of the test server, or of addr when it is given (a proxy in front of
// it), closed at the end of the test. ContextTimeoutEnabled is on, as the package's examples have it.
func newClient(t testing.TB, addr string) *redis.Client {
	t.Helper()
	o, err := redis.ParseURL(redisURL(t))
	if err != nil {
		t.Fatal(err)
	}
	if addr != "" {
		o.Addr = addr
	}
	o.ContextTimeoutEnabled = true
	c := redis.NewClient(o)
	t.Cleanup(func() { c.Close() })
	return c
}

// unreachable is a client of a port nothing listens on.
func unreachable(t testing.TB) *redis.Client {
	c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() { c.Close() })
	return c
}

// logBuf is a log destination safe for the goroutines of the tests.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }
func (l *logBuf) logger() *slog.Logger        { return slog.New(slog.NewTextHandler(l, nil)) }

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

var seq atomic.Int32

// prefixFor is a prefix of its own to the test, so tests that share a server do not hear each
// other; the Brokers of one instance set pass the same one.
func prefixFor(testing.TB) string { return fmt.Sprintf("t_rb_%d_%d", os.Getpid(), seq.Add(1)) }

// newBroker returns a started Broker on client, with the short backoff the tests need, once its
// subscription is confirmed.
func newBroker(t testing.TB, client redis.UniversalClient, prefix string, o broker.Options) *broker.Broker {
	t.Helper()
	o.Prefix = prefix
	if o.MinBackoff == 0 {
		o.MinBackoff, o.MaxBackoff = 20*time.Millisecond, 100*time.Millisecond
	}
	if o.Log == nil {
		o.Log = quiet
	}
	b := broker.NewWith(client, o)
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })
	waitFor(t, "the broker to subscribe", b.Ready)
	return b
}

func waitFor(t testing.TB, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// proxy is a TCP forwarder in front of Redis that a test can cut, to make a client lose its
// connections without touching the server, and hold cut to keep it down.
type proxy struct {
	ln      net.Listener
	target  string
	mu      sync.Mutex
	conns   []net.Conn
	paused  bool
	stalled atomic.Bool // bytes are read and dropped, and nothing is closed
	// splitAt, when positive, makes the next read from the server be forwarded in two parts: its
	// first splitAt bytes, then the rest after holdFor, so a reply is cut by a quiet period.
	splitAt atomic.Int64
	holdFor time.Duration
}

func newProxy(t *testing.T) *proxy {
	t.Helper()
	o, err := redis.ParseURL(redisURL(t))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln, target: o.Addr}
	t.Cleanup(func() { ln.Close(); p.cut(false) })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			if p.paused {
				p.mu.Unlock()
				c.Close()
				continue
			}
			s, err := net.Dial("tcp", p.target)
			if err != nil {
				p.mu.Unlock()
				c.Close()
				continue
			}
			p.conns = append(p.conns, c, s)
			p.mu.Unlock()
			go p.pump(s, c, false)
			go p.pump(c, s, true)
		}
	}()
	return p
}

// pump copies src to dst until either closes, dropping what it reads while the proxy is stalled.
func (p *proxy) pump(dst, src net.Conn, fromServer bool) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if at := int(p.splitAt.Load()); fromServer && at > 0 && n > at && !p.stalled.Load() {
			p.splitAt.Store(0)
			if _, werr := dst.Write(buf[:at]); werr != nil {
				break
			}
			time.Sleep(p.holdFor)
			if _, werr := dst.Write(buf[at:n]); werr != nil {
				break
			}
			continue
		}
		if n > 0 && !p.stalled.Load() {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	dst.Close()
	src.Close()
}

func (p *proxy) addr() string { return p.ln.Addr().String() }

// cut closes every connection through the proxy; hold also refuses new ones until resume.
func (p *proxy) cut(hold bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paused = hold
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

func (p *proxy) resume() { p.mu.Lock(); p.paused = false; p.mu.Unlock() }

type line struct {
	Text string `json:"text"`
}

// ---- no server needed

func TestNewRefusesAClientOrAnOptionThatCannotWorkNamingTheLine(t *testing.T) {
	ok := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	defer ok.Close()
	var nilClient *redis.Client
	ring := redis.NewRing(&redis.RingOptions{Addrs: map[string]string{"a": "127.0.0.1:1"}})
	defer ring.Close()
	for name, tc := range map[string]struct {
		c    redis.UniversalClient
		o    broker.Options
		want string
	}{
		"no client":        {nil, broker.Options{}, `redis/broker.NewWith: client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})`},
		"a nil pointer":    {nilClient, broker.Options{}, "client is nil"},
		"a ring":           {ring, broker.Options{}, "client is a *redis.Ring, which sends a PUBLISH to the shard of its channel and the pattern subscription to the shard of the pattern"},
		"long prefix":      {ok, broker.Options{Prefix: strings.Repeat("p", 65)}, "is 65 bytes, over 64"},
		"colon prefix":     {ok, broker.Options{Prefix: "myapp:rt"}, `Prefix "myapp:rt" has ":" at byte 5, which the Broker puts between the prefix and the name`},
		"glob prefix":      {ok, broker.Options{Prefix: "app*"}, `has '*' at byte 3, which the pattern subscription "app*:*" would read as a glob`},
		"bracket prefix":   {ok, broker.Options{Prefix: "a[b]"}, "would read as a glob"},
		"backslash prefix": {ok, broker.Options{Prefix: `a\b`}, "would read as a glob"},
		"question prefix":  {ok, broker.Options{Prefix: "a?"}, "would read as a glob"},
		"space prefix":     {ok, broker.Options{Prefix: "my app"}, "has a space or control character"},
		"utf8 prefix":      {ok, broker.Options{Prefix: "a\xff"}, "is not valid UTF-8"},
		"negative payload": {ok, broker.Options{MaxPayload: -1}, "MaxPayload is -1: give a positive number of bytes, or zero for 1048576"},
		"huge payload":     {ok, broker.Options{MaxPayload: 512<<20 + 1}, "over the 536870912 bytes Redis accepts in a message"},
		"backoff":          {ok, broker.Options{MinBackoff: time.Second, MaxBackoff: time.Millisecond}, "MaxBackoff 1ms is below MinBackoff 1s"},
		"negative":         {ok, broker.Options{KeepAlive: -1}, "a duration is negative"},
	} {
		func() {
			defer func() {
				r, _ := recover().(string)
				if !strings.Contains(r, tc.want) || !strings.Contains(r, "\n\tregistered at broker_test.go:") {
					t.Errorf("%s: panic %q, want %q and the line", name, r, tc.want)
				}
			}()
			broker.NewWith(tc.c, tc.o)
		}()
	}
	defer func() {
		r, _ := recover().(string)
		if !strings.HasPrefix(r, "redis/broker.New: client is nil") || !strings.Contains(r, "registered at broker_test.go:") {
			t.Errorf("New(nil) panicked %q, want it to name New and the line", r)
		}
	}()
	broker.New(nil)
}

func TestANameIsRefusedOnlyWhenItIsNotTextAndNeverEscaped(t *testing.T) {
	b := broker.New(unreachable(t))
	defer b.Close()
	for name, want := range map[string]string{
		"":                       "the name is empty",
		"a\nb":                   "control character",
		"a\x00b":                 "control character",
		"a\tb":                   "control character",
		strings.Repeat("n", 256): "256 bytes, over 255",
		"bad\xffname":            "not valid UTF-8",
	} {
		err := b.Accepts(name)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Accepts(%q) = %v, want it to say %q", name, err, want)
		}
	}
	for _, name := range []string{"room.7", "room.*", "a b", "user:42", "a..b", "café.1", "k.a@b.com", strings.Repeat("n", 255), "[x]?"} {
		if err := b.Accepts(name); err != nil {
			t.Errorf("Accepts(%q) = %v, want nil: a channel carries any text", name, err)
		}
	}
}

func TestAPublishWithNoServerIsErrBrokerDownAndAClosedBrokerIsErrClosed(t *testing.T) {
	b := broker.New(unreachable(t))
	err := b.Publish(context.Background(), "room.1", []byte(`"x"`))
	if !errors.Is(err, realtime.ErrBrokerDown) || errors.Is(err, realtime.ErrBrokerClosed) || !strings.Contains(err.Error(), `redis/broker: PUBLISH "room.1"`) {
		t.Fatalf("a Publish to a server that is not there returned %v, want realtime.ErrBrokerDown naming the name", err)
	}
	failed := make(chan error, 2)
	b.Subscribe("room.1", realtime.Subscriber{Deliver: func([]byte) {}, Fail: func(err error) { failed <- err }})
	b.Close()
	select {
	case err := <-failed:
		if !errors.Is(err, broker.ErrClosed) || !errors.Is(err, realtime.ErrBrokerClosed) {
			t.Fatalf("Fail was given %v, want ErrClosed, which is realtime.ErrBrokerClosed", err)
		}
	default:
		t.Fatal("Close ended a subscription without calling its Fail")
	}
	if err := b.Publish(context.Background(), "n", []byte(`"x"`)); !errors.Is(err, broker.ErrClosed) || !errors.Is(err, realtime.ErrBrokerClosed) {
		t.Fatalf("Publish after Close is %v, want ErrClosed wrapping realtime.ErrBrokerClosed", err)
	}
	b.Subscribe("room.2", realtime.Subscriber{Deliver: func([]byte) {}, Fail: func(err error) { failed <- err }})
	select {
	case err := <-failed:
		if !errors.Is(err, realtime.ErrBrokerClosed) {
			t.Fatalf("a Subscribe after Close was told %v", err)
		}
	default:
		t.Fatal("a Subscribe on a closed Broker returned a subscription that is silently dead: Fail was not called")
	}
}

func TestAPublishWhoseCallerGaveUpIsTheCallersErrorAndNotABrokerThatIsDown(t *testing.T) {
	b := broker.New(unreachable(t))
	defer b.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := b.Publish(ctx, "room.1", []byte(`1`))
	if !errors.Is(err, context.Canceled) || errors.Is(err, realtime.ErrBrokerDown) {
		t.Fatalf("a Publish with a cancelled context returned %v, want context.Canceled and not ErrBrokerDown", err)
	}
}

func TestAPayloadOverMaxPayloadIsAPayloadErrorNamingTheLimitAndSendsNothing(t *testing.T) {
	b := broker.NewWith(unreachable(t), broker.Options{MaxPayload: 10})
	defer b.Close()
	var pe *realtime.PayloadError
	err := b.Publish(context.Background(), "room.1", bytes.Repeat([]byte("x"), 11))
	if !errors.As(err, &pe) || pe.Name != "room.1" || pe.Size != 11 || pe.Limit != 10 {
		t.Fatalf("a payload one byte over returned %#v, want a *realtime.PayloadError with Limit 10", err)
	}
	if !strings.Contains(err.Error(), "publish a reference") {
		t.Fatalf("the error does not say what to do: %v", err)
	}
	d := broker.New(unreachable(t))
	defer d.Close()
	err = d.Publish(context.Background(), "room.1", make([]byte, broker.DefaultMaxPayload+1))
	if !errors.As(err, &pe) || pe.Limit != 1<<20 {
		t.Fatalf("the default limit is not 1 MiB: %v", err)
	}
}

func TestAServerThatIsNotThereIsRetriedWithTheErrorAndThePauseLoggedAndTheBrokerIsNotReady(t *testing.T) {
	var logs logBuf
	b := broker.NewWith(unreachable(t), broker.Options{MinBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, Log: logs.logger()})
	go b.Run(context.Background())
	defer b.Close()
	waitFor(t, "two retries to be logged", func() bool { return strings.Count(logs.String(), "retry_in") >= 2 })
	if !strings.Contains(logs.String(), "the subscription connection to Redis ended, retrying") || !strings.Contains(logs.String(), "connection refused") {
		t.Fatalf("the log does not say what failed and that it retries:\n%s", logs.String())
	}
	if b.Ready() {
		t.Fatal("a Broker whose subscription never was confirmed is ready")
	}
}

func TestACloseStopsRunAndEverythingAfterItIsRefused(t *testing.T) {
	b := broker.New(unreachable(t))
	ran := make(chan error, 1)
	go func() { ran <- b.Run(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ran:
		if err != nil {
			t.Fatalf("Run returned %v after Close, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Close")
	}
	if err := b.Close(); err != nil {
		t.Fatalf("a second Close returned %v", err)
	}
	late := broker.New(unreachable(t))
	late.Close()
	if err := late.Run(context.Background()); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("Run after Close returned %v", err)
	}
}

func TestARunCalledTwiceReturnsAnErrorNamingTheFix(t *testing.T) {
	b := broker.New(unreachable(t))
	defer b.Close()
	go b.Run(context.Background())
	time.Sleep(20 * time.Millisecond)
	if err := b.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "one Broker has one subscription connection") {
		t.Fatalf("a second Run returned %v", err)
	}
}

func TestSocketOwnersRefuseABrokerNameItDoesNotCarry(t *testing.T) {
	b := broker.New(unreachable(t))
	defer b.Close()
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(fmt.Sprint(r), "the broker does not carry this name: the name has a control character") {
			t.Fatalf("panic %v", r)
		}
	}()
	realtime.NewSocketOwners("room.\n", b, realtime.SocketOwnersOptions{})
}

func TestTheBrokerIsAComponentWithRunReadyAndCloseAndNothingElse(t *testing.T) {
	var b any = broker.New(unreachable(t))
	if _, ok := b.(bites.Runner); !ok {
		t.Error("the Broker has no Run")
	}
	if r, ok := b.(bites.Readier); !ok || r.Ready() {
		t.Errorf("a Broker that never subscribed: Readier %v, Ready %v, want the facet and false", ok, ok && r.Ready())
	}
	if _, ok := b.(io.Closer); !ok {
		t.Error("the Broker has no Close")
	}
	if _, ok := b.(interface{ Listening() bool }); ok {
		t.Error("the Broker has Listening, which Ready replaced")
	}
}

func TestAModuleImportsOnlyTheExportedCore(t *testing.T) {
	src, err := os.ReadFile("broker.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "bites/internal") {
		t.Errorf("broker.go imports the core's internal packages")
	}
}

// ---- against a real Redis or Valkey

func TestTheBrokerKeepsTheContractOfEveryBroker(t *testing.T) {
	c := newClient(t, "")
	bitetest.TestBroker(t, bitetest.BrokerSuite{
		New: func(t *testing.T) (realtime.Broker, realtime.Broker) {
			p := prefixFor(t)
			return newBroker(t, c, p, broker.Options{}), newBroker(t, c, p, broker.Options{})
		},
		Name:       "conformance.topic",
		Refused:    []string{"", "a\nb", "a\x00b", strings.Repeat("n", 256), "bad\xffname"},
		MaxPayload: broker.DefaultMaxPayload,
		Unstarted: func(t *testing.T) realtime.Broker {
			return broker.NewWith(c, broker.Options{Prefix: prefixFor(t), Log: quiet})
		},
		Deny: func(t *testing.T) (realtime.Broker, func(), func()) {
			client, deny, allow := aclClient(t, c)
			return newBroker(t, client, prefixFor(t), broker.Options{}), deny, allow
		},
	})
}

// aclClient returns a client of a Redis user of its own, made with admin and removed at the end of
// the test, with deny, which takes every channel from it (Redis then closes its subscription and
// refuses the next PSUBSCRIBE with NOPERM), and allow, which gives them back.
func aclClient(t *testing.T, admin *redis.Client) (client *redis.Client, deny, allow func()) {
	t.Helper()
	ctx := context.Background()
	user := prefixFor(t) + "_user"
	acl := func(rules ...any) {
		t.Helper()
		if err := admin.Do(ctx, append([]any{"ACL", "SETUSER", user}, rules...)...).Err(); err != nil {
			t.Fatalf("ACL SETUSER, which this test needs the user of BITES_REDIS_URL to be allowed: %v", err)
		}
	}
	acl("reset", "on", ">pw", "~*", "&*", "+@all")
	t.Cleanup(func() { admin.Do(ctx, "ACL", "DELUSER", user) })
	o, err := redis.ParseURL(redisURL(t))
	if err != nil {
		t.Fatal(err)
	}
	o.Username, o.Password = user, "pw"
	client = redis.NewClient(o)
	t.Cleanup(func() { client.Close() })
	return client, func() { acl("resetchannels") }, func() { acl("&*") }
}

func TestARefusedSubscriptionIsLoggedAtErrorNamingThePatternAndWhatToGive(t *testing.T) {
	client, deny, allow := aclClient(t, newClient(t, ""))
	deny()
	p := prefixFor(t)
	logs := &logBuf{}
	b := broker.NewWith(client, broker.Options{Prefix: p, Log: logs.logger(), MinBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond})
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })
	waitFor(t, "the refusal to be logged", func() bool {
		got := logs.String()
		return strings.Contains(got, "level=ERROR") && strings.Contains(got, "NOPERM")
	})
	if b.Ready() {
		t.Fatal("Ready while Redis refuses the subscription")
	}
	var got error
	b.Subscribe("room.1", realtime.Subscriber{Fail: func(err error) { got = err }})
	if !errors.Is(got, realtime.ErrBrokerDown) || !strings.Contains(got.Error(), "&"+p+":*") {
		t.Fatalf("Fail of a Subscribe on a refused Broker: %v, want ErrBrokerDown naming the pattern to permit", got)
	}
	allow()
	waitFor(t, "the broker to subscribe once permitted", b.Ready)
}

func TestAFamilyWhosePrefixOverlapsAnotherOnTheSameBrokerIsRefused(t *testing.T) {
	b := broker.New(unreachable(t))
	defer b.Close()
	realtime.NewTopics[string]("room.lobby.", b, realtime.TopicsOptions[string]{})
	realtime.NewTopics[string]("chat.", b, realtime.TopicsOptions[string]{})
	defer func() {
		r, _ := recover().(*bites.RegistrationError)
		if r == nil || !strings.Contains(r.Error(), `the prefix "room." and the prefix "room.lobby." of another Topics on this Broker`) {
			t.Fatalf("panic %v, want a refusal naming both prefixes", r)
		}
	}()
	realtime.NewTopics[string]("room.", b, realtime.TopicsOptions[string]{})
}

func TestANameIsTheChannelUnderThePrefixAndInstancesOfOtherPrefixesNeverHearIt(t *testing.T) {
	c := newClient(t, "")
	p := prefixFor(t)
	a := newBroker(t, c, p, broker.Options{})
	other := newBroker(t, c, prefixFor(t), broker.Options{})
	ctx := context.Background()
	raw := c.PSubscribe(ctx, p+":*")
	defer raw.Close()
	exact := c.Subscribe(ctx, p+":room.7")
	defer exact.Close()
	for _, ps := range []*redis.PubSub{raw, exact} {
		if _, err := ps.Receive(ctx); err != nil { // the confirmation
			t.Fatal(err)
		}
	}
	heardByOther := make(chan []byte, 1)
	other.Subscribe("room.7", realtime.Subscriber{Deliver: func(b []byte) { heardByOther <- b }})
	if err := a.Publish(ctx, "room.7", []byte(`"hi"`)); err != nil {
		t.Fatal(err)
	}
	for _, ps := range []*redis.PubSub{raw, exact} {
		m, err := ps.ReceiveMessage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if m.Channel != p+":room.7" || m.Payload != `"hi"` {
			t.Fatalf("the channel was %q with %q, want %q: the name under the prefix, unchanged", m.Channel, m.Payload, p+":room.7")
		}
	}
	select {
	case b := <-heardByOther:
		t.Fatalf("an instance of another prefix heard %q", b)
	case <-time.After(150 * time.Millisecond):
	}
	// And what a plain client publishes under the prefix reaches a Broker's subscription.
	got := make(chan string, 1)
	a.Subscribe("raw.in", realtime.Subscriber{Deliver: func(b []byte) { got <- string(b) }})
	if err := c.Publish(ctx, p+":raw.in", "1").Err(); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		if s != "1" {
			t.Fatalf("heard %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the subscription did not hear a plain client")
	}
}

func TestAPublishBeforeRunReachesThePeersAndTheOwnSubscriptionIsToldItsGap(t *testing.T) {
	c := newClient(t, "")
	p := prefixFor(t)
	peer := newBroker(t, c, p, broker.Options{})
	heard := make(chan string, 1)
	peer.Subscribe("n", realtime.Subscriber{Deliver: func(x []byte) { heard <- string(x) }})
	b := broker.NewWith(c, broker.Options{Prefix: p, Log: quiet})
	t.Cleanup(func() { b.Close() })
	var gaps atomic.Int32
	b.Subscribe("n", realtime.Subscriber{Deliver: func([]byte) {}, Gap: func() { gaps.Add(1) }})
	if err := b.Publish(context.Background(), "n", []byte(`"early"`)); err != nil {
		t.Fatalf("a Publish before Run returned %v, want it sent on the client's pool", err)
	}
	if got := <-heard; got != `"early"` {
		t.Fatalf("the peer heard %q", got)
	}
	go b.Run(context.Background())
	waitFor(t, "the gap of the subscription made before Run", func() bool { return gaps.Load() == 1 })
}

func TestAMessageForANameNobodyListensToIsDroppedAndALaterSubscriptionHearsOnlyLaterOnes(t *testing.T) {
	c := newClient(t, "")
	p := prefixFor(t)
	a, b := newBroker(t, c, p, broker.Options{}), newBroker(t, c, p, broker.Options{})
	if err := a.Publish(context.Background(), "room.1", []byte(`"early"`)); err != nil {
		t.Fatalf("a publish to a name with no subscriber returned %v", err)
	}
	time.Sleep(100 * time.Millisecond) // the early message has reached b and been dropped there
	got := make(chan string, 4)
	defer b.Subscribe("room.1", realtime.Subscriber{Deliver: func(x []byte) { got <- string(x) }})()
	// The subscription is live at once: the next message of a peer is heard, with no round trip to wait for.
	if err := a.Publish(context.Background(), "room.1", []byte(`"late"`)); err != nil {
		t.Fatal(err)
	}
	select {
	case x := <-got:
		if x != `"late"` {
			t.Fatalf("heard %s, want only the message published after the subscription", x)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the message published right after Subscribe was not heard")
	}
}

func TestAPayloadOfTheLimitIsCarriedWholeAndOneByteMoreIsNotSent(t *testing.T) {
	c := newClient(t, "")
	p := prefixFor(t)
	a := newBroker(t, c, p, broker.Options{MaxPayload: 4096})
	got := make(chan []byte, 2)
	defer a.Subscribe("n", realtime.Subscriber{Deliver: func(x []byte) { got <- x }})()
	if err := a.Publish(context.Background(), "n", bytes.Repeat([]byte("x"), 4096)); err != nil {
		t.Fatal(err)
	}
	var pe *realtime.PayloadError
	if err := a.Publish(context.Background(), "n", bytes.Repeat([]byte("x"), 4097)); !errors.As(err, &pe) || pe.Limit != 4096 {
		t.Fatalf("a payload one byte over returned %v", err)
	}
	if x := <-got; len(x) != 4096 {
		t.Fatalf("the payload of the limit arrived as %d bytes", len(x))
	}
	select {
	case x := <-got:
		t.Fatalf("a refused payload of %d bytes was delivered", len(x))
	case <-time.After(100 * time.Millisecond):
	}
}

func TestSeveralSubscriptionsOfOneNameShareTheConnectionAndEachGetsItsOwnBytes(t *testing.T) {
	c := newClient(t, "")
	b := newBroker(t, c, prefixFor(t), broker.Options{})
	got := make(chan []byte, 3)
	var stops []func()
	for range 3 {
		stops = append(stops, b.Subscribe("n", realtime.Subscriber{Deliver: func(x []byte) { got <- x }}))
	}
	if err := b.Publish(context.Background(), "n", []byte("abc")); err != nil {
		t.Fatal(err)
	}
	var all [][]byte
	for range 3 {
		select {
		case x := <-got:
			all = append(all, x)
		case <-time.After(5 * time.Second):
			t.Fatal("a subscription heard nothing")
		}
	}
	all[0][0] = 'X'
	if string(all[1]) != "abc" || string(all[2]) != "abc" {
		t.Fatalf("a subscriber changing its bytes changed another's: %q", all)
	}
	stops[0]()
	stops[1]()
	if err := b.Publish(context.Background(), "n", []byte("def")); err != nil {
		t.Fatal(err)
	}
	if x := <-got; string(x) != "def" {
		t.Fatalf("the remaining subscription heard %q", x)
	}
	select {
	case x := <-got:
		t.Fatalf("a stopped subscription heard %q", x)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestALostConnectionIsMadeAgainLoggedAndTellsEverySubscriptionItsGapOnceAndReadyFollowsIt(t *testing.T) {
	px := newProxy(t)
	p := prefixFor(t)
	var logs logBuf
	b := newBroker(t, newClient(t, px.addr()), p, broker.Options{Log: logs.logger()})
	peer := newBroker(t, newClient(t, ""), p, broker.Options{})
	var gaps atomic.Int32
	heard := make(chan string, 8)
	b.Subscribe("room.1", realtime.Subscriber{Deliver: func(x []byte) { heard <- string(x) }, Gap: func() { gaps.Add(1) }})
	b.Subscribe("room.2", realtime.Subscriber{Deliver: func([]byte) {}, Gap: func() { gaps.Add(1) }})
	if gaps.Load() != 0 {
		t.Fatalf("a subscription made while the connection was live was told of a gap")
	}
	if err := peer.Publish(context.Background(), "room.1", []byte(`"before"`)); err != nil {
		t.Fatal(err)
	}
	if got := <-heard; got != `"before"` {
		t.Fatalf("heard %q", got)
	}

	px.cut(true)
	waitFor(t, "the broker to notice", func() bool { return !b.Ready() })
	waitFor(t, "the loss to be logged", func() bool {
		return strings.Contains(logs.String(), "the subscription connection to Redis ended, retrying")
	})
	// A message the peer publishes now is lost to the cut instance: at most once.
	if err := peer.Publish(context.Background(), "room.1", []byte(`"during"`)); err != nil {
		t.Fatal(err)
	}
	// A publish from the cut instance cannot reach Redis, and says the broker is down.
	if err := b.Publish(context.Background(), "room.1", []byte(`"unsent"`)); !errors.Is(err, realtime.ErrBrokerDown) {
		t.Fatalf("Publish while the server was unreachable returned %v, want realtime.ErrBrokerDown", err)
	}
	// A subscription made while it is down is told of a gap too, once the connection is back.
	b.Subscribe("room.3", realtime.Subscriber{Deliver: func([]byte) {}, Gap: func() { gaps.Add(1) }})
	px.resume()
	waitFor(t, "the broker to subscribe again", b.Ready)
	waitFor(t, "three gaps", func() bool { return gaps.Load() == 3 })
	time.Sleep(100 * time.Millisecond)
	if n := gaps.Load(); n != 3 {
		t.Fatalf("the subscriptions were told %d gaps, want one each (3)", n)
	}
	if err := peer.Publish(context.Background(), "room.1", []byte(`"after"`)); err != nil {
		t.Fatal(err)
	}
	if got := <-heard; got != `"after"` {
		t.Fatalf("heard %q after the reconnect: the message of the gap is gone (at most once) and nothing unsent came late", got)
	}
	if !strings.Contains(logs.String(), "retry_in") || !strings.Contains(logs.String(), "redis/broker: subscribed") {
		t.Fatalf("the retry and the new subscription were not logged:\n%s", logs.String())
	}
}

func TestASilentConnectionIsPingedAndOneThatDoesNotAnswerIsMadeAgain(t *testing.T) {
	px := newProxy(t)
	p := prefixFor(t)
	var logs logBuf
	b := newBroker(t, newClient(t, px.addr()), p, broker.Options{KeepAlive: 100 * time.Millisecond, Log: logs.logger()})
	// An idle connection that answers its PINGs stays up.
	time.Sleep(450 * time.Millisecond)
	if !b.Ready() || strings.Contains(logs.String(), "retrying") {
		t.Fatalf("an idle connection that answers PING was dropped:\n%s", logs.String())
	}
	// One whose bytes stop flowing is found by the unanswered PING within two periods.
	px.stalled.Store(true) // the proxy stops forwarding without closing anything
	waitFor(t, "the broker to notice the silent connection", func() bool { return !b.Ready() })
	waitFor(t, "the log to say the PING went unanswered", func() bool {
		return strings.Contains(logs.String(), "did not answer a PING on the subscription connection within 100ms")
	})
	px.stalled.Store(false)
	waitFor(t, "the broker to subscribe again", b.Ready)
}

func TestAMessageCutByAQuietPeriodLongerThanKeepAliveIsDeliveredWhole(t *testing.T) {
	px := newProxy(t)
	px.holdFor = 150 * time.Millisecond // longer than KeepAlive, shorter than the PING's answer is waited for
	p := prefixFor(t)
	b := newBroker(t, newClient(t, px.addr()), p, broker.Options{KeepAlive: 100 * time.Millisecond})
	peer := newClient(t, "")
	payload := `{"text":"` + strings.Repeat("m", 200) + `"}`
	var gaps atomic.Int32
	heard := make(chan string, 16)
	defer b.Subscribe("room.1", realtime.Subscriber{Deliver: func(x []byte) { heard <- string(x) }, Gap: func() { gaps.Add(1) }})()
	// The message as it arrives is a push of about 260 bytes: cut it in its header, in the channel
	// and in the payload. A read deadline that ended inside it would lose it.
	for _, at := range []int64{2, 12, 30, 100, 250} {
		px.splitAt.Store(at)
		if err := peer.Publish(context.Background(), p+":room.1", payload).Err(); err != nil {
			t.Fatal(err)
		}
		select {
		case x := <-heard:
			if x != payload {
				t.Fatalf("cut at %d: delivered %q, want the message whole", at, x)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("cut at %d: the message was not delivered (%d gaps told)", at, gaps.Load())
		}
		if err := peer.Publish(context.Background(), p+":room.1", `"next"`).Err(); err != nil {
			t.Fatal(err)
		}
		if x := <-heard; x != `"next"` {
			t.Fatalf("cut at %d: the next message arrived as %q", at, x)
		}
	}
	if n := gaps.Load(); n != 0 || !b.Ready() {
		t.Fatalf("the connection was taken as lost (%d gaps, ready %v) for a message that came late but whole", n, b.Ready())
	}
}

func TestATopicOnTheBrokerReachesTheListenersOfEveryInstanceAndTellsAGap(t *testing.T) {
	px := newProxy(t)
	p := prefixFor(t)
	type frame struct {
		Kind string `json:"kind"`
		Text string `json:"text,omitempty"`
	}
	br := [2]*broker.Broker{newBroker(t, newClient(t, px.addr()), p, broker.Options{}), newBroker(t, newClient(t, ""), p, broker.Options{})}
	var topics [2]*realtime.Topics[frame]
	var got [2]chan frame
	for i := range topics {
		got[i] = make(chan frame, 8)
		topics[i] = realtime.NewTopics[frame]("room.", br[i], realtime.TopicsOptions[frame]{GapNotice: func(string) frame { return frame{Kind: "reload"} }})
		if _, err := topics[i].Listen("1", func(f frame) { got[i] <- f }); err != nil {
			t.Fatal(err)
		}
	}
	if err := topics[1].Publish("1", frame{Kind: "message", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	for i := range got {
		select {
		case f := <-got[i]:
			if f.Text != "hi" {
				t.Fatalf("instance %d heard %+v", i, f)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("instance %d heard nothing", i)
		}
	}
	px.cut(false)
	select {
	case f := <-got[0]:
		if f.Kind != "reload" {
			t.Fatalf("instance 0 heard %+v after its connection was cut, want the GapNotice", f)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the GapNotice did not reach the listener after the connection was cut and came back")
	}
	select {
	case f := <-got[1]:
		t.Fatalf("the instance whose connection stayed up was told %+v", f)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestAFamilyKeyReachesTheInstanceThatHoldsTheSocketFromAnInstanceThatHoldsNone(t *testing.T) {
	c := newClient(t, "")
	p := prefixFor(t)
	a, b := newBroker(t, c, p, broker.Options{}), newBroker(t, c, p, broker.Options{})
	fa := realtime.NewTopics[line]("user.", a, realtime.TopicsOptions[line]{})
	fb := realtime.NewTopics[line]("user.", b, realtime.TopicsOptions[line]{})
	app := bites.New(bites.Options{Logger: quiet})
	app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[line]) (bites.SendOnly, error) {
		return bites.SendOnly{}, fb.Subscribe("42", s)
	})
	ws := bitetest.New(t, app).Dial("/ws")
	waitFor(t, "the socket to join", func() bool { return fb.Len("42") == 1 })
	if err := fa.Publish("42", line{Text: "for you"}); err != nil {
		t.Fatal(err)
	}
	if got := ws.ReadText(); got != `{"text":"for you"}` {
		t.Fatalf("the socket got %s", got)
	}
}

func TestConcurrentSubscribeStopAndPublishNeverRaceOrLoseTheBroker(t *testing.T) {
	c := newClient(t, "")
	b := newBroker(t, c, prefixFor(t), broker.Options{})
	var wg sync.WaitGroup
	var heard atomic.Int64
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("n.%d", w%3)
			for range 100 {
				stop := b.Subscribe(name, realtime.Subscriber{Deliver: func([]byte) { heard.Add(1) }})
				b.Publish(context.Background(), name, []byte(`1`))
				stop()
				stop()
			}
		}()
	}
	wg.Wait()
	got := make(chan struct{}, 1)
	defer b.Subscribe("after", realtime.Subscriber{Deliver: func([]byte) { got <- struct{}{} }})()
	if err := b.Publish(context.Background(), "after", []byte(`1`)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the Broker stopped delivering after the churn")
	}
}

func TestCloseReturnsPromptlyWhileRunWaitsOnAnIdleConnectionAndTheClientStaysOpen(t *testing.T) {
	c := newClient(t, "")
	b := broker.NewWith(c, broker.Options{Prefix: prefixFor(t), Log: quiet}) // KeepAlive 30s: Run sits in a read
	ran := make(chan error, 1)
	go func() { ran <- b.Run(context.Background()) }()
	waitFor(t, "the broker to subscribe", b.Ready)
	failed := make(chan error, 1)
	b.Subscribe("n", realtime.Subscriber{Fail: func(err error) { failed <- err }})
	start := time.Now()
	b.Close()
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Close took %v while the connection was idle", d)
	}
	if err := <-ran; err != nil {
		t.Fatalf("Run returned %v", err)
	}
	if err := <-failed; !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("Fail was given %v", err)
	}
	if b.Ready() {
		t.Fatal("a closed Broker is ready")
	}
	if err := c.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("the Broker closed the application's client: %v", err)
	}
}

func TestRunEndsWhenItsContextEndsAndTheSubscriptionsAreFailed(t *testing.T) {
	c := newClient(t, "")
	b := broker.NewWith(c, broker.Options{Prefix: prefixFor(t), Log: quiet})
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan error, 1)
	go func() { ran <- b.Run(ctx) }()
	waitFor(t, "the broker to subscribe", b.Ready)
	failed := make(chan error, 1)
	b.Subscribe("n", realtime.Subscriber{Fail: func(err error) { failed <- err }})
	cancel()
	select {
	case err := <-ran:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return when its context ended")
	}
	if err := <-failed; !errors.Is(err, realtime.ErrBrokerClosed) {
		t.Fatalf("Fail was given %v", err)
	}
	if err := b.Publish(context.Background(), "n", []byte("1")); !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("Publish after Run ended returned %v", err)
	}
}

func TestAClientTheApplicationClosedEndsRunWithAnErrorThatSaysTheOrder(t *testing.T) {
	o, err := redis.ParseURL(redisURL(t))
	if err != nil {
		t.Fatal(err)
	}
	c := redis.NewClient(o)
	c.Close()
	b := broker.NewWith(c, broker.Options{Prefix: prefixFor(t), Log: quiet})
	defer b.Close()
	ran := make(chan error, 1)
	go func() { ran <- b.Run(context.Background()) }()
	select {
	case err := <-ran:
		if !errors.Is(err, redis.ErrClosed) || !strings.Contains(err.Error(), "close the client after the app has stopped") {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run kept retrying a client the application closed")
	}
}

func TestABrokerGivenToManageIsRunByTheAppAndFeedsReadyzWithItsSubscription(t *testing.T) {
	c := newClient(t, "")
	app := bites.New(bites.Options{Logger: quiet})
	app.Public()
	b := broker.NewWith(c, broker.Options{Prefix: prefixFor(t), Log: quiet})
	app.Manage(b)
	client := bitetest.New(t, app)
	waitFor(t, "the app to run the broker", b.Ready)
	client.Get("/readyz").Expect(200)
	// A Broker that never subscribes: the app serves, and /readyz says it cannot hear.
	app = bites.New(bites.Options{Logger: quiet})
	app.Public()
	down := broker.NewWith(unreachable(t), broker.Options{MinBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, Log: quiet})
	app.Manage(down)
	bitetest.New(t, app).Get("/readyz").Expect(503)
}

// TestTheAllocationsOfAPublishAndOfADeliveredMessage measures what ADR 0117 states: the
// allocations of one Publish over the whole process (the Broker's and go-redis's on the publishing
// goroutine, and Run reading the message back, since an instance hears its own prefix), and of one
// message the subscription
// connection reads and hands to its subscribers, for one subscriber and for each one more. The
// messages are written by a raw connection that allocates nothing per message, so the process's
// count is the receiving side's. The bounds are the measured numbers, so a change that raises one
// fails here and states the new number in the ADR.
func TestTheAllocationsOfAPublishAndOfADeliveredMessage(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector adds allocations; run without -race")
	}
	c := newClient(t, "")
	p := prefixFor(t)
	b := newBroker(t, c, p, broker.Options{})
	payload := []byte(`{"text":"a message of a room, of a usual size"}`)
	ctx := context.Background()
	perPublish := testing.AllocsPerRun(200, func() {
		if err := b.Publish(ctx, "room.7", payload); err != nil {
			t.Fatal(err)
		}
	})
	// The messages published above may still be on their way back, and one that arrived after the
	// subscribers below were added would be counted as theirs. Messages arrive in order, so the last
	// one's arrival says the rest are gone.
	drained := make(chan struct{})
	stop := b.Subscribe("drained", realtime.Subscriber{Deliver: func([]byte) { close(drained) }})
	if err := b.Publish(ctx, "drained", payload); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the messages published so far")
	}
	stop()

	o, _ := redis.ParseURL(redisURL(t))
	raw, err := net.Dial("tcp", o.Addr)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if o.Password != "" || o.Username != "" {
		t.Skip("the raw connection of this measurement does not authenticate")
	}
	go io.Copy(io.Discard, raw) // the integer replies of PUBLISH
	channel := p + ":room.7"
	cmd := fmt.Appendf(nil, "*3\r\n$7\r\nPUBLISH\r\n$%d\r\n%s\r\n$%d\r\n%s\r\n", len(channel), channel, len(payload), payload)
	const n = 2000
	all := bytes.Repeat(cmd, n)
	perMessage := func(subscribers int) float64 {
		var count atomic.Int64
		var stops []func()
		for range subscribers {
			stops = append(stops, b.Subscribe("room.7", realtime.Subscriber{Deliver: func([]byte) { count.Add(1) }}))
		}
		defer func() {
			for _, s := range stops {
				s()
			}
		}()
		if _, err := raw.Write(cmd); err != nil { // warm up
			t.Fatal(err)
		}
		waitFor(t, "the warm-up message", func() bool { return count.Load() == int64(subscribers) })
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		if _, err := raw.Write(all); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "every message", func() bool { return count.Load() == int64(subscribers*(n+1)) })
		runtime.ReadMemStats(&after)
		return float64(after.Mallocs-before.Mallocs) / n
	}
	one, three := perMessage(1), perMessage(3)
	t.Logf("allocations: %.1f a Publish, %.2f a delivered message with one subscriber, %.2f with three (%.2f for each one more)", perPublish, one, three, (three-one)/2)
	if perPublish > publishBound {
		t.Errorf("a Publish allocates %.1f times, over the %d ADR 0117 states: state the new number there and why", perPublish, publishBound)
	}
	if one > deliverBound+0.5 {
		t.Errorf("a delivered message allocates %.2f times, over the %d ADR 0117 states: state the new number there and why", one, deliverBound)
	}
	if extra := (three - one) / 2; extra > 1.5 {
		t.Errorf("each subscriber beyond the first costs %.2f allocations, want 1 (its own copy of the payload)", extra)
	}
}

// publishBound and deliverBound are the numbers of ADR 0117, measured on go-redis v9.23.0.
const (
	publishBound = 24
	deliverBound = 12
)

func TestACloseThatRacesRunLeavesNoDialAfterItReturned(t *testing.T) {
	var dials atomic.Int32
	c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, Dialer: func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("no server in this test")
	}})
	defer c.Close()
	b := broker.NewWith(c, broker.Options{Log: quiet})
	// Run starts at the one point where Close has found it not running and has not finished. A Run
	// that does not see the Broker closed there would dial until ctx ends.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	ran := errors.New("Close did not reach the point")
	broker.SetBeforeSweep(b, func() { ran = b.Run(ctx) })
	b.Close()
	if !errors.Is(ran, broker.ErrClosed) || dials.Load() > 0 {
		t.Fatalf("a Run that began while Close was ending returned %v after %d dials, want ErrClosed and none", ran, dials.Load())
	}
}

// cutter forwards to the test server and, while cutting is on, closes a connection as soon as the
// server has confirmed its PSUBSCRIBE.
type cutter struct {
	ln      net.Listener
	cutting atomic.Bool
	subs    atomic.Int32
	mu      sync.Mutex
	conns   []net.Conn
}

func newCutter(t *testing.T) *cutter {
	t.Helper()
	o, err := redis.ParseURL(redisURL(t))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &cutter{ln: ln}
	t.Cleanup(func() { ln.Close(); c.cut() })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", o.Addr)
			if err != nil {
				in.Close()
				continue
			}
			c.mu.Lock()
			c.conns = append(c.conns, in, out)
			c.mu.Unlock()
			go func() { io.Copy(out, in); out.Close(); in.Close() }()
			go func() {
				buf := make([]byte, 32<<10)
				for {
					n, err := out.Read(buf)
					if n > 0 {
						in.Write(buf[:n])
						if bytes.Contains(buf[:n], []byte("psubscribe")) {
							c.subs.Add(1)
							if c.cutting.Load() {
								break
							}
						}
					}
					if err != nil {
						break
					}
				}
				out.Close()
				in.Close()
			}()
		}
	}()
	return c
}

func (c *cutter) cut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, conn := range c.conns {
		conn.Close()
	}
	c.conns = nil
}

func TestAConnectionThatDiesAsSoonAsItSubscribesIsRetriedWithAGrowingPauseThatStartsOverOnceOneHolds(t *testing.T) {
	proxy := newCutter(t)
	proxy.cutting.Store(true)
	logs := &logBuf{}
	b := broker.NewWith(newClient(t, proxy.ln.Addr().String()), broker.Options{Prefix: prefixFor(t), Log: logs.logger(), MinBackoff: 20 * time.Millisecond, MaxBackoff: time.Second})
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })
	time.Sleep(1500 * time.Millisecond)
	// 20, 40, 80, 160, 320 and 640 ms are 1.26 s; a pause that starts over each time subscribes dozens of times.
	// go-redis subscribes again by itself once for each connection that drops, so each attempt of the Broker counts twice.
	if n := proxy.subs.Load(); n < 3 || n > 20 {
		t.Fatalf("%d subscriptions in 1.5s: a connection that does not hold must be retried with a growing pause", n)
	}
	proxy.cutting.Store(false)
	waitFor(t, "a connection that holds", b.Ready)
	time.Sleep(1200 * time.Millisecond) // longer than MaxBackoff
	before := len(logs.String())
	proxy.cut()
	waitFor(t, "the next retry", func() bool { return strings.Contains(logs.String()[before:], "retry_in=") })
	if line := logs.String()[before:]; !strings.Contains(line, "retry_in=2") {
		t.Fatalf("after a connection that held for MaxBackoff the pause did not start over at MinBackoff: %s", line)
	}
}

// fakeRESP is a minimal in-process RESP2 server for testing subscribe disconnect and ping timeout
// behaviour without requiring an external Redis process.
func startFakeRESP(t *testing.T, onConn func(c net.Conn, r *bufio.Reader)) (addr string, accepts *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var n atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			go func(c net.Conn) {
				defer c.Close()
				onConn(c, bufio.NewReader(c))
			}(c)
		}
	}()
	return ln.Addr().String(), &n
}

// readRESPArray reads one RESP array command (e.g. *2\r\n$10\r\nPSUBSCRIBE\r\n$7\r\nbites:*\r\n).
func readRESPArray(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(line, "*") {
		return nil, fmt.Errorf("unexpected RESP line %q", line)
	}
	var count int
	if _, err := fmt.Sscanf(line, "*%d", &count); err != nil {
		return nil, err
	}
	out := make([]string, 0, count)
	for range count {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		var sz int
		if _, err := fmt.Sscanf(hdr, "$%d", &sz); err != nil {
			return nil, err
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		out = append(out, string(buf[:sz]))
	}
	return out, nil
}

func TestDisconnectDoesNotTriggerHiddenZeroBackoffReconnectAndSetsReadyFalseImmediately(t *testing.T) {
	dropFirst := make(chan struct{})
	addr, accepts := startFakeRESP(t, func(c net.Conn, r *bufio.Reader) {
		for {
			cmd, err := readRESPArray(r)
			if err != nil || len(cmd) == 0 {
				return
			}
			switch strings.ToUpper(cmd[0]) {
			case "HELLO":
				fmt.Fprint(c, "-ERR unknown command HELLO\r\n")
			case "CLIENT":
				fmt.Fprint(c, "+OK\r\n")
			case "PSUBSCRIBE":
				pat := cmd[1]
				fmt.Fprintf(c, "*3\r\n$10\r\npsubscribe\r\n$%d\r\n%s\r\n:1\r\n", len(pat), pat)
				<-dropFirst
				return
			}
		}
	})
	client := redis.NewClient(&redis.Options{Addr: addr, Protocol: 2, MaxRetries: -1})
	t.Cleanup(func() { client.Close() })
	logs := &logBuf{}
	b := broker.NewWith(client, broker.Options{
		Prefix:     "test",
		Log:        logs.logger(),
		MinBackoff: 400 * time.Millisecond,
		MaxBackoff: time.Second,
		KeepAlive:  time.Second,
	})
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })

	waitFor(t, "broker ready on fake RESP", b.Ready)
	before := accepts.Load()
	close(dropFirst)
	waitFor(t, "broker not ready after drop", func() bool { return !b.Ready() })
	// During MinBackoff (400ms), go-redis must NOT perform a hidden zero-backoff reconnect.
	time.Sleep(150 * time.Millisecond)
	if got := accepts.Load(); got != before {
		t.Fatalf("accepted %d connections after drop during MinBackoff (before=%d): hidden reconnect occurred", got, before)
	}
}

func TestBlackholedPingIsBoundedAndMarksBrokerNotReady(t *testing.T) {
	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	addr, _ := startFakeRESP(t, func(c net.Conn, r *bufio.Reader) {
		for {
			cmd, err := readRESPArray(r)
			if err != nil || len(cmd) == 0 {
				return
			}
			switch strings.ToUpper(cmd[0]) {
			case "HELLO":
				fmt.Fprint(c, "-ERR unknown command HELLO\r\n")
			case "CLIENT":
				fmt.Fprint(c, "+OK\r\n")
			case "PSUBSCRIBE":
				pat := cmd[1]
				fmt.Fprintf(c, "*3\r\n$10\r\npsubscribe\r\n$%d\r\n%s\r\n:1\r\n", len(pat), pat)
				// Stop answering any PING (blackhole).
				<-unblock
				return
			}
		}
	})
	client := redis.NewClient(&redis.Options{Addr: addr, Protocol: 2, MaxRetries: -1})
	t.Cleanup(func() { client.Close() })
	logs := &logBuf{}
	b := broker.NewWith(client, broker.Options{
		Prefix:     "pingtest",
		Log:        logs.logger(),
		MinBackoff: 500 * time.Millisecond,
		MaxBackoff: time.Second,
		KeepAlive:  80 * time.Millisecond,
	})
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })

	waitFor(t, "broker ready before blackhole", b.Ready)
	waitFor(t, "watchdog detects silent connection and marks not ready", func() bool { return !b.Ready() })
}

func TestAPublishOnAServerThatStopsAnsweringReturnsAtPublishTimeoutWithoutContextTimeoutEnabledToo(t *testing.T) {
	for name, enabled := range map[string]bool{"ContextTimeoutEnabled off": false, "ContextTimeoutEnabled on": true} {
		t.Run(name, func(t *testing.T) {
			px := newProxy(t)
			o, err := redis.ParseURL(redisURL(t))
			if err != nil {
				t.Fatal(err)
			}
			o.Addr, o.ContextTimeoutEnabled = px.addr(), enabled
			o.ReadTimeout, o.MaxRetries = 4*time.Second, -1
			c := redis.NewClient(o)
			t.Cleanup(func() { c.Close() })
			b := broker.NewWith(c, broker.Options{Prefix: prefixFor(t), PublishTimeout: 200 * time.Millisecond, Log: quiet})
			t.Cleanup(func() { b.Close() })
			payload := []byte("x")
			if err := b.Publish(context.Background(), "room", payload); err != nil {
				t.Fatal(err)
			}
			px.stalled.Store(true)
			start := time.Now()
			err = b.Publish(context.Background(), "room", payload)
			payload[0] = 'y' // the caller's again, which the race detector holds Publish to
			if took := time.Since(start); !errors.Is(err, realtime.ErrBrokerDown) || took > 2*time.Second {
				t.Fatalf("Publish on a server that stopped answering = %v after %v; want ErrBrokerDown at the PublishTimeout of 200ms", err, took)
			}
			gaveUp, cancel := context.WithCancel(context.Background())
			time.AfterFunc(20*time.Millisecond, cancel)
			start = time.Now()
			err = b.Publish(gaveUp, "room", payload)
			if took := time.Since(start); err == nil || took > 2*time.Second {
				t.Fatalf("Publish whose caller gave up = %v after %v", err, took)
			}
			if !enabled && !errors.Is(err, context.Canceled) {
				t.Fatalf("Publish whose caller gave up = %v; want context.Canceled", err)
			}
		})
	}
}

func TestNewSaysAtWarnThatAClientWithoutContextTimeoutEnabledIgnoresDeadlines(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var log logBuf
		c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", ContextTimeoutEnabled: enabled})
		broker.NewWith(c, broker.Options{Log: log.logger()}).Close()
		c.Close()
		warned := strings.Contains(log.String(), "level=WARN") && strings.Contains(log.String(), "redis/broker: the client has ContextTimeoutEnabled off")
		if warned == enabled {
			t.Errorf("ContextTimeoutEnabled %v: log = %q", enabled, log.String())
		}
	}
}

func TestTheComponentNameOfABrokerCarriesItsPrefix(t *testing.T) {
	c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", ContextTimeoutEnabled: true})
	t.Cleanup(func() { c.Close() })
	for prefix, want := range map[string]string{"": "redisbroker/bites", "chat": "redisbroker/chat"} {
		b := broker.NewWith(c, broker.Options{Prefix: prefix, Log: quiet})
		if got := b.ComponentName(); got != want {
			t.Errorf("ComponentName with Prefix %q = %q; want %q", prefix, got, want)
		}
		b.Close()
	}
}
