// Package uploadclose checks the end of a request whose handler left a goroutine reading the body
// against UploadClose.tla (ADR 0044, ADR 0096): it serves the real app on a loopback listener with
// a BodyReader route, holds the goroutine's first read or the client's bytes, and checks that what
// the socket, the reader and the client saw is a behaviour of the spec.
package uploadclose

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/specs/spectest"
)

// socket is a listener whose connections say when their read deadline is moved to the past.
type socket struct {
	net.Listener
	past chan struct{}
}

type conn struct {
	net.Conn
	s socket
}

func (s socket) Accept() (net.Conn, error) {
	c, err := s.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return conn{c, s}, nil
}

func (c conn) SetReadDeadline(t time.Time) error {
	err := c.Conn.SetReadDeadline(t)
	if t.Equal(time.Unix(1, 0)) {
		select {
		case c.s.past <- struct{}{}:
		default:
		}
	}
	return err
}

// clock holds the caller of Now once, when told to: the first read of a body reads it between
// marking the body begun and setting its deadline.
type clock struct{ hold atomic.Pointer[func()] }

func (c *clock) Now() time.Time {
	if f := c.hold.Swap(nil); f != nil {
		(*f)()
	}
	return time.Now()
}

func (c *clock) AfterFunc(d time.Duration, f func()) bites.Timer { return time.AfterFunc(d, f) }

type in struct{ Body bites.BodyReader }

// run is one app and one client connection.
type run struct {
	t    *testing.T
	clk  *clock
	sock socket
	c    net.Conn
	br   *bufio.Reader
}

func start(t *testing.T, handler func(ctx context.Context, body bites.BodyReader)) *run {
	r := &run{t: t, clk: &clock{}}
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler), Clock: r.clk})
	app.Public().Post("/up", func(ctx context.Context, i in) (bites.NoContent, error) {
		handler(ctx, i.Body)
		return bites.NoContent{}, nil
	}, bites.MaxBody(1<<20))
	app.Public().Get("/next", func(context.Context, struct{}) (bites.Text, error) { return bites.Text{Body: "next"}, nil })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.sock = socket{ln, make(chan struct{}, 1)}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { app.Serve(ctx, r.sock); close(served) }()
	if r.c, err = net.Dial("tcp", ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.c.Close(); stop(); <-served })
	r.c.SetDeadline(time.Now().Add(10 * time.Second))
	r.br = bufio.NewReader(r.c)
	return r
}

func (r *run) send(s string) {
	r.t.Helper()
	if _, err := io.WriteString(r.c, s); err != nil {
		r.t.Fatal(err)
	}
}

const head = "POST /up HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\n"

// answered reads the answer and says whether the connection carries on, which it must then do
// with the request the client sent next and no other.
func (r *run) answered() bool {
	r.t.Helper()
	res, err := http.ReadResponse(r.br, nil)
	if err != nil {
		r.t.Fatalf("the answer never came: %v", err)
	}
	if res.StatusCode != 204 {
		r.t.Fatalf("status %d", res.StatusCode)
	}
	if res.Close {
		return false
	}
	r.send("GET /next HTTP/1.1\r\nHost: x\r\n\r\n")
	if res, err = http.ReadResponse(r.br, nil); err != nil || res.StatusCode != 200 {
		r.t.Fatalf("the request after the body: %v %v", res, err)
	}
	b, _ := io.ReadAll(res.Body)
	if string(b) != "next" {
		r.t.Fatalf("the request after the body was answered %q", b)
	}
	return true
}

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// conform checks the recorded run against the configuration with its plants TRUE, with the steps
// between two observations that no state shows.
func conform(t *testing.T, f spectest.Folder, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	cfg := f.ConfigNamed(t, "UploadClose.cfg")
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "14", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, out, rec)
	}
}

// The run of StartRechecks: the handler returns while the goroutine's first read is about to set
// the body's deadline, and no byte of the body comes.
func TestAFirstReadThatSetsItsDeadlineAfterTheReturnGivesUpAndTheConnectionCloses(t *testing.T) {
	var rec spectest.Recorder
	var r *run
	read := make(chan error, 1)
	r = start(t, func(_ context.Context, body bites.BodyReader) {
		inStart := make(chan struct{})
		hold := func() { close(inStart); <-r.sock.past }
		r.clk.hold.Store(&hold)
		go func() { _, err := body.Read(make([]byte, 1)); read <- err }()
		<-inStart
	})
	rec.Observe("", map[string]any{"arrived": 0, "cpc": "running", "started": false, "left": 2})
	r.send(head)
	keep := r.answered()
	if err := <-read; !errors.Is(err, bites.ErrUploadClosed) {
		t.Fatalf("the read ended with %v, want ErrUploadClosed", err)
	}
	rec.Observe("", map[string]any{"cpc": "answered", "started": true, "failed": true, "gpc": "done", "left": 2, "keep": keep})
	conform(t, folder(t), &rec)
}

