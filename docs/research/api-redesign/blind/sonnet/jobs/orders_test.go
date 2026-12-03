//go:build ignore

package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"bites.dev/bites"
	"bites.dev/bites/bitetest"
	"bites.dev/bites/config"
	"bites.dev/bites/pg/pgtest"
)

type fakeMail struct {
	mu   sync.Mutex
	sent []string // idempotency keys
	fail int      // fail this many calls first
}

func (m *fakeMail) Send(ctx context.Context, key, to, subject string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail > 0 {
		m.fail--
		return errors.New("smtp down")
	}
	m.sent = append(m.sent, key)
	return nil
}

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func start(t *testing.T, mail Mailer) (*bitetest.Client, *Stack, *bitetest.Clock) {
	db := pgtest.New(t, migrations, "migrations") // module sets are applied too
	st := newStack(db, mail)
	clk := bitetest.NewClock(t0)
	return bitetest.New(t, st.web(bites.WithClock(clk))), st, clk
}

var order = map[string]any{
	"customer": "ada", "email": "ada@example.com",
	"items": []map[string]any{{"sku": "a", "qty": 2}, {"sku": "b", "qty": 3}},
}

func TestPlacingAnOrderEnqueuesTheConfirmationThatTheWorkerSendsOnce(t *testing.T) {
	mail := &fakeMail{}
	c, st, _ := start(t, mail)
	res := c.Post("/orders", order).Expect(201)
	if res.Header("Location") != "/orders/1" {
		t.Fatalf("location = %q", res.Header("Location"))
	}
	st.queue.Drain(c.Context()) // runs every job that is due, in this goroutine
	st.queue.Drain(c.Context()) // nothing left: no second mail
	if len(mail.sent) != 1 {
		t.Fatalf("sent = %v", mail.sent)
	}
}

func TestAFailedMailIsRetriedAfterItsBackoff(t *testing.T) {
	mail := &fakeMail{fail: 1}
	c, st, clk := start(t, mail)
	c.Post("/orders", order).Expect(201)
	st.queue.Drain(c.Context())
	if len(mail.sent) != 0 {
		t.Fatal("sent despite the failure")
	}
	clk.Advance(5 * time.Second) // before the 10 s backoff
	st.queue.Drain(c.Context())
	if len(mail.sent) != 0 {
		t.Fatal("retried too early")
	}
	clk.Advance(10 * time.Second)
	st.queue.Drain(c.Context())
	if len(mail.sent) != 1 {
		t.Fatalf("sent = %v", mail.sent)
	}
}

func TestAnInvalidOrderEnqueuesNothingAndNamesTheItem(t *testing.T) {
	mail := &fakeMail{}
	c, st, _ := start(t, mail)
	bad := map[string]any{"customer": "ada", "email": "ada@example.com",
		"items": []map[string]any{{"sku": "a", "qty": 2}, {"sku": "b", "qty": 0}}}
	c.Post("/orders", bad).Problem(400).HasLocation("body.items[1].qty")
	st.queue.Drain(c.Context())
	if len(mail.sent) != 0 {
		t.Fatal("a job ran for an order that was refused")
	}
}

func TestTheSummaryIsCachedForThirtySeconds(t *testing.T) {
	c, st, clk := start(t, &fakeMail{})
	c.Post("/orders", order).Expect(201)
	first := bitetest.Body[Summary](c.Get("/orders/1").Expect(200))
	if first.Units != 5 {
		t.Fatalf("units = %d", first.Units)
	}
	if _, err := st.db.Exec(c.Context(), `UPDATE orders SET customer = 'changed'`); err != nil {
		t.Fatal(err)
	}
	if got := bitetest.Body[Summary](c.Get("/orders/1").Expect(200)); got.Customer != "ada" {
		t.Fatalf("not served from the cache: %+v", got)
	}
	clk.Advance(31 * time.Second)
	if got := bitetest.Body[Summary](c.Get("/orders/1").Expect(200)); got.Customer != "changed" {
		t.Fatalf("not refreshed: %+v", got)
	}
	c.Get("/orders/99").Problem(404)
}

func TestTheNightlyReportRunsOnceAt0200Jakarta(t *testing.T) {
	c, st, clk := start(t, &fakeMail{})
	ctx := c.Context()
	// t0 is 19:00 Jakarta; 02:00 Jakarta is 19:00 UTC, so the next tick is 7 hours away.
	st.queue.Drain(ctx)
	if n := st.orders.reports.Load(); n != 0 {
		t.Fatalf("ran %d times before 02:00", n)
	}
	clk.Advance(7 * time.Hour)
	st.queue.Drain(ctx)
	st.queue.Drain(ctx)
	if n := st.orders.reports.Load(); n != 1 {
		t.Fatalf("ran %d times at 02:00", n)
	}
}

func TestARoleThatIsNotWebOrWorkerIsRefusedAtStartup(t *testing.T) {
	var s Settings
	err := config.Load(&s, config.FromMap(map[string]string{"DATABASE_URL": "postgres://x", "ROLE": "admin"}))
	if err == nil {
		t.Fatal("role admin was accepted")
	}
}
