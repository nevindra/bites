package job_test

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"
)

// The helpers the external tests of this package share, as the root package's tests have them.

// svcLogBuf is a log destination that is safe to read while the app logs.
type svcLogBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *svcLogBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *svcLogBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func svcNoop(context.Context) error { return nil }

func svcWithin(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish in 5 seconds", what)
	}
}

func svcEventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 5000; i++ {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%s did not happen in 5 seconds", what)
}

func shutdownCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}
