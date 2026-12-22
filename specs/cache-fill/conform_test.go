// Package cachefill checks what bites/cache does with a Set or a Forget made while a Remember
// computes the same key on another instance against CacheFill.tla (ADR 0105, ADR 0096).
package cachefill

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/cache/cachetest"
	"github.com/nevindra/bites/specs/spectest"
)

const (
	key      = "k"
	valueKey = cache.DefaultPrefix + ":v:" + key
	noteKey  = cache.DefaultPrefix + ":t:" + key
)

var (
	writers = []int{1, 2}
	fills   = []int{3, 4}
)

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// actor is one instance of the application: its goroutine stops before each step of the model
// and goes on when the test says so.
type actor struct {
	id      int
	at      chan string // the step it is about to take
	step    chan struct{}
	done    chan struct{}
	pending string // the step it waits at, "" before it starts and once it ended
	started bool
	notes   int // reads of the note so far
}

type actorKey struct{}

// pause stops the actor of ctx before the step named action.
func pause(ctx context.Context, action string) {
	if a, ok := ctx.Value(actorKey{}).(*actor); ok {
		a.at <- action
		<-a.step
	}
}

// wait blocks until the actor is at its next step or has ended.
func (a *actor) wait(t *testing.T) {
	select {
	case a.pending = <-a.at:
	case <-a.done:
		a.pending = ""
	case <-time.After(10 * time.Second):
		t.Fatalf("instance %d took no step in 10s", a.id)
	}
}

// gated is the Store the instances share: a Memory, behind a type a Cache does not know, so it
// takes the path of a shared store. Its note operations and value writes are steps.
type gated struct {
	cache.Store
	r *rig
}

func (g gated) Get(ctx context.Context, k string) (cache.Entry, bool, error) {
	if a, ok := ctx.Value(actorKey{}).(*actor); ok && k == noteKey {
		action := "ReadNote"
		if a.notes > 0 {
			action = "Check"
		}
		a.notes++
		pause(ctx, action)
	}
	return g.Store.Get(ctx, k)
}

func (g gated) Set(ctx context.Context, k string, v []byte, ttl time.Duration) error {
	a, ok := ctx.Value(actorKey{}).(*actor)
	switch {
	case !ok:
	case k == noteKey:
		pause(ctx, "Note")
		defer func() {
			if _, seen := g.r.tokens[string(v)]; !seen {
				g.r.tokens[string(v)] = a.id
			}
		}()
	case slices.Contains(writers, a.id):
		pause(ctx, "Change")
	default:
		pause(ctx, "StoreValue")
	}
	return g.Store.Set(ctx, k, v, ttl)
}

func (g gated) Delete(ctx context.Context, k string) (bool, error) {
	pause(ctx, "Change")
	return g.Store.Delete(ctx, k)
}

type rig struct {
	t      *testing.T
	ctx    context.Context
	store  gated
	db     int
	tokens map[string]int // the writer that first left each note
	actors map[int]*actor
	rec    spectest.Recorder
}

func newRig(t *testing.T) *rig {
	ctx, _ := cachetest.Context(t)
	r := &rig{t: t, ctx: ctx, db: 1, tokens: map[string]int{}, actors: map[int]*actor{}}
	r.store = gated{Store: cache.NewMemory(cache.MemoryOptions{}), r: r}
	for _, id := range append(slices.Clone(writers), fills...) {
		r.actors[id] = &actor{id: id, at: make(chan string), step: make(chan struct{}), done: make(chan struct{})}
	}
	r.observe("")
	return r
}

// value and note are read from the Store, by a context that is no actor's.
func (r *rig) value() int {
	e, ok, err := r.store.Store.Get(r.ctx, valueKey)
	if err != nil {
		r.t.Fatal(err)
	}
	if !ok {
		return 0
	}
	var v int
	if err := json.Unmarshal(e.Value, &v); err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *rig) note() int {
	e, ok, err := r.store.Store.Get(r.ctx, noteKey)
	if err != nil {
		r.t.Fatal(err)
	}
	if !ok {
		return 0
	}
	return r.tokens[string(e.Value)]
}

func (r *rig) observe(action string) {
	r.rec.Observe(action, map[string]any{"db": r.db, "val": r.value(), "note": r.note()})
}

