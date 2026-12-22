// Package sessionrevoke holds pg/session to SessionStoreRevoke.tla (ADR 0096): the real Store, on two
// instances sharing a table, is driven through each planted bug's run and through seeded orders, and
// what its table holds after each step is checked to be a behaviour of the spec.
//
// A store is plugged in as a backend: two instances of it sharing their state, how to read the owner
// of an id from that state, and, for a store whose Renew and DeleteOwner are more than one step, the
// gates that stop one of them in the middle. A store whose calls are each one atomic step (a Redis
// script) leaves the gates nil: the runs that need a gate are skipped for it, and the runs of whole
// calls hold it to the same model. A store whose DeleteOwner reads an index it may lose also gives
// the way to lose it.
package sessionstorerevoke

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
	pgsession "github.com/nevindra/bites/modules/pg/session"
	redissession "github.com/nevindra/bites/modules/redis/session"
	coresession "github.com/nevindra/bites/session"
	"github.com/nevindra/bites/specs/spectest"
	goredis "github.com/redis/go-redis/v9"
)

var ctx = context.Background()

// instances is one store under test: a and b are two instances sharing its state, owner reads the
// owner of an id from that state ("none" for no session, "anon" for one with no owner), and gates is
// nil for a store whose calls are each one atomic step. lose drops the index of an owner's sessions,
// as an eviction does, and is nil for a store that has none to lose.
type instances struct {
	a, b  coresession.SessionStore
	owner func(t *testing.T, id string) string
	gates *gates
	lose  func(t *testing.T, owner string)
}

// gates stops a call of a store that takes more than one step.
type gates struct {
	// holdRenew makes a Renew that writes id stop after it has checked old and before it commits,
	// until release is called. It answers the backend that holds it.
	holdRenew func(t *testing.T, id string) (holder int, release func())
	// holdRevoke runs DeleteOwner(owner, "") on an instance and leaves it uncommitted until commit
	// is called. It answers the backend that holds it.
	holdRevoke func(t *testing.T, owner string) (holder int, commit func())
	// blocked waits until some backend waits for a lock that holder holds and returns it, or returns
	// 0 when done is closed first: the call went on without waiting.
	blocked func(t *testing.T, holder int, done <-chan struct{}) int
}

type backend func(t *testing.T) instances

func hashOf(id string) []byte { h := sha256.Sum256([]byte(id)); return h[:] }

var quiet = slog.New(slog.DiscardHandler)

// postgres is pg/session: a Store on a schema of the test's own (pgtest.Open: dropped at the end,
// and the test skipped, saying so, without BITES_PG_URL), and a second one on a pool of its own on
// the same schema, as another instance has.
func postgres(t *testing.T) instances {
	pool := pgtest.Open(t)
	st := pgsession.NewWith(pool, pgsession.Options{Log: quiet})
	pgtest.Migrate(t, pool, st.Migrations())
	other := pg.Open(bites.NewSecret(pool.ConnConfig().ConnString()), pg.Options{})
	t.Cleanup(func() { other.Close() })
	second := pgsession.NewWith(other, pgsession.Options{Log: quiet})

	begin := func(t *testing.T) (pg.Tx, int) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tx.Rollback(ctx) })
		var pid int
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return tx, pid
	}
	return instances{
		a: st,
		b: second,
		owner: func(t *testing.T, id string) string {
			var owner *string
			err := pool.QueryRow(ctx, `SELECT owner FROM bites_sessions WHERE id_hash = $1`, hashOf(id)).Scan(&owner)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				return "none"
			case err != nil:
				t.Fatal(err)
			case owner == nil:
				return "anon"
			}
			return *owner
		},
		gates: &gates{
			// An uncommitted row under the new id makes Renew's INSERT wait for it, after its SELECT
			// has read old FOR SHARE: rolled back, the INSERT goes on.
			holdRenew: func(t *testing.T, id string) (int, func()) {
				tx, pid := begin(t)
				if _, err := tx.Exec(ctx, `INSERT INTO bites_sessions (id_hash, data, expires) VALUES ($1, ''::bytea, now())`, hashOf(id)); err != nil {
					t.Fatal(err)
				}
				return pid, func() {
					if err := tx.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				}
			},
			holdRevoke: func(t *testing.T, owner string) (int, func()) {
				tx, pid := begin(t)
				if _, err := second.On(tx).DeleteOwner(ctx, owner, ""); err != nil {
					t.Fatal(err)
				}
				return pid, func() {
					if err := tx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
				}
			},
			blocked: func(t *testing.T, holder int, done <-chan struct{}) int {
				deadline := time.Now().Add(10 * time.Second)
				for {
					var pid int
					err := pool.QueryRow(ctx, `SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)) LIMIT 1`, holder).Scan(&pid)
					if err == nil {
						return pid
					}
					if !errors.Is(err, pgx.ErrNoRows) {
						t.Fatal(err)
					}
					select {
					case <-done:
						return 0
					case <-time.After(5 * time.Millisecond):
					}
					if time.Now().After(deadline) {
						t.Fatalf("nothing waited for backend %d in 10s", holder)
					}
				}
			},
		},
	}
}

