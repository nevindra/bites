package bitetest

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/schemacheck"
)

// Event is one thing a Server-Sent Events answer sent: an event, or a comment line. It is
// returned as it was written, so an event with only a Retry, which a browser would not
// dispatch, is returned too.
type Event struct {
	// ID is the event's id field; empty when it had none.
	ID string
	// Name is the event's event field; empty when it had none (a browser calls it "message").
	Name string
	// Data is the event's data fields joined by "\n".
	Data string
	// Retry is the event's retry field; zero when it had none.
	Retry time.Duration
	// Comment is the text of a comment line (": text"), and is set only on a comment, which has
	// no other field. A handler that writes a comment as soon as it is ready (for example after
	// subscribing to what it streams) lets a test wait for that before it publishes.
	Comment string

	comment bool // a comment line, whatever its text: an empty one has no Comment to tell it by
}

// EventStream is a Server-Sent Events answer (a bites.Events) being read as it arrives. The
// answer's head was read by Client.Events; its events are read with Next.
type EventStream struct {
	// Status is the answer's status, always 200.
	Status int
	// Header holds the answer's header fields, with names lower-cased.
	Header bites.Header

	tb    testing.TB
	c     io.Closer
	in    chan eventOrEnd
	ended error

	req  string // "GET /orders/7/events", for a failure's words
	n    int    // events read, which a failure names
	doc  *schemacheck.Document
	data map[string]any // the schema of each event's data, nil when none is stated (contract.go)
}

type eventOrEnd struct {
	ev  Event
	err error
}

// Events sends a GET for target, with the Client's cookies and header fields, and reads the head
// of the answer, which must be a 200 with the content type text/event-stream; any other answer
// fails the test with its status and body (use Get to test an answer that is not a stream). The
// events are then read with Next as the app sends them, and the connection is closed when the
// test ends, or earlier by Close. The app sends the head with the stream's first write, so Events
// returns once the stream has started: a stream of realtime.Topics.Events has joined its key by
// then (its first write is the comment "open"), and a message published after Events returns
// reaches it, with no wait for that comment.
//
//	events := c.Events("/orders/7/events")
//	ev := events.Next()
//
// A header such as Last-Event-ID is given with WithHeader: c.WithHeader("Last-Event-ID", "4").Events(...).
func (c *Client) Events(target string) *EventStream {
	c.tb.Helper()
	r := Request{Method: "GET", Target: target}
	r.Header = c.headers(r)
	req := c.requestBytes(r)
	conn := c.Conn(remoteOf(r))
	if _, err := conn.Write(req); err != nil {
		conn.Close()
		c.tb.Fatalf("bitetest: writing the request: %v", err)
	}
	br := bufio.NewReader(conn)
	type result struct {
		r   *Response
		err error
	}
	ch := make(chan result, 1)
	go func() {
		h, err := readHead(br)
		ch <- result{h, err}
	}()
	var head *Response
	select {
	case res := <-ch:
		if res.err != nil {
			conn.Close()
			c.tb.Fatalf("bitetest: reading the answer to %s: %v", target, c.explain(res.err))
		}
		head = res.r
	case <-time.After(wait(c.tb)):
		conn.Close()
		c.tb.Fatalf("bitetest: no answer to %s in %s", target, waitText(wait(c.tb)))
	}
	c.keep(r, head)
	if ct := head.Get("content-type"); head.Status != 200 || !strings.HasPrefix(ct, "text/event-stream") {
		resp, _ := readBody(br, head, false)
		conn.Close()
		c.tb.Fatalf("bitetest: %s answered %d %s, not a stream of events: %s", target, head.Status, ct, resp.Body)
	}
	e := &EventStream{Status: head.Status, Header: head.Header, tb: c.tb, c: conn, in: make(chan eventOrEnd, 64), req: "GET " + target}
	if doc, op := c.operationOf("GET", target); op != nil {
		e.doc = doc
		e.data = eventDataOf(doc, op)
	}
	var body io.Reader = br
	if te := head.Header["transfer-encoding"]; len(te) > 0 && strings.EqualFold(te[0], "chunked") {
		body = &chunked{br: br}
	}
	go e.read(bufio.NewReader(body))
	c.tb.Cleanup(func() { conn.Close() })
	return e
}

// Next returns the next event, skipping comment lines (the ": ..." a handler or the keep-alive
// writes), and fails the test if the stream ended or nothing came in five real seconds (or the
// wait WaitEnv sets). TryNext shows the comments.
func (e *EventStream) Next() Event {
	e.tb.Helper()
	for {
		ev, err := e.TryNext(0)
		if err != nil {
			e.tb.Fatalf("bitetest: reading the next event: %v", err)
		}
		if ev.comment {
			continue
		}
		return ev
	}
}

// TryNext returns the next event or comment, io.EOF once the app has ended the stream, or a
// timeout error when nothing came in the real time d (when d is zero, five seconds or the wait
// WaitEnv sets). Unlike Next it returns a comment line as an Event with only Comment set, which is
// how a test waits for the comment a handler writes when it is ready. After the stream ended every
// call returns the same error.
func (e *EventStream) TryNext(d time.Duration) (Event, error) {
	if e.ended != nil {
		return Event{}, e.ended
	}
	if d == 0 {
		d = wait(e.tb)
	}
	select {
	case x := <-e.in:
		if x.err != nil {
			e.ended = x.err
			return Event{}, x.err
		}
		e.checkEvent(x.ev)
		return x.ev, nil
	case <-time.After(d):
		return Event{}, errTimeout
	}
}

// Close closes the connection, as a client that leaves; the app's stream function sees its
// context cancelled.
func (e *EventStream) Close() { e.c.Close() }

// read parses the event stream format: fields until a blank line, which ends an event; a line
// that starts with a colon is a comment.
func (e *EventStream) read(br *bufio.Reader) {
	var ev Event
	var data []string
	fields := false
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			if err == io.EOF && line == "" {
				e.in <- eventOrEnd{err: io.EOF}
			} else {
				e.in <- eventOrEnd{err: err}
			}
			return
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			if fields {
				ev.Data = strings.Join(data, "\n")
				e.in <- eventOrEnd{ev: ev}
			}
			ev, data, fields = Event{}, nil, false
			continue
		}
		if c, ok := strings.CutPrefix(line, ":"); ok {
			e.in <- eventOrEnd{ev: Event{Comment: strings.TrimPrefix(c, " "), comment: true}}
			continue
		}
		name, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		fields = true
		switch name {
		case "data":
			data = append(data, value)
		case "id":
			ev.ID = value
		case "event":
			ev.Name = value
		case "retry":
			if ms, err := strconv.ParseInt(value, 10, 64); err == nil {
				ev.Retry = time.Duration(ms) * time.Millisecond
			}
		}
	}
}

// chunked reads a chunked body's data, ending with io.EOF at the last chunk.
type chunked struct {
	br   *bufio.Reader
	left int64
	done bool
}

func (c *chunked) Read(p []byte) (int, error) {
	if c.done {
		return 0, io.EOF
	}
	if c.left == 0 {
		l, err := c.br.ReadString('\n')
		if err != nil {
			return 0, err
		}
		n, err := strconv.ParseInt(strings.TrimSpace(l), 16, 64)
		if err != nil {
			return 0, fmt.Errorf("a chunk size %q: %w", strings.TrimSpace(l), err)
		}
		if n == 0 {
			c.done = true
			return 0, io.EOF
		}
		c.left = n
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.br.Read(p)
	c.left -= int64(n)
	if c.left == 0 && err == nil {
		_, err = c.br.Discard(2)
	}
	return n, err
}
