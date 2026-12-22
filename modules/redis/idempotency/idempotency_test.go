package idempotency_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/idempotency"
	redisidempotency "github.com/nevindra/bites/modules/redis/idempotency"
	"github.com/nevindra/bites/modules/redis/internal/redisfault"
	"github.com/redis/go-redis/v9"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// redisURL is the Redis or Valkey the tests use; they are skipped, naming the variable, without it.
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

func newClient(t testing.TB) *redis.Client {
	t.Helper()
	o, err := redis.ParseURL(redisURL(t))
	if err != nil {
		t.Fatal(err)
	}
	c := redis.NewClient(o)
	t.Cleanup(func() { c.Close() })
	return c
}

var seq atomic.Int32

// newStore returns a Store under a prefix of its own to the test, whose keys are deleted at the end.
func newStore(t testing.TB) (*redisidempotency.Store, *redis.Client, string) {
	t.Helper()
	c := newClient(t)
	p := fmt.Sprintf("t_idem_%d_%d", os.Getpid(), seq.Add(1))
	t.Cleanup(func() {
		keys, _ := c.Keys(context.Background(), p+":*").Result()
		if len(keys) > 0 {
			c.Del(context.Background(), keys...)
		}
	})
	return redisidempotency.NewWith(c, redisidempotency.Options{Prefix: p, Log: quiet}), c, p
}

// clockCtx is a context whose bites.Now is a bitetest.Clock, as a request's is in an app built
// with that Clock.
func clockCtx(t *testing.T) (context.Context, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	got := make(chan context.Context, 1)
	app := bites.New(bites.Options{Clock: clk, Logger: quiet})
	app.Manage(bites.Service{Name: "test-clock", Start: func(ctx context.Context) error {
		got <- ctx
		return nil
	}})
	bitetest.New(t, app)
	select {
	case c := <-got:
		return c, clk
	case <-time.After(5 * time.Second):
		t.Fatal("the app that carries the test's clock did not start in 5s")
		return nil, nil
	}
}

func TestTheStoreKeepsTheContractOfEveryIdempotencyStore(t *testing.T) {
	bitetest.TestIdempotencyStore(t, func(t *testing.T) idempotency.Store {
		s, _, _ := newStore(t)
		return s
	})
}

// A cluster is optional: BITES_REDIS_CLUSTER_ADDR names a node of one.
func TestTheStoreKeepsTheContractOnACluster(t *testing.T) {
	addr := os.Getenv("BITES_REDIS_CLUSTER_ADDR")
	if addr == "" {
		const msg = "BITES_REDIS_CLUSTER_ADDR names no Redis Cluster node, so this test is skipped; for example BITES_REDIS_CLUSTER_ADDR=127.0.0.1:56381"
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + msg)
		}
		t.Skip(msg)
	}
	c := redis.NewClusterClient(&redis.ClusterOptions{Addrs: []string{addr}})
	t.Cleanup(func() { c.Close() })
	bitetest.TestIdempotencyStore(t, func(t *testing.T) idempotency.Store {
		return redisidempotency.NewWith(c, redisidempotency.Options{Prefix: fmt.Sprintf("t_idem_cl_%d_%d", os.Getpid(), seq.Add(1)), Log: quiet})
	})
}

func TestNewRefusesANilClientNamingTheLine(t *testing.T) {
	check := func(want string, f func()) {
		t.Helper()
		defer func() {
			msg := fmt.Sprint(recover())
			if !strings.Contains(msg, want) || !strings.Contains(msg, "registered at idempotency_test.go:") {
				t.Errorf("panic = %q; want it to contain %q and the line", msg, want)
			}
		}()
		f()
	}
	check(`redis/idempotency.New: client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})`, func() { redisidempotency.New(nil) })
	var typedNil *redis.Client
	check("redis/idempotency.NewWith: client is nil", func() { redisidempotency.NewWith(typedNil, redisidempotency.Options{}) })
}

func TestCheckPingsTheServerAndNamesTheStoreWhenItDoesNotAnswer(t *testing.T) {
	_, c, _ := newStore(t)
	if err := redisidempotency.NewWith(c, redisidempotency.Options{Log: quiet}).Check(context.Background()); err != nil {
		t.Fatalf("Check of a reachable server = %v", err)
	}
	dead := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() { dead.Close() })
	err := redisidempotency.New(dead).Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "redis/idempotency: Redis does not answer PING") {
		t.Fatalf("Check of an unreachable server = %v; want an error naming the Store and the PING", err)
	}
}

