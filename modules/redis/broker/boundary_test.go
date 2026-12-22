package broker_test

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/nevindra/bites/modules/redis/broker"
	"github.com/nevindra/bites/realtime"
)

// The row of the boundary table (issue #215) for Options.MaxPayload: "the largest payload, in
// bytes, a Publish carries; one byte more is a" *realtime.PayloadError. Zero means 1 MiB.
func TestOptionsMaxPayloadHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated int }{{10, 10}, {0, broker.DefaultMaxPayload}, {4 << 20, 4 << 20}} {
		t.Run("MaxPayload "+strconv.Itoa(m.stated), func(t *testing.T) {
			b := broker.NewWith(newClient(t, ""), broker.Options{MaxPayload: m.set})
			defer b.Close()
			if err := b.Publish(context.Background(), "boundary", make([]byte, m.stated)); err != nil {
				t.Fatalf("a payload of MaxPayload %d returned %v", m.stated, err)
			}
			var pe *realtime.PayloadError
			if err := b.Publish(context.Background(), "boundary", make([]byte, m.stated+1)); !errors.As(err, &pe) || pe.Limit != m.stated {
				t.Fatalf("a payload one byte past MaxPayload %d returned %v", m.stated, err)
			}
		})
	}
}
