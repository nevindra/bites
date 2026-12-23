package jobs_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/modules/pg/notify"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/realtime"
)

// pgURL is the Postgres the integration tests use. They are skipped without it, with a message
// naming the variable, so a run with no database says what it left out.
func pgURL(t testing.TB) string {
	t.Helper()
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
		}
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
	}
	return u
}

var tableSeq atomic.Int32

// logBuf is a log destination safe for the goroutines of the tests.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// world is one test's database: a pool on a schema of its own (pgtest.Open), dropped at the end, so
// tests that share a server run in parallel without seeing each other's jobs.
type world struct {
	t     testing.TB
	pool  *pg.Pool
	table string
	logs  *logBuf
}

func newWorld(t testing.TB) *world {
	t.Helper()
	pool := pgtest.Open(t)
	return &world{t: t, pool: pool, table: fmt.Sprintf("t_jobs_%d_%d", os.Getpid(), tableSeq.Add(1)), logs: &logBuf{}}
}

// client is a Queue on the world's table, whose tables it migrates.
func (w *world) client(o jobs.Options) *jobs.Queue {
	w.t.Helper()
	return w.clientOn(w.pool, o)
}

// clientOn is client on db, a wrapper of the pool for a test of what the Queue needs of its DB.
func (w *world) clientOn(db pg.DB, o jobs.Options) *jobs.Queue {
	w.t.Helper()
	o.Table = w.table
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	c := jobs.NewWith(db, o)
	pgtest.Migrate(w.t, w.pool, c.Migrations())
	return c
}

// schemaURL is BITES_PG_URL with the search_path of the world's schema, so that another process
// reaches the same tables.
func (w *world) schemaURL() string {
	w.t.Helper()
	var schema string
	if err := w.pool.QueryRow(context.Background(), `SELECT current_schema()`).Scan(&schema); err != nil {
		w.t.Fatal(err)
	}
	u, err := url.Parse(pgURL(w.t))
	if err != nil {
		w.t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema+",public")
	u.RawQuery = q.Encode()
	return u.String()
}

