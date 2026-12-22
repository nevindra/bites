package pg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/migrate"
)

// freshPool is a Pool on a schema of its own, dropped when the test ends, with no table in it.
func freshPool(t *testing.T) *Pool {
	t.Helper()
	if noDB != "" {
		t.Skip(noDB)
	}
	name := fmt.Sprintf("pooltest_%d_%d", os.Getpid(), time.Now().UnixNano())
	if _, err := pool.Exec(ctx, `CREATE SCHEMA `+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DROP SCHEMA `+name+` CASCADE`) })
	p := Open(bites.NewSecret(withSchema(os.Getenv("BITES_PG_URL"), name)), Options{})
	t.Cleanup(func() { p.Close() })
	return p
}

func notesSet(name string) migrate.Set {
	return migrate.Set{Name: name, Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE pool_notes (id bigint PRIMARY KEY)`},
		{Version: 2, SQL: `ALTER TABLE pool_notes ADD COLUMN body text`},
	}}
}

func TestAPoolOfAMalformedURLFailsCheckAndEveryStatementNamingTheLineAndNeverThePassword(t *testing.T) {
	t.Parallel()
	p := Open(bites.NewSecret("postgres://someone:hunter2@db.example:notaport/app"), Options{})
	errs := []error{p.Check(ctx), p.Migrate(ctx, notesSet("x"))}
	_, err := p.Exec(ctx, `SELECT 1`)
	errs = append(errs, err)
	_, err = p.Query(ctx, `SELECT 1`)
	errs = append(errs, err)
	_, err = p.Begin(ctx)
	errs = append(errs, err, p.QueryRow(ctx, `SELECT 1`).Scan(new(int)))
	for i, err := range errs {
		mustContain(t, err, "pg.Open", "open_test.go:", "not a Postgres connection string", "postgres://user:password@host:5432/database")
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("call %d: the error prints the password: %v", i, err)
		}
	}
	// The usual reasons a URL is malformed hold the password: an @, a : or a # in it, a port that is no number.
	for _, c := range []struct{ url, secret string }{
		{"postgres://u:pa@ss:w/rd@db.example:5432/app", "pa@ss"},
		{"postgres://u:s3cr#t@db.example:5432/app", "s3cr#t"},
		{"postgres://u:s3cr3t%zz@db.example:5432/app", "s3cr3t%zz"},
		{"postgres://u:s3cr3t@db.example:port/app", "s3cr3t"},
		{"postgres://u:s3cr3t@[::1/app", "s3cr3t"},
		{"host=db.example port=oops user=u password=s3cr3t dbname=app", "s3cr3t"},
	} {
		err := Open(bites.NewSecret(c.url), Options{}).Check(ctx)
		if err == nil {
			t.Errorf("%q: Check = nil; want the URL refused", c.url)
			continue
		}
		for _, part := range []string{c.secret, "s3cr", "hunter"} {
			if strings.Contains(err.Error(), part) {
				t.Errorf("%q: the error prints %q of the password: %v", c.url, part, err)
			}
		}
	}
	if p.Ready() || p.ConnConfig() != nil {
		t.Error("a Pool whose URL could not be read is ready or has a configuration")
	}
	if err := p.Close(); err != nil {
		t.Errorf("Close of a Pool with no connections = %v", err)
	}
}

func TestAPoolWhoseDatabaseIsDownFailsCheckSayingSoAndIsNeverReady(t *testing.T) {
	t.Parallel()
	p := Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), Options{ConnectTimeout: 500 * time.Millisecond})
	defer p.Close()
	mustContain(t, p.Check(ctx), "pg: cannot reach the database")
	mustContain(t, p.Migrate(ctx, notesSet("x")), "pg: cannot reach the database")
	if p.Ready() {
		t.Error("a pool that never reached its database is ready")
	}
}

func TestOpenRefusesANegativeMaxConnsNamingTheLine(t *testing.T) {
	t.Parallel()
	defer func() {
		err, _ := recover().(error)
		mustContain(t, err, "open_test.go:", "pg.Open", "Options.MaxConns is -1")
	}()
	Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), Options{MaxConns: -1})
	t.Fatal("Open did not panic")
}

