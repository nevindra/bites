package observe

import (
	"cmp"
	"context"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
)

var serveBuiltin = coreapi.GetRoutes[bites.Router, bites.RouteOption, bites.Policy, bites.Request]().ServeBuiltin

// MetricsOptions configures NewMetrics.
type MetricsOptions struct {
	// Buckets are the upper bounds of the duration histogram, in increasing order. Nil is the
	// Prometheus default: 5, 10, 25, 50, 100, 250 and 500 ms, 1, 2.5, 5 and 10 s.
	Buckets []time.Duration
	// MaxSeries is the most series the Metrics keeps, the label sets (method, route, code) of
	// requests and the routes of WebSockets counted together; a request or a socket's event that
	// would add one more is counted in bites_metrics_dropped_total instead. Zero is 10,000. The
	// label set is bounded by the app's routes already (ADR 0060); this is the hard ceiling behind
	// that bound.
	MaxSeries int
}

// defaultBuckets are the default upper bounds of Prometheus' client libraries.
var defaultBuckets = []time.Duration{
	5 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond, 50 * time.Millisecond,
	100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond,
	time.Second, 2500 * time.Millisecond, 5 * time.Second, 10 * time.Second,
}

const (
	defaultMaxSeries = 10000
	metricsShards    = 64
)

type seriesShard struct {
	m atomic.Pointer[map[seriesKey]*series]
	_ [56]byte
}

// Metrics is an Observer (ADR 0051) that counts requests by method, route pattern and status
// code and measures their duration, and writes what it counted in the Prometheus text exposition
// format, version 0.0.4, with no dependency (ADR 0060). Give it to the app with Options.Observers and
// serve it with ServeMetrics:
//
//	m := observe.NewMetrics()
//	app := bites.New(bites.Options{Observers: []bites.Observer{observe.AccessLog(), m}})
//	observe.ServeMetrics(app.Require(isOperator), "/metrics", m)
//
// The families are http_server_request_duration_seconds (a histogram, from the parsed head to
// the last byte), http_server_request_body_bytes_total and http_server_response_body_bytes_total
// (counters, the response's after gzip), all three labelled method, route and code;
// http_server_abandoned_requests_total and bites_requests_shed_total (the requests a
// limit.Concurrency refused, ADR 0091), both labelled method and route; http_server_requests_active, a
// gauge; and bites_metrics_dropped_total.
//
// Metrics is also a SocketObserver (ADR 0063) and counts WebSockets by route: the gauge
// bites_websocket_connections_open, the counters bites_websocket_connections_opened_total,
// bites_websocket_connections_closed_total (also labelled reason, one of the CloseCause strings:
// client, server, handler_error, queue_full, pong_timeout, shutdown, client_fault, lost) and
// bites_websocket_pongs_missed_total. The route label is a registered pattern, so these are
// bounded by the app, and they share MaxSeries with the request series. They cost nothing on the
// HTTP request path.
//
// The labels are bounded by the app, never by the client: route is a registered pattern, or ""
// for a 404, a 405 and an answer given before the match; method is one of the nine standard
// methods or "OTHER"; code is a status the app answered. A request abandoned before its answer
// reached the client, unless that answer was streamed, is counted only in
// http_server_abandoned_requests_total, whatever status the app had chosen.
//
// End costs a map lookup and a few atomic additions and allocates nothing once its label set
// exists; the first request of a label set copies the map of series. One Metrics may observe
// several apps; their series are added together.
type Metrics struct {
	bounds []int64  // the buckets' upper bounds, in nanoseconds
	les    []string // the same, as the le label writes them, in seconds
	max    int

	shards      [metricsShards]seriesShard
	mu          sync.Mutex // held to add a series or rebuild sorted snapshots
	seriesCount int        // guarded by mu
	allSeries   []*series  // guarded by mu
	sorted      atomic.Pointer[[]*series]
	dirty       atomic.Bool
	active      atomic.Int64
	dropped     atomic.Uint64

	socks       atomic.Pointer[map[string]*sockSeries] // by route, copied on write
	sortedSocks atomic.Pointer[[]*sockSeries]
	socksDirty  atomic.Bool
}

// sockSeries is one WebSocket route's counts (ADR 0063).
type sockSeries struct {
	route      string
	routeLabel string // `route="<escaped>"`
	open       atomic.Int64
	opened     atomic.Uint64
	missed     atomic.Uint64
	closed     [wsCauses]atomic.Uint64 // by CloseCause - 1
}

