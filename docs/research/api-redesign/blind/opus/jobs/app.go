//go:build ignore

package main

import (
	"time"

	"bites.dev/bites"
	"bites.dev/cache"
	"bites.dev/pg"
	"bites.dev/pgjobs"
)

func newWebApp(db *pg.DB, c *cache.Cache, opts ...bites.Option) *bites.App {
	app := bites.New(opts...)
	app.Service(db)

	o := &Orders{db: db, cache: c}

	pub := app.Public()
	bites.Post(pub, "/orders", o.place)
	o.show = bites.Get(pub, "/orders/{id}", o.get)
	bites.Get(pub, "/orders/{id}/summary", o.summary)

	// In process, on every web instance, not durable: a missed sweep is
	// done by the next one.
	app.Every("cache-sweep", 10*time.Minute, c.Sweep)

	return app
}

func newWorker(queue *pgjobs.Queue, db *pg.DB, mail Mailer) *pgjobs.Worker {
	w := queue.Worker(pgjobs.WorkerOptions{Concurrency: 4})
	work := &Work{db: db, mail: mail}

	pgjobs.Handle(w, sendConfirmation, work.sendConfirmation)

	// Durable: one worker among all instances runs each 02:00, and a run
	// missed while every worker was down is run when one comes back.
	w.Cron("nightly-report", "CRON_TZ=Asia/Jakarta 0 2 * * *", work.nightlyReport)

	return w
}

// newWorkerApp serves no routes, only /livez and /readyz, and runs the worker
// as a Service: started after db, stopped before it, its jobs given the
// shutdown grace to finish.
func newWorkerApp(db *pg.DB, w *pgjobs.Worker, opts ...bites.Option) *bites.App {
	app := bites.New(opts...)
	app.Service(db)
	app.Service(w)
	return app
}
