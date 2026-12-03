//go:build ignore

package main

import (
	"context"
	"strconv"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg"
)

// Line is one SKU and how many of it.
type Line struct {
	SKU string `json:"sku" validate:"min=1,max=64"`
	Qty int64  `json:"qty" validate:"min=1,max=99"`
}

// Order is one row of the orders table.
type Order struct {
	ID        int64 `db:",default"`
	Email     string
	Items     []Line
	CreatedAt time.Time `db:",default"`
}

// Summary is what GET /orders/{id} answers, and what is cached.
type Summary struct {
	ID        int64
	Lines     int
	Units     int64
	CreatedAt time.Time
}

var (
	ordersTable = pg.NewTable[Order]("orders")
	findOrder   = pg.NewQuery[Order](`SELECT id, email, items, created_at FROM orders WHERE id = $1`)
	purgeOrders = pg.NewStatement(`DELETE FROM orders WHERE created_at < $1`)
)

// Orders holds what the handlers need.
type Orders struct {
	db    pg.DB
	jobs  *Jobs
	cache *cache.Cache
	show  bites.Route[OrderID]
}

type PlaceOrder struct {
	Body struct {
		Email string `validate:"email"`
		Items []Line `validate:"min=1,max=50"`
	}
}

// Place stores the order and its confirmation job in one transaction.
func (h *Orders) Place(ctx context.Context, in PlaceOrder) (bites.Created[Order], error) {
	var o Order
	err := pg.Tx(ctx, h.db, pg.TxOptions{}, func(tx pg.DB) (err error) {
		if o, err = ordersTable.Insert(ctx, tx, Order{Email: in.Body.Email, Items: in.Body.Items}); err != nil {
			return err
		}
		_, err = h.jobs.Confirm.Enqueue(ctx, tx, Confirmation{OrderID: o.ID, Email: o.Email})
		return err
	})
	return bites.Created[Order]{Body: o, Location: h.show.URL(OrderID{ID: o.ID})}, err
}

type OrderID struct {
	ID int64 `path:"id"`
}

// Get answers the summary of an order, cached for a minute.
func (h *Orders) Get(ctx context.Context, in OrderID) (Summary, error) {
	return h.cache.Remember(ctx, "order:"+strconv.FormatInt(in.ID, 10), time.Minute,
		func(ctx context.Context) (Summary, error) {
			o, err := findOrder.One(ctx, h.db, in.ID)
			if err != nil {
				return Summary{}, err
			}
			s := Summary{ID: o.ID, Lines: len(o.Items), CreatedAt: o.CreatedAt}
			for _, l := range o.Items {
				s.Units += l.Qty
			}
			return s, nil
		})
}

// purgeOld deletes the orders older than 90 days; the worker runs it every hour.
func purgeOld(db pg.DB) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := purgeOrders.Exec(ctx, db, bites.Now(ctx).AddDate(0, 0, -90))
		return err
	}
}
