package bitetest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/nevindra/bites"
)

// sink writes each log line into tb.Log until it is stopped. testing panics when Log is called
// after a test has finished, and a connection's goroutine can log after its handler returned, so
// stop (called by Client.Close, which runs as a cleanup, before the test finishes) makes the sink
// drop lines, under the lock a write holds.
type sink struct {
	tb   testing.TB
	mu   sync.Mutex
	done bool

	// mistakes are the framework-mistake lines the app logged, and
	// expected the ExpectMistake calls with whether a line matched each (ADR 0027).
	mistakes []string
	expected []*expectation

	// panics counts the lines logged with a panic, and lastPanic is the latest, which a failure on
	// a 500 names.
	panics    int
	lastPanic string
}

// panicked notes a line that carries a panic.
func (s *sink) panicked(r slog.Record) {
	if r.Level < slog.LevelError {
		return
	}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "panic" {
			return true
		}
		s.mu.Lock()
		s.panics++
		s.lastPanic = fmt.Sprintf("%s: panic=%v", r.Message, a.Value)
		s.mu.Unlock()
		return false
	})
}

func (s *sink) panicCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.panics
}

// panicSince is the latest panic logged after the count was n, or "".
func (s *sink) panicSince(n int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.panics == n {
		return ""
	}
	return s.lastPanic
}

// startUp reports whether r is one of the lines every app logs as it starts, which say nothing of
// why a test failed.
func startUp(r slog.Record) bool {
	return r.Message == "bites: settings" || r.Message == "bites: listening" || strings.HasPrefix(r.Message, "bites: Options.Hosts is nil")
}

// expectation is one ExpectMistake: the text a logged mistake must contain, and whether one did.
type expectation struct {
	contains string
	hit      bool
}

func (s *sink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.done {
		s.tb.Log(strings.TrimRight(string(p), "\n"))
	}
	return len(p), nil
}

// mistake records a framework-mistake line, to be matched against the ExpectMistake calls when
// the test ends, so a call may come before or after the request that provokes it.
func (s *sink) mistake(line string) {
	s.mu.Lock()
	s.mistakes = append(s.mistakes, line)
	s.mu.Unlock()
}

func (s *sink) expect(contains string) {
	s.mu.Lock()
	s.expected = append(s.expected, &expectation{contains: contains})
	s.mu.Unlock()
}

// report fails the test for each mistake no ExpectMistake covers and each ExpectMistake nothing
// matched. It runs when the server stops, as a cleanup of the test, so it may call Errorf.
func (s *sink) report() {
	s.mu.Lock()
	mistakes, expected := s.mistakes, s.expected
	s.mu.Unlock()
	for _, m := range mistakes {
		covered := false
		for _, e := range expected {
			if strings.Contains(m, e.contains) {
				e.hit, covered = true, true
			}
		}
		if !covered {
			s.tb.Errorf("bitetest: the app logged a framework mistake: its code made the framework answer a 500, panic or name a location the route lacks after the handler ran, and a client that retries repeats the write. Fix the code, or call c.ExpectMistake(\"<part of the message>\") if this test means to provoke it:\n\t%s", m)
		}
	}
	for _, e := range expected {
		if !e.hit {
			s.tb.Errorf("bitetest: ExpectMistake(%q): the app logged no framework mistake containing it", e.contains)
		}
	}
}

func (s *sink) stop() {
	s.mu.Lock()
	s.done = true
	s.mu.Unlock()
}

// testLog is the slog.Handler Start gives an App that has no logger of its own: the text handler
// without the time, over a sink.
type testLog struct {
	slog.Handler
	s *sink
}

func newTestLog(tb testing.TB) *testLog {
	s := &sink{tb: tb}
	h := slog.NewTextHandler(s, &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}})
	return &testLog{h, s}
}

// Handle records a line that is a framework mistake (see mistakeLine) or carries a panic, and
// writes it, except a start-up line, which is written only under go test -v.
func (l *testLog) Handle(ctx context.Context, r slog.Record) error {
	if line, ok := mistakeLine(r); ok {
		l.s.mistake(line)
	}
	l.s.panicked(r)
	if startUp(r) && !testing.Verbose() {
		return nil
	}
	return l.Handler.Handle(ctx, r)
}

// mistakeLine reports whether r is a mistake of the framework's own kind: a line at Error with
// mistake=true (a refusal the framework found in what a handler returned: a OneOf with no
// variant, a Bytes with a bad content type, a Created with no Location), or the "panic serving
// request" of a handler that panicked with a *bites.LinkError (Route.URL on a mistake of the
// program). It returns the line as text.
func mistakeLine(r slog.Record) (string, bool) {
	if r.Level < slog.LevelError {
		return "", false
	}
	var b strings.Builder
	b.WriteString(r.Message)
	found := false
	r.Attrs(func(a slog.Attr) bool {
		switch v := a.Value.Any().(type) {
		case bool:
			if a.Key == "mistake" && v {
				found = true
			}
		case error:
			var le *bites.LinkError
			if a.Key == "panic" && errors.As(v, &le) {
				found = true
			}
		}
		if a.Key != "stack" {
			fmt.Fprintf(&b, " %s=%v", a.Key, a.Value)
		}
		return true
	})
	return b.String(), found
}

func (l *testLog) WithAttrs(as []slog.Attr) slog.Handler {
	return &testLog{l.Handler.WithAttrs(as), l.s}
}

func (l *testLog) WithGroup(name string) slog.Handler {
	return &testLog{l.Handler.WithGroup(name), l.s}
}

func (l *testLog) stop() { l.s.stop() }
