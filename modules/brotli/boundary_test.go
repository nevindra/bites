package brotli_test

import (
	"bytes"
	"errors"
	"math"
	"strconv"
	"testing"

	abrotli "github.com/andybalholm/brotli"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/brotli"
)

// The row of the boundary table (issue #215) for Limits.MaxBody, "the longest body a request may
// have", as this Decoder is given it: a body that decodes to it is taken and one byte more is
// bites.ErrDecodedTooLarge.
func TestLimitsMaxBodyHoldsAtItAndOnePastItInADecodedBody(t *testing.T) {
	encode := func(body []byte) []byte {
		var b bytes.Buffer
		w := abrotli.NewWriter(&b)
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	for _, max := range []int64{1, 1 << 20, math.MaxInt64} { // 1 MiB is the default
		t.Run("MaxBody "+strconv.FormatInt(max, 10), func(t *testing.T) {
			at := int(min(max, 5<<20))
			got, err := brotli.Decoder().Decode(nil, encode(make([]byte, at)), max)
			if err != nil || len(got) != at {
				t.Fatalf("a body of %d bytes under MaxBody %d decoded to %d, %v", at, max, len(got), err)
			}
			if int64(at) < max {
				return
			}
			if _, err := brotli.Decoder().Decode(nil, encode(make([]byte, at+1)), max); !errors.Is(err, bites.ErrDecodedTooLarge) {
				t.Fatalf("a body one byte past MaxBody %d returned %v, want ErrDecodedTooLarge", max, err)
			}
		})
	}
}
