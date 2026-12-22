package stdhttp

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nevindra/bites/internal/memconn"
)

// fakeApp serves h's bridge to an app that answers every connection with answer and then echoes
// what it is sent, so a test can see what reaches the app behind an answer it could not be made to
// give otherwise. got receives everything sent after the head, when the connection ends.
func fakeApp(t *testing.T, answer string) (addr string, got chan string) {
	t.Helper()
	ln := memconn.Listen(nil)
	got = make(chan string, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				if _, err := http.ReadRequest(br); err != nil {
					got <- "no request: " + err.Error()
					return
				}
				io.WriteString(c, answer)
				b, _ := io.ReadAll(io.TeeReader(br, c))
				got <- string(b)
			}()
		}
	}()
	srv := httptest.NewServer(&bridge{ln: ln})
	t.Cleanup(func() { srv.Close(); ln.Close() })
	return srv.Listener.Addr().String(), got
}

func exchange(t *testing.T, addr, sent string) (*http.Response, *bufio.Reader, net.Conn) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, sent)
	br := bufio.NewReader(c)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res, br, c
}

func TestA101ThatIsNotAWebSocketsIsA500AndNothingBehindTheRequestReachesTheApp(t *testing.T) {
	const ws101 = "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"
	const h2c101 = "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: h2c\r\n\r\n"
	const bare101 = "HTTP/1.1 101 Switching Protocols\r\n\r\n"
	const handshake = "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"
	for _, tc := range []struct{ name, answer, request, reaches string }{
		{"no upgrade was asked for", ws101, "GET / HTTP/1.1\r\nHost: x\r\n\r\n", ""},
		{"another protocol was asked for", h2c101, "GET / HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: h2c\r\n\r\n", ""},
		{"another protocol was answered", h2c101, handshake + "\r\n", ""},
		{"no protocol was answered", bare101, handshake + "\r\n", ""},
		{"the handshake had a body", ws101, handshake + "Content-Length: 4\r\n\r\nbody", "body"},
		{"the handshake had a chunked body", ws101, handshake + "Transfer-Encoding: chunked\r\n\r\n4\r\nbody\r\n0\r\n\r\n", "body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, got := fakeApp(t, tc.answer)
			res, _, c := exchange(t, addr, tc.request+"BEHIND")
			if res.StatusCode != 500 || res.Header.Get("Content-Type") != "application/problem+json" {
				t.Fatalf("%d %v", res.StatusCode, res.Header)
			}
			c.Close()
			reached := <-got
			if tc.reaches == "" && reached != "" || len(reached) > len("4\r\nbody\r\n0\r\n\r\n") {
				t.Fatalf("the app was sent %q", reached)
			}
		})
	}
}

func TestTheHandshakesAnswerIsRelayedWithItsSubprotocolAndBytesPassBothWays(t *testing.T) {
	addr, got := fakeApp(t, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: abc=\r\nSec-WebSocket-Protocol: chat.v2\r\n\r\nfirst")
	res, br, c := exchange(t, addr, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Protocol: chat.v1, chat.v2\r\n\r\nearly")
	if res.StatusCode != 101 || res.Header.Get("Sec-WebSocket-Protocol") != "chat.v2" || res.Header.Get("Sec-WebSocket-Accept") != "abc=" || res.Header.Get("Content-Length") != "" {
		t.Fatalf("%d %v", res.StatusCode, res.Header)
	}
	io.WriteString(c, "later")
	c.(*net.TCPConn).CloseWrite()
	b, err := io.ReadAll(br)
	if err != nil || string(b) != "firstearlylater" {
		t.Fatalf("what the app sent: %q %v", b, err)
	}
	if s := <-got; s != "earlylater" {
		t.Fatalf("what the app was sent: %q", s)
	}
}
