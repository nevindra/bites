package jobs_test

// What twin_test.go needs that only this module's SQL can write.

import (
	"testing"

	"github.com/nevindra/bites/modules/pg/jobs"
)

// insertStuck puts n running jobs of kind "k" whose lease ran out a minute ago.
func insertStuck(t *testing.T, w *world, n int) {
	t.Helper()
	if _, err := w.pool.Exec(ctx, `INSERT INTO "`+w.table+`" (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at, lease_until, claim)
		SELECT gen_random_uuid(), 'k', 'default', 'running', '{}', 0, 1, 20, now(), now(), now(), now() - interval '1 minute', gen_random_uuid() FROM generate_series(1, $1)`, n); err != nil {
		t.Fatal(err)
	}
}

// insertDone puts n completed jobs of kind "k" that ended thirty days ago, in an empty table.
func insertDone(t *testing.T, w *world, n int) {
	t.Helper()
	if _, err := w.pool.Exec(ctx, `DELETE FROM "`+w.table+`"`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, `INSERT INTO "`+w.table+`" (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at, finished_at)
		SELECT gen_random_uuid(), 'k', 'default', 'completed', '{}', 0, 1, 20, now(), now(), now(), now() - interval '30 days' FROM generate_series(1, $1)`, n); err != nil {
		t.Fatal(err)
	}
}

// waking is o with what lets a write through the pool wake the Worker: pg/jobs is told by a
// notifier.
func waking(w *world, o jobs.Options) jobs.Options {
	o.Notify = newNotifier(w)
	return o
}
