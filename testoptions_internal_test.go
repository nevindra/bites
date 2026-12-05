package bites

import "log/slog"

// The internal tests set an app the way New's Options do, on an app they built: Option and the
// With functions below apply one setting each, through the same checks Options goes through.
type Option = option

func WithObserver(obs ...Observer) Option        { return withObserver(obs, "test") }
func WithHealth(h Health) Option                 { return withHealth(h, "test") }
func WithTraceContext(tc TraceContext) Option    { return withTraceContext(tc, "test") }
func WithTrustedProxies(p TrustedProxies) Option { return withTrustedProxies(p, "test") }
func WithoutParking() Option                     { return func(a *App) { a.noPark = true } }
func WithErrorMapper(fn func(error) *StatusError) Option {
	return func(a *App) { a.errMappers = append(a.errMappers, fn) }
}
func WithLogger(l *slog.Logger) Option { return func(a *App) { a.log = l; a.info.Log = l } }
func WithClock(c Clock) Option         { return func(a *App) { a.clk = c; a.info.Clock = c } }

// newWith is New with the settings opts apply.
func newWith(opts ...Option) *App {
	a := New()
	for _, o := range opts {
		o(a)
	}
	return a
}

func WithHosts(hosts ...string) Option { return withHosts(hosts, "test") }
