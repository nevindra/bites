// Package appshutdown checks Component start and shutdown of bites.App against
// AppShutdown.tla (ADR 0079, ADR 0096).
package appshutdown

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/specs/spectest"
)

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func conform(t *testing.T, f spectest.Folder, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	cfg := f.ConfigNamed(t, "AppShutdown.cfg")
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "14", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if outp, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, outp, rec)
	}
	t.Logf("the recorded run, %d observations, is a behaviour of %s under %s", rec.Len(), f.Name, cfg.Base())
}

type tracker struct {
	mu        sync.Mutex
	rec       spectest.Recorder
	started   [2]bool
	stopCount [2]int
	stopOrder []int
	released  [2]int
	drained   [2]bool
	closed    bool
}

func (tr *tracker) snapLocked(extra map[string]any) {
	m := map[string]any{
		"started":   []bool{tr.started[0], tr.started[1]},
		"stopCount": []int{tr.stopCount[0], tr.stopCount[1]},
		"closed":    tr.closed,
		"released":  []int{tr.released[0], tr.released[1]},
		"drained":   []bool{tr.drained[0], tr.drained[1]},
	}
	for k, v := range extra {
		m[k] = v
	}
	tr.rec.Observe("", m)
}

func (tr *tracker) markStarted(idx int) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.started[idx-1] = true
	tr.snapLocked(nil)
}

func (tr *tracker) markStopped(idx int, inLoop bool) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.stopCount[idx-1]++
	if inLoop {
		tr.stopOrder = append(tr.stopOrder, idx)
	}
	tr.snapLocked(nil)
}

func (tr *tracker) markReleased(idx int) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.released[idx-1]++
	tr.snapLocked(nil)
}

func (tr *tracker) markClosed() {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.closed = true
	tr.snapLocked(nil)
}

func (tr *tracker) markDrained(idx int) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.drained[idx-1] = true
	tr.snapLocked(nil)
}

func (tr *tracker) finish(withOrder bool) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	extra := map[string]any{
		"startPC": "done",
		"stopPC":  "done",
	}
	if withOrder {
		ord := make([]int, len(tr.stopOrder))
		copy(ord, tr.stopOrder)
		extra["stopOrder"] = ord
	}
	tr.snapLocked(extra)
}

func discardOpts(grace, compTimeout time.Duration) bites.Options {
	return bites.Options{
		Logger:           slog.New(slog.DiscardHandler),
		ShutdownGrace:    grace,
		ComponentTimeout: compTimeout,
	}
}

func listenLoopback(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// TestNormalStartAndReverseShutdown checks the ReverseStopOrder plant: two started components
// are stopped in strict reverse order (2, then 1).
func TestNormalStartAndReverseShutdown(t *testing.T) {
	var tr tracker
	tr.snapLocked(map[string]any{"startPC": "init", "stopPC": "idle"})

	bothStarted := make(chan struct{})
	app := bites.New(discardOpts(2*time.Second, 2*time.Second))
	app.Manage(bites.Service{
		Name:  "c1",
		Start: func(context.Context) error { tr.markStarted(1); return nil },
		Stop:  func(context.Context) error { tr.markStopped(1, true); return nil },
	})
	app.Manage(bites.Service{
		Name: "c2",
		Start: func(context.Context) error {
			tr.markStarted(2)
			close(bothStarted)
			return nil
		},
		Stop: func(context.Context) error { tr.markStopped(2, true); return nil },
	})

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Serve(ctx, listenLoopback(t)) }()

	<-bothStarted
	tr.markClosed()
	cancel()
	if err := <-served; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	tr.finish(true)

	if len(tr.stopOrder) != 2 || tr.stopOrder[0] != 2 || tr.stopOrder[1] != 1 {
		t.Fatalf("stopOrder = %v, want [2 1]", tr.stopOrder)
	}
	conform(t, folder(t), &tr.rec)
}