func TestAPoolOfNoSizeHasTenConnectionsAndTheURLsOrTheOptionsSizeWins(t *testing.T) {
	t.Parallel()
	const u = "postgres://u:p@127.0.0.1:1/app"
	for name, c := range map[string]struct {
		url  string
		o    Options
		want int32
	}{
		"nothing given":  {u, Options{}, 10},
		"the URL's size": {u + "?pool_max_conns=7", Options{}, 7},
		"the Option":     {u + "?pool_max_conns=7", Options{MaxConns: 3}, 3},
	} {
		p := Open(bites.NewSecret(c.url), c.o)
		if got := p.pool.Config().MaxConns; got != c.want {
			t.Errorf("%s: MaxConns is %d, want %d", name, got, c.want)
		}
		p.Close()
	}
}

func TestAStatementWaitingForAConnectionPastAcquireTimeoutIsErrBusyAnd503(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	p := Open(bites.NewSecret(os.Getenv("BITES_PG_URL")), Options{MaxConns: 1, AcquireTimeout: 50 * time.Millisecond})
	defer p.Close()
	held, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(ctx)
	_, err = p.Exec(ctx, `SELECT 1`)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("Exec with every connection held returned %v, want ErrBusy", err)
	}
	var he interface{ HTTPError() *bites.StatusError }
	if !errors.As(err, &he) || he.HTTPError().Status != 503 {
		t.Fatalf("ErrBusy is not a 503: %v", err)
	}
	held.Rollback(ctx)
	if _, err := p.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatalf("Exec after the connection came back: %v", err)
	}
}

// Not parallel: it narrows the registry of declarations while it runs (withOnly), and a parallel test
// that declares meanwhile would be checked with it.
func TestAPoolChecksItsDeclarationsAtStartIsReadyAfterwardsAndNotAfterClose(t *testing.T) {
	p := Open(bites.NewSecret(withSchema(os.Getenv("BITES_PG_URL"), schema)), Options{})
	if noDB != "" {
		t.Skip(noDB)
	}
	if p.Ready() {
		t.Fatal("a pool is ready before Check")
	}
	var err error
	withOnly(t, []declared{users, findUser}, func() { err = p.Check(ctx) })
	if err != nil {
		t.Fatal(err)
	}
	if !p.Ready() {
		t.Error("the pool is not ready after a Check that passed")
	}
	bad := NewQuery[User](`SELECT id, emial FROM users`)
	withOnly(t, []declared{bad}, func() { err = p.Check(ctx) })
	mustContain(t, err, "open_test.go:", "pg.NewQuery[pg.User]", `column "emial" does not exist`)
	p.Close()
	if p.Ready() {
		t.Error("the pool is ready after Close")
	}
}

