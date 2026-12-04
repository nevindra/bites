package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pgjobs"
)

type sentMail struct{ key, to, subject string }

// fakeMailer records every mail it is asked to send.
type fakeMailer struct {
	mu   sync.Mutex
	sent []sentMail
}

func (f *fakeMailer) Send(_ context.Context, key, to, subject string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentMail{key, to, subject})
	return nil
}

func (f *fakeMailer) mails() []sentMail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentMail(nil), f.sent...)
}

type order = map[string]any

func twoLines() order {
	return order{"email": "ada@example.com", "items": []order{{"sku": "A-1", "qty": 2}, {"sku": "B-2", "qty": 3}}}
}

func TestBothRolesRegisterOverARealConnection(t *testing.T) {
	for _, role := range []string{"web", "worker"} {
		t.Run(role, func(t *testing.T) {
			// No Cache given: the summaries are kept in Postgres, as in production.
			app, _, err := build(role, Config{DB: pgtest.Open(t)})
			if err != nil {
				t.Fatal(err)
			}
			c := bitetest.New(t, app)
			c.Get("/readyz").Expect(200)
			if role == "web" {
				c.Get("/orders/1").Expect(404)
			}
		})
	}
	if _, _, err := build("other", Config{}); err == nil {
		t.Fatal("an unknown role was accepted")
	}
}

func TestAnOrderIsStoredWithOneConfirmationJobThatSendsOneMail(t *testing.T) {
	clk := bitetest.NewClock()
	mailer := &fakeMailer{}
	app, queue, err := build("web", Config{
		DB: pgtest.Open(t), Mailer: mailer, Clock: clk, Cache: cache.NewMemory(cache.MemoryOptions{}),
	})
	if err != nil {
		t.Fatal(err)
	}
	c := bitetest.New(t, app)
	ctx := context.Background()

	resp := c.Post("/orders", twoLines()).Expect(201)
	for _, key := range []string{`"id":`, `"email":"ada@example.com"`, `"items":[{"sku":"A-1","qty":2},{"sku":"B-2","qty":3}]`, `"created_at":`} {
		if !strings.Contains(resp.Text(), key) {
			t.Fatalf("the order answer has no %s: %s", key, resp.Text())
		}
	}
	created := bitetest.JSON[Order](resp)
	if created.ID == 0 || created.Email != "ada@example.com" || len(created.Items) != 2 || created.CreatedAt.IsZero() {
		t.Fatalf("order = %+v", created)
	}

	waiting, err := queue.List(ctx, pgjobs.ListOptions{State: pgjobs.StateAvailable})
	if err != nil {
		t.Fatal(err)
	}
	if len(waiting) != 1 || waiting[0].Kind != "send-confirmation" {
		t.Fatalf("waiting jobs = %+v", waiting)
	}
	var args Confirm
	if err := json.Unmarshal(waiting[0].Args, &args); err != nil || args.OrderID != created.ID {
		t.Fatalf("job args = %s (%v)", waiting[0].Args, err)
	}

	if n, err := queue.Work(ctx); err != nil || n != 1 {
		t.Fatalf("Work = %d, %v", n, err)
	}
	if got := mailer.mails(); len(got) != 1 || got[0].to != "ada@example.com" || got[0].key != waiting[0].ID.String() {
		t.Fatalf("mails = %+v", got)
	}

	// A second delivery of the same job sends no second mail.
	if err := queue.Retry(ctx, waiting[0].ID); err != nil {
		t.Fatal(err)
	}
	if n, err := queue.Work(ctx); err != nil || n != 1 {
		t.Fatalf("Work again = %d, %v", n, err)
	}
	if got := mailer.mails(); len(got) != 1 {
		t.Fatalf("a second delivery sent a second mail: %+v", got)
	}

	raw := c.Get(resp.Get("Location")).Expect(200)
	for _, key := range []string{`"id":`, `"lines":2`, `"units":5`, `"created_at":`} {
		if !strings.Contains(raw.Text(), key) {
			t.Fatalf("the summary has no %s: %s", key, raw.Text())
		}
	}
	sum := bitetest.JSON[Summary](raw)
	if sum.ID != created.ID || sum.Lines != 2 || sum.Units != 5 {
		t.Fatalf("summary = %+v", sum)
	}
	c.Get("/orders/999999").Expect(404)
}

func TestAnOrderWith51LinesIsA400NamingItems(t *testing.T) {
	app, _, err := build("web", Config{DB: pgtest.Open(t), Cache: cache.NewMemory(cache.MemoryOptions{})})
	if err != nil {
		t.Fatal(err)
	}
	c := bitetest.New(t, app)
	lines := make([]order, 51)
	for i := range lines {
		lines[i] = order{"sku": "A-1", "qty": 1}
	}
	c.Post("/orders", order{"email": "ada@example.com", "items": lines}).ExpectInvalid("body.items")
	c.Post("/orders", order{"email": "ada@example.com", "items": []order{}}).ExpectInvalid("body.items")
	c.Post("/orders", order{"email": "nope", "items": lines[:1]}).ExpectInvalid("body.email")
	c.Post("/orders", order{"email": "ada@example.com", "items": []order{{"sku": "A-1", "qty": 100}}}).ExpectInvalid("body.items[0].qty")
}

func TestTheWorkerSweepsOrdersOlderThan90DaysOnTheAppClock(t *testing.T) {
	clk := bitetest.NewClock() // 2026-01-01
	db := pgtest.Open(t)
	app, _, err := build("worker", Config{DB: db, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	c := bitetest.New(t, app)
	ctx := context.Background()
	for _, when := range []string{"2025-09-01", "2025-12-31"} {
		if _, err := db.Exec(ctx, `INSERT INTO orders (email, items, created_at) VALUES ('a@example.com', '[]', $1)`, when+"T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int64 {
		var n int64
		if err := db.QueryRow(ctx, `SELECT count(*) FROM orders`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i := 0; i < 100 && count() != 1; i++ {
		clk.Advance(time.Hour)
		time.Sleep(10 * time.Millisecond)
	}
	if n := count(); n != 1 {
		t.Fatalf("orders left = %d, want 1", n)
	}
	c.Get("/livez").Expect(200)
}
