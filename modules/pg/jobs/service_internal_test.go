package jobs

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
)

// lostBeatDB is a database whose heartbeat fails after during has run: a statement that hung and
// then lost its connection. Only Query, the heartbeat's method, may be called.
type lostBeatDB struct {
	pg.DB
	during func()
}

func (d lostBeatDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	d.during()
	return nil, errors.New("the connection was lost")
}

func TestAFailedHeartbeatCancelsAJobWhoseLeaseRanOutWhileTheStatementWaited(t *testing.T) {
	clk := bitetest.NewClock()
	c := NewWith(lostBeatDB{during: func() { clk.Advance(2 * time.Second) }}, Options{Clock: clk, Lease: 6 * time.Second, Log: slog.New(slog.DiscardHandler)})
	ranOut, cancelRanOut := context.WithCancelCause(context.Background())
	holds, cancelHolds := context.WithCancelCause(context.Background())
	r := &runner{c: c, vals: context.Background(), held: map[uuid.UUID]*held{
		{1}: {until: clk.Now().Add(time.Second), cancel: cancelRanOut}, // ends during the statement
		{2}: {until: clk.Now().Add(time.Minute), cancel: cancelHolds},
	}}
	r.beat()
	if !errors.Is(context.Cause(ranOut), ErrLost) {
		t.Fatalf("the job whose lease ran out during the failed heartbeat has cause %v, want ErrLost", context.Cause(ranOut))
	}
	if holds.Err() != nil {
		t.Fatalf("the job whose lease still holds was cancelled: %v", context.Cause(holds))
	}
}
