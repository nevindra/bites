// Package cachelock checks bites/cache locks (MemoryStore and modules/pg/cache) against
// CacheLock.tla (ADR 0105, ADR 0096).
package cachelock

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/cache/cachetest"
	pgcache "github.com/nevindra/bites/modules/pg/cache"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/specs/spectest"
)

const (
	ttlUnits = 2
	maxT     = 3
	unit     = time.Second
	lockKey  = "resource"
)

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

var pgTableSeq atomic.Int32

type storeKind struct {
	name string
	open func(t *testing.T) cache.Store
}

func stores() []storeKind {
	return []storeKind{
		{
			name: "memory",
			open: func(t *testing.T) cache.Store {
				return cache.NewMemory(cache.MemoryOptions{})
			},
		},
		{
			name: "pg",
			open: func(t *testing.T) cache.Store {
				if os.Getenv("BITES_PG_URL") == "" {
					if os.Getenv("CI") != "" {
						t.Fatal("CI is set, so a missing service is a failure and not a skip: BITES_PG_URL names no Postgres")
					}
					t.Skip("BITES_PG_URL names no Postgres, so pg/cache conformance to CacheLock.tla is skipped")
				}
				pool := pgtest.Open(t)
				table := fmt.Sprintf("t_lock_%d_%d", os.Getpid(), pgTableSeq.Add(1))
				st := pgcache.NewWith(pool, pgcache.Options{Table: table, Log: slog.New(slog.DiscardHandler)})
				pgtest.Migrate(t, pool, st.Migrations())
				return st
			},
		},
	}
}

type rig struct {
	t        *testing.T
	ctx      context.Context
	clk      *bitetest.Clock
	c        *cache.Cache
	now      int
	locks    [3]*cache.Lock
	pc       [3]string
	result   [3]string
	extended [3]string
	rec      spectest.Recorder
}

func newRig(t *testing.T, st cache.Store) *rig {
	ctx, clk := cachetest.Context(t)
	c := cache.New(cache.Options{Store: st, Log: slog.New(slog.DiscardHandler)})
	r := &rig{
		t:        t,
		ctx:      ctx,
		clk:      clk,
		c:        c,
		pc:       [3]string{"idle", "idle", "idle"},
		result:   [3]string{"none", "none", "none"},
		extended: [3]string{"none", "none", "none"},
	}
	r.observe("")
	return r
}

func (r *rig) observe(action string) {
	r.rec.Observe(action, map[string]any{
		"now":      r.now,
		"pc":       []string{r.pc[0], r.pc[1], r.pc[2]},
		"result":   []string{r.result[0], r.result[1], r.result[2]},
		"extended": []string{r.extended[0], r.extended[1], r.extended[2]},
	})
}

func (r *rig) tick() {
	r.clk.Advance(unit)
	r.now++
	r.observe("Tick")
}

// tryAdd attempts TryLock for instance i (1..3); returns true if acquired (a model Add step).
func (r *rig) tryAdd(i int) bool {
	lk, err := r.c.TryLock(r.ctx, lockKey, ttlUnits*unit)
	if errors.Is(err, cache.ErrLocked) {
		return false
	}
	if err != nil {
		r.t.Fatalf("TryLock(%d): %v", i, err)
	}
	r.locks[i-1] = lk
	r.pc[i-1] = "holding"
	r.observe("Add")
	return true
}

func (r *rig) extend(i int) {
	lk := r.locks[i-1]
	err := lk.Extend(r.ctx, ttlUnits*unit)
	switch {
	case err == nil:
		r.extended[i-1] = "ok"
	case errors.Is(err, cache.ErrLockLost):
		r.extended[i-1] = "lost"
		r.pc[i-1] = "done"
	default:
		r.t.Fatalf("Extend(%d): %v", i, err)
	}
	r.observe("Extend")
}

func (r *rig) release(i int) {
	lk := r.locks[i-1]
	err := lk.Release(r.ctx)
	switch {
	case err == nil:
		r.result[i-1] = "ok"
	case errors.Is(err, cache.ErrLockLost):
		r.result[i-1] = "lost"
	default:
		r.t.Fatalf("Release(%d): %v", i, err)
	}
	r.pc[i-1] = "done"
	r.observe("Release")
}

// actorOf returns the 1-based instance index whose pc/result/extended changed between a and b.
func actorOf(a, b spectest.Step) int {
	for _, field := range []string{"pc", "result", "extended", "lease"} {
		va, vb := parseTuple(a.State[field]), parseTuple(b.State[field])
		for i := range vb {
			if i < len(va) && va[i] != vb[i] {
				return i + 1
			}
		}
	}
	return 0
}

func parseTuple(s string) []string {
	s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "<<"), ">>")
	parts := strings.Split(s, ",")
	for i := range parts {
		parts[i] = strings.Trim(strings.TrimSpace(parts[i]), `"`)
	}
	return parts
}

func TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	cfg := f.ConfigNamed(t, "CacheLock.cfg")
	for _, sk := range stores() {
		t.Run(sk.name, func(t *testing.T) {
			for _, plant := range cfg.Plants {
				t.Run(plant, func(t *testing.T) {
					trace := spectest.PlantedRun(t, f, cfg, plant)
					r := newRig(t, sk.open(t))
					for k := 1; k < len(trace); k++ {
						act := trace[k].Action
						who := actorOf(trace[k-1], trace[k])
						switch act {
						case "Tick":
							r.tick()
						case "Add", "Write":
							if who > 0 && r.pc[who-1] == "idle" {
								r.tryAdd(who)
							}
						case "Look":
							// Look is only in the unguarded plant; real TryLock is atomic Add.
						case "Extend":
							if who > 0 && r.pc[who-1] == "holding" {
								r.extend(who)
							}
						case "Release":
							if who > 0 && r.pc[who-1] == "holding" {
								r.release(who)
							}
						}
					}
					spectest.Conform(t, f, cfg, &r.rec)
				})
			}
		})
	}
}

func TestTheCodeFollowsTheModelInSeededRandomOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	cfg := f.ConfigNamed(t, "CacheLock.cfg")
	for _, sk := range stores() {
		t.Run(sk.name, func(t *testing.T) {
			for seed := uint64(1); seed <= 10; seed++ {
				t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
					rnd := rand.New(rand.NewPCG(seed, 105))
					r := newRig(t, sk.open(t))
					for range 14 {
						type choice struct {
							action string
							i      int
						}
						var cs []choice
						if r.now < maxT {
							cs = append(cs, choice{"Tick", 0})
						}
						for i := 1; i <= 3; i++ {
							switch r.pc[i-1] {
							case "idle":
								cs = append(cs, choice{"Add", i})
							case "holding":
								cs = append(cs, choice{"Extend", i}, choice{"Release", i})
							}
						}
						if len(cs) == 0 {
							break
						}
						ch := cs[rnd.IntN(len(cs))]
						switch ch.action {
						case "Tick":
							r.tick()
						case "Add":
							r.tryAdd(ch.i)
						case "Extend":
							r.extend(ch.i)
						case "Release":
							r.release(ch.i)
						}
					}
					spectest.Conform(t, f, cfg, &r.rec)
				})
			}
		})
	}
}
