package bites

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/migrate"
)

// Components (ADR 0079, decisions D9). A Component is what App.Manage takes: a value with a name
// and a lifetime. What the app does with one is decided by the methods it has besides
// ComponentName, each found by assertion as io.WriterTo is. At start the app runs, in Manage order:
// the Migrator's Migrate with every set of every MigrationSource (the sets of a MigrationTarget on
// its own database), every Check, then every Run in
// its own goroutine; then it serves requests. /readyz is the AND of every Ready. At stop it
// drains (every Drain beside the drain of the requests), cancels the Run contexts in reverse, waits
// for them, then calls every Close in reverse.

// Component is a value whose lifetime the app manages, given to App.Manage. A Service, a job.Task,
// a migrate.Set, a database pool, a store and a broker are Components. A type of your own is one by
// adding ComponentName and one or more of Run(ctx) error (Runner), Check(ctx) error (Checker),
// Ready() bool (Readier), Migrate(ctx, ...migrate.Set) error (Migrator), Migrations() migrate.Set
// (MigrationSource), SecondaryMigrator() Migrator (SecondaryDatabase) and Close() error
// (io.Closer). A value that is not a Component does not compile
// as an argument of Manage; one with a ComponentName and none of those methods is refused there.
// Without a type of your own, give a Service.
type Component interface {
	// ComponentName is the word the log and the errors of the app call this Component by. It must
	// not be empty.
	ComponentName() string
}

// Runner is a Component that runs until its ctx ends: a queue consumer, a broker's receive loop.
// An error, or a nil, before ctx ends stops the app, and ListenAndServe returns it with the
// Component's name.
type Runner interface {
	Component
	Run(ctx context.Context) error
}

// Checker is a Component with a start-up check: a database reachable, every declared statement
// fits the schema, a storage directory writable. An error stops the start, naming the Component.
type Checker interface {
	Component
	Check(ctx context.Context) error
}

// Readier is a Component that says whether the app wants traffic: /readyz answers 503 while one
// returns false (a cache warming, a broker disconnected). It is called on every probe, so it reads
// a flag and does no I/O.
type Readier interface {
	Component
	Ready() bool
}

// Migrator is the Component that runs the migration sets of the app (a database pool). An app has
// one; Check refuses a second, and a MigrationSource without one. The database of a second pool is
// not a Migrator given to Manage but a SecondaryDatabase.
type Migrator interface {
	Component
	Migrate(ctx context.Context, sets ...migrate.Set) error
}

// MigrationSource is a Component that brings a set of migrations: a store's tables, the app's own
// set. A migrate.Set given to Manage is one itself. Returning the zero migrate.Set{} (empty Name
// and no Migrations) brings no migrations to run, so Manage skips it and requires no Migrator for
// it (used by stores configured with ExternalSchema).
type MigrationSource interface {
	Component
	Migrations() migrate.Set
}

// MigrationTarget is a MigrationSource whose tables may be in a database other than the one of the
// app's own Migrator: a store made on the pool of a second database (sqlite.Options.Database,
// pg.Options.Database). The stores of modules/pg and modules/sqlite are one; a MigrationSource that
// is not has its set run by the app's Migrator.
type MigrationTarget interface {
	MigrationSource
	// MigrationTarget is the Migrator of the database the source's tables are in, or nil for the
	// database of the app's own Migrator. A Migrator that is not nil must be the one the app was
	// given, or the SecondaryMigrator of a Component it was given: Check refuses another, since its
	// migrations would run nowhere. It returns the same value every time.
	MigrationTarget() Migrator
}

// SecondaryDatabase is a Component that is a database other than the one of the app's Migrator, the
// Secondary of a pg.Pool or a sqlite.Pool. It is not a Migrator, so it is not refused as a second
// one; at start the app gives its SecondaryMigrator the sets of the MigrationTargets that name it,
// and no others.
type SecondaryDatabase interface {
	Component
	// SecondaryMigrator runs the sets of the sources whose MigrationTarget it is; nil runs none.
	SecondaryMigrator() Migrator
}

