package engine

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/reqctx"
)

// fileBytes is a body larger than the first read, whose every byte differs from its neighbours,
// so a byte lost from the middle cannot go unnoticed.
func fileBytes(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i/251)
	}
	return b
}

// chunk encodes b as one chunk and the last chunk.
func chunk(b []byte) []byte {
	out := []byte(strconv.FormatInt(int64(len(b)), 16) + "\r\n")
	out = append(out, b...)
	return append(out, "\r\n0\r\n\r\n"...)
}

// readReply reads one answer of a plain-TCP client: its status and body (Content-Length only).
func readReply(t *testing.T, br *bufio.Reader) (int, string) {
	t.Helper()
	status, n := 0, 0
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading the answer: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if status == 0 {
			status, _ = strconv.Atoi(strings.Fields(line)[1])
		} else if k, v, ok := strings.Cut(line, ": "); ok && strings.EqualFold(k, "Content-Length") {
			n, _ = strconv.Atoi(v)
		}
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(br, b); err != nil {
		t.Fatalf("reading the answer's body: %v", err)
	}
	return status, string(b)
}

// sum answers with the length of what was read and whether it is want.
func sum(ex *Exchange, got, want []byte, err error) {
	r := ex.Respond(200)
	*r.Body() = fmt.Appendf(*r.Body(), "%d %v %v", len(got), bytes.Equal(got, want), err)
}

// readRaw reads a BodyReader's body to its end.
func readRaw(m *Multipart) ([]byte, error) {
	var out []byte
	buf := make([]byte, 1000)
	for {
		n, err := m.ReadRaw(buf)
		out = append(out, buf[:n]...)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

// readParts reads every part of an upload and returns the bytes of the first.
func readParts(m *Multipart) ([]byte, error) {
	var first []byte
	buf := make([]byte, 1000)
	for i := 0; ; i++ {
		p, err := m.Next()
		if err == io.EOF {
			return first, nil
		}
		if err != nil {
			return first, err
		}
		for {
			n, err := m.ReadPart(p.Gen, buf)
			if i == 0 {
				first = append(first, buf[:n]...)
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return first, err
			}
		}
	}
}

const boundary = "XyZ"

func multipartBody(file []byte) []byte {
	var b bytes.Buffer
	b.WriteString("--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.mp4\"\r\nContent-Type: video/mp4\r\n\r\n")
	b.Write(file)
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return b.Bytes()
}

// The case Athena found (docs/bites-feedback.md there): a Provider looks at the context, which
// arms the watch, and then the body is read. With the reader-goroutine fallback, the goroutine
// used to take the body's next byte, so the file lost a byte and the read waited for it.
func TestWithTheReaderFallbackABodyReadAfterTheContextWasLookedAtLosesNoByte(t *testing.T) {
	file := fileBytes(48393)
	upload := func(read func(*Multipart) ([]byte, error), want []byte, raw bool) handlerFunc {
		return func(ex *Exchange) {
			ex.Context().Done() // what a Provider that queries a database does
			time.Sleep(30 * time.Millisecond)
			o := UploadOptions{Max: 1 << 20, Timeout: 5 * time.Second, MaxParts: 4, Boundary: []byte(boundary)}
			var m *Multipart
			var err error
			if raw {
				m, err = ex.OpenBody(o)
			} else {
				m, err = ex.OpenMultipart(o)
			}
			if err != nil {
				ex.Respond(500)
				return
			}
			got, err := read(m)
			sum(ex, got, want, err)
		}
	}
	buffered := func(want []byte) handlerFunc {
		return func(ex *Exchange) {
			ex.Context().Done()
			time.Sleep(30 * time.Millisecond)
			got, err := ex.ReadBody(1<<20, 5*time.Second)
			sum(ex, got, want, err)
		}
	}
	mp := multipartBody(file)
	for _, tc := range []struct {
		name    string
		h       handlerFunc
		ctype   string
		body    []byte
		wantLen int
	}{
		{"a BodyReader", upload(readRaw, file, true), "application/octet-stream", file, len(file)},
		{"an Upload", upload(readParts, file, false), "multipart/form-data; boundary=" + boundary, mp, len(file)},
		{"a buffered body", buffered(file), "application/octet-stream", file, len(file)},
	} {
		for _, chunked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, chunked %v", tc.name, chunked), func(t *testing.T) {
				_, c := tcpPair(t, true, func(ex *Exchange) {
					if ex.Head().Method[0] == 'G' {
						okHandler("after")(ex)
						return
					}
					tc.h(ex)
				})
				head := "POST /u HTTP/1.1\r\nHost: x\r\nContent-Type: " + tc.ctype + "\r\n"
				body := tc.body
				if chunked {
					head += "Transfer-Encoding: chunked\r\n\r\n"
					body = chunk(body)
				} else {
					head += "Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n"
				}
				c.Write([]byte(head))
				time.Sleep(60 * time.Millisecond) // the handler has looked at its context, and its watch is waiting
				c.Write(body)
				c.Write([]byte(get))
				c.SetReadDeadline(time.Now().Add(5 * time.Second))
				br := bufio.NewReader(c)
				status, got := readReply(t, br)
				if want := fmt.Sprintf("%d true <nil>", tc.wantLen); status != 200 || got != want {
					t.Fatalf("got %d %q, want 200 %q", status, got, want)
				}
				if status, _ := readReply(t, br); status != 200 {
					t.Fatalf("the request after the body: status %d", status)
				}
			})
		}
	}
}

