package bites

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/realtimehook"
)

// StreamWriter is the writer a Stream's function receives (ADR 0030). It is valid only while that
// function runs: once the function has returned, Write, WriteString, ReadFrom and Flush fail with
// ErrStreamClosed and touch nothing, so a goroutine that kept the writer cannot write into
// whatever connection owns it next (ADR 0008). It is safe for concurrent use.
//
// Writes are buffered up to 64 KiB and sent as one chunk when the buffer fills, on Flush, and
// when the function returns. Nothing is sent before the first of those, not even the headers, so
// an error returned or a panic before it is still an ordinary 500. A write that fails (the client
// left, or took longer than the write timeout for one chunk) fails every later write too; the
// connection is closed when the function returns.
type StreamWriter struct {
	w *engine.StreamWriter
}

// Write buffers p and flushes full chunks as needed, implementing io.Writer. It returns
// ErrStreamClosed once the Stream's function has returned.
func (w *StreamWriter) Write(p []byte) (int, error) {
	if w == nil || w.w == nil {
		return 0, ErrStreamClosed
	}
	return w.w.Write(p)
}

// WriteString buffers s and flushes full chunks as needed, implementing io.StringWriter. It
// returns ErrStreamClosed once the Stream's function has returned.
func (w *StreamWriter) WriteString(s string) (int, error) {
	if w == nil || w.w == nil {
		return 0, ErrStreamClosed
	}
	return w.w.WriteString(s)
}

// ReadFrom reads r until EOF and writes what it read, implementing io.ReaderFrom so io.Copy needs
// no extra buffer. It returns ErrStreamClosed once the Stream's function has returned.
func (w *StreamWriter) ReadFrom(r io.Reader) (int64, error) {
	if w == nil || w.w == nil {
		return 0, ErrStreamClosed
	}
	return w.w.ReadFrom(r)
}

// Flush sends whatever is buffered now as one chunk. It returns ErrStreamClosed once the Stream's
// function has returned.
func (w *StreamWriter) Flush() error {
	if w == nil || w.w == nil {
		return ErrStreamClosed
	}
	return w.w.Flush()
}

// Live reports whether the Stream was declared Live (a feed Shutdown cancels).
func (w *StreamWriter) Live() bool {
	if w == nil || w.w == nil {
		return false
	}
	return w.w.Live()
}

// ErrStreamClosed is returned by a StreamWriter after its function has returned.
var ErrStreamClosed = engine.ErrStreamClosed