// wsCauses is the number of CloseCause values.
const wsCauses = int(bites.CauseLost)

type seriesKey struct {
	method, route string
	code          int32
}

type series struct {
	key       seriesKey
	labelCode string          // `method="...",route="...",code="..."`
	labelBase string          // `method="...",route="..."`
	buckets   []atomic.Uint64 // one per bound, then +Inf; not cumulative
	sum       atomic.Int64    // nanoseconds
	read      atomic.Uint64
	written   atomic.Uint64
	abandoned atomic.Uint64
	shed      atomic.Uint64 // answered by a limit.Concurrency's refusal (limit.ErrShed)
}

// NewMetrics returns a Metrics. It panics when more than one options value is given, a bucket is
// not positive or not above the one before, or MaxSeries is negative.
func NewMetrics(opts ...MetricsOptions) *Metrics {
	var o MetricsOptions
	switch len(opts) {
	case 0:
	case 1:
		o = opts[0]
	default:
		refuse("NewMetrics", "%d options values were given; give one MetricsOptions", len(opts))
	}
	bs := o.Buckets
	if bs == nil {
		bs = defaultBuckets
	}
	if len(bs) == 0 {
		refuse("NewMetrics", "Buckets is empty: give at least one upper bound, or nil for the default")
	}
	for i, b := range bs {
		if b <= 0 {
			refuse("NewMetrics", "Buckets[%d] is %v, which is not an upper bound: give positive durations in increasing order", i, b)
		}
		if i > 0 && b <= bs[i-1] {
			refuse("NewMetrics", "Buckets[%d] is %v, which is not above Buckets[%d] (%v): give the bounds in increasing order, each once", i, b, i-1, bs[i-1])
		}
	}
	if o.MaxSeries < 0 {
		refuse("NewMetrics", "MaxSeries is %d, which is not a limit: give a positive number of series, or zero for the default of 10,000", o.MaxSeries)
	}
	m := &Metrics{max: cmp.Or(o.MaxSeries, defaultMaxSeries)}
	for _, b := range bs {
		m.bounds = append(m.bounds, int64(b))
		m.les = append(m.les, strconv.FormatFloat(b.Seconds(), 'f', -1, 64))
	}
	empty := map[seriesKey]*series{}
	for i := range m.shards {
		m.shards[i].m.Store(&empty)
	}
	var noSeries []*series
	m.sorted.Store(&noSeries)
	noSocks := map[string]*sockSeries{}
	m.socks.Store(&noSocks)
	var noSockList []*sockSeries
	m.sortedSocks.Store(&noSockList)
	return m
}

func seriesShardIdx(k seriesKey) uint32 {
	const (
		offset32 = 2166136261
		prime32  = 16777619
	)
	h := uint32(offset32)
	for i := 0; i < len(k.method); i++ {
		h ^= uint32(k.method[i])
		h *= prime32
	}
	h ^= 0xff
	h *= prime32
	for i := 0; i < len(k.route); i++ {
		h ^= uint32(k.route[i])
		h *= prime32
	}
	h ^= uint32(k.code)
	h *= prime32
	return h & (metricsShards - 1)
}

func formatSeriesLabels(k seriesKey) (base, withCode string) {
	var buf [128]byte
	b := append(buf[:0], `method="`...)
	b = appendLabelValue(b, k.method)
	b = append(b, `",route="`...)
	b = appendLabelValue(b, k.route)
	b = append(b, '"')
	base = string(b)
	b = append(b, `,code="`...)
	b = strconv.AppendInt(b, int64(k.code), 10)
	b = append(b, '"')
	return base, string(b)
}

