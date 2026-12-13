package sqlite

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestAPoolTellsItsObserversEachStatementItsDeclarationVerbRowsAndNumberOfArgumentsAndNeverTheArguments(t *testing.T) {
	t.Parallel()
	var rec recorder
	db := openWith(t, Options{Observers: []Observer{rec.observe}})
	rec.take() // the migration's
	u, err := users.Insert(ctx, db, User{Email: "observed-secret@x", Name: "Obs"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := usersNamed.All(ctx, db, "Obs"); err != nil {
		t.Fatal(err)
	}
	if _, err := findUser.One(ctx, db, int64(-5)); err == nil {
		t.Fatal("found user -5")
	}
	if n, err := deleteUser.Exec(ctx, db, u.ID); err != nil || n != 1 {
		t.Fatalf("delete = %d, %v", n, err)
	}
	rows, err := db.QueryContext(ctx, `SELECT 1`)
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
		{`sqlite.NewTable[sqlite.User]("users").Insert`, "INSERT", 1, 3}, // email, name, age
		{"sqlite.NewQuery[sqlite.User]", "SELECT", 1, 1},
		{"sqlite.NewQuery[sqlite.User]", "SELECT", 0, 1},
		{"sqlite.NewStatement", "DELETE", 1, 1},
		{"", "SELECT", 1, 0},
	} {
		e := ev[i]
		if (c.where == "") != (e.Where == "") || !strings.Contains(e.Where, c.where) || e.Verb != c.verb || e.Rows != c.rows || e.Args != c.args || e.Duration <= 0 {
			t.Errorf("event %d = %+v; want where %q, %s, %d rows, %d arguments and a duration", i, e, c.where, c.verb, c.rows, c.args)
		}
		if strings.Contains(fmt.Sprintf("%+v", e), "observed-secret") {
			t.Errorf("event %d holds an argument: %+v", i, e)
		}
	}
}

func TestAPoolTellsTheObserverOfEveryStatementInATransactionAndNotTheSavepointsOfTx(t *testing.T) {
	t.Parallel()
	var rec recorder
	p := openWith(t, Options{Observers: []Observer{rec.observe}})
	rec.take()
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
		t.Fatalf("events = %+v; want the two counts and not the savepoint sqlite.WithTx made", ev)
	}
}

func TestObserveTellsEachStatementOfADBAndOfATransactionBegunOnItAndKeepsATransactionOne(t *testing.T) {
	t.Parallel()
	db := open(t)
	mustInsertUser(t, db, "dupobs@x", "D")
	var rec recorder
	o := Observe(db, rec.observe)
	err := WithTx(ctx, o, TxOptions{}, func(tx Tx) error {
		if _, err := countUsers.One(ctx, tx); err != nil {
			return err
		}
		return WithTx(ctx, tx, TxOptions{}, func(tx Tx) error {
			_, err := users.Insert(ctx, tx, User{Email: "dupobs@x", Name: "E"})
			return err
		})
	})
	if err == nil {
		t.Fatal("a duplicate was inserted")
	}
	ev := rec.take()
	if len(ev) != 2 || ev[0].Rows != -1 || !strings.Contains(ev[0].Where, "sqlite.NewQuery[int64]") || !strings.HasSuffix(ev[1].Where, ".Insert") {
		t.Fatalf("events = %+v; want the count (rows -1, unknown through Observe) and the insert, and no SAVEPOINT of sqlite.WithTx", ev)
	}
	if n, err := deleteUser.Exec(ctx, o, int64(-1)); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if ev := rec.take(); len(ev) != 1 || ev[0].Rows != 0 || ev[0].Verb != "DELETE" {
		t.Fatalf("an Exec through Observe = %+v; want its rows changed", ev)
	}
	mustPanic(t, "a nil DB", func() { Observe(nil, func(context.Context, Event) {}) }, "observe_test.go:")
	mustPanic(t, "a nil function", func() { Observe(db, nil) }, "observe_test.go:")
}

// A test that changes the default logger does not run in parallel with the others.
func TestAPoolLogsASlowStatementAtWarnOnTheRequestsLoggerWithItsLineAndNeverItsArguments(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	p := openWith(t, Options{SlowQuery: time.Nanosecond})
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	if _, err := usersNamed.All(ctx, p, "slow-secret-name"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ExecContext(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"level=WARN", "sqlite: slow statement", "sqlite.NewQuery[sqlite.User]", "verb=SELECT", "rows=0", "args=1", "duration=", "threshold=1ns", "not declared with sqlite"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "slow-secret-name") {
		t.Errorf("the log holds an argument:\n%s", out)
	}
	if strings.Contains(out, "level=DEBUG") {
		t.Errorf("a statement was logged at Debug on the default logger:\n%s", out)
	}
}

func TestAPoolWithALoggerWritesEveryStatementAtDebugWithSQLitesCodeAndNoValues(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	var mu sync.Mutex
	l := slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p := openWith(t, Options{Log: l, SlowQuery: time.Hour})
	if _, err := countUsers.One(ctx, p); err != nil {
		t.Fatal(err)
	}
	u := User{Email: "debug-dup@secret.example", Name: "x"}
	if _, err := users.Insert(ctx, p, u); err != nil {
		t.Fatal(err)
	}
	if _, err := users.Insert(ctx, p, u); err == nil {
		t.Fatal("a duplicate was inserted")
	}
	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if strings.Contains(out, "secret.example") || strings.Contains(out, "level=WARN") {
		t.Errorf("an argument or the text of an error is in the log, or a fast statement was warned about:\n%s", out)
	}
	for _, want := range []string{"level=DEBUG", "sqlite: statement", "code=2067", "sqlite.NewQuery[int64]"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log lacks %q:\n%s", want, out)
		}
	}
}

type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

func TestAPoolWithObserversStillLogsASlowStatementAndTellsEachObserverInOrder(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	var order []string
	var mu sync.Mutex
	note := func(name string) Observer {
		return func(_ context.Context, e Event) {
			mu.Lock()
			defer mu.Unlock()
			if e.Where != "" {
				order = append(order, name+" "+e.Verb)
			}
		}
	}
	p := openWith(t, Options{SlowQuery: time.Nanosecond, Log: slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, nil)), Observers: []Observer{note("first"), note("second")}})
	if _, err := countUsers.One(ctx, p); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if out := buf.String(); !strings.Contains(out, "sqlite: slow statement") {
		t.Errorf("the slow statement was not logged with Observers set, which they must not replace:\n%s", out)
	}
	if !slices.Equal(order, []string{"first SELECT", "second SELECT"}) {
		t.Errorf("the Observers were told %q, want each once in the order given", order)
	}
}

func TestAnErrorThatClosingTheRowsGivesIsInTheStatementsEvent(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var events []Event
	db := openWith(t, Options{BusyTimeout: time.Second, Observers: []Observer{func(_ context.Context, e Event) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}}})
	if _, err := db.ExecContext(ctx, `CREATE TABLE later (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users (id) DEFERRABLE INITIALLY DEFERRED) STRICT`); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	events = nil
	mu.Unlock()
	rows, err := db.QueryContext(ctx, `INSERT INTO later (user_id) VALUES (99) RETURNING id`)
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	// Autocommit commits, and finds the foreign key broken, when the statement is closed.
	if err := rows.Close(); err == nil {
		t.Fatal("the insert of a user that does not exist committed")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 1 || events[0].Err == nil {
		t.Fatalf("events = %+v; want one with the error", events)
	}
}
