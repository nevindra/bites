package ratelimit_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/redis/internal/redisfault"
	"github.com/nevindra/bites/modules/redis/ratelimit"
	"github.com/redis/go-redis/v9"
)

var ctx = context.Background()

// fixedClock is a bites.Clock that reads one time; its timers are a bitetest.Clock's, which never fire.
type fixedClock struct {
	bites.Clock
	now time.Time
}

func (c fixedClock) Now() time.Time { return c.now }

// clockAt holds, for each time a test takes at, a context bites.Now reads as that time: the
// context of a Worker of an App on a fixedClock, kept for the life of the test binary.
var clockAt sync.Map // time.Time (UTC) -> context.Context

// at returns a context that bites.Now reads as now, which is how a Store learns the time (I12).
func at(now time.Time) context.Context {
	now = now.UTC()
	if c, ok := clockAt.Load(now); ok {
		return c.(context.Context)
	}
	got := make(chan context.Context, 1)
	app := bites.New(bites.Options{Clock: fixedClock{bitetest.NewClock(), now}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Manage(job.Worker("clock", func(ctx context.Context) error { got <- ctx; <-ctx.Done(); return nil }))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	go app.Serve(context.Background(), ln)
	c, _ := clockAt.LoadOrStore(now, <-got)
	return c.(context.Context)
}

// take is st.Take at now on the app's clock.
func take(st *ratelimit.Store, now time.Time, tk limit.Take) (limit.Decision, error) {
	return st.Take(at(now), tk)
}

// redisURL is the Redis or Valkey the integration tests use. They are skipped without it, with a
// message naming the variable, so a run with no server says what it left out.
func redisURL(t *testing.T) string {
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

// newClient returns a client on the server of BITES_REDIS_URL, closed at the end of the test.
func newClient(t *testing.T) *redis.Client {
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

// newStore returns a Store on a prefix of its own to the test, whose keys are deleted at the end, so
// tests that share a server run in parallel without hearing each other.
func newStore(t *testing.T, o ratelimit.Options) (*ratelimit.Store, *redis.Client, string) {
	t.Helper()
	c := newClient(t)
	o.Prefix = fmt.Sprintf("t_rl_%d_%d", os.Getpid(), seq.Add(1))
	t.Cleanup(func() { deleteAll(c, o.Prefix) })
	return ratelimit.NewWith(c, o), c, o.Prefix
}

func deleteAll(c redis.UniversalClient, prefix string) {
	keys, _ := c.Keys(context.Background(), prefix+":*").Result()
	if len(keys) > 0 {
		c.Del(context.Background(), keys...)
	}
}

func TestTheStoreKeepsTheContractOfEveryRateLimitStore(t *testing.T) {
	bitetest.TestRateLimitStore(t, func(t *testing.T) limit.Store {
		st, _, _ := newStore(t, ratelimit.Options{})
		return st
	})
}

// A cluster is optional: BITES_REDIS_CLUSTER_ADDR names a node of one (a single node that owns every
// slot is enough, since a script that names keys of two slots is refused there as on any cluster).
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
	bitetest.TestRateLimitStore(t, func(t *testing.T) limit.Store {
		return ratelimit.NewWith(c, ratelimit.Options{Prefix: fmt.Sprintf("t_rl_c_%d_%d", os.Getpid(), seq.Add(1))})
	})
}

// commands counts the commands a client sends, one for a script that is sent by its hash.
type commands struct{ n atomic.Int32 }

func (c *commands) DialHook(next redis.DialHook) redis.DialHook { return next }
func (c *commands) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error { c.n.Add(1); return next(ctx, cmd) }
}
func (c *commands) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error { c.n.Add(int32(len(cmds))); return next(ctx, cmds) }
}

func TestATakeIsOneRoundTripWhetherItIsAllowedOrRefused(t *testing.T) {
	t.Parallel()
	st, c, _ := newStore(t, ratelimit.Options{})
	cmds := &commands{}
	c.AddHook(cmds)
	now := time.Unix(1_700_000_000, 0)
	take(st, now, limit.Take{Limiter: "login", Key: "warm", Burst: 1, Interval: time.Hour}) // the first use may send the script whole
	for i, want := range []bool{true, true, false, false} {
		before := cmds.n.Load()
		d, err := take(st, now, limit.Take{Limiter: "login", Key: "k", Burst: 2, Interval: time.Hour})
		if err != nil || d.Allowed != want {
			t.Fatalf("take %d: %+v, %v", i, d, err)
		}
		if n := cmds.n.Load() - before; n != 1 {
			t.Fatalf("take %d (allowed %v) sent %d commands, want 1", i, d.Allowed, n)
		}
	}
}

// Not parallel: SCRIPT FLUSH is the server's, so a parallel test would find its script gone.
func TestTheScriptIsSentAgainWhenRedisForgotIt(t *testing.T) {
	st, c, _ := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	if _, err := take(st, now, limit.Take{Limiter: "login", Key: "k", Burst: 5, Interval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if err := c.ScriptFlush(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	if d, err := take(st, now, limit.Take{Limiter: "login", Key: "k", Burst: 5, Interval: time.Hour}); err != nil || !d.Allowed || d.Remaining != 3 {
		t.Fatalf("a Take after SCRIPT FLUSH = %+v, %v, want Allowed with Remaining 3", d, err)
	}
}

func TestTwoStoresOnOneRedisShareTheirBucketsAndNeverBothGetTheLastRequest(t *testing.T) {
	t.Parallel()
	a, _, prefix := newStore(t, ratelimit.Options{})
	b := ratelimit.NewWith(newClient(t), ratelimit.Options{Prefix: prefix}) // an instance has a client of its own
	now := time.Unix(1_700_000_000, 0)
	for round := range 40 {
		key := fmt.Sprint("shared-", round)
		var allowed atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 8 {
			st := []*ratelimit.Store{a, b}[i%2]
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if d, err := take(st, now, limit.Take{Limiter: "login", Key: key, Burst: 3, Interval: time.Hour}); err != nil {
					t.Error(err)
				} else if d.Allowed {
					allowed.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if allowed.Load() != 3 {
			t.Fatalf("round %d: two instances were allowed %d requests of a burst of 3", round, allowed.Load())
		}
	}
}

func TestARateOnTwoInstancesLimitsOnceNotTwice(t *testing.T) {
	t.Parallel()
	a, _, prefix := newStore(t, ratelimit.Options{})
	b := ratelimit.NewWith(newClient(t), ratelimit.Options{Prefix: prefix})
	opts := func(s limit.Store) limit.RateOptions {
		return limit.RateOptions{Name: "login", Limit: 3, Period: time.Minute, Store: s, OnStoreError: limit.FailClosed}
	}
	one, two := limit.NewRate(opts(a)), limit.NewRate(opts(b))
	for i := range 3 {
		l := []*limit.Rate{one, two}[i%2]
		if err := l.Allow(ctx, "ana@example.com"); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
	}
	var se *bites.StatusError
	for _, l := range []*limit.Rate{one, two} {
		if err := l.Allow(ctx, "ana@example.com"); !errors.As(err, &se) || se.Status != 429 {
			t.Fatalf("the fourth request, on either instance, was %v, want a 429", err)
		}
	}
	if err := two.Allow(ctx, "budi@example.com"); err != nil {
		t.Fatalf("another key was limited: %v", err)
	}
}

func TestLimitersWithDifferentNamesOnOneStoreDoNotShareABucket(t *testing.T) {
	t.Parallel()
	st, _, _ := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	as := func(limiter, key string) limit.Take {
		return limit.Take{Limiter: limiter, Key: key, Burst: 1, Interval: time.Hour}
	}
	if d, _ := take(st, now, as("login", "ana@example.com")); !d.Allowed {
		t.Fatal("the first request was refused")
	}
	if d, _ := take(st, now, as("login", "ana@example.com")); d.Allowed {
		t.Fatal("the second request of one name was allowed")
	}
	if d, err := take(st, now, as("invite", "ana@example.com")); err != nil || !d.Allowed {
		t.Fatalf("the same key under another Limiter shared the bucket: %+v, %v", d, err)
	}
	// A Limiter that ends where a key begins is not the same bucket as the two joined.
	take(st, now, as("a", "b\x00c"))
	if d, _ := take(st, now, as("a\x00b", "c")); !d.Allowed {
		t.Fatal("a Limiter and a key were shifted into one another")
	}
}

func TestACostSpendsThatManyRequestsInOneScript(t *testing.T) {
	t.Parallel()
	st, _, _ := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	if d, err := take(st, now, limit.Take{Limiter: "export", Key: "k", Burst: 10, Interval: time.Second, Cost: 7}); err != nil || !d.Allowed || d.Remaining != 3 {
		t.Fatalf("a Cost of 7 from 10: %+v, %v", d, err)
	}
	if d, err := take(st, now, limit.Take{Limiter: "export", Key: "k", Burst: 10, Interval: time.Second, Cost: 4}); err != nil || d.Allowed {
		t.Fatalf("a Cost of 4 with 3 left: %+v, %v", d, err)
	}
}

func TestStoresWithDifferentPrefixesDoNotShareABucket(t *testing.T) {
	t.Parallel()
	a, c, prefix := newStore(t, ratelimit.Options{})
	b := ratelimit.NewWith(c, ratelimit.Options{Prefix: prefix + "_other"})
	t.Cleanup(func() { deleteAll(c, prefix+"_other") })
	now := time.Unix(1_700_000_000, 0)
	take(a, now, limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: time.Hour})
	if d, err := take(b, now, limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: time.Hour}); err != nil || !d.Allowed {
		t.Fatalf("a Store on another prefix shared the bucket: %+v, %v", d, err)
	}
}

func TestTheKeyIsNotStoredInTheClear(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t, ratelimit.Options{})
	take(st, time.Now(), limit.Take{Limiter: "login", Key: "ana@example.com", Burst: 3, Interval: time.Minute})
	keys, err := c.Keys(ctx, prefix+":*").Result()
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys = %v, %v, want one", keys, err)
	}
	if strings.Contains(keys[0], "ana") || strings.Contains(keys[0], "login") || len(keys[0]) != len(prefix)+1+43 {
		t.Fatalf("the key is %q, not the prefix and a base64url SHA-256", keys[0])
	}
	if v, _ := c.Get(ctx, keys[0]).Result(); strings.Contains(v, "ana") {
		t.Fatalf("the value is %q", v)
	}
}

func TestARefusedTakeWritesNothing(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	take(st, now, limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: time.Hour})
	keys, _ := c.Keys(ctx, prefix+":*").Result()
	before, _ := c.Get(ctx, keys[0]).Result()
	ttl, _ := c.PTTL(ctx, keys[0]).Result()
	for range 20 {
		if d, _ := take(st, now, limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: time.Hour}); d.Allowed {
			t.Fatal("a request over the burst was allowed")
		}
	}
	after, _ := c.Get(ctx, keys[0]).Result()
	ttl2, _ := c.PTTL(ctx, keys[0]).Result()
	if before != after || ttl2 > ttl {
		t.Fatalf("refused requests wrote the bucket: %s became %s, TTL %v became %v", before, after, ttl, ttl2)
	}
}