func TestCheckSaysAtWarnWhenTheServerMayEvictAClaim(t *testing.T) {
	_, c, _ := newStore(t)
	info, err := c.Info(context.Background(), "memory").Result()
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	st := redisidempotency.NewWith(c, redisidempotency.Options{Log: slog.New(slog.NewTextHandler(&log, nil))})
	if err := st.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	evicts := !strings.Contains(info, "maxmemory:0\r\n") && !strings.Contains(info, "maxmemory_policy:noeviction\r\n")
	warned := strings.Contains(log.String(), "level=WARN") && strings.Contains(log.String(), "set maxmemory-policy noeviction")
	if evicts != warned {
		t.Fatalf("the server may evict = %v, Check warned = %v; want the same. The log:\n%s", evicts, warned, log.String())
	}
}

func TestAnEntryIsOneHashUnderThePrefixAndTheKeysHashAndRedisFreesItAMinuteAfterItEnds(t *testing.T) {
	st, c, p := newStore(t)
	ctx, _ := clockCtx(t)
	if _, err := st.Claim(ctx, idempotency.Claim{Key: "the-clients-key", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: 10 * time.Second}); err != nil {
		t.Fatal(err)
	}
	keys, err := c.Keys(ctx, p+":*").Result()
	if err != nil || len(keys) != 1 || len(keys[0]) != len(p)+1+43 || strings.Contains(keys[0], "the-clients-key") {
		t.Fatalf("keys = %v, %v; want one key, the prefix, a colon and 43 characters of base64url", keys, err)
	}
	f, _ := c.HGetAll(ctx, keys[0]).Result()
	if f["s"] != "c" || f["f"] != "fp" || f["e"] == "" || len(f["t"]) != 16 {
		t.Fatalf("HGETALL = %v; want a claim with its end, fingerprint and 16-byte token", f)
	}
	if ms := c.PTTL(ctx, keys[0]).Val(); ms <= time.Minute || ms > 70*time.Second {
		t.Fatalf("PTTL = %v; want InFlight and a minute of grace, so Redis frees a key only after it has ended", ms)
	}
}

func TestTheScriptsAreSentAgainWhenRedisForgotThem(t *testing.T) {
	st, c, _ := newStore(t)
	ctx, _ := clockCtx(t)
	if err := c.ScriptFlush(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	if e, err := st.Claim(ctx, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute}); err != nil || e.State != idempotency.Claimed {
		t.Fatalf("Claim after SCRIPT FLUSH = (%v, %v)", e.State, err)
	}
	c.ScriptFlush(ctx)
	if err := st.Release(ctx, "k", idempotency.Token{0: 1}); err != nil {
		t.Fatalf("Release after SCRIPT FLUSH = %v", err)
	}
	c.ScriptFlush(ctx)
	if err := st.Complete(ctx, idempotency.Completion{Key: "k", Fingerprint: "fp", Answer: idempotency.Answer{Status: 200}, TTL: time.Hour}); err != nil {
		t.Fatalf("Complete after SCRIPT FLUSH = %v", err)
	}
}

