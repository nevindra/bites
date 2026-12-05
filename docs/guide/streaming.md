# Streaming and SSE

**A handler streams by returning a `Stream` or an `Events`: the status and headers are fixed in the return value, and a function writes the body while the connection stays open.**

**Reference:** [`Stream`, `Events`](../reference/responses.md) · **Design:** [Responses](../design/responses.md)

Use [`Events[T]`](../reference/responses.md#events) for server-sent events, which a browser's `EventSource` reads, and [`Stream`](../reference/responses.md#stream) for anything else that is written over time: a large export, NDJSON, a feed. The writer exists only inside the function, so a goroutine that kept it cannot write into a connection that has moved on to another request ([ADR 0030](../adr/0030-streaming-is-a-return-type.md), [ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)). For a file whose size is known, use [`File`](./files.md) instead. For events that are the messages of a room or a user, which several clients watch and other instances publish, return [`Topics.Events`](../reference/realtime.md#realtimetopicsevents) instead of writing the loop yourself ([below](#the-events-of-a-topic)).

## Sending typed events

**An [`Events[T]`](../reference/responses.md#events) handler returns a function that receives an [`EventSender[T]`](../reference/responses.md#eventsender) and sends values of `T`, which go out as JSON.**

<!-- compiles: decls -->
```go
type Feed struct {
	Room string `path:"room"`
}

type Tick struct {
	N int
}

func feed(ctx context.Context, in Feed) (bites.Events[Tick], error) {
	return bites.Events[Tick]{Run: func(ctx context.Context, e bites.EventSender[Tick]) error {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for n := 1; ; n++ {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				err := e.SendEvent(bites.Event{ID: strconv.Itoa(n), Name: "tick"}, Tick{N: n})
				if err != nil {
					return err
				}
			}
		}
	}}, nil
}
```

<!-- compiles: body -->
```go
app.Public().Get("/rooms/{room}/events", feed)
```

The browser sees an ordinary response whose body is the events:

```http
GET /rooms/lobby/events HTTP/1.1
Host: example.com
Accept: text/event-stream

HTTP/1.1 200 OK
Content-Type: text/event-stream
Cache-Control: no-cache
Transfer-Encoding: chunked

id: 1
event: tick
data: {"n":1}

id: 2
event: tick
data: {"n":2}
```

[`EventSender.Send`](../reference/responses.md#eventsendersend)`(v)` sends `v` as the data of an event of the browser's default type, `message`, and [`EventSender.SendEvent`](../reference/responses.md#eventsendersendevent)`(ev, v)` takes the `ID`, `Name` and `Retry` of an [`Event`](../reference/responses.md#event) as well: `Name` is the event type the browser dispatches, `ID` is the `Last-Event-ID` the browser sends back when it reconnects, and `Retry` is how long it waits before reconnecting, in whole milliseconds. The fields go out in the order `id`, `event`, `retry`, `data`, flushed at once. The value is one line of JSON, so it is one `data:` field, encoded with the field names of [`Options.Naming`](../reference/app.md#options) by the encoder compiled for `T` at Registration: an event allocates nothing, where a `json.Marshal` and a `string` of its result cost about 4 allocations an event and twice the time ([ADR 0030](../adr/0030-streaming-is-a-return-type.md)).

**A stream of text is an `Events[string]`.** Each event's data is the string as written, not as JSON: a line of a log goes out as `data: connected` and the client reads `e.data` as that text. A line break in the string (LF, CRLF or CR) starts a further `data:` field, which the browser joins again with `\n`, so a rendered fragment of several lines reads back whole. Only a `T` of exactly `string` is text; a named string type is a `T` like any other, written as JSON. There is no second type for text of your own: data that is already JSON is a `T` whose `MarshalJSON` returns it.

**A `T` that cannot be JSON is refused at Registration, and the API document states `T`'s schema for every event.** A channel or a function in `T`, `Events[[]byte]` (bytes would go out as base64; send text as an `Events[string]`), and an `Events` of a response type such as `Events[bites.Text]` panic at the route's line. In the [API document](./openapi.md) the response is `text/event-stream` with an `x-itemSchema` that gives one event, whose `data` is JSON of `T`'s schema (a plain string for an `Events[string]`).

**An `Events` is a `Stream` that is live, has the content type `text/event-stream` and `Cache-Control: no-cache` unless its `Header` says otherwise, and always answers 200.** Its function returns `nil` to end the response cleanly. Use `Header` and `Cookies` on the `Events` value to add headers and cookies to the head; a status other than 200 needs a `Stream`. A name or an ID with a line break fails with [`ErrBadEvent`](../reference/responses.md#errbadevent) and sends nothing, because it would end the field and let the sender begin another; a value JSON cannot hold, a NaN, fails with the encoder's error and sends nothing. The sender is safe to use from several goroutines, each event written whole.

**Send a comment now and then, so a proxy does not close an idle stream.** [`EventSender.Comment`](../reference/responses.md#eventsendercomment) writes a line the browser ignores, and flushes. It is on the typed sender too, because a proxy closes an idle typed stream as readily as any other.

<!-- compiles: decls -->
```go
func pulse(ctx context.Context, e bites.EventSender[Tick], every time.Duration) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if err := e.Comment("keep-alive"); err != nil {
				return err
			}
		}
	}
}
```

## The events of a topic

**A route that streams the messages of a room, a user or an order returns [`Topics.Events`](../reference/realtime.md#realtimetopicsevents)`(key)`, the same family its WebSockets subscribe to.** The stream gets, as one event of JSON each, every message a Socket of that key gets, on every instance when the family's Broker carries it ([WebSockets](./websockets.md#streaming-a-topic-as-server-sent-events)):

<!-- compiles: decls -->
```go
var watchers = realtime.NewTopics("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[Tick]{})

func watch(ctx context.Context, in Feed) (bites.Events[Tick], error) {
	return watchers.Events(in.Room)
}
```

It is held to what a Socket is held to, so a hand-written loop does not have to remember it: the comment `open` at once, so `EventSource` fires its open event; each message encoded once for every reader of the key on the instance; a queue of at most `Limits.SendQueue` bytes a reader, and a reader that falls behind it is sent the family's `GapNotice`, then a comment that says why, and its stream ends with a Warn in the log, so a client never loses messages in silence; and a keep-alive comment every `Limits.HeartbeatInterval`. An empty key, or one the Broker does not carry, is an error the handler returns as its answer, before the stream opens.

## Streaming a large export

**A [`Stream`](../reference/responses.md#stream) carries a content type, a status, headers, cookies and a function that writes bytes to a [`StreamWriter`](../reference/responses.md#streamwriter).**

<!-- compiles: decls -->
```go
type Export struct{}

func export(ctx context.Context, in Export) (bites.Stream, error) {
	return bites.Stream{
		ContentType: "text/csv; charset=utf-8",
		Attachment:  "rows.csv",
		Write: func(ctx context.Context, w *bites.StreamWriter) error {
			for i := range 100000 {
				if _, err := fmt.Fprintf(w, "%d,row\n", i); err != nil {
					return err
				}
			}
			return nil
		},
	}, nil
}
```

`Attachment` makes the stream a download saved under that name, quoted and encoded for a name outside ASCII ([Files](./files.md#sending-a-file-as-a-download)).

`Status` is 200 when zero and must be a status that has a body (200 to 599 except 204 and 304). `ContentType` is required, as a `Bytes`' is, and has `type/subtype` form: an empty one, or one that is not, is a 500 at the first answer, logged with the route, so a stream never goes out with a type nobody chose. A `Content-Type` in `Header` is a 500 as well, because `ContentType` is the one place for it. The `StreamWriter` is an `io.Writer` with `WriteString`, `ReadFrom` and `Flush`, and it is safe for concurrent use. Writes are buffered up to 64 KiB and sent as one chunk when the buffer fills, on `Flush`, and when the function returns.

**Nothing is sent before the first chunk, not even the headers, so an error before it is an ordinary answer.** If the function returns an error or panics before the first byte, the client gets the usual problem+json or 500. A function that waits a long time for its first event calls `Flush` to open the response: a browser's `EventSource` is not open until then.

**After the first byte the status cannot change, and an error closes the connection.** A function that returns an error, or panics, once bytes have gone out ends the connection with no terminating chunk, so a client sees a cut stream and never mistakes it for a complete one. The error is logged unless it is the context's cancellation or a failed write. A function that returns `nil` ends the response with the terminating chunk, and the connection serves its next request. An HTTP/1.0 client gets no chunking and the body ends when the connection does.

## Ending streams when the client leaves or the server stops

**The function's context is cancelled when the client leaves.** The cancellation is armed when the function first looks at `ctx.Done()` ([ADR 0016](../adr/0016-the-handler-context-is-cancelled-on-disconnect.md)). A function that never looks finds out from its next write failing, so return when a write returns an error.

**[`Shutdown`](../reference/app.md#applistenandserve) cancels the context of a live stream with the cause [`ErrServerClosed`](../reference/app.md#errserverclosed), and waits for a plain one.** An event stream never ends by itself, so waiting for it would spend the whole Shutdown deadline on every deploy; a download of 2 GB must not be cut at the first signal ([ADR 0029](../adr/0029-shutdown-drains-and-then-closes.md), [ADR 0030](../adr/0030-streaming-is-a-return-type.md)). An `Events` is live by construction. A `Stream` is plain unless it sets `Live: true`, as an NDJSON feed that has no end of its own does:

<!-- compiles: decls -->
```go
func follow(ctx context.Context, in Export) (bites.Stream, error) {
	return bites.Stream{
		ContentType: "application/x-ndjson",
		Live:        true,
		Write: func(ctx context.Context, w *bites.StreamWriter) error {
			enc := json.NewEncoder(w)
			for n := 1; ; n++ {
				select {
				case <-ctx.Done():
					if errors.Is(context.Cause(ctx), bites.ErrServerClosed) {
						return nil // the server is going away
					}
					return ctx.Err()
				case <-time.After(time.Second):
					if err := enc.Encode(Tick{N: n}); err != nil {
						return err
					}
					if err := w.Flush(); err != nil {
						return err
					}
				}
			}
		},
	}, nil
}
```

At Shutdown an `Events` response ends with its terminating chunk (`EventSource` reconnects either way). A live `Stream` ends without its terminating chunk, so a client cannot mistake a cut feed for a complete one, whatever the function returns.

## Giving back what the handler took

**Take a limit in the handler and give it back in `Done`.** A per-person "one export at a time" turn is best taken in the handler, so a second request is an ordinary 429 before any byte, but the handler cannot tell a GET from a HEAD, and `Write` runs after the handler returns and not at all for a HEAD. `Done` is a field of `Stream` and `Events` that the engine calls exactly once when the response is over, so the release has one place:

<!-- compiles: decls -->
```go
var exportTurns = make(chan struct{}, 1) // one export at a time

func exportOnce(ctx context.Context, in Export) (bites.Stream, error) {
	select {
	case exportTurns <- struct{}{}:
	default:
		return bites.Stream{}, bites.TooManyRequests("an export is already running") // nothing taken, nothing to give back
	}
	return bites.Stream{
		ContentType: "text/csv; charset=utf-8",
		Done:        func() { <-exportTurns },
		Write: func(ctx context.Context, w *bites.StreamWriter) error {
			_, err := w.WriteString("rows")
			return err
		},
	}, nil
}
```

`Done` runs once for every way the response can end: the function returned (nil, an error, a panic, a write that failed because the client left, a Shutdown cut), and in place of the function when it never runs (a HEAD, a nil `Write` or `Run`, a status without a body, a middleware that replaced the answer, returned an error or panicked after the handler). It also runs for a `Stream` the handler returned together with an error. It runs on the connection's goroutine after the last byte, never at the same time as the function, and a panic in it is recovered and logged. A handler that takes something and then returns an error alone, without a `Stream`, gives it back itself, since no `Done` was returned. `Done` follows the function's return: a function that never returns holds what the handler took, so end it on its context.

## Slow clients and write deadlines

**Every chunk of at most 64 KiB has the write timeout, so a client that stops reading cannot hold the connection for ever.** The engine arms the deadline before each chunk (30 seconds by default, see [limits](./limits.md#timeouts)), and only the total duration of the response is lifted. A write that fails because the client left or was too slow fails every later write too, and the connection is closed when the function returns. Return the error from the failed `Send` or `Write`, as the examples above do.

The deadline alone does not stop a slow reader of small events, because the kernel's socket buffer absorbs thousands of them first. When a stream starts, the engine also limits the unsent bytes the kernel holds on that socket to 16 KiB, which fell the backlog of a client that never reads from 4,132 KiB to 117 KiB ([ADR 0030](../adr/0030-streaming-is-a-return-type.md), measured in `docs/research/decisions-bodies/` at 4d6702c, section R3).

**A writer kept past the function fails with [`ErrStreamClosed`](../reference/responses.md#errstreamclosed) and touches nothing.** A goroutine that outlives the function and keeps writing, or sending, gets that error and cannot reach the next request on the connection. A function that starts goroutines to write must wait for them before it returns.

## What a stream cannot do

**A stream is the whole return type, and some things that work for a value do not work for it.**

- The status and headers are fixed before the first byte. They cannot be set late ([ADR 0009](../adr/0009-the-response-comes-only-from-the-return-value.md)).
- It is not compressed. [`Options.Compression`](./deploying.md#compressing-responses) compresses a finished body and applies to values only ([ADR 0031](../adr/0031-gzip-only-and-off-by-default.md)).
- A middleware sees it as `Streaming()` true with `Size()` 0: it can add headers and change the status before the head goes out, and cannot see or wrap the body ([middleware](./middleware.md#what-a-middleware-cannot-see)). A middleware that replaces it with a fresh `Response` means the function never runs. The [access log](./first-party-middleware.md#logging-each-request) records the head when the stream starts, not its end.
- A [`Timeout`](./first-party-middleware.md#cutting-off-a-slow-handler) bounds the time to produce the stream and not its life; end a stream by a time with its own timer.
- A HEAD request gets the head and no body, and the function does not run; its `Done` does ([below](#giving-back-what-the-handler-took)).

**Three mistakes are refused at Registration for every stream** ([ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)): a pointer (`*Stream`, `*Events[T]`), because a stream is returned by value; a stream as the `Body` of a wrapper such as `OK[Events[T]]`, because its status and headers are its own; and a HEAD route that returns a stream. An `Events` adds the refusals of its `T`, [above](#sending-typed-events).

```text
GET /x: the handler returns *Stream; a stream is returned by value, because its function and its writer live for one response
	registered at main.go:20
```

A `Write` that is nil on a `Stream`, or a `Run` that is nil on an `Events`, or a `ContentType` that is empty or not `type/subtype` on a `Stream`, or a `Status` outside 200 to 599 (or 204 or 304), is a 500, logged, because the value is not known until the request.

## Cost

**A stream costs 4 allocations and each write costs none**, a plain request's 2 plus the writer and the runner that carries the function; an `Events` event of up to 512 B, its data encoded, allocates nothing; a larger event grows the stream's buffer once and keeps it up to 64 KiB. The runner of an `Events` carries that 512-byte buffer. A publish to the readers of a topic costs 1 allocation, the event, built once and shared, for one reader or ten ([ADR 0003](../adr/0003-the-trade-budget.md), the row for streams).
