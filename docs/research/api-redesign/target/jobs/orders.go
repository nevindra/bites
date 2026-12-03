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

// SKU is a product code, 1 to 64 characters.
type SKU string

func (SKU) Length() (min, max int) { return 1, 64 }

// Qty is how many of a SKU one line orders, 1 to 99.
type Qty int64

func (Qty) Range() (min, max int64) { return 1, 99 }

// Email is where the confirmation goes.
type Email string

func (Email) Format() string { return "email" }

// Line is one SKU and how many of it.
type Line struct {
	SKU SKU `json:"sku"`
	Qty Qty `json:"qty"`
}

// Lines is the 1 to 50 lines of an order.
type Lines []Line

func (Lines) Items() (min, max int) { return 1, 50 }

// Order is one row of the orders table.
type Order struct {
	ID        int64 `db:",default"`
	Email     Email
	Items     Lines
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
	show  bites.Route[GetOrder]
}

type PlaceOrder struct {
	Body struct {
		Email Email
		Items Lines
	}
}

// Place stores the order and its confirmation job in one transaction.
func (h *Orders) Place(ctx context.Context, in PlaceOrder) (bites.Created[Order], error) {
	var o Order
	err := pg.Tx(ctx, h.db, pg.TxOptions{}, func(tx pg.DB) (err error) {
		if o, err = ordersTable.Insert(ctx, tx, Order{Email: in.Body.Email, Items: in.Body.Items}); err != nil {
			return err
		}
		_, err = h.jobs.Confirm.Enqueue(ctx, tx, Confirmation{OrderID: o.ID, Email: string(o.Email)})
		return err
	})
	return bites.CreatedAt(h.show, o, func(in *GetOrder) { in.Path.ID = o.ID }), err
}

type GetOrder struct {
	Path struct{ ID int64 }
}

// Get answers the summary of an order, cached for a minute. T19: Remember is a generic method.
func (h *Orders) Get(ctx context.Context, in GetOrder) (Summary, error) {
	return h.cache.Remember(ctx, "order:"+strconv.FormatInt(in.Path.ID, 10), time.Minute,
		func(ctx context.Context) (Summary, error) {
			o, err := findOrder.One(ctx, h.db, in.Path.ID)
			if err != nil {
				return Summary{}, err
			}
			s := Summary{ID: o.ID, Lines: len(o.Items), CreatedAt: o.CreatedAt}
			for _, l := range o.Items {
				s.Units += int64(l.Qty)
			}
			return s, nil
		})
}

// purgeOld deletes the orders older than 90 days; the sweep runs it every hour.
func purgeOld(db pg.DB) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := purgeOrders.Exec(ctx, db, bites.Now(ctx).AddDate(0, 0, -90))
		return err
	}
}
