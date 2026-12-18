package pg

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
)

type recorder struct {
	mu sync.Mutex
	ev []Event
}

func (r *recorder) observe(_ context.Context, e Event) {
	r.mu.Lock()
	r.ev = append(r.ev, e)
	r.mu.Unlock()
}

func (r *recorder) take() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.ev
	r.ev = nil
	return out
}

func TestObserveTellsEachStatementItsDeclarationVerbRowsAndNumberOfArgumentsAndNeverTheArguments(t *testing.T) {
	t.Parallel()
	db := begin(t)
	var rec recorder
	o := Observe(db, rec.observe)
	if _, ok := o.(pgx.Tx); !ok {
		t.Fatal("the observed transaction is no longer a pgx.Tx, so pg.WithTx would begin a transaction in it and the row lock check would refuse it")
	}
	u, err := users.Insert(ctx, o, User{Email: "observed-secret@x", Name: "Obs"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := usersNamed.All(ctx, o, "Obs"); err != nil {
		t.Fatal(err)
	}
	if _, err := findUser.One(ctx, o, int64(-5)); err == nil {
		t.Fatal("found user -5")
	}
	if n, err := deleteUser.Exec(ctx, o, u.ID); err != nil || n != 1 {
		t.Fatalf("delete = %d, %v", n, err)
	}
	rows, err := o.Query(ctx, `SELECT 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	rows.Close()
	ev := rec.take()
	if len(ev) != 5 {
		t.Fatalf("%d events, want 5: %+v", len(ev), ev)
	}
	for i, c := range []struct {
		where, verb string
		rows        int64
		args        int
	}{
		{`pg.NewTable[pg.User]("users").Insert`, "INSERT", 1, 5 - 2},
		{"pg.NewQuery[pg.User]", "SELECT", 1, 1},
		{"pg.NewQuery[pg.User]", "SELECT", 0, 1},
		{"pg.NewStatement", "DELETE", 1, 1},
		{"", "SELECT", 1, 0},
	} {
		e := ev[i]
		if (c.where == "") != (e.Where == "") || !strings.Contains(e.Where, c.where) || e.Verb != c.verb || e.Rows != c.rows || e.Args != c.args || e.Duration <= 0 {
			t.Errorf("event %d = %+v; want where %q, %s, %d rows, %d arguments and a duration", i, e, c.where, c.verb, c.rows, c.args)
		}
		if c.where != "" && !strings.Contains(e.Where, "observe_test.go") && !strings.Contains(e.Where, "pg_test.go") {
			t.Errorf("event %d names %q, not the file that declared it", i, e.Where)
		}
		if strings.Contains(fmt.Sprintf("%+v", e), "observed-secret") {
			t.Errorf("event %d holds an argument: %+v", i, e)
		}
	}
	if ev[3].Where == "" || ev[4].Where != "" {
		t.Errorf("a declared statement is named and a raw one is not: %q, %q", ev[3].Where, ev[4].Where)
	}
}

func TestObserveReportsAFailedStatementWithItsErrorAndZeroRowsAndSkipsTheSavepointsOfTx(t *testing.T) {
	t.Parallel()
	db := begin(t)
	mustInsertUser(t, db, "dupobs@x", "D")
	var rec recorder
	o := Observe(db, rec.observe)
	err := WithTx(ctx, o, TxOptions{}, func(tx Tx) error {
		_, err := users.Insert(ctx, tx, User{Email: "dupobs@x", Name: "E"})
		return err
	})
	if err == nil {
		t.Fatal("a duplicate was inserted")
	}
	ev := rec.take()
	if len(ev) != 1 || ev[0].Err == nil || ev[0].Rows != 0 || !strings.HasSuffix(ev[0].Where, ".Insert") {
		t.Fatalf("events = %+v; want the one failed insert and no SAVEPOINT or ROLLBACK TO of pg.WithTx", ev)
	}
}

func TestObserveOfAPoolKeepsBeginningTransactionsWithOptionsAndRefusingARowLockOutsideOne(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	t.Parallel()
	var rec recorder
	o := Observe(pool, rec.observe)
	err := WithTx(ctx, o, TxOptions{ReadOnly: true, Isolation: Serializable}, func(tx Tx) error {
		_, err := countUsers.One(ctx, tx)
		return err
	})
	if err != nil {
		t.Fatalf("a read-only transaction on an observed pool: %v", err)
	}
	if len(rec.take()) != 1 {
		t.Fatal("the statement of the transaction begun on an observed pool was not observed")
	}
	_, err = lockAccount.One(ctx, o, int64(1))
	mustContain(t, err, "row lock", "pg.WithTx")
}

func TestObserveRefusesANilDBOrFunctionNamingTheLine(t *testing.T) {
	t.Parallel()
	for _, f := range []func(){func() { Observe(nil, func(context.Context, Event) {}) }, func() { Observe(pool, nil) }} {
		func() {
			defer func() {
				p := recover()
				if p == nil || !strings.Contains(fmt.Sprint(p), "observe_test.go:") {
					t.Errorf("panic = %v; want one naming the line", p)
				}
			}()
			f()
		}()
	}
}

// poolFor opens a pool on the test schema with opts.
func poolFor(t *testing.T, opts Options) DB {
	t.Helper()
	if noDB != "" {
		t.Skip(noDB)
	}
	p := Open(bites.NewSecret(os.Getenv("BITES_PG_URL")+"?search_path="+schema), opts)
	t.Cleanup(func() { p.Close() })
	return p
}

// A test that changes the default logger does not run in parallel with the others.
func TestAPoolLogsASlowStatementAtWarnOnTheRequestsLoggerWithItsLineAndNeverItsArguments(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	p := poolFor(t, Options{SlowQuery: time.Nanosecond})
	if _, err := usersNamed.All(ctx, p, "slow-secret-name"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"level=WARN", "pg: slow statement", "pg.NewQuery[pg.User]", "verb=SELECT", "rows=0", "args=1", "duration=", "threshold=1ns", "not declared with pg"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "slow-secret-name") {
		t.Errorf("the log holds an argument:\n%s", out)
	}
	if strings.Contains(out, "level=DEBUG") {
		t.Errorf("a statement was logged at Debug on the default logger, which costs an allocation each: give Options.Log for that:\n%s", out)
	}
}

func TestAPoolWithALoggerWritesEveryStatementAtDebugAndASlowOneAtWarnAndNoSQLStateValues(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p := poolFor(t, Options{Log: l, SlowQuery: time.Hour})
	if _, err := countUsers.One(ctx, p); err != nil {
		t.Fatal(err)
	}
	u := User{Email: "debug-dup@secret.example", Name: "x"}
	if _, err := users.Insert(ctx, p, u); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM users WHERE email = 'debug-dup@secret.example'`) })
	if _, err := users.Insert(ctx, p, u); err == nil {
		t.Fatal("a duplicate was inserted")
	}
	out := buf.String()
	if strings.Contains(out, "secret.example") || strings.Contains(out, "level=WARN") {
		t.Errorf("an argument or the text of an error is in the log, or a fast statement was warned about:\n%s", out)
	}
	for _, want := range []string{"level=DEBUG", "pg: statement", "sqlstate=23505", "pg.NewQuery[int64]"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log lacks %q:\n%s", want, out)
		}
	}
}

