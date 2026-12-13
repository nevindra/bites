// Package wsupgradeshutdown checks a WebSocket handshake beside a Shutdown against
// WsUpgradeShutdown.tla (ADR 0096): it serves the real app on a loopback listener, holds either the
// write of the 101 or the handler while the app drains, and checks that what the client, the
// listener and Shutdown's log line saw is a behaviour of the spec.
package wsupgradeshutdown

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/ws"
	"github.com/nevindra/bites/specs/spectest"
)

type (
	in  struct{}
	out struct {
		Text string `json:"text"`
	}
	msg struct{ Text string }
)

// held is a listener whose connections wait, after the 101 reached the client, until release.
type held struct {
	net.Listener
	release chan struct{}
}

func (l held) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return heldConn{c, l.release}, nil
}

type heldConn struct {
	net.Conn
	release chan struct{}
}

func (c heldConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if bytes.HasPrefix(p, []byte("HTTP/1.1 101")) {
		<-c.release
	}
	return n, err
}

type logs struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// run is one app, its one client and the record of what was seen: s1 is the client's socket and s2
// never shakes hands.
type run struct {
	t                   *testing.T
	rec                 *spectest.Recorder
	sent, counted, told bool
	shutting, walked    bool
	log                 logs
	addr                string
	stop                context.CancelFunc
	served              chan error
	c                   net.Conn
	br                  *bufio.Reader
}

func start(t *testing.T, hold101 bool, release chan struct{}, handling func()) *run {
	r := &run{t: t, rec: &spectest.Recorder{}, served: make(chan error, 1)}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&r.log, nil))})
	app.Public().WebSocket("/ws", func(context.Context, in, *bites.Socket[out]) (bites.Inbox[msg], error) {
		handling()
		return bites.Inbox[msg]{}, nil
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.addr = ln.Addr().String()
	if hold101 {
		ln = held{ln, release}
	}
	var ctx context.Context
	ctx, r.stop = context.WithCancel(context.Background())
	go func() { r.served <- app.Serve(ctx, ln) }()
	t.Cleanup(r.stop)
	r.observe()
	if r.c, err = net.Dial("tcp", r.addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.c.Close() })
	r.c.SetDeadline(time.Now().Add(10 * time.Second))
	r.br = bufio.NewReader(r.c)
	fmt.Fprint(r.c, "GET /ws HTTP/1.1\r\nHost: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	return r
}

func (r *run) observe() {
	f := func(v bool) map[string]any { return map[string]any{"s1": v, "s2": false} }
	seen := map[string]any{"sent": f(r.sent), "shutting": r.shutting}
	if r.told { // until the client reads the Close, whether the server told it is not seen
		seen["told"] = f(true)
	}
	if r.counted { // only Shutdown's log line says the walk ran and what it counted
		seen["counted"], seen["walked"] = f(true), true
	}
	r.rec.Observe("", seen)
}

func (r *run) read101() {
	r.t.Helper()
	line, err := r.br.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 101") {
		r.t.Fatalf("the handshake: %q %v", line, err)
	}
	for line != "\r\n" {
		if line, err = r.br.ReadString('\n'); err != nil {
			r.t.Fatal(err)
		}
	}
	r.sent = true
	r.observe()
}

// goneAway reads the server's Close 1001, answers it and waits for Serve to return.
func (r *run) goneAway() {
	r.t.Helper()
	var h [2]byte
	if _, err := io.ReadFull(r.br, h[:]); err != nil {
		r.t.Fatal(err)
	}
	p := make([]byte, h[1]&0x7f)
	if _, err := io.ReadFull(r.br, p); err != nil {
		r.t.Fatal(err)
	}
	if ws.Opcode(h[0]&0x0f) != ws.OpClose || len(p) < 2 || binary.BigEndian.Uint16(p) != 1001 {
		r.t.Fatalf("got opcode %d %q, want a Close 1001", h[0]&0x0f, p)
	}
	r.told = true
	r.observe()
	r.c.Write(ws.AppendClientFrame(nil, true, ws.OpClose, p[:2], [4]byte{1, 2, 3, 4}))
	r.c.Close()
	select {
	case err := <-r.served:
		if err != nil {
			r.t.Fatalf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		r.t.Fatal("the app did not drain")
	}
}

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// The run of the first plant: the client reads the 101 while the server is still inside the write
// of it, and a Shutdown that walks then counts the socket.
func TestAShutdownBetweenThe101AndTheReturnOfItsWriteCountsTheSocket(t *testing.T) {
	release := make(chan struct{})
	r := start(t, true, release, func() {})
	r.read101()
	r.stop()
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(r.log.String(), "Close 1001 spread"); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			close(release)
			t.Fatalf("Shutdown counted no socket:\n%s", r.log.String())
		}
	}
	if !strings.Contains(r.log.String(), "sockets=1") {
		t.Errorf("Shutdown did not count the socket:\n%s", r.log.String())
	}
	r.shutting, r.counted = true, true
	r.observe()
	close(release)
	r.goneAway()
	conform(t, folder(t), r.rec)
}

// The run of the second plant: the handler is still running when the app starts to drain, so the
// socket opens after it and is told to go.
func TestAHandshakeInFlightWhenTheDrainStartsOpensAndIsToldToGo(t *testing.T) {
	var entered atomic.Bool
	release := make(chan struct{})
	r := start(t, false, nil, func() {
		entered.Store(true)
		<-release
	})
	for deadline := time.Now().Add(5 * time.Second); !entered.Load(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the handler was not called")
		}
	}
	r.stop()
	// The listener is closed after the closing flag is set.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		c, err := net.Dial("tcp", r.addr)
		if err != nil {
			break
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatal("the listener did not close")
		}
	}
	r.shutting = true
	r.observe()
	close(release)
	r.read101()
	r.goneAway()
	conform(t, folder(t), r.rec)
}

// conform checks the recorded run against the configuration with its plants TRUE, with the steps
// between two observations that no state shows.
func conform(t *testing.T, f spectest.Folder, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	cfg := f.ConfigNamed(t, "WsUpgradeShutdown.cfg")
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "8", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if outp, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, outp, rec)
	}
	t.Logf("the recorded run, %d observations, is a behaviour of %s under %s:\n%s", rec.Len(), f.Name, cfg.Base(), rec)
}
