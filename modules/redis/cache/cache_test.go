package cache_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/cache/cachetest"
	rediscache "github.com/nevindra/bites/modules/redis/cache"
	"github.com/nevindra/bites/modules/redis/internal/redisfault"
	"github.com/redis/go-redis/v9"
)

// redisURL is the Redis or Valkey the tests use; they are skipped, naming the variable, without it.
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

// prefixed keeps each test's keys apart on a shared server, as a Cache's Prefix does in an
// application, and deletes them at the end.
type prefixed struct {
	cache.Store
	p string
}

func (s prefixed) Get(ctx context.Context, k string) (cache.Entry, bool, error) {
	return s.Store.Get(ctx, s.p+k)
}
func (s prefixed) Set(ctx context.Context, k string, v []byte, ttl time.Duration) error {
	return s.Store.Set(ctx, s.p+k, v, ttl)
}
func (s prefixed) Add(ctx context.Context, k string, v []byte, ttl time.Duration) (bool, error) {
	return s.Store.Add(ctx, s.p+k, v, ttl)
}
func (s prefixed) Delete(ctx context.Context, k string) (bool, error) {
	return s.Store.Delete(ctx, s.p+k)
}
func (s prefixed) DeleteIf(ctx context.Context, k string, v []byte) (bool, error) {
	return s.Store.DeleteIf(ctx, s.p+k, v)
}
func (s prefixed) ExtendIf(ctx context.Context, k string, v []byte, ttl time.Duration) (bool, error) {
	return s.Store.ExtendIf(ctx, s.p+k, v, ttl)
}
func (s prefixed) Increment(ctx context.Context, k string, d int64, ttl time.Duration) (int64, error) {
	return s.Store.Increment(ctx, s.p+k, d, ttl)
}

func newStore(t *testing.T) (cache.Store, *redis.Client, string) {
	t.Helper()
	c := newClient(t)
	p := fmt.Sprintf("t_cache_%d_%d:", os.Getpid(), seq.Add(1))
	t.Cleanup(func() {
		keys, _ := c.Keys(context.Background(), p+"*").Result()
		if len(keys) > 0 {
			c.Del(context.Background(), keys...)
		}
	})
	return prefixed{rediscache.New(c), p}, c, p
}

func TestTheStoreKeepsTheContractOfEveryCacheStore(t *testing.T) {
	cachetest.TestStore(t, func(t *testing.T) cache.Store {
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
	cachetest.TestStore(t, func(t *testing.T) cache.Store {
		p := fmt.Sprintf("t_cache_cl_%d_%d:", os.Getpid(), seq.Add(1))
		return prefixed{rediscache.New(c), p}
	})
}

func TestNewRefusesANilClient(t *testing.T) {
	defer func() {
		msg := fmt.Sprint(recover())
		if !strings.Contains(msg, `redis/cache.New: client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})`) || !strings.Contains(msg, "registered at cache_test.go:") {
			t.Fatalf("panic = %q", msg)
		}
	}()
	rediscache.New(nil)
}

func TestNewRefusesATypedNilClient(t *testing.T) {
	var c *redis.Client
	defer func() {
		if msg := fmt.Sprint(recover()); !strings.Contains(msg, "redis/cache.New: client is nil") {
			t.Fatalf("panic = %q", msg)
		}
	}()
	rediscache.New(c)
}

func TestCheckPingsTheServerAndNamesTheStoreWhenItDoesNotAnswer(t *testing.T) {
	_, c, _ := newStore(t)
	if err := rediscache.New(c).Check(context.Background()); err != nil {
		t.Fatalf("Check of a reachable server = %v", err)
	}
	dead := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() { dead.Close() })
	err := rediscache.New(dead).Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "redis/cache: the server does not answer a PING") {
		t.Fatalf("Check of an unreachable server = %v; want an error naming the Store and the PING", err)
	}
}

