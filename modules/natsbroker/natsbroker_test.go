package natsbroker_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/natsbroker"
	"github.com/nevindra/bites/realtime"
)

// natsURL is the NATS server the integration tests use. They are skipped without it, with a
// message naming the variable, so a run with no server says what it left out.
func natsURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("BITES_NATS_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_NATS_URL names no NATS server, so this test that needs one is skipped; for example BITES_NATS_URL=nats://127.0.0.1:54222")
		}
		t.Skip("BITES_NATS_URL names no NATS server, so this test that needs one is skipped; for example BITES_NATS_URL=nats://127.0.0.1:54222")
	}
	return u
}

// logBuf is a log destination safe for the goroutines of the tests.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }
func (l *logBuf) logger() *slog.Logger        { return slog.New(slog.NewTextHandler(l, nil)) }

var seq atomic.Int32

// prefixFor is a prefix of its own to the test, so tests that share a server do not hear each
// other; the Brokers of one instance set pass the same one.
func prefixFor(t *testing.T) string { return fmt.Sprintf("t%d_%d", os.Getpid(), seq.Add(1)) }

// newBroker returns a started Broker, with the short backoff the tests need.
func newBroker(t *testing.T, url, prefix string, o natsbroker.Options) *natsbroker.Broker {
	t.Helper()
	o.URL, o.Prefix = bites.NewSecret(url), prefix
	if o.MinBackoff == 0 {
		o.MinBackoff, o.MaxBackoff = 20*time.Millisecond, 100*time.Millisecond
	}
	b := natsbroker.New(o)
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })
	waitFor(t, "the broker to listen", b.Ready)
	return b
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// proxy is a TCP forwarder in front of the NATS server that a test can cut, to make the client
// lose its connection without touching the server, and hold cut to keep it down.
type proxy struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	conns  []net.Conn
	paused bool
	held   chan struct{} // not nil while nothing more is read from the clients
}

func newProxy(t *testing.T, natsURL string) *proxy {
	t.Helper()
	u, err := url.Parse(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln, target: u.Host}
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
			_ = c.(*net.TCPConn).SetReadBuffer(64 << 10)
			go func() { io.Copy(s, stallReader{c, p}); s.Close(); c.Close() }()
			go func() { io.Copy(c, s); s.Close(); c.Close() }()
		}
	}()
	return p
}

func (p *proxy) URL() string { return "nats://" + p.ln.Addr().String() }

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

// stall stops reading what the clients send, so their writes fill the socket buffers and block, as
// with a server that stopped reading; flow reads again.
func (p *proxy) stall() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.held = make(chan struct{})
}

func (p *proxy) flow() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held != nil {
		close(p.held)
		p.held = nil
	}
}

// stallReader reads from a client, except while the proxy is stalled.
type stallReader struct {
	net.Conn
	p *proxy
}

// smallSends dials a connection whose send buffer the kernel does not grow.
type smallSends struct{}

func (smallSends) Dial(network, address string) (net.Conn, error) {
	c, err := net.DialTimeout(network, address, 2*time.Second)
	if err == nil {
		_ = c.(*net.TCPConn).SetWriteBuffer(64 << 10)
	}
	return c, err
}

func (r stallReader) Read(b []byte) (int, error) {
	r.p.mu.Lock()
	held := r.p.held
	r.p.mu.Unlock()
	if held != nil {
		<-held
	}
	return r.Conn.Read(b)
}

// ---- no server needed

func TestNewRefusesAnOptionThatCannotWorkNamingTheLine(t *testing.T) {
	const ok = "nats://127.0.0.1:4222"
	for name, tc := range map[string]struct {
		o    natsbroker.Options
		want string
	}{
		"no url":                        {natsbroker.Options{}, "natsbroker.New: URL is empty: give the NATS server as a bites.Secret, such as bites.NewSecret(\"nats://127.0.0.1:4222\")"},
		"no scheme":                     {natsbroker.Options{URL: bites.NewSecret("127.0.0.1:4222")}, `has no scheme: give nats://host:4222`},
		"a bad second":                  {natsbroker.Options{URL: bites.NewSecret(ok + ",http://x:1")}, `has the scheme "http"`},
		"a bad second, with a password": {natsbroker.Options{URL: bites.NewSecret(ok + ",hunter2@x:1")}, `entry 2 of the URL has no scheme`},
		"no host":                       {natsbroker.Options{URL: bites.NewSecret("nats://")}, "has no host: give nats://host:4222"},
		"long prefix":                   {natsbroker.Options{URL: bites.NewSecret(ok), Prefix: strings.Repeat("p", 65)}, "Prefix is 65 bytes, over 64"},
		"wildcard prefix":               {natsbroker.Options{URL: bites.NewSecret(ok), Prefix: "app.>"}, `Prefix "app.>" is not a NATS subject prefix: Prefix has '>' at byte 4, which NATS reads as a wildcard`},
		"space prefix":                  {natsbroker.Options{URL: bites.NewSecret(ok), Prefix: "my app"}, "Prefix has a space or control character"},
		"empty part":                    {natsbroker.Options{URL: bites.NewSecret(ok), Prefix: "a..b"}, "Prefix has an empty part"},
		"system prefix":                 {natsbroker.Options{URL: bites.NewSecret(ok), Prefix: "$SYS"}, `Prefix "$SYS" begins with a name NATS reserves`},
		"inbox prefix":                  {natsbroker.Options{URL: bites.NewSecret(ok), Prefix: "_INBOX.x"}, "reserves"},
		"backoff":                       {natsbroker.Options{URL: bites.NewSecret(ok), MinBackoff: time.Second, MaxBackoff: time.Millisecond}, "MaxBackoff 1ms is below MinBackoff 1s"},
		"negative":                      {natsbroker.Options{URL: bites.NewSecret(ok), KeepAlive: -1}, "a duration is negative"},
	} {
		func() {
			defer func() {
				r, _ := recover().(string)
				if !strings.Contains(r, tc.want) || !strings.Contains(r, "\n\tregistered at natsbroker_test.go:") || strings.Contains(r, "hunter2") {
					t.Errorf("%s: panic %q, want %q and the line", name, r, tc.want)
				}
			}()
			natsbroker.New(tc.o)
		}()
	}
}