func TestABucketKeyExpiresOneGraceAfterTheBucketIsFull(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t, ratelimit.Options{})
	// A bucket of 3 at one every 10 s, one request spent: full again in 10 s; the key stays 60 s more.
	if _, err := take(st, time.Now(), limit.Take{Limiter: "login", Key: "k", Burst: 3, Interval: 10 * time.Second}); err != nil {
		t.Fatal(err)
	}
	keys, _ := c.Keys(ctx, prefix+":*").Result()
	ttl, err := c.PTTL(ctx, keys[0]).Result()
	if err != nil || ttl < 69*time.Second || ttl > 70*time.Second {
		t.Fatalf("TTL = %v, %v, want about 70s (10s of bucket and a minute of grace)", ttl, err)
	}
	// An hour's bucket is kept an hour and a minute, so a bucket is never deleted while it is not full.
	if _, err := take(st, time.Now(), limit.Take{Limiter: "login", Key: "h", Burst: 1, Interval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	all, _ := c.Keys(ctx, prefix+":*").Result()
	for _, k := range all {
		if ttl, _ := c.PTTL(ctx, k).Result(); ttl > 61*time.Minute+time.Second {
			t.Fatalf("TTL of %s = %v, want at most 61m", k, ttl)
		}
	}
}

func TestATakeThatCannotWorkIsAnErrorSayingWhatToChange(t *testing.T) {
	t.Parallel()
	st, _, _ := newStore(t, ratelimit.Options{})
	now := time.Now()
	for name, c := range map[string]struct {
		burst    int
		interval time.Duration
		now      time.Time
		want     string
	}{
		"no burst":            {0, time.Second, now, "burst is 0: a bucket holds at least one request"},
		"no interval":         {1, 0, now, "interval is 0s"},
		"under a microsecond": {1, 500 * time.Nanosecond, now, "give an interval of at least 1µs"},
		"a huge burst":        {1 << 40, 24 * time.Hour, now, "give a shorter interval or a smaller burst"},
		"a time too far on":   {1, time.Second, time.Unix(1<<40, 0), "outside the years 1970 to 2112"},
		"a time before 1970":  {1, time.Second, time.Unix(-1, 0), "outside the years 1970 to 2112"},
	} {
		if _, err := take(st, c.now, limit.Take{Limiter: "login", Key: "k", Burst: c.burst, Interval: c.interval}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Take = %v, want it to say %q", name, err, c.want)
		}
	}
}

func TestAnIntervalThatIsNotWholeMicrosecondsStillLimitsToTheBurst(t *testing.T) {
	t.Parallel()
	st, _, _ := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	// 7 requests a minute: an interval of 8571428571 ns, which is kept as 8571429 µs.
	allowed := 0
	for range 20 {
		if d, err := take(st, now, limit.Take{Limiter: "login", Key: "k", Burst: 7, Interval: time.Minute / 7}); err != nil {
			t.Fatal(err)
		} else if d.Allowed {
			allowed++
		}
	}
	if allowed != 7 {
		t.Fatalf("%d requests allowed of a burst of 7", allowed)
	}
}

func TestAFractionOfAMicrosecondIsRoundedUpSoTheLimitIsNeverLooser(t *testing.T) {
	t.Parallel()
	st, _, _ := newStore(t, ratelimit.Options{})
	at := time.Unix(1_700_000_000, 0)
	tk := limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: 1500 * time.Nanosecond}
	for _, c := range []struct {
		after   time.Duration
		allowed bool
	}{{0, true}, {time.Microsecond, false}, {2 * time.Microsecond, true}} {
		if d, err := take(st, at.Add(c.after), tk); err != nil || d.Allowed != c.allowed {
			t.Fatalf("%v later: allowed %v, %v; want %v", c.after, d.Allowed, err, c.allowed)
		}
	}
}