// sock finds the counts of a WebSocket route, adding them when there is room; nil when MaxSeries is
// reached, in which case the event is counted in bites_metrics_dropped_total.
func (m *Metrics) sock(route string) *sockSeries {
	if s := (*m.socks.Load())[route]; s != nil {
		return s
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old := *m.socks.Load()
	if s := old[route]; s != nil {
		return s
	}
	if m.seriesCount+len(old) >= m.max {
		m.dropped.Add(1)
		return nil
	}
	var buf [64]byte
	lb := append(buf[:0], `route="`...)
	lb = appendLabelValue(lb, route)
	lb = append(lb, '"')
	s := &sockSeries{route: route, routeLabel: string(lb)}
	next := make(map[string]*sockSeries, len(old)+1)
	for k, v := range old {
		next[k] = v
	}
	next[route] = s
	m.socks.Store(&next)
	m.socksDirty.Store(true)
	return s
}

// SocketOpened counts the socket as open.
func (m *Metrics) SocketOpened(route string) {
	if s := m.sock(route); s != nil {
		s.open.Add(1)
		s.opened.Add(1)
	}
}

// SocketClosed counts the close under its cause, and the socket as no longer open.
func (m *Metrics) SocketClosed(route string, info bites.CloseInfo) {
	if s := m.sock(route); s != nil {
		s.open.Add(-1)
		if i := int(info.Cause) - 1; i >= 0 && i < wsCauses {
			s.closed[i].Add(1)
		}
	}
}

// SocketPongMissed counts a ping the client did not answer.
func (m *Metrics) SocketPongMissed(route string) {
	if s := m.sock(route); s != nil {
		s.missed.Add(1)
	}
}

// Start counts the request as active.
func (m *Metrics) Start(ctx context.Context, _ bites.Request) context.Context {
	m.active.Add(1)
	return ctx
}

// End counts the request in its series.
func (m *Metrics) End(_ context.Context, req bites.Request, out bites.Outcome) {
	m.active.Add(-1)
	code := out.Status
	if out.Abandoned && !out.Streamed {
		code = 0 // the answer did not reach the client: no code to count it under
	}
	s := m.lookup(seriesKey{method: metricMethod(req.Method()), route: out.Route, code: int32(code)})
	if s == nil {
		m.dropped.Add(1)
		return
	}
	if out.Abandoned {
		s.abandoned.Add(1)
	}
	if out.Err != nil && errors.Is(out.Err, coreapi.ErrShed) {
		s.shed.Add(1)
	}
	if code == 0 {
		return // nothing was answered
	}
	d := int64(out.Duration)
	i := 0
	for i < len(m.bounds) && d > m.bounds[i] {
		i++
	}
	s.buckets[i].Add(1)
	s.sum.Add(d)
	s.read.Add(uint64(max(out.Read, 0)))
	s.written.Add(uint64(max(out.Written, 0)))
}

// lookup finds the series of k, adding it when there is room; nil when MaxSeries is reached.
func (m *Metrics) lookup(k seriesKey) *series {
	sh := &m.shards[seriesShardIdx(k)]
	if s := (*sh.m.Load())[k]; s != nil {
		return s
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old := *sh.m.Load()
	if s := old[k]; s != nil {
		return s
	}
	if m.seriesCount+len(*m.socks.Load()) >= m.max {
		return nil
	}
	base, withCode := formatSeriesLabels(k)
	s := &series{
		key:       k,
		labelBase: base,
		labelCode: withCode,
		buckets:   make([]atomic.Uint64, len(m.bounds)+1),
	}
	next := make(map[seriesKey]*series, len(old)+1)
	for kk, v := range old {
		next[kk] = v
	}
	next[k] = s
	sh.m.Store(&next)
	m.seriesCount++
	m.allSeries = append(m.allSeries, s)
	m.dirty.Store(true)
	return s
}

func (m *Metrics) sortedSeries() []*series {
	if !m.dirty.Load() {
		return *m.sorted.Load()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.dirty.Load() {
		return *m.sorted.Load()
	}
	list := make([]*series, len(m.allSeries))
	copy(list, m.allSeries)
	slices.SortFunc(list, func(a, b *series) int {
		return cmp.Or(cmp.Compare(a.key.method, b.key.method), cmp.Compare(a.key.route, b.key.route), cmp.Compare(a.key.code, b.key.code))
	})
	m.sorted.Store(&list)
	m.dirty.Store(false)
	return list
}

func (m *Metrics) sortedSockSeries() []*sockSeries {
	if !m.socksDirty.Load() {
		return *m.sortedSocks.Load()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.socksDirty.Load() {
		return *m.sortedSocks.Load()
	}
	snap := *m.socks.Load()
	list := make([]*sockSeries, 0, len(snap))
	for _, s := range snap {
		list = append(list, s)
	}
	slices.SortFunc(list, func(a, b *sockSeries) int {
		return cmp.Compare(a.route, b.route)
	})
	m.sortedSocks.Store(&list)
	m.socksDirty.Store(false)
	return list
}

// metricMethod bounds the method label: a client may send any token as a method.
func metricMethod(m string) string {
	switch m {
	case "GET", "HEAD", "POST", "PUT", "DELETE", "CONNECT", "OPTIONS", "TRACE", "PATCH":
		return m
	}
	return "OTHER"
}

// MetricsContentType is the Content-Type of the Prometheus text exposition format, version 0.0.4.
const MetricsContentType = "text/plain; version=0.0.4; charset=utf-8"

// WriteTo writes the metrics in the Prometheus text exposition format, version 0.0.4, to w: the
// series sorted by method, route and code, so two scrapes of the same counts are the same bytes.
func (m *Metrics) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write(m.appendText(nil))
	return int64(n), err
}

func (m *Metrics) appendText(b []byte) []byte {
	list := m.sortedSeries()
	socks := m.sortedSockSeries()
	if need := 1024 + len(list)*(len(m.les)*112+512) + len(socks)*768; cap(b)-len(b) < need {
		nb := make([]byte, len(b), len(b)+need)
		copy(nb, b)
		b = nb
	}

	b = append(b, "# HELP http_server_requests_active Requests being served: their head was parsed and their answer has not ended.\n# TYPE http_server_requests_active gauge\nhttp_server_requests_active "...)
	b = strconv.AppendInt(b, m.active.Load(), 10)
	b = append(b, '\n')

	const dur = "http_server_request_duration_seconds"
	b = append(b, "# HELP "+dur+" Time from the parsed head to the last byte of the answer.\n# TYPE "+dur+" histogram\n"...)
	for _, s := range list {
		if s.key.code == 0 {
			continue
		}
		var cum uint64
		for i := range s.buckets {
			cum += s.buckets[i].Load()
			b = append(b, dur+"_bucket{"...)
			b = append(b, s.labelCode...)
			b = append(b, `,le="`...)
			if i < len(m.les) {
				b = append(b, m.les[i]...)
			} else {
				b = append(b, "+Inf"...)
			}
			b = append(b, `"} `...)
			b = strconv.AppendUint(b, cum, 10)
			b = append(b, '\n')
		}
		b = append(b, dur+"_sum{"...)
		b = append(b, s.labelCode...)
		b = append(b, "} "...)
		b = strconv.AppendFloat(b, float64(s.sum.Load())/1e9, 'f', -1, 64)
		b = append(b, '\n')
		b = append(b, dur+"_count{"...)
		b = append(b, s.labelCode...)
		b = append(b, "} "...)
		b = strconv.AppendUint(b, cum, 10)
		b = append(b, '\n')
	}

	b = append(b, "# HELP http_server_request_body_bytes_total Body bytes read from the client.\n# TYPE http_server_request_body_bytes_total counter\n"...)
	for _, s := range list {
		if s.key.code == 0 {
			continue
		}
		b = append(b, "http_server_request_body_bytes_total{"...)
		b = append(b, s.labelCode...)
		b = append(b, "} "...)
		b = strconv.AppendUint(b, s.read.Load(), 10)
		b = append(b, '\n')
	}

	b = append(b, "# HELP http_server_response_body_bytes_total Body bytes written to the client, after gzip.\n# TYPE http_server_response_body_bytes_total counter\n"...)
	for _, s := range list {
		if s.key.code == 0 {
			continue
		}
		b = append(b, "http_server_response_body_bytes_total{"...)
		b = append(b, s.labelCode...)
		b = append(b, "} "...)
		b = strconv.AppendUint(b, s.written.Load(), 10)
		b = append(b, '\n')
	}

	const ab = "http_server_abandoned_requests_total"
	b = append(b, "# HELP "+ab+" Requests whose client left, or stopped reading, before the answer reached it whole.\n# TYPE "+ab+" counter\n"...)
	for i := 0; i < len(list); {
		s := list[i]
		var n uint64
		for ; i < len(list) && list[i].key.method == s.key.method && list[i].key.route == s.key.route; i++ {
			n += list[i].abandoned.Load()
		}
		b = append(b, ab+"{"...)
		b = append(b, s.labelBase...)
		b = append(b, "} "...)
		b = strconv.AppendUint(b, n, 10)
		b = append(b, '\n')
	}

	const sh = "bites_requests_shed_total"
	b = append(b, "# HELP "+sh+" Requests a limit.Concurrency refused with a 503, because its backlog was full, its MaxWait passed or Shutdown began.\n# TYPE "+sh+" counter\n"...)
	for i := 0; i < len(list); {
		s := list[i]
		var n uint64
		for ; i < len(list) && list[i].key.method == s.key.method && list[i].key.route == s.key.route; i++ {
			n += list[i].shed.Load()
		}
		b = append(b, sh+"{"...)
		b = append(b, s.labelBase...)
		b = append(b, "} "...)
		b = strconv.AppendUint(b, n, 10)
		b = append(b, '\n')
	}

	b = m.appendSockets(b, socks)

	b = append(b, "# HELP bites_metrics_dropped_total Requests not counted because MaxSeries was reached.\n# TYPE bites_metrics_dropped_total counter\nbites_metrics_dropped_total "...)
	b = strconv.AppendUint(b, m.dropped.Load(), 10)
	return append(b, '\n')
}

// appendLabelValue escapes a label value as the text format requires: a backslash, a double
// quote and a line feed.
func appendLabelValue(b []byte, v string) []byte {
	if !strings.ContainsAny(v, "\\\"\n") {
		return append(b, v...)
	}
	for i := 0; i < len(v); i++ {
		switch c := v[i]; c {
		case '\\':
			b = append(b, `\\`...)
		case '"':
			b = append(b, `\"`...)
		case '\n':
			b = append(b, `\n`...)
		default:
			b = append(b, c)
		}
	}
	return b
}

// BuiltinMetrics is the bites.RouteInfo.Builtin of the route ServeMetrics adds. A function given
// to bites.UseEach compares with it to exempt the route by name.
const BuiltinMetrics = "metrics"

// ServeMetrics answers GET path, below r's prefix, with what m counted in the Prometheus text
// exposition format (ADR 0060), with r's policies. It is not in the API document. To keep it off
// the public listener, serve it from a second App on an internal one. opts takes bites.Use and
// bites.UseEach; what else a Router's Defaults gives is skipped. A nil r panics here; a nil m, or a path that does not start with a slash or has
// a wildcard, query or fragment, is refused by Check.
func ServeMetrics(r *bites.Router, path string, m *Metrics, opts ...bites.RouteOption) {
	if r == nil {
		refuse("ServeMetrics", "the Router is nil: give the one from app.Public() or app.Require(...)")
	}
	b := coreapi.Builtin{Call: "ServeMetrics", Name: BuiltinMetrics, Path: path, ContentType: MetricsContentType}
	if m == nil {
		b.Problem = "the Metrics is nil: make one with NewMetrics and give the same one to Options.Observers"
	} else {
		b.Write = m.appendText
	}
	serveBuiltin(r, b, opts)
}

// appendSockets writes the WebSocket families (ADR 0063), the routes sorted so that two scrapes of
// the same counts are the same bytes.
func (m *Metrics) appendSockets(b []byte, socks []*sockSeries) []byte {
	b = append(b, "# HELP bites_websocket_connections_open WebSockets open: their 101 was written and they have not ended.\n# TYPE bites_websocket_connections_open gauge\n"...)
	for _, s := range socks {
		b = append(b, "bites_websocket_connections_open{"...)
		b = append(b, s.routeLabel...)
		b = append(b, "} "...)
		b = strconv.AppendInt(b, s.open.Load(), 10)
		b = append(b, '\n')
	}
	b = append(b, "# HELP bites_websocket_connections_opened_total WebSockets opened.\n# TYPE bites_websocket_connections_opened_total counter\n"...)
	for _, s := range socks {
		b = append(b, "bites_websocket_connections_opened_total{"...)
		b = append(b, s.routeLabel...)
		b = append(b, "} "...)
		b = strconv.AppendUint(b, s.opened.Load(), 10)
		b = append(b, '\n')
	}
	const cl = "bites_websocket_connections_closed_total"
	b = append(b, "# HELP "+cl+" WebSockets closed, by why: client, server, handler_error, queue_full, pong_timeout, shutdown, client_fault or lost.\n# TYPE "+cl+" counter\n"...)
	for _, s := range socks {
		for i := range s.closed {
			b = append(b, cl+"{"...)
			b = append(b, s.routeLabel...)
			b = append(b, `,reason="`...)
			b = append(b, bites.CloseCause(i+1).String()...)
			b = append(b, `"} `...)
			b = strconv.AppendUint(b, s.closed[i].Load(), 10)
			b = append(b, '\n')
		}
	}
	b = append(b, "# HELP bites_websocket_pongs_missed_total Pings a WebSocket did not answer before the next heartbeat tick.\n# TYPE bites_websocket_pongs_missed_total counter\n"...)
	for _, s := range socks {
		b = append(b, "bites_websocket_pongs_missed_total{"...)
		b = append(b, s.routeLabel...)
		b = append(b, "} "...)
		b = strconv.AppendUint(b, s.missed.Load(), 10)
		b = append(b, '\n')
	}
	return b
}