func TestANameNatsCouldReadAsSomethingElseIsRefusedAndNeverEscaped(t *testing.T) {
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
	defer b.Close()
	for name, want := range map[string]string{
		"":                       "the name is empty",
		"room.*":                 "wildcard",
		"room.>":                 "wildcard",
		">":                      "wildcard",
		"a b":                    "space or control character",
		"a\tb":                   "space or control character",
		"a\nb":                   "space or control character",
		"a\x00b":                 "space or control character",
		"a b":                    "space or control character",
		".room":                  "empty part",
		"room.":                  "empty part",
		"room..7":                "empty part",
		strings.Repeat("n", 256): "256 bytes, over 255",
		"bad\xffname":            "not valid UTF-8",
	} {
		err := b.Accepts(name)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Accepts(%q) = %v, want it to say %q", name, err, want)
		}
	}
	for _, name := range []string{"room.7", "cache.sessions", "user:42", "a-b_c", "café.1", "k.a@b.com", strings.Repeat("n", 255), "$not.special.here"} {
		if err := b.Accepts(name); err != nil {
			t.Errorf("Accepts(%q) = %v, want nil", name, err)
		}
	}
	err := b.Accepts("room.*")
	if err == nil || !strings.Contains(err.Error(), "encode a key that comes from data") {
		t.Errorf("the refusal for a wildcard does not say what to change: %v", err)
	}
}

func TestAPublishBeforeRunHasConnectedIsNotConnectedAndSendsNothing(t *testing.T) {
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
	defer b.Close()
	err := b.Publish(context.Background(), "room.1", []byte(`"x"`))
	if !errors.Is(err, natsbroker.ErrNotConnected) || !strings.Contains(err.Error(), "give the Broker to app.Manage") {
		t.Fatalf("Publish before Run returned %v, want ErrNotConnected saying to give the Broker to app.Manage", err)
	}
	if b.Ready() {
		t.Fatal("a Broker that never ran claims to listen")
	}
}

func TestAServerThatIsNotThereIsRetriedWithTheErrorAndThePauseLoggedAndPublishIsNotConnected(t *testing.T) {
	var logs logBuf
	b := natsbroker.New(natsbroker.Options{
		URL: bites.NewSecret("nats://127.0.0.1:1"), MinBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, Log: logs.logger(),
	})
	go b.Run(context.Background())
	defer b.Close()
	waitFor(t, "a retry to be logged", func() bool { return strings.Contains(logs.String(), "retry_in") })
	if !strings.Contains(logs.String(), "no connection to a NATS server, retrying") {
		t.Fatalf("the log says nothing of the retry:\n%s", logs.String())
	}
	if err := b.Publish(context.Background(), "room.1", []byte("1")); !errors.Is(err, natsbroker.ErrNotConnected) {
		t.Fatalf("Publish with no server returned %v", err)
	}
	if b.Ready() {
		t.Fatal("a Broker whose connection never was live is ready")
	}
}

func TestACloseStopsRunAndEverythingAfterItIsRefused(t *testing.T) {
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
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
	if err := b.Publish(context.Background(), "x", nil); !errors.Is(err, natsbroker.ErrClosed) {
		t.Fatalf("Publish after Close returned %v, want ErrClosed", err)
	}
	b.Subscribe("x", realtime.Subscriber{Deliver: func([]byte) { t.Error("a subscription after Close was delivered") }})() // a no-op
	late := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
	late.Close()
	if err := late.Run(context.Background()); !errors.Is(err, natsbroker.ErrClosed) {
		t.Fatalf("Run after Close returned %v", err)
	}
}

func TestARunCalledTwiceReturnsAnErrorNamingTheFix(t *testing.T) {
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
	defer b.Close()
	go b.Run(context.Background())
	time.Sleep(20 * time.Millisecond)
	if err := b.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "one Broker has one connection") {
		t.Fatalf("a second Run returned %v", err)
	}
}

func TestSocketOwnersRefuseABrokerNameItDoesNotCarry(t *testing.T) {
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
	defer b.Close()
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(fmt.Sprint(r), "the broker does not carry this name: the name has '*'") {
			t.Fatalf("panic %v", r)
		}
	}()
	realtime.NewSocketOwners("room.*", b, realtime.SocketOwnersOptions{})
}

func TestAKeyFromDataThatIsAWildcardIsAnErrorOfTheFamilyAndNothingIsSent(t *testing.T) {
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
	defer b.Close()
	rooms := realtime.NewTopics[line]("room.", b, realtime.TopicsOptions[line]{})
	for _, key := range []string{">", "*", "a b", "7.", "7..8"} {
		err := rooms.Publish(key, line{"x"})
		if err == nil || !strings.Contains(err.Error(), "the broker does not carry the key") {
			t.Errorf("Publish(%q) = %v, want the family to say the broker does not carry the key", key, err)
		}
	}
}

func TestAModuleImportsOnlyTheExportedCore(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip(err)
	}
	src, _ := os.ReadFile("natsbroker.go")
	if strings.Contains(string(src), "bites/internal") {
		t.Errorf("natsbroker.go imports the core's internal packages")
	}
}

type line struct {
	Text string `json:"text"`
}

// ---- against a real NATS server

func TestTheBrokerKeepsTheContractOfEveryBroker(t *testing.T) {
	url := natsURL(t)
	// The server's own limit is what the Broker reports, so the suite asks the server for it.
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	max := int(nc.MaxPayload())
	nc.Close()
	bitetest.TestBroker(t, bitetest.BrokerSuite{
		New: func(t *testing.T) (realtime.Broker, realtime.Broker) {
			p := prefixFor(t)
			return newBroker(t, url, p, natsbroker.Options{}), newBroker(t, url, p, natsbroker.Options{})
		},
		Name:       "conformance.topic",
		Refused:    []string{"", "a b", "a.*", "a.>", "a..b", ".a", "a.", "a\nb", strings.Repeat("n", 256), "bad\xffname"},
		MaxPayload: max,
		Unstarted: func(t *testing.T) realtime.Broker {
			return natsbroker.New(natsbroker.Options{URL: bites.NewSecret(url), Prefix: prefixFor(t), Log: slog.New(slog.DiscardHandler)})
		},
		// The test server has no permissions to take away, so the fake one stands for it.
		Deny: func(t *testing.T) (realtime.Broker, func(), func()) {
			const refusal = `Permissions Violation for Subscription to "app.>"`
			srv := newFakeServer(t)
			deny := func() { srv.set(refusal); srv.send("-ERR '" + refusal + "'") }
			return srv.broker(t, natsbroker.Options{}), deny, func() { srv.set("") }
		},
	})
}