// start runs the actor up to its first step. kind is a writer's write, "set" or "forget".
func (r *rig) start(id int, kind string) {
	a := r.actors[id]
	a.started = true
	c := cache.New(cache.Options{Store: r.store, Log: slog.New(slog.DiscardHandler)})
	ctx := context.WithValue(r.ctx, actorKey{}, a)
	go func() {
		defer close(a.done)
		var err error
		if slices.Contains(fills, id) {
			_, err = c.Remember(ctx, key, time.Hour, func(ctx context.Context) (int, error) {
				pause(ctx, "Source")
				return r.db, nil
			})
		} else {
			pause(ctx, "Commit")
			r.db++
			if mine := r.db; kind == "set" {
				err = c.Set(ctx, key, mine, time.Hour)
			} else {
				_, err = c.Forget(ctx, key)
			}
		}
		if err != nil {
			r.t.Errorf("instance %d: %v", id, err)
		}
	}()
	a.wait(r.t)
}

// step lets the actor take the step it waits at and records what the Store holds after it. Only one
// actor runs at a time, so the channels order every access to the rig.
func (r *rig) step(id int) {
	a := r.actors[id]
	action := a.pending
	a.step <- struct{}{}
	a.wait(r.t)
	r.observe(action)
}

func (r *rig) running(id int) bool { a := r.actors[id]; return a.started && a.pending != "" }

// drain ends every actor that started and checks the promise on what is left.
func (r *rig) drain() {
	for _, id := range append(slices.Clone(writers), fills...) {
		for r.running(id) {
			r.step(id)
		}
	}
}

func tuple(s spectest.Step, field string) []string {
	v := s.State[field]
	// The checker prints a function over 1..n as <<a, b>> and any other as (1 :> a @@ 2 :> b).
	v = strings.NewReplacer("<<", "", ">>", "", "(", "", ")", "", `"`, "").Replace(v)
	var out []string
	for _, part := range strings.Split(strings.ReplaceAll(v, "@@", ","), ",") {
		if _, after, ok := strings.Cut(part, ":>"); ok {
			part = after
		}
		out = append(out, strings.TrimSpace(part))
	}
	return out
}

// follow plays the instance of each step of the model's run, in its order, and lets the code take
// whatever step it takes next: its own order is what Conform holds to the model.
func (r *rig) follow(trace []spectest.Step) {
	for k := 1; k < len(trace); k++ {
		for _, set := range []struct {
			field string
			ids   []int
		}{{"wpc", writers}, {"fpc", fills}} {
			before, after := tuple(trace[k-1], set.field), tuple(trace[k], set.field)
			for i, id := range set.ids {
				if before[i] == after[i] {
					continue
				}
				if !r.actors[id].started {
					kind := ""
					if set.field == "wpc" {
						kind = tuple(trace[k], "kind")[i]
					}
					r.start(id, kind)
				}
				if r.running(id) {
					r.step(id)
				}
			}
		}
	}
	r.drain()
}

func TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	cfg := f.ConfigNamed(t, "CacheFill.cfg")
	for _, plant := range cfg.Plants {
		t.Run(plant, func(t *testing.T) {
			trace := spectest.PlantedRun(t, f, cfg, plant)
			r := newRig(t)
			r.follow(trace)
			if r.rec.Len() < len(trace) {
				t.Fatalf("the code took %d steps on the model's run of %d:\n%s", r.rec.Len()-1, len(trace)-1, &r.rec)
			}
			t.Logf("the run:\n%s", &r.rec)
			spectest.Conform(t, f, cfg, &r.rec)
		})
	}
}

func TestTheCodeFollowsTheModelInSeededRandomOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	cfg := f.ConfigNamed(t, "CacheFill.cfg")
	for seed := uint64(1); seed <= 20; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 105))
			r := newRig(t)
			all := append(slices.Clone(writers), fills...)
			for {
				var ready []int
				for _, id := range all {
					if !r.actors[id].started || r.running(id) {
						ready = append(ready, id)
					}
				}
				if len(ready) == 0 {
					break
				}
				id := ready[rnd.IntN(len(ready))]
				if !r.actors[id].started {
					r.start(id, []string{"set", "forget"}[rnd.IntN(2)])
				}
				// A Remember that found the key cached ended at once and has no step.
				if r.running(id) {
					r.step(id)
				}
			}
			spectest.Conform(t, f, cfg, &r.rec)
		})
	}
}
