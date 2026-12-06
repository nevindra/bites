// Command orders serves orders (the web role) and runs their background work
// (the worker role): orders web | orders worker.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata" // the Asia/Jakarta zone on a machine with no zoneinfo

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgcache"
	"github.com/nevindra/bites/modules/pgjobs"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Item is one line of an order.
type Item struct {
	SKU string `validate:"min=1,max=64" example:"A-1"`
	Qty int    `validate:"min=1,max=99" example:"2"`
}

// Order is an order as stored and as answered.
type Order struct {
	ID        int64 `db:",default"`
	Email     string
	Items     []Item
	CreatedAt time.Time `db:",default"`
}

// Summary is what GET /orders/{id} answers.
type Summary struct {
	ID        int64
	Lines     int
	Units     int
	CreatedAt time.Time
}

// Confirmation is the arguments of the job that mails an order's confirmation.
type Confirmation struct {
	OrderID int64
}

// Report is the arguments of the nightly report job.
type Report struct{}

var (
	orders        = pg.NewTable[Order]("orders")
	findOrder     = pg.NewQuery[Order](`SELECT id, email, items, created_at FROM orders WHERE id = $1`)
	countOrders   = pg.NewQuery[int64](`SELECT count(*) FROM orders WHERE created_at >= $1 AND created_at < $2`)
	deleteOld     = pg.NewStatement(`DELETE FROM orders WHERE created_at < $1`)
	claimMail     = pg.NewQuery[string](`INSERT INTO sent_mails (job_id) VALUES ($1) ON CONFLICT DO NOTHING RETURNING job_id`)
	retention     = 90 * 24 * time.Hour
	nightlyReport = "CRON_TZ=Asia/Jakarta 0 2 * * *"
)

// Mail is one mail to send.
type Mail struct {
	To      string
	Subject string
	Body    string
	// Key is the idempotency key of the send: the job's id.
	Key string
}

// Mailer sends mail. Tests replace it with a fake.
type Mailer interface {
	Send(ctx context.Context, m Mail) error
}

// StubMailer sends nothing and logs that it did not.
type StubMailer struct{}

// Send logs the mail it does not send.
func (StubMailer) Send(ctx context.Context, m Mail) error {
	bites.Logger(ctx).Info("mail not sent, the sender is a stub", "to", m.To, "subject", m.Subject)
	return nil
}

// Config is what the program is built from.
type Config struct {
	// Role is "web" or "worker".
	Role string
	// Pool is the database.
	Pool *pg.Pool
	// Clock is the app's clock; nil is the real one.
	Clock bites.Clock
	// Cache is where order summaries are cached; nil is Postgres (pgcache over Pool).
	Cache cache.Store
	// Mailer sends the confirmations; nil is StubMailer.
	Mailer Mailer
}

// Program is the app of one role, with its queue and the kind tests read.
type Program struct {
	App     *bites.App
	Jobs    *pgjobs.Queue
	Confirm *pgjobs.Kind[Confirmation]
}

type handlers struct {
	db      pg.DB
	cache   *cache.Cache
	confirm *pgjobs.Kind[Confirmation]
	show    bites.Route[GetOrder]
}

// CreateOrder is the Input of POST /orders.
type CreateOrder struct {
	Body struct {
		Email string `validate:"email" example:"ada@example.com"`
		Items []Item `validate:"min=1,max=50"`
	}
}

// GetOrder is the Input of GET /orders/{id}.
type GetOrder struct {
	ID int64 `path:"id"`
}

func (h *handlers) create(ctx context.Context, in CreateOrder) (bites.Created[Order], error) {
	var o Order
	err := pg.Tx(ctx, h.db, pg.TxOptions{}, func(tx pg.DB) error {
		var err error
		o, err = orders.Insert(ctx, tx, Order{Email: in.Body.Email, Items: in.Body.Items})
		if err != nil {
			return err
		}
		_, err = h.confirm.Enqueue(ctx, tx, Confirmation{OrderID: o.ID})
		return err
	})
	if err != nil {
		return bites.Created[Order]{}, err
	}
	return bites.Created[Order]{Body: o, Location: h.show.URL(GetOrder{ID: o.ID})}, nil
}

