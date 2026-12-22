package observe

import (
	"math"
	"strconv"
	"testing"
)

// The row of the boundary table (issue #215) for MetricsOptions.MaxSeries: "the most series the
// Metrics keeps, the label sets (method, route, code) of requests and the routes of WebSockets
// counted together; a request or a socket's event that would add one more is counted in
// bites_metrics_dropped_total instead. Zero is 10,000."
func TestMetricsOptionsMaxSeriesHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated int }{{1, 1}, {100, 100}, {0, 10_000}, {math.MaxInt, math.MaxInt}} {
		t.Run("MaxSeries "+strconv.Itoa(m.stated), func(t *testing.T) {
			metrics := NewMetrics(MetricsOptions{MaxSeries: m.set})
			route := func(i int) seriesKey { return seriesKey{method: "GET", route: "/" + strconv.Itoa(i), code: 200} }
			n := min(m.stated, 10_000)
			// One series in ten is a socket's, since the two are counted together.
			for i := range n {
				if i%10 == 9 {
					if metrics.sock(route(i).route) == nil {
						t.Fatalf("series %d of MaxSeries %d, a socket route, was dropped", i+1, m.stated)
					}
				} else if metrics.lookup(route(i)) == nil {
					t.Fatalf("series %d of MaxSeries %d was dropped", i+1, m.stated)
				}
			}
			if n < m.stated {
				return
			}
			if metrics.lookup(route(n)) != nil {
				t.Fatalf("series %d, one past MaxSeries %d, was kept", n+1, m.stated)
			}
			if metrics.sock(route(n).route) != nil {
				t.Fatalf("a socket route past MaxSeries %d was kept", m.stated)
			}
			if metrics.lookup(route(0)) == nil {
				t.Fatalf("a series already kept was dropped at MaxSeries %d", m.stated)
			}
		})
	}
}
