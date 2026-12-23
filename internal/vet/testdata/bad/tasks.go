package bad

import (
	"context"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/job"
)

func sweep(context.Context) error { return nil }

var _ = job.Every("at-package-level", time.Hour, sweep) // want dropped-task "job.Every"

// tasks makes a task of each constructor and drops it, and keeps the ones it gives to Manage.
func tasks(app *bites.App) job.Task {
	job.Every("sweep", time.Hour, sweep)            // want dropped-task "job.Every"
	job.Cron("report", "0 7 * * *", sweep)          // want dropped-task "job.Cron"
	_ = job.Worker("mailer", sweep)                 // want dropped-task "job.Worker"
	(job.Every("parenthesised", time.Hour, sweep))  // want dropped-task "app.Manage"
	var _ = job.Every("declared", time.Hour, sweep) // want dropped-task "job.Every"

	app.Manage(job.Every("managed", time.Hour, sweep))
	kept := job.Every("kept", time.Hour, sweep)
	app.Manage(kept)
	return job.Every("returned", time.Hour, sweep)
}
