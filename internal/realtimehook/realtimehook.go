// Package realtimehook is the door package realtime uses to reach what a bites.Socket and a
// bites.EventSender hold, which bites keeps unexported so that no application can reach it
// (ADR 0047, ADR 0008). bites sets SocketOf, EventsOf and Refusal when it is imported, as it sets
// internal/servehook and internal/sessionhook, and as package testing installs the hook of the
// standard library's internal/testlog that package os calls: the package that owns the value
// fills a variable in an internal package, and the package that needs it calls the variable.
// It is internal so that the only callers are bites and bites/realtime.
//
// Socket and Events are the parts of a bites.Socket[Out] and a bites.EventSender[T] that do not
// depend on the type argument: a bites.Socket[Out] holds a Socket, and a bites.EventSender[T]
// points at an Events, so a Topic of any Out frames a message with the encoder its first Socket
// or reader was compiled with, by the app's naming, and never compiles one of its own.
package realtimehook

import (
	"bytes"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/ws"
)

// SocketOf returns the Socket inside s, a *bites.Socket[Out] of any Out, or nil when s is not
// one, is nil, or never opened (the zero Socket).
var SocketOf func(s any) *Socket

// EventsOf returns the Events behind e, a bites.EventSender[T] of any T, or nil when e is not
// one or is the zero EventSender.
var EventsOf func(e any) *Events

// Refusal returns the *bites.RegistrationError whose message is msg, which a constructor of
// package realtime panics with.
var Refusal func(msg string) error

// BrokerOf returns the Broker of s, a *realtime.SocketOwners, or nil when s is not one or the
// Broker is a *realtime.LocalBroker, which nothing is lost by not managing. Package
// realtime sets it, and package session calls it to hold the broker of SessionOptions.Sockets to
// app.Manage (ADR 0079).
var BrokerOf func(s any) any

// Socket is a WebSocket's connection and the encoder of the type it sends.
type Socket struct {
	// W is the connection; nil for a Socket that never opened.
	W *engine.WS
	// Enc writes the Out as JSON; nil when Out is []byte.
	Enc *jsoncodec.Encoder
	// Bin is true when Out is []byte, sent as a binary frame.
	Bin bool
	// Slot is the app's count of the client address the socket holds a place of (ADR 0037), an
	// index only the app reads, 0 for none. It sits in the padding after Bin, so it costs an
	// idle socket nothing.
	Slot uint32
	// Hint is the size of the largest message sent on the route, to size the next one.
	Hint *atomic.Int32
}

// Frame builds the complete frame of the Out at v in into, or in a buffer of its own when into is
// too small: the header in front of the payload in one buffer, which it returns beside the frame.
// The payload is encoded after ten reserved bytes and the header is written right before it, so
// whatever its length needs, the frame is a slice of that one buffer.
func (s *Socket) Frame(into []byte, v unsafe.Pointer) (frame, buf []byte, err error) {
	const room = 10
	op := ws.OpText
	if s.Bin {
		p := *(*[]byte)(v)
		buf = sized(into, room+len(p))
		buf = append(buf, p...)
		op = ws.OpBinary
	} else {
		buf = sized(into, room+int(s.Hint.Load()))
		if buf, err = s.Enc.Append(buf, v); err != nil {
			return nil, nil, err
		}
		if n := int32(len(buf) - room); n > s.Hint.Load() && n <= 4096 {
			s.Hint.Store(n)
		}
	}
	n := len(buf) - room
	f := buf[room-ws.HeaderLen(n):]
	ws.AppendHeader(f[:0], true, op, n)
	return f, buf, nil
}

// SharedFrame is Frame for the many sockets of a topic: the frame alone, in an array of its own
// size, which every socket's queue may keep. The queues are charged the frame's length, so it must
// not hold the larger buffer it was built in (ADR 0037); that one is a pool's.
func (s *Socket) SharedFrame(v unsafe.Pointer) ([]byte, error) {
	b := scratch.Get().(*[]byte)
	defer scratch.Put(b)
	f, buf, err := s.Frame(*b, v)
	if err != nil {
		return nil, err
	}
	return keep(b, buf, f), nil
}

// scratch holds the buffers a message shared by many is encoded in. None reaches the application
// or a queue (ADR 0008).
var scratch = sync.Pool{New: func() any { return new([]byte) }}

// keep returns a copy of f, a part of buf, in an array of its own size, and leaves buf in b for the
// next message unless it is larger than a pool should hold.
func keep(b *[]byte, buf, f []byte) []byte {
	if *b = buf[:0]; cap(buf) > scratchKept {
		*b = nil
	}
	return bytes.Clone(f)
}

// sized returns into, or a new buffer when into has less capacity than n, holding the ten bytes
// reserved for the header.
func sized(into []byte, n int) []byte {
	if cap(into) < n {
		into = make([]byte, 0, n)
	}
	return into[:10]
}

// ErrClosed is the error of an Events whose stream has ended, the engine's ErrStreamClosed.
var ErrClosed = engine.ErrStreamClosed

// ErrBadEvent is bites.ErrBadEvent, set by bites, so an Events returns the error a program
// compares with.
var ErrBadEvent error

const (
	// scratchSize is the buffer an Events encodes its events in, inside the stream's runner, so
	// an event of this size or smaller allocates nothing.
	scratchSize = 512
	// scratchKept is the largest buffer a stream, or scratch, keeps after a large message.
	scratchKept = 64 << 10
)

