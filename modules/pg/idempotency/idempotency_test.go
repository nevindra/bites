package idempotency_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/modules/pg"
	pgidempotency "github.com/nevindra/bites/modules/pg/idempotency"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

var ctx = context.Background()

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// newStore returns a Store on a schema of its own to the test (pgtest.Open: dropped at the end),
// with its table made.
func newStore(t testing.TB, o pgidempotency.Options) (*pgidempotency.Store, *pg.Pool) {
	t.Helper()
	pool := pgtest.Open(t)
	if o.Log == nil {
		o.Log = quiet
	}
	st := pgidempotency.NewWith(pool, o)
	pgtest.Migrate(t, pool, st.Migrations())
	return st, pool
}

// secondInstance is a pool of its own on the schema of pool, as another instance of the
// application has.
func secondInstance(t *testing.T, pool *pg.Pool) *pg.Pool {
	t.Helper()
	other := pg.Open(bites.NewSecret(pool.ConnConfig().ConnString()), pg.Options{})
	t.Cleanup(func() { other.Close() })
	return other
}

func rows(t *testing.T, pool *pg.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// clockCtx is a context whose bites.Now is a bitetest.Clock, as a request's is in an app built
// with that Clock.
func clockCtx(t *testing.T) (context.Context, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	got := make(chan context.Context, 1)
	app := bites.New(bites.Options{Clock: clk, Logger: quiet})
	app.Manage(bites.Service{Name: "test-clock", Start: func(ctx context.Context) error {
		got <- ctx
		return nil
	}})
	bitetest.New(t, app)
	select {
	case c := <-got:
		return c, clk
	case <-time.After(5 * time.Second):
		t.Fatal("the app that carries the test's clock did not start in 5s")
		return nil, nil
	}
}

func TestTheStoreKeepsTheContractOfEveryIdempotencyStore(t *testing.T) {
	bitetest.TestIdempotencyStore(t, func(t *testing.T) idempotency.Store {
		st, _ := newStore(t, pgidempotency.Options{})
		return st
	})
}

func TestNewRefusesWhatCannotWork(t *testing.T) {
	check := func(want string, f func()) {
		t.Helper()
		defer func() {
			msg := fmt.Sprint(recover())
			if !strings.Contains(msg, want) || !strings.Contains(msg, "registered at idempotency_test.go:") {
				t.Errorf("panic = %q; want it to contain %q and the line", msg, want)
			}
		}()
		f()
	}
	check("pg/idempotency.New: db is nil: give the application's pool", func() { pgidempotency.New(nil) })
	var typedNil *pg.Pool
	check("pg/idempotency.New: db is nil", func() { pgidempotency.New(typedNil) })
	pool := pg.Open(bites.NewSecret("postgres://u@127.0.0.1:1/x"), pg.Options{}) // lazy: connects nothing
	defer pool.Close()
	check(`pg/idempotency.NewWith: Table "a-b" is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most 50 bytes, or leave it empty for "bites_idempotency"`, func() { pgidempotency.NewWith(pool, pgidempotency.Options{Table: "a-b"}) })
	check("pg/idempotency.NewWith: SweepEvery is -1s, which is not a time", func() { pgidempotency.NewWith(pool, pgidempotency.Options{SweepEvery: -time.Second}) })
}

func TestTwoInstancesOnOneTableNeverBothClaimAKeyAndEachReadsTheAnswerTheOtherKept(t *testing.T) {
	a, pool := newStore(t, pgidempotency.Options{})
	b := pgidempotency.NewWith(secondInstance(t, pool), pgidempotency.Options{Log: quiet})
	c, _ := clockCtx(t)
	answer := idempotency.Answer{Status: 201, ContentType: "application/json", Headers: []idempotency.Header{{Name: "Location", Value: "/pay/1"}}, Body: []byte(`{"id":1}`)}
	for round := range 40 {
		key := fmt.Sprintf("k%d", round)
		var wg sync.WaitGroup
		got := make([]idempotency.Entry, 2)
		for i, s := range []idempotency.Store{a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				e, err := s.Claim(c, idempotency.Claim{Key: key, Fingerprint: "fp", Token: idempotency.Token{0: byte(i + 1)}, InFlight: time.Minute})
				if err != nil {
					t.Error(err)
				}
				got[i] = e
			}()
		}
		wg.Wait()
		if n := btoi(got[0].State == idempotency.Claimed) + btoi(got[1].State == idempotency.Claimed); n != 1 {
			t.Fatalf("round %d: %d instances claimed the key (%v, %v); want exactly one", round, n, got[0].State, got[1].State)
		}
	}
	if err := a.Complete(c, idempotency.Completion{Key: "k0", Fingerprint: "fp", Answer: answer, TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	e, err := b.Claim(c, idempotency.Claim{Key: "k0", Fingerprint: "fp", Token: idempotency.Token{0: 9}, InFlight: time.Minute})
	if err != nil || e.State != idempotency.Done || e.Answer.Status != 201 || string(e.Answer.Body) != `{"id":1}` || len(e.Answer.Headers) != 1 {
		t.Fatalf("the other instance's Claim = %+v, %v; want Done with the answer the first kept", e, err)
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestAnAnswerWithNoHeadersAndAnEmptyBodyComesBackAsItWasKept(t *testing.T) {
	st, _ := newStore(t, pgidempotency.Options{})
	c, _ := clockCtx(t)
	for i, a := range []idempotency.Answer{
		{Status: 204},
		{Status: 200, ContentType: "text/plain", Headers: []idempotency.Header{}, Body: []byte{}},
		{Status: 303, Headers: []idempotency.Header{{Name: "Location", Value: "/x"}, {Name: "X-Empty", Value: ""}}},
	} {
		key := fmt.Sprintf("k%d", i)
		if err := st.Complete(c, idempotency.Completion{Key: key, Fingerprint: "fp", Answer: a, TTL: time.Hour}); err != nil {
			t.Fatal(err)
		}
		e, err := st.Claim(c, idempotency.Claim{Key: key, Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprintf("%#v", e.Answer) != fmt.Sprintf("%#v", a) {
			t.Errorf("answer %d came back as %#v; want %#v", i, e.Answer, a)
		}
	}
}

// Text columns refuse a NUL byte and bytes that are not UTF-8, which would fail Complete after the
// handler ran and release the claim, so that a retry ran it again.
func TestAnAnswerWhoseContentTypeAndHeadersAreNotTextIsKeptAsItWasWritten(t *testing.T) {
	st, _ := newStore(t, pgidempotency.Options{})
	c, _ := clockCtx(t)
	a := idempotency.Answer{
		Status:      200,
		ContentType: "text/plain; a=\x00\xff",
		Headers:     []idempotency.Header{{Name: "X-Bin", Value: "\x00\x01\xfe\xff"}, {Name: "X-\xc3\x28", Value: ""}},
		Body:        []byte{0, 255},
	}
	if err := st.Complete(c, idempotency.Completion{Key: "k", Fingerprint: "fp", Answer: a, TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	e, err := st.Claim(c, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if e.State != idempotency.Done || fmt.Sprintf("%#v", e.Answer) != fmt.Sprintf("%#v", a) {
		t.Fatalf("came back as %v %#v; want %#v", e.State, e.Answer, a)
	}
}

// Version 2 rewrites the rows version 1 wrote, so an upgrade loses no claim and no answer.
func TestTheAnswersAndClaimsOfATableAtVersionOneAreKeptByVersionTwo(t *testing.T) {
	pool := pgtest.Open(t)
	st := pgidempotency.New(pool)
	set := st.Migrations()
	old := set
	old.Migrations = set.Migrations[:1]
	pgtest.Migrate(t, pool, old)
	c, clk := clockCtx(t)
	end := clk.Now().Add(time.Hour).UnixMicro()
	for i, headers := range [][]string{{"Location", "/pay/1", "X-Name", "Zoë", "X-Empty", ""}, {}, nil} {
		sum := sha256.Sum256(fmt.Appendf(nil, "k%d", i))
		if _, err := pool.Exec(ctx, `INSERT INTO bites_idempotency (key, fingerprint, expires, status, content_type, headers, body) VALUES ($1, 'fp', $2, 201, 'text/plain; charset=utf-8', $3, 'ok')`, sum[:], end, headers); err != nil {
			t.Fatal(err)
		}
	}
	claim := sha256.Sum256([]byte("running"))
	if _, err := pool.Exec(ctx, `INSERT INTO bites_idempotency (key, fingerprint, token, expires) VALUES ($1, 'fp', '\x01', $2)`, claim[:], end); err != nil {
		t.Fatal(err)
	}
	pgtest.Migrate(t, pool, set)
	if err := st.Check(c); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{
		`[]idempotency.Header{idempotency.Header{Name:"Location", Value:"/pay/1"}, idempotency.Header{Name:"X-Name", Value:"Zoë"}, idempotency.Header{Name:"X-Empty", Value:""}}`,
		`[]idempotency.Header{}`,
		`[]idempotency.Header(nil)`,
	} {
		e, err := st.Claim(c, idempotency.Claim{Key: fmt.Sprintf("k%d", i), Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
		if err != nil || e.State != idempotency.Done {
			t.Fatalf("k%d: %+v, %v", i, e, err)
		}
		if got := fmt.Sprintf("%#v", e.Answer.Headers); got != want || e.Answer.ContentType != "text/plain; charset=utf-8" || string(e.Answer.Body) != "ok" || e.Answer.Status != 201 {
			t.Errorf("k%d came back as %#v with headers %s; want %s", i, e.Answer, got, want)
		}
	}
	e, err := st.Claim(c, idempotency.Claim{Key: "running", Fingerprint: "fp", Token: idempotency.Token{0: 2}, InFlight: time.Minute})
	if err != nil || e.State != idempotency.Running {
		t.Fatalf("a claim made before the upgrade = %+v, %v; want Running", e, err)
	}
}

func TestATimeUnderAMicrosecondIsOneAndNotNone(t *testing.T) {
	st, pool := newStore(t, pgidempotency.Options{})
	c, _ := clockCtx(t)
	if _, err := st.Claim(c, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: 100 * time.Nanosecond}); err != nil {
		t.Fatal(err)
	}
	e, err := st.Claim(c, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 2}, InFlight: time.Minute})
	if err != nil || e.State != idempotency.Running {
		t.Fatalf("a claim for 100ns, asked again at the same time = %+v, %v; want Running", e, err)
	}
	if err := st.Complete(c, idempotency.Completion{Key: "k2", Fingerprint: "fp", TTL: time.Nanosecond}); err != nil {
		t.Fatal(err)
	}
	var left int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM bites_idempotency WHERE expires > $1`, bites.Now(c).UnixMicro()).Scan(&left); err != nil || left != 2 {
		t.Fatalf("%d rows outlive the moment they were made, %v; want 2", left, err)
	}
}

// vanishing is a pg.DB whose INSERT claims nothing and whose read finds no live row: what a key
// claimed and released in a loop looks like. It notes the end each INSERT asked for.
type vanishing struct {
	pg.DB
	ends *[]int64
	tick func()
}

func (v vanishing) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	*v.ends = append(*v.ends, args[3].(int64))
	v.tick()
	return pgconn.NewCommandTag("INSERT 0 0"), nil
}

func (v vanishing) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	return v.DB.QueryRow(ctx, "SELECT 1 WHERE false")
}

func TestAClaimTriedAgainEndsInFlightAfterTheTryAndGivesUpAfterThree(t *testing.T) {
	c, clk := clockCtx(t)
	var ends []int64
	st := pgidempotency.New(vanishing{DB: pgtest.Open(t), ends: &ends, tick: func() { clk.Advance(time.Second) }})
	_, err := st.Claim(c, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
	if err == nil || !strings.Contains(err.Error(), "3 times") {
		t.Fatalf("Claim = %v; want the error after 3 tries", err)
	}
	if len(ends) != 3 || ends[1]-ends[0] != time.Second.Microseconds() || ends[2]-ends[1] != time.Second.Microseconds() {
		t.Fatalf("the ends asked for were %v; want each one InFlight after its own try", ends)
	}
}

func TestCheckRefusesAStoreWhoseTableIsNotInTheCurrentSchema(t *testing.T) {
	st, pool := newStore(t, pgidempotency.Options{})
	if _, err := pool.Exec(ctx, `DROP TABLE bites_idempotency`); err != nil {
		t.Fatal(err)
	}
	if err := st.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/idempotency: the table bites_idempotency is not in the schema") {
		t.Fatalf("Check = %v", err)
	}
}

func TestTheKeyIsStoredOnlyAsItsHash(t *testing.T) {
	st, pool := newStore(t, pgidempotency.Options{})
	c, _ := clockCtx(t)
	if _, err := st.Claim(c, idempotency.Claim{Key: "the-clients-key", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM "bites_idempotency" WHERE octet_length(key) = 32 AND position('the-clients-key'::bytea in key) = 0`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows with a 32-byte key that is not the key itself: %d, %v; want 1", n, err)
	}
}

func TestATimeThatIsNotPositiveIsAnErrorAndWritesNothing(t *testing.T) {
	st, pool := newStore(t, pgidempotency.Options{})
	c, _ := clockCtx(t)
	if _, err := st.Claim(c, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}}); err == nil || !strings.Contains(err.Error(), "pg/idempotency: InFlight is 0s: an entry must live a positive time") {
		t.Fatalf("Claim with no InFlight = %v", err)
	}
	if err := st.Complete(c, idempotency.Completion{Key: "k", Fingerprint: "fp", TTL: -time.Second}); err == nil || !strings.Contains(err.Error(), "pg/idempotency: TTL is -1s") {
		t.Fatalf("Complete with a negative TTL = %v", err)
	}
	if got := rows(t, pool, pgidempotency.DefaultTable); got != 0 {
		t.Fatalf("%d rows; want none", got)
	}
}

func TestTheSweepDeletesEndedRowsOnTheAppClockAndKeepsLiveOnes(t *testing.T) {
	st, pool := newStore(t, pgidempotency.Options{})
	c, clk := clockCtx(t)
	st.Claim(c, idempotency.Claim{Key: "claim", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Second})
	st.Complete(c, idempotency.Completion{Key: "answer", Fingerprint: "fp", Answer: idempotency.Answer{Status: 200}, TTL: time.Hour})
	clk.Advance(time.Minute)
	if n, err := st.Sweep(c); err != nil || n != 1 {
		t.Fatalf("Sweep = (%d, %v); want the one claim that ended deleted", n, err)
	}
	if got := rows(t, pool, pgidempotency.DefaultTable); got != 1 {
		t.Fatalf("%d rows after the sweep; want the answer that has not ended", got)
	}
}

func TestRunSweepsEverySweepEveryOnTheAppClockUntilItsContextEndsAndRefusesASecondRun(t *testing.T) {
	st, pool := newStore(t, pgidempotency.Options{SweepEvery: time.Minute})
	c, clk := clockCtx(t)
	st.Complete(c, idempotency.Completion{Key: "old", Fingerprint: "fp", Answer: idempotency.Answer{Status: 200}, TTL: time.Second})
	st.Complete(c, idempotency.Completion{Key: "fresh", Fingerprint: "fp", Answer: idempotency.Answer{Status: 200}, TTL: 24 * time.Hour})
	run, cancel := context.WithCancel(c)
	done := make(chan error, 1)
	go func() { done <- st.Run(run) }()
	deadline := time.Now().Add(5 * time.Second)
	for rows(t, pool, pgidempotency.DefaultTable) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("Run did not delete the ended row after SweepEvery passed on the app's clock")
		}
		clk.Advance(time.Minute)
		time.Sleep(10 * time.Millisecond)
	}
	if err := st.Run(c); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("a second Run = %v; want it refused, saying the Store is already running", err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run after its ctx ended = %v; want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its ctx ended")
	}
}

func TestCheckRefusesATableBehindItsMigrationsAndSaysToGiveTheStoreToManage(t *testing.T) {
	pool := pgtest.Open(t)
	st := pgidempotency.NewWith(pool, pgidempotency.Options{Table: fmt.Sprintf("t_behind_%d", os.Getpid())})
	err := st.Check(ctx)
	if err == nil {
		t.Fatal("Check passed on a database without its table")
	}
	for _, want := range []string{`set "pgidempotency/t_behind_`, "are at version 0", "needs version 2", "give the set to app.Manage beside the database pool"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
}

func TestCheckPassesOnATableMigratedToItsVersion(t *testing.T) {
	st, _ := newStore(t, pgidempotency.Options{})
	if err := st.Check(ctx); err != nil {
		t.Fatalf("Check after the migration = %v", err)
	}
}

func TestTheStoreIsNamedByItsTable(t *testing.T) {
	pool := pg.Open(bites.NewSecret("postgres://u@127.0.0.1:1/none"), pg.Options{})
	defer pool.Close()
	if got := pgidempotency.New(pool).ComponentName(); got != "pgidempotency/bites_idempotency" {
		t.Fatalf("the default table's Store is named %q", got)
	}
	if got := pgidempotency.NewWith(pool, pgidempotency.Options{Table: "t_a"}).ComponentName(); got != "pgidempotency/t_a" {
		t.Fatalf("the Store of t_a is named %q", got)
	}
}

func TestAStoreNeverGivenToManageFailsItsFirstUseSayingToGiveItToManage(t *testing.T) {
	pool := pgtest.Open(t)
	st := pgidempotency.New(pool) // no pgtest.Migrate: nothing made the table
	c, _ := clockCtx(t)
	_, err := st.Claim(c, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
	if err == nil || !strings.Contains(err.Error(), "pg/idempotency: claim:") || !strings.Contains(err.Error(), "give the Store to app.Manage beside the pool, as app.Manage(db, store)") {
		t.Fatalf("%v", err)
	}
}

// failing is a pg.DB whose every statement fails with err, as a database out of disk space does.
type failing struct {
	pg.DB
	err error
}

func (f failing) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, f.err
}

func TestADatabaseOutOfDiskSpaceIsAStoreThatIsFullSoTheMiddlewareAnswers503(t *testing.T) {
	st := pgidempotency.New(failing{err: &pgconn.PgError{Code: "53100", Message: "could not extend file"}})
	c, _ := clockCtx(t)
	_, err := st.Claim(c, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
	if !errors.Is(err, idempotency.ErrStoreFull) || !strings.Contains(err.Error(), "could not extend file") {
		t.Fatalf("Claim on a full disk = %v; want an error matching idempotency.ErrStoreFull that keeps what Postgres said", err)
	}
	st = pgidempotency.New(failing{err: &pgconn.PgError{Code: "57P01", Message: "terminating connection"}})
	if _, err := st.Claim(c, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute}); errors.Is(err, idempotency.ErrStoreFull) {
		t.Fatalf("Claim on a dropped connection = %v; want an error that is not ErrStoreFull, which is a 500", err)
	}
}

func TestTheMiddlewareOnTwoAppsSharingTheStoreRunsTheHandlerOnceAndReplaysOnTheOther(t *testing.T) {
	st, pool := newStore(t, pgidempotency.Options{})
	other := pgidempotency.NewWith(secondInstance(t, pool), pgidempotency.Options{Log: quiet})
	type in struct{ Body struct{ Amount int } }
	type out struct{ Charged int }
	var mu sync.Mutex
	runs := 0
	pay := func(_ context.Context, i in) (bites.Created[out], error) {
		mu.Lock()
		defer mu.Unlock()
		runs++
		return bites.Created[out]{Body: out{Charged: i.Body.Amount}, Location: "/payments/1"}, nil
	}
	clients := make([]*bitetest.Client, 2)
	for i, s := range []idempotency.Store{st, other} {
		app := bites.New(bites.Options{Logger: quiet})
		app.Public().Post("/payments", pay, bites.Use(idempotency.New(idempotency.Options{Required: true, Store: s})))
		clients[i] = bitetest.New(t, app)
	}
	req := bitetest.Request{Method: "POST", Target: "/payments", Body: []byte(`{"amount":5}`), Header: map[string][]string{"Content-Type": {"application/json"}, "Idempotency-Key": {"pay-1"}}}
	first := clients[0].Do(req)
	first.Expect(201)
	again := clients[1].Do(req)
	again.Expect(201)
	if again.Get("Idempotent-Replayed") != "true" || string(again.Body) != string(first.Body) || again.Get("Location") != "/payments/1" {
		t.Fatalf("the other instance answered %d %q replayed=%q; want the first answer replayed", again.Status, again.Body, again.Get("Idempotent-Replayed"))
	}
	if runs != 1 {
		t.Fatalf("the handler ran %d times; want once across both instances", runs)
	}
}

// BenchmarkClaim is one Claim of a new key (one INSERT and its commit) against a Postgres on this
// machine; BenchmarkClaimDone one of a key that holds an answer (the INSERT that writes nothing and
// the SELECT); BenchmarkComplete one Complete of a 200-byte answer with two headers.
func BenchmarkClaim(b *testing.B) {
	st, _ := newStore(b, pgidempotency.Options{})
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		st.Claim(ctx, idempotency.Claim{Key: fmt.Sprint("k", i), Fingerprint: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
	}
}

var benchAnswer = idempotency.Answer{Status: 201, ContentType: "application/json", Headers: []idempotency.Header{{Name: "Location", Value: "/payments/1"}, {Name: "X-Request-Id", Value: "abc"}}, Body: []byte(strings.Repeat("x", 200))}

func BenchmarkClaimDone(b *testing.B) {
	st, _ := newStore(b, pgidempotency.Options{})
	st.Complete(ctx, idempotency.Completion{Key: "k", Fingerprint: "fp", Answer: benchAnswer, TTL: time.Hour})
	b.ReportAllocs()
	for b.Loop() {
		st.Claim(ctx, idempotency.Claim{Key: "k", Fingerprint: "fp", Token: idempotency.Token{0: 1}, InFlight: time.Minute})
	}
}

func BenchmarkComplete(b *testing.B) {
	st, _ := newStore(b, pgidempotency.Options{})
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		st.Complete(ctx, idempotency.Completion{Key: fmt.Sprint("k", i), Fingerprint: "fp", Answer: benchAnswer, TTL: time.Hour})
	}
}

func TestPackageMigrationsMatchesStoreMigrationsAndRefusesInvalidTable(t *testing.T) {
	pool := pg.Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), pg.Options{})
	defer pool.Close()

	def := pgidempotency.Migrations()
	wantDef := pgidempotency.New(pool).Migrations()
	if def.Name != wantDef.Name || len(def.Migrations) != len(wantDef.Migrations) {
		t.Fatalf("Migrations() = %+v, want %+v", def, wantDef)
	}
	for i := range def.Migrations {
		if def.Migrations[i] != wantDef.Migrations[i] {
			t.Fatalf("migration %d mismatch", i)
		}
	}
	custom := pgidempotency.Migrations("custom_idem")
	wantCustom := pgidempotency.NewWith(pool, pgidempotency.Options{Table: "custom_idem"}).Migrations()
	if custom.Name != wantCustom.Name || len(custom.Migrations) != len(wantCustom.Migrations) {
		t.Fatalf("Migrations(\"custom_idem\") = %+v, want %+v", custom, wantCustom)
	}
	for i := range custom.Migrations {
		if custom.Migrations[i] != wantCustom.Migrations[i] {
			t.Fatalf("custom migration %d mismatch", i)
		}
	}
	for name, fn := range map[string]func(){
		"too many":  func() { pgidempotency.Migrations("a", "b") },
		"bad table": func() { pgidempotency.Migrations("1bad") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil || !strings.Contains(fmt.Sprint(r), "idempotency_test.go:") {
					t.Fatalf("recover = %v, want panic naming idempotency_test.go", r)
				}
			}()
			fn()
		})
	}
}

