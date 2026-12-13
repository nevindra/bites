// A *sqlite.Pool and a sqlite.DB are not a sqlite.Tx, so a job cannot be completed or fenced outside
// the transaction of its writes (ADR 0122).
package main

import (
	"context"

	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/jobs"
)

func handle(ctx context.Context, job jobs.Job[int], pool *sqlite.Pool, db sqlite.DB) {
	_ = job.Complete(ctx, pool) // ERROR "Pool does not implement .*Tx \\(missing method Commit\\)"
	_ = job.Fence(ctx, pool)    // ERROR "Pool does not implement .*Tx \\(missing method Commit\\)"
	_ = job.Complete(ctx, db)   // ERROR "DB does not implement .*Tx \\(missing method Commit\\)"
}

func main() {}
