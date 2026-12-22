package jobs_test

// What twin_test.go needs that only this module's SQL can write.

import (
	"testing"
	"time"

	"github.com/nevindra/bites/modules/sqlite/jobs"
)

// insertStuck puts n running jobs of kind "k" whose lease ran out a minute ago.
func insertStuck(t *testing.T, w *world, n int) {
	t.Helper()
	insertRows(t, w, n, "running", time.Now().Add(-time.Minute), nil)
}

// insertDone puts n completed jobs of kind "k" that ended thirty days ago.
func insertDone(t *testing.T, w *world, n int) {
	t.Helper()
	if _, err := w.pool.ExecContext(ctx, `DELETE FROM bites_jobs`); err != nil {
		t.Fatal(err)
	}
	insertRows(t, w, n, "completed", time.Time{}, time.Now().Add(-30*24*time.Hour))
}

func insertRows(t *testing.T, w *world, n int, state string, leaseUntil time.Time, finished any) {
	t.Helper()
	at := func(v time.Time) string { return v.UTC().Format("2006-01-02T15:04:05.000Z") }
	var lease, claim, end any
	if !leaseUntil.IsZero() {
		lease, claim = at(leaseUntil), "00000000-0000-7000-8000-000000000000"
	}
	if f, ok := finished.(time.Time); ok {
		end = at(f)
	}
	now := at(time.Now().Add(-time.Hour))
	if _, err := w.pool.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < $1)
		INSERT INTO bites_jobs (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at, lease_until, claim, finished_at)
		SELECT printf('%08x-0000-7000-8000-%012x', $2, i), 'k', 'default', $3, '{}', 0, 1, 20, $4, $4, $4, $5, $6, $7 FROM n`,
		n, n, state, now, lease, claim, end); err != nil {
		t.Fatal(err)
	}
}

// waking is o with what lets a write through the pool wake the Worker: sqlite/jobs needs nothing,
// the pool being this process's own.
func waking(_ *world, o jobs.Options) jobs.Options { return o }