// serve starts an app whose only Component is c's Worker (the tables are made by client), and returns it; the test's end stops it.
func serve(t testing.TB, c *jobs.Queue, opts ...func(*bites.Options)) *bites.App {
	t.Helper()
	app := bites.New(optionsOf(opts...))

	app.Manage(c.Worker())
	bitetest.New(t, app)
	return app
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
	r, err := c.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func work(t testing.TB, c *jobs.Queue) int {
	t.Helper()
	n, err := c.Work(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func enqueue[T any](t testing.TB, k *jobs.Kind[T], q jobs.Querier, args T, o ...jobs.EnqueueOptions) jobs.Enqueued {
	t.Helper()
	e, err := k.Enqueue(context.Background(), q, args, o...)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

type mail struct {
	To string `json:"to"`
}

var ctx = context.Background()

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

// lazyPool is a pool that connects nothing: enough for what is refused before the database.
func lazyPool(t *testing.T) *pg.Pool {
	p := pg.Open(bites.NewSecret("postgres://nobody@127.0.0.1:1/none"), pg.Options{})
	t.Cleanup(func() { p.Close() })
	return p
}

func TestNewRefusesAnOptionThatCannotWorkNamingTheLine(t *testing.T) {
	pool := lazyPool(t)
	var nilPool *pg.Pool
	mustPanic(t, "no db", "pg/jobs.New: db is nil: give the application's pool", func() { jobs.New(nil) })
	mustPanic(t, "nil pool", "pg/jobs.New: db is nil", func() { jobs.New(nilPool) })
	mustPanic(t, "nil pool with options", "pg/jobs.New: db is nil", func() { jobs.NewWith(nilPool, jobs.Options{}) })
	for name, tc := range map[string]struct {
		o    jobs.Options
		want string
	}{
		"table":        {jobs.Options{Table: "jobs; drop"}, `Table "jobs; drop" is not a plain identifier`},
		"long table":   {jobs.Options{Table: strings.Repeat("t", 41)}, "at most 40 bytes"},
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

func TestRegisterRefusesAKindThatCannotWorkNamingTheLine(t *testing.T) {
	c := jobs.NewWith(lazyPool(t), jobs.Options{Queues: map[string]int{"mail": 2}})
	ok := func(context.Context, jobs.Job[mail]) error { return nil }
	c.Kind("send", ok, jobs.KindOptions{Queue: c.Named("mail")})
	mustPanic(t, "name", `pg/jobs.Queue.Kind("send mail"): the name is not a plain name`, func() { c.Kind("send mail", ok) })
	mustPanic(t, "nil", `pg/jobs.Queue.Kind("x"): handle is nil`, func() { c.Kind[mail]("x", nil) })
	mustPanic(t, "dup", `pg/jobs.Queue.Kind("send"): a kind of this name is registered`, func() { c.Kind("send", ok, jobs.KindOptions{Queue: c.Named("mail")}) })
	mustPanic(t, "queue", `KindOptions.Queue is not given and the queue "default" is not one of Options.Queues (mail)`, func() { c.Kind("y", ok) })
	mustPanic(t, "negative", "MaxAttempts -1 or Timeout 0s is negative", func() { c.Kind("z", ok, jobs.KindOptions{Queue: c.Named("mail"), MaxAttempts: -1}) })
	mustPanic(t, "two", "2 options values were given; give one KindOptions", func() { c.Kind("w", ok, jobs.KindOptions{}, jobs.KindOptions{}) })
	mustPanic(t, "a value left out", `pg/jobs.Queue.Kind("lost"): the arguments type lostNote does not read back what it writes: lostNote.Note is tagged ,omitempty on a *string`, func() {
		c.Kind("lost", func(context.Context, jobs.Job[lostNote]) error { return nil }, jobs.KindOptions{Queue: c.Named("mail")})
	})
	mustPanic(t, "json", "the arguments type chan int does not read back what it writes: chan int is a chan, which has no JSON form", func() {
		c.Kind("v", func(context.Context, jobs.Job[chan int]) error { return nil }, jobs.KindOptions{Queue: c.Named("mail")})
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
	c := jobs.NewWith(lazyPool(t), jobs.Options{PollEvery: time.Second})
	k := c.Kind("report", func(context.Context, jobs.Job[mail]) error { return nil })
	k.Every(time.Hour, mail{})
	mustPanic(t, "zero", `Kind("report").Every("zero"): the interval 0s is not positive: give a positive duration`, func() { k.Every(0, mail{}, jobs.ScheduleOptions{Name: "zero"}) })
	mustPanic(t, "negative", `Kind("report").Every("neg"): the interval -1s is not positive: give a positive duration`, func() { k.Every(-time.Second, mail{}, jobs.ScheduleOptions{Name: "neg"}) })
	mustPanic(t, "nul", `Kind("report").Every("nul"): the arguments hold a NUL character`, func() { k.Every(time.Hour, mail{To: "a\x00b"}, jobs.ScheduleOptions{Name: "nul"}) })
	// An interval shorter than PollEvery is allowed (the Worker warns at start).
	k.Every(500*time.Millisecond, mail{}, jobs.ScheduleOptions{Name: "fast"})
	mustPanic(t, "dup", `Kind("report").Every("report"): a schedule named "report" exists: a schedule is named by its kind, so a second schedule of the kind needs its own name: pass ScheduleOptions{Name: "..."}`, func() { k.Every(time.Hour, mail{}) })
	mustPanic(t, "dup cron", `Kind("report").Cron("report"): a schedule named "report" exists`, func() { k.Cron("CRON_TZ=UTC 0 2 * * *", mail{}) })
	mustPanic(t, "dup named", `a schedule named "again" exists: a name is one schedule; give this one another ScheduleOptions.Name`, func() {
		k.Every(time.Hour, mail{}, jobs.ScheduleOptions{Name: "again"})
		k.Every(time.Hour, mail{}, jobs.ScheduleOptions{Name: "again"})
	})
	mustPanic(t, "name", `the name is not a plain name`, func() { k.Every(time.Hour, mail{}, jobs.ScheduleOptions{Name: "a b"}) })
	mustPanic(t, "two", "2 options values were given; give one ScheduleOptions", func() { k.Every(time.Hour, mail{}, jobs.ScheduleOptions{}, jobs.ScheduleOptions{}) })
	mustPanic(t, "spec", `Kind("report").Cron("bad"): job.Cron("pgjobs-bad"): spec "CRON_TZ=UTC 0 25 * * *" is not a schedule: hour "25"`, func() { k.Cron("CRON_TZ=UTC 0 25 * * *", mail{}, jobs.ScheduleOptions{Name: "bad"}) })
	mustPanic(t, "zone", `spec "0 2 * * *" is not a schedule: it names no time zone: start it with one, such as "CRON_TZ=Asia/Jakarta 0 2 * * *"`, func() { k.Cron("0 2 * * *", mail{}, jobs.ScheduleOptions{Name: "nozone"}) })
	mustPanic(t, "local", `the time zone is Local`, func() { k.Cron("CRON_TZ=Local 0 2 * * *", mail{}, jobs.ScheduleOptions{Name: "local"}) })
	mustPanic(t, "unknown zone", `import _ "time/tzdata"`, func() { k.Cron("CRON_TZ=Mars/Olympus 0 2 * * *", mail{}, jobs.ScheduleOptions{Name: "mars"}) })
}

func TestNamedRefusesAQueueThatIsNotDeclaredAndAnEnqueueRefusesAnotherQueuesName(t *testing.T) {
	c := jobs.NewWith(lazyPool(t), jobs.Options{Queues: map[string]int{"mail": 2}})
	mustPanic(t, "unknown", `pg/jobs.Queue.Named("mial"): the queue is not one of Options.Queues (mail): add it there, as Queues: map[string]int{"mial": <workers>}, or name one of them`, func() { c.Named("mial") })
	other := jobs.NewWith(lazyPool(t), jobs.Options{Queues: map[string]int{"mail": 2}})
	mustPanic(t, "kind", `KindOptions.Queue "mail" was made by another Queue`, func() {
		c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil }, jobs.KindOptions{Queue: other.Named("mail")})
	})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil }, jobs.KindOptions{Queue: c.Named("mail")})
	_, err := k.Enqueue(ctx, lazyPool(t), mail{}, jobs.EnqueueOptions{Queue: other.Named("mail")})
	if err == nil || !strings.Contains(err.Error(), `Queue "mail" was made by another Queue`) {
		t.Errorf("Enqueue with another Queue's name = %v", err)
	}
}

func TestEnqueueRefusesWhatCannotWorkAndStoresNothing(t *testing.T) {
	c := jobs.NewWith(lazyPool(t), jobs.Options{})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	pool := lazyPool(t)
	for name, tc := range map[string]struct {
		q    jobs.Querier
		o    []jobs.EnqueueOptions
		want string
	}{
		"nil q":      {nil, nil, "q is nil"},
		"both times": {pool, []jobs.EnqueueOptions{{RunAt: time.Now(), Delay: time.Second}}, "both RunAt and Delay are given"},
		"delay":      {pool, []jobs.EnqueueOptions{{Delay: -time.Second}}, "Delay is -1s"},
		"priority":   {pool, []jobs.EnqueueOptions{{Priority: 101}}, "Priority is 101: give a priority between -100 and 100"},
		"attempts":   {pool, []jobs.EnqueueOptions{{MaxAttempts: -2}}, "MaxAttempts is -2"},
		"key":        {pool, []jobs.EnqueueOptions{{UniqueKey: strings.Repeat("k", 513)}}, "the unique key is 513 bytes, over MaxUniqueKey (512)"},
		"key nul":    {pool, []jobs.EnqueueOptions{{UniqueKey: "a\x00b"}}, "not UTF-8 text with no NUL"},
		"two":        {pool, []jobs.EnqueueOptions{{}, {}}, "2 options values were given"},
	} {
		_, err := k.Enqueue(ctx, tc.q, mail{To: "a@b"}, tc.o...)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.HasPrefix(err.Error(), "pg/jobs: enqueue send: ") {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	big := c.Kind("big", func(context.Context, jobs.Job[string]) error { return nil })
	if _, err := big.Enqueue(ctx, pool, strings.Repeat("x", jobs.MaxArgs)); err == nil || !strings.Contains(err.Error(), "over MaxArgs") {
		t.Errorf("arguments over MaxArgs: %v", err)
	}
	for name, args := range map[string]string{"alone": "\x00", "in text": "a\x00b", "after a backslash": "a\\\x00", "last": "abc\x00"} {
		if _, err := big.Enqueue(ctx, pool, args); err == nil || !strings.HasPrefix(err.Error(), "pg/jobs: enqueue big: the arguments hold a NUL character") {
			t.Errorf("a NUL %s: %v", name, err)
		}
	}
}

func TestArgumentsWithANULAreRefusedBeforeTheStatementAndTheCallersTransactionGoesOn(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	var got []string
	k := c.Kind("send", func(_ context.Context, j jobs.Job[mail]) error { got = append(got, j.Args.To); return nil })
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := k.Enqueue(ctx, tx, mail{To: "a\x00b"}); err == nil || !strings.Contains(err.Error(), "the arguments hold a NUL character") {
		t.Fatalf("Enqueue of a NUL: %v", err)
	}
	// The text of the escape, a backslash and five characters, is no NUL and is stored.
	const text = `C:\u0000 \\u0000`
	if _, err := k.Enqueue(ctx, tx, mail{To: text}); err != nil {
		t.Fatalf("the transaction did not go on after the refusal: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	work(t, c)
	if len(got) != 1 || got[0] != text {
		t.Fatalf("ran with %q, want one run with %q", got, text)
	}
}

func TestAJobIDIsAStandardLibraryUUIDv7WhoseTextPostgresReadsBack(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	a, b := enqueue(t, k, w.pool, mail{}), enqueue(t, k, w.pool, mail{})
	s := a.ID.String()
	if len(s) != 36 || s[14] != '7' || !strings.ContainsRune("89ab", rune(s[19])) {
		t.Fatalf("%s is not a UUIDv7 in canonical form", s)
	}
	if b.ID.String() < s[:13] {
		t.Fatalf("ids do not sort by time: %s then %s", s, b.ID)
	}
	var probe string
	if err := w.pool.QueryRow(ctx, `SELECT id::text FROM "`+w.table+`" WHERE id = $1::uuid`, s).Scan(&probe); err != nil || probe != s {
		t.Fatalf("Postgres reads the id as %q, %v", probe, err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ADR 0095 and ADR 0098: Migrations is the Set "pgjobs/<table>", versions 1 to 4, whose first
// creates the table, its indexes and the periodic table; the later ones run again on tables they
// already changed (as pg/jobs' own Migrate of before the runner left them, with no record).
func TestMigrationsIsTheSetOfTheTableAndItsLaterVersionsRunAgain(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	s := c.Migrations()
	if err := s.Check(); err != nil || s.Name != "pgjobs/"+w.table || s.Version() != 4 {
		t.Fatalf("Migrations() is %q at version %d (%v)", s.Name, s.Version(), err)
	}
	for _, want := range []string{`CREATE TABLE IF NOT EXISTS "` + w.table + `"`, `"` + w.table + `_claim_idx"`, `WHERE state = 'available'`, `CREATE UNIQUE INDEX IF NOT EXISTS "` + w.table + `_unique_idx"`, `"` + w.table + `_periodic"`} {
		if !strings.Contains(s.Migrations[0].SQL, want) {
			t.Errorf("version 1 lacks %q", want)
		}
	}
	for _, m := range s.Migrations {
		if _, err := w.pool.Exec(ctx, m.SQL); err != nil {
			t.Fatalf("version %d run again on tables at version 4: %v", m.Version, err)
		}
	}
	var n int
	w.pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE tablename = $1`, w.table).Scan(&n)
	if n != 7 {
		t.Fatalf("the table has %d indexes, want the key and six (claim, running, unique, finished, concurrency, lease)", n)
	}
}

// ADR 0095, "The schema has versions": a table made by the CREATE TABLE IF NOT EXISTS of before
// versions existed is taken up as version 1, its jobs kept.
func TestATableMadeBeforeVersionsExistedIsTakenUpAsVersionOne(t *testing.T) {
	w := newWorld(t)
	c := jobs.NewWith(w.pool, jobs.Options{Table: w.table})
	if _, err := w.pool.Exec(ctx, c.Migrations().Migrations[0].SQL); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, `INSERT INTO "`+w.table+`" (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at) VALUES (gen_random_uuid(), 'k', 'default', 'available', '{}', 0, 0, 1, now(), now(), now())`); err != nil {
		t.Fatal(err)
	}
	pgtest.Migrate(t, w.pool, c.Migrations())
	var jobs int
	w.pool.QueryRow(ctx, `SELECT count(*) FROM "`+w.table+`"`).Scan(&jobs)
	if jobs != 1 {
		t.Fatalf("%d jobs after the migrations, want the one stored before", jobs)
	}
}

// ADR 0095, schema versions: Enqueue and Work do not check the version, so an error of Postgres
// that names a column or table the tables lack says to run pg/migrate.Run.
func TestEnqueueAndWorkOnTablesBehindTheCodeSayToRunTheMigrations(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("old", func(context.Context, jobs.Job[mail]) error { return nil })
	if _, err := w.pool.Exec(ctx, `ALTER TABLE "`+w.table+`" DROP COLUMN limit_key`); err != nil {
		t.Fatal(err)
	}
	const want = "give the Queue to app.Manage beside the pool"
	if _, err := k.Enqueue(ctx, w.pool, mail{}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Enqueue on a table without limit_key returned %v; want it to say %q", err, want)
	}
	if _, err := c.Work(ctx); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Work on a table without limit_key returned %v; want it to say %q", err, want)
	}
}

// ADR 0095, "The schema has versions": the Queue's and the Worker's Check refuse tables behind the
// code, and the error says to give the Queue to Manage beside the pool.
func TestCheckRefusesTablesBehindTheCodeSayingToGiveTheQueueToManage(t *testing.T) {
	w := newWorld(t)
	c := jobs.NewWith(w.pool, jobs.Options{Table: w.table})
	for name, check := range map[string]func(context.Context) error{"Queue": c.Check, "Worker": c.Worker().Check} {
		err := check(ctx)
		if err == nil {
			t.Fatalf("the %s's Check passed on a database with no jobs table", name)
		}
		for _, want := range []string{`set "pgjobs/` + w.table + `"`, "at version 0", fmt.Sprintf("needs version %d", c.Migrations().Version()), "give the set to app.Manage beside the database pool", "versions 1 to"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the %s's refusal %q does not say %q", name, err, want)
			}
		}
	}
	err := c.Worker().Check(ctx)
	if !strings.Contains(err.Error(), "give the Queue to app.Manage, before the Worker") {
		t.Errorf("the Worker's refusal %q does not say to give Manage the Queue before it", err)
	}
}

// The reference page quotes the refusal of a table at version 1 and names the two Components, so
// both are held to the code.
func TestThePgJobsPageQuotesTheCheckMessageAndTheComponentNames(t *testing.T) {
	w := newWorld(t)
	c := jobs.New(w.pool)
	set := c.Migrations()
	set.Migrations = set.Migrations[:1]
	pgtest.Migrate(t, w.pool, set)
	err := c.Check(ctx)
	if err == nil {
		t.Fatal("Check passed on tables at version 1")
	}
	b, rerr := os.ReadFile("../../../docs/reference/pgjobs.md")
	if rerr != nil {
		t.Fatal(rerr)
	}
	for _, want := range []string{
		"`" + err.Error() + "`",
		"call the Queue: `" + c.ComponentName() + "`",
		"call it (`" + c.Worker().ComponentName() + "`",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("docs/reference/pgjobs.md does not say %s", want)
		}
	}
}

func TestAModuleImportsOnlyTheExportedCore(t *testing.T) {
	for _, f := range []string{"jobs.go", "kind.go", "service.go", "admin.go", "periodic.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "bites/internal") {
			t.Errorf("%s imports the core's internal packages (ADR 0070)", f)
		}
	}
}

// ---- against a real Postgres

func TestAJobEnqueuedInATransactionRunsOnlyIfTheTransactionCommits(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	var got []string
	k := c.Kind("send", func(_ context.Context, job jobs.Job[mail]) error {
		got = append(got, job.Args.To)
		return nil
	})
	rolled, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, rolled, mail{To: "rolled-back@example.com"})
	rolled.Rollback(ctx)
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e := enqueue(t, k, tx, mail{To: "committed@example.com"})
	if n := work(t, c); n != 0 {
		t.Fatalf("Work ran %d jobs before the transaction committed", n)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 1 || len(got) != 1 || got[0] != "committed@example.com" {
		t.Fatalf("Work ran %d jobs, the handler saw %v; want only the committed one", n, got)
	}
	r := get(t, c, e.ID)
	if r.State != jobs.StateCompleted || r.Attempt != 1 || r.FinishedAt.IsZero() || string(r.Args) != `{"to": "committed@example.com"}` {
		t.Fatalf("the job is %+v", r)
	}
	if counts := must(c.Counts(ctx)); len(counts) != 1 || counts[0] != (jobs.Count{Queue: "default", State: jobs.StateCompleted, Jobs: 1}) {
		t.Fatalf("Counts = %+v: the rolled-back job was stored", counts)
	}
}

// ADR 0112: what an event bus is for (several reactions to one change, all or none) is a function
// that enqueues one job of each kind in the change's transaction.
func TestSeveralKindsEnqueuedInOneTransactionAreAllStoredOrNoneIsAndRunOnlyAfterTheCommit(t *testing.T) {
	t.Parallel()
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
	reactions := func(q jobs.Querier, to string) error {
		for _, k := range []*jobs.Kind[mail]{welcome, audit, index} {
			if _, err := k.Enqueue(ctx, q, mail{To: to}); err != nil {
				return err
			}
		}
		return nil
	}

	// The third enqueue is refused, so the caller returns the error and the transaction is rolled
	// back: the two jobs enqueued before it are gone with it.
	failed, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	enqueue(t, welcome, failed, mail{To: "failed@example.com"})
	enqueue(t, audit, failed, mail{To: "failed@example.com"})
	if _, err := index.Enqueue(ctx, failed, mail{To: strings.Repeat("x", jobs.MaxArgs)}); err == nil {
		t.Fatal("an enqueue over MaxArgs was accepted")
	}
	failed.Rollback(ctx)

	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := reactions(tx, "ada@example.com"); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 0 || len(ran) != 0 {
		t.Fatalf("Work ran %d jobs (%v) before the transaction committed", n, ran)
	}
	if err := tx.Commit(ctx); err != nil {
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

func TestTwoWorkersRacingForOneJobRunItOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var runs atomic.Int32
	h := func(context.Context, jobs.Job[mail]) error {
		runs.Add(1)
		time.Sleep(20 * time.Millisecond)
		return nil
	}
	a, b := w.client(jobs.Options{}), w.client(jobs.Options{})
	ka := a.Kind("send", h)
	b.Kind("send", h)
	for round := range 30 {
		enqueue(t, ka, w.pool, mail{})
		var wg sync.WaitGroup
		var ran atomic.Int32
		for _, c := range []*jobs.Queue{a, b} {
			wg.Go(func() { ran.Add(int32(work(t, c))) })
		}
		wg.Wait()
		if ran.Load() != 1 || runs.Load() != int32(round+1) {
			t.Fatalf("round %d: the two ran %d attempts, the handler %d times in all", round, ran.Load(), runs.Load())
		}
	}
}

func TestTwoInstancesRunningManyJobsRunEachOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var mu sync.Mutex
	seen := map[uuid.UUID]int{}
	h := func(_ context.Context, job jobs.Job[int]) error {
		mu.Lock()
		seen[job.ID]++
		mu.Unlock()
		return nil
	}
	o := jobs.Options{PollEvery: 20 * time.Millisecond, Queues: map[string]int{"default": 4}}
	a, b := w.client(o), w.client(o)
	ka := a.Kind("count", h)
	b.Kind("count", h)
	const n = 400
	for i := range n {
		enqueue(t, ka, w.pool, i)
	}
	serve(t, a)
	serve(t, b)
	waitFor(t, "every job to complete", func() bool {
		cs := must(a.Counts(ctx))
		return len(cs) == 1 && cs[0].State == jobs.StateCompleted && cs[0].Jobs == n
	})
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != n {
		t.Fatalf("%d jobs ran, want %d", len(seen), n)
	}
	for id, k := range seen {
		if k != 1 {
			t.Fatalf("job %s ran %d times", id, k)
		}
	}
}

// optionsOf is the Options the functions fs set, in order.
func optionsOf(fs ...func(*bites.Options)) bites.Options {
	var o bites.Options
	for _, f := range fs {
		f(&o)
	}
	return o
}

func TestPackageMigrationsMatchesQueueMigrationsAndRefusesInvalidTable(t *testing.T) {
	pool := pg.Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), pg.Options{})
	defer pool.Close()

	def := jobs.Migrations()
	wantDef := jobs.New(pool).Migrations()
	if def.Name != wantDef.Name || len(def.Migrations) != len(wantDef.Migrations) {
		t.Fatalf("Migrations() = %+v, want %+v", def, wantDef)
	}
	for i := range def.Migrations {
		if def.Migrations[i] != wantDef.Migrations[i] {
			t.Fatalf("migration %d mismatch", i)
		}
	}
	if empty := jobs.Migrations(""); empty.Name != def.Name || len(empty.Migrations) != len(def.Migrations) {
		t.Fatalf("Migrations(\"\") = %+v, want %+v", empty, def)
	}
	custom := jobs.Migrations("custom_jobs")
	wantCustom := jobs.NewWith(pool, jobs.Options{Table: "custom_jobs"}).Migrations()
	if custom.Name != wantCustom.Name || len(custom.Migrations) != len(wantCustom.Migrations) {
		t.Fatalf("Migrations(\"custom_jobs\") = %+v, want %+v", custom, wantCustom)
	}
	for i := range custom.Migrations {
		if custom.Migrations[i] != wantCustom.Migrations[i] {
			t.Fatalf("custom migration %d mismatch", i)
		}
	}
	for name, fn := range map[string]func(){
		"too many":  func() { jobs.Migrations("a", "b") },
		"bad table": func() { jobs.Migrations("1bad") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil || !strings.Contains(fmt.Sprint(r), "jobs_test.go:") {
					t.Fatalf("recover = %v, want panic naming jobs_test.go", r)
				}
			}()
			fn()
		})
	}
}

func TestExternalSchemaVerifiesTablesAndColumnsWithoutBitesMigrations(t *testing.T) {
	t.Parallel()
	pool := pgtest.Open(t)
	ctx := context.Background()

	ext := jobs.NewWith(pool, jobs.Options{ExternalSchema: true, Log: slog.New(slog.DiscardHandler)})
	if m := ext.Migrations(); m.Name != "" || len(m.Migrations) != 0 {
		t.Fatalf("ExternalSchema Migrations() = %+v, want zero Set", m)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/jobs") || !strings.Contains(err.Error(), jobs.DefaultTable) {
		t.Fatalf("Check before DDL = %v, want missing table error", err)
	}
	if err := ext.Worker().Check(ctx); err == nil || !strings.Contains(err.Error(), jobs.DefaultTable) {
		t.Fatalf("Worker.Check before DDL = %v, want missing table error", err)
	}

	// Apply raw DDL directly (as goose/atlas would), without creating bites_migrations.
	for _, m := range jobs.Migrations().Migrations {
		if _, err := pool.Exec(ctx, m.SQL); err != nil {
			t.Fatalf("apply migration %d: %v", m.Version, err)
		}
	}

	// ExternalSchema: false fails because bites_migrations has no record.
	managed := jobs.NewWith(pool, jobs.Options{Log: slog.New(slog.DiscardHandler)})
	if err := managed.Check(ctx); err == nil || !strings.Contains(err.Error(), "at version 0") {
		t.Fatalf("ExternalSchema: false Check = %v, want version 0 error", err)
	}

	// ExternalSchema: true passes Check and works under app.Manage without creating bites_migrations.
	if err := ext.Check(ctx); err != nil {
		t.Fatalf("ExternalSchema: true Check = %v", err)
	}
	if err := ext.Worker().Check(ctx); err != nil {
		t.Fatalf("ExternalSchema: true Worker.Check = %v", err)
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(pool, ext, ext.Worker())
	bitetest.New(t, app)

	var hasMigTable bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('bites_migrations') IS NOT NULL`).Scan(&hasMigTable); err != nil {
		t.Fatal(err)
	}
	if hasMigTable {
		t.Fatal("bites_migrations was created despite ExternalSchema: true")
	}

	// Dropping a required column on any of the three tables fails Check naming the table and column.
	if _, err := pool.Exec(ctx, `ALTER TABLE bites_jobs DROP COLUMN limit_key`); err != nil {
		t.Fatal(err)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/jobs") || !strings.Contains(err.Error(), "bites_jobs") || !strings.Contains(err.Error(), "limit_key") {
		t.Fatalf("Check after dropping limit_key = %v, want error naming table and limit_key", err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE bites_jobs ADD COLUMN limit_key text`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE bites_jobs_queues DROP COLUMN reason`); err != nil {
		t.Fatal(err)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "bites_jobs_queues") || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("Check after dropping queues.reason = %v, want error naming bites_jobs_queues and reason", err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE bites_jobs_queues ADD COLUMN reason text`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE bites_jobs_periodic DROP COLUMN period`); err != nil {
		t.Fatal(err)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "bites_jobs_periodic") || !strings.Contains(err.Error(), "period") {
		t.Fatalf("Check after dropping periodic.period = %v, want error naming bites_jobs_periodic and period", err)
	}
}

func TestEnqueueWithNotifyBrokerWakesDueJobsOnlyAndFallsBackWhenClosed(t *testing.T) {
	w := newWorld(t)
	broker := notify.New(notify.Options{Config: w.pool.ConnConfig(), Channel: "jobs_" + w.table, Pool: w.pool, Log: slog.New(slog.DiscardHandler)})
	bctx, bcancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = broker.Run(bctx)
	}()
	t.Cleanup(func() {
		bcancel()
		broker.Close()
		<-done
	})
	deadline := time.Now().Add(5 * time.Second)
	for !broker.Ready() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !broker.Ready() {
		t.Fatal("broker did not become ready")
	}
	got := make(chan string, 4)
	unsub := broker.Subscribe("pgjobs:"+w.table, realtime.Subscriber{
		Deliver: func(p []byte) { got <- string(p) },
	})
	defer unsub()

	c := w.client(jobs.Options{Notify: broker, Log: slog.New(slog.DiscardHandler)})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })

	// 1. Delayed job must NOT fire notification.
	if _, err := k.Enqueue(ctx, w.pool, mail{To: "later@example.com"}, jobs.EnqueueOptions{Delay: time.Hour}); err != nil {
		t.Fatal(err)
	}
	// 2. Due job fires notification in the same statement (1 RTT).
	if _, err := k.Enqueue(ctx, w.pool, mail{To: "now@example.com"}, jobs.EnqueueOptions{UniqueKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	// 3. Duplicate UniqueKey must NOT fire a second notification.
	if e, err := k.Enqueue(ctx, w.pool, mail{To: "dup@example.com"}, jobs.EnqueueOptions{UniqueKey: "k1"}); err != nil || !e.Duplicate {
		t.Fatalf("dup = (%+v, %v)", e, err)
	}
	select {
	case q := <-got:
		if q != jobs.DefaultQueue {
			t.Fatalf("got queue %q, want %q", q, jobs.DefaultQueue)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("due job did not deliver notification")
	}
	select {
	case extra := <-got:
		t.Fatalf("unexpected extra notification %q (delayed or duplicate should not notify)", extra)
	case <-time.After(100 * time.Millisecond):
	}

	// 4. Closed broker on pool still stores the job via fallback path without failing Enqueue.
	bcancel()
	broker.Close()
	<-done
	if _, err := k.Enqueue(ctx, w.pool, mail{To: "after-close@example.com"}); err != nil {
		t.Fatalf("Enqueue after broker closed failed on pool: %v", err)
	}
}

func TestRescueUsesTheLeaseIndex(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{Log: slog.New(slog.DiscardHandler)})
	c.Kind("noop", func(context.Context, jobs.Job[int]) error { return nil })
	if _, err := w.pool.Exec(ctx, `INSERT INTO "`+w.table+`" (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at, attempted_at, lease_until, claim)
		SELECT gen_random_uuid(), 'noop', 'default', 'running', '1', 0, 1, 5, now(), now(), now(), now(), now() + interval '1 hour', gen_random_uuid()
		FROM generate_series(1, 2000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, `ANALYZE "`+w.table+`"`); err != nil {
		t.Fatal(err)
	}
	rows, err := w.pool.Query(ctx, `EXPLAIN (COSTS OFF) SELECT id FROM "`+w.table+`" WHERE state = 'running' AND lease_until < now() LIMIT 1000 FOR UPDATE SKIP LOCKED`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, l)
	}
	plan := strings.Join(lines, "\n")
	if !strings.Contains(plan, w.table+"_lease_idx") {
		t.Fatalf("rescue query did not use %s_lease_idx:\n%s", w.table, plan)
	}
}

// analytics is a second database. A pool of pgtest is a schema of its own in the one BITES_PG_URL.
var analytics = pg.NewDatabase("analytics")

func TestAStoreOnThePoolOfASecondDatabaseKeepsItsJobsThereAndTheAppMakesItsTables(t *testing.T) {
	other := pgtest.OpenDatabase(t, analytics)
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
	var stored int
	if err := other.QueryRow(ctx, `SELECT count(*) FROM bites_jobs WHERE id = $1`, [16]byte(e.ID)).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("the second database holds %d of the job (%v), want it", stored, err)
	}
	if _, err := welcome.Enqueue(ctx, pgtest.Open(t), mail{To: "a@b"}); err == nil {
		t.Errorf("Enqueue on a database with none of the Queue's tables was accepted")
	}
}
