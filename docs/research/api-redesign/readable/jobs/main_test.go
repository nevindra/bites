//go:build ignore

package main

import (
	"context"
	"sync"
	"testing"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pgjobs"
	"github.com/nevindra/bites/modules/pgjobs/pgjobstest"
)

type fakeSender struct {
	mu   sync.Mutex
	sent []string
}

func (f *fakeSender) Send(_ context.Context, _, to, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, to)
	return nil
}

// testDeps builds the web role over db, with a queue of its own and a test clock.
func testDeps(db pg.DB, mail EmailSender) (Deps, *pgjobs.Queue) {
	queue := pgjobs.New(db)
	return Deps{
		DB:    db,
		Jobs:  registerJobs(queue, db, mail),
		Cache: cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})}),
		Clock: bitetest.NewClock(),
	}, queue
}

// The web role registers over a real pool: pgjobs.New refuses a nil DB at the call (decided in
// wave 3: the program had passed nil to register without a database).
func TestTheWebRoleRegisters(t *testing.T) {
	d, _ := testDeps(pgtest.Open(t), &fakeSender{})
	bitetest.New(t, newApp(d))
}

func TestAnOrderIsStoredAndItsConfirmationIsSentOnce(t *testing.T) {
	db := pgtest.Open(t)
	mail := &fakeSender{}
	d, queue := testDeps(db, mail)
	pgtest.Migrate(t, db, migrations, queue.Migrations())
	c := bitetest.New(t, newApp(d))

	r := c.Post("/orders", map[string]any{
		"email": "ada@example.com",
		"items": []map[string]any{{"sku": "A-1", "qty": 2}, {"sku": "B-2", "qty": 3}},
	}).Expect(201)
	order := bitetest.JSON[Order](r)

	if got := pgjobstest.Enqueued(t, queue, d.Jobs.Confirm); len(got) != 1 || got[0].Args.OrderID != order.ID {
		t.Fatalf("enqueued %+v, want one confirmation for order %d", got, order.ID)
	}
	if n := pgjobstest.RunDue(t, queue); n != 1 || len(mail.sent) != 1 || mail.sent[0] != "ada@example.com" {
		t.Fatalf("RunDue ran %d, sent %v", n, mail.sent)
	}
	if s := bitetest.JSON[Summary](c.Get(r.Get("Location")).Expect(200)); s.Lines != 2 || s.Units != 5 {
		t.Fatalf("summary %+v", s)
	}
}

func TestMoreThan50LinesIsA400NamingBodyItems(t *testing.T) {
	d, _ := testDeps(pgtest.Open(t), &fakeSender{})
	c := bitetest.New(t, newApp(d))
	items := make([]map[string]any, 51)
	for i := range items {
		items[i] = map[string]any{"sku": "A", "qty": 1}
	}
	c.Post("/orders", map[string]any{"email": "a@example.com", "items": items}).ExpectInvalid("body.items")
}