var redisPrefixes atomic.Int32

func redisHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// redisBackend is redis/session: two Store instances sharing one prefix on the Redis or Valkey of
// BITES_REDIS_URL (skipped, saying so, without it). Each call is atomic on the server, so gates is nil.
func redisBackend(t *testing.T) instances {
	u := os.Getenv("BITES_REDIS_URL")
	if u == "" {
		const why = "BITES_REDIS_URL names no Redis or Valkey, so the conformance of redis/session to SessionStoreRevoke.tla is not checked; for example BITES_REDIS_URL=redis://127.0.0.1:56379"
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + why)
		}
		t.Skip(why)
	}
	o, err := goredis.ParseURL(u)
	if err != nil {
		t.Fatal(err)
	}
	c := goredis.NewClient(o)
	p := fmt.Sprintf("t_sess_spec_%d_%d", os.Getpid(), redisPrefixes.Add(1))
	tag := "{" + p + "}:"
	t.Cleanup(func() {
		if keys, _ := c.Keys(context.Background(), tag+"*").Result(); len(keys) > 0 {
			c.Del(context.Background(), keys...)
		}
		c.Close()
	})
	a := redissession.NewWith(c, redissession.Options{Prefix: p})
	b := redissession.NewWith(c, redissession.Options{Prefix: p})
	owners := map[string]string{
		"":             "anon",
		redisHash("a"): "a",
		redisHash("b"): "b",
	}
	return instances{
		a: a,
		b: b,
		owner: func(t *testing.T, id string) string {
			oh, err := c.HGet(ctx, tag+"id:"+redisHash(id), "o").Result()
			if errors.Is(err, goredis.Nil) {
				return "none"
			}
			if err != nil {
				t.Fatal(err)
			}
			name, ok := owners[oh]
			if !ok {
				t.Fatalf("unexpected owner hash %q", oh)
			}
			return name
		},
		lose: func(t *testing.T, owner string) {
			if err := c.Del(ctx, tag+"owner:"+redisHash(owner)).Err(); err != nil {
				t.Fatal(err)
			}
		},
	}
}

var backends = map[string]backend{"postgres": postgres, "redis": redisBackend}

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// rig records the model's steps of one run, with the table as the code left it.
type rig struct {
	t   *testing.T
	s   instances
	rec spectest.Recorder
}

