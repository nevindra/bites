package bites

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/clockhook"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/migrate"
)

// Components (ADR 0079, decisions D9). A Component is any value given to App.Manage with one or
// more of the methods below, found by assertion as io.WriterTo is. At start the app runs, in Manage
// order: the Migrator's Migrate with every set of every MigrationSource, every Check, then every
// Run in its own goroutine; then it accepts connections. /readyz is the AND of every Ready. At
// stop it drains, cancels the Run contexts in reverse, waits for them, then calls every Close in
// reverse.

// Runner is a Component that runs until its ctx ends: a queue consumer, a broker's receive loop.
// An error, or a nil, before ctx ends stops the app, and ListenAndServe returns it with the
// Component's name.
type Runner interface {
	Run(ctx context.Context) error
}

// Checker is a Component with a start-up check: a database reachable, every declared statement
// fits the schema, a storage directory writable. An error stops the start, naming the Component.
type Checker interface {
	Check(ctx context.Context) error
}

// Readier is a Component that says whether the app wants traffic: /readyz answers 503 while one
// returns false (a cache warming, a broker disconnected). It is called on every probe, so it reads
// a flag and does no I/O.
type Readier interface{ Ready() bool }

// Migrator is the Component that runs the migration sets of the app (a database pool). An app has
// one; Check refuses a second, and a MigrationSource without one.
type Migrator interface {
	Migrate(ctx context.Context, sets ...migrate.Set) error
}

// MigrationSource is a Component that brings a set of migrations: a store's tables, the app's own
// set. A migrate.Set given to Manage is one itself.
type MigrationSource interface{ Migrations() migrate.Set }

// Service is the Component shape of the modules that still return one in this release (a pool's
// Stop, a store's sweep, a pg/jobs Worker): a name and up to three functions, given to Manage. Every
// function is optional but at least one must be set.
//
// Start runs before the app accepts its first connection, one Component at a time in Manage order.
// It returns when the service is running and does not block: a worker starts its goroutine and
// returns. Its ctx is the service's life, not the start's: it is cancelled just before Stop is
// called (or when the app closes), with the cause ErrServerClosed, and it carries no deadline. An
// error from Start (or a panic in it) refuses the start: the Components already started are
// stopped in reverse and ListenAndServe returns the error.
//
// BeforeShutdown runs when the drain starts, in reverse order, after readiness has failed and
// before the shutdown delay and before the listener closes, while the app still serves.
//
// Stop runs once the drain is over, in reverse order, with the drain's context. It is called for a
// service whose Start returned nil (or that has none), never for one whose Start failed, and it
// must work when BeforeShutdown never ran. Every Stop runs even when an earlier one failed.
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
	// Stop releases the service once the drain is over; nil means nothing to release.
	Stop func(ctx context.Context) error
}

// Task is a Component made by Every, Cron and Worker: in-process work that lives as long as the
// app, run by Manage. The zero Task is refused by Manage.
type Task struct {
	svc Service
}

