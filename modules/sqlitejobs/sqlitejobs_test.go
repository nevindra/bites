package sqlitejobs_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
	"github.com/nevindra/bites/modules/sqlitejobs"
)

var ctx = context.Background()

// logBuf is a log destination safe for the goroutines of the tests.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// world is one test's database: a file in t.TempDir() with the Queue's tables, and the log the
// Queues of the test write to. Each pool opened on its path is a process of its own on the file.
type world struct {
	t    testing.TB
	path string
	pool *sqlite.Pool
	logs *logBuf
}

func newWorld(t testing.TB) *world {
	t.Helper()
	w := &world{t: t, path: filepath.Join(t.TempDir(), "jobs.db"), logs: &logBuf{}}
	w.pool = w.open()
	sqlitetest.Migrate(t, w.pool, sqlitejobs.New(w.pool).Migrations())
	return w
}

// open is another pool on the world's file, as another process would open it, closed at the end.
func (w *world) open() *sqlite.Pool {
	w.t.Helper()
	p := sqlite.Open(w.path, sqlite.Options{BusyTimeout: time.Second})
	w.t.Cleanup(func() { p.Close() })
	return p
}

// client is a Queue on the world's pool that logs to the world's log.
func (w *world) client(o sqlitejobs.Options) *sqlitejobs.Queue {
	return w.clientOn(w.pool, o)
}

func (w *world) clientOn(db sqlite.DB, o sqlitejobs.Options) *sqlitejobs.Queue {
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return sqlitejobs.NewWith(db, o)
}

// count is how many jobs the table holds.
func (w *world) count() int {
	w.t.Helper()
	var n int
	if err := w.pool.QueryRowContext(ctx, `SELECT count(*) FROM bites_jobs`).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// serve starts an app whose only Component is c's Worker (the tables are made by newWorld), and
// returns its client; the test's end stops it, and so does Close.
func serve(t testing.TB, c *sqlitejobs.Queue, opts ...func(*bites.Options)) *bitetest.Client {
	t.Helper()
	var o bites.Options
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)
	app.Manage(c.Worker())
	return bitetest.New(t, app)
}

