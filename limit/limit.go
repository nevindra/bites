// Package limit bounds what a client or the whole app may ask of it: a Rate limits requests by
// key with a token bucket (ADR 0055), and a Concurrency bounds how many requests run at once,
// queues a few and answers the rest 503 (ADR 0091). Each is a bites.Middleware itself, given to
// the app, a group or a route with Use; a Rate is also called from a Provider or a handler with
// Allow, for a key known only once they run.
//
//	perIP := limit.NewRate(limit.RateOptions{Name: "api", Limit: 100, Period: time.Minute})
//	reports := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 8})
//	app.Use(perIP)
//	app.Public().Get("/reports/{id}", getReport, bites.Use(reports))
//
// One limiter given to several scopes is one limit they share; a limiter for each scope is a
// limit for each. Two different limiters of one kind that the app is given (with Use on the app,
// a group or a route) may not share a Name: that is refused at Registration, naming both places.
// A Rate used only through Allow is not given to the app, so Registration cannot see it; its Name
// is still what a shared Store keeps its buckets under.
//
// The package is part of the core and imports only the standard library and bites. What it needs
// that only bites can give (the room the RateLimit header takes in the request's slab, the app a
// request is served by and its Shutdown, the 503 documented as the load shed answer) goes through
// an internal package bites fills when it is imported, so none of it is open to an application's
// middleware (ADR 0022).
package limit

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/limithook"
)

// The doors bites opened in internal/limithook, asserted once: bites is initialised before this
// package, since this package imports it.
var (
	describe   = limithook.Describe.(func(limithook.Decl) bites.MiddlewareInfo)
	reserve    = limithook.Reserve.(func(bites.Request, int) []byte)
	appOf      = limithook.AppOf.(func(bites.Request) *bites.App)
	loggerOf   = limithook.Logger.(func(*bites.App) *slog.Logger)
	onShutdown = limithook.OnShutdown.(func(*bites.App, func()) bool)
	refusal    = limithook.Refuse.(func(string) error)
)

// refuse panics with a *bites.RegistrationError for a limiter given a configuration that cannot
// work (ADR 0007). fn is the constructor ("limit.NewRate"), and the message ends with the line
// the application called it from.
func refuse(fn, format string, args ...any) {
	panic(refusal(fn + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + callerWhere()))
}

// pkgDir is this package's source directory, how callerWhere tells its own frames from the
// application's.
var pkgDir = func() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(file)
}()

// callerWhere is "file.go:line" of the first frame outside this package's own non-test files.
func callerWhere() string {
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if f.File != "" && !(filepath.Dir(f.File) == pkgDir && !strings.HasSuffix(f.File, "_test.go")) {
			return fmt.Sprintf("%s:%d", filepath.Base(f.File), f.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

// isName reports whether s is made only of letters, digits, '-' and '_'.
func isName(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