func TestAPoolMigratesTheSetsItIsGivenOnceAndEveryStatementSeesTheirTables(t *testing.T) {
	t.Parallel()
	p := freshPool(t)
	set := notesSet("pool-test")
	if err := p.Migrate(ctx, set); err != nil {
		t.Fatal(err)
	}
	if err := p.Migrate(ctx, set); err != nil {
		t.Fatalf("a second Migrate of the same set = %v; want nothing to apply", err)
	}
	if _, err := p.Exec(ctx, `INSERT INTO pool_notes (id, body) VALUES (1, 'x')`); err != nil {
		t.Fatalf("the table of the set is not there: %v", err)
	}
	var applied int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM `+migrate.Table+` WHERE set_name = 'pool-test'`).Scan(&applied); err != nil || applied != 2 {
		t.Fatalf("%d versions recorded, %v; want 2", applied, err)
	}
	err := p.Migrate(ctx, migrate.Set{Name: "pool-test", Migrations: []migrate.Migration{{Version: 1, SQL: `CREATE TABLE changed ()`}}})
	mustContain(t, err, "version 1 was changed after it was applied")
}

// The rule of specs/pgmigrate-run, through the Pool: instances that start together each call
// Migrate on their own pool of one database, and none fails on another's work.
func TestPoolsThatMigrateTheSameDatabaseAtTheSameTimeApplyEachVersionOnceAndNoneFails(t *testing.T) {
	t.Parallel()
	first := freshPool(t)
	url := first.pool.Config().ConnString()
	var pools []*Pool
	for range 4 {
		p := Open(bites.NewSecret(url), Options{})
		defer p.Close()
		pools = append(pools, p)
	}
	set := notesSet("pool-together")
	errs := make([]error, len(pools))
	var wg sync.WaitGroup
	for i, p := range pools {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = p.Migrate(ctx, set)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("instance %d: %v", i, err)
		}
	}
	var applied int
	if err := first.QueryRow(ctx, `SELECT count(*) FROM `+migrate.Table+` WHERE set_name = 'pool-together'`).Scan(&applied); err != nil || applied != 2 {
		t.Fatalf("%d versions recorded, %v; want 2, each once", applied, err)
	}
}

// An app that gives the pool and a set to Manage starts migrated and checked, serves /readyz as the
// pool's Ready, and a start whose database cannot be reached is refused naming the pool.
func TestAnAppManagingAPoolAndASetStartsMigratedAndCheckedAndReady(t *testing.T) {
	p := freshPool(t)
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Manage(p, notesSet("pool-app"))
	insert := NewStatement(`INSERT INTO pool_notes (id) VALUES ($1)`) // the Check prepares it, so the set was applied first
	withOnly(t, []declared{insert}, func() {
		srv := bitetest.New(t, app)
		srv.Get("/readyz").Expect(200)
		if !p.Ready() {
			t.Error("the pool is not ready once the app is")
		}
		if err := insert.ExecOne(ctx, p, 1); err != nil {
			t.Fatalf("the app did not migrate its set: %v", err)
		}
	})
}

func TestAnAppWhoseDatabaseIsDownRefusesToStartNamingThePoolAndTheCause(t *testing.T) {
	t.Parallel()
	p := Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), Options{ConnectTimeout: 500 * time.Millisecond})
	defer p.Close()
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Manage(p, notesSet("pool-down"))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := app.ListenAndServe(ctx, "127.0.0.1:0")
	if err == nil || !strings.Contains(err.Error(), `service "pg"`) || !strings.Contains(err.Error(), "Migrate") || !strings.Contains(err.Error(), "pg: cannot reach the database") {
		t.Fatalf("ListenAndServe = %v; want a refusal that names the pool, its Migrate and that it cannot reach the database", err)
	}
}

func TestAPoolersRefusalOfAStartupParameterSaysWhatToChange(t *testing.T) {
	err := errors.New(`FATAL: unsupported startup parameter: statement_timeout (SQLSTATE 08P01)`)
	hint := poolerHint(err)
	for _, want := range []string{"PgBouncer", "ignore_startup_parameters", "ALTER ROLE", "default_query_exec_mode=cache_describe"} {
		if !strings.Contains(hint, want) {
			t.Errorf("hint = %q; want it to say %q", hint, want)
		}
	}
	if poolerHint(errors.New("connection refused")) != "" || poolerHint(nil) != "" {
		t.Error("a hint was given for an error that is not a pooler's refusal")
	}
}

func TestTheNilAndTheZeroPoolAnswerAnErrorAndDoNotPanic(t *testing.T) {
	t.Parallel()
	var none *Pool
	for _, p := range []*Pool{none, {}} {
		errs := []error{p.Check(ctx), p.Migrate(ctx, notesSet("x"))}
		_, err := p.Exec(ctx, `SELECT 1`)
		errs = append(errs, err)
		_, err = p.Query(ctx, `SELECT 1`)
		errs = append(errs, err)
		_, err = p.Begin(ctx)
		errs = append(errs, err, p.QueryRow(ctx, `SELECT 1`).Scan(new(int)))
		for _, err := range errs {
			mustContain(t, err, "make one with pg.Open")
		}
		if err := p.Close(); err != nil {
			t.Errorf("Close = %v", err)
		}
		if p.Ready() || p.ConnConfig() != nil || p.ComponentName() != "pg" {
			t.Errorf("ready %v, config %v, name %q", p.Ready(), p.ConnConfig(), p.ComponentName())
		}
		func() {
			defer func() {
				if r := fmt.Sprint(recover()); !strings.Contains(r, "make one with pg.Open") {
					t.Errorf("Secondary panicked with %q", r)
				}
			}()
			p.Secondary()
		}()
	}
}

func TestAPasswordThatReadsPoolMaxConnsDoesNotTurnTheDefaultSizeOff(t *testing.T) {
	t.Parallel()
	for url, want := range map[string]int32{
		"postgres://u:pool_max_conns@db.example:5432/app":           defaultMaxConns,
		"host=db.example user=u password=pool_max_conns dbname=app": defaultMaxConns,
		"postgres://u:p@db.example:5432/app?pool_max_conns=3":       3,
		"host=db.example user=u dbname=app pool_max_conns=3":        3,
	} {
		p := Open(bites.NewSecret(url), Options{})
		if p.max != want {
			t.Errorf("%s: MaxConns %d; want %d", url, p.max, want)
		}
		p.Close()
	}
}

// stallProxy forwards to the server until stall, and from then on holds every connection open and
// passes nothing either way, as a network that drops packets does.
func stallProxy(t *testing.T, server string) (addr string, stall func()) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var stalled atomic.Bool
	var mu sync.Mutex
	var open []net.Conn
	keep := func(c net.Conn) {
		mu.Lock()
		open = append(open, c)
		mu.Unlock()
	}
	forward := func(to, from net.Conn) {
		b := make([]byte, 8192)
		for {
			n, err := from.Read(b)
			if err != nil {
				return
			}
			if !stalled.Load() {
				to.Write(b[:n])
			}
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			keep(c)
			s, err := net.Dial("tcp", server)
			if err != nil {
				c.Close()
				continue
			}
			keep(s)
			go forward(s, c)
			go forward(c, s)
		}
	}()
	t.Cleanup(func() {
		l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range open {
			c.Close()
		}
	})
	return l.Addr().String(), func() { stalled.Store(true) }
}

func TestAConnectionStillBeingClosedIsStillCountedSoTheNextStatementAnswersErrBusy(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	t.Parallel()
	u, err := url.Parse(os.Getenv("BITES_PG_URL"))
	if err != nil {
		t.Fatal(err)
	}
	var p *Pool
	t.Cleanup(func() { p.Close() }) // runs after the proxy's, which lets the closing connection end
	addr, stall := stallProxy(t, u.Host)
	u.Host = addr
	p = Open(bites.NewSecret(u.String()), Options{MaxConns: 1, AcquireTimeout: 100 * time.Millisecond})
	if _, err := p.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	c, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	stall()
	if _, err := p.Exec(c, `SELECT pg_sleep(1)`); err == nil {
		t.Fatal("a statement through a stalled network succeeded")
	}
	c, cancel = context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := p.Exec(c, `SELECT 1`); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v; want pg.ErrBusy, since the one connection is still being closed", err)
	}
}

func TestOfTwoPoolsOfOneDatabaseCheckedAtOnceOnlyOnePasses(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	u := bites.NewSecret(os.Getenv("BITES_PG_URL"))
	for range 5 {
		a, b := Open(u, Options{}), Open(u, Options{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		withOnly(t, nil, func() {
			// Declarations to prepare, so that one Check is still checking when the other asks.
			for i := range 50 {
				NewQuery[int64](fmt.Sprintf(`SELECT %d::bigint AS twin_check`, i))
			}
			for i, p := range []*Pool{a, b} {
				wg.Add(1)
				go func() { defer wg.Done(); errs[i] = p.Check(ctx) }()
			}
			wg.Wait()
		})
		a.Close()
		b.Close()
		passed := 0
		for _, err := range errs {
			if err == nil {
				passed++
			} else if !strings.Contains(err.Error(), "database") {
				t.Fatalf("Check = %v", err)
			}
		}
		if passed > 1 {
			t.Fatalf("both pools of one database passed Check")
		}
	}
}

func TestDisableReadinessOptsPoolAndSecondaryOutOfReadyzWhileKeepingCheckAndMigrate(t *testing.T) {
	t.Run("before Check and after Close without a database", func(t *testing.T) {
		p := Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), Options{
			ConnectTimeout:   200 * time.Millisecond,
			DisableReadiness: true,
		})
		if !p.Ready() {
			t.Fatal("a pool with DisableReadiness is not ready before Check")
		}
		if err := p.Check(ctx); err == nil {
			t.Fatal("Check on an unreachable database succeeded")
		}
		if !p.Ready() {
			t.Fatal("a pool with DisableReadiness stopped being ready after a failed Check")
		}
		p.Close()
		if !p.Ready() {
			t.Fatal("a pool with DisableReadiness stopped being ready after Close")
		}
		var nilPool *Pool
		if nilPool.Ready() {
			t.Fatal("a nil pool is ready")
		}
	})

	t.Run("with an app and Secondary", func(t *testing.T) {
		if noDB != "" {
			t.Skip(noDB)
		}
		name := fmt.Sprintf("pooltest_disableready_%d_%d", os.Getpid(), time.Now().UnixNano())
		if _, err := pool.Exec(ctx, `CREATE SCHEMA `+name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pool.Exec(context.Background(), `DROP SCHEMA `+name+` CASCADE`) })
		u, err := url.Parse(os.Getenv("BITES_PG_URL"))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", name)
		u.RawQuery = q.Encode()
		p := Open(bites.NewSecret(u.String()), Options{DisableReadiness: true})
		t.Cleanup(func() { p.Close() })

		secDB := NewDatabase(fmt.Sprintf("noready_%d", time.Now().UnixNano()))
		secPool := Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), Options{
			Database:         secDB,
			DisableReadiness: true,
		})
		defer secPool.Close()
		if !secPool.Secondary().Ready() {
			t.Fatal("Secondary.Ready is false when Options.DisableReadiness is true")
		}

		app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		app.Manage(p, notesSet("disable-readiness"))
		insert := NewStatement(`INSERT INTO pool_notes (id) VALUES ($1)`)
		withOnly(t, []declared{insert}, func() {
			srv := bitetest.New(t, app)
			srv.Get("/readyz").Expect(200)
			// Even if the pool is closed directly, /readyz does not flip to 503 because this pool opted out.
			p.Close()
			srv.Get("/readyz").Expect(200)
		})
	})
}

// withSchema is conn, a URL or key=value text, with its search_path set to schema.
func withSchema(conn, schema string) string {
	if u, err := url.Parse(conn); err == nil && strings.Contains(conn, "://") {
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String()
	}
	return conn + " search_path=" + schema
}

func TestTheTestsOpenWithABitesPGURLThatAlreadyHasAQuery(t *testing.T) {
	for _, c := range []struct{ conn, want string }{
		{"postgres://u:p@h/db", "postgres://u:p@h/db?search_path=s"},
		{"postgres://u:p@h/db?sslmode=disable", "postgres://u:p@h/db?search_path=s&sslmode=disable"},
		{"host=h dbname=db", "host=h dbname=db search_path=s"},
	} {
		if got := withSchema(c.conn, "s"); got != c.want {
			t.Errorf("withSchema(%q) = %q, want %q", c.conn, got, c.want)
		}
	}
}

type pooled struct {
	ID   uuid.UUID `db:",key"`
	Meta struct {
		Tags []string
	}
}

// The mode the pooler advice names keeps no prepared statement on the server and still sends a
// struct as jsonb and uuid keys as an array, which default_query_exec_mode=exec cannot.
func TestTheExecModeAdvisedForAPoolerWritesJSONBAndLoadsByUUID(t *testing.T) {
	t.Parallel()
	if noDB != "" {
		t.Skip(noDB)
	}
	name := fmt.Sprintf("pooler_%d_%d", os.Getpid(), time.Now().UnixNano())
	if _, err := pool.Exec(ctx, `CREATE SCHEMA `+name+`; CREATE TABLE `+name+`.pooled (id uuid PRIMARY KEY, meta jsonb NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DROP SCHEMA `+name+` CASCADE`) })
	conn, sep := withSchema(os.Getenv("BITES_PG_URL"), name), " "
	if strings.Contains(conn, "://") {
		sep = "&"
	}
	conn += sep + "default_query_exec_mode=cache_describe"
	p := Open(bites.NewSecret(conn), Options{})
	t.Cleanup(func() { p.Close() })
	withOnly(t, nil, func() {
		table := NewTable[pooled]("pooled")
		byID := NewKeyed[uuid.UUID, pooled](`SELECT id, meta FROM pooled WHERE id = ANY($1)`, "id")
		if err := checkDecls(ctx, p); err != nil {
			t.Fatal(err)
		}
		row := pooled{ID: bites.NewID(ctx)}
		row.Meta.Tags = []string{"a"}
		if _, err := table.Insert(ctx, p, row); err != nil {
			t.Fatal(err)
		}
		got, err := byID.Load(ctx, p, []uuid.UUID{row.ID})
		if err != nil || len(got[row.ID]) != 1 || len(got[row.ID][0].Meta.Tags) != 1 {
			t.Fatalf("Load: %v %v", got, err)
		}
	})
}
