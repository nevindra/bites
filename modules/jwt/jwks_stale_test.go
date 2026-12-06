package jwt_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/jwt"
)

// waitHits waits for the endpoint to have been asked n times, a background refresh being async.
func waitHits(t *testing.T, hits *atomic.Int32, n int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for hits.Load() < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d fetches, want %d", hits.Load(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestAStaleSetWithTheKidAnswersAtOnceAndRefreshesOnceInTheBackground(t *testing.T) {
	a := rsKey(t)
	var hits atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) > 1 {
			<-release // every fetch after the first is slow
		}
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{rsJWK("a", &a.PublicKey, nil)}})
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	c := clockAt(base)
	src := jwt.JWKS(srv.URL, jwt.JWKSOptions{Clock: c})
	if _, err := src.Key(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(2 * time.Hour)

	done := make(chan error, 50)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := src.Key(context.Background(), "a")
			done <- err
		}()
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("lookups of a stale key waited for the slow endpoint")
	}
	close(done)
	for err := range done {
		if err != nil {
			t.Fatalf("lookup: %v", err)
		}
	}
	close(release)
	// The refresh finishes; the set is fresh again, so no more fetches follow.
	waitHits(t, &hits, 2)
	time.Sleep(50 * time.Millisecond)
	if _, err := src.Key(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("%d fetches for 50 concurrent lookups and one more, want 2 (single flight)", n)
	}
}

func TestAFailedBackgroundRefreshIsLoggedAndTheOldSetStaysInUse(t *testing.T) {
	a := rsKey(t)
	srv := newKeyServer(t, rsJWK("a", &a.PublicKey, nil))
	var mu sync.Mutex
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil)))
	defer slog.SetDefault(old)
	c := clockAt(base)
	src := jwt.JWKS(srv.URL, jwt.JWKSOptions{Clock: c})
	if _, err := src.Key(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	srv.set(500, "")
	c.t = c.t.Add(2 * time.Hour)
	if _, err := src.Key(context.Background(), "a"); err != nil {
		t.Fatalf("stale set, refresh fails: %v", err)
	}
	waitHits(t, &srv.hits, 2)
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		out := buf.String()
		mu.Unlock()
		if strings.Contains(out, "refreshing the key set failed") && strings.Contains(out, "500") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no warning about the failed refresh, log: %q", out)
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := src.Key(context.Background(), "a"); err != nil {
		t.Fatalf("the old set stays in use: %v", err)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}