// Service is the Component made of functions, for what has no type of its own: a name and up to
// four functions, given to Manage. Every function is optional but at least one must be set.
//
// Start runs before the app serves its first request, one Component at a time in Manage order: the
// listener is already bound, and answers only the health paths and a 503 until the last has started.
// It returns when the service is running and does not block: a worker starts its goroutine and
// returns. Its ctx is the service's life, not the start's: it is cancelled just before Stop is
// called (or when the app closes), with the cause ErrServerClosed, and it carries no deadline. An
// error from Start (or a panic in it) refuses the start: the Components already started are
// stopped in reverse and ListenAndServe returns the error.
//
// BeforeShutdown runs when the drain starts, in reverse order, after readiness has failed and
// before the shutdown delay and before the listener closes, while the app still serves.
//
// Drain runs once the shutdown delay is over, at the moment the app stops accepting and beside the
// drain of its requests: every Drain and that drain at once, each on its own goroutine, with the
// drain's context. The app waits for all of them before the first Stop. It is for a listener the
// Component serves itself (another server, a consumer): stop accepting, let what is in flight end,
// and return before ctx ends. It is called for a service whose Start had returned nil by then (or
// that has none), never for one whose Start failed, and never after a failed start or by a close
// that does not drain (a test's cleanup), as BeforeShutdown is not. An app that never started its
// Components calls none. A close during a Drain cancels its ctx with
// the cause ErrServerClosed and waits for it.
//
// Stop runs once the drain is over, in reverse order, with the drain's context. It is called for a
// service whose Start returned nil (or that has none), never for one whose Start failed, and it
// must work when BeforeShutdown and Drain never ran. Every Stop runs even when an earlier one
// failed.
//
// When a start ends early (a failed Migrate, Check or Start, or a context that ends), a Service
// of a Stop alone that was never reached is stopped too, as an io.Closer is closed.
//
// A function that does not return before its context ends is abandoned and logged, and the rest
// go on (see Options.ComponentTimeout). A panic in a function is recovered, logged and treated as
// an error.
type Service struct {
	// Name is the word the log and the errors call this service by. It is required, must be
	// unique in the app, and must have no space, quote or control character.
	Name string
	// Start brings the service up; nil means there is nothing to start.
	Start func(ctx context.Context) error
	// BeforeShutdown runs first when the drain starts; nil means nothing to do then.
	BeforeShutdown func(ctx context.Context) error
	// Drain empties a listener the service serves itself, beside the drain of the app's requests;
	// nil means there is none.
	Drain func(ctx context.Context) error
	// Stop releases the service once the drain is over; nil means nothing to release.
	Stop func(ctx context.Context) error
}

// ComponentName is s.Name, which makes a Service a Component.
func (s Service) ComponentName() string { return s.Name }

// defaultServiceTimeout is how long the app waits for one Start, Check or Migrate, and for a
// function called with a context that is already done, when Options.ComponentTimeout is zero.
const defaultServiceTimeout = 30 * time.Second

// withComponentTimeout is the option of Options.ComponentTimeout: how long the app waits for one
// Component's Migrate, Check or start to return, and for one stop that is called with a context
// already done. A function that has not returned by then is abandoned: logged, its context
// cancelled, and the next one goes on. New panics for a negative d (ADR 0079).
func withComponentTimeout(d time.Duration, where string) option {
	return func(a *App) {
		if d < 0 {
			panic(&RegistrationError{msg: "Options.ComponentTimeout: " + d.String() + " is not a time to wait: give a positive duration, or zero for 30s\n\tregistered at " + where})
		}
		a.life.timeout = d
		a.custom["component timeout"] = true
	}
}