func TestExternalSchemaVerifiesTableAndColumnsWithoutBitesMigrations(t *testing.T) {
	t.Parallel()
	pool := pgtest.Open(t)

	ext := pgidempotency.NewWith(pool, pgidempotency.Options{ExternalSchema: true, Log: quiet})
	if m := ext.Migrations(); m.Name != "" || len(m.Migrations) != 0 {
		t.Fatalf("ExternalSchema Migrations() = %+v, want zero Set", m)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/idempotency") || !strings.Contains(err.Error(), pgidempotency.DefaultTable) {
		t.Fatalf("Check before DDL = %v, want missing table error", err)
	}

	for _, m := range pgidempotency.Migrations().Migrations {
		if _, err := pool.Exec(ctx, m.SQL); err != nil {
			t.Fatalf("apply migration %d: %v", m.Version, err)
		}
	}

	managed := pgidempotency.NewWith(pool, pgidempotency.Options{Log: quiet})
	if err := managed.Check(ctx); err == nil || !strings.Contains(err.Error(), "at version 0") {
		t.Fatalf("ExternalSchema: false Check = %v, want version 0 error", err)
	}

	if err := ext.Check(ctx); err != nil {
		t.Fatalf("ExternalSchema: true Check = %v", err)
	}
	app := bites.New(bites.Options{Logger: quiet})
	app.Manage(pool, ext)
	bitetest.New(t, app)

	var hasMigTable bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('bites_migrations') IS NOT NULL`).Scan(&hasMigTable); err != nil {
		t.Fatal(err)
	}
	if hasMigTable {
		t.Fatal("bites_migrations was created despite ExternalSchema: true")
	}

	if _, err := pool.Exec(ctx, `ALTER TABLE bites_idempotency DROP COLUMN too_large`); err != nil {
		t.Fatal(err)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/idempotency") || !strings.Contains(err.Error(), "bites_idempotency") || !strings.Contains(err.Error(), "too_large") {
		t.Fatalf("Check after dropping too_large = %v, want error naming table and too_large", err)
	}
}
