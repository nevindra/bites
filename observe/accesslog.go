// Package observe is what tells an operator what an app is doing: the access log, Prometheus
// metrics and the W3C trace of a request (ADR 0032, ADR 0059, ADR 0060, ADR 0124). Its access log
// and Metrics are bites.Observers, given with bites.Options.Observers:
//
//	m := observe.NewMetrics()
//	app := bites.New(bites.Options{Observers: []bites.Observer{observe.AccessLog(), m}})
//	observe.ServeMetrics(app.Require(isOperator), "/metrics", m)
package observe

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
)

// What this package needs of the core, fetched typed once (internal/coreapi).
var (
	reqAPI    = coreapi.GetReq[bites.App, bites.Request]()
	endTime   = reqAPI.EndTime
	appLogger = reqAPI.Logger
	setTrace  = reqAPI.SetTrace
)

// AccessLogOptions configures AccessLog.
type AccessLogOptions struct {
	// Logger receives the records; the app's own logger (Options.Logger) when nil.
	Logger *slog.Logger

	// Level is the level of every record; slog.LevelInfo, the zero value, by default. When the
	// logger is not enabled at this level the Observer does nothing at End, and allocates nothing.
	Level slog.Level

	// Path replaces the path of each record with what it returns, for a route whose path holds a
	// secret, such as a capability URL (a calendar feed, a download link, a password-reset link): it
	// is given the raw path, without the query, and returns what is logged in its place, usually
	// that path with the secret segment swapped for a placeholder. Nil means the raw path is logged.
	// It is called once for each logged request, on the goroutine that ends it, so it must be quick
	// and must not block; it is not called when the logger is not enabled at Level. A panic in it
	// is recovered and logged, and the record carries the path "[path function panicked]", never the
	// raw path, since a function that fails must not let a secret through. It does not change the
	// path the API document, a trace's span or the Observer of another module sees: modules/otel
	// has a Path of its own for the span.
	Path func(path string) string

	// Skip is the routes whose requests are not logged when they succeed, each the route's
	// pattern as Outcome.Route has it: with its Router's prefix and no method, "/metrics",
	// "/debug/pprof/" for a subtree mounted with stdhttp.Handle, "/assets/{path...}" for a Static
	// at "/assets". A request on such a route is still logged when something went wrong: a status
	// of 500 or more, a panic, a Stream or Events that failed after its status was sent, or a client
	// that left before its answer (Outcome.Abandoned); a 4xx, a 404 the handler or Static answered
	// included, is the client's mistake and stays skipped. A request no route matched (a 404 or a
	// 405 of the router, a preflight) has no pattern and is never skipped. Check refuses an entry that is not the pattern of a registered route,
	// naming the nearest, and an entry that is a path of Options.Health, whose probes are never
	// observed or logged; AccessLog panics for an empty entry, one without a leading slash and one
	// given twice. Nil, the zero value, logs every request.
	Skip []string

	// Headers is the request headers whose first value is added to each record as an attribute
	// keyed "header." and the name in lower case, "header.user-agent"; a header the request does
	// not carry adds nothing. The value is as sent: its length is bounded by the head limit of
	// Options.Limits, so it is not cut. At most eight names, each an RFC 9110 token, given once
	// (names are case-insensitive). A header that carries a credential is refused (Authorization,
	// Proxy-Authorization, Cookie, and any name holding token, secret, password, passwd, session,
	// api-key, apikey, csrf, xsrf, signature or auth): log who is calling with Request.AddLogAttrs
	// in the Provider that knows it, never the credential. Nil, the zero value, adds no header.
	Headers []string
}

