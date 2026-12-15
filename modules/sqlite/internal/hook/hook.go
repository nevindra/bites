// Package hook is the one door sqlitetest uses to reach what package sqlite does not export
// (ADR 0122): the check of every declaration and the migration runner, on a DB that may be a
// transaction. package sqlite sets them when it is imported. It is internal so that no
// application can reach it: an application's check is its sqlite.Pool's Check and its migrations
// are the Pool's Migrate, which the app runs at start.
package hook

import (
	"context"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
)

// Decls prepares every declaration linked into the binary against db (a sqlite.DB, as any because
// this package cannot import sqlite) and returns the error that lists those that do not fit, or
// nil.
var Decls func(ctx context.Context, db any) error

// Isolate marks a pool (a *sqlite.Pool, as any) as a test's: it is not counted when Pool.Check
// refuses a second pool for one database, so tests that each open a pool run side by side.
var Isolate func(pool any)

// Migrate applies sets on db (a sqlite.DB) as Pool.Migrate does, in savepoints when db is a
// transaction.
var Migrate func(ctx context.Context, db any, sets []migrate.Set) error

// DatabaseOf is the *sqlite.Database a DB reaches, nil for the default database and for a DB that
// does not say (a transaction). A store of this module declares its statements on it.
var DatabaseOf func(db any) any

// Target is the *sqlite.Pool, as the Migrator its tables are migrated through, of the second
// database a DB reaches (a Pool with an Options.Database, observed or not), and nil for the default
// database's and for a DB that does not say. A store of this module is a bites.MigrationTarget
// with it.
var Target func(db any) bites.Migrator
