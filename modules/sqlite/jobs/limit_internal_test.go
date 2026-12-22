package jobs

import (
	"context"
	"testing"

	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
)

type upload struct {
	User string `json:"user"`
}

func TestAClaimTakesNoMoreJobsOfAKeyThanItsKindsLimitLeavesFree(t *testing.T) {
	ctx := context.Background()
	pool := sqlitetest.Open(t)
	c := New(pool)
	sqlitetest.Migrate(t, pool, c.Migrations())
	k := c.Kind("upload", func(context.Context, Job[upload]) error { return nil }, KindOptions{MaxRunningPerKey: 2})
	free := c.Kind("free", func(context.Context, Job[upload]) error { return nil })
	for range 4 {
		if _, err := k.Enqueue(ctx, pool, upload{User: "u1"}, EnqueueOptions{LimitKey: "u1"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := k.Enqueue(ctx, pool, upload{User: "u2"}, EnqueueOptions{LimitKey: "u2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := free.Enqueue(ctx, pool, upload{}); err != nil {
		t.Fatal(err)
	}
	kinds := []string{"free", "upload"}
	recs, _, err := c.claim(ctx, DefaultQueue, 10, kinds, nil)
	if err != nil {
		t.Fatal(err)
	}
	per := map[string]int{}
	for _, r := range recs {
		per[r.Kind+"/"+r.LimitKey]++
	}
	if len(recs) != 4 || per["upload/u1"] != 2 || per["upload/u2"] != 1 || per["free/"] != 1 {
		t.Fatalf("the first claim took %v; want two of u1, the one of u2 and the free job", per)
	}
	again, _, err := c.claim(ctx, DefaultQueue, 10, kinds, nil)
	if err != nil || len(again) != 0 {
		t.Fatalf("a claim while u1 runs two took %d (%v); want none", len(again), err)
	}
	var u1 Record
	for _, r := range recs {
		if r.LimitKey == "u1" {
			u1 = r.Record
		}
	}
	if _, err := c.st.qComplete.Exec(ctx, pool, u1.ID, mustClaimOf(t, c, u1.ID), c.now()); err != nil {
		t.Fatal(err)
	}
	third, _, err := c.claim(ctx, DefaultQueue, 10, kinds, nil)
	if err != nil || len(third) != 1 || third[0].LimitKey != "u1" {
		t.Fatalf("once a job of u1 ended the claim took %d (%v); want one more of u1", len(third), err)
	}
}

// mustClaimOf reads the claim a running job carries.
func mustClaimOf(t *testing.T, c *Queue, id any) string {
	t.Helper()
	var claim string
	if err := c.db.QueryRowContext(context.Background(), `SELECT claim FROM bites_jobs WHERE id = $1`, id).Scan(&claim); err != nil {
		t.Fatal(err)
	}
	return claim
}