// Manage gives the app what has a lifetime (decisions D9): each Component is migrated, checked and
// run before the app serves requests, in the order given across every call, and stopped after
// the drain in the reverse order. A start that ends early still closes every io.Closer, and stops
// every Service of a Stop alone, that it never reached. What the app does with a Component is
// decided by its methods (see Component). A nil value or nil pointer, a Component with no method
// of a lifetime, an empty ComponentName, the zero Task, a Service with no name or no function, two
// Services or Tasks with one name, and a call after Check panic, naming the argument.
//
// A value with a method of a lifetime that the app uses is given to Manage, since what the method
// does is lost otherwise: Check refuses the Store or broker of NewSessions, limit.NewRate and
// idempotency.New that was not, and cache.New, a Rate used only by Allow, a Topics and a
// SocketOwners, which have no app at Registration, log it once at Warn at their first use.
// bitetest.New does neither, and a realtime.LocalBroker, with nothing to run, check or close, is
// not looked at. A value another app of the process manages is given to the other
// taker in a type that embeds only the interface, struct{ limit.Store }.
func (a *App) Manage(components ...Component) {
	where := callerWhere()
	a.refuseLate("Manage", where)
	entries := make([]serviceEntry, 0, len(components))
	for i, c := range components {
		e, err := componentEntry(c)
		if err != nil {
			panic(&RegistrationError{msg: fmt.Sprintf("app: Manage: argument %d %s\n\tregistered at %s", i+1, err, where)})
		}
		e.where, e.value = where, c
		entries = append(entries, e)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked.Load() {
		panic(&RegistrationError{msg: "app: Manage is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at " + where})
	}
	for _, e := range entries {
		if e.named {
			for _, o := range a.life.services {
				if o.named && o.Name == e.Name {
					panic(&RegistrationError{msg: fmt.Sprintf("app: Manage: %q is given twice, first at %s: a name is one Component; give the second its own name\n\tregistered at %s", e.Name, o.where, where)})
				}
			}
		}
		if e.runner != nil {
			e.Service = a.runnerService(e)
		}
		a.life.services = append(a.life.services, e)
	}
	if a.life.stopDone == nil {
		a.life.stopDone = make(chan struct{})
		a.life.startDone = make(chan struct{})
	}
}

// componentEntry finds the facets of c.
func componentEntry(c Component) (serviceEntry, error) {
	if c == nil {
		return serviceEntry{}, errors.New("is nil: give the value whose life the app manages")
	}
	if v := reflect.ValueOf(c); v.Kind() == reflect.Pointer && v.IsNil() {
		return serviceEntry{}, fmt.Errorf("is a nil %T: give the value whose life the app manages", c)
	}
	switch v := c.(type) {
	case Service:
		return serviceOf(v, "a Service")
	case *Service:
		return serviceOf(*v, "a Service")
	case migrate.Set:
		return serviceEntry{Service: Service{Name: v.ComponentName()}, sets: []migrate.Set{v}}, nil
	}
	if t, ok := coreapi.JobOf(c); ok {
		if t.Start == nil {
			return serviceEntry{}, errors.New("is the zero Task: make one with job.Every, job.Cron or job.Worker")
		}
		return serviceOf(Service{Name: t.Name, Start: t.Start, Stop: t.Stop}, "a Task")
	}
	e := serviceEntry{Service: Service{Name: c.ComponentName()}}
	if e.Name == "" {
		return serviceEntry{}, fmt.Errorf("is a %T whose ComponentName is empty: return the word the log and the errors call it by", c)
	}
	found := false
	if r, ok := c.(Runner); ok {
		e.runner, found = r, true
	}
	if ch, ok := c.(Checker); ok {
		e.checker, found = ch, true
	}
	if r, ok := c.(Readier); ok {
		e.readier, found = r, true
	}
	if m, ok := c.(Migrator); ok {
		e.migrator, found = m, true
	}
	if d, ok := c.(SecondaryDatabase); ok {
		e.secondary, found = d, true
	}
	if s, ok := c.(MigrationSource); ok {
		e.source, found = s, true
	}
	if cl, ok := c.(io.Closer); ok {
		e.closer, found = cl, true
		if e.runner == nil {
			e.Stop = func(context.Context) error { return cl.Close() }
		}
	}
	if !found {
		return serviceEntry{}, fmt.Errorf("is a %T, which has a ComponentName and none of the methods a lifetime has: add Run(ctx) error, Check(ctx) error, Ready() bool, Migrate(ctx, ...migrate.Set) error, Migrations() migrate.Set or Close() error", c)
	}
	return e, nil
}

// componentName is how a message names a value that was or was not given to Manage: its
// ComponentName when it is a Component with one, else its type.
func componentName(v any) string {
	if c, ok := v.(Component); ok && c.ComponentName() != "" {
		return c.ComponentName()
	}
	return fmt.Sprintf("%T", v)
}

// serviceOf checks a Service given to Manage.
func serviceOf(s Service, what string) (serviceEntry, error) {
	if badServiceName(s.Name) {
		return serviceEntry{}, errors.New("is " + what + " with no usable name: set Name, the word the log and the errors call it by, with no space, quote or control character")
	}
	if s.Start == nil && s.BeforeShutdown == nil && s.Drain == nil && s.Stop == nil {
		return serviceEntry{}, fmt.Errorf("is %s %q with no Start, BeforeShutdown, Drain or Stop: a service with nothing to run is a mistake; set at least one of them", what, s.Name)
	}
	return serviceEntry{Service: s, named: true}, nil
}

// runnerService runs a Runner as a Service: Start starts Run on its own goroutine, Stop waits for
// it to return, then closes the Component when it is an io.Closer. A Run that returns before the
// app stops stops the app.
func (a *App) runnerService(e serviceEntry) Service {
	done := make(chan struct{})
	name, r, cl := e.Name, e.runner, e.closer
	return Service{
		Name: name,
		Start: func(life context.Context) error {
			go func() {
				defer close(done)
				err := guard(life, name, "component", r.Run)
				switch {
				case life.Err() == nil:
					if err == nil {
						err = errors.New("Run returned nil before the app stopped")
					}
					a.log.Error("bites: a Component's Run returned before the app stopped: stopping the app", "component", name, "err", err)
					a.stopNow(fmt.Errorf("bites: component %q: Run: %w", name, err))
				case err != nil && !errors.Is(err, context.Canceled):
					a.log.Warn("bites: a Component's Run returned an error while stopping", "component", name, "err", err)
				}
			}()
			return nil
		},
		Stop: func(ctx context.Context) error {
			select {
			case <-done:
			case <-ctx.Done():
				// If Run did not stop before the deadline, still close cl (which may unblock Run)
				// rather than leaking this Stop goroutine forever.
				if cl != nil {
					return joinErrors(ctx.Err(), cl.Close())
				}
				return ctx.Err()
			}
			if cl != nil {
				return cl.Close()
			}
			return nil
		},
	}
}

// usedValue is a value the app was seen to use: it has a lifetime, so it must be given to Manage.
type usedValue struct {
	v     any
	what  string // the call that took it: NewSessions[Login]: Store
	where string
}

// uses records that what, called at where, gave the app v to use, so that Check refuses it when v
// has a lifetime (lostUnmanaged) and was never given to Manage: a store whose table is never made,
// a broker that never runs. One value is recorded once. The cost is a few assertions at
// Registration and nothing on a request (ADR 0079). bitetest.New does not make the refusal, since
// a test makes the tables by hand with pgtest.Migrate and has no database pool to give Manage.
func (a *App) uses(v any, what, where string) {
	if lostUnmanaged(v, what) == "" {
		return
	}
	lc := &a.life
	lc.usedMu.Lock() // not a.mu, which a Registration holds while it binds a route's middleware
	defer lc.usedMu.Unlock()
	if !slices.ContainsFunc(lc.used, func(u usedValue) bool { return sameValue(u.v, v) }) {
		lc.used = append(lc.used, usedValue{v: v, what: what, where: where})
	}
}

// lostUnmanaged says what is lost when v is used and app.Manage was never given it, "" when
// nothing is: v is no Component with a method of a lifetime and brings no migrations. what names
// the call that took v, and ends with "Broker" for a broker.
func lostUnmanaged(v any, what string) string {
	if p := reflect.ValueOf(v); v == nil || p.Kind() == reflect.Pointer && p.IsNil() {
		return ""
	}
	var lost []string
	if s, ok := v.(interface{ Migrations() migrate.Set }); ok {
		if m := s.Migrations(); m.Name != "" || len(m.Migrations) > 0 {
			lost = append(lost, fmt.Sprintf("its table is not created (the set %q), and the first request that uses it fails with relation does not exist", m.Name))
		}
	}
	if _, ok := v.(Component); ok {
		if _, ok := v.(Runner); ok {
			if strings.HasSuffix(what, "Broker") {
				lost = append(lost, "it never runs, and nothing published by another instance arrives")
			} else {
				lost = append(lost, "its Run is never called, and what it does beside the requests, such as deleting expired rows, never happens")
			}
		}
		if _, ok := v.(Checker); ok {
			lost = append(lost, "its Check is not made at start, and a wrong address or a missing table shows at the first request")
		}
		if _, ok := v.(Readier); ok {
			lost = append(lost, "/readyz does not ask its Ready")
		}
		if _, ok := v.(io.Closer); ok {
			lost = append(lost, "it is not closed at shutdown")
		}
	}
	return strings.Join(lost, "; ")
}

// manageLine is the line of code that gives a value taken by what to Manage.
func manageLine(v any, what string) string {
	if s, ok := v.(interface{ Migrations() migrate.Set }); ok {
		if m := s.Migrations(); m.Name != "" || len(m.Migrations) > 0 {
			return "beside the database pool, as app.Manage(db, store)"
		}
	}
	if strings.HasSuffix(what, "Broker") {
		return "as app.Manage(broker)"
	}
	return "as app.Manage(store)"
}

// managed says whether v is a Component the app was given. The caller holds a.mu.
func (a *App) managed(v any) bool {
	return slices.ContainsFunc(a.life.services, func(e serviceEntry) bool { return sameValue(e.value, v) })
}

// unmanaged is coreapi.Unmanaged: the first use, with a context of an app, of a value that had no
// app at Registration.
func unmanaged(ctx context.Context, v any, what string) (warn func(), decided bool) {
	if ctx == nil {
		return nil, false
	}
	var info *reqctx.App
	if c := reqctx.Of(ctx); c != nil {
		info = c.App()
	} else {
		info = serviceApp(ctx)
	}
	if info == nil {
		return nil, false
	}
	a, _ := info.Owner.(*App)
	if a == nil || !a.checked.Load() {
		return nil, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.life.hand || a.managed(v) {
		return nil, true
	}
	lost := lostUnmanaged(v, what)
	if lost == "" {
		return nil, true
	}
	return func() {
		a.log.Warn("bites: a Component is in use that was never given to app.Manage: "+lost+". Give it to Manage where the app is built, "+manageLine(v, what),
			"component", componentName(v), "taken_by", what)
	}, true
}

// sameComponent says whether two values are the same Component: equal, when they can be
// compared (a pointer to a store), never a panic for ones that cannot.
func sameComponent(a, b any) bool {
	va := reflect.ValueOf(a)
	return va.IsValid() && va.Type() == reflect.TypeOf(b) && va.Comparable() && a == b
}

// sameValue is sameComponent that takes two values of one type that cannot be compared, a store
// that is a struct with a map, as the same when their ComponentName is: a taker and Manage were
// each given a copy of it.
func sameValue(a, b any) bool {
	if sameComponent(a, b) {
		return true
	}
	va := reflect.ValueOf(a)
	if !va.IsValid() || va.Type() != reflect.TypeOf(b) || va.Comparable() {
		return false
	}
	ca, ok := a.(Component)
	return ok && ca.ComponentName() == b.(Component).ComponentName()
}

// checkComponents is Check's part for the Components: one Migrator, and one at all when a set is
// given. It fixes the Readiers of /readyz.
func (a *App) checkComponents() []*RegistrationError {
	a.mu.Lock()
	defer a.mu.Unlock()
	var errs []*RegistrationError
	var migrator *serviceEntry
	for i := range a.life.services {
		e := &a.life.services[i]
		if e.readier != nil {
			a.health.readiers = append(a.health.readiers, e.readier)
		}
		if e.migrator != nil {
			if migrator != nil {
				errs = append(errs, &RegistrationError{msg: fmt.Sprintf("app: Manage: %s is a second Migrator (the first is %s, given at %s): an app runs its migrations through one; give one\n\tregistered at %s", e.Name, migrator.Name, migrator.where, e.where)})
				continue
			}
			migrator = e
		}
	}
	a.life.usedMu.Lock()
	defer a.life.usedMu.Unlock()
	for _, u := range a.life.used {
		if a.life.hand {
			break
		}
		if !a.managed(u.v) {
			errs = append(errs, &RegistrationError{msg: fmt.Sprintf("app: %s: %s was never given to app.Manage: %s. Give it to Manage %s\n\tregistered at %s", u.what, componentName(u.v), lostUnmanaged(u.v, u.what), manageLine(u.v, u.what), u.where)})
		}
	}
	_, targets := migrationRuns(a.life.services)
	return append(errs, targets...)
}

// migrationRun is the migration sets one database is given at start.
type migrationRun struct {
	name string // the Component whose database it is
	m    Migrator
	sets []migrate.Set
}

// migrationRuns sorts every set of services by the database that runs it, the databases in Manage
// order: the set of a MigrationTarget that names a database goes to it, every other to the app's
// Migrator. It returns a refusal for each source whose database was not given to Manage, and one
// for sets that no Migrator runs.
func migrationRuns(services []serviceEntry) ([]migrationRun, []*RegistrationError) {
	var runs []migrationRun
	own := -1 // the run of the app's Migrator
	for _, e := range services {
		switch {
		case e.migrator != nil && own < 0:
			own = len(runs)
			runs = append(runs, migrationRun{name: e.Name, m: e.migrator})
		case e.migrator == nil && e.secondary != nil:
			if m := e.secondary.SecondaryMigrator(); m != nil {
				runs = append(runs, migrationRun{name: e.Name, m: m})
			}
		}
	}
	var errs []*RegistrationError
	orphan := false // the refusal of sets with no Migrator is made once
	for _, e := range services {
		if e.source == nil && len(e.sets) == 0 {
			continue
		}
		sets := e.sets
		var target Migrator
		if e.source != nil {
			s := e.source.Migrations()
			if s.Name != "" || len(s.Migrations) > 0 {
				sets = append(sets[:len(sets):len(sets)], s)
				if t, ok := e.source.(MigrationTarget); ok {
					target = t.MigrationTarget()
				}
			}
		}
		if len(sets) == 0 {
			continue
		}
		at := own
		if target != nil {
			at = slices.IndexFunc(runs, func(r migrationRun) bool { return sameComponent(r.m, target) })
		}
		switch {
		case at >= 0:
			runs[at].sets = append(runs[at].sets, sets...)
		case target != nil:
			errs = append(errs, &RegistrationError{msg: fmt.Sprintf("app: Manage: %s keeps its tables in the database of %s, which was not given to app.Manage, so its migrations would not run there and the first request that uses it fails on a missing table: give Manage that database too, as app.Manage(db, pool.Secondary(), store) with pool the one the store was made on\n\tregistered at %s", e.Name, componentName(target), e.where)})
		case !orphan:
			orphan = true
			errs = append(errs, &RegistrationError{msg: fmt.Sprintf("app: Manage: %s brings migrations, but no Component is a Migrator to run them: give Manage the database pool that runs them\n\tregistered at %s", e.Name, e.where)})
		}
	}
	return runs, errs
}

// badServiceName is true for a name the log could not show whole: empty, or with a space, a
// quote or a control character.
func badServiceName(name string) bool {
	return name == "" || strings.ContainsFunc(name, func(r rune) bool { return r == ' ' || r == '"' || r == '\'' || r == '`' || r < 0x20 || r == 0x7f })
}

type serviceEntry struct {
	Service
	where string
	named bool // a Service or a Task: its name is unique in the app
	value any  // the Component Manage was given

	runner    Runner
	checker   Checker
	readier   Readier
	migrator  Migrator
	secondary SecondaryDatabase
	source    MigrationSource
	sets      []migrate.Set
	closer    io.Closer
}

// liveService is a service the start phase has begun: its life context, and whether Start returned
// nil (or there was none).
type liveService struct {
	serviceEntry
	cancel  context.CancelCauseFunc
	started bool
}

// lifecycle is the app's services and the one start and one stop they go through (ADR 0079).
type lifecycle struct {
	services []serviceEntry // App.Manage, in order; guarded by App.mu, frozen by Check
	used     []usedValue    // what the app was seen to use that has a lifetime, to be Managed; guarded by usedMu
	usedMu   sync.Mutex     // taken under App.mu, never the other way
	hand     bool           // bitetest.New starts the app: its tables may be made by hand (pgtest.Migrate), so used is not held to Manage; guarded by App.mu
	timeout  time.Duration  // Options.ComponentTimeout; 0 is the default

	mu          sync.Mutex
	begun       bool
	closed      bool // Shutdown or Close was called
	stopTaken   bool // the Stop phase has begun
	live        []*liveService
	startCancel context.CancelCauseFunc // cancels Migrate/Check on Shutdown or Close
	startDone   chan struct{}           // closed when the start phase ends
	startErr    error
	current     string // the Component whose start is running now, "" outside the start phase; guarded by mu

	beforeOnce sync.Once
	beforeErr  error

	closing     bool                    // close was called: no Drain starts; guarded by mu
	drained     chan struct{}           // closed when every Drain has ended; nil while none was started; guarded by mu
	drainCancel context.CancelCauseFunc // ends the context of the Drains, for close; guarded by mu
	drainErr    error                   // written before drained is closed

	stopOnce sync.Once
	stopDone chan struct{} // closed when the Stop phase has ended
	stopErr  error
}

func (lc *lifecycle) wait() time.Duration {
	if lc.timeout > 0 {
		return lc.timeout
	}
	return defaultServiceTimeout
}

// beginComponents runs the start phase once, for the first Serve; any other
// waits for it. A nil error means every Start returned nil. ErrServerClosed itself is returned
// when Shutdown or Close came first.
func (a *App) beginComponents() (err error) {
	lc := &a.life
	defer func() {
		if err == nil { // a failed start keeps answering 503 until the server is closed (ADR 0079)
			a.starting.Store(false)
		}
	}()
	if len(lc.services) == 0 {
		return nil
	}
	lc.mu.Lock()
	if lc.begun {
		done := lc.startDone
		lc.mu.Unlock()
		<-done
		return lc.startErr
	}
	lc.begun = true
	if lc.closed {
		lc.startErr = ErrServerClosed
		close(lc.startDone)
		lc.mu.Unlock()
		return ErrServerClosed
	}
	lc.mu.Unlock()
	var failed bool
	err, failed = a.runStarts()
	if failed {
		lc.beforeOnce.Do(func() {})
		ctx, cancel := context.WithTimeout(context.Background(), lc.wait())
		a.stopServices(ctx)
		cancel()
	}
	lc.startErr = err
	close(lc.startDone)
	return err
}

// runStarts calls every Start in order. failed is true when one failed, and err is then the
// wrapped error; an abort by Shutdown or Close is ErrServerClosed with failed false.
func (a *App) runStarts() (err error, failed bool) {
	lc := &a.life
	if err := a.migrateAndCheck(); err != nil {
		if errors.Is(err, ErrServerClosed) {
			return ErrServerClosed, false
		}
		return err, true
	}
	for _, e := range lc.services {
		lc.mu.Lock()
		if lc.closed {
			lc.mu.Unlock()
			return ErrServerClosed, false
		}
		ctx, cancel := context.WithCancelCause(context.WithValue(context.Background(), serviceAppKey{}, &a.info))
		ls := &liveService{serviceEntry: e, cancel: cancel}
		lc.live = append(lc.live, ls)
		lc.current = e.Name
		lc.mu.Unlock()
		if e.Start != nil {
			if err := a.invoke(e.Name, "Start", e.Start, ctx, true); err != nil {
				cancel(err)
				return err, true
			}
		}
		lc.mu.Lock()
		late := lc.stopTaken
		if !late {
			ls.started = true
		}
		lc.mu.Unlock()
		if late { // Shutdown ended its stop phase while this Start was still running
			cancel(ErrServerClosed)
			if e.Stop != nil {
				tctx, tcancel := context.WithTimeout(context.Background(), lc.wait())
				a.invoke(e.Name, "Stop", e.Stop, tctx, false)
				tcancel()
			}
			return ErrServerClosed, false
		}
	}
	return nil, false
}

// setCurrent records the Component the start phase is working on, for /readyz while it starts.
func (a *App) setCurrent(name string) {
	a.life.mu.Lock()
	a.life.current = name
	a.life.mu.Unlock()
}

// startingNow is the name of the Component whose start is running, "" between two of them.
func (a *App) startingNow() string {
	a.life.mu.Lock()
	defer a.life.mu.Unlock()
	return a.life.current
}

// migrateAndCheck runs the migrations through the Migrator, and those of a second database through
// its own (migrationRuns), then every Component's Check, in order, each within the component
// timeout. Each call gets a context bounded by Options.ComponentTimeout so a slow migration or
// check is cancelled instead of leaking a goroutine.
func (a *App) migrateAndCheck() error {
	lc := &a.life
	startCtx, startCancel := context.WithCancelCause(context.WithValue(context.Background(), serviceAppKey{}, &a.info))
	lc.mu.Lock()
	if lc.closed {
		lc.mu.Unlock()
		startCancel(ErrServerClosed)
		return ErrServerClosed
	}
	lc.startCancel = startCancel
	lc.mu.Unlock()
	defer func() {
		lc.mu.Lock()
		lc.startCancel = nil
		lc.mu.Unlock()
		startCancel(nil)
	}()
	runs, _ := migrationRuns(lc.services) // Check refused what has no database
	for _, r := range runs {
		if len(r.sets) == 0 {
			continue
		}
		if startCtx.Err() != nil {
			return ErrServerClosed
		}
		a.setCurrent(r.name)
		cctx, cancel := context.WithTimeout(startCtx, lc.wait())
		err := a.invoke(r.name, "Migrate", func(ctx context.Context) error { return r.m.Migrate(ctx, r.sets...) }, cctx, false)
		cancel()
		if err != nil {
			if startCtx.Err() != nil {
				return ErrServerClosed
			}
			return err
		}
	}
	for _, e := range lc.services {
		if e.checker != nil {
			if startCtx.Err() != nil {
				return ErrServerClosed
			}
			a.setCurrent(e.Name)
			cctx, cancel := context.WithTimeout(startCtx, lc.wait())
			err := a.invoke(e.Name, "Check", e.checker.Check, cctx, false)
			cancel()
			if err != nil {
				if startCtx.Err() != nil {
					return ErrServerClosed
				}
				return err
			}
		}
	}
	return nil
}

// markClosed records that Shutdown or Close was called. A start phase that is running is told to
// stop: no further Start is called and the contexts of the services already live are cancelled.
func (lc *lifecycle) markClosed() {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.closed = true
	if lc.startCancel != nil {
		lc.startCancel(ErrServerClosed)
	}
	if lc.begun {
		select {
		case <-lc.startDone:
		default:
			for _, ls := range lc.live {
				ls.cancel(ErrServerClosed)
			}
		}
	}
}

// waitStart waits for the start phase to end, within ctx.
func (lc *lifecycle) waitStart(ctx context.Context) {
	lc.mu.Lock()
	begun, done := lc.begun, lc.startDone
	lc.mu.Unlock()
	if !begun {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// beforeShutdown runs the BeforeShutdown functions once, in reverse order, within the first half of
// what is left of ctx.
func (a *App) beforeShutdown(ctx context.Context) error {
	lc := &a.life
	if len(lc.services) == 0 {
		return nil
	}
	lc.markClosed()
	lc.waitStart(ctx)
	lc.beforeOnce.Do(func() {
		lc.mu.Lock()
		live := append([]*liveService(nil), lc.live...)
		skip := lc.stopTaken
		lc.mu.Unlock()
		if skip {
			return
		}
		bctx := ctx
		if dl, ok := ctx.Deadline(); ok {
			var cancel context.CancelFunc
			bctx, cancel = context.WithTimeout(ctx, time.Until(dl)/2)
			defer cancel()
		}
		var errs []error
		for i := len(live) - 1; i >= 0; i-- {
			ls := live[i]
			lc.mu.Lock()
			ok := ls.started
			lc.mu.Unlock()
			if ok && ls.BeforeShutdown != nil {
				if err := a.invoke(ls.Name, "BeforeShutdown", ls.BeforeShutdown, bctx, false); err != nil {
					errs = append(errs, err)
				}
			}
		}
		lc.beforeErr = joinErrors(errs...)
	})
	return lc.beforeErr
}

// startDrains calls the Drain of every started service, each on its own goroutine, and returns at
// once: stopServices waits for them. After a close, or once the stop phase has begun, it calls none.
func (a *App) startDrains(ctx context.Context) {
	lc := &a.life
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if lc.drained != nil || lc.closing || lc.stopTaken {
		return
	}
	var drains []*liveService
	for i := len(lc.live) - 1; i >= 0; i-- {
		if ls := lc.live[i]; ls.started && ls.Drain != nil {
			drains = append(drains, ls)
		}
	}
	if len(drains) == 0 {
		return
	}
	dctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	lc.drained, lc.drainCancel = done, cancel
	errs := make([]error, len(drains))
	var wg sync.WaitGroup
	for i, ls := range drains {
		wg.Go(func() { errs[i] = a.invoke(ls.Name, "Drain", ls.Drain, dctx, false) })
	}
	go func() {
		wg.Wait()
		cancel(nil)
		lc.drainErr = joinErrors(errs...)
		close(done)
	}()
}

// endDrains is close's part: no Drain starts from now on, and the context of those running ends.
func (lc *lifecycle) endDrains() {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.closing = true
	if lc.drainCancel != nil {
		lc.drainCancel(ErrServerClosed)
	}
}

// stopServices runs the Stop functions once, in reverse order, after every Drain has ended, and
// ends the stop phase. It is the one cleanup of every way a start ends (a failed Migrate, Check or
// Start, a context that ends during any of them): what was never reached is released first, then
// what was started. Every caller gets the joined errors, those of the Drains among them.
func (a *App) stopServices(ctx context.Context) error {
	lc := &a.life
	if len(lc.services) == 0 {
		return nil
	}
	lc.stopOnce.Do(func() {
		lc.mu.Lock()
		lc.stopTaken = true
		live := append([]*liveService(nil), lc.live...)
		drained := lc.drained
		lc.mu.Unlock()
		var drainErr error
		if drained != nil {
			<-drained
			drainErr = lc.drainErr
		}
		unreached := a.stopUnreached(ctx, len(live))
		var errs []error
		for i := len(live) - 1; i >= 0; i-- {
			ls := live[i]
			lc.mu.Lock()
			ok := ls.started
			lc.mu.Unlock()
			ls.cancel(ErrServerClosed)
			if ok && ls.Stop != nil {
				if err := a.invoke(ls.Name, "Stop", ls.Stop, ctx, false); err != nil {
					errs = append(errs, err)
				}
			}
		}
		lc.stopErr = joinErrors(append([]error{drainErr, unreached}, errs...)...)
		close(lc.stopDone)
	})
	return lc.stopErr
}

// stopUnreached releases, last given first, what the start never got to, which is every
// Component past the first reached ones: an io.Closer is closed (a pool made before the app
// started) and a Service of a Stop alone is stopped. One with a Start that was never called is
// left alone.
func (a *App) stopUnreached(ctx context.Context, reached int) error {
	var errs []error
	for i := len(a.life.services) - 1; i >= reached; i-- {
		e := a.life.services[i]
		var stop func(context.Context) error
		switch {
		case e.closer != nil:
			stop = func(context.Context) error { return e.closer.Close() }
		case e.Start == nil:
			stop = e.Stop
		}
		if stop == nil {
			continue
		}
		if err := a.invoke(e.Name, "Stop", stop, ctx, false); err != nil {
			errs = append(errs, err)
		}
	}
	return joinErrors(errs...)
}

// waitStopped is what Listen and Serve do after the server has closed: wait for the services to
// stop, so main returning does not end the process in the middle of a Stop (ADR 0079).
func (a *App) waitStopped() {
	if len(a.life.services) > 0 {
		<-a.life.stopDone
	}
}

// abandonSlack is how long a Migrate or a Check whose ComponentTimeout ended is still waited for,
// for its own error: a function that honours its context returns just after the context ends, and
// what it says (the statement that was running, the address that did not answer) is the error.
const abandonSlack = time.Second

// invoke calls one service function, recovering a panic, and waits for it. With timed (Start, or a
// context already done) it waits at most Options.ComponentTimeout; otherwise until ctx ends, and
// abandonSlack more for a Migrate or a Check. A function that has not returned by then is
// abandoned. Every outcome is logged on one line.
func (a *App) invoke(name, phase string, fn func(context.Context) error, ctx context.Context, timed bool) error {
	// A BeforeShutdown runs before the listener closes, so its lines do not wait on the log.
	say := func(write func()) { write() }
	if phase == "BeforeShutdown" {
		say = logAside
	}
	res := make(chan error, 1)
	began := time.Now()
	go func() {
		defer func() {
			if v := recover(); v != nil {
				stack := string(debug.Stack())
				say(func() {
					a.log.Error("bites: panic in a service function", "service", name, "function", phase, "panic", v, "stack", stack)
				})
				res <- fmt.Errorf("panic: %v", v)
			}
		}()
		res <- fn(ctx)
	}()
	var timeout <-chan time.Time
	var done <-chan struct{}
	if timed || ctx.Err() != nil {
		t := time.NewTimer(a.life.wait())
		defer t.Stop()
		timeout = t.C
	} else {
		done = ctx.Done()
	}
	// late says that the Options.ComponentTimeout of a Migrate or a Check ended, not a shutdown.
	late := false
	overTimeout := func() string {
		return fmt.Sprintf("%s did not return within Options.ComponentTimeout (%v)", phase, a.life.wait())
	}
	var err error
	// abandoned is what the log says of a function given up on, and what is the same in the error.
	abandoned, what := "", phase
	select {
	case err = <-res:
	case <-timeout:
		abandoned = overTimeout()
		what = abandoned
	case <-done:
		late = (phase == "Migrate" || phase == "Check") && errors.Is(ctx.Err(), context.DeadlineExceeded)
		// A Drain that close cancelled is waited for too, so that no Stop runs beside it.
		if cut := phase == "Drain" && errors.Is(context.Cause(ctx), ErrServerClosed); late || cut {
			t := time.NewTimer(abandonSlack)
			defer t.Stop()
			select {
			case err = <-res:
			case <-t.C:
				if abandoned = overTimeout(); cut {
					abandoned = "Drain did not return after the app was closed"
				}
				what = abandoned
			}
			break
		}
		select {
		case err = <-res:
		default:
			abandoned = phase + " did not return before the shutdown context ended"
		}
	}
	if abandoned != "" {
		say(func() {
			a.log.Warn(fmt.Sprintf("bites: service %q: %s; it is abandoned", name, abandoned), "service", name, "function", phase, "took", time.Since(began))
		})
		return fmt.Errorf("bites: service %q: %s: %w", name, what, context.DeadlineExceeded)
	}
	msg, failed := "bites: service stopped", "bites: service stop failed"
	switch phase {
	case "Start":
		msg, failed = "bites: service started", "bites: service start failed"
	case "BeforeShutdown":
		msg, failed = "bites: service left", "bites: service leave failed"
	case "Drain":
		msg, failed = "bites: service drained", "bites: service drain failed"
	case "Migrate":
		msg, failed = "bites: migrations ran", "bites: migrations failed"
	case "Check":
		msg, failed = "bites: component checked", "bites: component check failed"
	}
	took := time.Since(began)
	if err != nil {
		say(func() { a.log.Error(failed, "service", name, "took", took, "err", err) })
		if late {
			return fmt.Errorf("bites: service %q: %s: %w", name, overTimeout(), err)
		}
		return fmt.Errorf("bites: service %q: %s: %w", name, phase, err)
	}
	say(func() { a.log.Log(context.Background(), slog.LevelInfo, msg, "service", name, "took", took) })
	return nil
}

// serviceAppKey is the context key under which a Service's life carries its app's logger and
// clock, so Logger and Now work on it and Every runs on the app's clock (ADR 0079).
type serviceAppKey struct{}

// serviceApp is what ctx, a Service's life or derived from it, knows of its app, or nil.
func serviceApp(ctx context.Context) *reqctx.App {
	a, _ := ctx.Value(serviceAppKey{}).(*reqctx.App)
	return a
}

// guard calls fn(ctx), recovering a panic into an error and logging it at Error with its stack.
func guard(ctx context.Context, name, kind string, fn func(context.Context) error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			Logger(ctx).Error("bites: panic in a "+kind, kind, name, "panic", v, "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", v)
		}
	}()
	return fn(ctx)
}