func TestWithTheReaderFallbackAContextLookedAtFromAnotherGoroutineDuringAnUploadLosesNoByte(t *testing.T) {
	file := fileBytes(200000)
	_, c := tcpPair(t, true, func(ex *Exchange) {
		m, err := ex.OpenBody(UploadOptions{Max: 1 << 20, Timeout: 5 * time.Second})
		if err != nil {
			ex.Respond(500)
			return
		}
		buf := make([]byte, 1000)
		n, err := m.ReadRaw(buf)
		got := append([]byte(nil), buf[:n]...)
		looked := make(chan struct{})
		go func() { ex.Context().Done(); close(looked) }()
		<-looked
		rest, err2 := readRaw(m)
		if err == nil {
			err = err2
		}
		sum(ex, append(got, rest...), file, err)
	})
	c.Write([]byte("POST /u HTTP/1.1\r\nHost: x\r\nContent-Length: " + strconv.Itoa(len(file)) + "\r\n\r\n"))
	c.Write(file[:5000])
	time.Sleep(60 * time.Millisecond)
	c.Write(file[5000:])
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if status, got := readReply(t, bufio.NewReader(c)); status != 200 || got != fmt.Sprintf("%d true <nil>", len(file)) {
		t.Fatalf("got %d %q", status, got)
	}
}

func TestWithTheReaderFallbackAClientThatLeavesMidUploadCancelsTheContextItLookedAt(t *testing.T) {
	cause := make(chan error, 1)
	_, c := tcpPair(t, true, func(ex *Exchange) {
		ctx := ex.Context()
		ctx.Done()
		m, err := ex.OpenBody(UploadOptions{Max: 1 << 20, Timeout: 5 * time.Second})
		if err != nil {
			ex.Respond(500)
			return
		}
		_, err = readRaw(m)
		var he *h1.Error
		if !errors.As(err, &he) {
			cause <- fmt.Errorf("the read ended with %v, want a refusal", err)
			return
		}
		select {
		case <-ctx.Done():
			cause <- ctx.Cause()
		case <-time.After(5 * time.Second):
			cause <- errors.New("not cancelled")
		}
		ex.Respond(204)
	})
	c.Write([]byte("POST /u HTTP/1.1\r\nHost: x\r\nContent-Length: 100000\r\n\r\n"))
	c.Write(fileBytes(10000))
	time.Sleep(30 * time.Millisecond)
	c.Close()
	if err := <-cause; err != reqctx.ErrClientGone {
		t.Fatalf("cause = %v", err)
	}
}

