// Package brokerlifecycle checks the life of a module's Broker against BrokerLifecycle.tla
// (ADR 0096): it drives a real modules/pg/notify Broker on a real Postgres through a delivery, a
// lost connection and the gap after it, and the two ways it ends, and checks that what the Broker
// and its subscriptions went through is a behaviour of the spec. It needs BITES_PG_URL.
package brokerlifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg/notify"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/specs/spectest"
)

const (
	hidden = 8 // steps of the model that may happen between two observations
	wait   = 5 * time.Second
)

// rig is one Broker and what it was seen to do. The subscriptions are the model's s1 and s2.
type rig struct {
	t      *testing.T
	b      *notify.Broker
	app    string // the application_name of its connections
	admin  *pgx.Conn
	mu     sync.Mutex
	rec    spectest.Recorder
	runSt  string
	close  string
	st     map[string]string
	dl     map[string]bool
	gapped chan struct{}
}

func newRig(t *testing.T) *rig {
	raw := os.Getenv("BITES_PG_URL")
	if raw == "" {
		const why = "BITES_PG_URL names no Postgres, so the conformance of pg/notify to BrokerLifecycle.tla is not checked; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres"
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + why)
		}
		t.Skip(why)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("BITES_PG_URL does not parse")
	}
	r := &rig{t: t, app: fmt.Sprintf("bites-spec-broker-%d-%d", os.Getpid(), time.Now().UnixNano()%1e9), runSt: "idle", close: "none",
		st: map[string]string{"s1": "none", "s2": "none"}, dl: map[string]bool{"s1": false, "s2": false}, gapped: make(chan struct{}, 8)}
	q := u.Query()
	q.Set("application_name", r.app)
	u.RawQuery = q.Encode()
	r.b = notify.New(notify.Options{URL: bites.NewSecret(u.String()), Channel: r.app, Log: slog.New(slog.DiscardHandler),
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond})
	t.Cleanup(func() { r.b.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if r.admin, err = pgx.Connect(ctx, raw); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.admin.Close(context.Background()) })
	r.observe()
	return r
}

// observe records the state the code is in.
func (r *rig) observe() {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, dl := map[string]any{}, map[string]any{}
	for k, v := range r.st {
		st[k] = v
	}
	for k, v := range r.dl {
		dl[k] = v
	}
	r.rec.Observe("", map[string]any{"runSt": r.runSt, "closeSt": r.close, "live": r.b.Ready(), "st": st, "dl": dl})
}

func (r *rig) set(f func()) {
	r.mu.Lock()
	f()
	r.mu.Unlock()
}

func (r *rig) subscribe(id string, deliver func()) {
	r.set(func() { r.st[id] = "open" })
	r.b.Subscribe("spec.topic", realtime.Subscriber{
		Deliver: func([]byte) {
			if deliver != nil {
				r.set(func() { r.dl[id] = true })
				r.observe()
				deliver()
				r.set(func() { r.dl[id] = false })
				r.observe()
			}
		},
		Gap:  func() { r.gapped <- struct{}{} },
		Fail: func(error) { r.set(func() { r.st[id] = "failed" }) },
	})
	r.observe()
}

func (r *rig) run(ctx context.Context) <-chan error {
	done := make(chan error, 1)
	go func() { done <- r.b.Run(ctx) }()
	return done
}

func (r *rig) ready() {
	r.t.Helper()
	deadline := time.Now().Add(wait)
	for !r.b.Ready() {
		if time.Now().After(deadline) {
			r.t.Fatal("the Broker was not ready in 5 s")
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *rig) returned(done <-chan error) error {
	r.t.Helper()
	select {
	case err := <-done:
		r.set(func() { r.runSt = "returned" })
		r.observe()
		return err
	case <-time.After(wait):
		r.t.Fatal("Run did not return in 5 s")
		return nil
	}
}

func (r *rig) closeBroker() {
	r.t.Helper()
	if err := r.b.Close(); err != nil {
		r.t.Fatal(err)
	}
	r.set(func() { r.close = "returned" })
	r.observe()
}

func TestARunWhoseContextEndsClosesTheBrokerAfterADeliveryAndAGap(t *testing.T) {
	r := newRig(t)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	r.subscribe("s1", func() { entered <- struct{}{}; <-release })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := r.run(ctx)
	r.set(func() { r.runSt = "running" })
	r.ready()
	r.observe()
	select { // the subscription made before Run is owed the gap of the connection that was not there
	case <-r.gapped:
	case <-time.After(wait):
		t.Fatal("no Gap for a subscription made before the connection")
	}
	if err := r.b.Publish(context.Background(), "spec.topic", []byte(`1`)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(wait):
		t.Fatal("nothing was delivered")
	}
	close(release)
	if _, err := r.admin.Exec(context.Background(), "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = $1 AND query LIKE 'LISTEN%'", r.app); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.gapped:
	case <-time.After(wait):
		t.Fatal("no Gap after the connection was terminated")
	}
	r.ready()
	r.observe()
	cancel()
	if err := r.returned(done); err != nil {
		t.Fatalf("Run returned %v", err)
	}
	r.subscribe2AfterEnd()
	r.closeBroker()
	r.conform()
}

// subscribe2AfterEnd makes s2 on a Broker that has ended, which fails at once.
func (r *rig) subscribe2AfterEnd() {
	r.t.Helper()
	failed := false
	r.b.Subscribe("spec.topic", realtime.Subscriber{Fail: func(error) { failed = true }})
	if failed {
		r.set(func() { r.st["s2"] = "failed" })
	} else {
		r.set(func() { r.st["s2"] = "open" })
	}
	r.observe()
}

func TestARunAfterCloseMakesNoConnection(t *testing.T) {
	r := newRig(t)
	r.subscribe("s1", nil)
	r.closeBroker()
	done := r.run(context.Background())
	// A Run that connects in spite of the Close is seen live here, and is then told apart from
	// the model, in which the Broker is closed and has no connection.
	var err error
	select {
	case err = <-done:
		r.set(func() { r.runSt = "returned" })
	case <-time.After(wait / 5):
		r.set(func() { r.runSt = "running" })
	}
	r.observe()
	if !errors.Is(err, realtime.ErrBrokerClosed) {
		t.Errorf("Run after Close returned %v, want an error that wraps ErrBrokerClosed", err)
	}
	r.conform()
}

// conform checks the recorded run against the spec with its plants TRUE.
func (r *rig) conform() {
	r.t.Helper()
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		r.t.Fatal(err)
	}
	bin := spectest.Checker(r.t)
	trace := filepath.Join(r.t.TempDir(), "run.jsonl")
	r.mu.Lock()
	run := r.rec.String()
	r.mu.Unlock()
	if err := os.WriteFile(trace, []byte(run), 0o644); err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", strconv.Itoa(hidden), "-stutter", "-trace", trace, "-config", f.Configs[0].Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("the recorded run of the Broker is not a behaviour of %s (%v):\n%s\nthe run:\n%s", f.Name, err, out, run)
	}
	r.t.Logf("a behaviour of %s:\n%s", f.Name, run)
}
