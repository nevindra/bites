//go:build ignore

package main

import (
	"time"

	"bites.dev/bites"
	"bites.dev/bites/cache"
	"bites.dev/bites/cache/pgcache"
	"bites.dev/bites/jobs"
	"bites.dev/bites/jobs/pgjobs"
	"bites.dev/bites/pg"
)

// Stack is what both roles share.
type Stack struct {
	db     *pg.DB
	queue  *jobs.Queue
	cache  *pgcache.Store
	orders *Orders
}

func newStack(db *pg.DB, mail Mailer) *Stack {
	q := pgjobs.New(db)
	c := pgcache.New(db)
	o := &Orders{db: db, cache: c, mail: mail}
	jobs.Handle(q, sendConfirmation, o.confirm)
	// Durable: stored in Postgres, fired once per tick by whichever worker
	// wins it. "TZ=" gives the zone; an unknown zone refuses at Build.
	q.Schedule("nightly-report", "TZ=Asia/Jakarta 0 2 * * *", o.report)
	return &Stack{db: db, queue: q, cache: c, orders: o}
}

// web serves HTTP. It enqueues jobs but never runs them.
func (s *Stack) web(opts ...bites.Option) *bites.App {
	app := bites.New(opts...)
	app.Manage(s.db)
	// In-process, per instance, lost on restart: fine for clearing expired
	// cache rows, which every instance may do.
	app.Every(10*time.Minute, "sweep-cache", cache.Sweeper(s.cache))

	orders := app.Group("/orders", bites.Public())
	bites.Post(orders, "", s.orders.place)
	bites.Get(orders, "/{id}", s.orders.summary)
	return app
}

// worker runs jobs and the durable cron. It has no routes, only health.
func (s *Stack) worker(opts ...bites.Option) *bites.App {
	app := bites.New(opts...)
	app.Manage(s.db)
	app.Manage(s.queue.Worker()) // stopped before the db, because registered after it
	return app
}
