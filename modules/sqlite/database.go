package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nevindra/bites"
)

// Database names one database file an app reaches. The default database needs no Database: a
// declaration with no sqlite.On and a pool opened with a zero Options.Database are the app's one
// database. An app that reaches a second (an analytics replica, another server) declares a handle at
// package level, binds the declarations that read it, and opens a pool for it:
//
//	var Analytics = sqlite.NewDatabase("analytics")
//
//	var visits = sqlite.NewQuery[Visit](`SELECT id, path FROM visits`, sqlite.On(Analytics))
//
//	pool := sqlite.Open("data/analytics.db", sqlite.Options{Database: Analytics})
//	app.Manage(pool.Secondary())
//
// Each pool's Check prepares only the declarations bound to its own database, and a declaration run
// on the pool of another database is an error at the call. A *Database is compared by identity: give
// the one value to every sqlite.On and to Options.Database. The zero Database is not usable: make one
// with NewDatabase.
type Database struct {
	name  string
	where string // "analytics.go:9", the line that declared it
}

var databases struct {
	mu     sync.Mutex
	byName map[string]*Database
}

// NewDatabase declares a database at package level. The name is for messages (the refusals of
// Check and the error of a call on the wrong pool) and does not reach the server: the URL given to
// Open says where the database is. It panics, naming the line, for an empty name, for a name that
// holds a space, quote or control character, and for a name another NewDatabase took, since two
// handles of one name could not be told apart in a message.
func NewDatabase(name string) *Database {
	where := callerWhere()
	if name == "" || strings.ContainsAny(name, " \t\r\n\"'`") || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		panic(fmt.Errorf("%s: sqlite.NewDatabase(%q): the name is empty or holds a space, quote or control character: give the word the messages call the database by, such as \"analytics\"", where, name))
	}
	databases.mu.Lock()
	defer databases.mu.Unlock()
	if o, ok := databases.byName[name]; ok {
		panic(fmt.Errorf("%s: sqlite.NewDatabase(%q): the name is taken, first at %s: a database is one handle, so give every sqlite.On and Options.Database that one, or name this one differently", where, name, o.where))
	}
	if databases.byName == nil {
		databases.byName = map[string]*Database{}
	}
	d := &Database{name: name, where: where}
	databases.byName[name] = d
	manyDatabases.Store(true)
	return d
}

// Name is the name NewDatabase was given, or "default" for a nil Database, the app's one database.
func (d *Database) Name() string {
	if d == nil {
		return "default"
	}
	return d.name
}

// label is how a message names the database.
func (d *Database) label() string {
	if d == nil {
		return "the default database"
	}
	return "the database " + `"` + d.name + `"`
}

// DeclOption is an option of a declaration constructor (NewQuery, NewStatement, NewTable, NewFeed,
// NewPage, NewKeyed, NewSortedFeed, NewSortedPage). The one there is today is On.
type DeclOption struct {
	db  *Database
	set bool
}

// On binds a declaration to a database: Pool.Check prepares it on the pool of that database alone,
// and a call that runs it on the pool of another, or in a WithTx of it, is an error naming both. A
// declaration with no On belongs to the default database. On panics, naming the line, for a nil Database (leave the option
// out for the default database); a constructor panics for two On.
//
//	var visits = sqlite.NewQuery[Visit](`SELECT id, path FROM visits`, sqlite.On(Analytics))
func On(db *Database) DeclOption {
	if db == nil {
		panic(fmt.Errorf("%s: sqlite.On(nil): the Database is nil: give the value of sqlite.NewDatabase, or leave sqlite.On out for the default database", callerWhere()))
	}
	return DeclOption{db: db, set: true}
}

// databaseOpt is the database the options of a constructor bind it to; nil is the default.
func databaseOpt(kind string, opts []DeclOption) *Database {
	var db *Database
	n := 0
	for _, o := range opts {
		if !o.set {
			panic(fmt.Errorf("%s: %s: an option is the zero DeclOption: make it with sqlite.On", callerWhere(), kind))
		}
		db = o.db
		n++
	}
	if n > 1 {
		panic(fmt.Errorf("%s: %s: sqlite.On is given %d times: a declaration belongs to one database", callerWhere(), kind, n))
	}
	return db
}

// manyDatabases is set by NewDatabase: the app has a database beside the default one, so WithTx
// gives its function a transaction that says which pool it is of.
var manyDatabases atomic.Bool

// poolTx is that transaction: a *sql.Tx carries no pool.
type poolTx struct {
	*sql.Tx
	database *Database
}

// held is tx as WithTx gives it to its function. An app with one database keeps the *sql.Tx.
func held(tx *sql.Tx, p *Pool) Tx {
	if p == nil || !manyDatabases.Load() {
		return tx
	}
	return &poolTx{Tx: tx, database: p.database}
}

// databaseOf is the database db reaches when db says: a Pool, or a transaction WithTx began on one,
// observed or not. A *sql.Tx of Pool.BeginTx or sqlitetest.Begin carries no pool, so a call in one
// is not held to its database (SQLite answers no such table when the file is the wrong one) and a
// check through one is of the default database: give a check the pool. It is false for a DB that
// does not say.
func databaseOf(db DB) (*Database, bool) {
	switch v := db.(type) {
	case *Pool:
		if v == nil {
			return nil, false // its statement answers that the Pool is nil
		}
		return v.database, true
	case *poolTx:
		return v.database, true
	case *observed:
		return databaseOf(v.DB)
	case *observedTx:
		return databaseOf(v.DB)
	}
	return nil, false
}

