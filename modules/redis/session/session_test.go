package session_test

import (
	"bytes"
	"context"
	"errors"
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
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/modules/redis/session"
	coresession "github.com/nevindra/bites/session"
	"github.com/redis/go-redis/v9"
)

var ctx = context.Background()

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
func newStore(t *testing.T) (*session.Store, *redis.Client, string) {
	t.Helper()
	c := newClient(t)
	prefix := fmt.Sprintf("t_sess_%d_%d", os.Getpid(), seq.Add(1))
	t.Cleanup(func() { deleteAll(c, prefix) })
	return session.NewWith(c, session.Options{Prefix: prefix}), c, prefix
}

func deleteAll(c redis.UniversalClient, prefix string) {
	keys, _ := c.Keys(context.Background(), "{"+prefix+"}:*").Result()
	if len(keys) > 0 {
		c.Del(context.Background(), keys...)
	}
}

func keysOf(t *testing.T, c redis.UniversalClient, prefix string) []string {
	t.Helper()
	keys, err := c.Keys(ctx, "{"+prefix+"}:*").Result()
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestTheStoreKeepsTheContractOfEverySessionStore(t *testing.T) {
	newStoreOf := func(t *testing.T) coresession.SessionStore {
		st, _, _ := newStore(t)
		return st
	}
	bitetest.TestSessionStore(t, newStoreOf)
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
	newStoreOf := func(t *testing.T) coresession.SessionStore {
		prefix := fmt.Sprintf("t_sess_c_%d_%d", os.Getpid(), seq.Add(1))
		t.Cleanup(func() { // one hash tag, so one master holds every key
			m, err := c.MasterForKey(ctx, "{"+prefix+"}:x")
			if err == nil {
				deleteAll(m, prefix)
			}
		})
		return session.NewWith(c, session.Options{Prefix: prefix})
	}
	bitetest.TestSessionStore(t, newStoreOf)
}

// appCtx returns a ctx that bites.Now reads as clk: the ctx of a Worker in an app on a
// bitetest.Clock.
func appCtx(t *testing.T) (context.Context, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	got := make(chan context.Context, 1)
	app := bites.New(bites.Options{Clock: clk})

	app.Manage(job.Worker("clock", func(c context.Context) error { got <- c; <-c.Done(); return nil }))
	bitetest.New(t, app)
	select {
	case c := <-got:
		return c, clk
	case <-time.After(5 * time.Second):
		t.Fatal("the app did not start")
		return nil, nil
	}
}

func TestExpiryIsJudgedOnTheAppClockNotRedisClock(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	actx, clk := appCtx(t) // 2026-01-01: long before the server's now
	if err := st.Save(actx, "a", "", []byte("x"), clk.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := st.Load(actx, "a"); err != nil || !found {
		t.Fatalf("a session live on the app's clock was not loaded: found=%v err=%v", found, err)
	}
	clk.Advance(2 * time.Hour)
	if _, found, _ := st.Load(actx, "a"); found {
		t.Fatal("a session past its expiry on the app's clock was loaded")
	}
	if n := len(keysOf(t, c, prefix)); n != 1 {
		t.Fatalf("%d keys; want the session still there, since Redis's own TTL has an hour to run", n)
	}
}

func TestTheKeyHasATTLOfTheExpiryAndATouchMovesIt(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	if err := st.Save(ctx, "a", "ana", []byte("x"), time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	ttls := func() (session, owner time.Duration) {
		for _, k := range keysOf(t, c, prefix) {
			d := c.PTTL(ctx, k).Val()
			if strings.Contains(k, ":owner:") {
				owner = d
			} else {
				session = d
			}
		}
		return
	}
	if s, o := ttls(); s < 59*time.Second || s > time.Minute || o < 59*time.Second || o > time.Minute {
		t.Fatalf("TTLs after a Save for a minute: session %v, owner's set %v", s, o)
	}
	if ok, err := st.Touch(ctx, "a", time.Now().Add(time.Hour)); err != nil || !ok {
		t.Fatalf("Touch = %v, %v", ok, err)
	}
	if s, o := ttls(); s < 59*time.Minute || o < 59*time.Minute {
		t.Fatalf("TTLs after a Touch to an hour: session %v, owner's set %v", s, o)
	}
	if err := st.Save(ctx, "b", "ana", []byte("y"), time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, o := ttls(); o < 59*time.Minute {
		t.Fatalf("a shorter session shortened the TTL of its owner's set to %v: the set must outlive its longest session", o)
	}
}

func TestRedisDeletesASessionWhenItsTimeEnds(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	if err := st.Save(ctx, "a", "ana", []byte("x"), time.Now().Add(700*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if n := len(keysOf(t, c, prefix)); n != 2 {
		t.Fatalf("%d keys after a Save, want the session and its owner's set", n)
	}
	time.Sleep(1200 * time.Millisecond)
	if keys := keysOf(t, c, prefix); len(keys) != 0 {
		t.Fatalf("keys %v remain after the session's expiry: Redis should have deleted them and nothing sweeps", keys)
	}
}

func TestAnExpiryInThePastKeepsNothingAndDeletesWhatTheIdHad(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	st.Save(ctx, "a", "ana", []byte("x"), time.Now().Add(time.Hour))
	if err := st.Save(ctx, "a", "ana", []byte("y"), time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := st.Load(ctx, "a"); found {
		t.Fatal("a session saved already expired was found")
	}
	for _, k := range keysOf(t, c, prefix) {
		if !strings.Contains(k, ":owner:") {
			t.Fatalf("the session key %s remains after a Save with an expiry in the past", k)
		}
	}
}

func TestTheIdAndTheOwnerAreNotStoredInTheClear(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	st.Save(ctx, "secret-session-id", "ana@example.com", []byte("payload"), time.Now().Add(time.Hour))
	keys := keysOf(t, c, prefix)
	if len(keys) != 2 {
		t.Fatalf("keys = %v, want the session and its owner's set", keys)
	}
	for _, k := range keys {
		if strings.Contains(k, "secret") || strings.Contains(k, "ana") {
			t.Fatalf("the key %q holds an id or an owner in the clear", k)
		}
		if strings.Contains(k, ":id:") {
			o, _ := c.HGet(ctx, k, "o").Result()
			if o == "" || strings.Contains(o, "ana") {
				t.Fatalf("the owner field is %q, want the hash of the owner", o)
			}
		} else if ms := c.ZRange(ctx, k, 0, -1).Val(); len(ms) != 1 || strings.Contains(ms[0], "secret") || len(ms[0]) != 43 {
			t.Fatalf("the owner's set holds %q, want one SHA-256", ms)
		}
	}
}

func TestEveryKeyOfAStoreSharesOneClusterHashTag(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	st.Save(ctx, "a", "ana", []byte("x"), time.Now().Add(time.Hour))
	st.Save(ctx, "b", "budi", []byte("y"), time.Now().Add(time.Hour))
	keys := keysOf(t, c, prefix)
	if len(keys) != 4 {
		t.Fatalf("keys = %v, want two sessions and two owners' sets", keys)
	}
	for _, k := range keys {
		if !strings.HasPrefix(k, "{"+prefix+"}:") {
			t.Fatalf("key %q does not start with the prefix as a hash tag", k)
		}
	}
}

func TestADeletedSessionLeavesItsOwnersSetAtOnceAndOneThatChangedHandsIsNotCounted(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	st.Save(ctx, "a1", "ana", []byte("x"), time.Now().Add(time.Hour))
	st.Save(ctx, "a2", "ana", []byte("y"), time.Now().Add(time.Hour))
	st.Save(ctx, "a3", "ana", []byte("z"), time.Now().Add(time.Hour))
	st.Delete(ctx, "a1")
	st.Save(ctx, "a2", "budi", []byte("y"), time.Now().Add(time.Hour)) // a2 changes hands
	set := "{" + prefix + "}:owner:"
	var ana string
	for _, k := range keysOf(t, c, prefix) {
		if strings.HasPrefix(k, set) && c.ZCard(ctx, k).Val() == 2 {
			ana = k
		}
	}
	if ana == "" {
		t.Fatal("ana's set does not hold two ids: Delete takes its id out at once, and a change of owner is found by the next DeleteOwner")
	}
	if n, err := st.DeleteOwner(ctx, "ana", ""); err != nil || n != 1 {
		t.Fatalf("DeleteOwner(ana) = %d, %v, want 1: only a3 is still hers", n, err)
	}
	if n := c.Exists(ctx, ana).Val(); n != 0 {
		t.Fatal("the stale members of ana's set were not removed by the DeleteOwner that found them")
	}
	if _, found, _ := st.Load(ctx, "a2"); !found {
		t.Fatal("DeleteOwner(ana) ended a2, which belongs to budi")
	}
}

func TestAnOwnersSetIsTrimmedOfExpiredSessionsWhenTheOwnerSavesAnother(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	actx, clk := appCtx(t)
	for i := range 5 {
		st.Save(actx, fmt.Sprint("old-", i), "ana", []byte("x"), clk.Now().Add(time.Minute))
	}
	clk.Advance(2 * time.Minute)
	st.Save(actx, "new", "ana", []byte("y"), clk.Now().Add(time.Hour))
	for _, k := range keysOf(t, c, prefix) {
		if strings.Contains(k, ":owner:") {
			if n := c.ZCard(ctx, k).Val(); n != 1 {
				t.Fatalf("the owner's set holds %d ids, want only the live one: it would grow for as long as the owner signs in", n)
			}
		}
	}
}

func TestATouchedSessionIsNotTrimmedFromItsOwnersSetAndSoIsRevoked(t *testing.T) {
	t.Parallel()
	st, _, _ := newStore(t)
	actx, clk := appCtx(t)
	st.Save(actx, "slid", "ana", []byte("x"), clk.Now().Add(time.Minute))
	if ok, err := st.Touch(actx, "slid", clk.Now().Add(3*time.Hour)); err != nil || !ok {
		t.Fatalf("Touch = %v, %v", ok, err)
	}
	clk.Advance(2 * time.Minute) // past the expiry it was saved with
	st.Save(actx, "other", "ana", []byte("y"), clk.Now().Add(time.Hour))
	if n, err := st.DeleteOwner(actx, "ana", ""); err != nil || n != 2 {
		t.Fatalf("DeleteOwner(ana) = %d, %v, want 2: a session that slid is still hers, and a revoke that misses it leaves a stolen cookie working", n, err)
	}
	if _, found, _ := st.Load(actx, "slid"); found {
		t.Fatal("a session that slid survived the revoke of its owner")
	}
}

// changeOwnerOnce is a hook that, the first time a client reads a session's owner field, makes a
// second client save the session for another owner, so a Touch finds its read stale.
type changeOwnerOnce struct {
	other *session.Store
	done  atomic.Bool
}

func (h *changeOwnerOnce) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *changeOwnerOnce) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(c context.Context, cmd redis.Cmder) error {
		err := next(c, cmd)
		if cmd.Name() == "hget" && h.done.CompareAndSwap(false, true) {
			h.other.Save(ctx, "a", "budi", []byte("x"), time.Now().Add(2*time.Hour))
		}
		return err
	}
}
func (h *changeOwnerOnce) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestATouchThatReadAStaleOwnerReadsAgainAndMovesTheRightSet(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	other := session.NewWith(newClient(t), session.Options{Prefix: prefix})
	st.Save(ctx, "a", "ana", []byte("x"), time.Now().Add(time.Hour))
	c.AddHook(&changeOwnerOnce{other: other})
	if ok, err := st.Touch(ctx, "a", time.Now().Add(3*time.Hour)); err != nil || !ok {
		t.Fatalf("Touch = %v, %v, want it to read the new owner and succeed", ok, err)
	}
	if n, err := other.DeleteOwner(ctx, "budi", ""); err != nil || n != 1 {
		t.Fatalf("DeleteOwner(budi) = %d, %v, want 1: the touch must have kept a in budi's set", n, err)
	}
}

func TestTwoStoresOnOneRedisShareTheirSessions(t *testing.T) {
	t.Parallel()
	a, _, prefix := newStore(t)
	b := session.NewWith(newClient(t), session.Options{Prefix: prefix}) // an instance has a client of its own
	a.Save(ctx, "a1", "ana", []byte("x"), time.Now().Add(time.Hour))
	if d, ok, err := b.Load(ctx, "a1"); err != nil || !ok || string(d) != "x" {
		t.Fatalf("an instance did not see a session another saved: %q, %v, %v", d, ok, err)
	}
	if n, err := b.DeleteOwner(ctx, "ana", ""); err != nil || n != 1 {
		t.Fatalf("DeleteOwner on the other instance = %d, %v", n, err)
	}
	if _, ok, _ := a.Load(ctx, "a1"); ok {
		t.Fatal("a session revoked on one instance was still loaded on another")
	}
}

func TestStoresWithDifferentPrefixesDoNotShareSessionsOrOwners(t *testing.T) {
	t.Parallel()
	a, c, prefix := newStore(t)
	b := session.NewWith(c, session.Options{Prefix: prefix + "_other"})
	t.Cleanup(func() { deleteAll(c, prefix+"_other") })
	a.Save(ctx, "a1", "ana", []byte("x"), time.Now().Add(time.Hour))
	b.Save(ctx, "b1", "ana", []byte("y"), time.Now().Add(time.Hour))
	if _, ok, _ := b.Load(ctx, "a1"); ok {
		t.Fatal("a Store on another prefix loaded a session of this one")
	}
	if n, _ := a.DeleteOwner(ctx, "ana", ""); n != 1 {
		t.Fatalf("DeleteOwner forgot %d sessions, want 1", n)
	}
	if _, ok, _ := b.Load(ctx, "b1"); !ok {
		t.Fatal("DeleteOwner on one prefix ended a session on another")
	}
}

func TestAnOwnerWithMoreSessionsThanOneBatchIsEndedWhole(t *testing.T) {
	t.Parallel()
	st, _, _ := newStore(t)
	const n = 1234
	for i := range n {
		if err := st.Save(ctx, fmt.Sprint("id-", i), "ana", []byte("x"), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := st.DeleteOwner(ctx, "ana", "id-77"); err != nil || got != n-1 {
		t.Fatalf("DeleteOwner = %d, %v, want %d", got, err, n-1)
	}
	if _, ok, _ := st.Load(ctx, "id-77"); !ok {
		t.Fatal("the kept session was ended")
	}
	if _, ok, _ := st.Load(ctx, "id-1000"); ok {
		t.Fatal("a session of the second batch survived")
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
	st := session.New(c)
	var op *net.OpError
	check := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.HasPrefix(err.Error(), "redis/session: "+name+": ") || !errors.As(err, &op) {
			t.Errorf("%s with no Redis = %v, want redis/session: %s: wrapping the net error", name, err, name)
		}
	}
	_, _, err = st.Load(ctx, "a")
	check("load", err)
	check("save", st.Save(ctx, "a", "", nil, time.Now().Add(time.Hour)))
	_, err = st.Touch(ctx, "a", time.Now().Add(time.Hour))
	check("touch", err)
	check("delete", st.Delete(ctx, "a"))
	_, err = st.DeleteOwner(ctx, "ana", "")
	check("delete owner", err)
}

func TestNewAndNewWithRefuseABadArgumentAndSayWhatToChange(t *testing.T) {
	t.Parallel()
	c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"}) // lazy: nothing connects
	defer c.Close()
	for _, tc := range []struct {
		name string
		make func()
		want string
	}{
		{"a nil client", func() { session.New(nil) }, "redis/session.New: client is nil: give the application's client, such as redis.NewClient("},
		{"a nil client of a client type", func() { session.New((*redis.Client)(nil)) }, "redis/session.New: client is nil"},
		{"a nil cluster client", func() { session.New((*redis.ClusterClient)(nil)) }, "redis/session.New: client is nil"},
		{"a nil client with options", func() { session.NewWith(nil, session.Options{}) }, "redis/session.NewWith: client is nil"},
		{"a prefix with an opening brace", func() { session.NewWith(c, session.Options{Prefix: "my{app"}) }, `Prefix "my{app" contains a brace`},
		{"a prefix with a closing brace", func() { session.NewWith(c, session.Options{Prefix: "{myapp}"}) }, `give a prefix such as "myapp" without '{' or '}'`},
	} {
		func() {
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, tc.want) || !strings.Contains(msg, "registered at session_test.go:") {
					t.Errorf("%s: panic = %q; want it to contain %q and the caller's line", tc.name, msg, tc.want)
				}
			}()
			tc.make()
			t.Errorf("%s: the constructor did not panic", tc.name)
		}()
	}
}

func TestCheckPingsRedisAndNamesTheStoreWhenItDoesNotAnswer(t *testing.T) {
	t.Parallel()
	st, _, prefix := newStore(t)
	if err := st.Check(ctx); err != nil {
		t.Fatalf("Check on a Redis that answers: %v", err)
	}
	if st.ComponentName() != "redissession/"+prefix {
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
	err = session.New(c).Check(ctx)
	if err == nil || !strings.HasPrefix(err.Error(), "redis/session: Redis does not answer PING: ") || !strings.Contains(err.Error(), "check the address and the credentials") {
		t.Fatalf("Check on a Redis that is down = %v", err)
	}
	// A Store given to Manage stops the start, naming itself.
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public()
	app.Manage(session.New(c))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := app.Serve(ctx, ln); err == nil || !strings.Contains(err.Error(), "redissession/bites:session") {
		t.Fatalf("an app with a Store whose Redis is down started: %v", err)
	}
}

type Login struct {
	UserID string `json:"user_id"`
}

func (l Login) SessionOwner() string { return l.UserID }

func TestASetFromALoadedSessionIsFourCommandsTheLoadTheRenewScriptAndTheTwoOfTheDelete(t *testing.T) {
	t.Parallel()
	st, c, _ := newStore(t)
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	coresession.NewSessions[Login](app, coresession.SessionOptions{Keys: []bites.Key{bites.Key(bytes.Repeat([]byte{7}, 32))}, Store: st})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    coresession.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	browser := bitetest.New(t, app).Fresh()
	browser.Post("/login/ana", nil).Expect(204)
	browser.Post("/login/ana", nil).Expect(204) // loads every script, so EVALSHA finds it from here on
	cmds := &commands{}
	c.AddHook(cmds)
	browser.Post("/login/ana", nil).Expect(204)
	if n := cmds.n.Load(); n != 4 {
		t.Fatalf("a Set from a loaded session sent %d commands; want 4: the load, the renew script, and the delete of the old id, which reads its owner and runs its script", n)
	}
}

func TestARenewFromAnIdRevokedBeforeItWritesNothingAndOneAfterItIsFoundByTheRevoke(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	exp := time.Now().Add(time.Hour)
	if err := st.Save(ctx, "old-id", "ana", []byte("x"), exp); err != nil {
		t.Fatal(err)
	}
	if kept, err := st.Renew(ctx, "old-id", "new-id", "ana", []byte("y"), exp); err != nil || !kept {
		t.Fatalf("Renew from a live id = (%v, %v); want kept", kept, err)
	}
	if n, err := st.DeleteOwner(ctx, "ana", ""); err != nil || n != 2 {
		t.Fatalf("DeleteOwner after the renew = (%d, %v); want both ids ended", n, err)
	}
	if kept, err := st.Renew(ctx, "new-id", "newer-id", "ana", []byte("z"), exp); err != nil || kept {
		t.Fatalf("Renew from a revoked id = (%v, %v); want nothing kept", kept, err)
	}
	keys := keysOf(t, c, prefix)
	if len(keys) != 1 || !strings.Contains(keys[0], ":rev:") || c.PTTL(ctx, keys[0]).Val() <= 0 {
		t.Fatalf("keys left after the revoke and a late renew: %q, want only ana's generation, with a TTL", keys)
	}
}

func TestARevokedOwnerIsSignedOutOnTheNextRequestThroughBites(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	logins := coresession.NewSessions[Login](app, coresession.SessionOptions{Keys: []bites.Key{bites.Key(bytes.Repeat([]byte{7}, 32))}, Store: st})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    coresession.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	app.Public().Get("/me", func(_ context.Context, in struct{ S coresession.Session[Login] }) (string, error) {
		if v, ok := in.S.Get(); ok {
			return v.UserID, nil
		}
		return "anonymous", nil
	})
	srv := bitetest.New(t, app)
	login := func(user string) *bitetest.Client { // a browser of its own
		b := srv.Fresh()
		b.Post("/login/"+user, nil).Expect(204)
		return b
	}
	me := func(b *bitetest.Client) string { return strings.Trim(b.Get("/me").Expect(200).Text(), `"`) }
	laptop, phone, budi := login("ana"), login("ana"), login("budi")
	if me(laptop) != "ana" || me(phone) != "ana" || me(budi) != "budi" {
		t.Fatal("the sessions were not kept in Redis")
	}
	if n := len(keysOf(t, c, prefix)); n != 5 {
		t.Fatalf("%d keys; want 3 sessions and 2 owners' sets", n)
	}
	n, err := logins.RevokeOwner(ctx, "ana")
	if err != nil || n != 2 {
		t.Fatalf("RevokeOwner = %d, %v; want 2", n, err)
	}
	if me(laptop) != "anonymous" || me(phone) != "anonymous" {
		t.Fatal("a revoked session was still signed in on the next request")
	}
	if me(budi) != "budi" {
		t.Fatal("another owner was signed out")
	}
}

// commands counts the commands a client sends.
type commands struct{ n atomic.Int32 }

func (c *commands) DialHook(next redis.DialHook) redis.DialHook { return next }
func (c *commands) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error { c.n.Add(1); return next(ctx, cmd) }
}
func (c *commands) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error { c.n.Add(int32(len(cmds))); return next(ctx, cmds) }
}

func TestEachCallIsOneRoundTripExceptTouchAndDeleteWhichAreTwoAndDeleteOwner(t *testing.T) {
	t.Parallel()
	st, c, _ := newStore(t)
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "warm", "ana", []byte("x"), exp) // the first use may send a script whole
	st.Touch(ctx, "warm", exp)
	st.Load(ctx, "warm")
	st.DeleteOwner(ctx, "nobody", "")
	st.Renew(ctx, "warm", "warm2", "ana", []byte("x"), exp)
	cmds := &commands{}
	c.AddHook(cmds)
	for _, tc := range []struct {
		name string
		want int32
		do   func() error
	}{
		{"Save", 1, func() error { return st.Save(ctx, "a", "ana", []byte("x"), exp) }},
		{"Save", 1, func() error { return st.Save(ctx, "b", "", []byte("x"), exp) }},
		{"Load", 1, func() error { _, _, err := st.Load(ctx, "a"); return err }},
		{"Renew", 1, func() error { _, err := st.Renew(ctx, "a", "a2", "ana", []byte("y"), exp); return err }},
		{"Touch", 2, func() error { _, err := st.Touch(ctx, "a", exp); return err }},
		{"Touch of an id with nothing", 1, func() error { _, err := st.Touch(ctx, "nothing", exp); return err }},
		{"Delete", 2, func() error { return st.Delete(ctx, "b") }},
		{"DeleteOwner of a few sessions", 3, func() error { _, err := st.DeleteOwner(ctx, "ana", ""); return err }},
		{"DeleteOwner of nobody's sessions", 1, func() error { _, err := st.DeleteOwner(ctx, "nobody", ""); return err }},
	} {
		before := cmds.n.Load()
		if err := tc.do(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if n := cmds.n.Load() - before; n != tc.want {
			t.Errorf("%s sent %d commands, want %d", tc.name, n, tc.want)
		}
	}
}

// onCommand is a hook that runs a function around the commands of one name.
type onCommand struct {
	name          string
	before, after func() error
	done          atomic.Bool
}

func (h *onCommand) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *onCommand) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(c context.Context, cmd redis.Cmder) error {
		if cmd.Name() != h.name || !h.done.CompareAndSwap(false, true) {
			return next(c, cmd)
		}
		if h.before != nil {
			if err := h.before(); err != nil {
				cmd.SetErr(err)
				return err
			}
		}
		err := next(c, cmd)
		if h.after != nil {
			h.after()
		}
		return err
	}
}
func (h *onCommand) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// The window DeleteOwner used to leave open: it has read the owner's set and not yet deleted what it
// read. A Renew or a Touch in it must be refused, and a sign-in in it must be kept.
func TestARenewBetweenARevokesReadAndItsDeletesIsRefused(t *testing.T) {
	t.Parallel()
	for _, keep := range []string{"", "kept"} {
		st, c, prefix := newStore(t)
		other := session.NewWith(newClient(t), session.Options{Prefix: prefix})
		exp := time.Now().Add(time.Hour)
		for _, id := range []string{"stolen", "kept"} {
			if err := st.Save(ctx, id, "ana", []byte("x"), exp); err != nil {
				t.Fatal(err)
			}
		}
		var renewed, renewedAsOther, touched bool
		var errs []error
		hook := &onCommand{name: "zrange", after: func() error {
			var e1, e2, e3, e4 error
			renewed, e1 = other.Renew(ctx, "stolen", "carried-on", "ana", []byte("y"), exp)
			renewedAsOther, e2 = other.Renew(ctx, "stolen", "carried-off", "budi", []byte("y"), exp)
			touched, e3 = other.Touch(ctx, "stolen", exp.Add(time.Hour))
			e4 = other.Save(ctx, "signed-in-after", "ana", []byte("z"), exp)
			errs = []error{e1, e2, e3, e4}
			return nil
		}}
		c.AddHook(hook)
		if _, err := st.DeleteOwner(ctx, "ana", keep); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(errs...); err != nil || !hook.done.Load() {
			t.Fatalf("the calls in the window: %v", err)
		}
		if renewed || renewedAsOther || touched {
			t.Fatalf("keep %q: a session revoked but not yet deleted was renewed (%v), renewed as another owner (%v) or touched (%v)", keep, renewed, renewedAsOther, touched)
		}
		for id, want := range map[string]bool{"stolen": false, "carried-on": false, "carried-off": false, "kept": keep == "kept", "signed-in-after": true} {
			if _, found, _ := st.Load(ctx, id); found != want {
				t.Errorf("keep %q: Load(%s) found %v, want %v", keep, id, found, want)
			}
		}
		if keep == "" {
			continue
		}
		if ok, err := st.Renew(ctx, "kept", "kept-2", "ana", []byte("y"), exp); err != nil || !ok {
			t.Fatalf("the kept session cannot be renewed after the revoke that kept it: %v %v", ok, err)
		}
		if ok, err := st.Touch(ctx, "kept-2", exp.Add(time.Hour)); err != nil || !ok {
			t.Fatalf("the session renewed from the kept one cannot be touched: %v %v", ok, err)
		}
	}
}

func TestARevokeThatFailsAfterItsFirstStepLeavesNothingThatCanBeRenewed(t *testing.T) {
	t.Parallel()
	st, c, _ := newStore(t)
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "a", "ana", []byte("x"), exp)
	down := errors.New("the connection dropped")
	c.AddHook(&onCommand{name: "zrange", before: func() error { return down }})
	if _, err := st.DeleteOwner(ctx, "ana", ""); !errors.Is(err, down) {
		t.Fatalf("DeleteOwner = %v", err)
	}
	if ok, err := st.Renew(ctx, "a", "a2", "ana", []byte("y"), exp); err != nil || ok {
		t.Fatalf("Renew after a half-done revoke = %v, %v", ok, err)
	}
	if ok, err := st.Touch(ctx, "a", exp); err != nil || ok {
		t.Fatalf("Touch after a half-done revoke = %v, %v", ok, err)
	}
	if n, err := st.DeleteOwner(ctx, "ana", ""); err != nil || n != 1 {
		t.Fatalf("the second DeleteOwner = %d, %v, want the session the first left", n, err)
	}
}

func TestNoSessionCarriedOnByConcurrentRenewsSurvivesARevoke(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	exp := time.Now().Add(time.Hour)
	const chains = 8
	for round := range 10 {
		owner := fmt.Sprint("ana-", round)
		for i := range 600 { // more than one batch, so renews run between the batches too
			if err := st.Save(ctx, fmt.Sprint(owner, "-idle-", i), owner, []byte("x"), exp); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		var renews atomic.Int64
		started := make(chan struct{}, chains)
		for ch := range chains {
			id := fmt.Sprint(owner, "-chain-", ch)
			if err := st.Save(ctx, id, owner, []byte("x"), exp); err != nil {
				t.Fatal(err)
			}
			wg.Go(func() {
				for n := 0; n < 3000; n++ { // bounded: a chain a revoke misses would never end
					next := fmt.Sprint(owner, "-chain-", ch, "-", n)
					kept, err := st.Renew(ctx, id, next, owner, []byte("x"), exp)
					if n == 0 {
						started <- struct{}{}
					}
					if err != nil {
						t.Error(err)
						return
					}
					if !kept { // the chain's session was revoked
						return
					}
					renews.Add(1)
					st.Touch(ctx, next, exp)
					if err := st.Delete(ctx, id); err != nil {
						t.Error(err)
						return
					}
					id = next
				}
			})
		}
		for range chains {
			<-started
		}
		if _, err := st.DeleteOwner(ctx, owner, ""); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		for _, k := range keysOf(t, c, prefix) {
			if strings.Contains(k, ":id:") || strings.Contains(k, ":owner:") {
				t.Fatalf("round %d, after %d renews: the key %s outlived the revoke", round, renews.Load(), k)
			}
		}
	}
}

func TestConcurrentSavesTouchesAndDeletesLeaveTheOwnersSetHoldingExactlyTheLiveSessions(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	exp := time.Now().Add(time.Hour)
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range 60 {
				id := fmt.Sprint(w, "-", i)
				if err := st.Save(ctx, id, "ana", []byte("x"), exp); err != nil {
					t.Error(err)
					return
				}
				if _, err := st.Touch(ctx, id, exp.Add(time.Minute)); err != nil {
					t.Error(err)
				}
				if i%3 != 0 {
					if err := st.Delete(ctx, id); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
	wg.Wait()
	var sessions, members int
	for _, k := range keysOf(t, c, prefix) {
		switch {
		case strings.Contains(k, ":id:"):
			sessions++
		case strings.Contains(k, ":owner:"):
			members = int(c.ZCard(ctx, k).Val())
		}
	}
	if sessions != 8*20 || members != sessions {
		t.Fatalf("%d sessions and %d members of the owner's set, want 160 of each", sessions, members)
	}
}

func TestATouchTrimsItsOwnersSetOfExpiredSessions(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	actx, clk := appCtx(t)
	st.Save(actx, "slides", "ana", []byte("x"), clk.Now().Add(time.Hour))
	for i := range 5 {
		st.Save(actx, fmt.Sprint("old-", i), "ana", []byte("x"), clk.Now().Add(time.Minute))
	}
	clk.Advance(2 * time.Minute)
	if ok, err := st.Touch(actx, "slides", clk.Now().Add(time.Hour)); err != nil || !ok {
		t.Fatalf("Touch = %v, %v", ok, err)
	}
	for _, k := range keysOf(t, c, prefix) {
		if strings.Contains(k, ":owner:") {
			if n := c.ZCard(ctx, k).Val(); n != 1 {
				t.Fatalf("the owner's set holds %d ids after a slide, want only the live one", n)
			}
		}
	}
}

func TestAnOwnersGenerationLivesAsLongAsItsSessionsAndALostOneStillEndsThemAll(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	short := time.Now().Add(time.Minute)
	st.Save(ctx, "a", "ana", []byte("x"), short)
	st.Save(ctx, "b", "ana", []byte("x"), short)
	if _, err := st.DeleteOwner(ctx, "ana", "a"); err != nil {
		t.Fatal(err)
	}
	var gen string
	for _, k := range keysOf(t, c, prefix) {
		if strings.Contains(k, ":rev:") {
			gen = k
		}
	}
	if ok, err := st.Touch(ctx, "a", time.Now().Add(time.Hour)); err != nil || !ok {
		t.Fatalf("Touch = %v, %v", ok, err)
	}
	if d := c.PTTL(ctx, gen).Val(); d < 59*time.Minute {
		t.Fatalf("the generation lives %v beside a session that lives an hour: it would start over", d)
	}
	st.Save(ctx, "c", "ana", []byte("x"), time.Now().Add(2*time.Hour))
	if d := c.PTTL(ctx, gen).Val(); d < 119*time.Minute {
		t.Fatalf("the generation lives %v beside a session that lives two hours", d)
	}
	st.DeleteOwner(ctx, "ana", "c") // generation 2
	c.Del(ctx, gen)                 // an eviction
	if n, err := st.DeleteOwner(ctx, "ana", ""); err != nil || n != 1 {
		t.Fatalf("DeleteOwner after the generation was lost = %d, %v, want the session of generation 2 ended too", n, err)
	}
}

func TestASessionWrittenWithNoGenerationIsEndedByARevoke(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "a", "ana", []byte("x"), exp)
	for _, k := range keysOf(t, c, prefix) {
		if strings.Contains(k, ":id:") {
			c.HDel(ctx, k, "g") // as this Store wrote it before it kept generations
		}
	}
	if ok, err := st.Touch(ctx, "a", exp); err != nil || !ok {
		t.Fatalf("a session with no generation cannot be touched: %v %v", ok, err)
	}
	if n, err := st.DeleteOwner(ctx, "ana", ""); err != nil || n != 1 {
		t.Fatalf("DeleteOwner = %d, %v", n, err)
	}
}

// evict deletes the keys of a Store whose name holds kind, as a Redis short of memory may.
func evict(t *testing.T, c redis.UniversalClient, prefix, kind string) {
	t.Helper()
	n := 0
	for _, k := range keysOf(t, c, prefix) {
		if strings.Contains(k, kind) {
			c.Del(ctx, k)
			n++
		}
	}
	if n == 0 {
		t.Fatalf("no key holds %q to evict", kind)
	}
}

// loaded is which of ids Load finds.
func loaded(t *testing.T, st *session.Store, ids ...string) string {
	t.Helper()
	var found []string
	for _, id := range ids {
		_, ok, err := st.Load(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			found = append(found, id)
		}
	}
	return strings.Join(found, " ")
}

func TestARevokeSignsTheOwnerOutThoughRedisEvictedTheOwnersSet(t *testing.T) {
	t.Parallel()
	for _, keep := range []string{"", "mine"} {
		st, c, prefix := newStore(t)
		exp := time.Now().Add(time.Hour)
		for _, id := range []string{"mine", "stolen"} {
			if err := st.Save(ctx, id, "ana", []byte("x"), exp); err != nil {
				t.Fatal(err)
			}
		}
		st.Save(ctx, "bystander", "budi", []byte("x"), exp)
		for _, k := range keysOf(t, c, prefix) {
			if strings.Contains(k, ":owner:") && c.ZCard(ctx, k).Val() == 2 {
				c.Del(ctx, k) // ana's set, as a Redis short of memory may
			}
		}
		n, err := st.DeleteOwner(ctx, "ana", keep)
		if err != nil || n != 0 {
			t.Fatalf("DeleteOwner = %d, %v; want 0, since no set names a session to delete", n, err)
		}
		want := "bystander"
		if keep != "" {
			want = "mine bystander"
		}
		if got := loaded(t, st, "mine", "stolen", "bystander"); got != want {
			t.Fatalf("keep %q: after the revoke Load finds %q, want %q", keep, got, want)
		}
		for name, carry := range map[string]func() (bool, error){
			"Touch": func() (bool, error) { return st.Touch(ctx, "stolen", exp) },
			"Renew": func() (bool, error) { return st.Renew(ctx, "stolen", "carried-on", "ana", []byte("y"), exp) },
		} {
			if ok, err := carry(); err != nil || ok {
				t.Fatalf("%s of a revoked session = %v, %v", name, ok, err)
			}
		}
		st.Save(ctx, "after", "ana", []byte("x"), exp)
		if got := loaded(t, st, "after"); got != "after" {
			t.Fatal("a session saved after the revoke is not loaded")
		}
		for _, k := range keysOf(t, c, prefix) {
			if strings.Contains(k, ":rev:") {
				if d := c.PTTL(ctx, k).Val(); d < 399*24*time.Hour {
					t.Fatalf("the generation lives %v, though the Store cannot know how long the sessions no set names live", d)
				}
			}
		}
	}
}

func TestASessionSavedBeforeLoadReadTheGenerationStaysUntilItsOwnerIsRevoked(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "a", "ana", []byte("x"), exp)
	for _, k := range keysOf(t, c, prefix) {
		if strings.Contains(k, ":id:") {
			c.HDel(ctx, k, "g") // as this Store wrote it before it kept generations
		}
	}
	st.Save(ctx, "b", "ana", []byte("x"), exp) // a sign-in elsewhere
	if got := loaded(t, st, "a", "b"); got != "a b" {
		t.Fatalf("Load finds %q, want both: nothing was revoked", got)
	}
	evict(t, c, prefix, ":owner:")
	if _, err := st.DeleteOwner(ctx, "ana", ""); err != nil {
		t.Fatal(err)
	}
	if got := loaded(t, st, "a", "b"); got != "" {
		t.Fatalf("after the revoke Load finds %q", got)
	}
}

func TestARevokeAfterTheGenerationWasLostStillEndsTheSessionsSavedUnderIt(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "a", "ana", []byte("x"), exp)
	if _, err := st.DeleteOwner(ctx, "ana", ""); err != nil {
		t.Fatal(err)
	}
	st.Save(ctx, "b", "ana", []byte("x"), exp) // under the first generation
	evict(t, c, prefix, ":rev:")
	evict(t, c, prefix, ":owner:")
	if _, err := st.DeleteOwner(ctx, "ana", ""); err != nil {
		t.Fatal(err)
	}
	if got := loaded(t, st, "b"); got != "" {
		t.Fatal("a generation that started over left a revoked session signed in")
	}
}

func TestATouchToAnExpiryInThePastDeletesTheSessionAndSaysNotFound(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	st.Save(ctx, "a", "ana", []byte("x"), time.Now().Add(time.Hour))
	if ok, err := st.Touch(ctx, "a", time.Now().Add(-time.Second)); err != nil || ok {
		t.Fatalf("Touch to the past = %v, %v, want found false", ok, err)
	}
	if keys := keysOf(t, c, prefix); len(keys) != 0 {
		t.Fatalf("keys %q remain", keys)
	}
}

func TestAnExpiryLuaCannotHoldAndOneThatIsNotANumberAreErrorsThatSaySo(t *testing.T) {
	t.Parallel()
	st, c, prefix := newStore(t)
	far := time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "a", "ana", []byte("x"), exp)
	wantErr := func(op, want string, err error) {
		t.Helper()
		if err == nil || !strings.HasPrefix(err.Error(), "redis/session: "+op+": ") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want redis/session: %s: ... %s", op, err, op, want)
		}
	}
	wantErr("save", "past the year 2255", st.Save(ctx, "b", "ana", nil, far))
	_, err := st.Renew(ctx, "a", "b", "ana", nil, far)
	wantErr("renew", "past the year 2255", err)
	_, err = st.Touch(ctx, "a", far)
	wantErr("touch", "past the year 2255", err)

	for _, k := range keysOf(t, c, prefix) {
		if strings.Contains(k, ":id:") {
			c.HSet(ctx, k, "e", "soon")
		}
	}
	_, err = st.Renew(ctx, "a", "b", "ana", nil, exp)
	wantErr("renew", "not a number", err)
	_, err = st.Touch(ctx, "a", exp)
	wantErr("touch", "not a number", err)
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
		app.Manage(session.New(c))
		bitetest.New(t, app)
		if warned := strings.Contains(log.String(), "level=WARN msg=\"redis/session: the client has ContextTimeoutEnabled off"); warned == enabled {
			t.Errorf("ContextTimeoutEnabled %v: log = %q", enabled, log.String())
		}
	}
}
