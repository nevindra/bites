# bitetest

**The package that runs an App over in-memory connections and a clock that moves only when told to, so a request, a 400, a timeout or a client that leaves is a test with no port.**

**Guide:** [testing](../guide/testing.md) · **Design:** [testing](../design/testing.md)

`github.com/nevindra/bites/bitetest` serves a `bites.App` over memory. Nothing is skipped between the bytes and the handler: the request goes through the engine's reader and parser, the router, the decoding and the writer exactly as a socket's would, minus the kernel ([ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)). What it cannot simulate is the kernel: a reset connection, a partial write and a full socket buffer are covered by the engine's own loopback tests. The names here carry the `bitetest.` prefix in their headings because they live in another package.

Registration mistakes are a matter for this package only as far as `New` is concerned: it runs [`App.Check`](./app.md#appcheck) and fails the test with every mistake it returns, each with the file and line of its route, so a test that only calls `New` proves the app registers. A mistake that depends only on its own call (a nil handler, a zero `Policy`) panics at that call instead, with a [`*bites.RegistrationError`](./app.md#registrationerror).

<!-- compiles: decls -->

```go
type EchoIn struct {
	Name string `query:"name"`
}

func echo(ctx context.Context, in EchoIn) (bites.Text, error) {
	return bites.Text{Body: "hello " + in.Name}, nil
}

func TestEcho(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})
	app.Public().Get("/echo", echo)
	c := bitetest.New(t, app)

	if got := c.Get("/echo?name=ada").Expect(200).Text(); got != "hello ada" {
		t.Fatalf("got %q", got)
	}
	c.Get("/echo").ExpectInvalid("query.name")
}
```

Guide: [testing](../guide/testing.md). Decision: [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md).

## Starting an app

### `bitetest.New`

```go
func New(t testing.TB, app *bites.App) *Client
```

New runs the app's `Check` and fails `t` with every mistake it returns, starts the app's Components, serves `app` on an in-memory listener and stops it when the test ends (it registers with `t.Cleanup` a function that does what `Client.Close` does and then lets go of the App, since `testing` keeps a finished parallel test's cleanups until its parent test ends). Before it returns it waits, on real time, until every Component with a `Ready` answers true, which is when `/readyz` answers 200 and a deployment starts to send traffic ([ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)): a socket that joins right after `New` meets a broker that is listening, and a test of a cache does not read it cold. A Component still not ready when the wait ends (`BITETEST_WAIT`, or two seconds when that is longer) is named in the test's log and the test goes on, as the app does: it serves while its `Ready` returns false and `/readyz` answers 503, which a test of that answer relies on (`bitetest.New: *notify.Broker not ready after 2s: the test goes on, ...`). It returns the [`Client`](#bitetestclient) a test sends requests with, bound to `t`. The app's clock is the one its connections measure their deadlines on, so give the App a Clock with `bites.Options.Clock` to control them. The app's server is built before `New` returns, so a Registration mistake fails the test there, and a `Shutdown` called right after `New` stops a server that is serving rather than finding none. An App that was not given a logger with `bites.Options.Logger` logs into `t.Log`, as text with no time stamp, instead of to the process's default logger: a handler's error and a recovered panic then show only when the test fails or runs with `-v`, and the start-up records (`bites: settings`, `bites: listening`, the warning that `Options.Hosts` is nil) only with `-v`. An App given a logger keeps it, and a line logged after `Close` is dropped, so nothing reaches `t` once the test is over. When it installed that log, the test also fails at its end for each framework mistake the app logged, unless [`ExpectMistake`](#bitetestclientexpectmistake) covers it. A Component whose start fails fails the test with its error; the cleanup stops the Components with a context already done and waits for them ([ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)). A failure to dial fails the test, and once the app was shut down the message says so and names `Options.ShutdownDelay`.

An App that is already served, by `New` or [`Listen`](#bitetestlisten), is served beside the first: one app, one state and one log, the first one's, and the end of the first one's test stops it. So the second `Client` cannot [`ExpectMistake`](#bitetestclientexpectmistake). An App that has stopped is not served again: the test fails and says to build one for each test.

**The contract check:** every answer a Client reads from a route the API document describes is held to that document, and one that is not fails the test, naming the route, the status, the JSON path, what was expected and what came ([ADR 0126](../adr/0126-bitetest-holds-every-answer-to-the-api-document.md)). There is nothing to turn on; [`WithoutContractCheck`](#bitetestclientwithoutcontractcheck) turns it off.

| Held | Rule |
| --- | --- |
| Status | a status the operation lists. A status of **400 or more** that it does not list is held to its `default` response. An unlisted **2xx** passes when the listed success body is not JSON, since a `Stream`, `Bytes` or `File` states its own status. A **304** to a conditional request passes. |
| Headers | a header the response requires (`Location` of a `Created`, say) is there, and each listed header matches its schema |
| Body | a media type the response lists; a `+json` type is held to the `application/json` entry, `application/problem+json` excepted. An error body a protocol fixes passes once [`ErrorBody`](./openapi.md#errorbody) states it. A JSON body is validated against its schema: required members, types, `enum`, `format`, bounds, lengths, `pattern`, `oneOf`, `anyOf`, `allOf`, `additionalProperties`. A `gzip` body is decoded first; another coding is logged and not checked. |
| Events | the `data` of each event of an `Events[T]`, when every variant states a schema |

Not checked: a route the document does not list (an `Undocumented`, static or mounted route, an unmatched path), a `HEAD` body, WebSocket frames, and answers read with `ReadResponse` or over `Conn`. It runs in the test only, so the app pays nothing for it. An app whose document cannot be built logs why once and is not checked.

### `bitetest.Listen`

```go
func Listen(t testing.TB, app *bites.App) string
```

Listen serves `app` on a TCP port of `127.0.0.1` and returns its URL, such as `http://127.0.0.1:54321`, with no trailing slash. It is for what a `Client` cannot be: a browser, a generated client, an `http.Client` with a cookie jar, a webhook sender, a WebSocket library (with `ws` for `http`). [`New`](#bitetestnew) is the default: its `Client` holds every answer to the API document and can move a fake `Clock`, and `Listen` does neither.

As `New` does, it runs `app.Check` and fails `t` with every mistake, starts the Components and waits until they are ready, writes the log of an app with no `Options.Logger` into `t.Log`, fails `t` at its end for a framework mistake the app logged, and stops the app when the test ends.

| Rule | |
| --- | --- |
| Stopping | at once, with no drain: keep-alive connections, event streams and WebSockets are closed |
| Ports | each call has its own, so parallel tests do not meet |
| `Options.Clock` | refused: a connection's deadlines are instants of the app's clock, which a real socket reads on the machine's, so no request would be answered |
| `Options.Hosts` | when set, it must list `127.0.0.1`, or the answer is a 421 |
| An app already served | served beside the first, as under `New` |
| An app that has stopped | the test fails: build one for each test |
| A port that cannot be listened on | the test fails with the error |

A `Secure` cookie reaches Go's `http.Client` with a cookie jar over this URL, since a jar treats the loopback address as secure.

### `bitetest.Key`

```go
func Key() bites.Key
```

Key is a fixed key for a test's sessions, signer and sealer: the same 32 bytes on every call and in every process, so a cookie or a signed link made by one test is read by another App given the same Key, and never the zero key `bites` refuses. It is a test's key: an application that gave it to a production App would sign with a key anyone can read.

```go
sessions := session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{bitetest.Key()}})
```

## The client

### `bitetest.Client`

```go
type Client struct {
	// Has unexported fields.
}
```

Client is a browser of the App `New` started, bound to the test that made it. It keeps the cookies the app sets and sends them back with the next request, sends the header fields given to `WithHeader` on every request, can follow redirects (`Request.Follow`), and fails the test, with what it expected and what came, when a request cannot be sent or an `Expect` does not hold. A `Client` may be used from several goroutines. A failure is `Fatalf`, which ends only the goroutine that made the call: start a goroutine of the test's own with `wg.Go`, or `defer wg.Done()` in one started with `go` ([testing](../guide/testing.md#sending-from-several-goroutines)). `New` makes the first one; [`WithHeader`](#bitetestclientwithheader), [`Fresh`](#bitetestclientfresh), [`For`](#bitetestclientfor) and [`ActingAs`](#bitetestclientactingas) make others. It sends `Sec-Fetch-Site: same-origin` unless told otherwise, as a page's own fetch does, so a CSRF check is met as a browser meets it.

### `bitetest.Client.Get`

```go
func (c *Client) Get(target string) *Response
```

Get sends a GET for `target`, a path and a query (`"/users/7?expand=true"`). It is [`Do`](#bitetestclientdo) with a `Request` of that method.

### `bitetest.Client.Delete`

```go
func (c *Client) Delete(target string) *Response
```

Delete sends a DELETE for `target`.

### `bitetest.Client.Head`

```go
func (c *Client) Head(target string) *Response
```

Head sends a HEAD for `target`; the response has no body.

### `bitetest.Client.Post`

```go
func (c *Client) Post(target string, body any) *Response
```

Post sends `body` as JSON, written as the app writes JSON ([`Request.JSON`](#bitetestrequest)): the route's own `Body` type, with no `json` tags, arrives under the wire names the route reads. A nil `body` sends none. A `string` or a `[]byte` is refused with a failure that says it would be sent as a JSON string; send the bytes themselves with `Do` and a `Request`'s `Body`.

```go
created := c.Post("/notes", NoteBody{Title: "milk"}).Expect(201).JSON[Note]()
```

### `bitetest.Client.Put`

```go
func (c *Client) Put(target string, body any) *Response
```

Put sends a PUT for `target` with `body` written as JSON, as [`Post`](#bitetestclientpost) does.

### `bitetest.Client.Patch`

```go
func (c *Client) Patch(target string, body any) *Response
```

Patch sends a PATCH for `target` with `body` written as JSON, as [`Post`](#bitetestclientpost) does.

### `bitetest.Client.PostForm`

```go
func (c *Client) PostForm(target string, f Form) *Response
```

PostForm sends a POST with `f` as the form body: `application/x-www-form-urlencoded`, or `multipart/form-data` when `f` holds a file. The keys of `f` are the wire names the route reads.

```go
c.PostForm("/files", bitetest.Form{"title": "dot", "file": bitetest.File("x.png", png)})
```

### `bitetest.Client.Do`

```go
func (c *Client) Do(r Request) *Response
```

Do sends `r` on a new connection, reads one response and closes the connection. It is the primitive the other methods are built on: use it for what they cannot say (a `Header` of the request's own, a `Body` that is not JSON, `Follow`, `Remote`). It adds the Client's header fields and the cookies the Client holds for the request, keeps what the answer sets, and with `r.Follow` follows the redirects. A response that does not arrive in five real seconds (or the wait [`WaitEnv`](#bitetestwaitenv) sets) fails the test. The response is read while the request is written, so an answer the app gives before it has read the whole body (a 413 for a body over `MaxBody`, a 401 from a middleware) is returned as any other. A request whose `Method` is `HEAD` is read as a head with no body. A request after the app was shut down (`Shutdown` with no `Options.ShutdownDelay`, or `Close`) fails the test with a message that says the app stopped accepting and names `Options.ShutdownDelay`, as do `Conn`, `Events` and `Dial`. The jar works as a browser's at `https://test` does:

- A cookie is for the host that set it (a `Host` header on the Request is another host), or for the host and its subdomains when it has a `Domain` that covers the host; its `Path` is the attribute's or the directory of the request.
- `Max-Age` wins over `Expires`; a `Max-Age` of zero or under, or an `Expires` in the past, deletes the cookie. Both are judged on the app's `Clock`, so advancing the `Clock` expires a cookie in the Client.
- A `Secure` cookie is stored and sent. The longest path is sent first.
- A `Cookie` field in `r.Header` is sent as given, and the Client adds its cookies of other names.
- The Client's `Sec-Fetch-Site: same-origin` is sent too unless `r.Header` sets that field, so a request given only an `Origin` still passes a CSRF check as same-origin (see `Request`).

A `Set-Cookie` a browser would refuse fails the test with the line and the reason: a `Domain` that does not cover the host, a `__Host-` cookie that is not `Secure` with `Path=/` and no `Domain`, a `__Secure-` cookie that is not `Secure`, a `Max-Age` or `Expires` it cannot read. A redirect with no `Location`, one to another host, and a chain over ten fail it too, the last with the chain (`302 /a, 302 /b, ...`).

```go
c.Do(bitetest.Request{Method: "POST", Target: "/sign-in", JSON: creds}).Expect(200)
page := c.Do(bitetest.Request{Method: "GET", Target: "/old", Follow: true})
// page.Redirects[0].Get("Location") == "/new"
```

### `bitetest.Client.WithHeader`

```go
func (c *Client) WithHeader(name, value string) *Client
```

WithHeader returns a Client that sends the header field `name` with `value` on every request, and shares this Client's cookies and test. A `Request`'s own `Header` wins over it. An empty `value` removes the field, including the `Sec-Fetch-Site: same-origin` every Client starts with: `WithHeader("Sec-Fetch-Site", "cross-site")` is the request of another site's page and `WithHeader("Sec-Fetch-Site", "")` is a request that sends none, as a script does. The Client it was called on is not changed.

```go
api := c.WithHeader("Authorization", "Bearer "+token)
api.Get("/me").Expect(200)
```

### `bitetest.Client.Fresh`

```go
func (c *Client) Fresh() *Client
```

Fresh returns another Client on the same app with no cookies and none of the header fields given to `WithHeader`: another browser, which is how a test says that a second user, or a signed-out visitor, sends the same request. It sends `Sec-Fetch-Site: same-origin` as `New`'s Client does.

### `bitetest.Client.For`

```go
func (c *Client) For(t testing.TB) *Client
```

For returns this Client bound to `t`, a subtest: the same cookies and header fields, with every failure reported on `t` instead of the test that made it. A subtest that used the Client of its parent would fail the parent when it should fail itself.

```go
t.Run("a note is created", func(t *testing.T) {
	c := c.For(t)
	c.Post("/notes", body).Expect(201)
})
```

### `bitetest.Client.WithoutContractCheck`

```go
func (c *Client) WithoutContractCheck() *Client
```

WithoutContractCheck returns a Client that does not hold answers to the app's API document (see [`New`](#bitetestnew)), and shares this Client's cookies, header fields and test. The Clients made from it (`WithHeader`, `Fresh`, `For`, `ActingAs`) do not check either. Use it where a test provokes an answer the document does not describe on purpose, such as a middleware that rewrites a body or a status the route does not state. An error body a protocol fixes needs no opt-out: state it on the route with [`ErrorBody`](./openapi.md#errorbody). The Client it was called on still checks.

```go
c.WithoutContractCheck().Get("/legacy").Expect(299)
```

### `bitetest.Client.ExpectMistake`

```go
func (c *Client) ExpectMistake(contains string)
```

ExpectMistake says the test provokes a framework mistake on purpose. A mistake is a line the app logs at Error with `mistake=true` (a `OneOf` with no variant chosen, a `Bytes` with a content type that is not `type/subtype`, a `Created` with an empty `Location`, a `Stream` with no `Write`, an `InvalidAt` location the route's Input does not have, an `Invalid` whose pointer is not into the Input) or the panic of a handler with a `*bites.LinkError` from `Route.URL`. Each was a 500, or a 201 without its `Location`, after the handler had already written, so a client that retries repeats the write. A test fails when it ends for each such line that no `ExpectMistake` covers, with the line, and for each `ExpectMistake` whose text no logged mistake contains. The call may come before or after the request. It is for an app that has no logger of its own: with `bites.Options.Logger` set, bitetest does not read the log, and the call fails the test saying so.

```go
c.ExpectMistake("with no variant chosen")
c.Get("/v").Expect(500)
```

Guide: [testing](../guide/testing.md#what-the-app-logs). Decision: [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md).

### `bitetest.Client.Shutdown`

```go
func (c *Client) Shutdown()
```

Shutdown drains the app as a SIGTERM does: readiness fails, `Options.ShutdownDelay` passes on the app's clock, the listener closes, the requests in flight finish, the open WebSockets get a close 1001 and the Components stop in reverse. It returns once the drain is over, and fails the test when the drain returns an error or lasts longer than the real-time wait. A test that sends requests during `Options.ShutdownDelay` calls it on its own goroutine and moves the `Clock` ([testing](../guide/testing.md#testing-shutdown)).

### `bitetest.Client.Close`

```go
func (c *Client) Close()
```

Close stops the server and closes every connection at once, without a drain. `New` calls it when the test ends, so a test calls it only to stop early; a second call, such as the cleanup's after the test called it, does nothing.

### `bitetest.Client.WaitEnded`

```go
func (c *Client) WaitEnded()
```

WaitEnded returns once every request the server has received whole has ended, which is when the End of its Observers has run ([ADR 0051](../adr/0051-a-request-is-observed-when-it-starts-and-when-it-has-really-ended.md)). `Do` returns when the answer is read, and End runs after the last byte, so a test that looks at what an Observer recorded (an access record, a counter) calls `WaitEnded` first. It neither sleeps nor polls: it waits on the connections, and a connection reads its next request only after End ([ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)). A request being handled, a stream still sending and a client that left mid-handler are waited for; a WebSocket is settled once its upgrade has been answered, since End runs at the 101, not when the socket closes; a request the client has only partly sent is not waited for. If the requests do not end in five real seconds (or the wait [`WaitEnv`](#bitetestwaitenv) sets), for a handler held on the fake `Clock` for example, it fails the test.

```go
c.Get("/users/1")
c.WaitEnded()
// the access record, the counter, the span: all written
```

### `bitetest.Client.Conn`

```go
func (c *Client) Conn(remote string) net.Conn
```

Conn opens a raw connection to the server as the client at `remote` (`"203.0.113.9:4000"`), for a test that writes its own bytes: a pipelined request, a request that is not valid HTTP, a client that leaves, a slow head. The address is what a middleware sees as `Request.RemoteAddr`. The caller closes the connection. It is the one door below `Do`; a request a `Request` can say is sent with `Do`.

### `bitetest.Client.ReadResponse`

```go
func (c *Client) ReadResponse(conn net.Conn, head bool) *Response
```

ReadResponse reads one response from `conn`, a connection from `Conn`. `head` says the request was HEAD, so the body is not read. A response that does not arrive in five real seconds (or the wait [`WaitEnv`](#bitetestwaitenv) sets) fails the test.

### `bitetest.Client.Cookies`

```go
func (c *Client) Cookies() []Cookie
```

Cookies returns the cookies the Client holds now, those that have not expired on the app's clock, in the order they were first set. A test asserts on what the app set or deleted with it.

### `bitetest.Client.Cookie`

```go
func (c *Client) Cookie(name string) (Cookie, bool)
```

Cookie returns the cookie called `name` and whether the Client holds one. When two have the name, for different paths, it is the one set first.

### `bitetest.Cookie`

```go
type Cookie struct {
	Name, Value      string
	Domain           string
	HostOnly         bool
	Path             string
	Expires          time.Time
	Secure, HttpOnly bool
}
```

Cookie is a cookie a Client keeps. `Domain` is the host that set it, or its `Domain` attribute, and `HostOnly` says it had none. `Expires` is the zero time for a cookie with neither `Max-Age` nor `Expires`.

### `bitetest.Client.ActingAs`

```go
func (c *Client) ActingAs[T any](sessions *session.Sessions[T], value T) *Client
```

ActingAs returns a Client that is signed in as `value`, with no sign-in request. It makes the cookie a sign-in handler's `Set` of `value` on `sessions` makes, so the cookie is sealed with the app's keys and a `SessionStore` holds a real row; the app then opens it with the Providers `NewSessions` registered, and every Provider, Policy and middleware runs on it. A route whose Policy refuses that user answers 403, and one that needs a user the Provider cannot find answers as it does for a deleted one. It skips the sign-in and nothing after it.

- The result is another browser of `c`'s app, with `c`'s header fields and a copy of `c`'s cookies plus this session cookie (replacing any cookie of the same name). `c` keeps its own cookies untouched, so one test holds a signed-out Client and the Clients of several users, and chaining `c.ActingAs(users, u).ActingAs(ops, op)` gives a Client signed in to both sessions. Call `c.Fresh().ActingAs(...)` for a browser with no earlier cookies.
- `value` is what the sign-in handler saves (`Login{UserID: 7}`).
- `sessions` must be the `Sessions` the app loads, or made with the same `Keys`, `Cookie` name and `Store`: with others the cookie does not open and the Client is a signed-out browser.
- The cookie is as old as the app's clock says, so advancing the `Clock` past the session's `MaxAge` signs it out.
- It panics outside a test binary, and fails the test when `sessions` is nil or the cookie cannot be made (over 4096 bytes, the Store's error).
- A Bearer token or an API key is not a session: send one the app's own code minted, with `WithHeader` or in `Request.Header`.

```go
ada := c.ActingAs(sessions, Login{UserID: 1})
bob := c.ActingAs(sessions, Login{UserID: 2})
ada.Get("/admin").Expect(200)
bob.Get("/admin").Expect(403)
```

## Requests and responses

### `bitetest.Request`

```go
type Request struct {
	Method string
	Target string
	Header map[string][]string
	Body   []byte
	JSON   any
	Form   any
	// Remote is the client address the server sees; "203.0.113.9:4000" if empty.
	Remote string
	// Follow makes Client.Do follow redirects, up to ten.
	Follow bool
}
```

Request is one request to send with [`Client.Do`](#bitetestclientdo).

- `Method` and `Target` make the request line (`GET /users/42?expand=true`).
- `Header` gives the header fields in the shape `Response.Header` has: a name with several values is sent as that many lines (`{"Authorization": {"Bearer " + token}}`). `Host` is `test` unless `Header` gives it. An app with [`Options.Hosts`](./app.md#options) set answers `test` with a 421, as it would any unlisted host; send a listed one here or with `WithHeader("Host", ...)`. A field the Client sends on every request (`WithHeader`) is not sent twice: this one wins. Every Client sends `Sec-Fetch-Site: same-origin`, so to test a cross-site request set `Sec-Fetch-Site` here too (`"cross-site"`), or send it from `c.WithHeader("Sec-Fetch-Site", "")` to send none.
- `Body` is the request body as bytes: JSON that is deliberately broken, a literal `null`, anything that is not JSON. `Content-Length` is set from the body unless `Header` gives `Content-Length` or `Transfer-Encoding`.
- `JSON` is the request body as a Go value, usually the value of the route's `Body` field, written as a client of the app writes it: with the app's own codec and naming policy, as [`WS.Send`](#bitetestwssend) writes a message, so a struct with no `json` tags arrives under the route's wire names, an absent `Opt` is left out and a `Null` is written as the app writes it; a map is written with its keys sorted, nested maps included, and a tagged union by its variant. A struct held in an `any` (a value of a `map[string]any`, an element of a `[]any`) is written under Go's own field names (`Description`, not `description`), so a route refuses it as `body.items[0].Description: unknown field`: send the route's typed `Body` struct instead. `Content-Type` is `application/json` unless `Header` gives one. A nil `JSON` sends no body. A value the app's codec cannot write, a type with a channel or func field, fails the test with the reason and `send hand-written JSON in Body instead`, and so does a Body type of bites that is not a JSON value: a `Raw[T]` (give `in.Body.Value`), an `Upload` or a `BodyReader`.
- `Form` is the request body as a [`Form`](#bitetestform) (its keys are the wire names) or as the value of the route's `Form` field, written as a client of the app writes the form: each member under its form name (its `form:"name"` tag, or the app's naming policy), a list as repeated fields, an absent `Opt` left out. It is `application/x-www-form-urlencoded`, or `multipart/form-data` when the `Form` holds a file or the value's type has a file field. A file field of a route's value is never sent, since a `FormFile` holds no content a test can give: the test logs it, so send a `Form` with [`File`](#bitetestfile) values instead. `Content-Type` is set unless `Header` gives one.
- Give one of `Body`, `JSON` and `Form`: a Request with two fails the test (`bitetest: the Request to POST /orders has more than one of Body, JSON and Form: give JSON for a Go value written as the app writes JSON, Form for a form written as the route reads it, or Body for the bytes themselves, one of them`).
- `Remote` is the client address the server sees; `203.0.113.9:4000` when empty.
- `Follow` makes `Client.Do` follow the redirect it is answered with (301, 302, 303, 307, 308) as a browser does, up to ten, and answer the last response with the ones it followed in `Response.Redirects`. A 303, and a 301 or 302 to a POST, become a GET with no body; a 307 and a 308 keep the method and body. False answers the redirect itself.

### `bitetest.Form`

```go
type Form map[string]any
```

Form is the body of a form request: the field names a browser sends, which are the wire names the route reads, each with its value. A value is a string or anything that prints as one (a number, a bool, a `time.Time` as RFC 3339, a `fmt.Stringer`, an `encoding.TextMarshaler`); a slice sends the field once for each element, which is how a list field arrives; a nil value is left out, as an absent `Opt` is; a [`FileField`](#bitetestfilefield), or a slice of them, is a file. [`PostForm`](#bitetestclientpostform) sends it urlencoded, or as `multipart/form-data` when it holds a file. The fields are sent in the order of their names.

### `bitetest.FileField`

```go
type FileField struct {
	Name        string
	ContentType string
	Data        []byte
}
```

FileField is a file of a [`Form`](#bitetestform), made with [`File`](#bitetestfile). `Name` is the file name sent with it, `upload` when empty, since a file part needs one. `ContentType` is the media type the client declares for it, `application/octet-stream` when empty; bites checks the content, never this. `Data` is the file's bytes.

### `bitetest.File`

```go
func File(name string, data []byte) FileField
```

File is a file for a `Form`: `name` is the file name a browser sends and `data` its bytes. Set `ContentType` on the result to declare a media type.

```go
cover := bitetest.File("c.png", png)
cover.ContentType = "image/png"
c.PostForm("/listings", bitetest.Form{"title": "Flat", "cover": cover}).Expect(201)
```

### `bitetest.Response`

```go
type Response struct {
	Status int
	Header bites.Header
	Body   []byte
	// Redirects are the redirects a Client followed to reach this response, first to last.
	Redirects []*Response
}
```

Response is one response read back, bound to the test that sent the request. `Status` is the status code, `Header` holds the header fields with their names lower-cased, and `Body` is the body bytes (a chunked body is decoded). `Redirects` holds the responses of the redirects a [`Client`](#bitetestclient) followed to reach this one (`Request.Follow`), each with its status, `Location` and cookies, and is nil when none was followed. A Response made by hand has no test to fail and its `Expect` methods and `JSON` panic.

### `bitetest.Response.Expect`

```go
func (r *Response) Expect(status int) *Response
```

Expect fails the test unless the status is `status`, naming the request, the status it got, the header and the body, and returns `r`, so a check chains onto the next. For a 500, the failure (of `Expect` and `ExpectInvalid`) ends with the `panic=` value the app logged while the request ran, when there was one and the App logs into the test.

```go
got := c.Get("/users/7").Expect(200).JSON[User]()
```

### `bitetest.Response.ExpectInvalid`

```go
func (r *Response) ExpectInvalid(locations ...string) *Response
```

ExpectInvalid fails the test unless the answer is a 400 problem+json whose `errors` name every one of `locations`, each as the wire location the field reads from (`"body.title"`, `"query.limit"`, `"path.id"`, `"header.x-token"`): the answer a client sees for an Input that does not hold ([ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)). It reads the errors' `location` and does not match the text, so a reworded message does not break it. Other locations in the answer are allowed; with none given it requires only the 400. It returns `r`.

```go
c.Post("/notes", NoteBody{}).ExpectInvalid("body.title")
```

### `bitetest.Response.ExpectHeader`

```go
func (r *Response) ExpectHeader(name, value string) *Response
```

ExpectHeader fails the test unless the header field `name`, by any case, has `value` as its first value; an empty `value` requires the field to be absent or empty. It returns `r`.

### `bitetest.Response.JSON`

```go
func (r *Response) JSON[T any]() T
```

JSON decodes the body of `r` as a `T` and returns it, as a client of the app reads it: with the app's own codec and naming policy ([ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)), so an answer fills the handler's own output type, an `Opt`, a `Null`, a `Date` and a tagged union included (`created_at` fills `CreatedAt` under `SnakeCase`, a union's variant is chosen by its discriminator). The read is lenient where a request is strict: a member `T` has no field for is skipped, and a member the answer left out leaves its field zero, even one a request would require. A member of the wrong type, or a body that is not JSON, fails the test with the status, the type, the error and the body. For a type the app's codec has no plan for (`map[string]any`, `any`, a type with a channel field) the body is read with `encoding/json/v2` instead, matching a member to a field ignoring case, underscores and dashes. It does not look at the status: `Expect` it first, since a problem+json answer decoded as a success type gives the fields it shares and zero for the rest. A test of the exact wire names compares `Text`.

```go
got := c.Get("/users/7").Expect(200).JSON[User]()
```

### `bitetest.Response.Text`

```go
func (r *Response) Text() string
```

Text is the body as a string.

### `bitetest.Response.Get`

```go
func (r *Response) Get(name string) string
```

Get returns the first value of a header, by any case of its name, or the empty string when there is none.

## The WebSocket client

A WebSocket route is tested by dialling it over the same in-memory connections ([ADR 0074](../adr/0074-the-bitetest-websocket-client-reads-on-its-own-goroutine-and-times-out-in-real-time.md)). Every method fails the test rather than returning an error, except `TryDial` and `TryRead`, which return what a test about a refusal or a close needs.

### `bitetest.Client.Dial`

```go
func (c *Client) Dial(target string) *WS
```

Dial opens a WebSocket to `target`, a path and a query, with the Client's cookies and header fields (`WithHeader` gives an `Origin` or a credential), and requires the 101; it fails the test, printing the answer, otherwise. It also checks the `Sec-WebSocket-Accept` the server sent.

### `bitetest.Client.TryDial`

```go
func (c *Client) TryDial(target string) (*WS, *Response)
```

TryDial sends the handshake and returns the WebSocket when the server answered 101, or a nil WebSocket and the answer (a 400 naming a field, a 401 from a Provider, a 403 for an origin, a 404, a 405, a 426) when it did not.

### `bitetest.WS`

```go
type WS struct {
	// Response is the 101 the server answered.
	Response *Response
	// Has unexported fields.
}
```

WS is a WebSocket client after a successful handshake. One goroutine reads from the moment it is dialled and keeps what the test has not read, without a bound, so the server's writes never wait on the test; it answers each ping with a pong of the same payload before delivering the ping, unless `NoAutoPong` was called. Because it reads eagerly it cannot show a slow reader, and it sends only well-formed frames: the tests of [ADR 0037](../adr/0037-a-slow-reader-is-closed-not-buffered-forever.md) and of protocol errors use `Client.Conn` and bytes. The Send methods and `Close` may be called from several goroutines; the Read methods are for the test's goroutine.

### `bitetest.WS.NoAutoPong`

```go
func (w *WS) NoAutoPong()
```

NoAutoPong stops the client answering the server's pings, for the test of the missed pong: call it right after `Dial`, before the clock moves.

### `bitetest.WS.ReadTimeout`

```go
func (w *WS) ReadTimeout(d time.Duration)
```

ReadTimeout sets how long a read of this socket waits in real time for the server, instead of five seconds or the wait [`WaitEnv`](#bitetestwaitenv) sets. The server's own timeouts run on the app's clock and are moved with `Clock.Advance`, not by this.

### `bitetest.WS.SendText`

```go
func (w *WS) SendText(s string)
```

SendText sends `s` as one text message.

### `bitetest.WS.SendBinary`

```go
func (w *WS) SendBinary(p []byte)
```

SendBinary sends `p` as one binary message. A route whose message type is a struct closes the socket with [`CloseUnsupportedData`](./websocket.md#closeunsupporteddata) (1003).

### `bitetest.WS.Send`

```go
func (w *WS) Send(v any)
```

Send sends `v` as one text message, written as the app writes JSON: with its naming policy and its codec, so the route's own message type, with no `json` tags, arrives under the wire names the route reads (`{"text":...}` under `SnakeCase`, not `{"Text":...}`). A value the app's codec cannot write fails the test with the reason; send hand-written JSON with `SendText`.

### `bitetest.WS.SendFragments`

```go
func (w *WS) SendFragments(parts ...string)
```

SendFragments sends one text message split over several frames, one per part, the last with the final bit set.

### `bitetest.WS.Ping`

```go
func (w *WS) Ping(payload string)
```

Ping sends a ping with `payload` (at most 125 bytes); the server answers with a pong of the same payload.

### `bitetest.WS.Pong`

```go
func (w *WS) Pong(payload string)
```

Pong sends an unsolicited pong, which the server counts as a sign of life ([ADR 0039](../adr/0039-heartbeats-run-on-one-timer-wheel.md)).

### `bitetest.WS.Close`

```go
func (w *WS) Close(code uint16, reason string)
```

Close sends a Close frame with a status and a reason. It does not wait for the server's answer: read it with `ReadClose` or `ExpectClose`, then `ExpectEOF`.

### `bitetest.WS.Leave`

```go
func (w *WS) Leave()
```

Leave drops the connection with no Close frame, as a client whose network died does; the server's `OnClose` sees 1006.

### `bitetest.WS.TryRead`

```go
func (w *WS) TryRead(d time.Duration) (Frame, error)
```

TryRead returns the next frame the server sent, pings and pongs included, or the error that ended the connection (`io.EOF` when the server closed it), or a timeout error when nothing came in `d` of real time (the socket's `ReadTimeout` when `d` is zero). After the connection ended every call returns the same error. It is how a test reads a binary frame or a ping with its `Kind`.

### `bitetest.WS.Read`

```go
func (ws *WS) Read[T any]() T
```

Read decodes the next text message of `ws` as a `T` and returns it, skipping pings and pongs (a heartbeat that fell due while the test moved the clock). It decodes as the app's clients do, with its codec and naming policy, so `ws.Read[ServerFrame]().Activity.Get()` works on the route's own types, an `Opt`, a `Null` and a tagged union included, with the leniency and the fallback of [`JSON`](#bitetestresponsejson). It fails the test when the next frame is a Close or a binary frame, the connection ended, nothing came in time, or the message is not a `T`.

```go
line := ws.Read[Line]()
```

### `bitetest.WS.ReadText`

```go
func (w *WS) ReadText() string
```

ReadText returns the next text message as a string, skipping pings and pongs, and fails the test if it is binary or anything else.

### `bitetest.WS.ReadPing`

```go
func (w *WS) ReadPing() string
```

ReadPing returns the payload of the next ping, skipping pongs, and fails the test on any other frame. The client has already answered it unless `NoAutoPong` was called.

### `bitetest.WS.ReadClose`

```go
func (w *WS) ReadClose() (code uint16, reason string)
```

ReadClose returns the status and reason of the server's Close, skipping pings and pongs, and fails the test if a data message or the end of the connection comes first.

### `bitetest.WS.ExpectClose`

```go
func (w *WS) ExpectClose(code uint16) string
```

ExpectClose requires the server's Close to carry `code` and returns its reason.

### `bitetest.WS.ExpectEOF`

```go
func (w *WS) ExpectEOF()
```

ExpectEOF requires the connection to end, discarding any messages still in flight.

### `bitetest.WS.ExpectNothing`

```go
func (w *WS) ExpectNothing()
```

ExpectNothing fails the test if the server has sent the socket a data frame or a Close the test has not read: it sends a ping with a payload of its own and reads up to the pong that answers it, which the engine queues behind every frame already queued, so no real-time wait is spent, and the failure names the first frame that arrived. It is how a test says that something did not arrive, such as a message of a Topics for a private room read by the socket of someone outside it: publish, then call `ExpectNothing` on that socket. A frame a handler or an application goroutine has not queued yet when the ping is read is not waited for; a frame sent only after the clock moves is tested by moving the clock first. The frames it consumed are not left to read. The test fails if the connection ended or the pong does not come within the socket's `ReadTimeout`. **Three cases pass too early**, because the frame is queued by a goroutine the ping does not wait for: a frame that another socket's handler publishes (ping that socket first, so its handler has run, then call `ExpectNothing` on this one), a frame a socket's `OnClose` sends after the client closed it (wait for the close to be handled, such as with `waitFor` on the Topics' `Len`), and a frame carried by a broker that delivers on its own goroutine, as `modules/pg/notify` does and `bitetest.Broker` does after [`Async`](#bitetestbrokerasync) (the test of such a path calls [`Broker.Settle`](#bitetestbrokersettle) before `ExpectNothing`, or reads the frame it expects and asserts the absence only once that frame arrived).

### `bitetest.Frame`

```go
type Frame struct {
	Kind FrameKind
	// Data is the payload of a text, binary, ping or pong frame; for a Close, the raw payload.
	Data []byte
	// Code and Reason are the status and reason of a Close; Code is 1005 when none was sent.
	Code   uint16
	Reason string
}
```

Frame is one thing the server sent: a whole text or binary message (fragments are joined), a ping or pong with its payload, or a Close. `TryRead` returns it.

### `bitetest.Frame.Text`

```go
func (m Frame) Text() string
```

Text is `Data` as a string.

### `bitetest.Frame.JSON`

```go
func (m Frame) JSON[T any]() T
```

JSON decodes `Data` as a `T` and returns it, failing the test with the payload when it is not JSON of that shape. It reads with the app's codec and naming policy (an `Opt`, a `Null` and a tagged union included), with the leniency and fallback of [`Response.JSON`](#bitetestresponsejson). A `Frame` built by hand has no test to fail and panics.

### `bitetest.FrameKind`

```go
type FrameKind uint8
```

FrameKind is what a `Frame` is. It has a `String` method that gives its name (`text`, `binary`, `ping`, `pong`, `close`).

### `bitetest.FrameKind.String`

```go
func (k FrameKind) String() string
```

String is the name of the kind.

### `bitetest.Text`

```go
const Text FrameKind = ...
```

The kind of a text message.

### `bitetest.Binary`

```go
const Binary FrameKind = ...
```

The kind of a binary message.

### `bitetest.Ping`

```go
const Ping FrameKind = ...
```

The kind of a ping.

### `bitetest.Pong`

```go
const Pong FrameKind = ...
```

The kind of a pong.

### `bitetest.Close`

```go
const Close FrameKind = ...
```

The kind of a Close frame; its `Code` and `Reason` are set.

## The event stream client

### `bitetest.Client.Events`

```go
func (c *Client) Events(target string) *EventStream
```

Events sends a GET for `target` with the Client's cookies and header fields and reads the head of the answer, which must be a 200 with the content type `text/event-stream`: the answer of a route that returns `bites.Events[T]`. The app sends the head with the stream's first write, so `Events` returns once the stream has started: a stream of `realtime.Topics.Events` has joined its key by then (its first write is the comment `open`), and a message published after `Events` returns reaches it, with no wait for that comment. Any other answer fails the test with its status and body; test such an answer with `Get`. The events are then read with `Next` as the app sends them, and the connection is closed when the test ends, or earlier by `Close`. A `Last-Event-ID` is given with `WithHeader`.

```go
events := c.Events("/orders/7/events")
ev := events.Next()
```

### `bitetest.EventStream`

```go
type EventStream struct {
	Status int
	Header bites.Header
	// Has unexported fields.
}
```

EventStream is a Server-Sent Events answer being read as it arrives. `Status` is always 200 and `Header` holds the answer's header fields with their names lower-cased. One goroutine reads from the moment the stream is opened and keeps what the test has not read, without a bound, so the app never waits on the test and the goroutine ends with the stream.

### `bitetest.EventStream.Next`

```go
func (e *EventStream) Next() Event
```

Next returns the next event, skipping comment lines, and fails the test if the stream ended or nothing came in five real seconds (or the wait [`WaitEnv`](#bitetestwaitenv) sets). A test that waits for a comment uses `TryNext`.

### `bitetest.EventStream.TryNext`

```go
func (e *EventStream) TryNext(d time.Duration) (Event, error)
```

TryNext returns the next event or comment, `io.EOF` once the app has ended the stream, or a timeout error when nothing came in `d` of real time (when `d` is zero, five seconds or the wait [`WaitEnv`](#bitetestwaitenv) sets). A comment line comes back as an `Event` with only `Comment` set. After the stream ended every call returns the same error.

### `bitetest.EventStream.Close`

```go
func (e *EventStream) Close()
```

Close closes the connection, as a client that leaves; the app's stream function sees its context cancelled.

### `bitetest.Event`

```go
type Event struct {
	ID      string
	Name    string
	Data    string
	Retry   time.Duration
	Comment string
}
```

Event is one thing a Server-Sent Events answer sent, as it was written: `ID`, `Name` (the `event` field, empty when the app sent none), `Data` (the data fields joined by `\n`) and `Retry`, or, for a comment line, only `Comment`. An event with only a `Retry`, which a browser would not dispatch, is returned too. A handler that writes a comment as soon as it is ready (after subscribing to what it streams) lets a test wait for it with `TryNext` before it publishes.

## The API document

### `bitetest.Document`

```go
func Document(tb testing.TB, app *bites.App, path string)
```

Document holds the API document of `app` to the JSON file at `path`, so a change to the contract a client is built from is a failing test with the lines that moved ([ADR 0075](../adr/0075-the-api-document-is-held-to-a-committed-file-by-a-structural-diff.md)). The document is [`App.OpenAPIDocument`](./openapi.md#appopenapidocument), never the answer of the document route, so a middleware that refuses the route cannot put its body in the file. It is compared in a canonical form: keys sorted, two-space indentation, one trailing newline. On a difference the test fails with one line per change, `-` for what only the file has, `+` for what only the app has and `~ old -> new` for a value that moved, each under a JSON Pointer, in a fixed order, the first 40 and the count of the rest, and then the command that accepts the app's document. A file holding the same document in another layout fails and says so. With `BITETEST_UPDATE=1` in the environment the directory is made, the file is written and the test passes. A file that does not exist fails the test with that command and is not written. An App whose document has no `Info` (from [`Router.OpenAPI`](./openapi.md#routeropenapi) or [`App.OpenAPIInfo`](./openapi.md#appopenapiinfo)), a document that cannot be built and a file that is not JSON also fail the test.

```text
bitetest.Document: the API document differs from testdata/openapi.json (2 changes, - is in the file, + is in the app):
	~ /components/schemas/User/properties/email/type: "string" -> "null"
	+ /paths/~1teams: {"get":{"operationId":"getTeams","responses":{"200":{"content":{"application/jso...
to accept the app's document, run
	BITETEST_UPDATE=1 go test -run '^TestTheAPIDocument$' .
```

### `bitetest.UpdateEnv`

```go
const UpdateEnv = "BITETEST_UPDATE"
```

UpdateEnv is the name of the environment variable that makes [`Document`](#bitetestdocument) write its file: `1` or `true`, for one run. Any other value, or none, compares.

### `bitetest.WaitEnv`

```go
const WaitEnv = "BITETEST_WAIT"
```

WaitEnv is the name of the environment variable that sets how long bitetest waits in real time for the server before it fails the test: a Go duration such as `30s`. Unset, the wait is five seconds. It is for a machine slower than the one the tests were written on, a shared CI runner, where an answer that took two seconds on a laptop takes ten; it changes the default of every real-time wait of `Do`, `ReadResponse`, `WaitEnded`, `Events`, `Dial`, `WS.TryRead` with `d` zero (and the `ReadTimeout` a socket starts with), `EventStream.Next` and `TryNext` with `d` zero and a `BrokerSuite` with `Wait` zero, and not the server's own timeouts, which run on the App's clock. A value that is not a positive duration fails every test that waits, naming the value. A failure at the default wait says it can be raised (`no response in 5 s; a slower machine can set BITETEST_WAIT=30s`), and one at a wait it set names it (`no response in 30 s (BITETEST_WAIT)`). The variable is read once per test process. Decision: [ADR 0074](../adr/0074-the-bitetest-websocket-client-reads-on-its-own-goroutine-and-times-out-in-real-time.md).

### `bitetest.DiffDocuments`

```go
func DiffDocuments(before, after []byte) ([]string, error)
```

DiffDocuments compares two JSON documents structurally and returns one line per change, or none when they are the same document whatever their layout or key order. [`Document`](#bitetestdocument) is built on it; call it to compare two builds of an App, the document before a refactor and the one after. Object keys are visited in sorted order, depth first, and array elements by index, so the lines come in the same order every run. A line is `- /pointer: value` (only in `before`), `+ /pointer: value` (only in `after`) or `~ /pointer: old -> new`; `/` in a key is written `~1` and `~` is `~0`, and the root is `/`. A value is compact JSON cut at 80 bytes with `...`. An added or removed object or array is one line. An array is compared by index, so an element inserted at the front reads as a change to each element after it. Numbers are compared as `float64`. It returns an error when either side is not JSON, and it returns every line: only `Document` caps them.

## The clock

### `bitetest.Clock`

```go
type Clock struct {
	// Has unexported fields.
}
```

Clock is a `bites.Clock` that moves only when [`Advance`](#bitetestclockadvance) is called. Give it to the App with `bites.Options.Clock` before starting it, so a timeout (`Timeout`, `HeadTimeout`, `BodyTimeout`, `IdleTimeout`, WebSocket heartbeats) is reached by advancing the clock instead of waiting. It is safe for concurrent use. Make one with [`NewClock`](#bitetestnewclock); the zero Clock has no time and panics when used.

<!-- compiles: decls -->

```go
func TestTimeout(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})
	started := make(chan struct{})
	app.Public().Get("/slow", func(ctx context.Context, in struct{}) (bites.Text, error) {
		close(started)
		<-ctx.Done()
		return bites.Text{}, ctx.Err()
	}, bites.Timeout(time.Second))
	c := bitetest.New(t, app)

	done := make(chan *bitetest.Response, 1)
	go func() { done <- c.Get("/slow") }()
	<-started
	clk.Advance(time.Second)
	if res := <-done; res.Status != 503 {
		t.Fatalf("got %d", res.Status)
	}
}
```

### `bitetest.NewClock`

```go
func NewClock() *Clock
```

NewClock returns a Clock reading 2026-01-01 00:00:00 UTC.

### `bitetest.Clock.Now`

```go
func (c *Clock) Now() time.Time
```

Now is the clock's time: where `NewClock` started it, plus every `Advance` since.

### `bitetest.Clock.AfterFunc`

```go
func (c *Clock) AfterFunc(d time.Duration, f func()) bites.Timer
```

AfterFunc schedules `f` to run once `d` has passed on this clock, that is during the `Advance` that reaches it, on the goroutine that called `Advance`. A `d` of zero or less is due at the next `Advance`, even `Advance(0)`. `Stop` on the `Timer` it returns cancels a call that has not run.

### `bitetest.Clock.Advance`

```go
func (c *Clock) Advance(d time.Duration)
```

Advance moves the clock forward by `d` and runs every function that falls due, earliest first, each with `Now` reading its own time, before it returns. A function may set new timers, which also run if they fall due within `d`. A job of `job.Every` or `job.Cron` runs on a goroutine of its own, started by its timer, so it may still be running when `Advance` returns: call [`Settle`](#bitetestclocksettle) to wait for it.

### `bitetest.Clock.Settle`

```go
func (c *Clock) Settle()
```

Settle waits until every run of a `job.Every` or `job.Cron` job that a timer of this clock started has returned, so a test reads what the job did without sleeping:

```go
clk.Advance(time.Hour) // the hourly sweep is due
clk.Settle()           // and has finished
```

A run that has not returned after five real seconds (or the wait [`WaitEnv`](#bitetestwaitenv) sets) is a panic naming how many are still going (`bitetest: Clock.Settle: 1 job run(s) started by this clock's timers are still going after 5s: a job that waits on the test does not settle`): a job that waits on the test, as one that blocks to test an overlap, is not settled, so do not call `Settle` while one does. A job of `modules/pg/jobs` is not one of these: its `pg/jobs/jobstest.RunDue` runs the due jobs before it returns.

### `bitetest.Clock.Pending`

```go
func (c *Clock) Pending() int
```

Pending is the number of functions waiting to run: a test reads it to know that the code under test has set the timer it is about to expire, without sleeping.

### `bitetest.Clock.Next`

```go
func (c *Clock) Next() (time.Time, bool)
```

Next is the time of the earliest pending function, and false when none is pending. A test uses it to wait until the code under test has set the deadline it is about to expire.

## Testing across instances

### `bitetest.Broker`

```go
type Broker struct { /* unexported */ }
```

Broker is an in-memory [`realtime.Broker`](./realtime.md#realtimebroker) for tests ([ADR 0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)). One Broker is one instance of the application on a bus; give it to the [`realtime.Topics`](./realtime.md#realtimetopics) and [`realtime.SocketOwners`](./realtime.md#realtimesocketowners) made with it for one app, and give its `Peer()` to those of a second app. A Publish on either reaches the sockets of both, in the order of the calls and on the publisher's goroutine, so a test needs no sleep; after [`Async`](#bitetestbrokerasync) each subscription delivers on a goroutine of its own, as `modules/pg/notify` does. Make one with `NewBroker`; the zero value is not usable.

### `bitetest.NewBroker`

```go
func NewBroker() *Broker
```

NewBroker returns a Broker on a new bus.

### `bitetest.Broker.Peer`

```go
func (b *Broker) Peer() *Broker
```

Peer returns a Broker on the same bus: another instance of the application.

### `bitetest.Broker.Async`

```go
func (b *Broker) Async()
```

Async makes every subscription on the bus deliver on a goroutine of its own, in the order of the Publish calls for that subscription, as `modules/pg/notify` does: Publish returns before the sockets have the message. Use it for a test of a path that production reaches through such a broker, where the frame may arrive after the code that published it moved on; the test then reads the frame it expects, or calls [`Settle`](#bitetestbrokersettle) and then `ExpectNothing`, instead of assuming it arrived. Leave it off, the default, for every other test: delivery on the publisher's goroutine needs no wait. Call it before the first Publish. A subscription that stopped is delivered nothing more, queued payloads included.

### `bitetest.Broker.Fail`

```go
func (b *Broker) Fail(err error)
```

Fail makes every Publish on the bus return `err` and deliver nothing, as a broker that is down does, until it is called with nil.

### `bitetest.Broker.Limit`

```go
func (b *Broker) Limit(n int)
```

Limit makes every Publish on the bus of a payload over `n` bytes return a [`*realtime.PayloadError`](./realtime.md#realtimepayloaderror) and deliver nothing, as a broker with a limit of its own does. Zero, the state of a new bus, is no limit; a negative `n` panics.

### `bitetest.Broker.Gap`

```go
func (b *Broker) Gap()
```

Gap tells every subscription on the bus that messages may have been lost, as a real broker does once its connection is back: each family's `GapNotice` and each SocketOwners' `OnGap` run, on the calling goroutine.

### `bitetest.Broker.Subscriptions`

```go
func (b *Broker) Subscriptions(name string) int
```

Subscriptions is how many families are listening to `name` on the bus (a key of a Topics is the name `prefix+key`). A key is listened to while it has a Socket, a reader or a function, so a test waits on it to know a socket has joined.

### `bitetest.Broker.Accepts`

```go
func (b *Broker) Accepts(name string) error
```

Accepts accepts any name; it is part of `realtime.Broker`.

### `bitetest.Broker.Ready`

```go
func (b *Broker) Ready() bool
```

Ready reports true: a `Broker` has no connection to lose, so it is ready from the moment it exists. It is what lets `app.Manage(bitetest.NewBroker())` take the `Broker` as a Component, as it takes a `realtime.LocalBroker`, and feed `/readyz` with it.

### `bitetest.Broker.ComponentName`

```go
func (b *Broker) ComponentName() string
```

ComponentName is `"bitetest-broker"`, what the log and the errors of the app call it by; it makes the value a [`Component`](./app.md#component).

### `bitetest.Broker.Publish`

```go
func (b *Broker) Publish(ctx context.Context, name string, payload []byte) error
```

Publish delivers `payload` to every live subscription to `name` on the bus, this Broker's included, on the calling goroutine or, after `Async`, on that of each subscription, or returns the error `Fail` set, or a `*realtime.PayloadError` for a payload over `Limit`. A Topics calls it; a test calls `Topics.Publish`.

### `bitetest.Broker.Settle`

```go
func (b *Broker) Settle()
```

Settle returns once the bus is idle: no payload is queued and none is being delivered, under `Async`. It is how a test asserts that something did not arrive without a real-time wait: publish, `Settle`, then ask the receiving side (`WS.ExpectNothing`, a counter the subscriber would have bumped). It waits for every delivery queued before the call and for the deliveries those publish in turn, since it returns only when nothing is queued or running; a chain that never ends, or a publisher on another goroutine that keeps publishing, keeps it waiting. Without `Async` delivery has finished when Publish returns, so Settle returns at once. It does not wait for what a delivery causes after its callback returned: a frame a Topics wrote to a socket still travels through the in-memory connection, which [`WS.ExpectNothing`](#bitetestwsexpectnothing) waits for with a ping, so call `Settle` first and `ExpectNothing` after it. `Gap` callbacks run on the caller of `Gap` and are not deliveries. Called from inside a subscription's callback under `Async` it panics, because it would wait for its own delivery; call it from the test's goroutine, after the Publish that started the chain.

### `bitetest.Broker.FailSubscriptions`

```go
func (b *Broker) FailSubscriptions(err error)
```

FailSubscriptions tells every live subscription on the bus that the Broker can no longer deliver it, as a real broker does when it is closed or its credential is revoked: each subscription's `Fail` runs once with `err`, on the calling goroutine, and the subscription delivers nothing more (its `stop` stays safe to call). A subscription whose `Deliver` is running is told when that call returns, on the goroutine that made it, so `Fail` never runs beside a `Deliver`; under [`Async`](#bitetestbrokerasync), [`Settle`](#bitetestbrokersettle) waits for it. A nil `err` is `realtime.ErrBrokerClosed`. A Topics closes the Sockets of the key with [`CloseInternalError`](./websocket.md#closeinternalerror) (1011) and ends its event readers in answer, and the next Socket to join subscribes again, which is what a test of that path asserts. Subscriptions made afterwards are live.

### `bitetest.Broker.Subscribe`

```go
func (b *Broker) Subscribe(name string, s realtime.Subscriber) (stop func())
```

Subscribe registers the functions of `s` for `name`; `stop` ends the subscription and forgets it, so the Broker holds nothing of a key that has stopped, and may be called more than once. A Topics calls it; a test does not. The Broker has no `Listening`: it has no connection to keep, so it does not implement `realtime.BrokerReadiness`.

## Conformance suites

Each suite runs one subtest for each promise of an interface's doc comment, so a store or a `Broker` written outside the core, in a module or an application, is checked from its own test ([ADR 0086](../adr/0086-a-store-is-held-to-its-interface-by-a-conformance-suite-in-bitetest.md), [testing](../guide/testing.md#testing-a-store-you-wrote)). The factory is called once for each subtest and must return a store with no state of any earlier one; it may call `t.Cleanup`. A nil factory fails the test with a message that says what to give.

### `bitetest.TestRateLimitStore`

```go
func TestRateLimitStore(t *testing.T, newStore func(t *testing.T) limit.Store)
```

TestRateLimitStore checks a [`limit.Store`](./limit.md#limitstore): a bucket of `Burst` requests that earns one back every `Interval`, `Remaining`, `RetryAfter` and `Reset` as the interface defines them, a refused request that spends nothing, a time earlier than one already seen that gives nothing back, keys that never share a bucket (the empty key, emails, invalid UTF-8, a NUL byte and long keys that differ only at their end included), the `Burst` and `Interval` of each call once a bucket has filled again, limiters (`Take.Limiter`) that never share the bucket of one key (a limiter and a key shifted into one another included), a `Cost` that spends that many requests with 0 spending one, a negative `Cost` or one above `Burst` answered with an error, and `Take` atomic for a key under concurrent callers (60 rounds of 8 callers on a burst of 1, 40 callers on a burst of 5, and 12 keys at once). The time is `bites.Now(ctx)`: the suite gives every `Take` the context of an app on a clock it sets and moves, never sleeping, so a store that reads `time.Now()` or its server's clock fails. Durations are compared to within a millisecond.

### `bitetest.TestIdempotencyStore`

```go
func TestIdempotencyStore(t *testing.T, newStore func(t *testing.T) idempotency.Store)
```

TestIdempotencyStore checks an [`idempotency.Store`](./idempotency.md#idempotencystore): `Claim` of a free key is claimed, of a key another request holds is running with that request's fingerprint and takes nothing, and of a key whose claim lapsed after `InFlight` is claimed again; a kept answer comes back as done with the first request's fingerprint, equal field for field and with its headers in order, until its `TTL` passes; an answer that was too large is kept as that fact; `Complete` keeps the answer of a request whose claim lapsed or was never made, and replaces the claim another request holds; `Release` with the claim's token frees it, with the token of a claim that lapsed (or any other token) leaves the claim a later request took, leaves an answer alone, and of an unknown key is not an error; keys never share an entry; and of eight callers of one key at once exactly one is claimed, in each of 60 rounds. Eighteen subtests. Every call gets a context whose `bites.Now` is a `bitetest.Clock` the suite moves, never sleeping, so a store must read the time from `bites.Now(ctx)`.

### `bitetest.TestSessionStore`

```go
func TestSessionStore(t *testing.T, newStore func(t *testing.T) session.SessionStore, suite ...SessionSuite)
```

TestSessionStore checks every promise of a [`session.SessionStore`](./security.md#sessionsessionstore):

- `Load` of an id never saved, deleted or expired is not found and not an error.
- `Save` keeps data byte for byte (binary, empty and 1 MiB), records the owner and replaces data, expiry and owner.
- `Renew` writes the new id only while the old one holds a live session, in one step against a concurrent `Delete`.
- `Touch` moves an expiry, changes nothing else and never creates a session.
- `Delete` of an id with nothing is not an error, and ids that differ in a character do not share a session.
- `DeleteOwner` with `keep` empty, of the owner, of another owner or unknown returns the count forgotten and touches no other owner's sessions. An empty owner is kept and never found.
- Concurrent saves, loads and deletes are safe.

Expiry is judged on `bites.Now(ctx)`. The suite gives every call a context of an app on a `bitetest.Clock`, expiries relative to that clock, and moves it with `Advance`, so a store that reads `time.Now()` or a database's clock fails. An owner is a User's id: one with a NUL byte is not tested.

With no third argument the suite names the owners itself ("alice", "bob" and six more) and saves an empty one. A store whose owner column refers to a users table passes one [`SessionSuite`](#bitetestsessionsuite). More than one fails the test with `2 SessionSuite values given: give one, with the Owner and NoEmptyOwner the store needs`.

### `bitetest.SessionSuite`

```go
type SessionSuite struct {
	Owner        func(t *testing.T, s session.SessionStore, name string) string
	NoEmptyOwner bool
}
```

SessionSuite is what `TestSessionStore` needs when the store cannot take the owners the suite would choose; its zero value is the default.

`Owner` returns the owner the suite saves sessions under for `name`, one of "alice", "bob", "nobody", "Alice", "alice ", "ali", "alice@example.com" and "café". It is called in each subtest, after `newStore`, with that subtest's store and at most once for a name, so it can create the real row the owner column refers to and remove it with `t.Cleanup`. It must return a non-empty owner and a different one for each name: otherwise the test fails with `SessionSuite.Owner returned an empty owner for "alice": return the id of a real owner, and set NoEmptyOwner if the store refuses an empty one`, or `SessionSuite.Owner returned "x" for both "alice" and "bob": return a different owner for each name`. Returning `name` is right for a text column; for an id that cannot be spelled like the names (a UUID) return one for each name. Nil means the names as they are.

`NoEmptyOwner` is true for a store that refuses an empty owner, as a foreign key does. The subtest about an empty owner is skipped, the skip says why, and the other subtests save under the owner of "nobody". The store then cannot keep an anonymous session: the session type's `SessionOwner` must never return "". `bites` cannot refuse that when the app is built, since `SessionOwner` is read from each value at `Save` and `Renew`. Give a visitor who is not signed in a session type with no `SessionOwner`.

```go
bitetest.TestSessionStore(t, newSessions, bitetest.SessionSuite{
	Owner: func(t *testing.T, s session.SessionStore, name string) string {
		return insertUser(t, s.(*mySessions).db, name) // a users row, removed by ON DELETE CASCADE or t.Cleanup
	},
	NoEmptyOwner: true,
})
```

### `bitetest.BrokerSuite`

```go
type BrokerSuite struct {
	New        func(t *testing.T) (a, b realtime.Broker)
	Name       string
	Refused    []string
	MaxPayload int
	Wait       time.Duration
	Unstarted  func(t *testing.T) realtime.Broker
	Deny       func(t *testing.T) (b realtime.Broker, deny, allow func())
}
```

BrokerSuite is what `TestBroker` needs. `New` is required: it returns two Brokers that reach each other (the instances of one application on one bus, channel or database), started, and ends them with `t.Cleanup`. `Name` is the name every subtest uses, `conformance.topic` when empty, and must be one the Brokers accept. `Refused` lists names whose `Accepts` must be an error, and the subtest is skipped when it is empty. `MaxPayload` is the largest payload in bytes a Publish to `Name` carries; the suite publishes one of that size, which must be delivered whole, and one a byte larger, which must be a [`*realtime.PayloadError`](./realtime.md#realtimepayloaderror) (found with `errors.As`) whose `Name` is `Name`, `Size` the larger payload and `Limit` exactly `MaxPayload`, and must deliver nothing; zero skips both subtests. `Wait` is how long a delivery is waited for before the test fails, five seconds (or the wait [`WaitEnv`](#bitetestwaitenv) sets) when zero, and a fiftieth of it is how long the suite listens for a delivery that must not come where no order can show it (elsewhere it publishes a later payload and waits for that one). `Unstarted` returns a Broker of the kind `New` returns whose `Run` has not been called, and closes it with `t.Cleanup`; set it for a Broker with a `Run` and a `Close`. Nil skips the subtests of `Run`, saying so for a Broker that has one. `Deny` returns a started Broker whose server can be told to refuse it the subscription: `deny` takes the permission away from the live Broker and `allow` gives it back. Set it for a Broker whose server can refuse a subscription and leave the connection usable (Redis, NATS). Nil skips that subtest, saying so.

### `bitetest.TestBroker`

```go
func TestBroker(t *testing.T, s BrokerSuite)
```

TestBroker checks a [`realtime.Broker`](./realtime.md#realtimebroker): `Accepts` is nil for a name it carries and an error for one it cannot; a Publish reaches a subscription on a peer and on the publishing Broker, every subscription exactly once; one publisher's payloads arrive in the order of its calls, and two publishers at once lose nothing; names are separate streams; each payload given to `deliver` is its own bytes, unchanged when the publisher reuses its slice, when a subscriber writes on its copy and when later payloads arrive; `stop` ends its subscription and no other; a `Deliver` may stop its subscription and subscribe again; and the payload limit is an error that names it and sends nothing. With `Deny`, a refused subscription must call each subscription's `Fail` once with an error that wraps [`realtime.ErrBrokerDown`](./realtime.md#realtimeerrbrokerdown), a Broker that is a `bites.Readier` must answer false, a later `Subscribe` must fail the same way, and after `allow` the Broker must deliver to a new subscription. A Broker with a `Close` is also held to these:

- After `Close`, `Publish` returns an error that wraps [`realtime.ErrBrokerClosed`](./realtime.md#realtimeerrbrokerclosed), whatever the payload.
- After `Close`, each subscription's `Fail` has run once with that error, and a later `Subscribe` fails at once.
- No `Deliver` is running when `Fail` is called, and none starts after it.
- A `Fail` may stop its subscription and subscribe again.

With `Unstarted`, `Run` returns nil when its context ends or `Close` is called, the Broker is closed once it has returned, and a `Run` after `Close` returns an error that wraps `realtime.ErrBrokerClosed`. The payloads are JSON, as a Topics' are, so a Broker that carries only text is checked fairly. A `gap` is not tested, since the suite cannot make a Broker lose its connection.