// AccessLog is the access log of ADR 0032, an Observer (ADR 0051) given with
// Options.Observers: one slog record, "request", for each observed request, written when
// the request has really ended, with the attributes
//
//	method, path, status, size, duration, request_id (when a middleware set one),
//	trace_id and span_id (when the request has a Trace, ADR 0059),
//	streaming=true (an answer that is a Stream or an Events), abandoned=true (the client left),
//	panicked=true (a panic was answered with a 500),
//	header.<name> for each of AccessLogOptions.Headers the request carries,
//	then every attribute a Provider or middleware added with Request.AddLogAttrs, or a handler with AddLogAttrs(ctx, ...) (ADR 0023)
//
// The path is the raw path without the query, because a query is where secrets and personal data
// go; a secret that must travel in the path is kept out with AccessLogOptions.Path. status is what was sent: the real status of a stream, the 500 after a panic, the 503 of
// Timeout. size is the body bytes written, after gzip: the bytes a stream sent, the size of an
// answer a middleware made, 0 for a HEAD. duration is the Outcome's, from the parsed head to
// the last byte, on the app's clock; for a stream it is the stream's whole life. The record's
// time is End on the app's clock, and it has no source, which would be the same line of
// bites for every request.
//
// When the client left (ADR 0016) nothing reached it, status is whatever the chain left (0 when
// nothing) and size is 0, and the record has abandoned=true, which is how a vanished client
// differs from a failure of the server (ADR 0049). Every request that reaches the app is logged,
// 404, 405, a CORS preflight and a refusal by a middleware included, except a request that
// succeeded on a route of AccessLogOptions.Skip; the health and readiness probes of
// Options.Health are not observed and not logged.
//
// It panics when more than one options value is given, and for a Skip or Headers entry that
// AccessLogOptions refuses; Check refuses a Skip entry that names no route.
func AccessLog(opts ...AccessLogOptions) bites.Observer {
	var o AccessLogOptions
	switch len(opts) {
	case 0:
	case 1:
		o = opts[0]
	default:
		refuse("AccessLog", "%d options values were given; give one AccessLogOptions", len(opts))
	}
	l := &accessLog{o: o, where: coreapi.Where()}
	for i, p := range o.Skip {
		switch {
		case p == "":
			refuse("AccessLog", "Skip[%d] is empty: give the pattern of a route, such as \"/metrics\"", i)
		case p[0] != '/':
			refuse("AccessLog", "Skip[%d] %q does not start with a slash: give the route's pattern with its Router's prefix, such as \"/metrics\"", i, p)
		}
		if j := indexOf(o.Skip[:i], p, false); j >= 0 {
			refuse("AccessLog", "Skip[%d] %q is given twice (also Skip[%d]): give each route once", i, p, j)
		}
		if l.skip == nil {
			l.skip = make(map[string]struct{}, len(o.Skip))
		}
		l.skip[p] = struct{}{}
	}
	if len(o.Headers) > maxLoggedHeaders {
		refuse("AccessLog", "%d Headers were given, more than %d: each is an attribute of every record, so keep the few that say how a request came (User-Agent, a tenant or client header)", len(o.Headers), maxLoggedHeaders)
	}
	for i, h := range o.Headers {
		if !coreapi.IsToken(h) {
			refuse("AccessLog", "Headers[%d] %q is not an HTTP header name: use letters, digits and the symbols of RFC 9110 token, without spaces or colons", i, h)
		}
		if j := indexOf(o.Headers[:i], h, true); j >= 0 {
			refuse("AccessLog", "Headers[%d] %q is given twice (also Headers[%d], as names are case-insensitive): give each header once", i, h, j)
		}
		lower := strings.ToLower(h)
		if credentialHeader(lower) {
			refuse("AccessLog", "Headers[%d] %q carries a credential, which a log must never hold: log who is calling with Request.AddLogAttrs in the Provider that knows it (a user's or a key's id), never the credential", i, h)
		}
		l.heads = append(l.heads, loggedHeader{name: h, key: "header." + lower})
	}
	return l
}

// maxLoggedHeaders is the most AccessLogOptions.Headers holds, which sizes the record's buffer.
const maxLoggedHeaders = 8

// credentialWords are what a lower-case header name holds when its value is a credential.
var credentialWords = [...]string{"authorization", "cookie", "token", "secret", "password", "passwd", "session", "api-key", "apikey", "csrf", "xsrf", "signature", "auth"}

