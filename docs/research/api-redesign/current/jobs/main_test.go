package main

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgjobs"
	"github.com/nevindra/bites/modules/pgjobs/pgjobstest"
	"github.com/nevindra/bites/modules/pgmigrate"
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

// testStack builds the Deps of the web role over the pool of url, with a queue of its own on clk.
func testStack(t *testing.T, url string, mail EmailSender, clk *bitetest.Clock) (Deps, *pgxpool.Pool, *pgjobs.Client) {
	t.Helper()
	pool, err := pg.Open(context.Background(), url, pg.Options{}) // does not connect
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	queue := pgjobs.New(pgjobs.Options{Pool: pool, Table: "t_orders_jobs", Clock: clk})
	d := Deps{
		DB:    pool,
		Jobs:  registerJobs(queue, pool, mail),
		Cache: cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})}),
		Clock: clk,
	}
	return d, pool, queue
}

func TestTheWebRoleRegisters(t *testing.T) {
	d, _, _ := testStack(t, "postgres://localhost/registration-only", &fakeSender{}, bitetest.NewClock())
	newApp(d)
}

func TestAnOrderIsStoredAndItsConfirmationIsSentOnce(t *testing.T) {
	url := os.Getenv("BITES_PG_URL")
	if url == "" {
		t.Skip("BITES_PG_URL names no Postgres; set it to run this test")
	}
	ctx := context.Background()
	mail := &fakeSender{}
	d, pool, queue := testStack(t, url, mail, bitetest.NewClock())
	if err := pgmigrate.Run(ctx, pool, migrations(), queue.Migrations()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE t_orders_jobs, t_orders_jobs_periodic`); err != nil {
		t.Fatal(err)
	}
	srv := bitetest.Start(t, newApp(d))

	resp := srv.Do(bitetest.Request{Method: "POST", Target: "/orders", JSON: map[string]any{
		"email": "ada@example.com",
		"items": []map[string]any{{"sku": "A-1", "qty": 2}, {"sku": "B-2", "qty": 3}},
	}})
	if resp.Status != 201 {
		t.Fatalf("%d %s", resp.Status, resp.Text())
	}
	order := bitetest.JSON[Order](t, resp)

	if got := pgjobstest.Enqueued(t, queue, d.Jobs.Confirm); len(got) != 1 || got[0].Args.OrderID != order.ID {
		t.Fatalf("enqueued %+v, want one confirmation for order %d", got, order.ID)
	}
	if n := pgjobstest.RunDue(t, queue); n != 1 || len(mail.sent) != 1 || mail.sent[0] != "ada@example.com" {
		t.Fatalf("RunDue ran %d, sent %v", n, mail.sent)
	}

	got := srv.Do(bitetest.Request{Method: "GET", Target: resp.Get("Location")})
	if s := bitetest.JSON[Summary](t, got); got.Status != 200 || s.Lines != 2 || s.Units != 5 {
		t.Fatalf("%d %s", got.Status, got.Text())
	}
}

func TestMoreThan50LinesIsA400NamingBodyItems(t *testing.T) {
	d, _, _ := testStack(t, "postgres://localhost/registration-only", &fakeSender{}, bitetest.NewClock())
	srv := bitetest.Start(t, newApp(d))
	items := make([]map[string]any, 51)
	for i := range items {
		items[i] = map[string]any{"sku": "A", "qty": 1}
	}
	resp := srv.Do(bitetest.Request{Method: "POST", Target: "/orders", JSON: map[string]any{"email": "a@example.com", "items": items}})
	problem := bitetest.JSON[struct{ Errors []struct{ Location string } }](t, resp)
	if resp.Status != 400 || len(problem.Errors) != 1 || problem.Errors[0].Location != "body.items" {
		t.Fatalf("%d %s", resp.Status, resp.Text())
	}
}