func TestAPoolTellsTheObserverOfEveryStatementInATransactionToo(t *testing.T) {
	var rec recorder
	p := poolFor(t, Options{Observers: []Observer{rec.observe}})
	err := WithTx(ctx, p, TxOptions{}, func(tx Tx) error {
		_, err := countUsers.One(ctx, tx)
		if err != nil {
			return err
		}
		return WithTx(ctx, tx, TxOptions{}, func(tx Tx) error { _, err := countUsers.One(ctx, tx); return err })
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := rec.take()
	if len(ev) != 2 || ev[0].Where == "" || ev[1].Rows != 1 {
		t.Fatalf("events = %+v; want the two counts and not the savepoint pg.WithTx made", ev)
	}
}

func TestOpenRefusesANilObserverNamingTheLineAndInstallsNoTracerWhenNoneIsWanted(t *testing.T) {
	t.Parallel()
	obs := func(context.Context, Event) {}
	func() {
		defer func() {
			p := recover()
			err, _ := p.(error)
			mustContain(t, err, "observe_test.go:", "pg.Open", "Options.Observers[1] is nil")
		}()
		Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), Options{Observers: []Observer{obs, nil}})
	}()
	for _, c := range []struct {
		o      Options
		tracer bool
	}{{Options{}, true}, {Options{SlowQuery: -1}, false}, {Options{SlowQuery: -1, Log: slog.Default()}, true}, {Options{Observers: []Observer{obs}}, true}, {Options{SlowQuery: -1, Observers: []Observer{obs}}, true}, {Options{SlowQuery: -1, Observers: []Observer{}}, false}} {
		p := Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), c.o)
		if got := p.ConnConfig().Tracer != nil; got != c.tracer {
			t.Errorf("Options %+v: tracer installed = %v, want %v", c.o, got, c.tracer)
		}
		p.Close()
	}
}

func TestAPoolWithObserversStillLogsASlowStatementAndTellsEachObserverInOrder(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	var buf bytes.Buffer
	var order []string
	var mu sync.Mutex
	note := func(name string) Observer {
		return func(_ context.Context, e Event) {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, name+" "+e.Verb)
		}
	}
	p := poolFor(t, Options{SlowQuery: time.Nanosecond, Log: slog.New(slog.NewTextHandler(&buf, nil)), Observers: []Observer{note("first"), note("second")}})
	if _, err := countUsers.One(ctx, p); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "pg: slow statement") {
		t.Errorf("the slow statement was not logged with Observers set, which they must not replace:\n%s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(order, []string{"first SELECT", "second SELECT"}) {
		t.Errorf("the Observers were told %q, want each once in the order given", order)
	}
}