// The run of KicksReader: the goroutine is waiting for the client's bytes when the handler returns.
func TestAReadWaitingForTheClientIsCutShortWhenTheHandlerReturns(t *testing.T) {
	var rec spectest.Recorder
	reading, read := make(chan struct{}), make(chan error, 1)
	r := start(t, func(_ context.Context, body bites.BodyReader) {
		if n, err := body.Read(make([]byte, 1)); n != 1 || err != nil {
			t.Errorf("the first byte: %d %v", n, err)
		}
		go func() { close(reading); _, err := body.Read(make([]byte, 1)); read <- err }()
		<-reading
		time.Sleep(20 * time.Millisecond) // inside the socket's read, or just before its lock: both are runs of the spec
	})
	rec.Observe("", map[string]any{"arrived": 1, "cpc": "running", "left": 2})
	r.send(head + "a")
	keep := r.answered()
	if err := <-read; !errors.Is(err, bites.ErrUploadClosed) {
		t.Fatalf("the read ended with %v, want ErrUploadClosed", err)
	}
	rec.Observe("", map[string]any{"cpc": "answered", "started": true, "gpc": "done", "left": 1, "keep": keep})
	conform(t, folder(t), &rec)
}

// The run of DecidesUnderLock, played in seeded orders: the goroutine makes its reads while the
// handler returns. What it took and whether the connection carried on must agree.
func TestTheCodeFollowsTheModelWhereverTheReturnFallsAmongTheReads(t *testing.T) {
	f := folder(t)
	seen := map[string]bool{}
	for seed := range uint64(300) {
		rng := rand.New(rand.NewPCG(seed, 1))
		arrived, readerSpins, handlerSpins := rng.IntN(3), rng.IntN(3000), rng.IntN(3000)
		type end struct {
			n   int
			err error
		}
		read := make(chan end, 1)
		r := start(t, func(_ context.Context, body bites.BodyReader) {
			up := make(chan struct{})
			go func() {
				close(up)
				spin(readerSpins)
				e := end{}
				for b := make([]byte, 1); e.err == nil; {
					var n int
					n, e.err = body.Read(b)
					e.n += n
				}
				read <- e
			}()
			<-up
			spin(handlerSpins)
		})
		var rec spectest.Recorder
		rec.Observe("", map[string]any{"arrived": arrived, "cpc": "running", "left": 2})
		r.send(head + "ab"[:arrived])
		var keep bool
		if arrived == 2 {
			keep = r.answered()
		} else { // the bytes a skip would wait for are not sent, so only the answer's head is read
			res, err := http.ReadResponse(r.br, nil)
			if err != nil {
				t.Fatalf("seed %d: the answer never came: %v", seed, err)
			}
			keep = !res.Close
		}
		e := <-read
		if e.err != io.EOF && !errors.Is(e.err, bites.ErrUploadClosed) {
			t.Fatalf("seed %d: the reads ended with %v", seed, e.err)
		}
		rec.Observe("", map[string]any{"cpc": "answered", "gpc": "done", "left": 2 - e.n, "keep": keep})
		if k := rec.String(); !seen[k] {
			seen[k] = true
			conform(t, f, &rec)
		}
		r.c.Close()
	}
	t.Logf("%d different runs in 300", len(seen))
	if !seen[record(2, 2, true)] && !seen[record(2, 0, true)] {
		t.Errorf("neither a body left unread nor one read whole was played: %v", seen)
	}
}

// record is the recording of a run by what arrived, what was left and whether the connection
// carried on.
func record(arrived, left int, keep bool) string {
	var rec spectest.Recorder
	rec.Observe("", map[string]any{"arrived": arrived, "cpc": "running", "left": 2})
	rec.Observe("", map[string]any{"cpc": "answered", "gpc": "done", "left": left, "keep": keep})
	return rec.String()
}

var sink atomic.Int64

func spin(n int) {
	for range n {
		sink.Add(1)
	}
}
