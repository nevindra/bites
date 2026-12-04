// Command orders takes orders over HTTP (orders web) and does their background work (orders worker).
package main

import (
	"context"
	"embed"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // the nightly report's zone must load on a machine with no zoneinfo files

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgcache"
	"github.com/nevindra/bites/modules/pgjobs"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = migrate.FS("app", migrationFiles, "migrations")

// LineItem is one line of an order, as the client sends it and as it is stored.
type LineItem struct {
	SKU string `json:"sku" validate:"min=1,max=64"`
	Qty int    `json:"qty" validate:"min=1,max=99"`
}

// Order is a row of orders and its answer.
type Order struct {
	ID        int64 `db:",default"`
	Email     string
	Items     []LineItem
	CreatedAt time.Time `db:",default"`
}

var (
	orders      = pg.NewTable[Order]("orders")
	orderByID   = pg.NewQuery[Order](`SELECT id, email, items, created_at FROM orders WHERE id = $1`)
	ordersSince = pg.NewQuery[int64](`SELECT count(*) FROM orders WHERE created_at >= $1 AND created_at < $2`)
	deleteOlder = pg.NewStatement(`DELETE FROM orders WHERE created_at < $1`)
	claimMail   = pg.NewStatement(`INSERT INTO sent_mails (job_id) VALUES ($1) ON CONFLICT DO NOTHING`)
)

// Mailer sends a mail. The key is the identity of the job that asks, so a sender that can
// deduplicate on it does.
type Mailer interface {
	Send(ctx context.Context, key, to, subject string) error
}

// StubMailer only logs that it did not send.
type StubMailer struct{}

// Send logs and sends nothing.
func (StubMailer) Send(ctx context.Context, key, to, subject string) error {
	bites.Logger(ctx).Info("mail not sent, the sender is a stub", "to", to, "subject", subject)
	return nil
}

// Confirm is the arguments of a confirmation job.
type Confirm struct {
	OrderID int64 `json:"order_id"`
}

// Report is the arguments of the nightly report.
type Report struct{}

// CreateOrder is the input of POST /orders.
type CreateOrder struct {
	Body struct {
		Email string     `validate:"email"`
		Items []LineItem `validate:"min=1,max=50"`
	}
}

// OrderID is the input of GET /orders/{id}.
type OrderID struct {
	ID int64 `path:"id"`
}

// Summary is the answer of GET /orders/{id}.
type Summary struct {
	ID        int64
	Lines     int
	Units     int
	CreatedAt time.Time
}

// Config is what the program is set by.
type Config struct {
	DB     *pg.Pool
	Mailer Mailer
	// Clock is the app's clock; nil is the real one.
	Clock bites.Clock
	// Cache is where summaries are kept; nil is Postgres.
	Cache cache.Store
}

// Service holds what the handlers and the jobs share.
type Service struct {
	cfg     Config
	queue   *pgjobs.Queue
	confirm *pgjobs.Kind[Confirm]
	cache   *cache.Cache
	show    bites.Route[OrderID]
}

func (s *Service) create(ctx context.Context, in CreateOrder) (bites.Created[Order], error) {
	var o Order
	err := pg.Tx(ctx, s.cfg.DB, pg.TxOptions{}, func(tx pg.DB) error {
		var err error
		o, err = orders.Insert(ctx, tx, Order{Email: in.Body.Email, Items: in.Body.Items})
		if err != nil {
			return err
		}
		_, err = s.confirm.Enqueue(ctx, tx, Confirm{OrderID: o.ID})
		return err
	})
	if err != nil {
		return bites.Created[Order]{}, err
	}
	return bites.Created[Order]{Body: o, Location: s.show.URL(OrderID{ID: o.ID})}, nil
}

func (s *Service) get(ctx context.Context, in OrderID) (Summary, error) {
	return s.cache.Remember(ctx, fmt.Sprintf("order-summary:%d", in.ID), time.Minute, func(ctx context.Context) (Summary, error) {
		o, err := orderByID.One(ctx, s.cfg.DB, in.ID)
		if err != nil {
			return Summary{}, err
		}
		sum := Summary{ID: o.ID, Lines: len(o.Items), CreatedAt: o.CreatedAt}
		for _, it := range o.Items {
			sum.Units += it.Qty
		}
		return sum, nil
	})
}

// sendConfirmation is the handler of a confirmation job. Delivery is at least once, so the mail is
// claimed under the job's own id in the same transaction as the send: a second delivery of the
// same job finds the claim and sends nothing.
func (s *Service) sendConfirmation(ctx context.Context, job pgjobs.Job[Confirm]) error {
	return pg.Tx(ctx, s.cfg.DB, pg.TxOptions{}, func(tx pg.DB) error {
		n, err := claimMail.Exec(ctx, tx, job.ID)
		if err != nil || n == 0 {
			return err
		}
		o, err := orderByID.One(ctx, tx, job.Args.OrderID)
		if err != nil {
			return pgjobs.Fail(err)
		}
		return s.cfg.Mailer.Send(ctx, job.ID.String(), o.Email, fmt.Sprintf("Your order %d is confirmed", o.ID))
	})
}

// report counts the orders of the 24 hours before the job's scheduled time.
func (s *Service) report(ctx context.Context, job pgjobs.Job[Report]) error {
	n, err := ordersSince.One(ctx, s.cfg.DB, job.ScheduledAt.Add(-24*time.Hour), job.ScheduledAt)
	if err != nil {
		return err
	}
	bites.Logger(ctx).Info("nightly report", "orders", n, "until", job.ScheduledAt, "since", job.ScheduledAt.Add(-24*time.Hour))
	return nil
}

// sweep deletes the orders more than 90 days old on the app's clock.
func (s *Service) sweep(ctx context.Context) error {
	n, err := deleteOlder.Exec(ctx, s.cfg.DB, bites.Now(ctx).Add(-90*24*time.Hour))
	if n > 0 {
		bites.Logger(ctx).Info("old orders deleted", "orders", n)
	}
	return err
}

// build makes the app of one role and the queue it runs jobs on.
func build(role string, cfg Config) (*bites.App, *pgjobs.Queue, error) {
	if role != "web" && role != "worker" {
		return nil, nil, fmt.Errorf("unknown role %q: the roles are web and worker", role)
	}
	if cfg.Mailer == nil {
		cfg.Mailer = StubMailer{}
	}
	app := bites.New(bites.Options{Clock: cfg.Clock})
	s := &Service{cfg: cfg, queue: pgjobs.NewWith(cfg.DB, pgjobs.Options{Clock: cfg.Clock})}
	s.confirm = s.queue.Kind("send-confirmation", s.sendConfirmation, pgjobs.KindOptions{MaxAttempts: 5})
	nightly := s.queue.Kind("nightly-report", s.report)

	app.Manage(cfg.DB, migrations, s.queue)
	if role == "web" {
		store := cfg.Cache
		if store == nil {
			pgStore := pgcache.New(cfg.DB)
			app.Manage(pgStore)
			store = pgStore
		}
		s.cache = cache.New(cache.Options{Store: store})
		r := app.Public()
		r.Post("/orders", s.create)
		s.show = r.Get("/orders/{id}", s.get)
		return app, s.queue, nil
	}
	nightly.Cron("CRON_TZ=Asia/Jakarta 0 2 * * *", Report{})
	app.Manage(s.queue.Worker(), bites.Every("sweep-orders", time.Hour, s.sweep))
	return app, s.queue, nil
}

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "web" && os.Args[1] != "worker") {
		fmt.Fprintln(os.Stderr, "usage: orders web | orders worker (the two roles are web and worker)")
		os.Exit(2)
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	db := pg.Open(bites.NewSecret(os.Getenv("DATABASE_URL")), pg.Options{})
	app, _, err := build(os.Args[1], Config{DB: db})
	if err != nil {
		log.Fatal(err)
	}
	slog.Info("starting", "role", os.Args[1])
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}
