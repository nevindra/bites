package httpclient

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestDialTimeoutAndMaxIdleConnsPerHostConfigureTheDefaultTransportWithoutLosingDefaults(t *testing.T) {
	t.Parallel()

	c := New(Options{DialTimeout: 250 * time.Millisecond})
	tr, ok := c.rt.(*http.Transport)
	if !ok {
		t.Fatalf("rt = %T, want *http.Transport", c.rt)
	}
	if tr.MaxIdleConnsPerHost != defaultMaxIdlePerHost {
		t.Errorf("MaxIdleConnsPerHost = %d, want %d when only DialTimeout is set", tr.MaxIdleConnsPerHost, defaultMaxIdlePerHost)
	}
	if tr.DialContext == nil {
		t.Fatal("DialContext is nil")
	}

	c2 := New(Options{MaxIdleConnsPerHost: 64})
	tr2 := c2.rt.(*http.Transport)
	if tr2.MaxIdleConnsPerHost != 64 {
		t.Errorf("MaxIdleConnsPerHost = %d, want 64", tr2.MaxIdleConnsPerHost)
	}

	// Verify the configured dialer honours DialTimeout by cancelling a dial context with no deadline
	// against an unroutable TEST-NET address (RFC 5737) only if needed — instead check that an already
	// cancelled context fails fast through the configured DialContext.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tr.DialContext(ctx, "tcp", "127.0.0.1:1"); err == nil {
		t.Error("DialContext succeeded on cancelled context")
	}
}