// ADR 0099, Seeing the statements: what observing costs, measured with a statement of one row
// through the pool, so every number includes pgx's own.
func TestTheAllocationsOfObservingAStatementStayWhereTheADRStatesThem(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	if noDB != "" {
		t.Skip(noDB)
	}
	var seeded User
	{
		u, err := users.Insert(ctx, pool, User{Email: "observe-allocs@x", Name: "alloc-observe"})
		if err != nil {
			t.Fatal(err)
		}
		seeded = u
		t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, u.ID) })
	}
	measure := func(db DB) float64 {
		return testing.AllocsPerRun(100, func() {
			if _, err := findUser.One(ctx, db, seeded.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
	bare := poolFor(t, Options{SlowQuery: -1})
	logged := poolFor(t, Options{})
	var n int
	counted := Observe(bare, func(context.Context, Event) { n++ })
	var m int
	both := poolFor(t, Options{Observers: []Observer{func(context.Context, Event) { m++ }}})
	base, withLog, wrapped, withBoth := measure(bare), measure(logged), measure(counted), measure(both)
	raw := measure(pool) // the pgxpool.Pool the Pool is made over
	t.Logf("One through the pool: %.0f allocations with nothing observing, %.0f with the default log of Open (nothing slow), %.0f with the log and one of Options.Observers, %.0f through Observe, %.0f through pgx's own pool", base, withLog, withBoth, wrapped, raw)
	if d := base - raw; d > 1 {
		t.Errorf("a *pg.Pool adds %.0f allocations to a statement over the *pgxpool.Pool it wraps, more than the 1 that pgx's own count varies by between runs: its methods forward and must add none", d)
	}
	if d := withLog - base; d > 1 {
		t.Errorf("the default log of Open adds %.0f allocations to a statement, more than the 1 ADR 0099 states: say the new number and why in the ADR, then raise the bound", d)
	}
	if d := wrapped - base; d > 1 {
		t.Errorf("Observe adds %.0f allocations to a statement, more than the 1 ADR 0099 states: say the new number and why in the ADR, then raise the bound", d)
	}
	if d := withBoth - withLog; d > 0 {
		t.Errorf("an Observer of Options.Observers beside the default log adds %.0f allocations to a statement, more than the 0 ADR 0099 states: say the new number and why in the ADR, then raise the bound", d)
	}
	if n == 0 || m == 0 {
		t.Error("Observe or Options.Observers told its function of nothing")
	}
}

func TestAnObserverThatRunsAStatementOnAnotherObservedPoolDoesNotMakeThatPoolReportIt(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	url := bites.NewSecret(os.Getenv("BITES_PG_URL"))
	var rec recorder
	b := Open(url, Options{Observers: []Observer{rec.observe}})
	defer b.Close()
	var told int
	a := Open(url, Options{Observers: []Observer{func(ctx context.Context, _ Event) {
		told++
		// begin and rollback are the framework's own, so b reports neither, and the context it is
		// given holds a's record of the statement, which b must not take for its own.
		tx, err := b.Begin(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		tx.Rollback(ctx)
	}}})
	defer a.Close()
	for range 3 {
		if _, err := a.Exec(ctx, `SELECT 1`); err != nil {
			t.Fatal(err)
		}
	}
	if ev := rec.take(); told != 3 || len(ev) != 0 {
		t.Fatalf("a told %d, b reported %+v; want 3 and nothing", told, ev)
	}
}

func TestRowsReadToTheEndAreReportedWithoutAClose(t *testing.T) {
	t.Parallel()
	db := begin(t)
	var rec recorder
	rows, err := Observe(db, rec.observe).Query(ctx, `SELECT generate_series(1, 3)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	if ev := rec.take(); len(ev) != 1 || ev[0].Rows != 3 {
		t.Fatalf("events after the last row = %+v; want one of 3 rows", ev)
	}
	rows.Close()
	if ev := rec.take(); len(ev) != 0 {
		t.Fatalf("Close reported the rows again: %+v", ev)
	}
}

func TestAStatementThatOnlyStartsWithBeginIsNotTakenForTheFrameworks(t *testing.T) {
	for sql, want := range map[string]bool{
		"begin":                              true,
		"begin isolation level serializable": true,
		"begin; DELETE FROM users":           false,
		"beginners()":                        false,
	} {
		if got := ours(sql); got != want {
			t.Errorf("ours(%q) = %v; want %v", sql, got, want)
		}
	}
}