// Stream is a response whose body is written over time (ADR 0030): a large download, NDJSON, a
// feed. The handler returns it with the status and headers fixed, and Write writes the body. The
// headers are fixed before the first byte, so they cannot be set late (ADR 0009).
//
// Write runs after the handler and after every middleware has returned, on the connection's
// goroutine, with the request's context, which is cancelled if the client leaves (ADR 0016). It
// ends the response by returning: nil ends it cleanly (the terminating chunk), and an error
// returned after the first byte, or a panic, closes the connection with no terminating chunk, so
// a client cannot mistake a cut stream for a complete one. An error or a panic before the first
// byte is the ordinary answer to an error or a panic.
//
// The body is chunked on HTTP/1.1; an HTTP/1.0 client gets no chunking and the body ends when the
// connection closes, with Connection: close. A HEAD request gets the head and no body, and Write
// does not run, but Done does. Middleware sees a Stream as a Response with Streaming() true and Size() 0.
//
// Status is 200 when zero and must be a status that has a body: 1xx, 204 and 304 are a 500. A
// Write that is nil is a 500, logged. ContentType is required, as Bytes' is: an empty one, or one
// that is not type/subtype, is a 500 at the first answer, logged, so a stream never goes out with
// a type nobody chose.
type Stream struct {
	// ContentType is the media type of the body, such as "application/x-ndjson" or
	// "text/csv; charset=utf-8". It is checked per response, as Bytes' is: an empty one, or one
	// that is not type/subtype or holds a control character, is a 500, logged. A route whose type
	// is the same on every answer also states it with MediaType, which puts it in the API
	// document. A Content-Type in Header is a 500 as well: this field is the one place for it.
	ContentType string
	// Status is the response status; zero means 200. It must have a body, so 1xx, 204 and 304 are a 500.
	Status int
	// Attachment, when it is not empty, makes the answer a download saved under this name: the
	// answer carries Content-Disposition: attachment, with the name written by the standard
	// library's mime.FormatMediaType, which quotes it and encodes a name outside ASCII, a line
	// break or invalid UTF-8 as filename* (RFC 2231), so no name can split the response. Only the
	// part after the last "/" or "\" is used, so a name with a directory in it is saved under
	// its last element; a name with nothing usable left ("dir/", ".", "..") sends
	// "attachment" alone and the browser names the file. A Content-Disposition in Header
	// replaces it (an "inline" one, for instance). Empty sends no Content-Disposition, and the
	// browser shows the body when it can.
	Attachment string
	// Header holds the response headers. A Content-Type in it is a logged 500: ContentType is the
	// one place for it.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
	// Live declares a stream with no end of its own (an NDJSON feed): Shutdown cancels its context
	// with ErrServerClosed instead of waiting for it (ADR 0029, ADR 0030). An Events is live by
	// construction. A stream that is not Live (a download) is drained.
	Live bool
	// Write is the function that writes the body: it runs after the handler and its middleware
	// have returned, and returning ends the response. Nil is a 500, logged.
	Write func(ctx context.Context, w *StreamWriter) error
	// Done, when it is not nil, is called exactly once when the response is over, whichever way it
	// ends: after Write has returned (cleanly, with an error, by a panic, because the client left or
	// Shutdown cut it), in place of Write when Write will never run (a HEAD request, a nil Write, a
	// status that has no body, a middleware that replaced the answer or failed, a panic after the
	// handler returned), and when the handler returned the Stream together with an error. It is the
	// place to give back what the handler took before it returned, such as a per-user turn or a
	// semaphore slot: take it in the handler, so a refusal is an ordinary answer before any byte,
	// and release it here. It runs on the connection's goroutine after the last byte is written
	// (or the write failed), never concurrently with Write, and receives nothing; a panic in it is
	// recovered and logged. Done runs only once the Stream has been returned: a handler that takes
	// something and then returns an error alone releases it itself. Nil does nothing.
	Done func()

	// The Content-Length a HEAD is answered with, set by stdhttp alone (servehook.HeadLength).
	sized  bool
	length int64
}

// Event is the head of one Server-Sent Event that EventSender.SendEvent sends: the fields that come
// before its data, which is the value sent. The zero value is an event of the browser's default
// type, "message", with no id.
type Event struct {
	// ID becomes the Last-Event-ID the browser sends when it reconnects.
	ID string
	// Name is the event type; the browser's default, "message", when empty.
	Name string
	// Retry is how long the browser waits before reconnecting, in whole milliseconds; zero sends
	// nothing, and a negative or sub-millisecond value is ErrBadEvent.
	Retry time.Duration
}

// ErrBadEvent is returned by EventSender.SendEvent for an ID or Name with a line break (or a NUL
// in the ID), or a Retry that is negative or positive under 1 ms. Nothing is sent.
var ErrBadEvent = errors.New("bites: invalid event head (line break in id/name, or negative/sub-millisecond retry)")

// Events is a Server-Sent Events response whose events carry a T, written as JSON (ADR 0030). T
// is known at Registration, so its encoder is compiled there with the framework's codec, a T that
// cannot be written as JSON is refused there, and the API document states T's schema as the data
// of every event. The one exception is a T of exactly string, which is text: each event's data is
// the string as written, a line break in it starting a further data field, which the browser
// joins again with "\n", so an Events[string] carries a log line or a rendered fragment as it is
// and not as a JSON string with its quotes and escapes. It is live (Shutdown cancels its context,
// ADR 0029), it is text/event-stream with Cache-Control: no-cache unless Header says otherwise,
// and its status is 200. A Run that is nil is a 500, logged.
//
// realtime.Topics.Events returns one fed by a topic, with the bounded queue, the slow-reader
// close, the opening comment and the keep-alive a Socket gets.
type Events[T any] struct {
	// Header holds the response headers, with text/event-stream unless it says otherwise.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie
	// Run is the function that sends the events: it runs after the handler and its middleware
	// have returned, as Stream.Write does, and returning ends the stream. Nil is a 500, logged.
	Run func(ctx context.Context, e EventSender[T]) error
	// Done is called exactly once when the response is over, whichever way, as Stream.Done.
	Done func()
}

