// Package sqlitewriterturn checks the turn on a sqlite.Pool's one writer against
// SqliteWriterTurn.tla (ADR 0096): it runs writes of every kind on a real pool through the exported
// API and, after each step, asks the pool whether a write would be refused.
package sqlitewriterturn

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/specs/spectest"
)

// run is one pool with no wait for its writer, the writes under way on it, and the record.
type run struct {
	t    *testing.T
	pool *sqlite.Pool
	rec  *spectest.Recorder
	pc   map[string]any
	end  map[string]func() // ends the write of a call that holds the writer
	// alone is that a statement of a transaction SQLite ended was found committed.
	alone bool
	log   []string
}

func start(t *testing.T) *run {
	t.Helper()
	pool := sqlite.Open(filepath.Join(t.TempDir(), "turn.db"), sqlite.Options{BusyTimeout: -1, SlowQuery: -1})
	t.Cleanup(func() { pool.Close() })
	for _, q := range []string{`CREATE TABLE t (x INTEGER) STRICT`, `INSERT INTO t VALUES (1), (2), (3)`} {
		if _, err := pool.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	r := &run{t: t, pool: pool, rec: &spectest.Recorder{}, end: map[string]func(){},
		pc: map[string]any{"c1": "start", "c2": "start", "c3": "start"}}
	r.observe(false)
	return r
}

// refused asks the pool itself: a write that does not wait is ErrContention while the turn is held.
// The PRAGMA writes nothing, and runs on the writer since it cannot be told to only read.
func (r *run) refused() bool {
	r.t.Helper()
	var v int
	err := r.pool.QueryRowContext(context.Background(), `PRAGMA user_version`).Scan(&v)
	if err != nil && !errors.Is(err, sqlite.ErrContention) {
		r.t.Fatalf("the probe: %v", err)
	}
	return err != nil
}

func (r *run) observe(held bool) {
	r.rec.Observe("", map[string]any{"held": held, "pc": maps.Clone(r.pc), "alone": r.alone})
}

// settle records what the pool answers now that the calls are where r.pc says. A write ended by its
// context is ended by database/sql on a goroutine of its own, so a pool that should be free is
// asked until it is.
func (r *run) settle() {
	r.t.Helper()
	want := len(r.end) > 0
	held := r.refused()
	for deadline := time.Now().Add(5 * time.Second); held && !want; held = r.refused() {
		if time.Now().After(deadline) {
			r.t.Fatalf("no write holds the writer and the pool still refuses one, after:\n%s", r.log)
		}
		time.Sleep(time.Millisecond)
	}
	r.observe(held)
}

// answered records the call c when err says it was refused, as it is while another holds the writer.
func (r *run) answered(c string, err error) {
	r.t.Helper()
	if !errors.Is(err, sqlite.ErrContention) {
		return
	}
	r.pc[c] = "refused"
	r.observe(true)
	r.pc[c] = "start"
}

// ops are the ways a call that does not hold the writer can use it.
var ops = []string{"begin", "rows", "exec", "row", "failing exec", "failing query", "ended begin", "ended exec", "ended row"}

func (r *run) do(c, op string) {
	r.t.Helper()
	r.log = append(r.log, c+" "+op)
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	var err error
	switch op {
	case "begin":
		var tx *sql.Tx
		if tx, err = r.pool.BeginTx(ctx, nil); err == nil {
			r.hold(c, cancel, func(by int) {
				switch by {
				case 0:
					r.must(tx.Commit())
				case 1:
					r.must(tx.Rollback())
				default:
					cancel()
				}
			})
		}
	case "rows":
		var rows *sql.Rows
		if rows, err = r.pool.QueryContext(ctx, `UPDATE t SET x = x RETURNING x`); err == nil {
			r.hold(c, cancel, func(by int) {
				if by < 2 {
					r.must(rows.Close())
				} else {
					cancel()
				}
			})
		}
	case "exec":
		_, err = r.pool.ExecContext(ctx, `UPDATE t SET x = x`)
	case "row":
		var x int
		err = r.pool.QueryRowContext(ctx, `UPDATE t SET x = x WHERE x = 1 RETURNING x`).Scan(&x)
	case "failing exec":
		_, err = r.pool.ExecContext(ctx, `UPDATE nothing SET x = 1`)
	case "failing query":
		_, err = r.pool.QueryContext(ctx, `UPDATE nothing SET x = 1 RETURNING x`)
	case "ended begin":
		cancel()
		_, err = r.pool.BeginTx(ctx, nil)
	case "ended exec":
		cancel()
		_, err = r.pool.ExecContext(ctx, `UPDATE t SET x = x`)
	case "ended row":
		cancel()
		var x int
		err = r.pool.QueryRowContext(ctx, `UPDATE t SET x = x RETURNING x`).Scan(&x)
	}
	if r.end[c] == nil {
		cancel()
		r.answered(c, err)
	}
	r.settle()
}

// by is how the next write that holds the writer ends: 0 commit or close, 1 rollback or close,
// 2 its context ends.
var by int

func (r *run) hold(c string, cancel func(), end func(by int)) {
	r.pc[c] = "uses"
	r.end[c] = func() {
		end(by)
		cancel()
	}
}

func (r *run) finish(c string, how int) {
	r.t.Helper()
	r.log = append(r.log, fmt.Sprintf("%s ends (%d)", c, how))
	by = how
	r.end[c]()
	delete(r.end, c)
	r.pc[c] = "start"
	r.settle()
}

func (r *run) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("%v, after:\n%s", err, r.log)
	}
}

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// conform checks the record against the configuration with its plants TRUE, with the steps between
// two observations that no state shows.
func (r *run) conform() {
	r.t.Helper()
	bin := spectest.Checker(r.t)
	f := folder(r.t)
	cfg := f.ConfigNamed(r.t, "SqliteWriterTurn.cfg")
	trace := filepath.Join(r.t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(r.rec.String()), 0o644); err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "8", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe writes:\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, out, r.log, r.rec)
	}
}