func TestANameIsTheSubjectUnderThePrefixAndInstancesOfOtherPrefixesNeverHearIt(t *testing.T) {
	url := natsURL(t)
	p := prefixFor(t)
	a := newBroker(t, url, p, natsbroker.Options{})
	other := newBroker(t, url, prefixFor(t), natsbroker.Options{})
	raw, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	wild, exact := make(chan *nats.Msg, 4), make(chan *nats.Msg, 4)
	raw.ChanSubscribe(p+".>", wild)
	raw.ChanSubscribe(p+".room.7", exact)
	raw.Flush()
	heardByOther := make(chan []byte, 1)
	other.Subscribe("room.7", realtime.Subscriber{Deliver: func(b []byte) { heardByOther <- b }})
	if err := a.Publish(context.Background(), "room.7", []byte(`"hi"`)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []chan *nats.Msg{wild, exact} {
		select {
		case m := <-c:
			if m.Subject != p+".room.7" || string(m.Data) != `"hi"` {
				t.Fatalf("the subject was %q with %q, want %q: the name under the prefix, unchanged", m.Subject, m.Data, p+".room.7")
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("a plain NATS client on %q heard nothing", p+".>")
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
	raw.Publish(p+".raw.in", []byte(`1`))
	raw.Flush()
	select {
	case s := <-got:
		if s != "1" {
			t.Fatalf("heard %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the subscription did not hear a plain client")
	}
}

func TestAMessageForANameNobodyListensToIsDroppedAndALaterSubscriptionHearsOnlyLaterOnes(t *testing.T) {
	url := natsURL(t)
	p := prefixFor(t)
	a, b := newBroker(t, url, p, natsbroker.Options{}), newBroker(t, url, p, natsbroker.Options{})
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

func TestAPayloadOverTheServersLimitIsAPayloadErrorNamingTheLimitAndSendsNothing(t *testing.T) {
	url := natsURL(t)
	b := newBroker(t, url, prefixFor(t), natsbroker.Options{})
	nc, _ := nats.Connect(url)
	max := int(nc.MaxPayload())
	nc.Close()
	var pe *realtime.PayloadError
	err := b.Publish(context.Background(), "room.1", bytes.Repeat([]byte("x"), max+1))
	if !errors.As(err, &pe) || pe.Name != "room.1" || pe.Size != max+1 || pe.Limit != max {
		t.Fatalf("a payload one byte over returned %#v, want a *realtime.PayloadError with Limit %d", err, max)
	}
	if !strings.Contains(err.Error(), "publish a reference") {
		t.Fatalf("the error does not say what to do: %v", err)
	}
	if err := b.Publish(context.Background(), "room.1", bytes.Repeat([]byte("x"), max)); err != nil {
		t.Fatalf("a payload of exactly the limit returned %v", err)
	}
}

func TestAPublishOnOneInstanceReachesBothInstancesInOrderAndTheOwnOnceEach(t *testing.T) {
	url := natsURL(t)
	p := prefixFor(t)
	a, b := newBroker(t, url, p, natsbroker.Options{}), newBroker(t, url, p, natsbroker.Options{})
	var mu sync.Mutex
	var onA, onB []string
	a.Subscribe("n", realtime.Subscriber{Deliver: func(x []byte) { mu.Lock(); onA = append(onA, string(x)); mu.Unlock() }})
	b.Subscribe("n", realtime.Subscriber{Deliver: func(x []byte) { mu.Lock(); onB = append(onB, string(x)); mu.Unlock() }})
	for i := range 50 {
		if err := a.Publish(context.Background(), "n", []byte(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "both to hear 50", func() bool { mu.Lock(); defer mu.Unlock(); return len(onA) >= 50 && len(onB) >= 50 })
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for i := range 50 {
		if onA[i] != fmt.Sprint(i) || onB[i] != fmt.Sprint(i) {
			t.Fatalf("message %d: a heard %q, b heard %q", i, onA[i], onB[i])
		}
	}
	if len(onA) != 50 || len(onB) != 50 {
		t.Fatalf("a heard %d and b %d, want 50 each", len(onA), len(onB))
	}
}

func TestSeveralSubscriptionsOfOneNameShareOneNatsSubscriptionAndEachGetsItsOwnBytes(t *testing.T) {
	url := natsURL(t)
	b := newBroker(t, url, prefixFor(t), natsbroker.Options{})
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

func TestALostConnectionIsReopenedLoggedAndTellsEverySubscriptionItsGapOnceAndReadyFollowsIt(t *testing.T) {
	url := natsURL(t)
	px := newProxy(t, url)
	p := prefixFor(t)
	var logs logBuf
	b := newBroker(t, px.URL(), p, natsbroker.Options{Log: logs.logger()})
	peer := newBroker(t, url, p, natsbroker.Options{})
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
	waitFor(t, "the loss to be logged", func() bool { return strings.Contains(logs.String(), "the NATS connection was lost") })
	// A message the peer publishes now is lost to the cut instance: at most once.
	if err := peer.Publish(context.Background(), "room.1", []byte(`"during"`)); err != nil {
		t.Fatal(err)
	}
	// And a publish from the cut instance is an error and is not kept for later.
	err := b.Publish(context.Background(), "room.1", []byte(`"unsent"`))
	if !errors.Is(err, natsbroker.ErrNotConnected) || !strings.Contains(err.Error(), "not sent and is not kept") {
		t.Fatalf("Publish while the connection was down returned %v", err)
	}
	// A subscription made while it is down is told of a gap too, once the connection is back.
	b.Subscribe("room.3", realtime.Subscriber{Deliver: func([]byte) {}, Gap: func() { gaps.Add(1) }})
	px.resume()
	waitFor(t, "the broker to listen again", b.Ready)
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
	if !strings.Contains(logs.String(), "retrying") || !strings.Contains(logs.String(), "retry_in") {
		t.Fatalf("the retry was not logged with its pause:\n%s", logs.String())
	}
}

func TestASubscriptionMadeBeforeRunConnectsIsDeliveredAfterAndToldTheGapOfTheFirstConnection(t *testing.T) {
	url := natsURL(t)
	px := newProxy(t, url)
	px.cut(true) // the server is not reachable yet
	p := prefixFor(t)
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret(px.URL()), Prefix: p, MinBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond})
	t.Cleanup(func() { b.Close() })
	var gaps atomic.Int32
	heard := make(chan string, 1)
	b.Subscribe("room.1", realtime.Subscriber{Deliver: func(x []byte) { heard <- string(x) }, Gap: func() { gaps.Add(1) }})
	go b.Run(context.Background())
	time.Sleep(100 * time.Millisecond)
	px.resume()
	waitFor(t, "the broker to listen", b.Ready)
	waitFor(t, "the first gap", func() bool { return gaps.Load() == 1 })
	if err := b.Publish(context.Background(), "room.1", []byte(`"late"`)); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-heard:
		if got != `"late"` {
			t.Fatalf("heard %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a subscription made before the connection heard nothing after it")
	}
}

// backlog is what NATS keeps for the subject while a delivery runs, that one included.
const backlog = 65536

// flood publishes n messages to subject and returns once the server has them all.
func flood(t *testing.T, nc *nats.Conn, subject string, n int) {
	t.Helper()
	for range n {
		if err := nc.Publish(subject, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
}

func rawClient(t *testing.T, url string) *nats.Conn {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	return nc
}

const behindLine = "ran behind and NATS dropped messages"

func TestAnOverloadedSubscriptionLogsOneWarnAndIsToldOneGapOnceItsBacklogIsDelivered(t *testing.T) {
	url := natsURL(t)
	p := prefixFor(t)
	var logs logBuf
	b := newBroker(t, url, p, natsbroker.Options{Log: logs.logger()})
	var entered, delivered, gaps, deliveredAtGap atomic.Int64
	step := make(chan struct{})
	release := sync.OnceFunc(func() { close(step) })
	t.Cleanup(release) // before the Broker's Close, which waits for the Deliver
	b.Subscribe("slow", realtime.Subscriber{
		Deliver: func([]byte) { entered.Add(1); <-step; delivered.Add(1) },
		Gap:     func() { deliveredAtGap.Store(delivered.Load()); gaps.Add(1) },
	})
	raw := rawClient(t, url)
	flood(t, raw, p+".slow", 1)
	waitFor(t, "the first delivery", func() bool { return entered.Load() == 1 })
	flood(t, raw, p+".slow", backlog-1+10)
	waitFor(t, "10 drops", func() bool { return natsbroker.Dropped(b) == 10 })

	// NATS reports a slow consumer again after each message it takes: one is delivered, which
	// frees one place, and of the two that then arrive one is taken and one dropped.
	for i := range 5 {
		step <- struct{}{}
		waitFor(t, "the next delivery", func() bool { return entered.Load() == int64(i+2) })
		flood(t, raw, p+".slow", 2)
		waitFor(t, "one more drop", func() bool { return natsbroker.Dropped(b) == 11+i })
	}
	time.Sleep(200 * time.Millisecond) // the reports of the drops have run
	if n := gaps.Load(); n != 0 {
		t.Fatalf("%d gaps while the backlog is still being delivered, want none until it is", n)
	}
	release()
	waitFor(t, "the backlog", func() bool { return delivered.Load() == backlog+5 })
	waitFor(t, "the gap", func() bool { return gaps.Load() > 0 })
	time.Sleep(1200 * time.Millisecond)
	if n := gaps.Load(); n != 1 {
		t.Fatalf("%d gaps for one backlog, want 1", n)
	}
	if n := deliveredAtGap.Load(); n < backlog {
		t.Fatalf("the gap was told after %d deliveries, want after the %d that were queued when messages were first dropped", n, backlog)
	}
	if n := strings.Count(logs.String(), behindLine); n != 1 {
		t.Fatalf("%d lines say deliveries ran behind, want 1:\n%s", n, logs.String())
	}
	if !strings.Contains(logs.String(), "dropped=15") {
		t.Fatalf("no line counts the 15 dropped messages:\n%s", logs.String())
	}
}

func TestDropsAfterAGapAreToldByAnotherGapASecondLaterAtTheEarliest(t *testing.T) {
	url := natsURL(t)
	p := prefixFor(t)
	var logs logBuf
	b := newBroker(t, url, p, natsbroker.Options{Log: logs.logger()})
	var gate sync.RWMutex
	var entered atomic.Int64
	var mu sync.Mutex
	var told []time.Time
	gaps := func() []time.Time { mu.Lock(); defer mu.Unlock(); return append([]time.Time(nil), told...) }
	b.Subscribe("slow", realtime.Subscriber{
		Deliver: func([]byte) { entered.Add(1); gate.RLock(); gate.RUnlock() },
		Gap:     func() { mu.Lock(); told = append(told, time.Now()); mu.Unlock() },
	})
	raw := rawClient(t, url)
	held := false
	t.Cleanup(func() { // before the Broker's Close, which waits for the Deliver
		if held {
			gate.Unlock()
		}
	})
	for round := range 2 {
		gate.Lock()
		held = true
		before, dropped := entered.Load(), natsbroker.Dropped(b)
		flood(t, raw, p+".slow", 1)
		waitFor(t, "a delivery to hold", func() bool { return entered.Load() > before })
		flood(t, raw, p+".slow", backlog+10)
		waitFor(t, "drops", func() bool { return natsbroker.Dropped(b) > dropped })
		gate.Unlock()
		held = false
		waitFor(t, "the gap of this overload", func() bool { return len(gaps()) == round+1 })
	}
	time.Sleep(1200 * time.Millisecond)
	got := gaps()
	if len(got) != 2 {
		t.Fatalf("%d gaps for two overloads, want 2", len(got))
	}
	if d := got[1].Sub(got[0]); d < 900*time.Millisecond {
		t.Fatalf("two gaps %v apart, want at least a second", d)
	}
	if n := strings.Count(logs.String(), behindLine); n != 2 {
		t.Fatalf("%d lines say deliveries ran behind, want one for each overload", n)
	}
}

func TestAPublishToAServerThatStopsReadingReturnsAtPublishTimeoutForEveryCaller(t *testing.T) {
	url := natsURL(t)
	px := newProxy(t, url)
	p := prefixFor(t)
	// One message must not fit in the sockets' buffers, or a round of one is written whole and no
	// write is ever stuck.
	b := newBroker(t, px.URL(), p, natsbroker.Options{PublishTimeout: time.Second, ConnectOptions: []nats.Option{nats.SetCustomDialer(smallSends{})}})
	peer := newBroker(t, url, p, natsbroker.Options{})
	const size = 900 << 10
	var odd, gaps atomic.Int64
	b.Subscribe("other", realtime.Subscriber{Gap: func() { gaps.Add(1) }})
	peer.Subscribe("big", realtime.Subscriber{Deliver: func(x []byte) {
		if string(x) != "small" && (len(x) != size || bytes.Count(x, []byte("y")) != size) {
			odd.Add(1)
		}
	}})
	t.Cleanup(px.flow) // before the Broker's Close
	px.stall()

	payload := bytes.Repeat([]byte("y"), size)
	const callers = 16
	type result struct {
		err  error
		took time.Duration
	}
	results := make(chan result, callers)
	for range callers {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			start := time.Now()
			err := b.Publish(ctx, "big", payload)
			results <- result{err, time.Since(start)}
		}()
	}
	deadline := time.After(10 * time.Second)
	failed := 0
	for i := range callers {
		select {
		case r := <-results:
			if r.took > 1800*time.Millisecond {
				t.Errorf("a Publish returned after %v, want about PublishTimeout (1s): %v", r.took.Round(time.Millisecond), r.err)
			}
			if r.err != nil {
				failed++
				if !errors.Is(r.err, realtime.ErrBrokerDown) {
					t.Errorf("a Publish returned %v, want ErrBrokerDown", r.err)
				}
			}
		case <-deadline:
			t.Fatalf("%d of %d publishes had not returned after 10s", callers-i, callers)
		}
	}
	if failed == 0 {
		t.Fatal("every Publish was confirmed by a server that was not reading: the test did not stall it")
	}
	// The write that is stuck gets PublishTimeout of its own, and then the connection is given up.
	waitFor(t, "the connection to be dropped", func() bool { return !b.Ready() })
	px.flow()
	waitFor(t, "a publish to be confirmed again", func() bool {
		return b.Publish(context.Background(), "big", []byte("small")) == nil
	})
	// The connection that took half a message was given up, so what it missed is told.
	waitFor(t, "the gap of the connection that was made again", func() bool { return gaps.Load() == 1 })
	if n := odd.Load(); n > 0 {
		t.Fatalf("a peer heard %d payloads that no one published", n)
	}
}

func TestAConnectOptionOfTheCallerReachesTheClientAndTheBrokersOwnSettingsWin(t *testing.T) {
	url := natsURL(t)
	var named atomic.Bool
	b := newBroker(t, url, prefixFor(t), natsbroker.Options{ConnectOptions: []nats.Option{
		nats.Name("a name of the caller"),
		nats.NoEcho(), // the Broker's own settings win: it must hear itself
		nats.MaxReconnects(1),
		nats.ConnectHandler(func(*nats.Conn) { named.Store(true) }),
	}})
	heard := make(chan struct{}, 1)
	b.Subscribe("n", realtime.Subscriber{Deliver: func([]byte) { heard <- struct{}{} }})
	if err := b.Publish(context.Background(), "n", []byte("1")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-heard:
	case <-time.After(5 * time.Second):
		t.Fatal("the Broker did not hear itself: a caller's nats.NoEcho took effect")
	}
}

func TestATopicOnTheBrokerReachesTheListenersOfEveryInstanceAndTellsAGap(t *testing.T) {
	url := natsURL(t)
	px := newProxy(t, url)
	p := prefixFor(t)
	type frame struct {
		Kind string `json:"kind"`
		Text string `json:"text,omitempty"`
	}
	br := [2]*natsbroker.Broker{newBroker(t, px.URL(), p, natsbroker.Options{}), newBroker(t, url, p, natsbroker.Options{})}
	var topics [2]*realtime.Topics[frame]
	var got [2]chan frame
	for i := range topics {
		got[i] = make(chan frame, 8)
		topics[i] = realtime.NewTopics[frame]("room.", br[i], realtime.TopicsOptions[frame]{GapNotice: func(string) frame { return frame{Kind: "reload"} }})
		if _, err := topics[i].Listen("1", func(f frame) { got[i] <- f }); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "both Topics to listen", func() bool { return br[0].Ready() && br[1].Ready() })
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
	url := natsURL(t)
	p := prefixFor(t)
	a, b := newBroker(t, url, p, natsbroker.Options{}), newBroker(t, url, p, natsbroker.Options{})
	type frame struct {
		Text string `json:"text"`
	}
	fa := realtime.NewTopics[frame]("user.", a, realtime.TopicsOptions[frame]{})
	fb := realtime.NewTopics[frame]("user.", b, realtime.TopicsOptions[frame]{})
	app := bites.New(bites.Options{})

	app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[frame]) (bites.SendOnly, error) {
		return bites.SendOnly{}, fb.Subscribe("42", s)
	})
	c := bitetest.New(t, app).Dial("/ws")
	waitFor(t, "the socket to join", func() bool { return fb.Len("42") == 1 })
	if err := fa.Publish("42", frame{Text: "for you"}); err != nil {
		t.Fatal(err)
	}
	if got := c.ReadText(); got != `{"text":"for you"}` {
		t.Fatalf("the socket got %s", got)
	}
}

func TestConcurrentSubscribeStopAndPublishNeverRaceOrLoseTheBrokerOrLeakASubscription(t *testing.T) {
	url := natsURL(t)
	b := newBroker(t, url, prefixFor(t), natsbroker.Options{})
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
	if heard.Load() == 0 {
		t.Fatal("no subscription heard anything")
	}
	// The broker still works.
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

func TestAPublishWithNoConnectionIsErrNotConnectedWhichIsErrBrokerDownAndAClosedBrokerIsErrBrokerClosed(t *testing.T) {
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
	err := b.Publish(context.Background(), "n", []byte(`"x"`))
	if !errors.Is(err, natsbroker.ErrNotConnected) || !errors.Is(err, realtime.ErrBrokerDown) || errors.Is(err, realtime.ErrBrokerClosed) {
		t.Fatalf("a Publish before Run connected is %v, want ErrNotConnected, which is realtime.ErrBrokerDown", err)
	}
	failed := make(chan error, 2)
	b.Subscribe("room.1", realtime.Subscriber{Deliver: func([]byte) {}, Fail: func(err error) { failed <- err }})
	b.Close()
	select {
	case err := <-failed:
		if !errors.Is(err, natsbroker.ErrClosed) || !errors.Is(err, realtime.ErrBrokerClosed) {
			t.Fatalf("Fail was given %v, want ErrClosed, which is realtime.ErrBrokerClosed", err)
		}
	default:
		t.Fatal("Close ended a subscription without calling its Fail")
	}
	if err := b.Publish(context.Background(), "n", []byte(`"x"`)); !errors.Is(err, natsbroker.ErrClosed) || !errors.Is(err, realtime.ErrBrokerClosed) {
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

func TestTheBrokerIsAComponentWithRunReadyAndCloseAndNothingElse(t *testing.T) {
	var b any = natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
	if _, ok := b.(bites.Runner); !ok {
		t.Error("the Broker has no Run")
	}
	if r, ok := b.(bites.Readier); !ok || r.Ready() {
		t.Errorf("a Broker that never connected: Readier %v, Ready %v, want the facet and false", ok, ok && r.Ready())
	}
	if _, ok := b.(io.Closer); !ok {
		t.Error("the Broker has no Close")
	}
	if _, ok := b.(interface{ Listening() bool }); ok {
		t.Error("the Broker still has Listening, which Ready replaced")
	}
}

func TestABrokerGivenToManageIsRunByTheAppAndFeedsReadyzWithItsConnection(t *testing.T) {
	url := natsURL(t)
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public()
	broker := natsbroker.New(natsbroker.Options{URL: bites.NewSecret(url), Prefix: prefixFor(t), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Manage(broker)
	c := bitetest.New(t, app)
	waitFor(t, "the app to run the broker", broker.Ready)
	c.Get("/readyz").Expect(200)
	// A Broker that never connects: the app serves, and /readyz says it cannot hear.
	app = bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public()
	down := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1"), MinBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Manage(down)
	bitetest.New(t, app).Get("/readyz").Expect(503)
}

func TestACloseThatRacesRunLeavesNoDialAfterItReturned(t *testing.T) {
	d := &lateDialer{}
	d.closed.Store(true) // every dial is one too many
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1"), Log: slog.New(slog.DiscardHandler), ConnectOptions: []nats.Option{nats.SetCustomDialer(d)}})
	// Run starts at the one point where Close has found it not running and has not finished.
	ran := errors.New("Close did not reach the point")
	natsbroker.SetBeforeSweep(b, func() { ran = b.Run(context.Background()) })
	b.Close()
	if !errors.Is(ran, natsbroker.ErrClosed) || d.late.Load() > 0 {
		t.Fatalf("a Run that began while Close was ending returned %v after %d dials, want ErrClosed and none", ran, d.late.Load())
	}
}

// lateDialer counts the dials made once closed is set, and connects nowhere.
type lateDialer struct {
	closed atomic.Bool
	late   atomic.Int32
}

func (d *lateDialer) Dial(string, string) (net.Conn, error) {
	if d.closed.Load() {
		d.late.Add(1)
	}
	return nil, errors.New("no server in this test")
}

// failures records what one subscription's Fail was given.
type failures struct {
	mu   sync.Mutex
	errs []error
}

func (f *failures) add(err error) { f.mu.Lock(); f.errs = append(f.errs, err); f.mu.Unlock() }
func (f *failures) all() []error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]error(nil), f.errs...)
}

func TestARunThatCannotStartTheClientLeavesTheBrokerClosedAndItsSubscriptionsFailed(t *testing.T) {
	bad := func(*nats.Options) error { return errors.New("a bad option") }
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1"), ConnectOptions: []nats.Option{bad}})
	defer b.Close()
	f := &failures{}
	b.Subscribe("a", realtime.Subscriber{Fail: f.add})
	err := b.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "a bad option") {
		t.Fatalf("Run returned %v", err)
	}
	if got := f.all(); len(got) != 1 || !errors.Is(got[0], realtime.ErrBrokerClosed) {
		t.Fatalf("Fail was given %v, want one error that wraps ErrBrokerClosed", got)
	}
	if err := b.Publish(context.Background(), "a", nil); !errors.Is(err, natsbroker.ErrClosed) {
		t.Fatalf("Publish returned %v, want ErrClosed", err)
	}
}

func TestAPublishWhoseContextIsAlreadyDoneSendsNothing(t *testing.T) {
	b := newBroker(t, natsURL(t), prefixFor(t), natsbroker.Options{})
	got := make(chan string, 4)
	b.Subscribe("a", realtime.Subscriber{Deliver: func(p []byte) { got <- string(p) }})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Publish(ctx, "a", []byte("given up")); !errors.Is(err, context.Canceled) || errors.Is(err, realtime.ErrBrokerDown) {
		t.Fatalf("Publish returned %v, want context.Canceled and not ErrBrokerDown", err)
	}
	if err := b.Publish(context.Background(), "a", []byte("sent")); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-got:
		if p != "sent" {
			t.Fatalf("%q was delivered: a Publish whose context is done sent its message", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was delivered")
	}
}

// holdLog holds the client's callback goroutine in the second "connected" line, the one of the first
// reconnect, until release is closed, so the callback runs late as it can under load.
type holdLog struct {
	slog.Handler
	connected *atomic.Int32
	release   chan struct{}
}

func (h holdLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "natsbroker: connected" && h.connected.Add(1) == 2 {
		<-h.release
	}
	return nil
}
func (h holdLog) Enabled(context.Context, slog.Level) bool { return true }

func TestAMessageAfterAReconnectIsNeverDeliveredBeforeTheGapEvenWhenTheClientReportsTheReconnectLate(t *testing.T) {
	url, prefix := natsURL(t), prefixFor(t)
	px := newProxy(t, url)
	h := holdLog{Handler: slog.DiscardHandler, connected: new(atomic.Int32), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(h.release) })
	b := newBroker(t, px.URL(), prefix, natsbroker.Options{Log: slog.New(h)})
	t.Cleanup(release)
	var mu sync.Mutex
	var events []string
	record := func(e string) { mu.Lock(); events = append(events, e); mu.Unlock() }
	snapshot := func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), events...) }
	b.Subscribe("a", realtime.Subscriber{Deliver: func([]byte) { record("deliver") }, Gap: func() { record("gap") }})
	peer, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	px.cut(false)
	waitFor(t, "a delivery after the reconnect", func() bool {
		if err := peer.Publish(prefix+".a", []byte("after")); err != nil {
			t.Fatal(err)
		}
		return strings.Contains(strings.Join(snapshot(), " "), "deliver")
	})
	if got := snapshot(); got[0] != "gap" {
		t.Fatalf("events %.3v: a payload from after the reconnect was delivered before the gap", got)
	}
	release()
	time.Sleep(200 * time.Millisecond)
	if n := strings.Count(strings.Join(snapshot(), " "), "gap"); n != 1 {
		t.Fatalf("%d gaps for one lost connection, want 1", n)
	}
}

// fakeServer speaks enough of the NATS protocol to refuse a subscription as a server with a
// permission or a subscription limit does, which the test server has neither of.
type fakeServer struct {
	ln     net.Listener
	mu     sync.Mutex
	refuse string              // the text of the -ERR that answers a SUB, empty to accept it
	conns  map[net.Conn]string // the sid of the connection's subscription, empty when it has none
	drop   bool                // close each connection once its subscription has been confirmed
	subs   int                 // SUB lines read
	forbid string              // a subject a PUB to is refused with a permission violation
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{ln: ln, conns: map[net.Conn]string{}}
	t.Cleanup(func() {
		ln.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for c := range s.conns {
			c.Close()
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *fakeServer) serve(c net.Conn) {
	s.write(c, `INFO {"server_id":"fake","version":"2.11.0","proto":1,"max_payload":1048576}`)
	s.mu.Lock()
	s.conns[c] = ""
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.conns, c); s.mu.Unlock(); c.Close() }()
	r := bufio.NewReader(c)
	subscribed := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case f[0] == "PING":
			s.write(c, "PONG")
			s.mu.Lock()
			drop := s.drop && subscribed
			s.mu.Unlock()
			if drop {
				return
			}
		case f[0] == "PUB":
			n, _ := strconv.Atoi(f[len(f)-1])
			p := make([]byte, n+2)
			if _, err := io.ReadFull(r, p); err != nil {
				return
			}
			s.mu.Lock()
			forbidden := f[1] == s.forbid
			s.mu.Unlock()
			if forbidden {
				s.write(c, fmt.Sprintf("-ERR 'Permissions Violation for Publish to %q'", f[1]))
			} else {
				s.deliver(f[1], string(p[:n]))
			}
		case f[0] == "SUB":
			subscribed = true
			s.mu.Lock()
			s.subs++
			refuse := s.refuse
			if refuse == "" {
				s.conns[c] = f[len(f)-1]
			}
			s.mu.Unlock()
			if refuse != "" {
				s.write(c, "-ERR '"+refuse+"'")
			}
		}
	}
}

func (s *fakeServer) write(c net.Conn, line string) { io.WriteString(c, line+"\r\n") }

func (s *fakeServer) set(refuse string) { s.mu.Lock(); s.refuse = refuse; s.mu.Unlock() }

// cut closes every connection, after what was written to it.
func (s *fakeServer) cut() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		c.Close()
		delete(s.conns, c)
	}
}

// subscriptions is how many SUB lines were read.
func (s *fakeServer) subscriptions() int { s.mu.Lock(); defer s.mu.Unlock(); return s.subs }

// broker returns a started Broker of the fake server with the prefix app, once it is ready.
func (s *fakeServer) broker(t *testing.T, o natsbroker.Options) *natsbroker.Broker {
	t.Helper()
	o.URL, o.Prefix = bites.NewSecret("nats://"+s.ln.Addr().String()), "app"
	o.MinBackoff, o.MaxBackoff = 20*time.Millisecond, 100*time.Millisecond
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	b := natsbroker.New(o)
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })
	waitFor(t, "the broker to be ready", b.Ready)
	return b
}