// EventSender sends the events of an Events response. It is valid only while the Events' Run
// function runs, like the StreamWriter under it, and it is safe for concurrent use. Each Send,
// SendEvent and Comment goes out at once. The zero EventSender sends nothing and returns
// ErrStreamClosed.
type EventSender[T any] struct {
	s *realtimehook.Events
}

// hookEvents is how bites/realtime reaches the stream behind an EventSender (internal/realtimehook).
func (e EventSender[T]) hookEvents() *realtimehook.Events { return e.s }

// Send writes v as the data of one event of the browser's default type, "message", and flushes it.
// v is one line of JSON, so it is one data field; a string is text, sent as it is (see Events). It
// fails with the encoder's error for a value JSON cannot hold (a NaN), and with the writer's error
// once the client is gone or too slow.
func (e EventSender[T]) Send(v T) error {
	return e.SendEvent(Event{}, v)
}

// SendEvent is Send with the ID, Name and Retry of ev: the Name is the event type a browser's
// addEventListener names, and the ID becomes the Last-Event-ID the browser sends when it
// reconnects. An ID or a Name with a line break is ErrBadEvent and nothing is sent.
func (e EventSender[T]) SendEvent(ev Event, v T) error {
	if text, ok := any(&v).(*string); ok {
		return e.sendText(ev, *text)
	}
	return e.s.Send(ev.ID, ev.Name, ev.Retry, noescapeP(unsafe.Pointer(&v)))
}

// sendText sends the string of an Events[string] as it is: one data field per line of it, so the
// browser's EventSource reads the text back with its line breaks.
func (e EventSender[T]) sendText(ev Event, text string) error {
	if e.s == nil {
		return ErrStreamClosed
	}
	if realtimehook.BadHead(ev.ID, ev.Name, ev.Retry) {
		return ErrBadEvent
	}
	var arr [256]byte
	b := arr[:0]
	if ev.ID != "" {
		b = append(append(append(b, "id: "...), ev.ID...), '\n')
	}
	if ev.Name != "" {
		b = append(append(append(b, "event: "...), ev.Name...), '\n')
	}
	if ms := ev.Retry.Milliseconds(); ms > 0 {
		b = append(strconv.AppendInt(append(b, "retry: "...), ms, 10), '\n')
	}
	b = append(realtimehook.AppendLines(b, "data: ", text), '\n')
	return e.s.WriteFrames([][]byte{b})
}

// Comment writes a comment line, which the browser ignores, and flushes it: the heartbeat that
// keeps a proxy from closing an idle stream, and the first write that opens a stream whose first
// event may be long in coming. Line breaks in text start further comment lines.
func (e EventSender[T]) Comment(text string) error {
	return e.s.Comment(text)
}

// eventsType is how Registration reaches the T of an Events[T] it holds only as a reflect.Type: a
// zero Events[T] boxed once at Registration answers for every response of the route.
type eventsType interface {
	eventType() reflect.Type
	newRun(a *App, ctx context.Context, src unsafe.Pointer, enc *jsoncodec.Encoder, done func()) engine.StreamRunner
}

func (Events[T]) eventType() reflect.Type { return reflect.TypeFor[T]() }

// newRun builds the runner of the Events at src, nil when its Run is nil. The runner is the one
// allocation the stream makes beyond a request's own and the writer, as streamRun is for a Stream.
func (Events[T]) newRun(a *App, ctx context.Context, src unsafe.Pointer, enc *jsoncodec.Encoder, done func()) engine.StreamRunner {
	fn := (*Events[T])(src).Run
	if fn == nil {
		return nil
	}
	r := &eventsRun[T]{a: a, ctx: ctx, fn: fn, done: done}
	r.s.Reset(enc)
	_, r.s.Text = any((*T)(nil)).(*string) // an Events[string] sends its text, not its JSON
	r.s.Queue, r.s.KeepAlive, r.s.Clock, r.s.Log = a.limits.SendQueue, a.limits.HeartbeatInterval, a.clk, a.log
	return r
}

type eventsRun[T any] struct {
	a    *App
	ctx  context.Context
	fn   func(context.Context, EventSender[T]) error
	done func()
	s    realtimehook.Events
}

func (r *eventsRun[T]) Done() { callDone(r.a, r.done) }