func TestWithTheReaderFallbackAContextLookedAtDuringAnUploadIsWatchedOnceTheBodyIsOver(t *testing.T) {
	cause := make(chan error, 1)
	read := make(chan struct{})
	_, c := tcpPair(t, true, func(ex *Exchange) {
		ctx := ex.Context()
		ctx.Done()
		m, err := ex.OpenBody(UploadOptions{Max: 1 << 20, Timeout: 5 * time.Second})
		if err == nil {
			_, err = readRaw(m)
		}
		if err != nil {
			cause <- err
			return
		}
		close(read)
		select {
		case <-ctx.Done():
			cause <- ctx.Cause()
		case <-time.After(5 * time.Second):
			cause <- errors.New("not cancelled")
		}
		ex.Respond(204)
	})
	file := fileBytes(30000)
	c.Write([]byte("POST /u HTTP/1.1\r\nHost: x\r\nContent-Length: " + strconv.Itoa(len(file)) + "\r\n\r\n"))
	time.Sleep(30 * time.Millisecond)
	c.Write(file)
	select {
	case <-read:
	case err := <-cause:
		t.Fatal(err)
	}
	c.Close()
	if err := <-cause; err != reqctx.ErrClientGone {
		t.Fatalf("cause = %v", err)
	}
}

func TestWithTheReaderFallbackAStreamAfterAnUploadOutlivesTheBodysDeadlineWithItsContextLive(t *testing.T) {
	file := fileBytes(20000)
	_, c := tcpPair(t, true, func(ex *Exchange) {
		ctx := ex.Context()
		m, err := ex.OpenMultipart(UploadOptions{Max: 1 << 20, Timeout: 100 * time.Millisecond, MaxParts: 4, Boundary: []byte(boundary)})
		if err == nil {
			_, err = readParts(m)
		}
		if err != nil {
			ex.Respond(500)
			return
		}
		ctx.Done() // the watch starts now, the body being over
		r := ex.Respond(200)
		r.Header("Content-Type", "text/plain")
		ex.Stream(false, fnRunner{run: func(w *StreamWriter) error {
			time.Sleep(300 * time.Millisecond) // past the body's deadline
			_, err := fmt.Fprintf(w, "cause %v", ctx.Cause())
			return err
		}})
	})
	body := multipartBody(file)
	c.Write([]byte("POST /u HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=" + boundary + "\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n"))
	c.Write(body)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var all strings.Builder
	buf := make([]byte, 4096)
	for !strings.HasSuffix(all.String(), "0\r\n\r\n") {
		n, err := c.Read(buf)
		if err != nil {
			t.Fatalf("%v; got %q", err, all.String())
		}
		all.Write(buf[:n])
	}
	if !strings.Contains(all.String(), "cause <nil>") {
		t.Fatalf("got %q", all.String())
	}
}

// leftReader is a handler that leaves a goroutine about to make its first read of the body: the
// goroutine holds the upload's lock, past the check that the upload is open, when the handler
// returns. read is what it then does, once the connection has marked the upload closed.
func leftReader(t *testing.T, raw bool, read func(m *Multipart)) handlerFunc {
	return func(ex *Exchange) {
		if string(ex.Head().Path) != "/up" {
			okHandler(string(ex.Head().Path))(ex)
			return
		}
		open := ex.OpenMultipart
		if raw {
			open = ex.OpenBody
		}
		m, err := open(UploadOptions{Max: 1 << 20, Timeout: 30 * time.Second, Boundary: []byte(boundary)})
		if err != nil {
			t.Error(err)
			return
		}
		held := make(chan struct{})
		go func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			close(held)
			for !m.closed.Load() {
				time.Sleep(50 * time.Microsecond)
			}
			read(m)
		}()
		<-held
		ex.Respond(500)
	}
}