func TestAnAnswerWithNoHeadersAndAnEmptyBodyComesBackAsItWasKept(t *testing.T) {
	st, _, _ := newStore(t)
	c, _ := clockCtx(t)
	for i, a := range []idempotency.Answer{
		{Status: 204},
		{Status: 200, ContentType: "text/plain", Headers: []idempotency.Header{}, Body: []byte{}},
		{Status: 303, Headers: []idempotency.Header{{Name: "Location", Value: "/x"}, {Name: "X-Empty", Value: ""}}, Body: []byte("\x00\xff binary")},
		{TooLarge: true},
	} {
		key := fmt.Sprintf("k%d", i)
		if err := st.Complete(c, idempotency.Completion{Key: key, Fingerprint: "fp", Answer: a, TTL: time.Hour}); err != nil {
			t.Fatal(err)
		}
		e, err := st.Claim(c, idempotency.Claim{Key: key, Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprintf("%#v", e.Answer) != fmt.Sprintf("%#v", a) {
			t.Errorf("answer %d came back as %#v; want %#v", i, e.Answer, a)
		}
	}
}

func TestAnAnswerAnotherProgramWroteIsAnErrorNamingTheKey(t *testing.T) {
	st, c, p := newStore(t)
	ctx, _ := clockCtx(t)
	st.Complete(ctx, idempotency.Completion{Key: "k", Fingerprint: "fp", Answer: idempotency.Answer{Status: 200}, TTL: time.Hour})
	keys, _ := c.Keys(ctx, p+":*").Result()
	c.HSet(ctx, keys[0], "a", "not an answer")
	_, err := st.Claim(ctx, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
	if err == nil || !strings.Contains(err.Error(), keys[0]) || !strings.Contains(err.Error(), "it was not written by this store") {
		t.Fatalf("Claim of a corrupt answer = %v", err)
	}
}

func TestATimeThatIsNotPositiveIsAnErrorAndWritesNothing(t *testing.T) {
	st, c, p := newStore(t)
	ctx, _ := clockCtx(t)
	if _, err := st.Claim(ctx, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}}); err == nil || !strings.Contains(err.Error(), "redis/idempotency: InFlight is 0s: an entry must live a positive time") {
		t.Fatalf("Claim with no InFlight = %v", err)
	}
	if err := st.Complete(ctx, idempotency.Completion{Key: "k", Fingerprint: "fp", TTL: -time.Second}); err == nil || !strings.Contains(err.Error(), "redis/idempotency: TTL is -1s") {
		t.Fatalf("Complete with a negative TTL = %v", err)
	}
	if keys, _ := c.Keys(ctx, p+":*").Result(); len(keys) != 0 {
		t.Fatalf("keys = %v; want none", keys)
	}
}

func TestTheMiddlewareOnTwoAppsSharingARedisRunsTheHandlerOnceAndReplaysOnTheOther(t *testing.T) {
	_, c, p := newStore(t)
	other := newClient(t) // a second instance has a client of its own
	type in struct{ Body struct{ Amount int } }
	type out struct{ Charged int }
	var mu sync.Mutex
	runs := 0
	pay := func(_ context.Context, i in) (bites.Created[out], error) {
		mu.Lock()
		defer mu.Unlock()
		runs++
		return bites.Created[out]{Body: out{Charged: i.Body.Amount}, Location: "/payments/1"}, nil
	}
	clients := make([]*bitetest.Client, 2)
	for i, rc := range []*redis.Client{c, other} {
		app := bites.New(bites.Options{Logger: quiet})
		store := redisidempotency.NewWith(rc, redisidempotency.Options{Prefix: p, Log: quiet})
		app.Public().Post("/payments", pay, bites.Use(idempotency.New(idempotency.Options{Required: true, Store: store})))
		clients[i] = bitetest.New(t, app)
	}
	req := bitetest.Request{Method: "POST", Target: "/payments", Body: []byte(`{"amount":5}`), Header: map[string][]string{"Content-Type": {"application/json"}, "Idempotency-Key": {"pay-1"}}}
	first := clients[0].Do(req)
	first.Expect(201)
	again := clients[1].Do(req)
	again.Expect(201)
	if again.Get("Idempotent-Replayed") != "true" || string(again.Body) != string(first.Body) || again.Get("Location") != "/payments/1" {
		t.Fatalf("the other instance answered %d %q replayed=%q; want the first answer replayed", again.Status, again.Body, again.Get("Idempotent-Replayed"))
	}
	if runs != 1 {
		t.Fatalf("the handler ran %d times; want once across both instances", runs)
	}
}

var benchAnswer = idempotency.Answer{Status: 201, ContentType: "application/json", Headers: []idempotency.Header{{Name: "Location", Value: "/payments/1"}, {Name: "X-Request-Id", Value: "abc"}}, Body: []byte(strings.Repeat("x", 200))}

// BenchmarkClaim is one Claim of a new key against a Redis on this machine, BenchmarkClaimDone one of
// a key that holds a 200-byte answer with two headers, and BenchmarkComplete one Complete of it.
func BenchmarkClaim(b *testing.B) {
	st, _, _ := newStore(b)
	ctx := context.Background()
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		st.Claim(ctx, idempotency.Claim{Key: fmt.Sprint("k", i), Fingerprint: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
	}
}

func BenchmarkClaimDone(b *testing.B) {
	st, _, _ := newStore(b)
	ctx := context.Background()
	st.Complete(ctx, idempotency.Completion{Key: "k", Fingerprint: "fp", Answer: benchAnswer, TTL: time.Hour})
	b.ReportAllocs()
	for b.Loop() {
		st.Claim(ctx, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
	}
}

func BenchmarkComplete(b *testing.B) {
	st, _, _ := newStore(b)
	ctx := context.Background()
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		st.Complete(ctx, idempotency.Completion{Key: fmt.Sprint("k", i), Fingerprint: "fp", Answer: benchAnswer, TTL: time.Hour})
	}
}

// onNode is a hook of one node's client: it counts the INFO commands sent to it and, when info is
// set, answers them with it.
type onNode struct {
	infos *atomic.Int32
	info  string
}

func (h onNode) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h onNode) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if cmd.Name() == "info" {
			h.infos.Add(1)
			if c, ok := cmd.(*redis.StringCmd); ok && h.info != "" {
				c.SetVal(h.info)
			}
		}
		return err
	}
}
func (h onNode) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// The two masters are one server dialled under two names, told to a ClusterClient as its slots, so
// the test needs no cluster: Check writes nothing that would need one.
func TestCheckAsksEveryMasterOfAClusterAndNamesTheOneThatMayEvict(t *testing.T) {
	_, one, _ := newStore(t)
	real := one.Options()
	const first, second = "master-a:6379", "master-b:6379"
	infos := map[string]*atomic.Int32{first: {}, second: {}}
	c := redis.NewClusterClient(&redis.ClusterOptions{
		ClusterSlots: func(context.Context) ([]redis.ClusterSlot, error) {
			return []redis.ClusterSlot{
				{Start: 0, End: 8191, Nodes: []redis.ClusterNode{{Addr: first}}},
				{Start: 8192, End: 16383, Nodes: []redis.ClusterNode{{Addr: second}}},
			}, nil
		},
		NewClient: func(o *redis.Options) *redis.Client {
			h := onNode{infos: infos[o.Addr]}
			if o.Addr == second {
				h.info = "maxmemory:1000\r\nmaxmemory_policy:allkeys-lru\r\n"
			}
			o.Username, o.Password = real.Username, real.Password
			o.Dialer = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, network, real.Addr)
			}
			n := redis.NewClient(o)
			n.AddHook(h)
			return n
		},
	})
	t.Cleanup(func() { c.Close() })
	var log bytes.Buffer
	st := redisidempotency.NewWith(c, redisidempotency.Options{Log: slog.New(slog.NewTextHandler(&log, nil))})
	if err := st.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a, b := infos[first].Load(), infos[second].Load(); a != 1 || b != 1 {
		t.Fatalf("INFO was read %d times on the first master and %d on the second, want once on each", a, b)
	}
	if l := log.String(); !strings.Contains(l, "server="+second) || !strings.Contains(l, "maxmemory_policy=allkeys-lru") {
		t.Fatalf("no Warn naming the master that may evict:\n%s", l)
	}
}

