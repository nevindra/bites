//go:build ignore

package main

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"bites.dev/bites"
	"bites.dev/bites/cache"
	"bites.dev/bites/jobs"
	"bites.dev/bites/pg"
)

type Item struct {
	SKU string `validate:"min=1,max=40"`
	Qty int    `validate:"min=1,max=1000"`
}

// Order is the row; its items column is jsonb written with the same wire
// names as the API.
type Order struct {
	ID        int64
	Customer  string
	Email     string
	Items     []Item
	CreatedAt time.Time
}

var (
	insertOrder = pg.Query[Order](`INSERT INTO orders (customer, email, items, created_at)
		VALUES ($1, $2, $3, $4) RETURNING id, customer, email, items, created_at`)
	findOrder   = pg.Query[Order](`SELECT id, customer, email, items, created_at FROM orders WHERE id = $1`)
	countOrders = pg.Query[Count](`SELECT count(*) AS n FROM orders WHERE created_at >= $1`)
)

type Count struct{ N int64 }

// Confirmation is the job's arguments, stored as JSON.
type Confirmation struct {
	OrderID int64
	Email   string
}

// A Kind is declared once at package level, with its retry policy. Enqueue
// and the handler are both typed by Confirmation.
var sendConfirmation = jobs.Kind[Confirmation]("send_confirmation", jobs.Retry{
	Max:     5,
	Backoff: jobs.Exponential(10 * time.Second),
})

type Mailer interface {
	Send(ctx context.Context, idempotencyKey, to, subject string) error
}

type Orders struct {
	db    *pg.DB
	cache cache.Store
	mail  Mailer

	reports atomic.Int32 // how many nightly reports ran, for the test
}

type PlaceOrder struct {
	Body struct {
		Customer string `validate:"min=1,max=100"`
		Email    string `validate:"email"`
		Items    []Item `validate:"min=1,max=50"` // each Item validates itself
	}
}

// place inserts the order and enqueues its confirmation in one transaction:
// either both exist or neither does.
func (o *Orders) place(ctx context.Context, in PlaceOrder) (bites.Created[Order], error) {
	var order Order
	err := o.db.Tx(ctx, func(ctx context.Context, tx pg.Tx) (err error) {
		order, err = insertOrder.One(ctx, tx, in.Body.Customer, in.Body.Email, in.Body.Items, bites.Now(ctx))
		if err != nil {
			return err
		}
		return sendConfirmation.Enqueue(ctx, tx, Confirmation{OrderID: order.ID, Email: order.Email})
	})
	if err != nil {
		return bites.Created[Order]{}, err
	}
	return bites.Created[Order]{Body: order, Location: fmt.Sprintf("/orders/%d", order.ID)}, nil
}

// confirm runs in the worker, at least once: the job id is the mail's
// idempotency key, so a retry after a lost ack sends nothing twice.
func (o *Orders) confirm(ctx context.Context, job jobs.Job[Confirmation]) error {
	return o.mail.Send(ctx, job.ID, job.Args.Email, fmt.Sprintf("Order %d received", job.Args.OrderID))
}

type OrderID struct {
	ID int64 `path:"id"`
}

type Summary struct {
	ID       int64
	Customer string
	Units    int
}

// summary is cached for 30 seconds; Remember runs the function once even
// when many requests miss together.
func (o *Orders) summary(ctx context.Context, in OrderID) (Summary, error) {
	key := fmt.Sprintf("order-summary:%d", in.ID)
	s, err := cache.Remember(ctx, o.cache, key, 30*time.Second, func(ctx context.Context) (Summary, error) {
		order, err := findOrder.One(ctx, o.db, in.ID)
		if errors.Is(err, pg.ErrNoRows) {
			return Summary{}, bites.NotFound("order %d does not exist", in.ID)
		}
		s := Summary{ID: order.ID, Customer: order.Customer}
		for _, it := range order.Items {
			s.Units += it.Qty
		}
		return s, err
	})
	return s, err
}

// report is the nightly durable cron: it runs once per night across all
// workers, and a missed night is run when a worker returns.
func (o *Orders) report(ctx context.Context) error {
	o.reports.Add(1)
	since := bites.Now(ctx).Add(-24 * time.Hour)
	c, err := countOrders.One(ctx, o.db, since)
	if err == nil {
		bites.Log(ctx).Info("nightly report", "orders", c.N)
	}
	return err
}