func waitFor(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func get(t testing.TB, c *sqlitejobs.Queue, id uuid.UUID) sqlitejobs.Record {
	t.Helper()
	r, err := c.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func work(t testing.TB, c *sqlitejobs.Queue) int {
	t.Helper()
	n, err := c.Work(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func enqueue[T any](t testing.TB, k *sqlitejobs.Kind[T], db sqlite.DB, args T, o ...sqlitejobs.EnqueueOptions) sqlitejobs.Enqueued {
	t.Helper()
	e, err := k.Enqueue(ctx, db, args, o...)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type mail struct {
	To string `json:"to"`
}

func mustPanic(t *testing.T, name, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r, _ := recover().(string)
		if !strings.Contains(r, want) || !strings.Contains(r, "_test.go:") || !strings.Contains(r, "\n\tregistered at ") {
			t.Errorf("%s: panic %q, want %q and the line", name, r, want)
		}
	}()
	f()
}

func TestNewRefusesAnOptionThatCannotWorkNamingTheLine(t *testing.T) {
	pool := sqlitetest.Open(t)
	var nilPool *sqlite.Pool
	mustPanic(t, "no db", "sqlitejobs.New: db is nil: give the application's pool", func() { sqlitejobs.New(nil) })
	mustPanic(t, "nil pool", "sqlitejobs.New: db is nil", func() { sqlitejobs.New(nilPool) })
	for name, tc := range map[string]struct {
		o    sqlitejobs.Options
		want string
	}{
		"queue name":   {sqlitejobs.Options{Queues: map[string]int{"a b": 1}}, `queue "a b" is not a plain name`},
		"no workers":   {sqlitejobs.Options{Queues: map[string]int{"mail": 0}}, `queue "mail" runs 0 jobs at once: give at least 1`},
		"negative":     {sqlitejobs.Options{KeepFailed: -time.Second}, "KeepFailed is -1s, which is not a time"},
		"stop wait":    {sqlitejobs.Options{StopWait: -time.Second}, "StopWait is -1s, which is not a time"},
		"poll":         {sqlitejobs.Options{PollEvery: time.Millisecond}, "PollEvery is 1ms: give at least 10ms"},
		"lease":        {sqlitejobs.Options{Lease: 500 * time.Millisecond}, "Lease is 500ms: give at least one second"},
		"nil observer": {sqlitejobs.Options{Observers: []sqlitejobs.Observer{nil}}, "Observers[0] is nil"},
	} {
		mustPanic(t, name, tc.want, func() { sqlitejobs.NewWith(pool, tc.o) })
	}
}

func TestKindRefusesAKindThatCannotWorkNamingTheLine(t *testing.T) {
	c := sqlitejobs.NewWith(sqlitetest.Open(t), sqlitejobs.Options{Queues: map[string]int{"mail": 2}})
	ok := func(context.Context, sqlitejobs.Job[mail]) error { return nil }
	c.Kind("send", ok, sqlitejobs.KindOptions{Queue: c.Named("mail")})
	mustPanic(t, "name", `sqlitejobs.Queue.Kind("send mail"): the name is not a plain name`, func() { c.Kind("send mail", ok) })
	mustPanic(t, "nil", `sqlitejobs.Queue.Kind("x"): handle is nil`, func() { c.Kind[mail]("x", nil) })
	mustPanic(t, "twice", `sqlitejobs.Queue.Kind("send"): a kind of this name is registered`, func() { c.Kind("send", ok, sqlitejobs.KindOptions{Queue: c.Named("mail")}) })
	mustPanic(t, "default queue", `KindOptions.Queue is not given and the queue "default" is not one of Options.Queues`, func() { c.Kind("other", ok) })
	mustPanic(t, "undeclared", `sqlitejobs.Queue.Named("smtp"): the queue is not one of Options.Queues (mail)`, func() { c.Named("smtp") })
	mustPanic(t, "json", "cannot be encoded as JSON", func() {
		c.Kind("chan", func(context.Context, sqlitejobs.Job[chan int]) error { return nil }, sqlitejobs.KindOptions{Queue: c.Named("mail")})
	})
	mustPanic(t, "per key", "MaxRunningPerKey is -1", func() {
		c.Kind("lim", ok, sqlitejobs.KindOptions{Queue: c.Named("mail"), MaxRunningPerKey: -1})
	})
}

func TestAScheduleThatCannotWorkIsRefusedNamingTheLine(t *testing.T) {
	c := sqlitejobs.New(sqlitetest.Open(t))
	k := c.Kind("sweep", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	mustPanic(t, "short", "the interval 10ms is under PollEvery (1s)", func() { k.Every(10*time.Millisecond, mail{}) })
	mustPanic(t, "no zone", `sqlitejobs: Kind("sweep").Cron("sweep")`, func() { k.Cron("0 2 * * *", mail{}) })
	k.Every(time.Hour, mail{})
	mustPanic(t, "second", "a second schedule of the kind needs its own name", func() { k.Cron("CRON_TZ=UTC 0 2 * * *", mail{}) })
	k.Cron("CRON_TZ=Asia/Jakarta 0 2 * * *", mail{}, sqlitejobs.ScheduleOptions{Name: "sweep-nightly"})
}

func TestEnqueueRefusesWhatCannotWorkAndStoresNothing(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	other := sqlitejobs.NewWith(w.pool, sqlitejobs.Options{Queues: map[string]int{"default": 1, "mail": 1}})
	k := c.Kind("send", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	var nilPool *sqlite.Pool
	for name, tc := range map[string]struct {
		db   sqlite.DB
		o    sqlitejobs.EnqueueOptions
		want string
	}{
		"nil db":    {nilPool, sqlitejobs.EnqueueOptions{}, "db is nil"},
		"both":      {w.pool, sqlitejobs.EnqueueOptions{RunAt: time.Now(), Delay: time.Second}, "both RunAt and Delay"},
		"delay":     {w.pool, sqlitejobs.EnqueueOptions{Delay: -time.Second}, "Delay is -1s"},
		"priority":  {w.pool, sqlitejobs.EnqueueOptions{Priority: 101}, "Priority is 101"},
		"key":       {w.pool, sqlitejobs.EnqueueOptions{UniqueKey: strings.Repeat("k", 513)}, "over MaxUniqueKey"},
		"nul":       {w.pool, sqlitejobs.EnqueueOptions{UniqueKey: "a\x00b"}, "not UTF-8 text with no NUL"},
		"limit":     {w.pool, sqlitejobs.EnqueueOptions{LimitKey: "u1"}, "the kind has no MaxRunningPerKey"},
		"another q": {w.pool, sqlitejobs.EnqueueOptions{Queue: other.Named("mail")}, "was made by another Queue"},
	} {
		if _, err := k.Enqueue(ctx, tc.db, mail{}, tc.o); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	if n := w.count(); n != 0 {
		t.Fatalf("%d jobs were stored by refused enqueues", n)
	}
}

func TestEveryDeclarationFitsTheTablesOfMigrationsAndEveryTableIsStrict(t *testing.T) {
	pool := sqlitetest.Open(t)
	sqlitetest.Migrate(t, pool, sqlitejobs.New(pool).Migrations())
	sqlitetest.Check(t, pool)
	var idx int
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND name LIKE 'bites_jobs_%_idx'`).Scan(&idx); err != nil || idx != 5 {
		t.Fatalf("%d indexes of the jobs table (%v), want the 5 of version 1", idx, err)
	}
}

func TestMigrationsIsOneSetNamedSqlitejobs(t *testing.T) {
	s := sqlitejobs.New(sqlitetest.Open(t)).Migrations()
	if s.Name != "sqlitejobs" || s.Version() != 1 {
		t.Fatalf("the set is %q at version %d", s.Name, s.Version())
	}
}

func TestCheckRefusesTablesBehindTheCodeSayingToGiveTheQueueToManage(t *testing.T) {
	c := sqlitejobs.New(sqlitetest.Open(t))
	for name, check := range map[string]func(context.Context) error{"Queue": c.Check, "Worker": c.Worker().Check} {
		err := check(ctx)
		if err == nil || !strings.Contains(err.Error(), `the tables of set "sqlitejobs" are at version 0 and this code needs version 1: give the Queue to app.Manage beside the sqlite.Pool`) {
			t.Errorf("%s.Check: %v", name, err)
		}
	}
}

func TestEnqueueAndWorkOnADatabaseWithoutTheTablesSayToRunTheMigrations(t *testing.T) {
	pool := sqlitetest.Open(t)
	c := sqlitejobs.New(pool)
	k := c.Kind("send", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	if _, err := k.Enqueue(ctx, pool, mail{}); err == nil || !strings.Contains(err.Error(), "give the Queue to app.Manage beside the sqlite.Pool") {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := c.Work(ctx); err == nil || !strings.Contains(err.Error(), "give the Queue to app.Manage beside the sqlite.Pool") {
		t.Fatalf("Work: %v", err)
	}
}

func TestAModuleImportsOnlyTheExportedCore(t *testing.T) {
	for _, f := range []string{"sqlitejobs.go", "kind.go", "service.go", "admin.go", "periodic.go", "sqlitejobstest/sqlitejobstest.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "bites/internal") || strings.Contains(string(src), "sqlite/internal") {
			t.Errorf("%s imports an internal package (ADR 0070)", f)
		}
	}
}

func TestAJobEnqueuedInATransactionThatRollsBackStoresNothing(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	var got []string
	k := c.Kind("send", func(_ context.Context, job sqlitejobs.Job[mail]) error {
		got = append(got, job.Args.To)
		return nil
	})
	refused := errors.New("the change is refused")
	err := sqlite.Tx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.DB) error {
		enqueue(t, k, tx, mail{To: "rolled-back@example.com"})
		return refused
	})
	if !errors.Is(err, refused) {
		t.Fatal(err)
	}
	if n := w.count(); n != 0 {
		t.Fatalf("the rolled-back transaction left %d jobs", n)
	}
	raw, err := w.pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, raw, mail{To: "rolled-back-too@example.com"})
	raw.Rollback()
	var e sqlitejobs.Enqueued
	if err := sqlite.Tx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.DB) error {
		e = enqueue(t, k, tx, mail{To: "committed@example.com"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 1 || len(got) != 1 || got[0] != "committed@example.com" {
		t.Fatalf("Work ran %d jobs, the handler saw %v; want only the committed one", n, got)
	}
	r := get(t, c, e.ID)
	if r.State != sqlitejobs.StateCompleted || r.Attempt != 1 || r.FinishedAt.IsZero() || string(r.Args) != `{"to":"committed@example.com"}` {
		t.Fatalf("the job is %+v", r)
	}
	if counts := must(c.Counts(ctx)); len(counts) != 1 || counts[0] != (sqlitejobs.Count{Queue: "default", State: sqlitejobs.StateCompleted, Jobs: 1}) {
		t.Fatalf("Counts = %+v: a rolled-back job was stored", counts)
	}
}

func TestEachJobRunsOnceWithTwoWorkersOnOneFile(t *testing.T) {
	w := newWorld(t)
	const jobs = 60
	var mu sync.Mutex
	runs := map[uuid.UUID]int{}
	var total atomic.Int32
	h := func(_ context.Context, job sqlitejobs.Job[mail]) error {
		mu.Lock()
		runs[job.ID]++
		mu.Unlock()
		total.Add(1)
		return nil
	}
	o := sqlitejobs.Options{PollEvery: 10 * time.Millisecond, Queues: map[string]int{"default": 4}}
	a, b := w.client(o), w.clientOn(w.open(), o)
	ka := a.Kind("send", h)
	b.Kind("send", h)
	for i := range jobs {
		enqueue(t, ka, w.pool, mail{To: fmt.Sprint(i)})
	}
	serve(t, a)
	serve(t, b)
	waitFor(t, "every job to complete", func() bool {
		counts := must(a.Counts(ctx))
		return len(counts) == 1 && counts[0].State == sqlitejobs.StateCompleted && counts[0].Jobs == jobs
	})
	time.Sleep(100 * time.Millisecond) // ten more polls of each Worker
	mu.Lock()
	defer mu.Unlock()
	if len(runs) != jobs || total.Load() != jobs {
		t.Fatalf("%d jobs ran %d times in all, want %d once each", len(runs), total.Load(), jobs)
	}
	for id, n := range runs {
		if n != 1 {
			t.Fatalf("job %s ran %d times", id, n)
		}
	}
}

func TestAnEnqueueThroughThePoolWakesTheWorkerAndOneInATransactionWaitsForThePoll(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(sqlitejobs.Options{Clock: clk, Lease: time.Hour})
	ran := make(chan string, 2)
	k := c.Kind("send", func(_ context.Context, job sqlitejobs.Job[mail]) error {
		ran <- job.Args.To
		return nil
	})
	serve(t, c, func(o *bites.Options) { o.Clock = clk })
	enqueue(t, k, w.pool, mail{To: "first"}) // ran by the Worker's claim at start or by its wake-up
	if to := <-ran; to != "first" {
		t.Fatalf("%q ran", to)
	}
	time.Sleep(100 * time.Millisecond) // a wake-up still pending from the first enqueue claims nothing
	if err := sqlite.Tx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.DB) error {
		_, err := k.Enqueue(ctx, tx, mail{To: "in-a-transaction"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case to := <-ran:
		t.Fatalf("%q ran with no poll: a job enqueued in a transaction is found by the poll", to)
	case <-time.After(200 * time.Millisecond):
	}
	clk.Advance(time.Second) // the poll
	select {
	case to := <-ran:
		if to != "in-a-transaction" {
			t.Fatalf("%q ran at the poll", to)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the poll did not find the job enqueued in a transaction")
	}
	enqueue(t, k, w.pool, mail{To: "through-the-pool"}) // the clock does not move again
	select {
	case to := <-ran:
		if to != "through-the-pool" {
			t.Fatalf("%q ran", to)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("an enqueue through the pool did not wake the Worker")
	}
}

func TestAnAppGivenThePoolTheQueueAndItsWorkerMakesTheTablesAtStartAndRunsTheJobs(t *testing.T) {
	pool := sqlite.Open(filepath.Join(t.TempDir(), "app.db"), sqlite.Options{})
	jobs := sqlitejobs.New(pool)
	done := make(chan uuid.UUID, 1)
	welcome := jobs.Kind("welcome", func(_ context.Context, job sqlitejobs.Job[mail]) error {
		done <- job.ID
		return nil
	})
	app := bites.New(bites.Options{})
	app.Manage(pool, jobs, jobs.Worker())
	bitetest.New(t, app) // migrates, then Pool.Check prepares every declaration of this package
	e := enqueue(t, welcome, pool, mail{To: "a@b"})
	select {
	case id := <-done:
		if id != e.ID {
			t.Fatalf("ran %s, want %s", id, e.ID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the job did not run")
	}
	if !pool.Ready() {
		t.Fatal("the pool is not ready: a declaration of sqlitejobs did not fit the tables it made")
	}
}

func TestTheQueueAndItsWorkerAreNamedSqlitejobs(t *testing.T) {
	c := sqlitejobs.New(sqlitetest.Open(t))
	if c.Name() != "sqlitejobs" || c.Worker().Name() != "sqlitejobs worker" {
		t.Fatalf("%q, %q", c.Name(), c.Worker().Name())
	}
}

func TestAJobIDIsAUUIDv7StoredAsTextThatSortsAsItWasMade(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(sqlitejobs.Options{Clock: clk})
	k := c.Kind("send", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	var ids []uuid.UUID
	for range 5 {
		ids = append(ids, enqueue(t, k, w.pool, mail{}).ID) // one instant on the test clock
	}
	for i, id := range ids {
		var text string
		if err := w.pool.QueryRowContext(ctx, `SELECT id FROM bites_jobs WHERE id = $1`, id.String()).Scan(&text); err != nil || text != id.String() {
			t.Fatalf("job %d: stored as %q (%v)", i, text, err)
		}
		if id[6]>>4 != 7 {
			t.Fatalf("job %d: version %d", i, id[6]>>4)
		}
	}
	list := must(c.List(ctx, sqlitejobs.ListOptions{}))
	for i := range list {
		if list[i].ID != ids[len(ids)-1-i] {
			t.Fatalf("List is not newest first: %v", list)
		}
	}
}
