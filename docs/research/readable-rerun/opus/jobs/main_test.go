package main

import (
	"context"
	"sync"
	"testing"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pgjobs/pgjobstest"
)

type fakeMailer struct {
	mu   sync.Mutex
	sent []Mail
}

func (f *fakeMailer) Send(_ context.Context, m Mail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeMailer) mails() []Mail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Mail(nil), f.sent...)
}

// newWeb starts the web role on a fresh Postgres schema, a test clock and an
// in-memory cache.
func newWeb(t *testing.T) (*Program, *bitetest.Client, *fakeMailer) {
	t.Helper()
	pool := pgtest.Open(t) // skipped, saying so, without BITES_PG_URL
	mailer := &fakeMailer{}
	p, err := New(Config{
		Role:   "web",
		Pool:   pool,
		Clock:  bitetest.NewClock(),
		Cache:  cache.NewMemory(cache.MemoryOptions{}),
		Mailer: mailer,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p, bitetest.New(t, p.App), mailer
}

func TestTheWebRoleRegistersOverARealDatabase(t *testing.T) {
	_, c, _ := newWeb(t)
	c.Get("/readyz").Expect(200)
}

func TestAnOrderIsStoredWithOneConfirmationJobThatSendsOneMail(t *testing.T) {
	p, c, mailer := newWeb(t)

	res := c.Post("/orders", map[string]any{
		"email": "ada@example.com",
		"items": []map[string]any{{"sku": "A-1", "qty": 2}, {"sku": "B-2", "qty": 3}},
	}).Expect(201)
	order := bitetest.JSON[Order](res)
	if order.ID == 0 || order.Email != "ada@example.com" || len(order.Items) != 2 || order.CreatedAt.IsZero() {
		t.Fatalf("created order = %+v", order)
	}

	waiting := pgjobstest.Enqueued(t, p.Jobs, p.Confirm)
	if len(waiting) != 1 || waiting[0].Args.OrderID != order.ID {
		t.Fatalf("confirmation jobs = %+v, want one for order %d", waiting, order.ID)
	}

	pgjobstest.RunDue(t, p.Jobs)
	sent := mailer.mails()
	if len(sent) != 1 || sent[0].To != "ada@example.com" {
		t.Fatalf("mails sent = %+v, want one to ada@example.com", sent)
	}

	sum := bitetest.JSON[Summary](c.Get(res.Get("Location")).Expect(200))
	if sum.ID != order.ID || sum.Lines != 2 || sum.Units != 5 {
		t.Fatalf("summary = %+v, want 2 lines and 5 units", sum)
	}
}

func TestAnOrderOf51LinesIsA400NamingItems(t *testing.T) {
	_, c, _ := newWeb(t)
	items := make([]map[string]any, 51)
	for i := range items {
		items[i] = map[string]any{"sku": "A-1", "qty": 1}
	}
	c.Post("/orders", map[string]any{"email": "ada@example.com", "items": items}).ExpectInvalid("body.items")
}
