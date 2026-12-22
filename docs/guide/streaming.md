# Streaming and SSE

**Return a `Stream` or an `Events` to write a body over time: the status and headers are fixed in the return value, and a function writes the body while the connection stays open.**

**Reference:** [`Stream`, `Events`](../reference/responses.md) · **Design:** [Responses](../design/responses.md)

- [`Events[T]`](../reference/responses.md#events) sends server-sent events, which a browser's `EventSource` reads.
- [`Stream`](../reference/responses.md#stream) writes anything else over time: a large export, NDJSON, a feed.
- [`File`](./files.md) sends a file whose size is known.
- [`Topics.Events`](../reference/realtime.md#realtimetopicsevents) streams the messages of a room or a user, which several clients watch and other instances publish. See [below](#the-events-of-a-topic).

The writer exists only inside the function. A goroutine that kept it cannot write into a connection that has moved on to another request.

## Sending typed events

An [`Events[T]`](../reference/responses.md#events) handler returns a function. It receives an [`EventSender[T]`](../reference/responses.md#eventsender) and sends values of `T`, which go out as JSON.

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

[`EventSender.Send`](../reference/responses.md#eventsendersend)`(v)` sends `v` as the data of an event of the browser's default type, `message`. [`EventSender.SendEvent`](../reference/responses.md#eventsendersendevent)`(ev, v)` takes the `ID`, `Name` and `Retry` of an [`Event`](../reference/responses.md#event) as well:

| Field | Holds |
|---|---|
| `Name` | the event type the browser dispatches |
| `ID` | the `Last-Event-ID` the browser sends back when it reconnects |
| `Retry` | how long the browser waits before reconnecting, in whole milliseconds (0 omits it; negative or under **1 ms** returns `ErrBadEvent`) |

The fields go out in the order `id`, `event`, `retry`, `data`, flushed at once. The value is one line of JSON, so it is one `data:` field. It is encoded with the field names of [`Options.Naming`](../reference/app.md#options) by the encoder compiled for `T` at Registration. An event allocates nothing, where a `json.Marshal` and a `string` of its result cost about 4 allocations an event and twice the time.

### Text events

A stream of text is an `Events[string]`. Each event's data is the string as written, not as JSON: a line of a log goes out as `data: connected`, and the client reads `e.data` as that text.

- A line break in the string (LF, CRLF or CR) starts a further `data:` field. The browser joins them again with `\n`, so a rendered fragment of several lines reads back whole.
- Only a `T` of exactly `string` is text. A named string type is a `T` like any other, written as JSON.
- There is no second type for text of your own. Data that is already JSON is a `T` whose `MarshalJSON` returns it.

### What `T` may be

A `T` that cannot be JSON is refused at Registration. These panic at the route's line:

- a channel or a function in `T`
- `Events[[]byte]`, because bytes would go out as base64 (send text as an `Events[string]`)
- an `Events` of a response type such as `Events[bites.Text]`

The API document states `T`'s schema for every event. In the [API document](./openapi.md) the response is `text/event-stream` with an `x-itemSchema` that gives one event, whose `data` is JSON of `T`'s schema (a plain string for an `Events[string]`).

### What an `Events` is

An `Events` is a `Stream` that is live, has the content type `text/event-stream`, and `Cache-Control: no-cache` unless its `Header` says otherwise. It always answers 200.

- The function returns `nil` to end the response cleanly.
- Use `Header` and `Cookies` on the `Events` value to add headers and cookies to the head. A status other than 200 needs a `Stream`.
- A name or an ID with a line break, or a negative or sub-millisecond `Retry`, fails with [`ErrBadEvent`](../reference/responses.md#errbadevent) and sends nothing.
- A value JSON cannot hold, a NaN, fails with the encoder's error and sends nothing.
- The sender is safe to use from several goroutines, each event written whole.

### Keeping an idle stream open

Send a comment now and then, so a proxy does not close an idle stream. [`EventSender.Comment`](../reference/responses.md#eventsendercomment) writes a line the browser ignores, and flushes. It is on the typed sender too, because a proxy closes an idle typed stream as readily as any other.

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

Return [`Topics.Events`](../reference/realtime.md#realtimetopicsevents)`(key)` from a route that streams the messages of a room, a user or an order. It is the same family its WebSockets subscribe to.

The stream gets, as one event of JSON each, every message a Socket of that key gets. It does so on every instance when the family's Broker carries it. See [WebSockets](./websockets.md#streaming-a-topic-as-server-sent-events).

<!-- compiles: decls -->
```go
var watchers = realtime.NewTopics("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[Tick]{})

func watch(ctx context.Context, in Feed) (bites.Events[Tick], error) {
	return watchers.Events(in.Room)
}
```

It is held to what a Socket is held to, so a hand-written loop does not have to remember it:

- The comment `open` is sent at once, so `EventSource` fires its open event.
- Each message is encoded once for every reader of the key on the instance.
- The queue is at most `Limits.SendQueue` bytes a reader. A reader that falls behind it is sent the family's `GapNotice`, then a comment that says why, and its stream ends with a Warn in the log. A client never loses messages in silence.
- All readers and sockets share `Limits.SendBudget`, **64 MiB** by default. When it is full, the one holding the most is ended the same way.
- A keep-alive comment goes out every `Limits.HeartbeatInterval`.

An empty key, or one the Broker does not carry, is an error the handler returns as its answer, before the stream opens.

### Ending a stream at sign-out

**Warning:** a sign-out ends no event stream. The user is checked once, when the stream opens. [`RevokeOwner`](../reference/security.md#sessionsessionsrevokeowner) and [`SocketOwners.Close`](../reference/realtime.md#realtimesocketownersclose) close WebSockets only. A stream of a private key keeps sending that key's messages to a user who was signed out or disabled, and to one whose token expired, until the client leaves.

To end it, wrap the `Run` that `Topics.Events` returned with a context your code cancels:

<!-- compiles: decls -->
```go
type Reader struct {
	ID      int64
	Expires time.Time // when the credential expires
}

type SignedOut struct{}

type Inboxes struct {
	mail     *realtime.Topics[Tick]
	signouts *realtime.Topics[SignedOut]
}

func NewInboxes(b realtime.Broker) *Inboxes {
	return &Inboxes{
		mail: realtime.NewTopics("mail.", b, realtime.TopicsOptions[Tick]{}),
		signouts: realtime.NewTopics("signedout.", b, realtime.TopicsOptions[SignedOut]{
			GapNotice: func(string) SignedOut { return SignedOut{} }, // a sign-out may have been lost: end the streams, and they reconnect
		}),
	}
}

func (x *Inboxes) Watch(ctx context.Context, in struct{ Me Reader }) (bites.Events[Tick], error) {
	owner := strconv.FormatInt(in.Me.ID, 10)
	events, err := x.mail.Events(owner)
	if err != nil {
		return events, err
	}
	run := events.Run
	events.Run = func(ctx context.Context, e bites.EventSender[Tick]) error {
		ctx, cancel := context.WithDeadline(ctx, in.Me.Expires)
		defer cancel()
		stop, err := x.signouts.Listen(owner, func(SignedOut) { cancel() })
		if err != nil {
			return err
		}
		defer stop()
		return run(ctx, e)
	}
	return events, nil
}

// SignOut ends the user's streams on every instance. Call it after RevokeOwner.
func (x *Inboxes) SignOut(owner string) error { return x.signouts.Publish(owner, SignedOut{}) }
```

- The browser's `EventSource` reconnects once the stream ends, and your `User` Provider answers 401. A status other than 200 stops it.
- Disable the user before you publish. A stream that opens while you publish can be missed, for the length of one request.
- A message queued before the cancel may still be sent.

## Streaming a large export

A [`Stream`](../reference/responses.md#stream) carries a content type, a status, headers, cookies and a function that writes bytes to a [`StreamWriter`](../reference/responses.md#streamwriter).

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

`Attachment` makes the stream a download saved under that name, quoted and encoded for a name outside ASCII. See [Files](./files.md#sending-a-file-as-a-download).

| Field | Rule |
|---|---|
| `Status` | **200** when zero. Must be a status that has a body: 200 to 599 except 204 and 304. |
| `ContentType` | Required, as a `Bytes`' is, in `type/subtype` form. An empty one, or one that is not, is a 500 at the first answer, logged with the route, so a stream never goes out with a type nobody chose. |
| `Header` | A `Content-Type` in it is a 500 as well, because `ContentType` is the one place for it. |

The `StreamWriter` is an `io.Writer` with `WriteString`, `ReadFrom` and `Flush`, and it is safe for concurrent use. Writes are buffered up to **64 KiB** and sent as one chunk when the buffer fills, on `Flush`, and when the function returns.

### Before the first byte

Nothing is sent before the first chunk, not even the headers, so an error before it is an ordinary answer. If the function returns an error or panics before the first byte, the client gets the usual problem+json or 500.

A function that waits a long time for its first event calls `Flush` to open the response. A browser's `EventSource` is not open until then.

### After the first byte

The status cannot change, and an error closes the connection.

- A function that returns an error, or panics, once bytes have gone out ends the connection with no terminating chunk. A client sees a cut stream and never mistakes it for a complete one.
- The error is logged unless it is the context's cancellation or a failed write.
- A function that returns `nil` ends the response with the terminating chunk, and the connection serves its next request.
- An HTTP/1.0 client gets no chunking, and the body ends when the connection does.

## Ending streams when the client leaves or the server stops

The function's context is cancelled when the client leaves. The cancellation is armed when the function first looks at `ctx.Done()`. A function that never looks finds out from its next write failing, so return when a write returns an error.

[`Shutdown`](../reference/app.md#applistenandserve) cancels the context of a live stream with the cause [`ErrServerClosed`](../reference/app.md#errserverclosed). It waits for a plain one.

- An event stream never ends by itself, so waiting for it would spend the whole Shutdown deadline on every deploy.
- A download of 2 GB must not be cut at the first signal.
- An `Events` is live by construction. A `Stream` is plain unless it sets `Live: true`, as an NDJSON feed that has no end of its own does.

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
					if errors.Is(bites.Cause(ctx), bites.ErrServerClosed) {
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

At Shutdown an `Events` response ends with its terminating chunk (`EventSource` reconnects either way). A live `Stream` ends without its terminating chunk, whatever the function returns, so a client cannot mistake a cut feed for a complete one.

## Giving back what the handler took

Take a limit in the handler and give it back in `Done`.

A per-person "one export at a time" turn is best taken in the handler, so a second request is an ordinary 429 before any byte. But the handler cannot tell a GET from a HEAD, and `Write` runs after the handler returns and not at all for a HEAD.

`Done` is a field of `Stream` and `Events`. The engine calls it exactly once when the response is over, so the release has one place:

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

`Done` runs once for every way the response can end:

- the function returned (nil, an error, a panic, a write that failed because the client left, a Shutdown cut)
- in place of the function, when it never runs: a HEAD, a nil `Write` or `Run`, a status without a body, or a middleware that replaced the answer, returned an error or panicked after the handler
- a `Stream` the handler returned together with an error

It runs on the connection's goroutine after the last byte, never at the same time as the function. A panic in it is recovered and logged.

A handler that takes something and then returns an error alone, without a `Stream`, gives it back itself, since no `Done` was returned. `Done` follows the function's return: a function that never returns holds what the handler took, so end it on its context.

## Slow clients and write deadlines

Every chunk of at most 64 KiB has the write timeout, so a client that stops reading cannot hold the connection for ever. The engine arms the deadline before each chunk (**30 seconds** by default, see [limits](./limits.md#timeouts)). Only the total duration of the response is lifted.

A write that fails because the client left or was too slow fails every later write too. The connection is closed when the function returns. Return the error from the failed `Send` or `Write`, as the examples above do.

The deadline alone does not stop a slow reader of small events, because the kernel's socket buffer absorbs thousands of them first. When a stream starts, the engine also limits the unsent bytes the kernel holds on that socket to **16 KiB**. That fell the backlog of a client that never reads from 4,132 KiB to 117 KiB (measured in `docs/research/decisions-bodies/` at 4d6702c, section R3).

A writer kept past the function fails with [`ErrStreamClosed`](../reference/responses.md#errstreamclosed) and touches nothing. A goroutine that outlives the function and keeps writing, or sending, gets that error and cannot reach the next request on the connection. A function that starts goroutines to write must wait for them before it returns.

## What a stream cannot do

A stream is the whole return type, and some things that work for a value do not work for it.

- The status and headers are fixed before the first byte. They cannot be set late.
- It is not compressed. [`Options.Compression`](./deploying.md#compressing-responses) compresses a finished body and applies to values only.
- A middleware sees it as `Streaming()` true with `Size()` 0. It can add headers and change the status before the head goes out, and cannot see or wrap the body ([middleware](./middleware.md#what-a-middleware-cannot-see)). A middleware that replaces it with a fresh `Response` means the function never runs.
- The [access log](./first-party-middleware.md#logging-each-request) records the head when the stream starts, not its end.
- A [`Timeout`](./first-party-middleware.md#cutting-off-a-slow-handler) bounds the time to produce the stream and not its life. End a stream by a time with its own timer.
- A HEAD request gets the head and no body, and the function does not run. Its `Done` does ([above](#giving-back-what-the-handler-took)).

### Refused at Registration

Three mistakes are refused for every stream:

- a pointer (`*Stream`, `*Events[T]`), because a stream is returned by value
- a stream as the `Body` of a wrapper such as `OK[Events[T]]`, because its status and headers are its own
- a HEAD route that returns a stream

An `Events` adds the refusals of its `T`, [above](#sending-typed-events).

```text
GET /x: the handler returns *Stream; a stream is returned by value, because its function and its writer live for one response
	registered at main.go:20
```

### Refused at the first request

These are a 500, logged, because the value is not known until the request:

- a nil `Write` on a `Stream`, or a nil `Run` on an `Events`
- a `ContentType` that is empty or not `type/subtype` on a `Stream`
- a `Status` outside 200 to 599, or 204 or 304

## Cost

A stream costs **4 allocations** and each write costs none. That is a plain request's 2 plus the writer and the runner that carries the function.

- An `Events` event of up to **512 B**, its data encoded, allocates nothing. The runner of an `Events` carries that 512-byte buffer.
- A larger event grows the stream's buffer once and keeps it up to 64 KiB.
- A publish to the readers of a topic costs **1 allocation**, the event, built once and shared, for one reader or ten.