// credentialHeader reports whether the header called lower (in lower case) carries a credential,
// which AccessLogOptions.Headers refuses.
func credentialHeader(lower string) bool {
	for _, w := range credentialWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// indexOf is the index of s in list, compared without regard to case when fold, or -1.
func indexOf(list []string, s string, fold bool) int {
	for i, v := range list {
		if v == s || fold && strings.EqualFold(v, s) {
			return i
		}
	}
	return -1
}

// accessLog is the Observer AccessLog returns.
type accessLog struct {
	o     AccessLogOptions
	where string              // the call to AccessLog, for a refusal by Check
	skip  map[string]struct{} // Skip as a set; nil when it is empty
	heads []loggedHeader      // Headers, with their keys made once
}

// loggedHeader is a header of AccessLogOptions.Headers and the key of its attribute.
type loggedHeader struct{ name, key string }

// CheckRoutes refuses each Skip entry that is no route's pattern, given the patterns of the app's
// routes (what Outcome.Route can hold) and its health paths; Check calls it
// (coreapi.RouteChecker).
func (l *accessLog) CheckRoutes(patterns []string, health []coreapi.HealthPath) []string {
	var errs []string
	refuse := func(format string, args ...any) {
		errs = append(errs, "AccessLog: "+fmt.Sprintf(format, args...)+"\n\tregistered at "+l.where)
	}
next:
	for _, p := range l.o.Skip {
		for _, h := range health {
			if h.Path == p {
				refuse("Skip %q is the %s path of Options.Health, whose probes are never observed or logged: remove the entry", p, h.Name)
				continue next
			}
		}
		best, bestD := "", -1
		for _, q := range patterns {
			if q == p {
				continue next
			}
			if d := coreapi.EditDistance(p, q); bestD < 0 || d < bestD {
				best, bestD = q, d
			}
		}
		if best == "" {
			refuse("Skip %q is not the pattern of a route, and the app has no route: remove the entry", p)
			continue
		}
		refuse("Skip %q is not the pattern of any route, so it would skip nothing: did you mean %q? An entry is the route's pattern with its Router's prefix and no method, as Outcome.Route has it", p, best)
	}
	return errs
}

// skipped reports whether the request is not logged: it succeeded on a route of Skip.
func (l *accessLog) skipped(out *bites.Outcome) bool {
	if l.skip == nil || out.Status >= 500 || out.Panicked || out.Abandoned || out.Err != nil && out.Streamed && out.Status < 400 {
		return false
	}
	_, ok := l.skip[out.Route]
	return ok
}

// Start adds nothing: the record is written at End.
func (l *accessLog) Start(ctx context.Context, _ bites.Request) context.Context { return ctx }

// End writes the record.
func (l *accessLog) End(ctx context.Context, req bites.Request, out bites.Outcome) {
	if l.skipped(&out) {
		return
	}
	lg := l.o.Logger
	if lg == nil {
		lg = appLogger(req)
	}
	if !lg.Enabled(ctx, l.o.Level) {
		return
	}
	// Room for every attribute End adds itself, so the slice grows only for those of AddLogAttrs:
	// five, request_id, trace_id and span_id, three flags and error (12), and the headers.
	var buf [12 + maxLoggedHeaders]slog.Attr
	at := append(buf[:0],
		slog.String("method", req.Method()),
		slog.String("path", pathOf(l.o.Path, ctx, lg, req.Path())),
		slog.Int("status", out.Status),
		slog.Int64("size", out.Written),
		slog.Duration("duration", out.Duration),
	)
	if id := req.RequestID(); id != "" {
		at = append(at, slog.String("request_id", id))
	}
	if id, span := traceHex(ctx); id != "" {
		at = append(at, slog.String("trace_id", id), slog.String("span_id", span))
	}
	if out.Streamed {
		at = append(at, slog.Bool("streaming", true))
	}
	if out.Abandoned {
		at = append(at, slog.Bool("abandoned", true))
	}
	if out.Panicked {
		at = append(at, slog.Bool("panicked", true))
	}
	if out.Err != nil {
		// The application's error, so the access line of a failure says why on its own; only a
		// failed request pays for the text (ADR 0051).
		text, _ := errorText(out.Err)
		at = append(at, slog.String("error", text))
	}
	for _, h := range l.heads {
		if v := req.Header(h.name); v != "" {
			at = append(at, slog.String(h.key, v))
		}
	}
	at = req.AppendLogAttrs(at)
	// The record is built here rather than by LogAttrs: its time is the End the Outcome was
	// measured to, on the app's clock, and it has no source, which would be this line for every
	// request. That spares a clock read and runtime.Callers (docs/research/hotpath-mac at 4d6702c).
	r := slog.NewRecord(endTime(req), l.o.Level, "request", 0)
	r.AddAttrs(at...)
	lg.Handler().Handle(ctx, r)
}

// errorText is err.Error(), or, when that panics, a text naming the type and false: a nil pointer
// returned as an error is not a nil error, and its Error may need the receiver. An Observer's End
// that panics loses its record or its span and closes the connection.
func errorText(err error) (text string, ok bool) {
	defer func() {
		if recover() != nil {
			text, ok = fmt.Sprintf("error text unavailable: %T panicked in Error", err), false
		}
	}()
	return err.Error(), true
}

// pathOf is the path to log: the raw one, or what AccessLogOptions.Path makes of it.
func pathOf(fn func(string) string, ctx context.Context, lg *slog.Logger, raw string) (out string) {
	if fn == nil {
		return raw
	}
	defer func() {
		if r := recover(); r != nil {
			out = "[path function panicked]"
			lg.ErrorContext(ctx, "bites: AccessLogOptions.Path panicked, so the record carries no path", "panic", r)
		}
	}()
	return fn(raw)
}

// refuse panics with a *bites.RegistrationError for a constructor fn ("AccessLog") that was
// given a configuration that cannot work (ADR 0007), naming the application's line.
func refuse(fn, format string, args ...any) {
	coreapi.Fail(fn + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + coreapi.Where())
}
