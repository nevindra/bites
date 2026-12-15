package natsbroker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/realtime"
)

// startFlushBroker returns a live Broker whose rounds are counted and, when gate is not nil,
// held in front of the PING until the test sends on gate.
func startFlushBroker(t *testing.T, gate chan struct{}) (*Broker, *atomic.Int32) {
	t.Helper()
	u := os.Getenv("BITES_NATS_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: BITES_NATS_URL names no NATS server")
		}
		t.Skip("BITES_NATS_URL names no NATS server, so this test that needs one is skipped; for example BITES_NATS_URL=nats://127.0.0.1:54222")
	}
	b := New(Options{URL: bites.NewSecret(u), Prefix: fmt.Sprintf("fl%d_%d", os.Getpid(), time.Now().UnixNano()), Log: slog.New(slog.DiscardHandler)})
	rounds := new(atomic.Int32)
	b.beforePing = func() {
		rounds.Add(1)
		if gate != nil {
			<-gate
		}
	}
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })
	for end := time.Now().Add(10 * time.Second); !b.Ready(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for the broker to listen")
		}
	}
	return b, rounds
}

// publishAsync starts a Publish and returns the channel its result arrives on.
func publishAsync(b *Broker, ctx context.Context) <-chan error {
	c := make(chan error, 1)
	go func() { c <- b.Publish(ctx, "x", []byte("m")) }()
	return c
}

func waitRounds(t *testing.T, rounds *atomic.Int32, n int32) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); rounds.Load() < n; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("round %d never reached its PING", n)
		}
	}
}

func TestConcurrentPublishesShareFlushesAndAllReturnNil(t *testing.T) {
	b, rounds := startFlushBroker(t, nil)
	const n = 200
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() { errs <- b.Publish(context.Background(), "x", []byte("m")) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a Publish returned %v", err)
		}
	}
	if got := rounds.Load(); got >= n {
		t.Fatalf("%d publishes caused %d flushes, want fewer", n, got)
	}
}

func TestAMessageWrittenAfterARoundsPingIsConfirmedByALaterRoundNeverTheEarlierOne(t *testing.T) {
	gate := make(chan struct{})
	b, rounds := startFlushBroker(t, gate)
	a := publishAsync(b, context.Background())
	waitRounds(t, rounds, 1) // round 1 is closed to joiners and is held before its PING
	late := publishAsync(b, context.Background())
	time.Sleep(50 * time.Millisecond) // late has written its message and joined the open round
	gate <- struct{}{}                // round 1 sends its PING
	if err := <-a; err != nil {
		t.Fatalf("the first Publish returned %v", err)
	}
	waitRounds(t, rounds, 2)
	select {
	case err := <-late:
		t.Fatalf("the second Publish returned %v on the earlier round's PONG, before its own round sent a PING", err)
	case <-time.After(100 * time.Millisecond):
	}
	gate <- struct{}{}
	if err := <-late; err != nil {
		t.Fatalf("the second Publish returned %v", err)
	}
	if got := rounds.Load(); got != 2 {
		t.Fatalf("rounds = %d, want 2", got)
	}
}

func TestAWaiterThatGivesUpReturnsItsOwnErrorAndTheOthersOfItsRoundAreConfirmed(t *testing.T) {
	gate := make(chan struct{})
	b, rounds := startFlushBroker(t, gate)
	ctx, cancel := context.WithCancel(context.Background())
	first := publishAsync(b, context.Background())
	waitRounds(t, rounds, 1)
	quitter := publishAsync(b, ctx)
	stayer := publishAsync(b, context.Background())
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-quitter:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled Publish returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the cancelled Publish kept waiting for its round")
	}
	gate <- struct{}{}
	gate <- struct{}{}
	for _, c := range []<-chan error{first, stayer} {
		if err := <-c; err != nil {
			t.Fatalf("a Publish that did not cancel returned %v", err)
		}
	}
}

func TestACloseWakesEveryWaiterWithErrClosedAndLeavesNoGoroutine(t *testing.T) {
	gate := make(chan struct{})
	before := runtime.NumGoroutine()
	b, rounds := startFlushBroker(t, gate)
	a := publishAsync(b, context.Background())
	waitRounds(t, rounds, 1)
	c := publishAsync(b, context.Background())
	time.Sleep(50 * time.Millisecond)
	closed := make(chan struct{})
	go func() { b.Close(); close(closed) }()
	for _, ch := range []<-chan error{a, c} {
		select {
		case err := <-ch:
			if !errors.Is(err, ErrClosed) {
				t.Fatalf("a waiter returned %v after Close, want ErrClosed", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("a waiter was not woken by Close")
		}
	}
	select {
	case <-closed:
		t.Fatal("Close returned while the goroutine that runs the rounds was still in one")
	case <-time.After(200 * time.Millisecond):
	}
	close(gate) // frees the held round, which then sees the Broker closed
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return once the round was done")
	}
	for end := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > before; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d goroutines after Close, %d before", runtime.NumGoroutine(), before)
		}
	}
}

func TestARoundThatTheServerDoesNotConfirmFailsItsWaiterWithErrBrokerDown(t *testing.T) {
	b, _ := startFlushBroker(t, nil)
	b.opt.PublishTimeout = time.Nanosecond // set after Run is live, before any Publish
	err := b.Publish(context.Background(), "x", []byte("m"))
	if !errors.Is(err, realtime.ErrBrokerDown) {
		t.Fatalf("a Publish with no time to get its PONG returned %v, want ErrBrokerDown", err)
	}
}

func TestAConnectionThatIsGoneWhenItsHandlerRunsIsNotCountedAsOneThatHeld(t *testing.T) {
	b := New(Options{URL: bites.NewSecret("nats://127.0.0.1:1"), Log: slog.New(slog.DiscardHandler)})
	defer b.Close()
	// The client reports a connection on a goroutine of its own, so the report can run after the
	// connection is gone: here one that never was.
	nc, err := nats.Connect("nats://127.0.0.1:1", nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1))
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	b.connected(nc)
	b.paceMu.Lock()
	defer b.paceMu.Unlock()
	if !b.since.IsZero() {
		t.Fatal("a connection that was not connected when its handler ran starts the pause over once MaxBackoff has passed")
	}
}