func (h *handlers) summary(ctx context.Context, in GetOrder) (Summary, error) {
	return h.cache.Remember(ctx, "order-summary:"+strconv.FormatInt(in.ID, 10), time.Minute, func(ctx context.Context) (Summary, error) {
		o, err := findOrder.One(ctx, h.db, in.ID)
		if errors.Is(err, pg.ErrNotFound) {
			return Summary{}, bites.NotFound("no order %d", in.ID)
		}
		if err != nil {
			return Summary{}, err
		}
		s := Summary{ID: o.ID, Lines: len(o.Items), CreatedAt: o.CreatedAt}
		for _, it := range o.Items {
			s.Units += it.Qty
		}
		return s, nil
	})
}

// sendConfirmation mails the confirmation of one order, once per job: the
// claim row keyed by the job's id and the job's completion commit together.
func sendConfirmation(db pg.DB, mailer Mailer) func(ctx context.Context, job pgjobs.Job[Confirmation]) error {
	return func(ctx context.Context, job pgjobs.Job[Confirmation]) error {
		tx, err := db.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		claimed, err := claimMail.All(ctx, tx, job.ID.String())
		if err != nil {
			return err
		}
		if len(claimed) == 0 {
			return nil // an earlier delivery of this job sent the mail
		}
		o, err := findOrder.One(ctx, tx, job.Args.OrderID)
		if errors.Is(err, pg.ErrNotFound) {
			return pgjobs.Fail(err)
		}
		if err != nil {
			return err
		}
		if err := mailer.Send(ctx, Mail{
			To:      o.Email,
			Subject: fmt.Sprintf("Your order %d", o.ID),
			Body:    fmt.Sprintf("We received your order %d of %d lines.", o.ID, len(o.Items)),
			Key:     job.ID.String(),
		}); err != nil {
			return err
		}
		if err := job.Complete(ctx, tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
}

func nightly(db pg.DB) func(ctx context.Context, job pgjobs.Job[Report]) error {
	return func(ctx context.Context, job pgjobs.Job[Report]) error {
		end := job.ScheduledAt
		n, err := countOrders.One(ctx, db, end.Add(-24*time.Hour), end)
		if err != nil {
			return err
		}
		bites.Logger(ctx).Info("nightly report", "orders_last_24h", n, "until", end)
		return nil
	}
}

// New builds the program of one role.
func New(cfg Config) (*Program, error) {
	if cfg.Role != "web" && cfg.Role != "worker" {
		return nil, fmt.Errorf("unknown role %q: the roles are web and worker", cfg.Role)
	}
	if cfg.Mailer == nil {
		cfg.Mailer = StubMailer{}
	}
	app := bites.New(bites.Options{Clock: cfg.Clock})
	jobs := pgjobs.NewWith(cfg.Pool, pgjobs.Options{Clock: cfg.Clock})
	confirm := jobs.Kind("order-confirmation", sendConfirmation(cfg.Pool, cfg.Mailer), pgjobs.KindOptions{MaxAttempts: 5})
	report := jobs.Kind("nightly-report", nightly(cfg.Pool), pgjobs.KindOptions{MaxAttempts: 3})

	app.Manage(cfg.Pool, migrate.FS("orders", migrations, "migrations"), jobs)

	switch cfg.Role {
	case "web":
		store := cfg.Cache
		if store == nil {
			pgstore := pgcache.New(cfg.Pool)
			app.Manage(pgstore)
			store = pgstore
		}
		h := &handlers{db: cfg.Pool, cache: cache.New(cache.Options{Store: store}), confirm: confirm}
		api := app.Public()
		h.show = api.Get("/orders/{id}", h.summary)
		api.Post("/orders", h.create)
	case "worker":
		report.Cron(nightlyReport, Report{})
		app.Manage(jobs.Worker(), bites.Every("sweep-old-orders", time.Hour, func(ctx context.Context) error {
			n, err := deleteOld.Exec(ctx, cfg.Pool, bites.Now(ctx).Add(-retention))
			if err != nil {
				return err
			}
			bites.Logger(ctx).Info("old orders deleted", "count", n)
			return nil
		}))
	}
	return &Program{App: app, Jobs: jobs, Confirm: confirm}, nil
}

func main() {
	role := ""
	if len(os.Args) > 1 {
		role = os.Args[1]
	}
	if role != "web" && role != "worker" {
		fmt.Fprintln(os.Stderr, "usage: orders web | orders worker")
		os.Exit(2)
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	p, err := New(Config{Role: role, Pool: pg.Open(bites.NewSecret(os.Getenv("DATABASE_URL")), pg.Options{})})
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := p.App.ListenAndServe(ctx, addr); err != nil {
		slog.Error("orders stopped", "err", err)
		os.Exit(1)
	}
}