// TestFailedStartStopsOnlyEarlierStartedComponents checks the OnlyStopStarted plant: when
// component 2's Start fails, component 1 is stopped once and component 2 is never stopped.
func TestFailedStartStopsOnlyEarlierStartedComponents(t *testing.T) {
	var tr tracker
	tr.snapLocked(map[string]any{"startPC": "init", "stopPC": "idle"})

	boom := errors.New("boom")
	app := bites.New(discardOpts(2*time.Second, 2*time.Second))
	app.Manage(bites.Service{
		Name:  "c1",
		Start: func(context.Context) error { tr.markStarted(1); return nil },
		Stop:  func(context.Context) error { tr.markStopped(1, true); return nil },
	})
	app.Manage(bites.Service{
		Name:  "c2",
		Start: func(context.Context) error { return boom },
		Stop:  func(context.Context) error { tr.markStopped(2, true); return nil },
	})

	err := app.Serve(context.Background(), listenLoopback(t))
	if !errors.Is(err, boom) {
		t.Fatalf("Serve = %v, want boom", err)
	}
	tr.mu.Lock()
	tr.snapLocked(map[string]any{
		"startPC":   "done",
		"stopOrder": []int{1},
	})
	sc := tr.stopCount
	tr.mu.Unlock()

	if sc[0] != 1 || sc[1] != 0 {
		t.Fatalf("stopCount = %v, want [1 0]", sc)
	}
	conform(t, folder(t), &tr.rec)
}

// pool is a Component that only holds something to close.
type pool func()

func (pool) ComponentName() string { return "pool" }
func (p pool) Close() error        { p(); return nil }

// TestWhatIsNeverReachedIsReleasedOnce checks the CloseUnreached plant: component 2 is never
// reached, because Start(1) fails, or because Shutdown ends the start phase during Start(1), and
// it is closed once.
func TestWhatIsNeverReachedIsReleasedOnce(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		var tr tracker
		tr.snapLocked(map[string]any{"startPC": "init", "stopPC": "idle"})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		entered := make(chan struct{})
		app := bites.New(discardOpts(2*time.Second, 2*time.Second))
		app.Manage(bites.Service{
			Name: "c1",
			Start: func(life context.Context) error {
				if !shutdown {
					return errors.New("boom")
				}
				close(entered)
				<-life.Done()
				tr.markStarted(1)
				return nil
			},
			Stop: func(context.Context) error { tr.markStopped(1, true); return nil },
		})
		app.Manage(pool(func() { tr.markReleased(2) }))

		served := make(chan error, 1)
		go func() { served <- app.Serve(ctx, listenLoopback(t)) }()
		if shutdown {
			<-entered
			tr.markClosed()
			cancel()
		}
		<-served
		if shutdown {
			tr.finish(true)
		} else {
			tr.mu.Lock()
			tr.snapLocked(map[string]any{"startPC": "done"})
			tr.mu.Unlock()
		}
		if tr.released != [2]int{0, 1} {
			t.Fatalf("shutdown %t: released = %v, want [0 1]", shutdown, tr.released)
		}
		conform(t, folder(t), &tr.rec)
	}
}

// TestShutdownDuringFailingStartDoesNotDeadlock checks the WaitOutsideBeforeOnce plant:
// Shutdown arriving while Start(2) is running and about to fail must not deadlock on beforeOnce.
func TestShutdownDuringFailingStartDoesNotDeadlock(t *testing.T) {
	var tr tracker
	tr.snapLocked(map[string]any{"startPC": "init", "stopPC": "idle"})

	entered := make(chan struct{})
	boom := errors.New("start failed during shutdown")
	app := bites.New(discardOpts(5*time.Second, 5*time.Second))
	app.Manage(bites.Service{
		Name:  "c1",
		Start: func(context.Context) error { tr.markStarted(1); return nil },
		Stop:  func(context.Context) error { tr.markStopped(1, true); return nil },
	})
	app.Manage(bites.Service{
		Name: "c2",
		Start: func(ctx context.Context) error {
			close(entered)
			<-ctx.Done()
			// Small yield so beforeShutdown enters waitStart before Start returns the error.
			time.Sleep(15 * time.Millisecond)
			return boom
		},
		Stop: func(context.Context) error { tr.markStopped(2, true); return nil },
	})

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Serve(ctx, listenLoopback(t)) }()

	<-entered
	tr.markClosed()
	startedShutdown := time.Now()
	cancel()

	select {
	case <-served:
	case <-time.After(1 * time.Second):
		t.Fatal("Serve deadlocked when Start failed concurrently with Shutdown")
	}
	if elapsed := time.Since(startedShutdown); elapsed > 1*time.Second {
		t.Fatalf("shutdown took %v, expected prompt completion without deadlock", elapsed)
	}
	tr.finish(true)

	if tr.stopCount[0] != 1 || tr.stopCount[1] != 0 {
		t.Fatalf("stopCount = %v, want [1 0]", tr.stopCount)
	}
	conform(t, folder(t), &tr.rec)
}

