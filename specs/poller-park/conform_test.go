//go:build linux

// Package pollerpark checks Linux idle-connection parking, waking, and poller shutdown against
// PollerPark.tla (ADR 0005, ADR 0096).
package pollerpark

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
	cfg := f.ConfigNamed(t, "PollerPark.cfg")
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "12", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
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

func readResp(t *testing.T, br *bufio.Reader) {
	t.Helper()
	line, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 200") {
		t.Fatalf("response line = %q, err = %v", line, err)
	}
	var cl int
	for {
		h, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if h == "\r\n" {
			break
		}
		if strings.HasPrefix(strings.ToLower(h), "content-length:") {
			fmt.Sscanf(strings.TrimSpace(h[len("content-length:"):]), "%d", &cl)
		}
	}
	if cl > 0 {
		if _, err := io.ReadFull(br, make([]byte, cl)); err != nil {
			t.Fatal(err)
		}
	}
}

// TestParkedConnectionServesRequestsAcrossParkCycles serves a real bites.App over loopback TCP,
// lets a keep-alive connection park twice between requests and then shuts down cleanly, checking
// the observed lifecycle against PollerPark.cfg and guarding ParkUsesCAS.
func TestParkedConnectionServesRequestsAcrossParkCycles(t *testing.T) {
	app := bites.New(bites.Options{
		Logger:        slog.New(slog.DiscardHandler),
		ShutdownGrace: time.Second,
	})
	app.Public().Get("/ping", func(context.Context, empty) (okOut, error) {
		return okOut{OK: true}, nil
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Serve(ctx, ln) }()
	closed := false
	defer func() {
		if !closed {
			cancel()
			<-served
		}
	}()

	var rec spectest.Recorder
	rec.Observe("", map[string]any{"pk": "owned", "owners": 1, "gen": 0, "pollerClosed": false, "epfdClosed": false})

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	br := bufio.NewReader(conn)

	send := func() {
		conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
		if _, err := fmt.Fprint(conn, "GET /ping HTTP/1.1\r\nHost: test\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		readResp(t, br)
	}

	// Request 1 completes, then wait past moveAfter (100ms) so the connection parks (gen = 1).
	send()
	time.Sleep(150 * time.Millisecond)
	rec.Observe("", map[string]any{"pk": "parked", "owners": 0, "gen": 1, "pollerClosed": false})

	// Request 2 wakes the parked connection, completes, then wait so it parks again (gen = 2).
	send()
	rec.Observe("", map[string]any{"pk": "owned", "owners": 1, "gen": 1, "pollerClosed": false})
	time.Sleep(150 * time.Millisecond)
	rec.Observe("", map[string]any{"pk": "parked", "owners": 0, "gen": 2, "pollerClosed": false})

	// Request 3 wakes the gen-2 parked connection.
	send()
	rec.Observe("", map[string]any{"pk": "owned", "owners": 1, "gen": 2, "pollerClosed": false})

	conn.Close()
	closed = true
	cancel()
	if err := <-served; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	rec.Observe("", map[string]any{"pollerClosed": true, "epfdClosed": true, "epollOnClosed": false, "staleWake": false})

	conform(t, folder(t), &rec)
}