// held records the payloads and gaps of one subscription, whose first Deliver waits for release.
type held struct {
	mu      sync.Mutex
	events  []string
	entered chan struct{}
	release func() // lets the first Deliver go on
}

func subscribeHeld(t *testing.T, b *natsbroker.Broker, name string) *held {
	t.Helper()
	gate := make(chan struct{})
	h := &held{entered: make(chan struct{}), release: sync.OnceFunc(func() { close(gate) })}
	t.Cleanup(h.release) // before the Broker's Close, which waits for the Deliver
	var first sync.Once
	b.Subscribe(name, realtime.Subscriber{
		Deliver: func(p []byte) {
			first.Do(func() { close(h.entered); <-gate })
			h.record(string(p))
		},
		Gap: func() { h.record("gap") },
	})
	return h
}

func (h *held) record(e string) { h.mu.Lock(); defer h.mu.Unlock(); h.events = append(h.events, e) }
func (h *held) all() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.events, " ")
}

// lose cuts every connection and waits until b is subscribed again, and a while more, in which a
// Gap told as soon as the connection is back would run.
func (s *fakeServer) lose(t *testing.T, b *natsbroker.Broker) {
	t.Helper()
	n := s.subscriptions()
	s.cut()
	waitFor(t, "the broker to subscribe again", func() bool { return s.subscriptions() > n && b.Ready() })
	time.Sleep(100 * time.Millisecond)
}