// newRig is a store holding the model's first state: the session "old" of owner "a".
func newRig(t *testing.T, b backend) *rig {
	spectest.Checker(t)
	r := &rig{t: t, s: b(t)}
	if err := r.s.a.Save(ctx, "old", "a", []byte("data"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	r.rec.Observe("", r.state())
	return r
}

func (r *rig) state() map[string]any {
	return map[string]any{"row": map[string]any{"old": r.s.owner(r.t, "old"), "new": r.s.owner(r.t, "new")}}
}

// step records actions the code took, with no look at the table between them; seen records one and
// the table after it.
func (r *rig) step(actions ...string) {
	for _, a := range actions {
		r.rec.Observe(a, map[string]any{})
	}
}

func (r *rig) seen(action string) { r.rec.Observe(action, r.state()) }

// conform checks the run against the model with no index lost, or with one lost when the store has
// one to lose.
func (r *rig) conform() {
	f := folder(r.t)
	cfg := "SessionStoreRevoke.cfg"
	if r.s.lose != nil {
		cfg = "EvictedSet.cfg"
	}
	spectest.Conform(r.t, f, f.ConfigNamed(r.t, cfg), &r.rec)
}

// load asks st for id and records what it answered.
func (r *rig) load(st coresession.SessionStore, id string) bool {
	_, served, err := st.Load(ctx, id)
	if err != nil {
		r.t.Error(err)
	}
	r.rec.Observe("Load", map[string]any{"got": map[string]any{"id": id, "served": served}})
	return served
}

func (r *rig) renew(st coresession.SessionStore, owner string) bool {
	kept, err := st.Renew(ctx, "old", "new", owner, []byte("renewed"), time.Now().Add(time.Hour))
	if err != nil {
		r.t.Error(err)
	}
	return kept
}

func (r *rig) revoke(st coresession.SessionStore, owner, keep string) {
	if _, err := st.DeleteOwner(ctx, owner, keep); err != nil {
		r.t.Error(err)
	}
}

// async runs fn and closes done when it returns.
func async(fn func()) (done chan struct{}) {
	done = make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	return done
}

func wait(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a call did not return in 10s")
	}
}

// each runs a scenario on every backend that has gates.
func each(t *testing.T, scenario func(t *testing.T, r *rig)) {
	for name, b := range backends {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, b)
			if r.s.gates == nil {
				t.Skip("this store's calls are each one atomic step, so there is no middle to stop one in")
			}
			scenario(t, r)
		})
	}
}

// The run of RenewLocks and of RevokeLocks: a Renew has checked old and has not committed, and the
// owner is revoked beside it. The revocation waits for the renewal and then deletes what it made.
func TestARenewInFlightWhenItsOwnerIsRevokedDoesNotSurvive(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		holder, release := r.s.gates.holdRenew(t, "new")
		var kept bool
		renewed := async(func() { kept = r.renew(r.s.a, "a") })
		renewing := r.s.gates.blocked(t, holder, renewed)
		if renewing == 0 {
			t.Fatal("the renewal did not reach its insert")
		}
		r.step("RenewRead", "RenewLock")
		r.seen("RenewCheck")
		revoked := async(func() { r.revoke(r.s.b, "a", "") })
		r.s.gates.blocked(t, renewing, revoked) // it waits, on the owner's lock or on old's row
		release()
		wait(t, renewed)
		wait(t, revoked)
		r.step("RenewCommit", "RevokeLock", "RevokeStart", "RevokeDelete")
		r.seen("RevokeCommit")
		if !kept {
			t.Error("the renewal that began before the revocation was not kept")
		}
		for _, id := range []string{"old", "new"} {
			if got := r.s.owner(t, id); got != "none" {
				t.Errorf("%s survived the revocation of its owner: %q", id, got)
			}
		}
		r.conform()
	})
}

// The run of RenewChecksOld: the revocation holds the owner while a Renew of old waits for it.
func TestARenewThatWaitedForARevocationWritesNothing(t *testing.T) {
	each(t, func(t *testing.T, r *rig) {
		holder, commit := r.s.gates.holdRevoke(t, "a")
		r.step("RevokeLock", "RevokeStart", "RevokeDelete")
		var kept bool
		renewed := async(func() { kept = r.renew(r.s.a, "a") })
		if r.s.gates.blocked(t, holder, renewed) == 0 {
			t.Error("the renewal did not wait for the revocation")
		}
		r.step("RenewRead")
		commit()
		wait(t, renewed)
		r.step("RevokeCommit", "RenewLock")
		r.seen("RenewCheck")
		if kept {
			t.Error("a renewal of a revoked session was kept")
		}
		if got := r.s.owner(t, "new"); got != "none" {
			t.Errorf("a renewal of a revoked session made one for %q", got)
		}
		r.conform()
	})
}