func TestAStoreErrorIsWrappedWithTheOperation(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0") // a port nothing listens on once it is closed
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	c := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1, DialTimeout: time.Second})
	defer c.Close()
	st := ratelimit.New(c)
	_, err = take(st, time.Now(), limit.Take{Limiter: "login", Key: "x", Burst: 1, Interval: time.Second})
	var op *net.OpError
	if err == nil || !strings.HasPrefix(err.Error(), "redis/ratelimit: take: ") || !errors.As(err, &op) {
		t.Fatalf("Take with no Redis = %v, want redis/ratelimit: take: wrapping the net error", err)
	}
	var se *bites.StatusError
	if errors.As(err, &se) {
		t.Fatal("a store error is a StatusError: the limiter would answer it as a client error and not a 500")
	}
}

func TestNewAndNewWithRefuseANilClientAndSayWhatToGive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		make func()
		want string
	}{
		{"New", func() { ratelimit.New(nil) }, "redis/ratelimit.New: client is nil: give the application's client, such as redis.NewClient("},
		{"NewWith", func() { ratelimit.NewWith(nil, ratelimit.Options{}) }, "redis/ratelimit.NewWith: client is nil"},
		{"a nil pointer", func() { ratelimit.New((*redis.Client)(nil)) }, "redis/ratelimit.New: client is nil"},
	} {
		func() {
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, tc.want) || !strings.Contains(msg, "registered at ratelimit_test.go:") {
					t.Errorf("%s: panic = %q; want it to say what to give and the caller's line", tc.name, msg)
				}
			}()
			tc.make()
			t.Errorf("%s did not panic", tc.name)
		}()
	}
}