// TestLateFinishingStartIsStoppedOnce checks the StopLateStart plant: when Shutdown's waitStart
// times out while Start(2) is still running and stopServices completes, Start(2) returning nil
// afterwards must still stop component 2.
func TestLateFinishingStartIsStoppedOnce(t *testing.T) {
	var tr tracker
	tr.snapLocked(map[string]any{"startPC": "init", "stopPC": "idle"})

	entered2 := make(chan struct{})
	c1Stopped := make(chan struct{})
	release2 := make(chan struct{})
	c2Stopped := make(chan struct{})

	// Tight ShutdownGrace so waitStart(ctx) returns early and stopServices runs while Start(2) is blocked.
	app := bites.New(discardOpts(25*time.Millisecond, 2*time.Second))
	app.Manage(bites.Service{
		Name:  "c1",
		Start: func(context.Context) error { tr.markStarted(1); return nil },
		Stop: func(context.Context) error {
			tr.markStopped(1, true)
			close(c1Stopped)
			return nil
		},
	})
	app.Manage(bites.Service{
		Name: "c2",
		Start: func(context.Context) error {
			close(entered2)
			<-release2
			tr.markStarted(2)
			return nil
		},
		Stop: func(context.Context) error {
			tr.markStopped(2, false)
			close(c2Stopped)
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Serve(ctx, listenLoopback(t)) }()

	<-entered2
	tr.markClosed()
	cancel()
	<-c1Stopped
	// Wait briefly for stopServices to finish its loop before releasing Start(2).
	time.Sleep(20 * time.Millisecond)
	close(release2)

	select {
	case <-c2Stopped:
	case <-time.After(1 * time.Second):
		t.Fatal("late-finishing component c2 was never stopped")
	}
	select {
	case <-served:
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return")
	}
	tr.finish(false)

	if tr.stopCount[0] != 1 || tr.stopCount[1] != 1 {
		t.Fatalf("stopCount = %v, want [1 1]", tr.stopCount)
	}
	conform(t, folder(t), &tr.rec)
}

// TestLateStartRacingStopServicesIsNeverStoppedTwice checks the NoDoubleStop plant: when Start(2)
// returns nil right as stopServices sets stopTaken = true, component 2 is stopped exactly once.
func TestLateStartRacingStopServicesIsNeverStoppedTwice(t *testing.T) {
	// Run enough iterations with tight timing to exercise the interleaving between
	// stopServices setting stopTaken=true and reading ls.started.
	for iter := range 20 {
		var c2Stops atomic.Int32
		entered2 := make(chan struct{})
		beforeReached := make(chan struct{})
		release2 := make(chan struct{})

		app := bites.New(discardOpts(5*time.Millisecond, 2*time.Second))
		app.Manage(bites.Service{
			Name:  "c1",
			Start: func(context.Context) error { return nil },
			BeforeShutdown: func(context.Context) error {
				close(beforeReached)
				return nil
			},
			Stop: func(context.Context) error { return nil },
		})
		app.Manage(bites.Service{
			Name: "c2",
			Start: func(context.Context) error {
				close(entered2)
				<-release2
				return nil
			},
			Stop: func(context.Context) error {
				c2Stops.Add(1)
				return nil
			},
		})

		ctx, cancel := context.WithCancel(context.Background())
		served := make(chan error, 1)
		go func() { served <- app.Serve(ctx, listenLoopback(t)) }()

		<-entered2
		cancel()
		<-beforeReached
		time.Sleep(time.Duration(1+iter%5) * time.Millisecond)
		close(release2)
		<-served

		if got := c2Stops.Load(); got != 1 {
			t.Fatalf("iter %d: c2 Stop called %d times, want 1", iter, got)
		}
	}
}

// TestNoStopRunsBesideADrain checks the StopWaitsForDrains plant: the Drain of component 1 is
// held, and neither component is stopped until it has returned.
func TestNoStopRunsBesideADrain(t *testing.T) {
	var tr tracker
	tr.snapLocked(map[string]any{"startPC": "init", "stopPC": "idle"})

	bothStarted := make(chan struct{})
	held, release := make(chan struct{}), make(chan struct{})
	app := bites.New(discardOpts(2*time.Second, 2*time.Second))
	app.Manage(bites.Service{
		Name:  "c1",
		Start: func(context.Context) error { tr.markStarted(1); return nil },
		Drain: func(context.Context) error {
			close(held)
			<-release
			tr.markDrained(1)
			return nil
		},
		Stop: func(context.Context) error { tr.markStopped(1, true); return nil },
	})
	app.Manage(bites.Service{
		Name:  "c2",
		Start: func(context.Context) error { tr.markStarted(2); close(bothStarted); return nil },
		Stop:  func(context.Context) error { tr.markStopped(2, true); return nil },
	})

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Serve(ctx, listenLoopback(t)) }()

	<-bothStarted
	tr.markClosed()
	cancel()
	<-held
	time.Sleep(20 * time.Millisecond) // long enough for a Stop that did not wait to have run
	tr.mu.Lock()
	early := tr.stopCount
	tr.mu.Unlock()
	close(release)
	if err := <-served; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	tr.finish(true)

	if early != [2]int{0, 0} {
		t.Fatalf("stopCount = %v while a Drain was running, want [0 0]", early)
	}
	conform(t, folder(t), &tr.rec)
}

// TestAStartThatFailsDuringAShutdownIsNotDrained checks the NoDrainOnceStopping plant: component
// 2's Start fails while a Shutdown waits for it, the failed start stops component 1, and the
// Shutdown then calls no Drain.
func TestAStartThatFailsDuringAShutdownIsNotDrained(t *testing.T) {
	var tr tracker
	tr.snapLocked(map[string]any{"startPC": "init", "stopPC": "idle"})

	entered := make(chan struct{})
	var drains atomic.Int32
	app := bites.New(discardOpts(5*time.Second, 5*time.Second))
	app.Manage(bites.Service{
		Name:  "c1",
		Start: func(context.Context) error { tr.markStarted(1); return nil },
		Drain: func(context.Context) error { drains.Add(1); tr.markDrained(1); return nil },
		Stop:  func(context.Context) error { tr.markStopped(1, true); return nil },
	})
	app.Manage(bites.Service{
		Name: "c2",
		Start: func(ctx context.Context) error {
			close(entered)
			<-ctx.Done()
			// Small yield so beforeShutdown enters waitStart before Start returns the error.
			time.Sleep(15 * time.Millisecond)
			return errors.New("start failed during shutdown")
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Serve(ctx, listenLoopback(t)) }()

	<-entered
	tr.markClosed()
	cancel()
	<-served
	// Serve returns for the failed start before the Shutdown that the context's end began is over.
	time.Sleep(50 * time.Millisecond)

	if n := drains.Load(); n != 0 {
		t.Fatalf("Drain was called %d times after the failed start had stopped its component", n)
	}
	tr.finish(true)
	conform(t, folder(t), &tr.rec)
}

// TestAStartStillRunningIsNotDrained checks the DrainOnlyStarted plant: the Shutdown's grace ends
// while Start(2) is running, and component 2, which never started, is not drained.
func TestAStartStillRunningIsNotDrained(t *testing.T) {
	var tr tracker
	tr.snapLocked(map[string]any{"startPC": "init", "stopPC": "idle"})

	entered := make(chan struct{})
	release := make(chan struct{})
	c1Stopped := make(chan struct{})
	c2Stopped := make(chan struct{})
	var drains2 atomic.Int32
	app := bites.New(discardOpts(25*time.Millisecond, 2*time.Second))
	app.Manage(bites.Service{
		Name:  "c1",
		Start: func(context.Context) error { tr.markStarted(1); return nil },
		Stop:  func(context.Context) error { tr.markStopped(1, true); close(c1Stopped); return nil },
	})
	app.Manage(bites.Service{
		Name: "c2",
		Start: func(context.Context) error {
			close(entered)
			<-release
			tr.markStarted(2)
			return nil
		},
		Drain: func(context.Context) error { drains2.Add(1); tr.markDrained(2); return nil },
		Stop:  func(context.Context) error { tr.markStopped(2, false); close(c2Stopped); return nil },
	})

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Serve(ctx, listenLoopback(t)) }()

	<-entered
	tr.markClosed()
	cancel()
	<-c1Stopped // the stop phase has run, so whatever was drained has been
	close(release)
	<-c2Stopped
	<-served

	if n := drains2.Load(); n != 0 {
		t.Fatalf("Drain of a component whose Start was still running was called %d times", n)
	}
	tr.finish(false)
	conform(t, folder(t), &tr.rec)
}