// Events is the per-stream state of a bites.EventSender: the writer, the encoder of T, the
// buffer an event is built in, which the lock keeps to one event at a time, and the app's limits
// a stream fed by a Topic is held to. It lives in the stream's runner and is never pooled, so a
// sender kept past its function touches nothing another stream owns (ADR 0008).
type Events struct {
	mu sync.Mutex
	// W is the stream's writer, set when the function starts.
	W *engine.StreamWriter
	// Enc writes a T as JSON.
	Enc *jsoncodec.Encoder
	// Text is true when T is string: an event's data is the text itself, not its JSON, and a
	// line break in it starts a further data field. The stream's setup sets it, so an
	// Events[string] fed by a Topic frames what an Events[string] sent by hand does.
	Text bool
	// Queue is the most bytes a reader fed by a Topic may have waiting: the app's
	// Limits.SendQueue, the bound of a Socket's queue.
	Queue int64
	// KeepAlive is how often a reader fed by a Topic is sent a comment: the app's
	// Limits.HeartbeatInterval, the interval a Socket is pinged at.
	KeepAlive time.Duration
	// Clock is the app's clock, which the keep-alive is timed on, so a test moves it.
	Clock clock.Clock
	// Log is the app's logger.
	Log *slog.Logger
	buf []byte
	arr [scratchSize]byte
}

// Reset readies e for a new stream, its buffer the one inside it.
func (e *Events) Reset(enc *jsoncodec.Encoder) {
	e.Enc = enc
	e.buf = e.arr[:0]
}

// BadHead reports an ID, name or retry that cannot be sent as SSE head fields: a name with a line
// break, an ID with a line break or NUL, or a negative or sub-millisecond Retry.
func BadHead(id, name string, retry time.Duration) bool {
	return strings.ContainsAny(name, "\r\n") || strings.ContainsAny(id, "\r\n\x00") ||
		retry < 0 || (retry > 0 && retry < time.Millisecond)
}

// appendHead appends the id, event and retry fields an event has, in that order.
func appendHead(b []byte, id, name string, retry time.Duration) []byte {
	if id != "" {
		b = append(append(append(b, "id: "...), id...), '\n')
	}
	if name != "" {
		b = append(append(append(b, "event: "...), name...), '\n')
	}
	if ms := retry.Milliseconds(); ms > 0 {
		b = strconv.AppendInt(append(b, "retry: "...), ms, 10)
		b = append(b, '\n')
	}
	return b
}

// appendData appends the data field of the T at v, and the blank line that ends the event.
func (e *Events) appendData(b []byte, v unsafe.Pointer) ([]byte, error) {
	if e.Text {
		return appendTextData(b, *(*string)(v)), nil
	}
	b = append(b, "data: "...)
	start := len(b)
	b, err := e.Enc.Append(b, v)
	if err != nil {
		return nil, err
	}
	// JSON has a raw line break only as whitespace between tokens (one inside a string is
	// escaped), so a MarshalJSON that indents becomes one line with the same value.
	for i := start; i < len(b); i++ {
		if b[i] == '\n' || b[i] == '\r' {
			b[i] = ' '
		}
	}
	return append(b, '\n', '\n'), nil
}

// appendTextData appends text as data fields, one for each line (a break is "\n", "\r\n" or "\r"),
// and the blank line that ends the event.
func appendTextData(b []byte, text string) []byte {
	for {
		i := strings.IndexAny(text, "\r\n")
		if i < 0 {
			break
		}
		b = append(append(append(b, "data: "...), text[:i]...), '\n')
		if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
			i++
		}
		text = text[i+1:]
	}
	return append(append(append(b, "data: "...), text...), '\n', '\n')
}

// Send writes one event of the T at v, with the id, name and retry given, and flushes it.
func (e *Events) Send(id, name string, retry time.Duration, v unsafe.Pointer) error {
	if e == nil || e.W == nil {
		return ErrClosed
	}
	if BadHead(id, name, retry) {
		return ErrBadEvent
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	b, err := e.appendData(appendHead(e.buf[:0], id, name, retry), v)
	if err != nil {
		return err
	}
	if cap(b) <= scratchKept {
		e.buf = b[:0]
	} else {
		e.buf = e.arr[:0]
	}
	if _, err := e.W.Write(b); err != nil {
		return err
	}
	return e.W.Flush()
}

// Frame returns the event of the T at v, data only, in an array of its own size that the readers of
// a Topic share: the message is encoded once for all of them (ADR 0038), and each reader's queue is
// charged the bytes it holds (ADR 0037).
func (e *Events) Frame(v unsafe.Pointer) ([]byte, error) {
	b := scratch.Get().(*[]byte)
	defer scratch.Put(b)
	f, err := e.appendData((*b)[:0], v)
	if err != nil {
		return nil, err
	}
	return keep(b, f, f), nil
}

// Comment writes a comment line, which the browser ignores, and flushes it. Line breaks in text
// start further comment lines.
func (e *Events) Comment(text string) error {
	if e == nil || e.W == nil {
		return ErrClosed
	}
	var arr [256]byte
	b := append(AppendLines(arr[:0], ": ", text), '\n')
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.W.Write(b); err != nil {
		return err
	}
	return e.W.Flush()
}

// WriteFrames writes frames made by Frame, one after another, and flushes them as one chunk.
func (e *Events) WriteFrames(frames [][]byte) error {
	if e == nil || e.W == nil {
		return ErrClosed
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, f := range frames {
		if _, err := e.W.Write(f); err != nil {
			return err
		}
	}
	return e.W.Flush()
}

// AppendLines appends s as one line per line of s, each starting with prefix: the line breaks of
// the SSE specification are LF, CR and CRLF. An empty s is one empty line.
func AppendLines(b []byte, prefix, s string) []byte {
	for {
		i := strings.IndexAny(s, "\r\n")
		if i < 0 {
			return append(append(append(b, prefix...), s...), '\n')
		}
		b = append(append(append(b, prefix...), s[:i]...), '\n')
		if s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
			i++
		}
		s = s[i+1:]
	}
}
