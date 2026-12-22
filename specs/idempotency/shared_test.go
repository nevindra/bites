package idempotency

import (
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"sync/atomic"
	"testing"

	idem "github.com/nevindra/bites/idempotency"
	pgidempotency "github.com/nevindra/bites/modules/pg/idempotency"
	"github.com/nevindra/bites/modules/pg/pgtest"
	redisidempotency "github.com/nevindra/bites/modules/redis/idempotency"
	"github.com/nevindra/bites/specs/spectest"
	"github.com/redis/go-redis/v9"
)

// The stores shared by instances, pg/idempotency and redis/idempotency, are held to the same model as
// the in-memory one: each run is played against two instances of the app behind a balancer that
// share the store (request n goes to instance n%2), so a claim taken on one instance is what the
// other meets. The configurations that drop answers to make room (Evicts) are the in-memory store's
// only: a shared store never drops an entry to make room. The configurations that send a claim again
// (ClaimsResend) are redis/idempotency's only: go-redis sends a script a second time when its reply
// is lost, and pgx does not send a statement again.

// postgres is a pg/idempotency.Store on a schema of the test's own (pgtest.Open: dropped at the end,
// and the test skipped, saying so, without BITES_PG_URL).
func postgres(t *testing.T) idem.Store {
	pool := pgtest.Open(t)
	st := pgidempotency.New(pool)
	pgtest.Migrate(t, pool, st.Migrations())
	return st
}

var prefixes atomic.Int32

// redisStore is a redis/idempotency.Store under a prefix of the test's own, whose keys are deleted at
// the end; the test is skipped, saying so, without BITES_REDIS_URL.
func redisStore(t *testing.T) idem.Store {
	u := os.Getenv("BITES_REDIS_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_REDIS_URL names no Redis or Valkey, so the conformance of redis/idempotency to Idempotency.tla is not checked; for example BITES_REDIS_URL=redis://127.0.0.1:56379")
		}
		t.Skip("BITES_REDIS_URL names no Redis or Valkey, so the conformance of redis/idempotency to Idempotency.tla is not checked; for example BITES_REDIS_URL=redis://127.0.0.1:56379")
	}
	o, err := redis.ParseURL(u)
	if err != nil {
		t.Fatal(err)
	}
	c := redis.NewClient(o)
	p := fmt.Sprintf("t_idem_spec_%d_%d", os.Getpid(), prefixes.Add(1))
	t.Cleanup(func() {
		if keys, _ := c.Keys(t.Context(), p+":*").Result(); len(keys) > 0 {
			c.Del(t.Context(), keys...)
		}
		c.Close()
	})
	return redisidempotency.NewWith(c, redisidempotency.Options{Prefix: p})
}

func sharedPlantedRuns(t *testing.T, newStore func(*testing.T) idem.Store, resending bool) {
	f := folder(t)
	spectest.Checker(t)
	for _, c := range f.Configs {
		if c.Expect != "ok" || evicts(t, c) || resends(t, c) && !resending {
			continue
		}
		for _, plant := range c.Plants {
			t.Run(c.Base()+"/"+plant, func(t *testing.T) {
				play(t, f, c, spectest.PlantedRun(t, f, c, plant), newStore)
			})
		}
	}
}

func evicts(t *testing.T, c spectest.Config) bool { return matches(t, c, evictsRe) }

func resends(t *testing.T, c spectest.Config) bool { return matches(t, c, resendsRe) }

func matches(t *testing.T, c spectest.Config, re *regexp.Regexp) bool {
	text, err := os.ReadFile(c.Path)
	if err != nil {
		t.Fatal(err)
	}
	return re.Match(text)
}

func TestThePostgresStoreFollowsEveryRunTheModelGivesForAPlantedBug(t *testing.T) {
	sharedPlantedRuns(t, postgres, false)
}

func TestTheRedisStoreFollowsEveryRunTheModelGivesForAPlantedBug(t *testing.T) {
	sharedPlantedRuns(t, redisStore, true)
}

// The race the design accepts for every store: a handler that outlives InFlight loses its claim,
// and a duplicate on the other instance runs it again beside it.
func TestTheSharedStoresDoWhatTheAcceptedRaceSaysTheyDo(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	c := f.ConfigNamed(t, "LapseRunsTwice.cfg")
	text, err := os.ReadFile(c.Path)
	if err != nil {
		t.Fatal(err)
	}
	res := spectest.Check(t, f, c.Path, string(text), func(r spectest.Result) bool { return r.Violated() })
	if !res.Violated() {
		t.Fatal("LapseRunsTwice.cfg found no violation")
	}
	for name, newStore := range map[string]func(*testing.T) idem.Store{"postgres": postgres, "redis": redisStore} {
		t.Run(name, func(t *testing.T) { play(t, f, f.ConfigNamed(t, "Lapse.cfg"), res.Trace, newStore) })
	}
}

func TestTheSharedStoresFollowTheModelInSeededRandomOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for name, newStore := range map[string]func(*testing.T) idem.Store{"postgres": postgres, "redis": redisStore} {
		for _, cfg := range []string{"Idempotency.cfg", "Lapse.cfg", "Failing.cfg", "FailingLapse.cfg", "Resend.cfg"} {
			c := f.ConfigNamed(t, cfg)
			if resends(t, c) && name != "redis" {
				continue
			}
			for seed := uint64(1); seed <= 20; seed++ {
				t.Run(fmt.Sprintf("%s/%s/seed=%d", name, cfg, seed), func(t *testing.T) {
					rnd := rand.New(rand.NewPCG(seed, 97))
					r := newRig(t, c, newStore)
					for range 14 {
						if !r.randomStep(rnd) {
							break
						}
					}
					spectest.Conform(t, f, c, &r.rec)
				})
			}
		}
	}
}