func TestThePayloadsQueuedWhenAConnectionWasLostAreDeliveredBeforeItsGap(t *testing.T) {
	srv := newFakeServer(t)
	b := srv.broker(t, natsbroker.Options{})
	h := subscribeHeld(t, b, "a")
	for _, p := range []string{"1", "2", "3"} {
		srv.deliver("app.a", p)
	}
	<-h.entered
	srv.lose(t, b)
	if got := h.all(); got != "" {
		t.Fatalf("events %q while the first payload of the lost connection was still being delivered", got)
	}
	h.release()
	waitFor(t, "the gap", func() bool { return h.all() == "1 2 3 gap" })
	srv.deliver("app.a", "4")
	waitFor(t, "the payload of the new connection", func() bool { return h.all() == "1 2 3 gap 4" })
}

func TestEveryLostConnectionHasItsOwnGapBetweenItsPayloadsAndTheNext(t *testing.T) {
	srv := newFakeServer(t)
	b := srv.broker(t, natsbroker.Options{})
	h := subscribeHeld(t, b, "a")
	srv.deliver("app.a", "1")
	srv.deliver("app.a", "2")
	<-h.entered
	srv.lose(t, b)
	srv.deliver("app.a", "3")
	srv.lose(t, b)
	h.release()
	waitFor(t, "both gaps", func() bool { return h.all() == "1 2 gap 3 gap" })
	srv.deliver("app.a", "4")
	waitFor(t, "the payload after them", func() bool { return h.all() == "1 2 gap 3 gap 4" })
}

