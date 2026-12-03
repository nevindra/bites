//go:build ignore

package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"bites.dev/bites"
	"bites.dev/bites/bitetest"
	"bites.dev/cache"
	"bites.dev/pg"
	"bites.dev/pg/pgtest"
	"bites.dev/pgjobs"
)

type sentMail struct{ key, to string }

type fakeMailer struct {
	mu   sync.Mutex
	sent map[string]sentMail
}

func (m *fakeMailer) Send(ctx context.Context, key, to, subject, body string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sent == nil {
		m.sent = map[string]sentMail{}
	}
	m.sent[key] = sentMail{key: key, to: to}
	return nil
}

func (m *fakeMailer) all() []sentMail {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []sentMail
	for _, s := range m.sent {
		all = append(all, s)
	}
	return all
}

func TestBothRolesStart(t *testing.T) {
	db, err := pg.Open("postgres://unused", pg.Options{Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	queue := pgjobs.New(db)
	if err := newWebApp(db, cache.New(cache.NewMemory())).Check(); err != nil {
		t.Error(err)
	}
	if err := newWorkerApp(db, newWorker(queue, db, &fakeMailer{})).Check(); err != nil {
		t.Error(err)
	}
}

func TestOrders(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t, pg.Options{Migrations: migrations})
	queue := pgjobs.New(db)

	jakarta, _ := time.LoadLocation("Asia/Jakarta")
	clock := bitetest.NewClock(time.Date(2026, 12, 3, 1, 59, 0, 0, jakarta))

	mail := &fakeMailer{}
	w := newWorker(queue, db, mail)
	c := bitetest.New(t, newWebApp(db, cache.New(cache.NewMemory()), bites.WithClock(clock)))
	bitetest.New(t, newWorkerApp(db, w, bites.WithClock(clock)))

	order := map[string]any{
		"email": "ann@example.com",
		"lines": []map[string]any{{"sku": "tea", "qty": 2}, {"sku": "cup", "qty": 1}},
	}

	var placed Order

	t.Run("an order is a 201 and the worker mails its confirmation", func(t *testing.T) {
		c.Post("/orders", order).Expect(t, 201).JSON(t, &placed)
		if err := w.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		sent := mail.all()
		if len(sent) != 1 || sent[0].to != "ann@example.com" {
			t.Errorf("sent %+v, want one mail to ann@example.com", sent)
		}
	})

	t.Run("the summary totals the units", func(t *testing.T) {
		var s Summary
		c.Get(fmt.Sprintf("/orders/%d/summary", placed.ID)).Expect(t, 200).JSON(t, &s)
		if s != (Summary{OrderID: placed.ID, Lines: 2, Units: 3}) {
			t.Errorf("summary is %+v", s)
		}
	})

	t.Run("an order with no lines is a 400 naming body.lines", func(t *testing.T) {
		c.Post("/orders", map[string]any{"email": "ann@example.com", "lines": []any{}}).
			Expect(t, 400).Problem(t).WantField(t, "body.lines")
	})

	t.Run("a zero quantity in the third line is a 400 naming body.lines[2].qty", func(t *testing.T) {
		c.Post("/orders", map[string]any{
			"email": "ann@example.com",
			"lines": []map[string]any{{"sku": "a", "qty": 1}, {"sku": "b", "qty": 1}, {"sku": "c", "qty": 0}},
		}).Expect(t, 400).Problem(t).WantField(t, "body.lines[2].qty")
	})

	t.Run("the nightly report runs once at 02:00 in Jakarta", func(t *testing.T) {
		clock.Advance(2 * time.Minute)
		if err := w.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		if err := w.Drain(ctx); err != nil { // a second pass does not run it again
			t.Fatal(err)
		}
		var n int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM daily_reports WHERE day = '2026-12-02'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("%d reports for 2026-12-02, want 1", n)
		}
	})
}