func (r *eventsRun[T]) Run(w *engine.StreamWriter) error {
	r.s.W = w
	return r.fn(r.ctx, EventSender[T]{s: &r.s})
}

func (r *eventsRun[T]) Fail(ex *engine.Exchange, err error) { r.a.answerError(ex, err) }

// EndsCleanlyAtShutdown: an Events stream ends with its terminating chunk when Shutdown cut it
// (EventSource reconnects either way).
func (r *eventsRun[T]) EndsCleanlyAtShutdown() bool { return true }

func isStreamType(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == ownPkg && (t.Name() == "Stream" || strings.HasPrefix(t.Name(), "Events["))
}

// streamLabel names a stream type in a refusal: Events[Tick] rather than the instance's name,
// which spells out the package path of its argument.
func streamLabel(t reflect.Type) string {
	if et, ok := reflect.Zero(t).Interface().(eventsType); ok {
		return "Events[" + eventLabel(et.eventType()) + "]"
	}
	return t.Name()
}

// eventLabel is typeLabel, with an Events named by streamLabel.
func eventLabel(t reflect.Type) string {
	if isStreamType(t) {
		return streamLabel(t)
	}
	return typeLabel(t)
}

// isResponseType reports one of the framework's response types: a status wrapper, a File or a
// stream.
func isResponseType(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || t.PkgPath() != ownPkg {
		return false
	}
	for _, w := range wrapperNames {
		if t.Name() == w.prefix || strings.HasSuffix(w.prefix, "[") && strings.HasPrefix(t.Name(), w.prefix) {
			return true
		}
	}
	return false
}

// compileEvents reads the T of an Events[T] (ADR 0030): any type that can be written as JSON,
// except []byte, which JSON writes as base64, and the framework's response types, which have a
// status and headers an event cannot carry.
func (a *App) compileEvents(p *outPlan, t reflect.Type) error {
	et := reflect.Zero(t).Interface().(eventsType)
	vt := et.eventType()
	switch {
	case vt == bytesType:
		return refusalf("the handler returns Events[[]byte]; an event's data is text, and []byte would be sent as base64 JSON: send text as an Events[string], or a struct that holds it")
	case isResponseType(vt):
		return refusalf("the handler returns Events[%s]; %s is one of the framework's response types, and an event's data is a plain value, written as JSON, with no status or headers", eventLabel(vt), eventLabel(vt))
	}
	tags, said := refuseForeignTagsIn(typeLabel(vt), vt, inAnswer)
	e, err := jsoncodec.CompileEncoder(vt, jsoncodec.Options{Names: a.naming, Formats: a.formats, JSONSchemas: a.jsonSchemas})
	err = withTagMistakes(tags, said, err, func(msg string) string {
		return fmt.Sprintf("the handler returns Events[%s], whose event type cannot be written as JSON: %s", eventLabel(vt), msg)
	})
	if err != nil {
		return err
	}
	p.events, p.enc = et, e
	return nil
}

// streamRun is what the engine runs after the handler and the middleware have returned. It is the
// one allocation a stream makes beyond a request's own, besides the writer.
type streamRun struct {
	a    *App
	ctx  context.Context
	fn   func(context.Context, *StreamWriter) error
	done func()
	sw   StreamWriter
}

func (s *streamRun) Done() { callDone(s.a, s.done) }

func (s *streamRun) Run(w *engine.StreamWriter) error {
	s.sw.w = w
	return s.fn(s.ctx, &s.sw)
}

// EndsCleanlyAtShutdown is the engine's question when Shutdown cut this stream: a live Stream
// does not end cleanly, so a client cannot take a cut feed for a whole one.
func (s *streamRun) EndsCleanlyAtShutdown() bool { return false }

func (s *streamRun) Fail(ex *engine.Exchange, err error) { s.a.answerError(ex, err) }

