package pg

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/nevindra/bites"
)

// The row of the boundary table (issue #215) for Options.MaxConns: "the most connections the pool
// opens; 0 is 10". With all of them held, the statement one past it waits AcquireTimeout and is
// ErrBusy.
func TestOptionsMaxConnsHoldsAtItAndOnePastIt(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	for _, m := range []struct{ set, stated int }{{1, 1}, {3, 3}, {0, 10}} {
		t.Run("MaxConns "+strconv.Itoa(m.stated), func(t *testing.T) {
			p := Open(bites.NewSecret(os.Getenv("BITES_PG_URL")), Options{MaxConns: int32(m.set), AcquireTimeout: 100 * time.Millisecond})
			defer p.Close()
			ctx := context.Background()
			for i := range m.stated {
				tx, err := p.Begin(ctx)
				if err != nil {
					t.Fatalf("connection %d of MaxConns %d: %v", i+1, m.stated, err)
				}
				defer tx.Rollback(ctx)
			}
			if _, err := p.Exec(ctx, `SELECT 1`); !errors.Is(err, ErrBusy) {
				t.Fatalf("a statement with all %d connections held returned %v, want ErrBusy", m.stated, err)
			}
		})
	}
}
