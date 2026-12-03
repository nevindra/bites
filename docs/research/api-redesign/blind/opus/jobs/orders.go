//go:build ignore

package main

import (
	"context"
	"fmt"
	"time"

	"bites.dev/bites"
	"bites.dev/cache"
	"bites.dev/pg"
)

type OrderLine struct {
	SKU string `json:"sku" validate:"min=1,max=32"`
	Qty int    `json:"qty" validate:"min=1,max=99"`
}

// Order's Lines is a jsonb column, read and written with the same json tags
// as the wire.
type Order struct {
	ID        int64       `json:"id"`
	Email     string      `json:"email"`
	Lines     []OrderLine `json:"lines"`
	CreatedAt time.Time   `json:"created_at"`
}

var (
	insertOrder = pg.NewQuery[Order](`
		INSERT INTO orders (email, lines) VALUES ($1, $2)
		RETURNING id, email, lines, created_at`)

	findOrder = pg.NewQuery[Order](`
		SELECT id, email, lines, created_at FROM orders WHERE id = $1`)
)

type Orders struct {
	db    *pg.DB
	cache *cache.Cache
	show  bites.Route[OrderID]
}

type OrderID struct {
	ID int64 `path:"id"`
}

type PlaceOrder struct {
	Body struct {
		Email string      `json:"email" validate:"email,max=254"`
		Lines []OrderLine `json:"lines" validate:"min=1,max=50"`
	}
}

func (o *Orders) place(ctx context.Context, in PlaceOrder) (bites.Created[Order], error) {
	var order Order
	err := o.db.Tx(ctx, func(tx *pg.Tx) error {
		var err error
		order, err = insertOrder.One(ctx, tx, in.Body.Email, in.Body.Lines)
		if err != nil {
			return err
		}
		// In the order's transaction: the job exists if and only if the order does.
		return sendConfirmation.Enqueue(ctx, tx, OrderPlaced{OrderID: order.ID})
	})
	if err != nil {
		return bites.Created[Order]{}, err
	}
	return bites.Created[Order]{Body: order, Location: o.show.URL(OrderID{ID: order.ID})}, nil
}

func (o *Orders) get(ctx context.Context, in OrderID) (Order, error) {
	return findOrder.One(ctx, o.db, in.ID)
}

type Summary struct {
	OrderID int64 `json:"order_id"`
	Lines   int   `json:"lines"`
	Units   int   `json:"units"`
}

func (o *Orders) summary(ctx context.Context, in OrderID) (Summary, error) {
	key := fmt.Sprintf("order-summary:%d", in.ID)
	return cache.Remember(ctx, o.cache, key, 5*time.Minute, func(ctx context.Context) (Summary, error) {
		order, err := findOrder.One(ctx, o.db, in.ID)
		if err != nil {
			return Summary{}, err // an error is not cached
		}
		s := Summary{OrderID: order.ID, Lines: len(order.Lines)}
		for _, l := range order.Lines {
			s.Units += l.Qty
		}
		return s, nil
	})
}
