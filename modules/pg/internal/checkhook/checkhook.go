// Package checkhook is the one door pgtest.Check uses to prepare every declared statement against
// the database of a test (ADR 0099). package pg sets Decls when it is imported. It is internal so
// that no application can reach it: the check of an application is its pg.Pool's Check, which
// the app runs at start, and pgtest.Check is the same check for a test whose DB is the pool or the
// transaction of pgtest.Begin.
package checkhook

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
)

// Decls prepares every declaration linked into the binary against db (a pg.DB, as any because this
// package cannot import pg) and returns the error that lists those that do not fit, or nil. It
// is an error when db is not a pg.DB.
var Decls func(ctx context.Context, db any) error

// Isolate marks a pool (a *pg.Pool, as any) as a test's: it is not counted when Pool.Check refuses a
// second pool for one database, so tests that each open a pool run side by side.
var Isolate func(pool any)

// Target is the pool of the second database db reaches (a *pg.Pool opened with Options.Database,
// observed or not) as the Migrator a store made on db returns from MigrationTarget, and nil for any
// other DB. package pg sets it when it is imported; until then no db can be a pg.Pool.
var Target = func(db any) bites.Migrator { return nil }

// SendBatch runs a pgx.Batch on a *pg.Pool connection, releasing the connection (after rolling back
// any aborted transaction left by an error) when BatchResults.Close is called. ok is false when db
// is not a *pg.Pool. package pg sets it when imported.
var SendBatch = func(ctx context.Context, db any, b *pgx.Batch) (pgx.BatchResults, bool, error) {
	return nil, false, nil
}

// NotifyTarget validates a notification for notifier (when it is a *pg/notify.Broker) and returns
// the Postgres channel and formatted wire payload so a caller can invoke pg_notify inline in a
// single statement instead of a second round trip. ok is false for any other Notifier.
var NotifyTarget = func(notifier any, name string, payload []byte) (channel, wirePayload string, ok bool, err error) {
	return "", "", false, nil
}
