// Package checkhook is the one door pgtest.Check uses to prepare every declared statement against
// the database of a test (ADR 0099). package pg sets Decls when it is imported. It is internal so
// that no application can reach it: the check of an application is its pg.Pool's Check, which
// the app runs at start, and pgtest.Check is the same check for a test whose DB is the pool or the
// transaction of pgtest.Begin.
package checkhook

import "context"

// Decls prepares every declaration linked into the binary against db (a pg.DB, as any because this
// package cannot import pg) and returns the error that lists those that do not fit, or nil. It
// is an error when db is not a pg.DB.
var Decls func(ctx context.Context, db any) error

// Isolate marks a pool (a *pg.Pool, as any) as a test's: it is not counted when Pool.Check refuses a
// second pool for one database, so tests that each open a pool run side by side.
var Isolate func(pool any)
