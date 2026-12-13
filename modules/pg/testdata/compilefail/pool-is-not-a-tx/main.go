// A *pg.Pool and a *pgx.Conn are not a pg.Tx, so a job cannot be completed or fenced outside the
// transaction of its writes (ADR 0095).
package main

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/jobs"
)

func handle(ctx context.Context, job jobs.Job[int], pool *pg.Pool, conn *pgx.Conn, db pg.DB) {
	_ = job.Complete(ctx, pool) // ERROR "\\*pg.Pool does not implement pg.Tx \\(missing method Commit\\)"
	_ = job.Fence(ctx, pool)    // ERROR "\\*pg.Pool does not implement pg.Tx \\(missing method Commit\\)"
	_ = job.Complete(ctx, conn) // ERROR "\\*pgx.Conn does not implement pg.Tx \\(missing method Commit\\)"
	_ = job.Complete(ctx, db)   // ERROR "pg.DB does not implement pg.Tx \\(missing method Commit\\)"
}

func main() {}