// Run runs the task until ctx ends and returns once its work in progress has returned: a module
// that runs a Task inside its own Component calls it. A Task given to Manage is run by the app.
func (t Task) Run(ctx context.Context) error {
	if t.svc.Start == nil {
		return errors.New("bites: Run on the zero Task: make one with bites.Every, bites.Cron or bites.Worker")
	}
	if err := t.svc.Start(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	return t.svc.Stop(context.WithoutCancel(ctx))
}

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

// Manage gives the app what has a lifetime (decisions D9): each component is migrated, checked and
// run before the app accepts connections, in the order given across every call, and stopped after
// the drain in the reverse order. A component is any value with one or more of Run, Check, Ready,
// Migrate, Migrations and Close (see Runner, Checker, Readier, Migrator, MigrationSource and
// io.Closer), a Task, a Service or a migrate.Set. A nil value, a value with none of them, a zero
// Task, a Service with no name or no function, two Services or Tasks with one name, and a call
// after Check panic, naming the argument.
func (a *App) Manage(components ...any) {
	where := callerWhere()
	a.refuseLate("Manage", where)
	entries := make([]serviceEntry, 0, len(components))
	for i, c := range components {
		e, err := componentEntry(c)
		if err != nil {
			panic(&RegistrationError{msg: fmt.Sprintf("app: Manage: argument %d %s\n\tregistered at %s", i+1, err, where)})
		}
		e.where = where
		entries = append(entries, e)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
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
func componentEntry(c any) (serviceEntry, error) {
	switch v := c.(type) {
	case nil:
		return serviceEntry{}, errors.New("is nil: give the value whose life the app manages")
	case Service:
		return serviceOf(v, "a Service")
	case *Service:
		if v == nil {
			return serviceEntry{}, errors.New("is a nil *Service")
		}
		return serviceOf(*v, "a Service")
	case Task:
		if v.svc.Start == nil {
			return serviceEntry{}, errors.New("is the zero Task: make one with bites.Every, bites.Cron or bites.Worker")
		}
		return serviceOf(v.svc, "a Task")
	case migrate.Set:
		return serviceEntry{Service: Service{Name: "migrations " + v.Name}, sets: []migrate.Set{v}}, nil
	}
	e := serviceEntry{Service: Service{Name: componentName(c)}}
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
		return serviceEntry{}, fmt.Errorf("is a %T, which has none of the methods a Component has: Run(ctx) error, Check(ctx) error, Ready() bool, Migrate(ctx, ...migrate.Set) error, Migrations() migrate.Set, Close() error", c)
	}
	return e, nil
}

// componentName is the name a Component is logged by: its Name() when it has one, else its type.
func componentName(c any) string {
	if n, ok := c.(interface{ Name() string }); ok && n.Name() != "" {
		return n.Name()
	}
	return fmt.Sprintf("%T", c)
}

// serviceOf checks a Service given to Manage.
func serviceOf(s Service, what string) (serviceEntry, error) {
	if badServiceName(s.Name) {
		return serviceEntry{}, errors.New("is " + what + " with no usable name: set Name, the word the log and the errors call it by, with no space, quote or control character")
	}
	if s.Start == nil && s.BeforeShutdown == nil && s.Stop == nil {
		return serviceEntry{}, fmt.Errorf("is %s %q with no Start, BeforeShutdown or Stop: a service with nothing to run is a mistake; set at least one of them", what, s.Name)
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
		Stop: func(context.Context) error {
			<-done
			if cl != nil {
				return cl.Close()
			}
			return nil
		},
	}
}

// usedValue is a value an App function (NewSessions) was handed and that brings migrations: it
// must be given to Manage, or its table does not exist when the first request reaches it.
type usedValue struct {
	v          any
	what       string // the call that took it: NewSessions[Login]: Store
	where      string
	migrations migrate.Set
}

// uses records that fn, called at where, was given v, so that Check refuses it when it brings
// migrations (it is a MigrationSource) and was never given to Manage: a store whose table is made
// by its migrations fails its first request with "relation does not exist" otherwise. The cost is
// one assertion at Registration and none on a request (ADR 0079). The refusal is Check's, and so
// is the start of a real server's and a deployment's check; bitetest.New does not make it, since a
// test makes the tables by hand with pgtest.Migrate and has no database pool to give Manage.
func (a *App) uses(v any, what, where string) {
	src, ok := v.(MigrationSource)
	if !ok || v == nil {
		return
	}
	a.mu.Lock()
	a.life.used = append(a.life.used, usedValue{v: v, what: what, where: where, migrations: src.Migrations()})
	a.mu.Unlock()
}

// sameComponent says whether two values are the same Component: equal, when their type can be
// compared (a pointer to a store), never a panic for one that cannot.
func sameComponent(a, b any) bool {
	ta := reflect.TypeOf(a)
	return ta != nil && ta == reflect.TypeOf(b) && ta.Comparable() && a == b
}

// checkComponents is Check's part for the Components: one Migrator, and one at all when a set is
// given. It fixes the Readiers of /readyz.
func (a *App) checkComponents() []*RegistrationError {
	a.mu.Lock()
	defer a.mu.Unlock()
	var errs []*RegistrationError
	var migrator *serviceEntry
	var source *serviceEntry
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
		if (e.source != nil || len(e.sets) > 0) && source == nil {
			source = e
		}
	}
	for _, u := range a.life.used {
		if a.life.hand {
			break
		}
		managed := false
		for i := range a.life.services {
			if e := &a.life.services[i]; e.source != nil && sameComponent(e.source, u.v) {
				managed = true
				break
			}
		}
		if !managed {
			errs = append(errs, &RegistrationError{msg: fmt.Sprintf("app: %s: %s brings migrations (the set %q) but was never given to app.Manage, so its table is not created and the first request that uses it fails with relation does not exist: give it to Manage beside the database pool, as app.Manage(db, store)\n\tregistered at %s", u.what, componentName(u.v), u.migrations.Name, u.where)})
		}
	}
	if source != nil && migrator == nil {
		errs = append(errs, &RegistrationError{msg: fmt.Sprintf("app: Manage: %s brings migrations, but no Component is a Migrator to run them: give Manage the database pool that runs them\n\tregistered at %s", source.Name, source.where)})
	}
	return errs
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

	runner   Runner
	checker  Checker
	readier  Readier
	migrator Migrator
	source   MigrationSource
	sets     []migrate.Set
	closer   io.Closer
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
	used     []usedValue    // what an App function was given that has migrations, to be Managed; guarded by App.mu
	hand     bool           // bitetest.New starts the app: its tables may be made by hand (pgtest.Migrate), so used is not held to Manage; guarded by App.mu
	timeout  time.Duration  // Options.ComponentTimeout; 0 is the default

	mu        sync.Mutex
	begun     bool
	closed    bool // Shutdown or Close was called
	stopTaken bool // the Stop phase has begun
	live      []*liveService
	startDone chan struct{} // closed when the start phase ends
	startErr  error
	current   string // the Component whose start is running now, "" outside the start phase; guarded by mu

	beforeOnce sync.Once
	stopOnce   sync.Once
	stopDone   chan struct{} // closed when the Stop phase has ended
	stopErr    error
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
		ls.started = true
		late := lc.stopTaken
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

// migrateAndCheck runs the migrations through the Migrator, then every Component's Check, in
// order, each within the component timeout.
func (a *App) migrateAndCheck() error {
	lc := &a.life
	ctx := context.WithValue(context.Background(), serviceAppKey{}, &a.info)
	var migrator *serviceEntry
	var sets []migrate.Set
	for i := range lc.services {
		e := &lc.services[i]
		if e.migrator != nil && migrator == nil {
			migrator = e
		}
		sets = append(sets, e.sets...)
		if e.source != nil {
			sets = append(sets, e.source.Migrations())
		}
	}
	if migrator != nil && len(sets) > 0 {
		a.setCurrent(migrator.Name)
		m := migrator.migrator
		if err := a.invoke(migrator.Name, "Migrate", func(ctx context.Context) error { return m.Migrate(ctx, sets...) }, ctx, true); err != nil {
			return err
		}
	}
	for _, e := range lc.services {
		if e.checker != nil {
			a.setCurrent(e.Name)
			if err := a.invoke(e.Name, "Check", e.checker.Check, ctx, true); err != nil {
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
	var errs []error
	lc.beforeOnce.Do(func() {
		lc.markClosed()
		lc.waitStart(ctx)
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
	})
	return joinErrors(errs...)
}

// stopServices runs the Stop functions once, in reverse order, and ends the stop phase. Every
// caller gets the joined errors.
func (a *App) stopServices(ctx context.Context) error {
	lc := &a.life
	if len(lc.services) == 0 {
		return nil
	}
	lc.stopOnce.Do(func() {
		lc.mu.Lock()
		lc.stopTaken = true
		live := append([]*liveService(nil), lc.live...)
		lc.mu.Unlock()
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
		lc.stopErr = joinErrors(errs...)
		close(lc.stopDone)
	})
	return lc.stopErr
}

// waitStopped is what Listen and Serve do after the server has closed: wait for the services to
// stop, so main returning does not end the process in the middle of a Stop (ADR 0079).
func (a *App) waitStopped() {
	if len(a.life.services) > 0 {
		<-a.life.stopDone
	}
}

// invoke calls one service function, recovering a panic, and waits for it. With timed (Start, or a
// context already done) it waits at most Options.ComponentTimeout; otherwise until ctx ends. A function
// that has not returned by then is abandoned. Every outcome is logged on one line.
func (a *App) invoke(name, phase string, fn func(context.Context) error, ctx context.Context, timed bool) error {
	res := make(chan error, 1)
	began := time.Now()
	go func() {
		defer func() {
			if v := recover(); v != nil {
				a.log.Error("bites: panic in a service function", "service", name, "function", phase, "panic", v, "stack", string(debug.Stack()))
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
	var err error
	abandoned := ""
	select {
	case err = <-res:
	case <-timeout:
		abandoned = fmt.Sprintf("%s did not return within the service timeout (%v); it is abandoned", phase, a.life.wait())
	case <-done:
		select {
		case err = <-res:
		default:
			abandoned = phase + " did not return before the shutdown context ended; it is abandoned"
		}
	}
	if abandoned != "" {
		a.log.Warn(fmt.Sprintf("bites: service %q: %s", name, abandoned), "service", name, "function", phase, "took", time.Since(began))
		return fmt.Errorf("bites: service %q: %s: %w", name, phase, context.DeadlineExceeded)
	}
	msg := "bites: service stopped"
	switch phase {
	case "Start":
		msg = "bites: service started"
	case "BeforeShutdown":
		msg = "bites: service left"
	case "Migrate":
		msg = "bites: migrations ran"
	case "Check":
		msg = "bites: component checked"
	}
	if err != nil {
		a.log.Error(msg, "service", name, "took", time.Since(began), "err", err)
		return fmt.Errorf("bites: service %q: %s: %w", name, phase, err)
	}
	a.log.Log(context.Background(), slog.LevelInfo, msg, "service", name, "took", time.Since(began))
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

// refuseService panics at the constructor of a Service with the line that called it.
func refuseService(ctor, name, where, format string, args ...any) {
	label := ctor
	if name != "" {
		label += fmt.Sprintf("(%q)", name)
	}
	panic(&RegistrationError{msg: label + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where})
}

// Worker returns a Task that runs run on its own goroutine for the life of the app (ADR 0079),
// for Manage. run starts with the app and does not delay its start. The app cancels ctx (cause
// ErrServerClosed) once the drain is over, so run must watch ctx.Done and return; one that does
// not within the grace (or Options.ComponentTimeout under a close) is abandoned and logged.
// Logger(ctx) is the app's logger and Now(ctx) its clock.
//
// A run that returns before Stop, with an error or nil, or that panics, is logged at Error with
// the name of the worker and the error, and is not restarted: a worker that must survive its own
// failure loops inside run. An error from run after ctx was cancelled is logged at Warn, except
// context.Canceled, which is the expected way to stop. Worker panics at the call (a
// RegistrationError naming the line) for a name that is empty or has a space, a quote or a control
// character, and for a nil run.
func Worker(name string, run func(ctx context.Context) error) Task {
	where := callerWhere()
	if badServiceName(name) {
		refuseService("bites.Worker", "", where, "the name is empty or has a space, a quote or a control character: give the word the log and the errors call this worker by, such as \"mail-sender\"")
	}
	if run == nil {
		refuseService("bites.Worker", name, where, "run is nil: give the function the worker runs until its ctx is cancelled")
	}
	done := make(chan struct{})
	return Task{Service{
		Name: name,
		Start: func(ctx context.Context) error {
			go func() {
				defer close(done)
				err := guard(ctx, name, "worker", run)
				switch {
				case ctx.Err() == nil && err != nil:
					Logger(ctx).Error("bites: worker returned before Stop and is not restarted", "worker", name, "err", err)
				case ctx.Err() == nil:
					Logger(ctx).Error("bites: worker returned before Stop and is not restarted: it returned nil", "worker", name)
				case err != nil && !errors.Is(err, context.Canceled):
					Logger(ctx).Warn("bites: worker returned an error while stopping", "worker", name, "err", err)
				}
			}()
			return nil
		},
		Stop: func(context.Context) error {
			<-done
			return nil
		},
	}}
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

// EveryOptions are the settings of an Every. The zero value is valid: the first call is one
// interval after the app started.
type EveryOptions struct {
	// AtStart, when true, makes the first call of fn right after the Service started, on the
	// Service's own goroutine, before the first interval has passed: warm a cache, or reconcile
	// what a crash left behind. The call does not delay the start: Start returns first and the
	// app accepts connections while fn runs. It is the same call as every other one: the app's
	// clock, logger and ctx, serial with the interval calls, an error logged at Warn and a panic
	// recovered, and Stop cancels its ctx and waits for it. The intervals count from the start,
	// so when the start call takes longer than interval the ticks it missed are dropped and
	// logged as for any call. False (the zero value) is no call at start.
	AtStart bool
}

// Every returns a Task that calls fn once every interval for the life of the app, on the app's
// clock (Options.Clock, bitetest.Clock), so a test moves time instead of waiting (ADR 0079). By
// default the first call is one interval after the app started serving, not at start: a start
// never waits for the work, and a deploy does not run every sweep at once. For a first call right
// after the start, give EveryOptions{AtStart: true}.
//
// Calls are serial: fn is never running twice. A call that takes longer than interval delays the
// next one until it returns and the ticks it missed are dropped, not run in a burst: the next call
// is at the next multiple of interval after the first call's due time that is still ahead, and
// the log says at Warn how many were skipped. fn's ctx is the Service's life, cancelled before
// Stop, which waits for a call in progress to return (bounded as every Service function is).
//
// An error from fn is logged at Warn with the name, and the loop goes on. A panic in fn is
// recovered, logged at Error with its stack, and the loop goes on. Every panics at the call (a
// RegistrationError naming the line) for a name that is empty or has a space, a quote or a
// control character, for a nil fn, for an interval that is zero or negative, and when more than
// one EveryOptions is given. A schedule at a clock time is Cron (ADR 0092), not an option
// of Every; jitter is not offered. Give the result to App.Manage.
func Every(name string, interval time.Duration, fn func(ctx context.Context) error, opts ...EveryOptions) Task {
	where := callerWhere()
	if badServiceName(name) {
		refuseService("bites.Every", "", where, "the name is empty or has a space, a quote or a control character: give the word the log and the errors call this job by, such as \"purge-deleted\"")
	}
	if fn == nil {
		refuseService("bites.Every", name, where, "fn is nil: give the function called once every interval")
	}
	if interval <= 0 {
		shown := "0"
		if interval != 0 {
			shown = interval.String()
		}
		refuseService("bites.Every", name, where, "the interval %s is not a time between calls: give a positive duration, such as time.Minute", shown)
	}
	var o EveryOptions
	switch len(opts) {
	case 0:
	case 1:
		o = opts[0]
	default:
		refuseService("bites.Every", name, where, "%d options values were given; give one EveryOptions", len(opts))
	}
	done := make(chan struct{})
	return Task{Service{
		Name: name,
		Start: func(ctx context.Context) error {
			var clk clock.Clock = clock.Real()
			if a := serviceApp(ctx); a != nil && a.Clock != nil {
				clk = a.Clock
			}
			// The first timer is armed before Start returns, so the interval counts from the start
			// and a test that advances the clock right after Start cannot miss it. Each timer
			// carries its generation, so a tick of a timer that was replaced is ignored.
			// A tick carries the hold of a test clock (clockhook), so bitetest.Clock.Settle waits for
			// the run it starts; a tick dropped or stale releases it at once.
			tick := make(chan everyTick, 1)
			var gen atomic.Int64
			arm := func(d time.Duration) clock.Timer {
				g := gen.Add(1)
				return clk.AfterFunc(d, func() {
					t := everyTick{gen: g, release: clockhook.Run(clk)}
					select {
					case tick <- t:
					default:
						t.release()
					}
				})
			}
			due := clk.Now().Add(interval)
			first := arm(interval)
			go func() {
				defer close(done)
				runEvery(ctx, clk, name, interval, fn, o.AtStart, tick, &gen, arm, due, first)
			}()
			return nil
		},
		Stop: func(context.Context) error {
			<-done
			return nil
		},
	}}
}

// everyTick is one call of an Every's timer: its generation, and the release of the test clock's
// hold on the run it starts.
type everyTick struct {
	gen     int64
	release func()
}

func runEvery(ctx context.Context, clk clock.Clock, name string, interval time.Duration, fn func(context.Context) error, atStart bool, tick chan everyTick, gen *atomic.Int64, arm func(time.Duration) clock.Timer, due time.Time, t clock.Timer) {
	release := func() {}
	defer func() {
		t.Stop()
		release()
		select {
		case x := <-tick:
			x.release()
		default:
		}
	}()
	for startRun := atStart; ; {
		release()
		release = func() {}
		if !startRun {
			select {
			case <-ctx.Done():
				return
			case x := <-tick:
				release = x.release
				if x.gen != gen.Load() {
					continue
				}
			}
		} else if ctx.Err() != nil {
			return
		}
		if err := guard(ctx, name, "job", fn); err != nil && ctx.Err() == nil {
			Logger(ctx).Warn("bites: job failed, trying again at the next tick", "job", name, "err", err)
		}
		if ctx.Err() != nil {
			return
		}
		now := clk.Now()
		if startRun {
			startRun = false
			if now.Before(due) {
				continue // the timer armed in Start is still the next call
			}
			// The call at start overran the first interval: it stands in for the call due at the
			// start, and the timer armed in Start is replaced below.
			due = due.Add(-interval)
		}
		due = due.Add(interval)
		skipped := 0
		for !due.After(now) {
			due = due.Add(interval)
			skipped++
		}
		if skipped > 0 {
			Logger(ctx).Warn("bites: job took longer than its interval, the missed ticks are dropped", "job", name, "interval", interval, "skipped", skipped)
		}
		t.Stop()
		t = arm(due.Sub(now))
	}
}