// wrongPool reports the database of the pool db reaches when it is not want, the one a declaration
// is bound to. It is a type switch and a pointer compare and allocates nothing, so the message
// (poolError) is built only for the call that fails.
func wrongPool(want *Database, db DB) (got *Database, wrong bool) {
	got, ok := databaseOf(db)
	return got, ok && got != want
}

func poolError(where string, want, got *Database) error {
	return fmt.Errorf("sqlite: %s is declared for %s and was run on a pool of %s: run it on a pool of %s (the one opened with that Options.Database)", where, want.label(), got.label(), want.label())
}

// rawDB reports whether db is a database/sql pool that Open did not give out, observed or not.
func rawDB(db DB) bool {
	if o, ok := db.(*observed); ok {
		return rawDB(o.DB)
	}
	_, raw := db.(*sql.DB)
	return raw
}

// rawDBError refuses a raw *sql.DB: its connections have none of what Open sets on one, so a time
// and a bites.Opt would be bound in other forms and writes would not take the writer's turn.
func rawDBError(where string) error {
	return fmt.Errorf("sqlite: %s: a *sql.DB is not a DB of this module (its connections do not bind a time or a bites.Opt as the Pool's do, and do not take turns to write): give the *sqlite.Pool, or the transaction of sqlite.WithTx", where)
}

// forDatabase is the database the declaration belongs to.
func (d *decl) forDatabase() *Database { return d.database }

// pools are the Pools opened and not closed: Open adds one and Close removes it. Check reads them,
// since a refusal about a database needs the pools of the others.
var pools struct {
	mu   sync.Mutex
	live []*Pool
}

// refuseDatabases is the part of Pool.Check about the databases of the app: a second checked pool
// for this pool's database, and every declaration, of any database, that no live pool reaches.
func (p *Pool) refuseDatabases() error {
	pools.mu.Lock()
	var twin bool
	has := map[*Database]bool{}
	for _, o := range pools.live {
		has[o.database] = true
		if o != p && !p.test && !o.test && o.checked && o.database == p.database {
			twin = true
		}
	}
	p.checked = p.checked || !twin
	pools.mu.Unlock()
	if twin {
		return fmt.Errorf("sqlite: two pools are open for %s: a database has one pool, so give each Options.Database its own, or close the other (a pool of sqlitetest.Open does not count)", p.database.label())
	}
	registry.mu.Lock()
	var lines []string
	for _, d := range registry.list {
		if !has[d.forDatabase()] {
			lines = append(lines, d.declaredAt()+": it is declared for "+d.forDatabase().label()+", and no pool is open for it")
		}
	}
	registry.mu.Unlock()
	if len(lines) == 0 {
		return nil
	}
	return fmt.Errorf("sqlite: %d declarations belong to a database with no pool:\n\t%s\n\topen a pool for it with sqlite.Open(path, sqlite.Options{Database: ...}) before the app starts, give app.Manage its Secondary() (the default database's pool is given itself), or remove sqlite.On", len(lines), strings.Join(lines, "\n\t"))
}

// Secondary is what app.Manage is given for the pool of a database other than the default: it
// checks, reports ready and closes the pool, and has no Migrate, since an app's one Migrator is the
// pool of the default database. Given to Manage, it has the sets of the stores made on the pool
// applied on it at start (SecondaryMigrator); an app's own migrate.Set for a second database is run
// by the app, with Pool.Migrate on the pool, before it starts. Make one with Pool.Secondary.
type Secondary struct{ p *Pool }

// Secondary returns the Component that gives the pool of a second database to app.Manage:
//
//	analytics := sqlite.Open(cfg.AnalyticsURL, sqlite.Options{Database: Analytics})
//	app.Manage(db, analytics.Secondary())
//
// Its Check is the pool's, so the start fails naming the cause when the database cannot be reached
// or a declaration bound to it with sqlite.On does not fit. It panics, naming the line, on the pool of
// the default database, which is given to app.Manage itself.
func (p *Pool) Secondary() *Secondary {
	if err := p.unopened(); err != nil {
		panic(fmt.Errorf("%s: Pool.Secondary: %w", callerWhere(), err))
	}
	if p.database == nil {
		panic(fmt.Errorf("%s: Pool.Secondary: the pool is the default database's, which is the app's Migrator: give app.Manage the pool itself, and Secondary only for a pool opened with Options.Database", callerWhere()))
	}
	return &Secondary{p: p}
}

// SecondaryMigrator is the pool, which makes the Secondary a bites.SecondaryDatabase: app.Manage
// applies on it the migrations of every store made on the pool (a bites.MigrationTarget), and
// never the app's own migrate.Sets or a store of another database.
func (s *Secondary) SecondaryMigrator() bites.Migrator { return s.p }

// ComponentName is how the log and the errors of the app call this Component.
func (s *Secondary) ComponentName() string { return "sqlite " + s.p.database.name }

// Check is Pool.Check of the pool.
func (s *Secondary) Check(ctx context.Context) error { return s.p.Check(ctx) }

// Ready is Pool.Ready of the pool.
func (s *Secondary) Ready() bool { return s.p.Ready() }

// Close is Pool.Close of the pool.
func (s *Secondary) Close() error { return s.p.Close() }
