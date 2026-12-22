# migrate

**The core's package that says what a schema migration is, apart from any driver: a Set of numbered Migrations, read from SQL files with FS, the table a runner records them in, and the one error a module gives for tables behind its code.**

**Guide:** [Migrating the database](../guide/migrations.md) · **Design:** [Migrations](../design/migrations.md)

`github.com/nevindra/bites/migrate` is part of the core and imports only the standard library. It runs nothing: an application gives its sets to `app.Manage` and the `pg.Pool` it manages applies them at start ([`pg`](./pg.md#pgpoolmigrate)); the module [`pg/migrate`](./pgmigrate.md) is the runner it uses, and a tool that is not an app calls it. The modules that keep tables ([`pg/jobs`](./pgjobs.md), [`pg/session`](./pgsession.md), [`pg/ratelimit`](./pgratelimit.md)) bring their schema as a `Set` from a `Migrations` method. A `Set` is a Component: `app.Manage(set)` is all it takes, and `Set` has no `Migrations()` method of its own, since its field of that name holds the versions. The decision is [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md).

```go
//go:embed migrations/*.sql
var files embed.FS

// 0001_create_users.sql, 0002_add_email.sql, ... of the folder migrations
var migrations = migrate.FS("app", files, "migrations")

app.Manage(pool, migrations) // the pg.Pool applies it at start
```

### `migrate.Table`

```go
const Table = "bites_migrations"
```

Table is the table a runner records each applied migration in, one row per set and version: `set_name`, `version`, `checksum` (`Migration.Checksum`) and `applied_at`. A module reads the highest version of its set from it to tell whether its tables are behind its code.

### `migrate.Migration`

```go
type Migration struct {
	Version int
	SQL     string
}
```

Migration is one step of a set: `Version` is its place, counting from 1, and `SQL` is what moves the tables from the version before to it, one or more statements a runner applies in one transaction with its record.

### `migrate.Migration.Checksum`

```go
func (m Migration) Checksum() string
```

Checksum is the hex SHA-256 of `SQL` with every CRLF read as LF, which a runner records with the version and compares on every run, so a migration changed after it was applied is refused rather than skipped. A change of a space or a comment changes it; a change of line endings alone (Git's `autocrlf`, an editor) does not.

### `migrate.Migration.Matches`

```go
func (m Migration) Matches(recorded string) bool
```

Matches reports whether `recorded` is the checksum a runner recorded for the migration: `Checksum`, or the SHA-256 of `SQL` exactly as it is, which a runner recorded before line endings were normalised. A runner compares with `Matches`, so a set applied by an earlier version is not refused for its line endings.

### `migrate.Migration.Check`

```go
func (m Migration) Check() error
```

Check returns what in `SQL` a runner must not run, or nil: a statement that begins or ends a transaction, and a directive of goose or dbmate. A version already runs in one transaction with its record, so a `COMMIT` in it keeps the half before it whatever happens next. bites reads no directive, so a file of those tools would run whole, its down part after its up part.

| Refused | Not refused |
|---|---|
| a statement whose first words are `BEGIN`, `COMMIT`, `ROLLBACK`, `ABORT`, `START TRANSACTION` or `END TRANSACTION` | `ROLLBACK TO SAVEPOINT`, a trigger's `BEGIN ... END`, the words in a comment, a quoted string or name and a dollar-quoted body |
| a line that is a comment starting `+goose`, `migrate:up` or `migrate:down` | the same words later in a comment, after SQL on the line, in a block comment, a string or a dollar-quoted body |

The error names the version and the line (`migrate: version 3, line 1: the statement starts with BEGIN ...: remove the statement`, and `migrate: version 3, line 1: "-- +goose Up" is a directive of goose ...: remove the directives and the down part`). Both runners ([`pg/migrate`](./pgmigrate.md) and [`sqlite.Pool.Migrate`](./sqlite.md#sqlitepoolmigrate)) call it on each version they are about to apply, never on one the database has recorded, which cannot be changed any more.

### `migrate.Set`

```go
type Set struct {
	Name       string
	Migrations []Migration
}
```

Set is the migrations of one owner of tables. `Name` says whose they are (`app`, or a module's such as `pgjobs/bites_jobs`) and is the key of their versions in `Table`; `Migrations` are in order, versions 1, 2, 3 with none missing. The zero value has no name and is refused by `Check`.

### `migrate.Set.ComponentName`

```go
func (s Set) ComponentName() string
```

ComponentName is `"migrations "` and `Name`, which makes a Set a [`Component`](./app.md#component).

### `migrate.Set.Version`

```go
func (s Set) Version() int
```

Version is the version the set brings its tables to: its last migration's, zero for none.

### `migrate.Set.Check`

```go
func (s Set) Check() error
```

Check returns what is wrong with the set, or nil: a `Name` that is not 1 to 100 letters, digits and `_ . / -` starting with a letter or a digit, a version out of order or missing, a migration with no SQL. A runner checks every set before it touches the database. It does not look inside the SQL; [`Migration.Check`](#migratemigrationcheck) does.

### `migrate.Set.Behind`

```go
func (s Set) Behind(at int) error
```

Behind is the error a module returns when its tables are at version `at` and its code needs `Version()`: `the tables of set "pgjobs/bites_jobs" are at version 1 and this code needs version 3: give the set to app.Manage beside the database pool (the pg.Pool or the sqlite.Pool), which applies versions 2 to 3 when the app starts (on Postgres, a tool runs pg/migrate.Run with it)`. It is nil when `at` is `Version()` or higher, since an instance of older code during a rolling deploy reads a higher version and goes on.

### `migrate.FS`

```go
func FS(name string, fsys fs.FS, dir string) Set
```

FS reads a set named `name` from the `.sql` files in the folder `dir` of `fsys`, usually an `embed.FS` of `migrations/*.sql` with `dir` `"migrations"` (`"."` when the files are at its top): each file is one migration, named `<version>_<words>.sql` (`0001_create_users.sql`), the version in decimal and the words in lowercase letters, digits and underscores. Other files and folders are not read. It panics, naming the line of the call and the file, for a `dir` that is missing or holds no `.sql` file (`migrate.FS("app") at main.go:12: the folder "migrations" holds no .sql file: ... check that the //go:embed pattern matches the files`), a `.sql` file named otherwise, two files of one version, a version missing, an empty file and a name `Check` refuses: mistakes of the program, refused when it starts as a Registration mistake is. The set it returns is a Component: give it to `app.Manage`.
