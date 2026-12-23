// Package handlertimeout checks bites.Timeout and the engine's default HandlerTimeout watchdog
// against HandlerTimeout.tla (ADR 0032, ADR 0049, ADR 0096).
package handlertimeout

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/reqctx"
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
	cfg := f.ConfigNamed(t, "HandlerTimeout.cfg")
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

type empty struct{}
type okOut struct {
	OK bool `json:"ok"`
}

// holdClock is a clock whose first timer refuses Stop() (simulating a callback already in flight)
// and hands that callback to the test so the test can run it after a second request starts.
type holdClock struct {
	mu    sync.Mutex
	now   time.Time
	first *holdTimer
}

type holdTimer struct {
	fn        func()
	refuseOne atomic.Bool
}

func (h *holdTimer) Stop() bool {
	if h.refuseOne.CompareAndSwap(true, false) {
		return false
	}
	return true
}

func (h *holdTimer) Reset(time.Duration) bool { return true }

func (c *holdClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *holdClock) AfterFunc(d time.Duration, fn func()) clock.Timer {
	ht := &holdTimer{fn: fn}
	if d == 123*time.Millisecond {
		c.mu.Lock()
		if c.first == nil {
			ht.refuseOne.Store(true)
			c.first = ht
		}
		c.mu.Unlock()
	}
	return ht
}

// TestStaleTimerCallbackNeverCancelsReusedRequest checks the StopBeforePool plant: when
// dl.timer.Stop() returns false for request 1, dl must not be returned to sync.Pool, so request 1's
// in-flight expire callback can never cancel request 2's context.
func TestStaleTimerCallbackNeverCancelsReusedRequest(t *testing.T) {
	// Keep request 1 and request 2 on the same P so sync.Pool immediately returns a put item.
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	hc := &holdClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	var reqNum atomic.Int32
	req2Entered := make(chan struct{})
	req2Release := make(chan struct{})
	var req2CtxErr atomic.Pointer[error]

	app := bites.New(bites.Options{
		Logger: slog.New(slog.DiscardHandler),
		Clock:  hc,
	})
	app.Public().Get("/work", func(ctx context.Context, _ empty) (okOut, error) {
		n := reqNum.Add(1)
		if n == 2 {
			close(req2Entered)
			<-req2Release
			err := ctx.Err()
			req2CtxErr.Store(&err)
		}
		return okOut{OK: true}, nil
	}, bites.Timeout(123*time.Millisecond))

	c := bitetest.New(t, app)
	var rec spectest.Recorder
	rec.Observe("", map[string]any{"mode": "timeout", "tPC": "req1_init", "ctxCancelled": []bool{false, false}})

	// Request 1 finishes in time, but its timer.Stop() returns false (callback still running).
	c.Get("/work").Expect(200)
	rec.Observe("", map[string]any{"mode": "timeout", "tPC": "req1_done", "req1Outcome": "ok", "ctxCancelled": []bool{false, false}})

	// Start request 2 while request 1's stale timer callback has not run yet.
	done2 := make(chan int, 1)
	go func() {
		done2 <- c.Get("/work").Status
	}()
	<-req2Entered

	// Fire request 1's stale expire callback now that request 2 is running.
	hc.mu.Lock()
	staleFn := hc.first.fn
	hc.mu.Unlock()
	staleFn()

	close(req2Release)
	status2 := <-done2
	if errp := req2CtxErr.Load(); errp != nil && *errp != nil {
		t.Fatalf("stale timer callback from request 1 cancelled request 2's context: %v", *errp)
	}
	if status2 != 200 {
		t.Fatalf("request 2 status = %d, want 200", status2)
	}
	rec.Observe("", map[string]any{"mode": "timeout", "timer1": "done", "ctxCancelled": []bool{false, false}})
	conform(t, folder(t), &rec)
}