// writeStream builds the head of a Stream or an Events and hands the engine the function to run.
func (p *outPlan) writeStream(a *App, ex *engine.Exchange, src unsafe.Pointer, ctx context.Context) {
	status := 200
	sse := p.wk == wrapEvents
	done := *(*func())(unsafe.Add(src, p.doneOff))
	// Until ex.Stream hands the runner to the engine, which then owns Done, a mistake here ends
	// the stream before it began: Done is called and the answer is the 500.
	fail := func(err error) {
		callDone(a, done)
		a.internalError(ex, err)
	}
	var run engine.StreamRunner
	ctype := "text/event-stream"
	if sse {
		if run = p.events.newRun(a, ctx, src, p.enc, done); run == nil {
			fail(refusalf("an Events has no Run"))
			return
		}
	} else {
		r := &streamRun{a: a, ctx: ctx, done: done}
		r.fn = *(*func(context.Context, *StreamWriter) error)(unsafe.Add(src, p.funcOff))
		run = r
		if r.fn == nil {
			fail(refusalf("a Stream has no Write"))
			return
		}
		if st := *(*int)(unsafe.Add(src, p.statOff)); st != 0 {
			status = st
		}
		if status < 200 || status > 599 || status == 204 || status == 304 {
			fail(refusalf("a Stream has status %d; it must be a status that has a body, 200 to 599 except 204 and 304", status))
			return
		}
		ctype = *(*string)(unsafe.Add(src, p.ctOff))
		if !validContentType(ctype) {
			fail(refusalf("%s: a Stream has the content type %q, which is not type/subtype: set ContentType, as ContentType: \"application/x-ndjson\"", p.route, ctype))
			return
		}
		if hasHeader(*(*Header)(unsafe.Add(src, p.hdrOff)), "Content-Type") {
			fail(refusalf("%s: a Stream has a Content-Type in its Header: ContentType is the one place for it, as ContentType: %q", p.route, ctype))
			return
		}
	}
	r := ex.Respond(status)
	needType := true
	if err := writeHeaders(r, *(*Header)(unsafe.Add(src, p.hdrOff)), &needType); err != nil {
		fail(err)
		return
	}
	if p.hasAtt {
		writeAttachment(r, *(*Header)(unsafe.Add(src, p.hdrOff)), *(*string)(unsafe.Add(src, p.attOff)))
	}
	if needType {
		r.Header("Content-Type", ctype)
	}
	if sse && !hasHeader(*(*Header)(unsafe.Add(src, p.hdrOff)), "Cache-Control") {
		r.Header("Cache-Control", "no-cache")
	}
	for _, c := range *(*[]SetCookie)(unsafe.Add(src, p.cookOff)) {
		v, err := appendSetCookie(nil, &c)
		if err != nil {
			fail(err)
			return
		}
		r.Header("Set-Cookie", string(v))
	}
	if !sse && *(*bool)(unsafe.Add(src, p.sizedOff)) {
		ex.StreamSized(*(*int64)(unsafe.Add(src, p.lenOff)), run)
		return
	}
	live := sse || *(*bool)(unsafe.Add(src, p.liveOff))
	ex.Stream(live, run)
}

// callDone calls a stream's Done, when it has one. A panic in it is recovered and logged, because
// Done runs on the connection's goroutine after the response and a panic there has nobody to answer.
func callDone(a *App, done func()) {
	if done == nil {
		return
	}
	defer func() {
		if v := recover(); v != nil {
			a.log.Error("panic in a stream's Done", "panic", v, "stack", string(debug.Stack()))
		}
	}()
	done()
}

// discardStream calls Done of the stream at src, a *T of the type the plan was compiled for, when
// the handler returned it together with an error: the error is the answer and the stream is
// dropped, so its Done is the only place left to give back what the handler took. A plan that is
// not a stream, or a OneOf that holds none, does nothing.
func (p *outPlan) discardStream(a *App, src unsafe.Pointer) {
	if p.alts != nil {
		if w := *(*uint8)(src); w != 0 && int(w) <= len(p.alts) {
			al := &p.alts[w-1]
			al.plan.discardStream(a, unsafe.Add(src, al.off))
		}
		return
	}
	if p.wk >= wrapStream {
		callDone(a, *(*func())(unsafe.Add(src, p.doneOff)))
	}
}

// discardDynamic is discardStream for a value returned as an interface, found by its type as
// writeDynamic does.
func (p *outPlan) discardDynamic(a *App, v any) {
	if v == nil {
		return
	}
	t := reflect.TypeOf(v)
	for i := range p.variants {
		vr := &p.variants[i]
		if t == vr.t || t == vr.ptr {
			vr.discard(a, v)
			return
		}
	}
}

func hasHeader(h Header, name string) bool {
	for n := range h {
		if foldEq(n, name) {
			return true
		}
	}
	return false
}
