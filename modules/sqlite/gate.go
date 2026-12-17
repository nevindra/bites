package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
)

// writeGate is the turn on the pool's one writer connection. database/sql queues for a connection
// bounded only by the context, and a write waits for another no longer than BusyTimeout, as it
// does for SQLite's lock, so the pool queues for the writer here. A nil gate is a pool with no
// writer to wait for.
//
// The turn is given back by whatever ends the use of the connection first: database/sql handing
// it back (conn.IsValid) or closing it (conn.Close), or the pool's own call when it never got the
// connection (done). A doubt is settled by giving it back: a turn given back early costs a wait in
// database/sql, and one never given back would stop every write.
type writeGate struct {
	turn  chan struct{} // holds one element while the turn is taken
	owner atomic.Uint64 // the number of the take that holds it, 0 when nobody does
	takes atomic.Uint64
	wait  time.Duration // Options.BusyTimeout; 0 does not wait
}

func newWriteGate(wait time.Duration) *writeGate {
	return &writeGate{turn: make(chan struct{}, 1), wait: wait}
}

// take waits for the turn and returns the number to give to done. A turn that is free is taken
// without allocating.
func (g *writeGate) take(ctx context.Context) (uint64, error) {
	if g == nil {
		return 0, nil
	}
	select {
	case g.turn <- struct{}{}:
	default:
		if err := g.await(ctx); err != nil {
			return 0, err
		}
	}
	return g.own(), nil
}

// try takes the turn only if it is free now.
func (g *writeGate) try() (uint64, bool) {
	if g == nil {
		return 0, true
	}
	select {
	case g.turn <- struct{}{}:
		return g.own(), true
	default:
		return 0, false
	}
}

func (g *writeGate) own() uint64 {
	n := g.takes.Add(1)
	g.owner.Store(n)
	return n
}

func (g *writeGate) await(ctx context.Context) error {
	if g.wait <= 0 {
		return writerBusy()
	}
	t := time.NewTimer(g.wait)
	defer t.Stop()
	select {
	case g.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return writerBusy()
	}
}

// current is the number of the take that holds the turn now, or 0 when nobody does.
func (g *writeGate) current() uint64 {
	if g == nil {
		return 0
	}
	return g.owner.Load()
}

// release gives the turn back: the writer connection is being handed back or closed.
func (g *writeGate) release() {
	if g != nil && g.owner.Swap(0) != 0 {
		<-g.turn
	}
}

// done is release for the take numbered n, and nothing when its turn was given back already.
func (g *writeGate) done(n uint64) {
	if g != nil && n != 0 && g.owner.CompareAndSwap(n, 0) {
		<-g.turn
	}
}

var errWriterHeld = errors.New("the pool's one writer was in use by another write or transaction of this process (a write on the pool from inside sqlite.WithTx waits for its own transaction: run it on the tx)")

// writerBusy is the ErrContention of a turn not had in time. It names no statement: translate adds
// the declaration that waited.
func writerBusy() error {
	return &contentionError{err: errWriterHeld, st: busyStatus()}
}

func busyStatus() *bites.StatusError {
	return bites.ServiceUnavailable("the database was busy with other changes; send the request again").WithHeader("Retry-After", "1")
}

// turnedAway answers a QueryRowContext that did not get the writer. A *sql.Row cannot be made with
// an error of one's own, and the only answer of this database is that error (or the context's).
var turnedAway = sync.OnceValue(func() *sql.DB { return sql.OpenDB(errConnector{writerBusy()}) })

var (
	nilPoolDB  = sync.OnceValue(func() *sql.DB { return sql.OpenDB(errConnector{(*Pool)(nil).unopened()}) })
	zeroPoolDB = sync.OnceValue(func() *sql.DB { return sql.OpenDB(errConnector{(&Pool{}).unopened()}) })
)
