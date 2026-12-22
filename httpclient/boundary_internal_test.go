package httpclient

import (
	"math"
	"net/http"
	"strconv"
	"testing"
)

// The row of the boundary table (issue #215) for Options.MaxIdleConnsPerHost: "the most idle
// connections kept per host on the default transport, 32 when zero". It is http.Transport's to
// keep, so the row reads what the Transport was given.
func TestOptionsMaxIdleConnsPerHostReachesTheTransport(t *testing.T) {
	for _, m := range []struct{ set, stated int }{{1, 1}, {0, 32}, {math.MaxInt, math.MaxInt}} {
		t.Run(strconv.Itoa(m.stated), func(t *testing.T) {
			if got := New(Options{MaxIdleConnsPerHost: m.set}).rt.(*http.Transport).MaxIdleConnsPerHost; got != m.stated {
				t.Fatalf("MaxIdleConnsPerHost %d: the Transport keeps %d, want %d", m.set, got, m.stated)
			}
		})
	}
}