func TestAGoroutineInItsFirstReadAsTheHandlerReturnsNeverMovesWhereTheNextRequestStarts(t *testing.T) {
	const cl = 200
	// What follows the body is one GET /public whose header value, harmless text to a proxy, is a
	// request line at the place a body counted twice would end.
	head := "GET /public HTTP/1.1\r\nX: "
	next := head + strings.Repeat("p", cl-len(head)) + "GET /private HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n"
	for _, tc := range []struct {
		name string
		raw  bool
		read func(m *Multipart, b []byte)
	}{
		{"a BodyReader", true, func(m *Multipart, b []byte) { m.src.Fill(b) }},
		{"an Upload", false, func(m *Multipart, _ []byte) { m.p.Next() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, c := tcpPair(t, false, leftReader(t, tc.raw, func(m *Multipart) {
				// The goroutine's own look at closed, in start, came just before the store: the one
				// order in which the read goes on and takes the body's bytes.
				m.closed.Store(false)
				tc.read(m, make([]byte, cl))
				m.closed.Store(true)
			}))
			fmt.Fprintf(c, "POST /up HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n%s%s", cl, strings.Repeat("b", cl), next)
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			out, _ := io.ReadAll(c)
			if s := string(out); strings.Contains(s, "/private") || !strings.HasPrefix(s, "HTTP/1.1 500") {
				t.Fatalf("a request line inside a header value was served, or the first answer was not sent:\n%s", s)
			}
		})
	}
}

// startClock holds the first read of a body where start reads the clock, after the handler's
// return was noticed and before the body's deadline is set.
type startClock struct {
	clock.Clock
	hold atomic.Pointer[func()]
}

func (c *startClock) Now() time.Time {
	if f := c.hold.Swap(nil); f != nil {
		(*f)()
	}
	return c.Clock.Now()
}

// kickedListener says when a connection's read deadline is moved into the past, which is how a
// read in progress is cut short.
type kickedListener struct {
	net.Listener
	kicked chan struct{}
}

type kickedConn struct {
	net.Conn
	kicked chan struct{}
}

func (l kickedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return kickedConn{c, l.kicked}, nil
}

func (c kickedConn) SetReadDeadline(t time.Time) error {
	err := c.Conn.SetReadDeadline(t)
	if t.Equal(time.Unix(1, 0)) {
		select {
		case c.kicked <- struct{}{}:
		default:
		}
	}
	return err
}

func TestAFirstReadThatArmsItsDeadlineAfterTheHandlerReturnedDoesNotHoldTheAnswer(t *testing.T) {
	for _, raw := range []bool{true, false} {
		t.Run(fmt.Sprintf("raw %v", raw), func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Skip("no loopback:", err)
			}
			kicked := make(chan struct{}, 1)
			clk := &startClock{Clock: clock.Real()}
			readErr := make(chan error, 1)
			srv := New(handlerFunc(func(ex *Exchange) {
				open := ex.OpenMultipart
				if raw {
					open = ex.OpenBody
				}
				m, err := open(UploadOptions{Max: 1 << 20, Timeout: 30 * time.Second, Boundary: []byte(boundary)})
				if err != nil {
					t.Error(err)
					return
				}
				inStart := make(chan struct{})
				hold := func() { close(inStart); <-kicked }
				clk.hold.Store(&hold)
				go func() {
					var err error
					if raw {
						_, err = m.ReadRaw(make([]byte, 100))
					} else {
						_, err = m.Next()
					}
					readErr <- err
				}()
				<-inStart
				ex.Respond(500)
			}), Options{Logger: quietLogger(), Clock: clk})
			go srv.Serve(kickedListener{ln, kicked})
			t.Cleanup(func() { srv.Close() })
			c, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			io.WriteString(c, "POST /up HTTP/1.1\r\nHost: a\r\nContent-Length: 1000\r\n\r\n") // and no body
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			line, err := bufio.NewReader(c).ReadString('\n')
			if err != nil || !strings.HasPrefix(line, "HTTP/1.1 500") {
				t.Fatalf("the answer was held for a goroutine the handler left behind: %q %v", line, err)
			}
			if err := <-readErr; !errors.Is(err, ErrUploadClosed) {
				t.Fatalf("the read ended with %v, want ErrUploadClosed", err)
			}
		})
	}
}