func TestConnectionsLostOneAfterAnotherWithNothingBetweenAreOneGap(t *testing.T) {
	srv := newFakeServer(t)
	b := srv.broker(t, natsbroker.Options{})
	h := subscribeHeld(t, b, "a")
	srv.deliver("app.a", "1")
	<-h.entered
	srv.lose(t, b)
	srv.lose(t, b)
	h.release()
	waitFor(t, "the gap", func() bool { return h.all() == "1 gap" })
	srv.deliver("app.a", "2")
	waitFor(t, "the payload after it", func() bool { return h.all() == "1 gap 2" })
}

func TestAPublishToASubjectTheServerRefusesIsAnErrorThoughTheClientReportsItLate(t *testing.T) {
	srv := newFakeServer(t)
	srv.mu.Lock()
	srv.forbid = "app.room.1"
	srv.mu.Unlock()
	b := srv.broker(t, natsbroker.Options{})
	// The server's PONG is read before the client's error handler has run: a Publish that does not
	// wait for the handler returns nil.
	natsbroker.SetBeforeReport(b, func() { time.Sleep(100 * time.Millisecond) })
	ctx := context.Background()
	for range 2 { // the client's last error still says it, so the second must not pass either
		err := b.Publish(ctx, "room.1", []byte(`"x"`))
		if !errors.Is(err, nats.ErrPermissionViolation) || errors.Is(err, realtime.ErrBrokerDown) || !strings.Contains(err.Error(), `permission to publish to "app.room.1"`) {
			t.Fatalf("a publish the server refused returned %v", err)
		}
	}
	if err := b.Publish(ctx, "room.2", []byte(`"x"`)); err != nil {
		t.Fatalf("a publish the server took returned %v", err)
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			name := []string{"room.1", "room.2"}[i%2]
			if err := b.Publish(ctx, name, []byte(`"x"`)); (err != nil) != (name == "room.1") {
				t.Errorf("publish %d to %s, among others: %v", i, name, err)
			}
		})
	}
	wg.Wait()
}

