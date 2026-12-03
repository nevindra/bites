package main

import (
	"context"
	"log/slog"
	"time"
	_ "time/tzdata" // Asia/Jakarta on a machine with no zoneinfo

	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgjobs"
)

// EmailSender sends a mail. key makes a second send of the same job a no-op.
type EmailSender interface {
	Send(ctx context.Context, key, to, subject string) error
}

// logSender is the stub main uses: it only logs.
type logSender struct{ log *slog.Logger }

func (s logSender) Send(ctx context.Context, key, to, subject string) error {
	s.log.InfoContext(ctx, "mail not sent, the sender is a stub", "key", key, "to", to, "subject", subject)
	return nil
}

// Confirmation is the arguments of a send-confirmation job.
type Confirmation struct {
	OrderID int64
	Email   string
}

// Report is the arguments of the nightly-report job.
type Report struct{}

// Jobs is the queue and the kind a handler enqueues.
type Jobs struct {
	Client  *pgjobs.Client
	Confirm *pgjobs.Kind[Confirmation]
}

var ordersSince = pg.NewQuery[int64](`SELECT count(*) FROM orders WHERE created_at >= $1`)

// registerJobs registers every kind and the nightly schedule, in every role.
func registerJobs(c *pgjobs.Client, db pg.DB, mail EmailSender) *Jobs {
	confirm := pgjobs.Register(c, "send-confirmation", func(ctx context.Context, job pgjobs.Job[Confirmation]) error {
		return mail.Send(ctx, job.ID.String(), job.Args.Email, "Your order is confirmed")
	}, pgjobs.KindOptions{MaxAttempts: 5})

	report := pgjobs.Register(c, "nightly-report", func(ctx context.Context, job pgjobs.Job[Report]) error {
		n, err := ordersSince.One(ctx, db, job.ScheduledAt.Add(-24*time.Hour))
		if err != nil {
			return err
		}
		slog.InfoContext(ctx, "nightly report", "orders", n)
		return nil
	})
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		panic(err)
	}
	report.Cron("nightly-report", "0 2 * * *", jakarta, Report{})
	return &Jobs{Client: c, Confirm: confirm}
}