func TestCheckPingsRedisAndNamesTheStoreWhenItDoesNotAnswer(t *testing.T) {
	t.Parallel()
	st, _, prefix := newStore(t, ratelimit.Options{})
	if err := st.Check(ctx); err != nil {
		t.Fatalf("Check on a Redis that answers: %v", err)
	}
	if st.ComponentName() != "redisratelimit/"+prefix {
		t.Fatalf("ComponentName = %q", st.ComponentName())
	}
	l, err := net.Listen("tcp", "127.0.0.1:0") // a port nothing listens on once it is closed
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	c := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1, DialTimeout: time.Second})
	defer c.Close()
	err = ratelimit.New(c).Check(ctx)
	if err == nil || !strings.HasPrefix(err.Error(), "redis/ratelimit: Redis does not answer PING: ") || !strings.Contains(err.Error(), "check the address and the credentials") {
		t.Fatalf("Check on a Redis that is down = %v", err)
	}
	// A Store given to Manage stops the start, naming itself.
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public()
	app.Manage(ratelimit.New(c))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := app.Serve(ctx, ln); err == nil || !strings.Contains(err.Error(), "redisratelimit/bites:ratelimit") {
		t.Fatalf("an app with a Store whose Redis is down started: %v", err)
	}
}

// BenchmarkTake is the cost of one Take against a Redis on this machine, over distinct keys and over
// one key shared by every goroutine.
func BenchmarkTake(b *testing.B) {
	u := os.Getenv("BITES_REDIS_URL")
	if u == "" {
		b.Skip("BITES_REDIS_URL names no Redis or Valkey")
	}
	o, err := redis.ParseURL(u)
	if err != nil {
		b.Fatal(err)
	}
	c := redis.NewClient(o)
	defer c.Close()
	prefix := fmt.Sprintf("t_rl_bench_%d", os.Getpid())
	defer deleteAll(c, prefix)
	st := ratelimit.NewWith(c, ratelimit.Options{Prefix: prefix})
	now := time.Now()
	b.Run("a new key each time", func(b *testing.B) {
		for i := 0; b.Loop(); i++ {
			if _, err := take(st, now, limit.Take{Limiter: "login", Key: "k" + strconv.Itoa(i), Burst: 5, Interval: time.Minute}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("a refused request", func(b *testing.B) {
		take(st, now, limit.Take{Limiter: "login", Key: "refused", Burst: 1, Interval: time.Hour})
		for b.Loop() {
			if _, err := take(st, now, limit.Take{Limiter: "login", Key: "refused", Burst: 1, Interval: time.Hour}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("one key from 16 goroutines", func(b *testing.B) {
		b.SetParallelism(16)
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := take(st, now, limit.Take{Limiter: "login", Key: "hot", Burst: 5, Interval: time.Minute}); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}

func TestATakeWhoseReplyWasLostIsNotSentAgain(t *testing.T) {
	t.Parallel()
	sound, _, prefix := newStore(t, ratelimit.Options{})
	var f redisfault.Faults
	o, err := redis.ParseURL(redisURL(t))
	if err != nil {
		t.Fatal(err)
	}
	o.Dialer = f.Dialer
	c := redis.NewClient(o)
	t.Cleanup(func() { c.Close() })
	faulty := ratelimit.NewWith(c, ratelimit.Options{Prefix: prefix})
	now := time.Unix(1_700_000_000, 0)
	tk := limit.Take{Limiter: "login", Key: "k", Burst: 3, Interval: time.Hour}
	if _, err := take(faulty, now, limit.Take{Limiter: "login", Key: "warm", Burst: 1, Interval: time.Hour}); err != nil { // the script is in the server
		t.Fatal(err)
	}
	f.LoseReply("evalsha")
	if d, err := take(faulty, now, tk); err == nil || f.Lost() != 1 {
		t.Fatalf("Take whose reply was lost = %+v, %v (%d replies lost); want the error of the lost reply", d, err, f.Lost())
	}
	if d, err := take(sound, now, tk); err != nil || d.Remaining != 1 {
		t.Fatalf("the next Take = %+v, %v; want 1 remaining of 3: the lost one took one request and not two", d, err)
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
		app.Manage(ratelimit.New(c))
		bitetest.New(t, app)
		if warned := strings.Contains(log.String(), "level=WARN msg=\"redis/ratelimit: the client has ContextTimeoutEnabled off"); warned == enabled {
			t.Errorf("ContextTimeoutEnabled %v: log = %q", enabled, log.String())
		}
	}
}