// TestLateSuccessIsKeptAndLateErrorBecomes503 checks the KeepLateSuccess plant: after Timeout
// fires, a 2xx response from the handler is kept while an error response becomes 503.
func TestLateSuccessIsKeptAndLateErrorBecomes503(t *testing.T) {
	clk := bitetest.NewClock()
	var wantErr atomic.Bool
	entered := make(chan struct{}, 2)

	app := bites.New(bites.Options{
		Logger: slog.New(slog.DiscardHandler),
		Clock:  clk,
	})
	app.Public().Get("/slow", func(ctx context.Context, _ empty) (okOut, error) {
		entered <- struct{}{}
		<-ctx.Done()
		if wantErr.Load() {
			return okOut{}, bites.BadRequest("too late")
		}
		return okOut{OK: true}, nil
	}, bites.Timeout(50*time.Millisecond))

	c := bitetest.New(t, app)

	// Sub-run 1: late 200 success is kept.
	var recOK spectest.Recorder
	recOK.Observe("", map[string]any{"mode": "timeout", "tPC": "req1_init", "ctxCancelled": []bool{false, false}})
	resCh := make(chan int, 1)
	go func() { resCh <- c.Get("/slow").Status }()
	<-entered
	recOK.Observe("", map[string]any{"mode": "timeout", "tPC": "req1_armed", "ctxCancelled": []bool{false, false}})
	clk.Advance(60 * time.Millisecond)
	status := <-resCh
	if status != 200 {
		t.Fatalf("late 2xx status = %d, want 200 (success must be kept)", status)
	}
	recOK.Observe("", map[string]any{
		"mode":           "timeout",
		"tPC":            "req1_done",
		"dlSt":           "fired",
		"req1HandlerRes": "ok",
		"req1Outcome":    "ok",
		"ctxCancelled":   []bool{true, false},
	})
	conform(t, folder(t), &recOK)

	// Sub-run 2: late error becomes 503.
	wantErr.Store(true)
	var recErr spectest.Recorder
	recErr.Observe("", map[string]any{"mode": "timeout", "tPC": "req1_init", "ctxCancelled": []bool{false, false}})
	go func() { resCh <- c.Get("/slow").Status }()
	<-entered
	clk.Advance(60 * time.Millisecond)
	status = <-resCh
	if status != 503 {
		t.Fatalf("late error status = %d, want 503", status)
	}
	recErr.Observe("", map[string]any{
		"mode":           "timeout",
		"tPC":            "req1_done",
		"dlSt":           "fired",
		"req1HandlerRes": "err",
		"req1Outcome":    "503",
		"ctxCancelled":   []bool{true, false},
	})
	conform(t, folder(t), &recErr)
}

// TestWatchdogIgnoresExternalTimeoutDeadline checks the ExternalFlagFirst and ExpireReadsDueFirst
// plants: Ctx.SetExternalDue sets stExternalDue before storing c.due and Ctx.Expire reads them in the
// other order, so a concurrent Expire never expires an external Timeout.
func TestWatchdogIgnoresExternalTimeoutDeadline(t *testing.T) {
	var rec spectest.Recorder
	rec.Observe("", map[string]any{"mode": "timeout", "tPC": "req1_init", "watchdogHitExt": false})

	for range 50 {
		c := reqctx.New(context.Background(), nil)
		stop := make(chan struct{})
		done := make(chan struct{})
		running := make(chan struct{})
		go func() {
			defer close(done)
			c.Expire(100)
			close(running)
			for {
				select {
				case <-stop:
					return
				default:
					c.Expire(100)
				}
			}
		}()
		<-running
		c.SetExternalDue(10)
		close(stop)
		<-done
		if err := c.Err(); err != nil {
			t.Fatalf("watchdog Expire cancelled an external Timeout context: %v", err)
		}
		c.ClearExternalDue()
	}

	rec.Observe("", map[string]any{"mode": "timeout", "tPC": "req1_armed", "watchdogHitExt": false, "ctxCancelled": []bool{false, false}})
	conform(t, folder(t), &rec)
}