func TestARequestWhoseClaimLostItsReplyAndWasSentAgainRunsOnce(t *testing.T) {
	_, _, p := newStore(t)
	var f redisfault.Faults
	o, err := redis.ParseURL(redisURL(t))
	if err != nil {
		t.Fatal(err)
	}
	o.Dialer = f.Dialer
	c := redis.NewClient(o)
	t.Cleanup(func() { c.Close() })
	store := redisidempotency.NewWith(c, redisidempotency.Options{Prefix: p, Log: quiet})
	if err := store.Check(context.Background()); err != nil { // the scripts are in the server
		t.Fatal(err)
	}
	type in struct{ Body struct{ Amount int } }
	type out struct{ Charged int }
	var runs atomic.Int32
	app := bites.New(bites.Options{Logger: quiet})
	app.Public().Post("/payments", func(_ context.Context, i in) (bites.Created[out], error) {
		runs.Add(1)
		return bites.Created[out]{Body: out{Charged: i.Body.Amount}, Location: "/payments/1"}, nil
	}, bites.Use(idempotency.New(idempotency.Options{Required: true, Store: store})))
	client := bitetest.New(t, app)

	f.LoseReply("evalsha") // the next script is the request's claim
	client.Do(bitetest.Request{Method: "POST", Target: "/payments", Body: []byte(`{"amount":5}`), Header: map[string][]string{"Content-Type": {"application/json"}, "Idempotency-Key": {"pay-1"}}}).Expect(201)
	if runs.Load() != 1 || f.Lost() != 1 {
		t.Fatalf("the handler ran %d times and %d replies were lost; want 1 and 1", runs.Load(), f.Lost())
	}
}

func TestCheckSaysAtWarnThatAClientWithoutContextTimeoutEnabledIgnoresDeadlines(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		o, err := redis.ParseURL(redisURL(t))
		if err != nil {
			t.Fatal(err)
		}
		o.ContextTimeoutEnabled = enabled
		c := redis.NewClient(o)
		t.Cleanup(func() { c.Close() })
		var log bytes.Buffer
		app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&log, nil))})
		app.Manage(redisidempotency.NewWith(c, redisidempotency.Options{Log: slog.New(slog.NewTextHandler(&log, nil))}))
		bitetest.New(t, app)
		if warned := strings.Contains(log.String(), "level=WARN msg=\"redis/idempotency: the client has ContextTimeoutEnabled off"); warned == enabled {
			t.Errorf("ContextTimeoutEnabled %v: log = %q", enabled, log.String())
		}
	}
}
