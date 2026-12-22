package engine

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func TestTheEightByteHeaderScanCleansWhatTheByteLoopCleans(t *testing.T) {
	byteLoop := func(s string) string {
		b := []byte(s)
		for i, ch := range b {
			if (ch < 0x20 && ch != '\t') || ch == 0x7f {
				b[i] = ' '
			}
		}
		return string(b)
	}
	alphabet := []byte("aZ09-;= /\t\r\n\x00\x0b\x0e\x7f\x80\xff")
	rng := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		b := make([]byte, rng.IntN(40))
		for i := range b {
			b[i] = alphabet[rng.IntN(len(alphabet))]
		}
		if rng.IntN(2) == 0 { // mostly clean values, as real headers are
			for i := range b {
				if b[i] < 0x0e {
					b[i] = 'x'
				}
			}
		}
		s := string(b)
		if got, want := string(appendClean(nil, s)), byteLoop(s); got != want {
			t.Fatalf("appendClean(%q) = %q, want %q", s, got, want)
		}
	}
}

func BenchmarkAppendClean(b *testing.B) {
	buf := make([]byte, 0, 256)
	for _, s := range []string{"Content-Type", "application/json; charset=utf-8", "max-age=31536000; includeSubDomains"} {
		b.Run(fmt.Sprint(len(s)), func(b *testing.B) {
			for b.Loop() {
				buf = appendClean(buf[:0], s)
			}
		})
	}
}

func TestAHeaderThatFramesTheAnswerOrHasNoTokenForANameIsLeftOutAndLogged(t *testing.T) {
	var log lockedBuf
	r := newRig(t, func(ex *Exchange) {
		w := ex.Respond(200)
		for _, n := range []string{"Content-Length", "transfer-ENCODING", "Connection", "DATE", "", "X A", "X:A", "X\r\nInjected", "X\u00e9"} {
			w.Header(n, "chunked")
		}
		w.Header("X-Ok", "yes")
		*w.Body() = append(*w.Body(), "ok"...)
	}, func(o *Options) { o.Logger = slogTo(&log) })
	c := r.dial()
	c.send("GET / HTTP/1.1\r\nHost: a\r\n\r\n")
	var head []string
	for {
		l, err := c.br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if l == "\r\n" {
			break
		}
		name, _, _ := strings.Cut(strings.TrimRight(l, "\r\n"), ":")
		head = append(head, name)
	}
	if got, want := strings.Join(head, ","), "HTTP/1.1 200 OK,X-Ok,Date,Content-Length"; got != want {
		t.Fatalf("head %q, want %q", got, want)
	}
	waitFor(t, func() bool { return strings.Contains(log.String(), "a response header was left out") }, "the log")
	if !strings.Contains(log.String(), "Content-Length") || !strings.Contains(log.String(), "level=ERROR") {
		t.Fatal(log.String())
	}
}

func TestAStatusThatIsNotThreeDigitsIsA500AndNotAStatusLine(t *testing.T) {
	for _, code := range []int{-1, 0, 99, 1000} {
		r := newRig(t, func(ex *Exchange) { ex.Respond(code) }, nil)
		c := r.dial()
		c.send("GET / HTTP/1.1\r\nHost: a\r\n\r\n")
		if rp := c.read(); rp.status != 500 {
			t.Fatalf("%d: %d", code, rp.status)
		}
	}
}

func TestADeadlineStillFiresOnTimeAfterTheWatchdogSleptThirteenDays(t *testing.T) {
	set := make(chan struct{})
	r := newRig(t, func(ex *Exchange) {
		ex.SetDue(1000)
		set <- struct{}{}
		<-ex.Context().Done()
		if late, _ := ex.EndDue(); late {
			ex.Respond(503)
		}
	}, nil)
	for i := range 2 {
		c := r.dial()
		c.send("GET / HTTP/1.1\r\nHost: a\r\n\r\n")
		<-set
		r.clk.Advance(2 * time.Second)
		if rp := c.read(); rp.status != 503 {
			t.Fatalf("request %d: %d", i, rp.status)
		}
		c.c.Close()
		r.clk.Advance(13 * 24 * time.Hour)
	}
}

func TestMultipleLateCookiesWithDifferentNamesAreAllSent(t *testing.T) {
	var sentA, sentB bool
	r := newRig(t, func(ex *Exchange) {
		ex.SetLateCookie("a", "a=1; Path=/", func(ok bool) { sentA = ok })
		ex.SetLateCookie("b", "b=2; Path=/", func(ok bool) { sentB = ok })
		ex.Respond(200)
	}, nil)
	c := r.dial()
	c.send("GET / HTTP/1.1\r\nHost: a\r\n\r\n")
	var cookies []string
	for {
		l, err := c.br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if l == "\r\n" {
			break
		}
		if strings.HasPrefix(l, "Set-Cookie:") {
			cookies = append(cookies, strings.TrimSpace(l))
		}
	}
	if !sentA || !sentB || len(cookies) != 2 {
		t.Fatalf("sentA=%v sentB=%v cookies=%v", sentA, sentB, cookies)
	}
}

func TestAcceptEncodingRespectsIdentityWeightAndIgnoresUnknownQPrefixParam(t *testing.T) {
	r := newRig(t, func(ex *Exchange) {
		resp := ex.Respond(200)
		resp.Header("Content-Type", "text/plain")
		*resp.Body() = append(*resp.Body(), strings.Repeat("hello world ", 200)...)
	}, func(o *Options) { o.Compress = CompressConfig{Encoders: []Encoder{Gzip()}, MinSize: 1024} })
	c := r.dial()
	c.send("GET / HTTP/1.1\r\nHost: a\r\nAccept-Encoding: gzip;q=0.1, identity;q=1.0\r\n\r\n")
	if rp := c.read(); rp.headers["content-encoding"] != "" {
		t.Fatalf("compressed despite higher identity q-value: %v", rp.headers)
	}
	c.send("GET / HTTP/1.1\r\nHost: a\r\nAccept-Encoding: gzip; quality=high; q=0.8\r\n\r\n")
	if rp := c.read(); rp.headers["content-encoding"] != "gzip" {
		t.Fatalf("unknown q-prefixed param blocked gzip: %v", rp.headers)
	}
}

func TestAFaultHeaderRecordedAgainReplacesTheEarlierLineExceptForVaryAndSetCookie(t *testing.T) {
	ex := &Exchange{c: &conn{sc: &scratch{}}}
	for _, h := range [][2]string{
		{"X-Frame-Options", "DENY"}, {"Vary", "Origin"}, {"Set-Cookie", "a=1"}, {"X-Frame", "1"},
		{"x-frame-options", "SAMEORIGIN"}, {"vary", "Accept"}, {"Set-Cookie", "b=2"},
	} {
		ex.AddFaultHeader(h[0], h[1])
	}
	got := string(ex.c.sc.resp.appendFault(nil))
	if want := "Vary: Origin\r\nSet-Cookie: a=1\r\nX-Frame: 1\r\nx-frame-options: SAMEORIGIN\r\nvary: Accept\r\nSet-Cookie: b=2\r\n"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}