func TestEveryOneOfManyRefusedPublishesAtOnceIsAnErrorAndNoneWaitsForARefusalAlreadyGiven(t *testing.T) {
	srv := newFakeServer(t)
	srv.mu.Lock()
	srv.forbid = "app.room.1"
	srv.mu.Unlock()
	b := srv.broker(t, natsbroker.Options{PublishTimeout: time.Second})
	ctx := context.Background()
	var wg sync.WaitGroup
	var wrong atomic.Int64
	var first atomic.Pointer[error]
	for i := range 4000 {
		wg.Go(func() {
			name := []string{"room.1", "room.2", "room.3"}[i%3]
			err := b.Publish(ctx, name, []byte(`"x"`))
			if errors.Is(err, nats.ErrPermissionViolation) != (name == "room.1") || (name != "room.1" && err != nil) {
				wrong.Add(1)
				err = fmt.Errorf("publish to %s: %w", name, err)
				first.CompareAndSwap(nil, &err)
			}
		})
		if i%50 == 0 {
			time.Sleep(time.Millisecond) // rounds overlap with refusals still arriving
		}
	}
	wg.Wait()
	if n := wrong.Load(); n > 0 {
		t.Fatalf("%d of 4000 publishes were answered wrongly, the first: %v", n, *first.Load())
	}
}

