//go:build ignore

package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"bites.dev/pg"
	"bites.dev/pgjobs"
)

// OrderPlaced is the payload of the confirmation job, stored as JSON.
type OrderPlaced struct {
	OrderID int64 `json:"order_id"`
}

// Every kind in the binary must have a handler on the worker, or the worker
// refuses to start, naming the kind.
var sendConfirmation = pgjobs.NewKind[OrderPlaced]("send-confirmation", pgjobs.KindOptions{
	MaxAttempts: 10, // retried with exponential backoff, then kept as failed
})

var insertReport = pg.NewExec(`
	INSERT INTO daily_reports (day, orders, units)
	SELECT $1::date, count(DISTINCT o.id), coalesce(sum((l->>'qty')::int), 0)
	FROM orders o CROSS JOIN LATERAL jsonb_array_elements(o.lines) l
	WHERE o.created_at >= $2 AND o.created_at < $3
	ON CONFLICT (day) DO NOTHING`)

type Mailer interface {
	// Send mails once per key: a second Send with the same key does nothing.
	Send(ctx context.Context, key, to, subject, body string) error
}

type logMailer struct{}

func (logMailer) Send(ctx context.Context, key, to, subject, body string) error {
	slog.InfoContext(ctx, "mail", "key", key, "to", to, "subject", subject)
	return nil
}

type Work struct {
	db   *pg.DB
	mail Mailer
}

func (w *Work) sendConfirmation(ctx context.Context, job pgjobs.Job[OrderPlaced]) error {
	order, err := findOrder.One(ctx, w.db, job.Payload.OrderID)
	if err != nil {
		return err
	}
	// A job runs at least once; its ID keys the mail so a retry does not send twice.
	return w.mail.Send(ctx, job.ID, order.Email,
		fmt.Sprintf("Order %d received", order.ID),
		fmt.Sprintf("We have your order of %d lines.", len(order.Lines)))
}

// nightlyReport counts the previous day's orders, from the time the run was
// due (in Asia/Jakarta), not from the time it happens to run.
func (w *Work) nightlyReport(ctx context.Context, run pgjobs.CronRun) error {
	y, m, d := run.At.AddDate(0, 0, -1).Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, run.At.Location())
	_, err := insertReport.Exec(ctx, w.db, start.Format(time.DateOnly), start, start.AddDate(0, 0, 1))
	return err
}
