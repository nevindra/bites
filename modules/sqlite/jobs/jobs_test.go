package jobs_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/jobs"
	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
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
	sqlitetest.Migrate(t, w.pool, jobs.New(w.pool).Migrations())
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
func (w *world) client(o jobs.Options) *jobs.Queue {
	return w.clientOn(w.pool, o)
}

func (w *world) clientOn(db sqlite.DB, o jobs.Options) *jobs.Queue {
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return jobs.NewWith(db, o)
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
func serve(t testing.TB, c *jobs.Queue, opts ...func(*bites.Options)) *bitetest.Client {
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

func get(t testing.TB, c *jobs.Queue, id uuid.UUID) jobs.Record {
	t.Helper()
	r, err := c.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func work(t testing.TB, c *jobs.Queue) int {
	t.Helper()
	n, err := c.Work(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func enqueue[T any](t testing.TB, k *jobs.Kind[T], db sqlite.DB, args T, o ...jobs.EnqueueOptions) jobs.Enqueued {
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
	mustPanic(t, "no db", "sqlite/jobs.New: db is nil: give the application's pool", func() { jobs.New(nil) })
	mustPanic(t, "nil pool", "sqlite/jobs.New: db is nil", func() { jobs.New(nilPool) })
	for name, tc := range map[string]struct {
		o    jobs.Options
		want string
	}{
		"queue name":   {jobs.Options{Queues: map[string]int{"a b": 1}}, `queue "a b" is not a plain name`},
		"no workers":   {jobs.Options{Queues: map[string]int{"mail": 0}}, `queue "mail" runs 0 jobs at once: give at least 1`},
		"negative":     {jobs.Options{KeepFailed: -time.Second}, "KeepFailed is -1s, which is not a time"},
		"stop wait":    {jobs.Options{StopWait: -time.Second}, "StopWait is -1s, which is not a time"},
		"poll":         {jobs.Options{PollEvery: time.Millisecond}, "PollEvery is 1ms: give at least 10ms"},
		"lease":        {jobs.Options{Lease: 500 * time.Millisecond}, "Lease is 500ms: give at least one second"},
		"nil observer": {jobs.Options{Observers: []jobs.Observer{nil}}, "Observers[0] is nil"},
	} {
		mustPanic(t, name, tc.want, func() { jobs.NewWith(pool, tc.o) })
	}
}

// lostNote loses a Note of "" between Enqueue and the handler.
type lostNote struct {
	Note *string `json:"note,omitempty"`
}

func TestKindRefusesAKindThatCannotWorkNamingTheLine(t *testing.T) {
	c := jobs.NewWith(sqlitetest.Open(t), jobs.Options{Queues: map[string]int{"mail": 2}})
	ok := func(context.Context, jobs.Job[mail]) error { return nil }
	c.Kind("send", ok, jobs.KindOptions{Queue: c.Named("mail")})
	mustPanic(t, "name", `sqlite/jobs.Queue.Kind("send mail"): the name is not a plain name`, func() { c.Kind("send mail", ok) })
	mustPanic(t, "nil", `sqlite/jobs.Queue.Kind("x"): handle is nil`, func() { c.Kind[mail]("x", nil) })
	mustPanic(t, "twice", `sqlite/jobs.Queue.Kind("send"): a kind of this name is registered`, func() { c.Kind("send", ok, jobs.KindOptions{Queue: c.Named("mail")}) })
	mustPanic(t, "default queue", `KindOptions.Queue is not given and the queue "default" is not one of Options.Queues`, func() { c.Kind("other", ok) })
	mustPanic(t, "undeclared", `sqlite/jobs.Queue.Named("smtp"): the queue is not one of Options.Queues (mail)`, func() { c.Named("smtp") })
	other := jobs.NewWith(sqlitetest.Open(t), jobs.Options{Queues: map[string]int{"mail": 2}})
	mustPanic(t, "another queue's", `KindOptions.Queue "mail" was made by another Queue`, func() { c.Kind("elsewhere", ok, jobs.KindOptions{Queue: other.Named("mail")}) })
	mustPanic(t, "a value left out", `sqlite/jobs.Queue.Kind("lost"): the arguments type lostNote does not read back what it writes: lostNote.Note is tagged ,omitempty on a *string`, func() {
		c.Kind("lost", func(context.Context, jobs.Job[lostNote]) error { return nil }, jobs.KindOptions{Queue: c.Named("mail")})
	})
	mustPanic(t, "json", "the arguments type chan int does not read back what it writes: chan int is a chan, which has no JSON form", func() {
		c.Kind("chan", func(context.Context, jobs.Job[chan int]) error { return nil }, jobs.KindOptions{Queue: c.Named("mail")})
	})
	mustPanic(t, "per key", "MaxRunningPerKey is -1", func() {
		c.Kind("lim", ok, jobs.KindOptions{Queue: c.Named("mail"), MaxRunningPerKey: -1})
	})
	table := []time.Duration{time.Second, time.Minute}
	backoff := func(attempt int) time.Duration { return table[attempt-1] }
	mustPanic(t, "backoff", "KindOptions.Backoff panicked for attempt 1 of 20: no waits", func() {
		c.Kind("b1", ok, jobs.KindOptions{Queue: c.Named("mail"), Backoff: func(int) time.Duration { panic("no waits") }})
	})
	mustPanic(t, "backoff table", "KindOptions.Backoff panicked for attempt 3 of 4: runtime error: index out of range [2] with length 2: ", func() {
		c.Kind("b2", ok, jobs.KindOptions{Queue: c.Named("mail"), MaxAttempts: 4, Backoff: backoff})
	})
	// No wait follows the last attempt, so a table of one wait fewer than the attempts is whole.
	c.Kind("b3", ok, jobs.KindOptions{Queue: c.Named("mail"), MaxAttempts: 3, Backoff: backoff})
}

func TestAScheduleThatCannotWorkIsRefusedNamingTheLine(t *testing.T) {
	c := jobs.New(sqlitetest.Open(t))
	k := c.Kind("sweep", func(context.Context, jobs.Job[mail]) error { return nil })
	mustPanic(t, "zero", "the interval 0s is not positive: give a positive duration", func() { k.Every(0, mail{}) })
	mustPanic(t, "negative", "the interval -1s is not positive: give a positive duration", func() { k.Every(-time.Second, mail{}) })
	// An interval shorter than PollEvery is allowed (the Worker warns at start).
	k.Every(10*time.Millisecond, mail{}, jobs.ScheduleOptions{Name: "fast"})
	mustPanic(t, "no zone", `sqlite/jobs: Kind("sweep").Cron("sweep")`, func() { k.Cron("0 2 * * *", mail{}) })
	k.Every(time.Hour, mail{})
	mustPanic(t, "second", "a second schedule of the kind needs its own name", func() { k.Cron("CRON_TZ=UTC 0 2 * * *", mail{}) })
	k.Cron("CRON_TZ=Asia/Jakarta 0 2 * * *", mail{}, jobs.ScheduleOptions{Name: "sweep-nightly"})
}

func TestEnqueueRefusesWhatCannotWorkAndStoresNothing(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	other := jobs.NewWith(w.pool, jobs.Options{Queues: map[string]int{"default": 1, "mail": 1}})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	var nilPool *sqlite.Pool
	for name, tc := range map[string]struct {
		db   sqlite.DB
		o    jobs.EnqueueOptions
		want string
	}{
		"nil db":    {nilPool, jobs.EnqueueOptions{}, "db is nil"},
		"both":      {w.pool, jobs.EnqueueOptions{RunAt: time.Now(), Delay: time.Second}, "both RunAt and Delay"},
		"delay":     {w.pool, jobs.EnqueueOptions{Delay: -time.Second}, "Delay is -1s"},
		"priority":  {w.pool, jobs.EnqueueOptions{Priority: 101}, "Priority is 101"},
		"key":       {w.pool, jobs.EnqueueOptions{UniqueKey: strings.Repeat("k", 513)}, "over MaxUniqueKey"},
		"nul":       {w.pool, jobs.EnqueueOptions{UniqueKey: "a\x00b"}, "not UTF-8 text with no NUL"},
		"limit":     {w.pool, jobs.EnqueueOptions{LimitKey: "u1"}, "the kind has no MaxRunningPerKey"},
		"another q": {w.pool, jobs.EnqueueOptions{Queue: other.Named("mail")}, "was made by another Queue"},
	} {
		if _, err := k.Enqueue(ctx, tc.db, mail{}, tc.o); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	if n := w.count(); n != 0 {
		t.Fatalf("%d jobs were stored by refused enqueues", n)
	}
}

func TestArgumentsWithANULAreStoredAndReachTheHandler(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	var got []string
	k := c.Kind("send", func(_ context.Context, j jobs.Job[mail]) error { got = append(got, j.Args.To); return nil })
	enqueue(t, k, w.pool, mail{To: "a\x00b"})
	work(t, c)
	if len(got) != 1 || got[0] != "a\x00b" {
		t.Fatalf("ran with %q, want one run with a NUL in the text", got)
	}
}

func TestEveryDeclarationFitsTheTablesOfMigrationsAndEveryTableIsStrict(t *testing.T) {
	pool := sqlitetest.Open(t)
	sqlitetest.Migrate(t, pool, jobs.New(pool).Migrations())
	sqlitetest.Check(t, pool)
	var idx int
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND name LIKE 'bites_jobs_%_idx'`).Scan(&idx); err != nil || idx != 5 {
		t.Fatalf("%d indexes of the jobs table (%v), want the 5 of version 1", idx, err)
	}
}

func TestMigrationsIsOneSetNamedSqlitejobs(t *testing.T) {
	s := jobs.New(sqlitetest.Open(t)).Migrations()
	if s.Name != "sqlitejobs" || s.Version() != 1 {
		t.Fatalf("the set is %q at version %d", s.Name, s.Version())
	}
}

// The reference page quotes the refusal of missing tables and the errors and names of the module,
// so all are held to the code.
func TestTheSqliteJobsPageQuotesTheErrorsAndTheComponentNames(t *testing.T) {
	c := jobs.New(sqlitetest.Open(t))
	err := c.Check(ctx)
	if err == nil {
		t.Fatal("Check passed with no tables")
	}
	b, rerr := os.ReadFile("../../../docs/reference/sqlitejobs.md")
	if rerr != nil {
		t.Fatal(rerr)
	}
	for _, want := range []string{
		"`" + err.Error() + "`",
		"errors.New(" + strconv.Quote(jobs.ErrStopping.Error()) + ")",
		"errors.New(" + strconv.Quote(jobs.ErrLost.Error()) + ")",
		"the [`migrate.Set`](./migrate.md#migrateset) named `" + c.Migrations().Name + "`: version 1 makes",
		"call the Queue: `" + c.ComponentName() + "`",
		"- `ComponentName` is `" + c.Worker().ComponentName() + "`",
		"call it (`" + c.Worker().ComponentName() + "`)",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("docs/reference/sqlitejobs.md does not say %s", want)
		}
	}
}

func TestCheckRefusesTablesBehindTheCodeSayingToGiveTheQueueToManage(t *testing.T) {
	c := jobs.New(sqlitetest.Open(t))
	for name, check := range map[string]func(context.Context) error{"Queue": c.Check, "Worker": c.Worker().Check} {
		err := check(ctx)
		if err == nil || !strings.Contains(err.Error(), `the tables of set "sqlitejobs" are at version 0 and this code needs version 1: give the Queue to app.Manage beside the sqlite.Pool`) {
			t.Errorf("%s.Check: %v", name, err)
		}
	}
}

func TestEnqueueAndWorkOnADatabaseWithoutTheTablesSayToRunTheMigrations(t *testing.T) {
	pool := sqlitetest.Open(t)
	c := jobs.New(pool)
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	if _, err := k.Enqueue(ctx, pool, mail{}); err == nil || !strings.Contains(err.Error(), "give the Queue to app.Manage beside the sqlite.Pool") {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := c.Work(ctx); err == nil || !strings.Contains(err.Error(), "give the Queue to app.Manage beside the sqlite.Pool") {
		t.Fatalf("Work: %v", err)
	}
}

func TestAModuleImportsOnlyTheExportedCore(t *testing.T) {
	for _, f := range []string{"jobs.go", "kind.go", "service.go", "admin.go", "periodic.go", "jobstest/jobstest.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// internal/hook is the one door of the module itself that a Queue needs, as a session.Store
		// does: the database a sqlite.DB reaches.
		rest := strings.ReplaceAll(string(src), `"github.com/nevindra/bites/modules/sqlite/internal/hook"`, "")
		if strings.Contains(rest, "bites/internal") || strings.Contains(rest, "sqlite/internal") {
			t.Errorf("%s imports an internal package (ADR 0070)", f)
		}
	}
}

func TestAJobEnqueuedInATransactionThatRollsBackStoresNothing(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	var got []string
	k := c.Kind("send", func(_ context.Context, job jobs.Job[mail]) error {
		got = append(got, job.Args.To)
		return nil
	})
	refused := errors.New("the change is refused")
	err := sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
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
	var e jobs.Enqueued
	if err := sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
		e = enqueue(t, k, tx, mail{To: "committed@example.com"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 1 || len(got) != 1 || got[0] != "committed@example.com" {
		t.Fatalf("Work ran %d jobs, the handler saw %v; want only the committed one", n, got)
	}
	r := get(t, c, e.ID)
	if r.State != jobs.StateCompleted || r.Attempt != 1 || r.FinishedAt.IsZero() || string(r.Args) != `{"to":"committed@example.com"}` {
		t.Fatalf("the job is %+v", r)
	}
	if counts := must(c.Counts(ctx)); len(counts) != 1 || counts[0] != (jobs.Count{Queue: "default", State: jobs.StateCompleted, Jobs: 1}) {
		t.Fatalf("Counts = %+v: a rolled-back job was stored", counts)
	}
}

func TestEachJobRunsOnceWithTwoWorkersOnOneFile(t *testing.T) {
	w := newWorld(t)
	const wantRuns = 60
	var mu sync.Mutex
	runs := map[uuid.UUID]int{}
	var total atomic.Int32
	h := func(_ context.Context, job jobs.Job[mail]) error {
		mu.Lock()
		runs[job.ID]++
		mu.Unlock()
		total.Add(1)
		return nil
	}
	o := jobs.Options{PollEvery: 10 * time.Millisecond, Queues: map[string]int{"default": 4}}
	a, b := w.client(o), w.clientOn(w.open(), o)
	ka := a.Kind("send", h)
	b.Kind("send", h)
	for i := range wantRuns {
		enqueue(t, ka, w.pool, mail{To: fmt.Sprint(i)})
	}
	serve(t, a)
	serve(t, b)
	waitFor(t, "every job to complete", func() bool {
		counts := must(a.Counts(ctx))
		return len(counts) == 1 && counts[0].State == jobs.StateCompleted && counts[0].Jobs == wantRuns
	})
	time.Sleep(100 * time.Millisecond) // ten more polls of each Worker
	mu.Lock()
	defer mu.Unlock()
	if len(runs) != wantRuns || total.Load() != wantRuns {
		t.Fatalf("%d jobs ran %d times in all, want %d once each", len(runs), total.Load(), wantRuns)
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
	c := w.client(jobs.Options{Clock: clk, Lease: time.Hour})
	ran := make(chan string, 2)
	k := c.Kind("send", func(_ context.Context, job jobs.Job[mail]) error {
		ran <- job.Args.To
		return nil
	})
	serve(t, c, func(o *bites.Options) { o.Clock = clk })
	enqueue(t, k, w.pool, mail{To: "first"}) // ran by the Worker's claim at start or by its wake-up
	if to := <-ran; to != "first" {
		t.Fatalf("%q ran", to)
	}
	time.Sleep(100 * time.Millisecond) // a wake-up still pending from the first enqueue claims nothing
	if err := sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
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
	q := jobs.New(pool)
	done := make(chan uuid.UUID, 1)
	welcome := q.Kind("welcome", func(_ context.Context, job jobs.Job[mail]) error {
		done <- job.ID
		return nil
	})
	app := bites.New(bites.Options{})
	app.Manage(pool, q, q.Worker())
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
		t.Fatal("the pool is not ready: a declaration of sqlite/jobs did not fit the tables it made")
	}
}

func TestTheQueueAndItsWorkerAreNamedSqlitejobs(t *testing.T) {
	c := jobs.New(sqlitetest.Open(t))
	if c.ComponentName() != "sqlitejobs" || c.Worker().ComponentName() != "sqlitejobs worker" {
		t.Fatalf("%q, %q", c.ComponentName(), c.Worker().ComponentName())
	}
}

func TestAJobIDIsAUUIDv7StoredAsTextThatSortsAsItWasMade(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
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
	list := must(c.List(ctx, jobs.ListOptions{}))
	for i := range list {
		if list[i].ID != ids[len(ids)-1-i] {
			t.Fatalf("List is not newest first: %v", list)
		}
	}
}

var analytics = sqlite.NewDatabase("analytics")

// keepPools opens a pool for each database and leaves it open: a Check refuses a declaration whose
// database has no pool, and the statements of a Queue stay declared for the rest of the binary.
// Neither connects, so neither makes a file.
var keepPools = sync.OnceFunc(func() {
	path := filepath.Join(os.TempDir(), "bites-never-opened.db")
	sqlite.Open(path, sqlite.Options{})
	sqlite.Open(path, sqlite.Options{Database: analytics})
})

func TestAStoreOnThePoolOfASecondDatabaseKeepsItsJobsThereAndTheAppMakesItsTables(t *testing.T) {
	keepPools()
	other := sqlitetest.OpenDatabase(t, analytics)
	q := jobs.New(other)
	ran := make(chan uuid.UUID, 1)
	welcome := q.Kind("welcome", func(_ context.Context, job jobs.Job[mail]) error {
		ran <- job.ID
		return nil
	})
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(other.Secondary(), q, q.Worker())
	bitetest.New(t, app)
	e := enqueue(t, welcome, other, mail{To: "a@b"})
	select {
	case id := <-ran:
		if id != e.ID {
			t.Fatalf("ran %s, want %s", id, e.ID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the job of the second database did not run")
	}
	if _, err := welcome.Enqueue(ctx, sqlitetest.Open(t), mail{To: "a@b"}); err == nil || !strings.Contains(err.Error(), `the database "analytics"`) {
		t.Errorf("Enqueue on the default database's pool = %v; want an error naming the Queue's database", err)
	}
}

// ADR 0095: a pause stops the claiming, not the jobs already running.
func TestAJobAlreadyRunningGoesOnToItsEndWhenItsQueueIsPaused(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("pausing", func(ctx context.Context, job jobs.Job[mail]) error {
		_, err := c.Pause(ctx, w.pool, jobs.DefaultQueue, "paused from inside a running job")
		return err
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted {
		t.Fatalf("the running job is %s after its queue was paused, want completed", r.State)
	}
}

func TestAJobOfAKindThisInstanceDoesNotKnowIsLeftForOneThatDoes(t *testing.T) {
	w := newWorld(t)
	old, upgraded := w.client(jobs.Options{}), w.client(jobs.Options{})
	old.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	k := upgraded.Kind("export", func(context.Context, jobs.Job[mail]) error { return nil })
	e := enqueue(t, k, w.pool, mail{})
	if n := work(t, old); n != 0 {
		t.Fatalf("an instance ran %d jobs of a kind it does not know", n)
	}
	if r := get(t, old, e.ID); r.State != jobs.StateAvailable || r.Attempt != 0 {
		t.Fatalf("the job is %s, attempt %d", r.State, r.Attempt)
	}
	if n := work(t, upgraded); n != 1 {
		t.Fatalf("the instance that knows the kind ran %d", n)
	}
}

// ADR 0112: what an event bus is for (several reactions to one change, all or none) is a function
// that enqueues one job of each kind in the change's transaction.
func TestSeveralKindsEnqueuedInOneTransactionAreAllStoredOrNoneIsAndRunOnlyAfterTheCommit(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	var ran []string
	record := func(name string) func(context.Context, jobs.Job[mail]) error {
		return func(_ context.Context, job jobs.Job[mail]) error {
			ran = append(ran, name+":"+job.Args.To)
			return nil
		}
	}
	welcome := c.Kind("welcome", record("welcome"))
	audit := c.Kind("audit", record("audit"))
	index := c.Kind("index", record("index"))
	reactions := func(db sqlite.DB, to string) error {
		for _, k := range []*jobs.Kind[mail]{welcome, audit, index} {
			if _, err := k.Enqueue(ctx, db, mail{To: to}); err != nil {
				return err
			}
		}
		return nil
	}

	// The third enqueue is refused, so the caller returns the error and the transaction is rolled
	// back: the two jobs enqueued before it are gone with it.
	failed := must(w.pool.BeginTx(ctx, nil))
	enqueue(t, welcome, failed, mail{To: "failed@example.com"})
	enqueue(t, audit, failed, mail{To: "failed@example.com"})
	if _, err := index.Enqueue(ctx, failed, mail{To: strings.Repeat("x", jobs.MaxArgs)}); err == nil {
		t.Fatal("an enqueue over MaxArgs was accepted")
	}
	failed.Rollback()

	tx := must(w.pool.BeginTx(ctx, nil))
	defer tx.Rollback()
	if err := reactions(tx, "ada@example.com"); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 0 || len(ran) != 0 {
		t.Fatalf("Work ran %d jobs (%v) before the transaction committed", n, ran)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 3 {
		t.Fatalf("Work ran %d jobs after the commit, want the three reactions and nothing of the failed transaction", n)
	}
	slices.Sort(ran)
	if want := []string{"audit:ada@example.com", "index:ada@example.com", "welcome:ada@example.com"}; !slices.Equal(ran, want) {
		t.Fatalf("the handlers ran %v, want %v", ran, want)
	}
	if counts := must(c.Counts(ctx)); len(counts) != 1 || counts[0].Jobs != 3 {
		t.Fatalf("Counts = %+v: a job of the rolled-back transaction was stored", counts)
	}
}
