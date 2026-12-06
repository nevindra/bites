// Command sqlite-modernc probes what modernc.org/sqlite does with the shapes modules/pg relies on,
// so the design of modules/sqlite is argued from measurements and not from memory. Run it with
// `GOWORK=off go run .`; it prints one line per question and writes nothing outside a temp dir.
package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var ctx = context.Background()

func say(q string, a ...any) { fmt.Printf("%-44s %s\n", q, fmt.Sprint(a...)) }

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func open(dsn string) *sql.DB {
	db, err := sql.Open("sqlite", dsn)
	must(err)
	return db
}

func main() {
	dir, err := os.MkdirTemp("", "sqlite-probe")
	must(err)
	defer os.RemoveAll(dir)
	plain := filepath.Join(dir, "plain.db")
	db := open("file:" + plain)
	defer db.Close()

	var v string
	must(db.QueryRow("select sqlite_version()").Scan(&v))
	say("sqlite_version", v)

	var fk int
	must(db.QueryRow("pragma foreign_keys").Scan(&fk))
	say("foreign_keys default", fk)
	var jm string
	must(db.QueryRow("pragma journal_mode").Scan(&jm))
	say("journal_mode default", jm)
	var bt int
	must(db.QueryRow("pragma busy_timeout").Scan(&bt))
	say("busy_timeout default (ms)", bt)

	// Placeholders: $n is a named parameter in SQLite; is it bound by its number or by position?
	var a, b string
	err = db.QueryRow("select $2, $1", "first", "second").Scan(&a, &b)
	say("select $2,$1 args(first,second)", fmt.Sprintf("%q %q err=%v", a, b, err))
	err = db.QueryRow("select ?2, ?1", "first", "second").Scan(&a, &b)
	say("select ?2,?1 args(first,second)", fmt.Sprintf("%q %q err=%v", a, b, err))
	err = db.QueryRow("select $1, $1", "x").Scan(&a, &b)
	say("select $1,$1 args(x)", fmt.Sprintf("%q %q err=%v", a, b, err))
	err = db.QueryRow("select $1", "x", "extra").Scan(&a)
	say("select $1 with two args", fmt.Sprintf("err=%v", err))
	err = db.QueryRow("select $1, $2", "x").Scan(&a, &b)
	say("select $1,$2 with one arg", fmt.Sprintf("err=%v", err))

	_, err = db.Exec(`create table users (id integer primary key, email text not null unique, name text, born text, n integer) strict`)
	must(err)
	_, err = db.Exec(`create table posts (id integer primary key, user_id integer not null references users(id), title text not null)`)
	must(err)

	// What prepare catches.
	for _, q := range []string{
		"select nope from users",
		"select id from nope",
		"selec id from users",
		"select id from users where id = $1",
		"insert into users (email) values ($1) returning id, email",
		"select id from users for update",
	} {
		st, err := db.PrepareContext(ctx, q)
		n := -1
		if err == nil {
			n = numInput(db, q)
			st.Close()
		}
		say("prepare "+q, fmt.Sprintf("err=%v numInput=%d", err, n))
	}

	// Column types and nullability through database/sql.
	rows, err := db.Query("select id, email, name, born, n, 1+1 as two, (select count(*) from posts) as c from users")
	must(err)
	cts, _ := rows.ColumnTypes()
	for _, ct := range cts {
		nullable, ok := ct.Nullable()
		say("column "+ct.Name(), fmt.Sprintf("decl=%q scan=%v nullable=%v,%v", ct.DatabaseTypeName(), ct.ScanType(), nullable, ok))
	}
	rows.Close()

	// RETURNING.
	var id int64
	var email string
	err = db.QueryRow("insert into users (email, name, born, n) values ($1, $2, $3, $4) returning id, email", "a@x", "A", "2000-01-02", 3).Scan(&id, &email)
	say("insert ... returning", fmt.Sprintf("id=%d email=%s err=%v", id, email, err))

	// STRICT: a string in an integer column.
	_, err = db.Exec("insert into users (email, n) values ('b@x', 'not a number')")
	say("strict: text into integer", fmt.Sprintf("err=%v", err))
	_, err = db.Exec("insert into posts (user_id, title) values ('nope', 't')")
	say("non-strict: text into integer", fmt.Sprintf("err=%v", err))

	// Constraint errors and their codes.
	_, err = db.Exec("insert into users (email) values ('a@x')")
	describeErr("unique violation", err)
	_, err = db.Exec("insert into users (email) values (null)")
	describeErr("not null violation", err)
	_, err = db.Exec("insert into posts (user_id, title) values (999, 't')")
	say("fk violation, foreign_keys=0", fmt.Sprintf("err=%v", err))
	db.Exec("delete from posts")

	// Time values.
	_, err = db.Exec(`create table times (t_text text, t_dt datetime, t_ts timestamp, t_int integer)`)
	must(err)
	now := time.Date(2026, 12, 6, 10, 11, 12, 123456789, time.FixedZone("WIB", 7*3600))
	_, err = db.Exec("insert into times values ($1, $1, $1, $1)", now)
	say("insert time.Time into 4 columns", fmt.Sprintf("err=%v", err))
	var raw1, raw2, raw3, raw4 any
	must(db.QueryRow("select t_text, t_dt, t_ts, t_int from times").Scan(&raw1, &raw2, &raw3, &raw4))
	say("stored text|datetime|timestamp|integer", fmt.Sprintf("%T %v | %T %v | %T %v | %T %v", raw1, raw1, raw2, raw2, raw3, raw3, raw4, raw4))
	for _, col := range []string{"t_text", "t_dt", "t_ts", "t_int"} {
		var t time.Time
		err := db.QueryRow("select " + col + " from times").Scan(&t)
		say("scan "+col+" into time.Time", fmt.Sprintf("%v equal=%v err=%v", t, t.Equal(now), err))
	}
	var tn time.Time
	err = db.QueryRow("select datetime('now')").Scan(&tn)
	say("scan datetime('now') into time.Time", fmt.Sprintf("%v err=%v", tn, err))

	// A DSN with pragmas and an immediate transaction lock.
	tuned := filepath.Join(dir, "tuned.db")
	dsn := "file:" + tuned + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_txlock=immediate"
	t1 := open(dsn)
	defer t1.Close()
	must(t1.QueryRow("pragma foreign_keys").Scan(&fk))
	must(t1.QueryRow("pragma journal_mode").Scan(&jm))
	must(t1.QueryRow("pragma busy_timeout").Scan(&bt))
	say("tuned dsn: foreign_keys journal busy", fk, " ", jm, " ", bt)
	_, err = t1.Exec(`create table users (id integer primary key, email text not null unique)`)
	must(err)
	_, err = t1.Exec(`create table posts (id integer primary key, user_id integer not null references users(id))`)
	must(err)
	_, err = t1.Exec("insert into posts (user_id) values (999)")
	describeErr("fk violation, foreign_keys=1", err)
	t1.Exec("insert into users (id, email) values (1, 'a')")
	t1.Exec("insert into posts (user_id) values (1)")
	_, err = t1.Exec("delete from users where id = 1")
	describeErr("delete a referenced row", err)

	// Busy: a second writer while the first holds a write transaction, with a short busy_timeout.
	short := open("file:" + tuned + "?_pragma=busy_timeout(200)&_txlock=immediate")
	defer short.Close()
	tx, err := t1.BeginTx(ctx, nil)
	must(err)
	_, err = tx.Exec("insert into users (email) values ('held')")
	must(err)
	start := time.Now()
	_, err = short.Exec("insert into users (email) values ('waiting')")
	describeErr(fmt.Sprintf("second writer after %v", time.Since(start).Round(10*time.Millisecond)), err)
	start = time.Now()
	tx2, err := short.BeginTx(ctx, nil)
	describeErr(fmt.Sprintf("begin immediate after %v", time.Since(start).Round(10*time.Millisecond)), err)
	if tx2 != nil {
		tx2.Rollback()
	}
	var cnt int
	err = short.QueryRow("select count(*) from users").Scan(&cnt)
	say("a reader while a writer holds (WAL)", fmt.Sprintf("count=%d err=%v", cnt, err))
	must(tx.Rollback())

	// Deferred transactions: two readers that both then write (the upgrade deadlock).
	def := open("file:" + tuned + "?_pragma=busy_timeout(200)")
	defer def.Close()
	d1, _ := def.BeginTx(ctx, nil)
	d2, _ := def.BeginTx(ctx, nil)
	d1.QueryRow("select count(*) from users").Scan(&cnt)
	d2.QueryRow("select count(*) from users").Scan(&cnt)
	_, e1 := d1.Exec("insert into users (email) values ('d1')")
	_, e2 := d2.Exec("insert into users (email) values ('d2')")
	describeErr("deferred upgrade: first writer", e1)
	describeErr("deferred upgrade: second writer", e2)
	d1.Rollback()
	d2.Rollback()

	// Savepoints.
	stx, _ := t1.BeginTx(ctx, nil)
	_, err = stx.Exec("savepoint s1")
	_, err2 := stx.Exec("rollback to s1")
	_, err3 := stx.Exec("release s1")
	say("savepoint / rollback to / release", fmt.Sprintf("%v %v %v", err, err2, err3))
	stx.Rollback()

	// ANY($1) does not exist; json_each over a JSON array does.
	t1.Exec("insert into users (id, email) values (2, 'b'), (3, 'c')")
	r, err := t1.Query("select id from users where id in (select value from json_each($1))", "[1,3]")
	ids := []int64{}
	if err == nil {
		for r.Next() {
			var i int64
			r.Scan(&i)
			ids = append(ids, i)
		}
		r.Close()
	}
	say("id in json_each($1) with [1,3]", fmt.Sprintf("%v err=%v", ids, err))

	// Allocations of one QueryRow scan, the shape pg's allocs_test guards.
	st, err := t1.Prepare("select id, email from users where id = $1")
	must(err)
	allocs := testing.AllocsPerRun(1000, func() {
		var i int64
		var e string
		if err := st.QueryRow(int64(1)).Scan(&i, &e); err != nil {
			panic(err)
		}
	})
	say("allocs: prepared QueryRow scan (int,text)", allocs)
	allocs = testing.AllocsPerRun(1000, func() {
		var i int64
		var e string
		if err := t1.QueryRow("select id, email from users where id = $1", int64(1)).Scan(&i, &e); err != nil {
			panic(err)
		}
	})
	say("allocs: db.QueryRow scan (int,text)", allocs)
	_ = strings.TrimSpace
}

// numInput asks the driver how many parameters a statement has, which database/sql hides.
func numInput(db *sql.DB, q string) int {
	c, err := db.Conn(ctx)
	must(err)
	defer c.Close()
	n := -2
	c.Raw(func(dc any) error {
		st, err := dc.(driver.ConnPrepareContext).PrepareContext(ctx, q)
		if err != nil {
			return err
		}
		n = st.NumInput()
		return st.Close()
	})
	return n
}

func describeErr(q string, err error) {
	var se *sqlite.Error
	if errors.As(err, &se) {
		code := se.Code()
		say(q, fmt.Sprintf("code=%d (%s) primary=%d msg=%q", code, sqlite.ErrorCodeString[code], code&0xff, se.Error()))
		_ = sqlite3.SQLITE_CONSTRAINT_UNIQUE
		return
	}
	say(q, fmt.Sprintf("err=%v (%T)", err, err))
}