// The run of TouchOnlyUpdates: a request that loaded the session slides it after the revocation.
func TestATouchAfterARevocationBringsNothingBack(t *testing.T) {
	for name, b := range backends {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, b)
			r.revoke(r.s.a, "a", "")
			r.step("RevokeLock", "RevokeStart", "RevokeDelete")
			r.seen("RevokeCommit")
			found, err := r.s.b.Touch(ctx, "old", time.Now().Add(time.Hour))
			if err != nil || found {
				t.Errorf("Touch of a revoked session = %v, %v; want false", found, err)
			}
			r.seen("Touch")
			r.conform()
		})
	}
}

// The run of RevokeRaisesAlways and of LoadChecksGeneration: the owner's index is gone, so the
// revocation can delete nothing, and the session it ended is read, slid and renewed afterwards.
func TestARevocationAfterTheOwnersIndexIsLostLeavesNothingToLoad(t *testing.T) {
	for name, b := range backends {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, b)
			if r.s.lose == nil {
				t.Skip("this store finds an owner's sessions in the sessions themselves, so there is no index to lose")
			}
			r.s.lose(t, "a")
			r.step("Evict")
			r.revoke(r.s.a, "a", "")
			r.step("RevokeLock", "RevokeStart", "RevokeDelete")
			r.seen("RevokeCommit")
			if r.load(r.s.b, "old") {
				t.Error("Load answered a session its owner's revocation ended")
			}
			if found, err := r.s.b.Touch(ctx, "old", time.Now().Add(time.Hour)); err != nil || found {
				t.Errorf("Touch of a revoked session = %v, %v; want false", found, err)
			}
			r.seen("Touch")
			if r.renew(r.s.b, "a") {
				t.Error("a renewal of a revoked session was kept")
			}
			r.step("RenewRead", "RenewLock")
			r.seen("RenewCheck")
			r.conform()
		})
	}
}

// Whole calls in every order: a Renew, a DeleteOwner, a Save that moves old to another owner, a
// Touch, two Loads and, for a store with an index, the loss of one, each on either instance.
func TestTheStoreFollowsTheModelInSeededOrders(t *testing.T) {
	for name, b := range backends {
		for seed := uint64(1); seed <= 30; seed++ {
			t.Run(fmt.Sprintf("%s/seed=%d", name, seed), func(t *testing.T) {
				rnd := rand.New(rand.NewPCG(seed, 97))
				r := newRig(t, b)
				owners := []string{"a", "b"}
				on := func() coresession.SessionStore {
					if rnd.IntN(2) == 0 {
						return r.s.a
					}
					return r.s.b
				}
				calls := []func(){
					func() {
						kept := r.renew(on(), owners[rnd.IntN(2)])
						r.step("RenewRead", "RenewLock")
						if !kept {
							r.seen("RenewCheck")
							return
						}
						r.step("RenewCheck")
						r.seen("RenewCommit")
					},
					func() {
						keep := ""
						if rnd.IntN(2) == 0 {
							keep = "old"
						}
						r.revoke(on(), owners[rnd.IntN(2)], keep)
						r.step("RevokeLock", "RevokeStart", "RevokeDelete")
						r.seen("RevokeCommit")
					},
					func() {
						if err := on().Save(ctx, "old", owners[rnd.IntN(2)], []byte("saved"), time.Now().Add(time.Hour)); err != nil {
							t.Fatal(err)
						}
						r.seen("Save")
					},
					func() {
						id := []string{"old", "new"}[rnd.IntN(2)]
						if _, err := on().Touch(ctx, id, time.Now().Add(time.Hour)); err != nil {
							t.Fatal(err)
						}
						r.seen("Touch")
					},
					func() { r.load(on(), []string{"old", "new"}[rnd.IntN(2)]) },
					func() { r.load(on(), []string{"old", "new"}[rnd.IntN(2)]) },
				}
				if r.s.lose != nil {
					calls = append(calls, func() {
						owner := owners[rnd.IntN(2)]
						named := r.s.owner(t, "old") == owner || r.s.owner(t, "new") == owner
						r.s.lose(t, owner)
						if named {
							r.step("Evict")
						}
					})
				}
				rnd.Shuffle(len(calls), func(i, j int) { calls[i], calls[j] = calls[j], calls[i] })
				for _, call := range calls {
					call()
				}
				r.conform()
			})
		}
	}
}