// The run of ReturnGives: database/sql ends a transaction whose context ended, and no call of the
// pool's runs then to give the turn back.
func TestATransactionEndedByItsContextLeavesTheWriterFree(t *testing.T) {
	r := start(t)
	r.do("c1", "begin")
	r.do("c2", "exec")
	r.finish("c1", 2)
	r.do("c2", "exec")
	r.conform()
}

// The run of CallGives: the turn is taken and database/sql answers the context's error before it
// lends the connection.
func TestACallWhoseContextHadEndedLeavesTheWriterFree(t *testing.T) {
	r := start(t)
	r.do("c1", "ended begin")
	r.do("c2", "ended exec")
	r.do("c3", "ended row")
	r.do("c1", "begin")
	r.finish("c1", 0)
	r.conform()
}

// The run of RefusesAfterCut: a write cut short makes SQLite roll the whole transaction back, and
// the statement the call sends next is refused rather than committed by itself.
func TestAStatementAfterSQLiteEndedItsTransactionDoesNotRunAlone(t *testing.T) {
	r := start(t)
	ctx := context.Background()
	tx, err := r.pool.BeginTx(ctx, nil)
	r.must(err)
	r.hold("c1", func() {}, func(int) { tx.Rollback() }) // nothing is left to roll back
	r.settle()
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := tx.ExecContext(short, `INSERT INTO t WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n LIMIT 1000000000) SELECT count(*) FROM n`); err == nil {
		t.Fatal("the write was not cut short")
	}
	tx.ExecContext(ctx, `INSERT INTO t VALUES (99)`) // what it answers is not the point
	r.finish("c1", 1)
	var n int
	r.must(r.pool.QueryRowContext(ctx, `SELECT count(*) FROM t WHERE x = 99`).Scan(&n))
	r.alone = n > 0
	r.observe(false)
	r.conform()
}

func TestRandomOrdersOfWritesAreBehavioursOfTheModel(t *testing.T) {
	for seed := range uint64(12) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 49))
			r := start(t)
			for range 30 {
				c := []string{"c1", "c2", "c3"}[rng.IntN(3)]
				if r.end[c] != nil {
					r.finish(c, rng.IntN(3))
				} else {
					r.do(c, ops[rng.IntN(len(ops))])
				}
			}
			for c := range r.end {
				r.finish(c, 0)
			}
			r.conform()
		})
	}
}