func TestAnEntryIsAHashOfItsEndAndItsBytesAndRedisFreesItWhenItsTTLEnds(t *testing.T) {
	st, c, p := newStore(t)
	ctx, _ := cachetest.Context(t)
	if err := st.Set(ctx, "k", []byte("v"), 1500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	f, err := c.HGetAll(ctx, p+"k").Result()
	if err != nil || len(f) != 2 || f["d"] != "v" || f["e"] == "" {
		t.Fatalf("HGETALL = %v, %v; want the fields e and d", f, err)
	}
	if ms := c.PTTL(ctx, p+"k").Val(); ms <= 0 || ms > 1500*time.Millisecond {
		t.Fatalf("PTTL = %v; want a TTL of at most 1.5s so Redis frees the key", ms)
	}
}

func TestTheScriptsAreSentAgainWhenRedisForgotThem(t *testing.T) {
	st, c, _ := newStore(t)
	ctx, _ := cachetest.Context(t)
	st.Set(ctx, "k", []byte("1"), time.Minute)
	if err := c.ScriptFlush(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.Add(ctx, "j", []byte("x"), time.Minute); err != nil || !ok {
		t.Fatalf("Add after SCRIPT FLUSH = (%v, %v); want (true, nil)", ok, err)
	}
	if n, err := st.Increment(ctx, "n", 2, time.Minute); err != nil || n != 2 {
		t.Fatalf("Increment after SCRIPT FLUSH = (%d, %v)", n, err)
	}
}

func TestTwoStoresOnOneRedisShareTheirKeysAndNeverBothTakeALock(t *testing.T) {
	a, c, p := newStore(t)
	other := newClient(t) // a second instance has a client of its own
	b := prefixed{rediscache.New(other), p}
	ctx, _ := cachetest.Context(t)
	ca, cb := cache.New(cache.Options{Store: a}), cache.New(cache.Options{Store: b})
	_ = c
	for round := range 40 {
		key := fmt.Sprintf("job%d", round)
		la, ea := ca.TryLock(ctx, key, time.Minute)
		lb, eb := cb.TryLock(ctx, key, time.Minute)
		if (ea == nil) == (eb == nil) {
			t.Fatalf("round %d: instance a got the lock = %v, instance b = %v; want exactly one", round, ea == nil, eb == nil)
		}
		if la != nil {
			la.Release(ctx)
		}
		if lb != nil {
			lb.Release(ctx)
		}
	}
	if err := ca.Set(ctx, "shared", 7, time.Minute); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := cb.Get[int](ctx, "shared"); err != nil || !ok || v != 7 {
		t.Fatalf("the other instance read (%d, %v, %v); want the value the first set", v, ok, err)
	}
}

func BenchmarkGet(b *testing.B) {
	o, err := redis.ParseURL(os.Getenv("BITES_REDIS_URL"))
	if err != nil {
		b.Skip("BITES_REDIS_URL names no Redis or Valkey")
	}
	c := redis.NewClient(o)
	defer c.Close()
	ctx := context.Background()
	st := rediscache.New(c)
	k := fmt.Sprintf("t_cache_bench_%d", os.Getpid())
	defer c.Del(ctx, k)
	st.Set(ctx, k, []byte(`{"id":1}`), time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		st.Get(ctx, k)
	}
}

func TestTheStoreHoldsTheLockSpec(t *testing.T) {
	cachetest.TestLock(t, func(t *testing.T) cache.Store {
		s, _, _ := newStore(t)
		return s
	})
}

func TestATTLUnderAMicrosecondIsClampedToOneMicrosecond(t *testing.T) {
	st, _, _ := newStore(t)
	ctx, _ := cachetest.Context(t)
	if ok, err := st.Add(ctx, "lock", []byte("tok"), time.Nanosecond); err != nil || !ok {
		t.Fatalf("Add with 1ns TTL = (%v, %v); want (true, nil)", ok, err)
	}
	if ok, err := st.Add(ctx, "lock", []byte("other"), time.Minute); err != nil || ok {
		t.Fatalf("second Add while 1ns lock is live = (%v, %v); want (false, nil)", ok, err)
	}
	if _, ok, err := st.Get(ctx, "lock"); err != nil || !ok {
		t.Fatalf("Get of 1ns entry = (%v, %v); want live", ok, err)
	}
}

// faultyStore is a Store whose client has the faults of f, with the store of newStore beside it on
// the same keys. Both its Add and Increment scripts are in the server before it returns, so a reply
// f loses is a script's and not a NOSCRIPT.
func faultyStore(t *testing.T, f *redisfault.Faults) (faulty, sound cache.Store) {
	t.Helper()
	sound, _, p := newStore(t)
	o, err := redis.ParseURL(redisURL(t))
	if err != nil {
		t.Fatal(err)
	}
	o.Dialer = f.Dialer
	c := redis.NewClient(o)
	t.Cleanup(func() { c.Close() })
	faulty = prefixed{rediscache.New(c), p}
	ctx := context.Background()
	if _, err := faulty.Add(ctx, "warm", []byte("w"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := faulty.DeleteIf(ctx, "warm", []byte("w")); err != nil {
		t.Fatal(err)
	}
	if _, err := faulty.Increment(ctx, "warm-n", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	return faulty, sound
}

func TestAnAddWhoseReplyWasLostAndWasSentAgainStillSaysItTookTheKey(t *testing.T) {
	var f redisfault.Faults
	s, _ := faultyStore(t, &f)
	ctx := context.Background()
	f.LoseReply("evalsha")
	if ok, err := s.Add(ctx, "k", []byte("v"), time.Minute); err != nil || !ok || f.Lost() != 1 {
		t.Fatalf("Add whose reply was lost = %v, %v (%d replies lost); want true: the script that was sent again is the one that took the key", ok, err, f.Lost())
	}
	if ok, err := s.Add(ctx, "k", []byte("v"), time.Minute); err != nil || ok {
		t.Fatalf("a second Add of the same value = %v, %v; want false: it is another call", ok, err)
	}
}

func TestADeleteIfWhoseReplyWasLostAndWasSentAgainStillSaysItRemovedTheEntry(t *testing.T) {
	var f redisfault.Faults
	s, _ := faultyStore(t, &f)
	ctx := context.Background()
	if _, err := s.Add(ctx, "k", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	f.LoseReply("evalsha")
	if ok, err := s.DeleteIf(ctx, "k", []byte("v")); err != nil || !ok || f.Lost() != 1 {
		t.Fatalf("DeleteIf whose reply was lost = %v, %v (%d replies lost); want true", ok, err, f.Lost())
	}
	if ok, err := s.DeleteIf(ctx, "k", []byte("v")); err != nil || ok {
		t.Fatalf("a second DeleteIf = %v, %v; want false: it is another call", ok, err)
	}
	if _, found, err := s.Get(ctx, "k"); err != nil || found {
		t.Fatalf("Get after DeleteIf = %v, %v; want no entry", found, err)
	}
	if ok, err := s.Add(ctx, "k", []byte("w"), time.Minute); err != nil || !ok {
		t.Fatalf("Add after DeleteIf = %v, %v; want the key free", ok, err)
	}
}

func TestALockTakenAndReleasedThroughLostRepliesIsHeldOnceAndFreedOnce(t *testing.T) {
	var f redisfault.Faults
	s, sound := faultyStore(t, &f)
	ctx := context.Background()
	c := cache.New(cache.Options{Store: s})
	f.LoseReply("evalsha")
	l, err := c.TryLock(ctx, "job", time.Minute)
	if err != nil {
		t.Fatalf("TryLock of a free lock whose reply was lost = %v; want it held", err)
	}
	if _, err := cache.New(cache.Options{Store: sound}).TryLock(ctx, "job", time.Minute); !errors.Is(err, cache.ErrLocked) {
		t.Fatalf("another instance's TryLock = %v; want ErrLocked", err)
	}
	f.LoseReply("evalsha")
	if err := l.Release(ctx); err != nil {
		t.Fatalf("Release whose reply was lost = %v; want nil: it freed the lock", err)
	}
	if _, err := c.TryLock(ctx, "job", time.Minute); err != nil {
		t.Fatalf("TryLock after Release = %v", err)
	}
	if f.Lost() != 2 {
		t.Fatalf("%d replies were lost; want 2", f.Lost())
	}
}

func TestAnIncrementWhoseReplyWasLostIsNotSentAgain(t *testing.T) {
	var f redisfault.Faults
	s, sound := faultyStore(t, &f)
	ctx := context.Background()
	f.LoseReply("evalsha")
	if n, err := s.Increment(ctx, "n", 1, time.Minute); err == nil || f.Lost() != 1 {
		t.Fatalf("Increment whose reply was lost = %d, %v (%d replies lost); want the error of the lost reply", n, err, f.Lost())
	}
	if n, err := sound.Increment(ctx, "n", 0, time.Minute); err != nil || n != 1 {
		t.Fatalf("the counter is %d, %v; want 1: the one Increment counted once", n, err)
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
		app.Manage(rediscache.New(c))
		bitetest.New(t, app)
		if warned := strings.Contains(log.String(), "level=WARN msg=\"redis/cache: the client has ContextTimeoutEnabled off"); warned == enabled {
			t.Errorf("ContextTimeoutEnabled %v: log = %q", enabled, log.String())
		}
	}
}

func TestTwoStoresOfClientsThatPointApartHaveTwoComponentNames(t *testing.T) {
	name := func(c redis.UniversalClient) string {
		t.Cleanup(func() { c.Close() })
		return rediscache.New(c).ComponentName()
	}
	for _, x := range []struct{ got, want string }{
		{name(redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})), "rediscache/127.0.0.1:1"},
		{name(redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DB: 3})), "rediscache/127.0.0.1:1/3"},
		{name(redis.NewClusterClient(&redis.ClusterOptions{Addrs: []string{"127.0.0.1:2", "127.0.0.1:3"}})), "rediscache/127.0.0.1:2"},
		{name(redis.NewRing(&redis.RingOptions{Addrs: map[string]string{"b": "127.0.0.1:5", "a": "127.0.0.1:4"}})), "rediscache/127.0.0.1:4"},
	} {
		if x.got != x.want {
			t.Errorf("ComponentName = %q; want %q", x.got, x.want)
		}
	}
}
