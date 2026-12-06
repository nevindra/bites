package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pgjobs"
)

type sent struct{ To, Subject, Key string }

type fakeMailer struct {
	mu   sync.Mutex
	sent []sent
}

func (m *fakeMailer) Send(ctx context.Context, to, subject, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, sent{to, subject, key})
	return nil
}

func (m *fakeMailer) mails() []sent {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sent(nil), m.sent...)
}

type fixture struct {
	svc    *service
	db     *pg.Pool
	clock  *bitetest.Clock
	mailer *fakeMailer
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	db := pgtest.Open(t)
	clock := bitetest.NewClock()
	mailer := &fakeMailer{}
	svc := newService(db, clock, cache.NewMemory(cache.MemoryOptions{}), mailer)
	pgtest.Migrate(t, db, migrate.FS("app", migrations, "migrations"), svc.queue.Migrations())
	return fixture{svc, db, clock, mailer}
}

func TestTheWebRoleRegistersOverARealDatabase(t *testing.T) {
	f := newFixture(t)
	if err := f.svc.webApp().Check(); err != nil {
		t.Fatal(err)
	}
	pgtest.Check(t, f.db)
}

func TestAnOrderStoresOneConfirmationJobAndTheJobSendsOneMail(t *testing.T) {
	f := newFixture(t)
	c := bitetest.New(t, f.svc.webApp())

	r := c.Post("/orders", map[string]any{
		"email": "ada@example.com",
		"items": []map[string]any{{"sku": "A-1", "qty": 2}, {"sku": "B-2", "qty": 3}},
	}).Expect(201)
	order := bitetest.JSON[Order](r)
	if order.Email != "ada@example.com" || len(order.Items) != 2 || order.CreatedAt.IsZero() {
		t.Fatalf("order = %+v", order)
	}

	ctx := t.Context()
	waiting, err := f.svc.queue.List(ctx, pgjobs.ListOptions{State: pgjobs.StateAvailable, Kind: "confirmation-mail"})
	if err != nil || len(waiting) != 1 {
		t.Fatalf("waiting jobs = %d, err %v", len(waiting), err)
	}
	var args Confirm
	if err := json.Unmarshal(waiting[0].Args, &args); err != nil || args.OrderID != order.ID {
		t.Fatalf("job args = %s, err %v", waiting[0].Args, err)
	}

	if _, err := f.svc.queue.Work(ctx); err != nil {
		t.Fatal(err)
	}
	mails := f.mailer.mails()
	if len(mails) != 1 || mails[0].To != "ada@example.com" {
		t.Fatalf("mails = %+v", mails)
	}

	// a second delivery of the same job sends nothing
	if err := f.svc.queue.Retry(ctx, waiting[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.queue.Work(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(f.mailer.mails()); got != 1 {
		t.Fatalf("mails after a second delivery = %d", got)
	}

	sum := bitetest.JSON[Summary](c.Get(r.Get("location")).Expect(200))
	if sum.Lines != 2 || sum.Units != 5 {
		t.Fatalf("summary = %+v", sum)
	}
	c.Get("/orders/999999").Expect(404)
}

func TestAnOrderOf51LinesIsA400NamingItems(t *testing.T) {
	f := newFixture(t)
	c := bitetest.New(t, f.svc.webApp())
	items := make([]map[string]any, 51)
	for i := range items {
		items[i] = map[string]any{"sku": "A-1", "qty": 1}
	}
	c.Post("/orders", map[string]any{"email": "ada@example.com", "items": items}).Expect(400).ExpectInvalid("body.items")
	c.Post("/orders", map[string]any{"email": "ada@example.com", "items": []map[string]any{{"sku": "A-1", "qty": 100}}}).Expect(400)
}

func TestTheHourlySweepDeletesOrdersOlderThan90Days(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	now := f.clock.Now()
	old, err := orders.Insert(ctx, f.db, Order{Email: "old@example.com", Items: []Item{{SKU: "A", Qty: 1}}, CreatedAt: now.AddDate(0, 0, -100)})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := orders.Insert(ctx, f.db, Order{Email: "new@example.com", Items: []Item{{SKU: "A", Qty: 1}}, CreatedAt: now.AddDate(0, 0, -10)})
	if err != nil {
		t.Fatal(err)
	}
	app := f.svc.workerApp()
	app.Manage(sweepTask(f.svc))
	bitetest.New(t, app)
	f.clock.Advance(time.Hour)
	f.clock.Settle()

	if _, err := orderByID.One(ctx, f.db, old.ID); err == nil {
		t.Fatal("the order older than 90 days is still there")
	}
	if _, err := orderByID.One(ctx, f.db, fresh.ID); err != nil {
		t.Fatalf("the recent order is gone: %v", err)
	}
}
