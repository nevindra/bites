package jobs

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

// claimWorld is a Queue on empty tables of its own, with the kind "send".
func claimWorld(t *testing.T) (*Queue, *pg.Pool) {
	t.Helper()
	pool := pgtest.Open(t)
	c := NewWith(pool, Options{Log: slog.New(slog.DiscardHandler)})
	pgtest.Migrate(t, pool, c.Migrations())
	c.Kind("send", func(context.Context, Job[struct{}]) error { return nil })
	return c, pool
}

func mustExec(t *testing.T, pool *pg.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// storeJobs inserts n jobs of the kind "send" in state, their run time in the past.
func storeJobs(t *testing.T, c *Queue, pool *pg.Pool, state State, n int) {
	t.Helper()
	mustExec(t, pool, `INSERT INTO "`+c.table+`" (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at, finished_at, lease_until, claim)
SELECT gen_random_uuid(), 'send', 'default', $1, '{}', 0, CASE WHEN $1 = 'available' THEN 0 ELSE 1 END, 20, now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour',
	CASE WHEN $1 = 'completed' THEN now() - interval '1 minute' END,
	CASE WHEN $1 = 'running' THEN now() - interval '1 minute' END,
	CASE WHEN $1 = 'running' THEN gen_random_uuid() END
FROM generate_series(1, $2::int)`, string(state), n)
}

func countJobs(t *testing.T, c *Queue, pool *pg.Pool, state State) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM "`+c.table+`" WHERE state = $1`, string(state)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// tableStates are what a jobs table may look like to the planner when a burst arrives: the state of
// a queue that was idle is the second or the third, whose statistics say that no job is available.
var tableStates = []struct {
	name    string
	prepare func(t *testing.T, c *Queue, pool *pg.Pool)
}{
	{"a fresh table", func(*testing.T, *Queue, *pg.Pool) {}},
	{"a table analyzed while empty", func(t *testing.T, c *Queue, pool *pg.Pool) {
		mustExec(t, pool, `ANALYZE "`+c.table+`"`)
	}},
	{"50,000 completed jobs analyzed while idle", func(t *testing.T, c *Queue, pool *pg.Pool) {
		storeJobs(t, c, pool, StateCompleted, 50000)
		mustExec(t, pool, `ANALYZE "`+c.table+`"`)
	}},
}

// Issue #202: with "id IN (SELECT ... LIMIT n FOR UPDATE SKIP LOCKED)" the planner may run the
// limited select again for each row of an outer scan, and a claim of one then took every due job.
func TestAClaimOfNTakesAtMostNJobsWhateverTheTablesStatisticsSay(t *testing.T) {
	for _, st := range tableStates {
		t.Run(st.name, func(t *testing.T) {
			c, pool := claimWorld(t)
			st.prepare(t, c, pool)
			storeJobs(t, c, pool, StateAvailable, 300)
			taken := 0
			// At the limit's edges: one, the default queue's ten, and the largest batch.
			for _, n := range []int{1, 2, 10, maxBatch} {
				recs, _, err := c.claim(context.Background(), DefaultQueue, n, []string{"send"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				taken += n
				if len(recs) != n {
					t.Errorf("a claim of %d took %d jobs", n, len(recs))
				}
				if running := countJobs(t, c, pool, StateRunning); running != taken {
					t.Fatalf("%d jobs are running after claims of %d in all", running, taken)
				}
			}
			// Fewer due jobs than the claim asks for: it takes those there are, and then none.
			left := 300 - taken
			mustExec(t, pool, `DELETE FROM "`+c.table+`" WHERE id IN (SELECT id FROM "`+c.table+`" WHERE state = 'available' ORDER BY id OFFSET 3)`)
			for _, want := range []int{min(left, 3), 0} {
				recs, _, err := c.claim(context.Background(), DefaultQueue, 10, []string{"send"}, nil)
				if err != nil || len(recs) != want {
					t.Errorf("a claim of 10 with %d due took %d jobs (%v)", want, len(recs), err)
				}
			}
		})
	}
}

// Issue #202: the claim took 8.6 s for 10,000 due jobs, and with 20,000 it ran into writeWait and
// took nothing, so the queue stood still until something analyzed the table.
func TestAClaimFromALargeBurstOnATableAnalyzedWhileIdleIsQuick(t *testing.T) {
	c, pool := claimWorld(t)
	storeJobs(t, c, pool, StateCompleted, 50000)
	mustExec(t, pool, `ANALYZE "`+c.table+`"`)
	storeJobs(t, c, pool, StateAvailable, 20000)
	best := time.Hour
	for range 3 { // the best of three, so a busy machine does not fail the test
		began := time.Now()
		recs, _, err := c.claim(context.Background(), DefaultQueue, 10, []string{"send"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		best = min(best, time.Since(began))
		if len(recs) != 10 {
			t.Fatalf("a claim of 10 took %d jobs", len(recs))
		}
	}
	if best > 100*time.Millisecond {
		t.Errorf("a claim of 10 from 20,000 due jobs took %v, want under 100ms", best)
	}
}

// The claim runs its limited select once, on the claim index, and reaches the jobs it found by
// their key, so what it reads does not grow with the finished jobs the table keeps.
func TestTheClaimReadsNoMoreWhenTheTableKeepsMoreFinishedJobs(t *testing.T) {
	var read []int
	for _, completed := range []int{10000, 100000} {
		c, pool := claimWorld(t)
		mustExec(t, pool, c.q.ensureQueues, c.queues)
		storeJobs(t, c, pool, StateCompleted, completed)
		mustExec(t, pool, `ANALYZE "`+c.table+`"`)
		storeJobs(t, c, pool, StateAvailable, 1000)
		plan, buffers := explainClaim(t, c, pool, 10)
		if !strings.Contains(plan, "using "+c.table+"_claim_idx") || !strings.Contains(plan, c.table+"_pkey") || strings.Contains(plan, "Seq Scan on "+c.table) {
			t.Errorf("the claim does not go through the claim index and the primary key:\n%s", plan)
		}
		read = append(read, buffers)
	}
	if read[0] <= 0 || read[1] > read[0]*3/2 {
		t.Errorf("a claim of 10 read %d buffers beside 10,000 completed jobs and %d beside 100,000", read[0], read[1])
	}
}

// explainClaim is the plan of a claim of n, run and rolled back, and the buffers it read.
func explainClaim(t *testing.T, c *Queue, pool *pg.Pool, n int) (plan string, buffers int) {
	t.Helper()
	return explain(t, pool, c.q.claim, c.at(), micros(time.Minute), [16]byte{1}, DefaultQueue, []string{"send"}, n, [][16]byte{}, []string{})
}

// explain is the plan of a statement, run and rolled back, and the buffers it read.
func explain(t *testing.T, pool *pg.Pool, sql string, args ...any) (plan string, buffers int) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS, COSTS OFF) "+sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if _, shared, ok := strings.Cut(l, "Buffers: shared "); ok { // the first is the whole statement's
			for _, f := range strings.Fields(shared) {
				if name, v, _ := strings.Cut(f, "="); name == "hit" || name == "read" {
					k, err := strconv.Atoi(v)
					if err != nil {
						t.Fatal(err)
					}
					buffers += k
				}
			}
			break
		}
	}
	return strings.Join(lines, "\n"), buffers
}

// The heartbeat reaches the jobs it extends by their key, whatever the table keeps beside them.
func TestTheHeartbeatFindsItsJobsByTheirKeyOnATableOfFinishedJobs(t *testing.T) {
	ctx := context.Background()
	c, pool := claimWorld(t)
	storeJobs(t, c, pool, StateCompleted, 50000)
	mustExec(t, pool, `ANALYZE "`+c.table+`"`)
	storeJobs(t, c, pool, StateAvailable, 100)
	recs, claim, err := c.claim(ctx, DefaultQueue, 100, []string{"send"}, nil)
	if err != nil || len(recs) != 100 {
		t.Fatalf("the claim took %d jobs, %v", len(recs), err)
	}
	var ids, claims [][16]byte
	for _, rec := range recs {
		ids, claims = append(ids, [16]byte(rec.ID)), append(claims, claim)
	}
	plan, _ := explain(t, pool, c.q.heartbeat, c.at(), ids, claims, micros(time.Minute))
	if !strings.Contains(plan, "using "+c.table+"_pkey") || strings.Contains(plan, "Seq Scan on "+c.table) {
		t.Errorf("the heartbeat does not go through the primary key:\n%s", plan)
	}
}

// TestTheClaimQueryIsAnIndexScanOnATableOfAMillionCompletedJobs fills a table with 1,000,000
// completed and 1,000 available jobs and prints the plan of the claim and the times of Counts and
// Work, failing when the claim is not an index scan of the claim index. It takes a while, so it
// runs only with PGJOBS_EXPLAIN=1.
func TestTheClaimQueryIsAnIndexScanOnATableOfAMillionCompletedJobs(t *testing.T) {
	if os.Getenv("PGJOBS_EXPLAIN") == "" {
		t.Skip("PGJOBS_EXPLAIN is not set; this test fills a table of a million rows")
	}
	c, pool := claimWorld(t)
	ctx := context.Background()
	mustExec(t, pool, c.q.ensureQueues, c.queues)
	storeJobs(t, c, pool, StateCompleted, 1000000)
	storeJobs(t, c, pool, StateAvailable, 1000)
	mustExec(t, pool, `ANALYZE "`+c.table+`"`)
	plan, _ := explainClaim(t, c, pool, 10)
	t.Logf("claim of 10:\n%s", plan)
	if !strings.Contains(plan, "Index Scan using "+c.table+"_claim_idx") || strings.Contains(plan, "Seq Scan on "+c.table) {
		t.Errorf("the claim is not an index scan of the claim index")
	}
	for range 3 {
		began := time.Now()
		if _, err := c.Counts(ctx); err != nil {
			t.Fatal(err)
		}
		t.Logf("Counts over 1,001,000 rows took %v", time.Since(began))
	}
	began := time.Now()
	n, err := c.Work(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Work ran %d jobs in %v", n, time.Since(began))
}

// The rescue and the prune take their rows in batches of pruneBatch, in the claim's form.
func TestARescueAndAPruneStatementTakeAtMostOneBatch(t *testing.T) {
	for _, st := range tableStates {
		t.Run(st.name, func(t *testing.T) {
			c, pool := claimWorld(t)
			st.prepare(t, c, pool)
			storeJobs(t, c, pool, StateRunning, pruneBatch+500)
			tag, err := pool.Exec(context.Background(), c.q.rescue, c.at())
			if err != nil || tag.RowsAffected() != pruneBatch {
				t.Errorf("one rescue statement took %d jobs (%v), want %d", tag.RowsAffected(), err, pruneBatch)
			}
			mustExec(t, pool, `DELETE FROM "`+c.table+`" WHERE state <> 'completed'`)
			storeJobs(t, c, pool, StateCompleted, pruneBatch+500)
			tag, err = pool.Exec(context.Background(), c.q.prune, string(StateCompleted), c.at(), micros(time.Second))
			if err != nil || tag.RowsAffected() != pruneBatch {
				t.Errorf("one prune statement deleted %d jobs (%v), want %d", tag.RowsAffected(), err, pruneBatch)
			}
		})
	}
}
