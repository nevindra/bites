package synctest_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pgjobs"
	"github.com/nevindra/bites/modules/pgmigrate"
)

type mail struct {
	To string `json:"to"`
}

var seq atomic.Int32

// world makes the pool and the table INSIDE the bubble (the pool's goroutines belong to it) and
// drops both before the bubble ends, since pool.Close must run before synctest.Test returns.
func world(t *testing.T) (*pgxpool.Pool, string) {
	url := os.Getenv("BITES_PG_URL")
	if url == "" {
		t.Skip("BITES_PG_URL names no Postgres")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	table := fmt.Sprintf("t_sync_%d_%d", os.Getpid(), seq.Add(1))
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DROP TABLE IF EXISTS "`+table+`", "`+table+`_periodic", "`+table+`_queues"`)
		pool.Exec(context.Background(), `DELETE FROM bites_migrations WHERE set_name = $1`, "pgjobs/"+table)
		pool.Close()
	})
	return pool, table
}

func queue(t *testing.T, pool *pgxpool.Pool, table string, o pgjobs.Options) *pgjobs.Queue {
	o.DB, o.Table = pool, table
	o.Log = slog.New(slog.DiscardHandler)
	q := pgjobs.New(o)
	if err := pgmigrate.Run(context.Background(), pool, q.Migrations()); err != nil {
		t.Fatal(err)
	}
	return q
}

// The heartbeat test of pgjobs (service_test.go) with its real sleeps made fake: a job three and a
// half leases long, kept by the heartbeat while a second instance polls every 20 ms.
func TestPgjobsHeartbeatKeepsALeaseInABubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool, table := world(t)
		o := pgjobs.Options{Lease: time.Second, PollEvery: 20 * time.Millisecond}
		a, b := queue(t, pool, table, o), queue(t, pool, table, o)
		var runs atomic.Int32
		started := make(chan struct{}, 2)
		h := func(ctx context.Context, job pgjobs.Job[mail]) error {
			runs.Add(1)
			started <- struct{}{}
			select {
			case <-time.After(3500 * time.Millisecond):
				return nil
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
		ka := a.Kind("long", h)
		b.Kind("long", h)
		e, err := ka.Enqueue(context.Background(), pool, mail{})
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []*pgjobs.Queue{a, b} {
			app := bites.New()
			app.Public()
			app.Service(q.Worker())
			bitetest.Start(t, app)
			if q == a {
				<-started
			}
		}
		first, _ := a.Get(context.Background(), e.ID)
		time.Sleep(2 * time.Second)
		later, _ := a.Get(context.Background(), e.ID)
		t.Logf("lease %v then %v (fake time now %v)", first.LeaseUntil.Format(time.TimeOnly), later.LeaseUntil.Format(time.TimeOnly), time.Now().Format(time.TimeOnly))
		if !later.LeaseUntil.After(first.LeaseUntil.Add(500 * time.Millisecond)) {
			t.Fatalf("the lease was not extended")
		}
		time.Sleep(2 * time.Second)
		r, _ := a.Get(context.Background(), e.ID)
		if r.State != pgjobs.StateCompleted || runs.Load() != 1 || r.Attempt != 1 {
			t.Fatalf("job %s attempt %d runs %d", r.State, r.Attempt, runs.Load())
		}
	})
}

// A worker that died mid-job, forged in SQL (the real test kills a child process, which cannot be
// in a bubble): the row says running with a lease of one fake second; Work finds nothing until the
// lease has passed, then runs it again as attempt 2.
func TestPgjobsLeaseRunsOutInABubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool, table := world(t)
		q := queue(t, pool, table, pgjobs.Options{Lease: time.Second})
		var runs atomic.Int32
		k := q.Kind("slow", func(_ context.Context, job pgjobs.Job[mail]) error {
			runs.Add(1)
			if job.Attempt != 2 {
				t.Errorf("attempt %d", job.Attempt)
			}
			return nil
		})
		ctx := context.Background()
		e, err := k.Enqueue(ctx, pool, mail{To: "a@b"})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if _, err := pool.Exec(ctx, `UPDATE "`+table+`" SET state='running', attempt=1, attempted_at=$1, lease_until=$2, claim=$3 WHERE id=$4`,
			now, now.Add(time.Second), uuid.New(), e.ID); err != nil {
			t.Fatal(err)
		}
		if n, err := q.Work(ctx); err != nil || n != 0 || runs.Load() != 0 {
			t.Fatalf("ran inside the lease: n=%d err=%v", n, err)
		}
		time.Sleep(1500 * time.Millisecond)
		n, err := q.Work(ctx)
		r, _ := q.Get(ctx, e.ID)
		t.Logf("after the lease: n=%d err=%v state=%s attempt=%d last_error=%.40q", n, err, r.State, r.Attempt, r.LastError)
		if err != nil || n != 1 || r.State != pgjobs.StateCompleted || runs.Load() != 1 {
			t.Fatalf("not rescued")
		}
	})
}