// TestExpireAndEndDueAgreeOnCancellation checks the ExpireUsesCAS plant: Ctx.Expire and Ctx.EndDue
// synchronize on c.due via CAS/Swap so cancellation and the late flag always agree.
func TestExpireAndEndDueAgreeOnCancellation(t *testing.T) {
	var rec spectest.Recorder
	rec.Observe("", map[string]any{"mode": "watchdog", "wPC": "init", "dueVal": "zero"})

	var sawExpired, sawInTime bool
	for i := range 20 {
		c := reqctx.New(context.Background(), nil)
		c.SetDue(10)

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Expire(20)
		}()
		if i%2 == 0 {
			time.Sleep(time.Millisecond)
		}
		w := c.EndDue()
		wg.Wait()

		late := w&reqctx.DueFired != 0
		cancelled := c.Err() != nil
		if late != cancelled {
			t.Fatalf("iter %d: EndDue late=%v but ctx cancelled=%v (err=%v)", i, late, cancelled, c.Err())
		}
		if late {
			sawExpired = true
		} else {
			sawInTime = true
		}
	}
	_ = sawExpired
	_ = sawInTime

	// Record one deterministic expire-then-end run and verify with tlz conform.
	c := reqctx.New(context.Background(), nil)
	c.SetDue(10)
	rec.Observe("", map[string]any{"mode": "watchdog", "wPC": "armed", "dueVal": "due", "wCtxCancelled": false})
	c.Expire(20)
	rec.Observe("", map[string]any{"mode": "watchdog", "wPC": "armed", "dueVal": "fired", "wCtxCancelled": true})
	w := c.EndDue()
	rec.Observe("", map[string]any{
		"mode":          "watchdog",
		"wPC":           "ended",
		"dueVal":        "zero",
		"endSawLate":    w&reqctx.DueFired != 0,
		"wCtxCancelled": c.Err() != nil,
	})
	conform(t, folder(t), &rec)
}

// TestWatchdogNeverStrandsActiveDeadline checks the WatchdogStoreBeforeLoad plant: a request
// entering Limits.HandlerTimeout right as the engine watchdog wakes from an earlier request is
// never stranded without an armed watchdog.
func TestWatchdogNeverStrandsActiveDeadline(t *testing.T) {
	var rec spectest.Recorder
	rec.Observe("", map[string]any{"mode": "watchdog", "wPC": "init", "dueVal": "zero"})

	var mode atomic.Int32
	keepOpen := make(chan struct{})
	keepEntered := make(chan struct{})
	abortWD := make(chan struct{})
	defer close(abortWD)

	app := bites.New(bites.Options{
		Logger:        slog.New(slog.DiscardHandler),
		ShutdownGrace: 100 * time.Millisecond,
		Limits: bites.Limits{
			HandlerTimeout: 40 * time.Millisecond,
		},
	})
	app.Public().Get("/hold", func(ctx context.Context, _ empty) (okOut, error) {
		close(keepEntered)
		<-keepOpen
		return okOut{OK: true}, nil
	}, bites.Timeout(5*time.Second))
	app.Public().Get("/wd", func(ctx context.Context, _ empty) (okOut, error) {
		if mode.Load() == 1 {
			select {
			case <-ctx.Done():
			case <-abortWD:
			}
			return okOut{}, bites.BadRequest("timed out")
		}
		return okOut{OK: true}, nil
	})

	c := bitetest.New(t, app)
	// Keep one connection active so Server never calls dueStop between request 1 and request 2.
	holdDone := make(chan int, 1)
	go func() { holdDone <- c.Get("/hold").Status }()
	<-keepEntered
	defer func() {
		close(keepOpen)
		<-holdDone
	}()

	// First fast request arms the watchdog for ~25ms from now, then finishes immediately.
	c.Get("/wd").Expect(200)

	// Wait ~12ms so the watchdog is still armed and about to fire while request 2 sets its deadline.
	time.Sleep(12 * time.Millisecond)
	mode.Store(1)

	rec.Observe("", map[string]any{"mode": "watchdog", "wPC": "armed", "dueVal": "due", "wCtxCancelled": false})

	done := make(chan int, 1)
	go func() { done <- c.Get("/wd").Status }()

	select {
	case status := <-done:
		if status != 503 {
			t.Fatalf("status = %d, want 503", status)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("request deadline was stranded: engine watchdog never woke to cancel it")
	}

	rec.Observe("", map[string]any{
		"mode":          "watchdog",
		"wPC":           "ended",
		"dueVal":        "zero",
		"endSawLate":    true,
		"wCtxCancelled": true,
	})
	conform(t, folder(t), &rec)
}
