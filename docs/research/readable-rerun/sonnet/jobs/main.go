package main

import (
	"context"
	"embed"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgcache"
	"github.com/nevindra/bites/modules/pgjobs"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Item struct {
	SKU string `validate:"min=1,max=64"`
	Qty int    `validate:"min=1,max=99"`
}

type Order struct {
	ID        int64 `db:",default"`
	Email     string
	Items     []Item
	CreatedAt time.Time `db:",default"`
}

type Summary struct {
	ID        int64
	Lines     int
	Units     int
	CreatedAt time.Time
}

var orders = pg.NewTable[Order]("orders")
var orderByID = pg.NewQuery[Order](`SELECT id, email, items, created_at FROM orders WHERE id = $1`)
var countBetween = pg.NewQuery[int64](`SELECT count(*) FROM orders WHERE created_at >= $1 AND created_at < $2`)
var deleteOlderThan = pg.NewStatement(`DELETE FROM orders WHERE created_at < $1`)
var claimMail = pg.NewStatement(`INSERT INTO mail_sent (job_id) VALUES ($1) ON CONFLICT DO NOTHING`)

// Mailer sends the mails of the application.
type Mailer interface {
	// Send sends one mail. key identifies the job that asks for it: a sender that takes an
	// idempotency key is given it.
	Send(ctx context.Context, to, subject, key string) error
}

type stubMailer struct{}

func (stubMailer) Send(ctx context.Context, to, subject, key string) error {
	bites.Logger(ctx).Info("mail not sent, the sender is a stub", "to", to, "subject", subject)
	return nil
}

type CreateOrder struct {
	Body struct {
		Email string `validate:"email"`
		Items []Item `validate:"min=1,max=50"`
	}
}

type OrderID struct {
	ID int64 `path:"id"`
}

// Confirm is the arguments of the confirmation mail job.
type Confirm struct {
	OrderID int64
}

// Report is the arguments of the nightly report job.
type Report struct{}

type service struct {
	db     pg.DB
	clock  bites.Clock
	cache  *cache.Cache
	mailer Mailer
	store  cache.Store

	queue   *pgjobs.Queue
	confirm *pgjobs.Kind[Confirm]
	show    bites.Route[OrderID]
}

func newService(db pg.DB, clock bites.Clock, store cache.Store, mailer Mailer) *service {
	s := &service{db: db, clock: clock, store: store, mailer: mailer,
		cache: cache.New(cache.Options{Store: store})}
	s.queue = pgjobs.NewWith(db, pgjobs.Options{Clock: clock})
	s.confirm = s.queue.Kind("confirmation-mail", s.sendConfirmation, pgjobs.KindOptions{MaxAttempts: 5})
	s.queue.Kind("nightly-report", s.report).Cron("CRON_TZ=Asia/Jakarta 0 2 * * *", Report{})
	return s
}

func (s *service) sendConfirmation(ctx context.Context, job pgjobs.Job[Confirm]) error {
	order, err := orderByID.One(ctx, s.db, job.Args.OrderID)
	if err != nil {
		return pgjobs.Fail(err)
	}
	// The claim and the send are one transaction: a second delivery of this job finds the claim and
	// sends nothing; a failed send rolls the claim back so the retry sends.
	return pg.Tx(ctx, s.db, pg.TxOptions{}, func(tx pg.DB) error {
		n, err := claimMail.Exec(ctx, tx, job.ID)
		if err != nil || n == 0 {
			return err
		}
		return s.mailer.Send(ctx, order.Email, fmt.Sprintf("Your order %d is confirmed", order.ID), job.ID.String())
	})
}

func (s *service) report(ctx context.Context, job pgjobs.Job[Report]) error {
	n, err := countBetween.One(ctx, s.db, job.ScheduledAt.Add(-24*time.Hour), job.ScheduledAt)
	if err != nil {
		return err
	}
	bites.Logger(ctx).Info("orders in the 24 hours before the report", "orders", n, "until", job.ScheduledAt)
	return nil
}

func (s *service) sweep(ctx context.Context) error {
	_, err := deleteOlderThan.Exec(ctx, s.db, bites.Now(ctx).AddDate(0, 0, -90))
	return err
}

func (s *service) create(ctx context.Context, in CreateOrder) (bites.Created[Order], error) {
	var order Order
	err := pg.Tx(ctx, s.db, pg.TxOptions{}, func(tx pg.DB) error {
		var err error
		order, err = orders.Insert(ctx, tx, Order{Email: in.Body.Email, Items: in.Body.Items})
		if err != nil {
			return err
		}
		_, err = s.confirm.Enqueue(ctx, tx, Confirm{OrderID: order.ID})
		return err
	})
	if err != nil {
		return bites.Created[Order]{}, err
	}
	return bites.Created[Order]{Body: order, Location: s.show.URL(OrderID{ID: order.ID})}, nil
}

func (s *service) summary(ctx context.Context, in OrderID) (Summary, error) {
	return s.cache.Remember(ctx, fmt.Sprintf("order-summary:%d", in.ID), time.Minute, func(ctx context.Context) (Summary, error) {
		order, err := orderByID.One(ctx, s.db, in.ID)
		if err != nil {
			return Summary{}, err
		}
		sum := Summary{ID: order.ID, Lines: len(order.Items), CreatedAt: order.CreatedAt}
		for _, it := range order.Items {
			sum.Units += it.Qty
		}
		return sum, nil
	})
}

// webApp serves the order routes and enqueues the jobs; it runs no job.
func (s *service) webApp() *bites.App {
	app := bites.New(bites.Options{Clock: s.clock})
	api := app.Public()
	api.Post("/orders", s.create)
	s.show = api.Get("/orders/{id}", s.summary)
	return app
}

// workerApp serves no route: it runs the jobs and the sweep, and answers the health checks.
func (s *service) workerApp() *bites.App {
	app := bites.New(bites.Options{Clock: s.clock})
	return app
}

func main() {
	if len(os.Args) < 2 || (os.Args[1] != "web" && os.Args[1] != "worker") {
		fmt.Fprintln(os.Stderr, "usage: orders web | orders worker")
		os.Exit(2)
	}
	role := os.Args[1]
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Fatal("DATABASE_URL is not set")
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	db := pg.Open(bites.NewSecret(url), pg.Options{})
	cacheStore := pgcache.New(db)
	s := newService(db, nil, cacheStore, stubMailer{})
	appSet := migrate.FS("app", migrations, "migrations")

	var app *bites.App
	if role == "web" {
		app = s.webApp()
		app.Manage(db, appSet, s.queue, cacheStore)
	} else {
		app = s.workerApp()
		app.Manage(db, appSet, s.queue, s.queue.Worker(), sweepTask(s))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}

func sweepTask(s *service) bites.Task {
	return bites.Every("sweep-old-orders", time.Hour, s.sweep)
}