func TestAFamilyWhosePrefixOverlapsAnotherOnTheSameBrokerIsRefused(t *testing.T) {
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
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

func TestARoundNeverWaitsForARefusalTheClientHasAlreadyGiven(t *testing.T) {
	srv := newFakeServer(t)
	b := srv.broker(t, natsbroker.Options{})
	// Refusals that follow one another, so the client's last error is replaced while it is awaited.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Microsecond):
				srv.send(`-ERR 'Permissions Violation for Publish to "app.x"'`)
			}
		}
	})
	defer wg.Wait()
	defer close(stop)
	for i := range 300 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := natsbroker.AwaitReport(ctx, b)
		cancel()
		if err != nil {
			t.Fatalf("await %d: %v", i, err)
		}
	}
}

// send writes line to every connection.
func (s *fakeServer) send(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		s.write(c, line)
	}
}

// deliver sends a message on every subscription.
func (s *fakeServer) deliver(subject, payload string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c, sid := range s.conns {
		if sid != "" {
			s.write(c, fmt.Sprintf("MSG %s %s %d\r\n%s", subject, sid, len(payload), payload))
		}
	}
}

func TestASubscriptionTheServerRefusesMakesTheBrokerNotReadyAndFailsItsSubscriptionsUntilItIsAccepted(t *testing.T) {
	for name, refusal := range map[string]string{
		"a permission violation": `Permissions Violation for Subscription to "app.>"`,
		"the subscription limit": "Maximum Subscriptions Exceeded",
	} {
		t.Run(name, func(t *testing.T) {
			srv := newFakeServer(t)
			srv.set(refusal)
			logs := &logBuf{}
			b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://" + srv.ln.Addr().String()), Prefix: "app", Log: logs.logger(), MinBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond})
			early := &failures{}
			b.Subscribe("a", realtime.Subscriber{Fail: early.add})
			go b.Run(context.Background())
			t.Cleanup(func() { b.Close() })
			waitFor(t, "the subscription to fail", func() bool { return len(early.all()) > 0 })
			err := early.all()[0]
			if !errors.Is(err, realtime.ErrBrokerDown) || !strings.Contains(err.Error(), "refused the subscription") {
				t.Fatalf("Fail was given %v", err)
			}
			if b.Ready() {
				t.Fatal("Ready is true for a Broker whose subscription the server refused: it hears nothing")
			}
			// A Fail may stop and subscribe again: the new one fails at once, and nothing deadlocks.
			again := &failures{}
			var stop func()
			done := make(chan struct{})
			go func() {
				defer close(done)
				stop = b.Subscribe("c", realtime.Subscriber{Fail: func(error) {
					if stop != nil {
						stop()
					}
					b.Subscribe("c", realtime.Subscriber{Fail: again.add})()
				}})
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("a Subscribe from a Fail did not return")
			}
			if len(again.all()) != 1 {
				t.Fatalf("a Subscribe made by a Fail called Fail %d times, want once, at once", len(again.all()))
			}
			late := &failures{}
			b.Subscribe("b", realtime.Subscriber{Fail: late.add})()
			if len(late.all()) != 1 {
				t.Fatalf("a Subscribe while the server refuses called Fail %d times, want once, at once", len(late.all()))
			}
			if !strings.Contains(logs.String(), "retry_in=") {
				t.Fatalf("the refusal was not logged with the pause before the next attempt: %s", logs.String())
			}
			srv.set("")
			waitFor(t, "the subscription to be accepted", b.Ready)
			got := make(chan string, 1)
			b.Subscribe("a", realtime.Subscriber{Deliver: func(p []byte) { got <- string(p) }})
			srv.deliver("app.a", "heard")
			select {
			case p := <-got:
				if p != "heard" {
					t.Fatalf("delivered %q", p)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("nothing was delivered after the server accepted the subscription")
			}
			if n := len(early.all()); n != 1 {
				t.Fatalf("Fail was called %d times for one subscription, want once", n)
			}
		})
	}
}

func TestAPermissionTakenAwayFailsTheSubscriptionsAndAPublishViolationDoesNot(t *testing.T) {
	srv := newFakeServer(t)
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://" + srv.ln.Addr().String()), Prefix: "app", Log: slog.New(slog.DiscardHandler), MinBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond})
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })
	waitFor(t, "the broker to listen", b.Ready)
	f := &failures{}
	b.Subscribe("a", realtime.Subscriber{Fail: f.add})
	srv.send(`-ERR 'Permissions Violation for Publish to "app.a"'`)
	time.Sleep(200 * time.Millisecond)
	if !b.Ready() || len(f.all()) != 0 {
		t.Fatalf("a violation of a publish ended the subscriptions: Ready=%v, Fail=%v", b.Ready(), f.all())
	}
	srv.set(`Permissions Violation for Subscription to "app.>"`)
	srv.send(`-ERR 'Permissions Violation for Subscription to "app.>"'`)
	waitFor(t, "the subscription to fail", func() bool { return len(f.all()) == 1 && !b.Ready() })
}

func TestAConnectionThatDiesAsSoonAsItSubscribesIsRetriedWithAGrowingPauseThatStartsOverOnceOneHolds(t *testing.T) {
	srv := newFakeServer(t)
	dropping := func(v bool) { srv.mu.Lock(); srv.drop = v; srv.mu.Unlock() }
	subs := func() int { srv.mu.Lock(); defer srv.mu.Unlock(); return srv.subs }
	dropping(true)
	logs := &logBuf{}
	b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://" + srv.ln.Addr().String()), Prefix: "app", Log: logs.logger(), MinBackoff: 20 * time.Millisecond, MaxBackoff: time.Second})
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })
	time.Sleep(1500 * time.Millisecond)
	// 20, 40, 80, 160, 320 and 640 ms are 1.26 s; a pause that starts over at each connection subscribes dozens of times.
	if n := subs(); n < 3 || n > 12 {
		t.Fatalf("%d subscriptions in 1.5s: a connection that does not hold must be retried with a growing pause", n)
	}
	dropping(false)
	waitFor(t, "a connection that holds", b.Ready)
	time.Sleep(1200 * time.Millisecond) // longer than MaxBackoff
	before := len(logs.String())
	srv.mu.Lock()
	for c := range srv.conns {
		c.Close()
	}
	srv.mu.Unlock()
	waitFor(t, "the next retry", func() bool { return strings.Contains(logs.String()[before:], "retry_in=") })
	if line := logs.String()[before:]; !strings.Contains(line, "retry_in=2") {
		t.Fatalf("after a connection that held for MaxBackoff the pause did not start over at MinBackoff: %s", line)
	}
}
