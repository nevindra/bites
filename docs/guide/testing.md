# Testing

**Test your app with `bitetest`, which runs it through its real engine over in-memory connections: no port, and time moves only when the test says.**

**Reference:** [`bitetest`](../reference/bitetest.md) · **Design:** [Testing](../design/testing.md)

A request goes through the engine's reader and parser, the router, the middleware, the decoding and the writer exactly as a socket's would, minus the kernel. Nothing is skipped between the bytes and the handler.

These are ordinary tests:

- a 400 that names a field
- a body that is too large
- a client that leaves mid-handler
- a timeout reached by advancing a clock

`bitetest` cannot simulate the kernel: a reset connection, a partial write and a full socket buffer. The engine's own loopback tests cover those.

The examples test this small app. Put registration in a function that both `main` and the tests call, as `newApp` does here.

<!-- compiles: decls -->
```go
type GetUser struct {
	ID int64 `path:"id"`
}

type User struct {
	ID   int64
	Name string
}

func getUser(ctx context.Context, in GetUser) (User, error) {
	return User{ID: in.ID, Name: "Ada"}, nil
}

func slow(ctx context.Context, in struct{}) (User, error) {
	<-ctx.Done()
	return User{}, nil
}

// newApp registers every route; main calls it too.
func newApp(opts ...bites.Options) *bites.App {
	app := bites.New(opts...)
	app.Public().Get("/users/{id}", getUser)
	app.Public().Get("/slow", slow, bites.Timeout(2*time.Second))
	return app
}
```

## Sending a request and reading the answer

[`bitetest.New`](../reference/bitetest.md#bitetestnew) checks the app, serves it and stops it when the test ends. It returns a [`Client`](../reference/bitetest.md#bitetestclient) bound to the test. A request is one call on it that reads as a sentence.

<!-- compiles: decls -->
```go
func TestGetUserAnswersTheUser(t *testing.T) {
	c := bitetest.New(t, newApp())

	resp := c.Get("/users/7").Expect(200).ExpectHeader("Content-Type", "application/json")

	got := resp.JSON[User]()
	if got.ID != 7 || got.Name != "Ada" {
		t.Fatalf("got %+v", got)
	}
}
```

`New` runs `App.Check` and fails the test with every mistake it returns, each with the line of its route. A test that only calls `New` proves the app registers.

Every method of the Client fails the test it was made with, saying what it expected and what came. A test has no `if resp.Status != 200 { t.Fatalf(...) }`.

| Method | Takes |
|---|---|
| [`Get`](../reference/bitetest.md#bitetestclientget), `Delete`, `Head` | a target (the path and query) |
| [`Post`](../reference/bitetest.md#bitetestclientpost), `Put`, `Patch` | a target and a body written as JSON ([below](#sending-a-json-body)) |
| [`PostForm`](../reference/bitetest.md#bitetestclientpostform) | a target and a [`Form`](#sending-a-form) |

Each returns a [`*bitetest.Response`](../reference/bitetest.md#bitetestresponse) with `Status`, `Header` (names lower-cased) and `Body`, and these methods:

| Method | Does |
|---|---|
| [`Expect(status)`](../reference/bitetest.md#bitetestresponseexpect) | fails unless the status is that one |
| [`ExpectHeader(name, value)`](../reference/bitetest.md#bitetestresponseexpectheader) | fails unless the header is that |
| [`ExpectInvalid(locations...)`](#testing-what-a-client-gets-when-it-is-wrong) | checks the answer to an Input that does not hold |
| [`Text()`](../reference/bitetest.md#bitetestresponsetext) | the body as a string |
| [`Get(name)`](../reference/bitetest.md#bitetestresponseget) | the first value of a header, by any case of its name |

The three `Expect` methods return the response, so they chain.

### Decoding the body

[`resp.JSON[T]()`](../reference/bitetest.md#bitetestresponsejson) decodes the body as a `T`. It fails the test, with the status and the body, when it does not decode.

- It decodes with the app's own codec and [naming policy](./requests.md#wire-names), as a client of the app reads the answer. `User` needs no `json` tags to read back the `id` and `name` the app wrote.
- An `Opt`, a `Null` or a tagged union the handler returns reads into the handler's own type, with no second copy of it for the test.
- The read is lenient. A member `User` has no field for is skipped, and a member the answer left out stays zero. Check a value by comparing it.
- A `map[string]any` or an `any` is read with `encoding/json` instead. Compare `Text()` to test the exact wire names.
- `JSON` does not look at the status, so `Expect` it first.

### Request

For what the helpers cannot say, [`Client.Do`](../reference/bitetest.md#bitetestclientdo) takes a [`bitetest.Request`](../reference/bitetest.md#bitetestrequest): `Method`, `Target`, `Header`, `Body`, `JSON`, `Form`, `Remote` and `Follow`.

- `Remote` is the client address the server sees. It is `203.0.113.9:4000` when empty.
- `Host` is `test`, and `Content-Length` is set from `Body` unless `Header` gives them.
- An app that lists its hosts in [`Options.Hosts`](../reference/app.md#options) answers `test` with a 421, as the deployed app would answer an unlisted host. Send a listed one with `c.WithHeader("Host", "api.example.com")`. `TryDial` and `Events` send it too.
- A request opens a connection, reads one response, and fails the test if none arrives in **five real seconds**.

On a slower machine, such as a shared CI runner, set `BITETEST_WAIT=30s` ([`WaitEnv`](../reference/bitetest.md#bitetestwaitenv)). It raises that wait and every other real-time wait of bitetest, without touching the tests. A failure at the default says so.

### Headers and subtests

[`WithHeader`](../reference/bitetest.md#bitetestclientwithheader) gives a header every request needs, once. It returns a Client that sends the field on every request and shares the cookies of the one it was called on. A signed-in client is `api := c.WithHeader("Authorization", "Bearer "+token)`.

[`Fresh`](../reference/bitetest.md#bitetestclientfresh) is another browser on the same app, with no cookies and no fields.

[`For(t)`](../reference/bitetest.md#bitetestclientfor) is the same Client bound to a subtest. A failure in `t.Run` fails the subtest and not its parent:

<!-- compiles: decls -->
```go
func TestUsersAreAnswered(t *testing.T) {
	c := bitetest.New(t, newApp())
	for _, id := range []string{"1", "2"} {
		t.Run("user "+id, func(t *testing.T) {
			c.For(t).Get("/users/" + id).Expect(200)
		})
	}
}
```

## Holding answers to the API document

Every answer a Client reads is checked against the app's [API document](./openapi.md). There is nothing to turn on.

```text
bitetest: GET /users/7 answered 404, which the app's API document does not describe (contract drift):
```

The message goes on to name each difference, with its place in the body. These are checked:

| Part | Fails when |
|---|---|
| Status | the route does not list it. A status of **400 or more** falls under the document's `default` |
| Headers | a required one is missing, or one does not match its schema |
| Body | the media type or a JSON value does not match the schema, an `enum` or a `format` included |
| Events | the data of an event does not match the event type |

Fix the handler, its types or its options. An error body a protocol fixes is stated with [`ErrorBody`](../reference/openapi.md#errorbody). To provoke an undescribed answer on purpose, send that request from [`c.WithoutContractCheck()`](../reference/bitetest.md#bitetestclientwithoutcontractcheck):

<!-- compiles: decls -->
```go
func TestALegacyClientGetsTheRewrittenBody(t *testing.T) {
	c := bitetest.New(t, newApp())

	c.WithoutContractCheck().Get("/users/7").Expect(200)
}
```

To find the unstated statuses without a test, run [`bites vet`](../reference/tools.md#bites-vet).

## Sending a JSON body

Give the body as a Go value, usually the value of the route's own Body field. `Post` writes it as a client of the app writes it: with the app's codec and [naming policy](./requests.md#wire-names), and `Content-Type: application/json`.

The test needs no hand-written JSON string and no header. A struct with no `json` tags arrives under the names the route reads (`customer_name` under `SnakeCase`). An `Opt` left absent is left out, and a `Null` is written as the app writes it.

`Put` and `Patch` are the same. A nil body sends none.

<!-- compiles: decls -->
```go
type CreateUser struct {
	Body struct {
		Name  string `validate:"min=1"`
		Email bites.Opt[string]
	}
}

func createUser(ctx context.Context, in CreateUser) (bites.Created[User], error) {
	return bites.Created[User]{Body: User{ID: 8, Name: string(in.Body.Name)}, Location: "/users/8"}, nil
}

func TestCreatingAUserAnswers201WithItsLocation(t *testing.T) {
	app := newApp()
	app.Public().Post("/users", createUser)
	c := bitetest.New(t, app)

	var create CreateUser
	create.Body.Name = "Grace"
	c.Post("/users", create.Body).Expect(201).ExpectHeader("Location", "/users/8")
}
```

A `string` or a `[]byte` given to `Post` fails the test, because it would be written as a JSON string and not as the bytes it holds. The failure says to send the bytes with `Do`.

`Request.Body` is for the bytes themselves:

- JSON that is deliberately broken: `c.Do(bitetest.Request{Method: "POST", Target: "/users", Body: []byte(`{"name":`)})`
- a literal `null`
- anything that is neither JSON nor a form, with its `Content-Type` in `Header`

Other cases:

- A map is written with its keys sorted and unrenamed, for a member no Go type of yours has.
- Giving more than one of `Body`, `JSON` and `Form` in a `Request` fails the test and says to give one.
- A value the app's codec cannot write (a type with a channel or a func field) fails the test with the reason.
- A route whose Body is a `Raw[T]` is sent its `in.Body.Value`. A `Raw` itself or an upload given as `JSON` fails the test and says what to send.

## Sending a form

Send a form with `PostForm` and a [`bitetest.Form`](../reference/bitetest.md#bitetestform): a map from the field's wire name to its value. A file is a [`bitetest.File`](../reference/bitetest.md#bitetestfile) in it.

The body is urlencoded when the Form holds no file and `multipart/form-data` when it holds one, so a test never builds a multipart body by hand. A slice sends the field once for each element, which is how a list field arrives. A nil value is left out, as an absent `Opt` is.

<!-- compiles: decls -->
```go
type CreateListing struct {
	Form struct {
		Title string
		Tags  []string
		Cover bites.FormFile `validate:"maxsize=1MiB"`
	}
}

func TestAListingWithACoverIsCreated(t *testing.T) {
	app := newApp()
	app.Public().Post("/listings", func(context.Context, CreateListing) (bites.NoContent, error) { return bites.NoContent{}, nil })
	c := bitetest.New(t, app)

	cover := bitetest.File("c.png", []byte("not a real png"))
	cover.ContentType = "image/png"
	c.PostForm("/listings", bitetest.Form{"title": "Flat", "tags": []string{"a", "b"}, "cover": cover}).Expect(204)
}
```

`File` takes the file name a browser sends and the bytes. The file name is `upload` and the `ContentType` is `application/octet-stream` when left empty.

A `Request` given as `Form` the value of the route's own `Form` field (a struct) writes it under the form names the route reads. It cannot fill a file field, since a `FormFile` holds no content a test can give. Send a `bitetest.Form` for a form that has a file ([`Request.Form`](../reference/bitetest.md#bitetestrequest)).

## What the app logs

`bitetest.New` gives an app that has no logger of its own the test's log. A passing test prints nothing and a failing one shows what the app said.

The start-up lines about settings and listening show only with `go test -v`. A failed `Expect` of a 500 ends with the panic the app logged.

Every handler error and recovered panic is logged with its cause. Through `t.Log` they appear with `go test -v` and under a failing test, in order, where the failure is.

To assert on the log, or to see it always, give the app a logger of your own with `bites.Options.Logger`. `New` leaves it alone.

<!-- compiles: body -->
```go
var buf bytes.Buffer
app = bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&buf, nil))})
```

A line the framework logs with `mistake=true` fails the test when it ends. It marks a mistake in what a handler returned: a `OneOf` with no variant, a `Bytes` with a bad content type, a `Created` with no `Location`, a `Route.URL` that panics. The client got a 500 after the write had committed. A test that provokes one says so:

<!-- compiles: decls -->
```go
func provokeAMistake(t *testing.T, app *bites.App) {
	c := bitetest.New(t, app)
	c.ExpectMistake("with no variant chosen")
	c.Get("/v").Expect(500)
}
```

A mistake no `ExpectMistake` covers fails the test with the logged line. An `ExpectMistake` no line matched fails it too. With a logger of your own, `ExpectMistake` fails the test, since `New` does not read that log. See [`ExpectMistake`](../reference/bitetest.md#bitetestclientexpectmistake).

## Testing what a client gets when it is wrong

A mistake of the client is a problem+json answer. [`ExpectInvalid`](../reference/bitetest.md#bitetestresponseexpectinvalid) checks that it is a 400 and names the located error.

<!-- compiles: decls -->
```go
func TestAPathIdThatIsNotANumberIsA400NamingThePathId(t *testing.T) {
	c := bitetest.New(t, newApp())

	c.Get("/users/abc").ExpectInvalid("path.id")
}
```

`ExpectInvalid` takes the wire locations the answer must name (`"path.id"`, `"query.limit"`, `"body.title"`, `"header.x-token"`).

- It reads the `location` of each entry of `errors`. It does not match the message, so rewording a message does not break the test.
- Other locations in the answer are allowed. With none given it requires only the 400.
- A status that is not a 400, or an answer that is not problem+json, fails the test with the answer.

Any other error answer is read with `Expect` and `JSON`:

<!-- compiles: decls -->
```go
func TestAnUnknownUserIsA404(t *testing.T) {
	app := newApp()
	app.Public().Get("/missing", func(context.Context, struct{}) (User, error) { return User{}, bites.NotFound("no such user") })
	c := bitetest.New(t, app)

	problem := c.Get("/missing").Expect(404).ExpectHeader("Content-Type", "application/problem+json").JSON[struct{ Status int }]()
	if problem.Status != 404 {
		t.Fatalf("%+v", problem)
	}
}
```

The exchange the first test checks:

```http
GET /users/abc HTTP/1.1
Host: test

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"detail":"path.id: expected an integer","errors":[{"location":"path.id","message":"expected an integer","rule":"type"}]}
```

Name tests as sentences about behaviour, as above. They read as the specification of the route.

## Testing as a signed-in user, with cookies and redirects

A test about a route, not about signing in, acts as a user. [`Client.ActingAs`](../reference/bitetest.md#bitetestclientactingas) returns a [`Client`](../reference/bitetest.md#bitetestclient) that is already signed in. Every request it sends runs the app's own Providers and Policies.

The Client `New` returns is a browser: it keeps the cookies the app sets and sends them back. `ActingAs` makes another browser of the same app, signed in. One test can hold a signed-out Client and the Clients of several users.

<!-- compiles -->
```go
package orders_test

import (
	"bytes"
	"context"
	"testing"

	bites "github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/session"
)

type Login struct{ UserID int64 }

type User struct{ ID int64 }

func newApp() (*bites.App, *session.Sessions[Login]) {
	app := bites.New(bites.Options{})
	sessions := session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{bites.Key(bytes.Repeat([]byte{7}, 32))}})
	app.Provide(func(_ context.Context, login Login) (User, error) { return User{ID: login.UserID}, nil })
	adminOnly := bites.Allow(func(_ context.Context, d struct{ User User }) error {
		if d.User.ID != 1 {
			return bites.Forbidden("admins only")
		}
		return nil
	})
	app.Require(adminOnly).Get("/admin", func(_ context.Context, in struct{ User User }) (User, error) { return in.User, nil })
	app.Public().Get("/old", func(context.Context, struct{}) (bites.Redirect, error) {
		return bites.Redirect{Location: "/admin"}, nil
	})
	return app, sessions
}

func TestOnlyTheAdminReachesTheAdminPage(t *testing.T) {
	app, sessions := newApp()
	c := bitetest.New(t, app)
	admin := c.ActingAs(sessions, Login{UserID: 1})
	member := c.ActingAs(sessions, Login{UserID: 2})

	admin.Get("/admin").Expect(200)
	member.Get("/admin").Expect(403)
	c.Get("/admin").Expect(401) // a browser that is signed out
}

func TestAFollowedRedirectKeepsTheSession(t *testing.T) {
	app, sessions := newApp()
	admin := bitetest.New(t, app).ActingAs(sessions, Login{UserID: 1})

	r := admin.Do(bitetest.Request{Method: "GET", Target: "/old", Follow: true}).Expect(200)

	if len(r.Redirects) != 1 || r.Redirects[0].Get("Location") != "/admin" {
		t.Fatalf("%s, redirects %+v", r.Text(), r.Redirects)
	}
}
```

`ActingAs` does not skip the sign-in's checks by turning a Policy off. The framework has no such switch. It saves the session the sign-in handler would save, with the app's own keys and `SessionStore`, and sends its cookie.

- Give it the `Sessions` that `NewSessions` returned for the app. The generated `-auth` application keeps them on its `Auth`, and its tests make a second pair from the same `Deps` on an app of their own.
- Or give it ones made with the same `Keys`, `Cookie` name and `Store`. With others the cookie does not open and the Client is a signed-out browser.
- The value is what the sign-in handler saves. What a Provider looks up from it (the user's row) must exist.
- A test of the sign-in itself still sends it, with `Post`, and the Client keeps the cookie the answer sets.
- `ActingAs` makes a new browser from the Client it is given, with that Client's header fields and its own cookies. The Client it was called on keeps its cookies.

### Cookies

A Client keeps and sends cookies by a browser's rules, judged on the app's `Clock`. Advance the `Clock` past a session's `MaxAge` and the next request is signed out.

- `Client.Cookies()` and `Client.Cookie(name)` read what it holds, for a test that the app set or deleted a cookie.
- A `Cookie` of a Request's own `Header` is sent as given and the jar adds the other names. A test that builds its own cookies and wants none from earlier requests sends them through `Fresh()`.
- A `Set-Cookie` a browser would refuse fails the test with the reason, as in a browser it is dropped without a word.
- `WithHeader("Host", "app.example.com")` is a request to another host, which is how a cookie with a `Domain` is tested.

A Client sends `Sec-Fetch-Site: same-origin` on every request, as a page's own fetch does. An app behind [`middleware.CSRF`](../reference/security.md#middlewarecsrf) is met as a browser meets it:

- `WithHeader("Sec-Fetch-Site", "cross-site")` is the request of another site's page.
- `WithHeader("Sec-Fetch-Site", "")` is a script that sends none.

### Redirects

A redirect is answered as it is, so a test of the redirect sees its status and `Location`. Set `Follow` to get the page behind it.

- `Follow` follows 301, 302, 303, 307 and 308 up to **ten** times, with the cookies each hop set. `Response.Redirects` holds the hops.
- A 303, and a 301 or 302 to a POST, become a GET with no body. bites itself answers 303, 307 and 308. A 301 or 302 to a POST comes from a mounted handler.
- A loop, a redirect with no `Location` and a redirect to a host the app does not answer for fail the test. The first fails with the chain.

A route that reads a Bearer token or an API key is acted as by sending a token the app's own code minted, with `WithHeader("Authorization", "Bearer "+token)`.

## Moving time

Give the app a [`bitetest.Clock`](../reference/bitetest.md#bitetestclock) and a timeout is reached by advancing it, with nothing to sleep for. [`bitetest.NewClock()`](../reference/bitetest.md#bitetestnewclock) reads 2026-01-01 00:00:00 UTC and moves only when `Advance` is called. Pass it with [`Options.Clock`](../reference/app.md#options) before the app starts.

<!-- compiles: decls -->
```go
func TestASlowHandlerIsAnswered503WhenTheTimeoutPasses(t *testing.T) {
	clk := bitetest.NewClock()
	c := bitetest.New(t, newApp(bites.Options{Clock: clk}))

	done := make(chan *bitetest.Response, 1)
	go func() { done <- c.Get("/slow") }()
	for clk.Pending() == 0 { // wait for the handler to start the Timeout's timer
		time.Sleep(time.Millisecond)
	}

	clk.Advance(3 * time.Second)

	(<-done).Expect(503)
}
```

The clock has:

- [`Advance(d)`](../reference/bitetest.md#bitetestclock)
- `Now()`
- `Next()`: when the next timer is due, and whether there is one
- `Pending()`: how many timers are set

The same clock moves the body timeout, the idle timeout, the access log's durations and the [`Timeout`](./first-party-middleware.md#cutting-off-a-slow-handler) middleware's deadline. See [limits](./limits.md#timeouts).

## Sending from several goroutines

A Client may be shared by goroutines.

<!-- compiles: decls -->
```go
func TestManyReadersAreAnswered(t *testing.T) {
	c := bitetest.New(t, newApp())

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			c.Get("/users/7").Expect(200)
		})
	}
	wg.Wait()
}
```

A failure calls `Fatalf`, which ends only the goroutine that made the call. `wg.Go` marks that goroutine done however it ends. One started with `go` must `defer wg.Done()`, or `Wait` hangs.

## Serving a real URL

A browser, a generated client or a webhook sender needs a URL. [`bitetest.Listen`](../reference/bitetest.md#bitetestlisten) serves the app on a loopback port.

<!-- compiles: decls -->
```go
func TestAStandardClientReadsAUser(t *testing.T) {
	url := bitetest.Listen(t, newApp())

	resp, err := http.Get(url + "/users/7")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}
```

It checks the app, starts its Components, logs into the test and stops when the test ends, as `New` does. Stopping is immediate, with open connections closed.

Use `New` by default. `Listen` does not hold answers to the API document.

- An app with `Options.Clock` is refused, since a real socket cannot use a fake clock.
- An app with `Options.Hosts` must list `127.0.0.1`.
- An app `New` already serves can be listened to as well. Both see one app.

## Writing the bytes yourself

[`Client.Conn`](../reference/bitetest.md#bitetestclientconn) opens a connection as a client at an address. [`Client.ReadResponse`](../reference/bitetest.md#bitetestclientreadresponse) reads one response from it. Use them for what `Do` cannot say: two pipelined requests, a body that stops half way, a client that leaves.

<!-- compiles: decls -->
```go
func TestTwoRequestsOnOneConnectionAreAnsweredInOrder(t *testing.T) {
	c := bitetest.New(t, newApp())
	conn := c.Conn("203.0.113.9:4000")
	defer conn.Close()

	fmt.Fprint(conn, "GET /users/1 HTTP/1.1\r\nHost: test\r\n\r\n")
	first := c.ReadResponse(conn, false)
	fmt.Fprint(conn, "GET /users/2 HTTP/1.1\r\nHost: test\r\n\r\n")
	second := c.ReadResponse(conn, false)

	if first.Status != 200 || second.Status != 200 || !strings.Contains(second.Text(), `"id":2`) {
		t.Fatalf("%d %s, %d %s", first.Status, first.Text(), second.Status, second.Text())
	}
}
```

The second argument of `ReadResponse` says the request was a HEAD, so no body is read. The address you pass is what [`Request.RemoteAddr`](../reference/middleware.md#requestremoteaddr) reports.

## Reading what an Observer recorded

Call `c.WaitEnded()` after the request. An Observer's End runs after the last byte, so a request can return before the access record, the counter or the span exists.

[`WaitEnded`](../reference/bitetest.md#bitetestclientwaitended) returns once every request the server received has ended, with no sleep and no loop. It fails the test after five real seconds if one does not, as for a handler held on the fake clock.

## Testing a WebSocket

A WebSocket test dials the route with `Dial`, sends text, binary or JSON, reads what the server sends, and closes with a status.

The client:

- does the handshake and the masking
- sends the Client's cookies and header fields with it
- reads on its own goroutine, so the server never waits on the test
- answers the server's pings as a browser does
- gives up after five real seconds, so a test never hangs

<!-- compiles -->
```go
package socket_test

import (
	"context"
	"testing"
	"time"

	bites "github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

type Echo struct {
	Text string
}

func TestAWebSocketEchoesAMessageAndAnswersAClose(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})
	app.Public().WebSocket("/echo", func(ctx context.Context, in struct{}, s *bites.Socket[Echo]) (bites.Inbox[Echo], error) {
		return bites.Inbox[Echo]{
			OnMessage: func(ctx context.Context, m Echo) error { return s.Send(m) },
		}, nil
	})
	ws := bitetest.New(t, app).Dial("/echo")

	ws.Send(Echo{Text: "hello"})
	if got := ws.Read[Echo](); got.Text != "hello" {
		t.Fatalf("got %q", got.Text)
	}

	clk.Advance(30 * time.Second) // a heartbeat falls due
	ws.ReadPing()                 // the client has already answered it

	ws.Close(1000, "done")
	ws.ExpectClose(1000)
	ws.ExpectEOF()
}
```

A refused handshake is tested with `TryDial`, which returns the HTTP answer and no client. That covers a 400 that names a field, a 401 from a Provider and a 403 for an origin. An `Origin` or a credential is given with `WithHeader` before the dial.

- `ws.NoAutoPong()` right after `Dial` stops the client answering pings. A test can then watch the server close it with 1008 at the second missed pong.
- `ws.ReadTimeout(d)` changes how long that socket's reads wait in real time.
- `ReadClose`, `ExpectNothing` and `Leave` cover the rest of a socket's life. `ExpectNothing` checks that nothing arrived, without a wait. `Leave` is a client that drops with no Close frame.
- The client reads eagerly and sends only well-formed frames. A slow reader or a malformed frame is still a test written by hand over `Conn`, as the repository's own tests do. See [WebSockets](./websockets.md).

### Nothing arrived

`ExpectNothing` is the one way to say that something did not arrive. It sends a ping with a payload of its own and reads up to the pong that answers it. The engine queues that pong behind every frame already queued, so it waits for exactly what the server had for the socket, with no real interval.

A frame that arrived fails the test and is named. To check what did arrive, read it: `ws.Read[T]()` for a message, `TryRead` for a frame of any kind.

### Methods

The client's methods, each linked to its reference entry:

| Method | What it does |
|---|---|
| [`func (c *Client) Dial(target string) *WS`](../reference/bitetest.md#bitetestclientdial) | opens a socket; fails the test unless the handshake is a 101 |
| [`func (c *Client) TryDial(target string) (*WS, *Response)`](../reference/bitetest.md#bitetestclienttrydial) | a nil `*WS` and the HTTP answer when the handshake is refused |
| [`func (w *WS) SendText(s string)`](../reference/bitetest.md#bitetestwssendtext) | one text frame |
| [`func (w *WS) SendBinary(p []byte)`](../reference/bitetest.md#bitetestwssendbinary) | one binary frame |
| [`func (w *WS) Send(v any)`](../reference/bitetest.md#bitetestwssend) | one text frame, encoded under the app's naming policy |
| [`func (w *WS) SendFragments(parts ...string)`](../reference/bitetest.md#bitetestwssendfragments) | one text message split into frames |
| [`func (w *WS) Ping(payload string)`](../reference/bitetest.md#bitetestwsping) | a ping |
| [`func (w *WS) Pong(payload string)`](../reference/bitetest.md#bitetestwspong) | an unsolicited pong |
| [`func (w *WS) Close(code uint16, reason string)`](../reference/bitetest.md#bitetestwsclose) | a Close frame |
| [`func (w *WS) Leave()`](../reference/bitetest.md#bitetestwsleave) | drops the connection with no Close frame |
| [`func (ws *WS) Read[T any]() T`](../reference/bitetest.md#bitetestwsread) | the next text message decoded as a `T` with the app's codec, so an `Opt` or a union fills; skips pings and pongs |
| [`func (w *WS) TryRead(d time.Duration) (Frame, error)`](../reference/bitetest.md#bitetestwstryread) | the next frame of any kind, or the error that ended the connection (`io.EOF`), or a timeout error after `d` |
| [`func (w *WS) ReadText() string`](../reference/bitetest.md#bitetestwsreadtext) | the next text message |
| [`func (w *WS) ReadPing() string`](../reference/bitetest.md#bitetestwsreadping) | the next ping's payload |
| [`func (w *WS) ReadClose() (code uint16, reason string)`](../reference/bitetest.md#bitetestwsreadclose) | the status and reason of the server's Close, skipping pings and pongs |
| [`func (w *WS) ExpectClose(code uint16) string`](../reference/bitetest.md#bitetestwsexpectclose) | fails unless the server closes with `code`; returns the reason |
| [`func (w *WS) ExpectEOF()`](../reference/bitetest.md#bitetestwsexpecteof) | fails unless the connection ends, discarding messages still in flight |
| [`func (w *WS) ExpectNothing()`](../reference/bitetest.md#bitetestwsexpectnothing) | fails if the server sent a frame the test has not read; waits for what the server already queued, with a ping, and no real interval |
| [`func (w *WS) NoAutoPong()`](../reference/bitetest.md#bitetestwsnoautopong) | stops the client answering the server's pings |
| [`func (w *WS) ReadTimeout(d time.Duration)`](../reference/bitetest.md#bitetestwsreadtimeout) | how long this socket's reads wait in real time |

## Testing a stream of events

A route that returns `bites.Events[T]` is read with `Events`, one event at a time as the app sends it. `Get` waits for the end of an answer, which a live stream does not have.

[`Events`](../reference/bitetest.md#bitetestclientevents) reads the head and fails the test if the answer is not a 200 stream. It returns an [`EventStream`](../reference/bitetest.md#bitetesteventstream) whose `Next` returns each [`Event`](../reference/bitetest.md#bitetestevent): its id, name, data and retry. `Next` skips comment lines and fails the test after five real seconds of silence.

| Method | Does |
|---|---|
| [`Next() Event`](../reference/bitetest.md#bitetesteventstreamnext) | the next event |
| [`TryNext(d time.Duration) (Event, error)`](../reference/bitetest.md#bitetesteventstreamtrynext) | returns an error after `d` instead of failing; returns a comment as an `Event` with only `Comment` set |
| [`Close()`](../reference/bitetest.md#bitetesteventstreamclose) | leaves, as a client would |

The Client's cookies and header fields are sent, so a `Last-Event-ID` is `c.WithHeader("Last-Event-ID", "4").Events(...)`.

<!-- compiles -->
```go
package orders_test

import (
	"context"
	"testing"

	bites "github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

func TestOrderEvents(t *testing.T) {
	updates := make(chan string)
	app := bites.New()
	app.Public().Get("/orders/{id}/events", func(_ context.Context, in struct {
		ID int64 `path:"id"`
	}) (bites.Events[string], error) {
		return bites.Events[string]{Run: func(ctx context.Context, e bites.EventSender[string]) error {
			if err := e.Comment("ready"); err != nil { // the test waits for this before it publishes
				return err
			}
			for state := range updates {
				if err := e.SendEvent(bites.Event{Name: "status"}, state); err != nil {
					return err
				}
			}
			return nil
		}}, nil
	})
	events := bitetest.New(t, app).Events("/orders/7/events")

	if c, err := events.TryNext(0); err != nil || c.Comment != "ready" {
		t.Fatalf("%+v %v", c, err)
	}
	updates <- "paid"
	if ev := events.Next(); ev.Name != "status" || ev.Data != "paid" { // an Events[string] sends the string as written
		t.Fatalf("%+v", ev)
	}
	close(updates)
}
```

A stream that was refused (a 401, a 404 for an unknown order) is tested with `Get`, as any answer that is not a stream. `TryNext` returns `io.EOF` once the stream ends. `Close` cancels the stream function's context. See [Streaming](./streaming.md).

## Testing shutdown

Shutdown with no [`Options.ShutdownDelay`](../reference/observability.md#optionsshutdowndelay) closes the listener at once. A request a test sends after it fails, and the failure says so.

To test what a client sees while the app drains (readiness turning 503, requests still served), give the App a delay and a [`bitetest.Clock`](../reference/bitetest.md#bitetestclock). The delay is measured on the app's clock. [`Client.Shutdown`](../reference/bitetest.md#bitetestclientshutdown), called on its own goroutine, waits until the test advances the clock past it.

<!-- compiles -->
```go
package orders_test

import (
	"context"
	"testing"
	"time"

	bites "github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

func TestReadinessFailsAndRequestsAreServedDuringTheShutdownDelay(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, ShutdownDelay: 5 * time.Second})
	app.Public().Get("/orders", func(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil })
	c := bitetest.New(t, app)

	stopped := make(chan struct{})
	go func() { defer close(stopped); c.Shutdown() }() // closes on a failure too
	for clk.Pending() == 0 {                           // wait for Shutdown to start the delay's timer
		time.Sleep(time.Millisecond)
	}

	c.Get("/readyz").Expect(503) // readiness during the delay
	c.Get("/orders").Expect(204) // a request during the delay

	clk.Advance(5 * time.Second)
	<-stopped
}
```

## Testing a Component

`bitetest.New` checks and starts every [Component](../reference/app.md#appmanage) given to `Manage` before it returns. The first request of a test sees a started Component. A `Check` or `Run` that fails fails the test with its error.

The end-of-test cleanup (`Close`) cancels each `Run` and calls each `Close`, so a test leaks no worker. To see a graceful stop, call `c.Shutdown()` yourself. Their deadlines are real time, never the app's clock.

<!-- compiles -->
```go
package orders_test

import (
	"context"
	"testing"

	bites "github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// worker is a Component with a Run: it runs while the app serves and ends with it.
type worker struct{ running, ended chan struct{} }

func (w *worker) ComponentName() string { return "worker" }

func (w *worker) Run(ctx context.Context) error {
	close(w.running)
	<-ctx.Done()
	close(w.ended)
	return nil
}

func TestAWorkerRunsWhileTheAppServesAndStopsAtShutdown(t *testing.T) {
	w := &worker{running: make(chan struct{}), ended: make(chan struct{})}
	app := bites.New()
	app.Manage(w)
	c := bitetest.New(t, app)
	<-w.running

	c.Shutdown()
	<-w.ended
}
```

### Jobs on the clock

A job made with [`job.Every`](../reference/app.md#jobevery) runs on the app's clock. A test gives the app a `bitetest.Clock` and advances it instead of sleeping. The same holds for `job.Cron`.

The first timer is armed before `bitetest.New` returns, so the first `Advance` cannot miss it. The job runs on a goroutine of its own, so `Advance` can return before it has finished. [`clk.Settle()`](../reference/bitetest.md#bitetestclocksettle) waits until every run the clock started has returned. The test then reads what the job did.

<!-- compiles: decls -->
```go
func TestThePurgeRunsAfterOneInterval(t *testing.T) {
	clk := bitetest.NewClock()
	var runs atomic.Int64
	app := bites.New(bites.Options{Clock: clk})
	app.Manage(job.Every("purge", time.Hour, func(context.Context) error { runs.Add(1); return nil }))
	bitetest.New(t, app)

	clk.Advance(time.Hour)
	clk.Settle()
	if runs.Load() != 1 {
		t.Fatalf("the purge ran %d times after an hour on the app's clock; want 1", runs.Load())
	}
}
```

## Holding the API document to a file

The document is the contract your clients are built from. A change to a handler's types changes it with no error. A property becomes nullable and required, a `default` is lost, a component takes another name, a field's schema turns into `{}`: each compiles and each breaks a client.

[`bitetest.Document`](../reference/bitetest.md#bitetestdocument) keeps the document in a file in the repository and fails when the app's differs.

<!-- compiles: decls -->
```go
func TestTheAPIDocumentIsTheOneInTestdata(t *testing.T) {
	app := newApp()
	app.OpenAPIInfo(bites.Info{Title: "Users", Version: "1"}) // leave out when newApp serves the document
	bitetest.Document(t, app, "testdata/openapi.json")
}
```

Record the file the first time, and again whenever you meant the change. Use the environment variable and no flag, so it works for one package or for `./...`:

```text
BITETEST_UPDATE=1 go test -run TestTheAPIDocumentIsTheOneInTestdata .
```

The diff of the file in review is then the diff of the contract. A file that does not exist fails the test instead of being written, so a first run in CI cannot pass by recording whatever it found. The message gives the command.

When the test fails, it names each change under a JSON Pointer (`~1` is a `/` in a path):

- `-` is what the file has and the app lost
- `+` is what the app added
- `~` is a value that moved

```text
bitetest.Document: the API document differs from testdata/openapi.json (2 changes, - is in the file, + is in the app):
	~ /components/schemas/User/properties/email/type: "string" -> "null"
	+ /paths/~1teams: {"get":{"operationId":"getTeams","responses":{"200":{"content":{"application/jso...
```

The document comes from [`App.OpenAPIDocument`](../reference/openapi.md#appopenapidocument), so the app needs an `Info`: from [`OpenAPI`](../reference/openapi.md#routeropenapi) where it serves the document, or from [`app.OpenAPIInfo`](../reference/openapi.md#appopenapiinfo) where it does not. It does not go through the server and cannot record a 401 from a middleware.

To compare two builds of an app (before and after a refactor) without a file, [`bitetest.DiffDocuments`](../reference/bitetest.md#bitetestdiffdocuments) takes the two sets of bytes and returns the same lines. See `examples/users/main_test.go` for the test in a program.

## Catching every refusal in a test

A route that cannot work is refused by [`App.Check`](../reference/app.md#appcheck), which returns every mistake of the app at once. A test that checks the app fails with the messages. It does not wait for the deploy. This is why `newApp` exists: `main` and the test call the same function.

<!-- compiles: decls -->
```go
func TestTheAppRegisters(t *testing.T) {
	if err := newApp().Check(); err != nil { // every mistake of the app, each with its line
		t.Fatal(err)
	}
}
```

A Provider whose dependency nothing provides, an Input whose path wildcard has no field and a middleware given a bad option are all refused here.

`bitetest.New` runs `Check` too. It also covers the middleware chain and the OpenAPI document, which is built when the app starts serving.

## Testing the text of a refusal

A refusal is a [`*RegistrationError`](../reference/app.md#registrationerror). `Check` returns every one of an app as [`RegistrationErrors`](../reference/app.md#registrationerrors), so a test reads the text of the error. It is an error, so `errors.As` finds it.

A mistake that depends only on the call (a nil handler, a zero Policy) panics at the call with the same error, which a test recovers.

<!-- compiles: decls -->
```go
type NoPath struct{}

func TestAPatternWithAWildcardNeedsAPathField(t *testing.T) {
	app := bites.New()
	app.Public().Get("/users/{id}", func(ctx context.Context, in NoPath) (User, error) {
		return User{}, nil
	})
	err := app.Check()
	if err == nil {
		t.Fatal("the route was accepted")
	}
	want := "GET /users/{id}: the pattern has {id}, but NoPath has no field tagged path:\"id\""
	if !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "registered at ") {
		t.Fatalf("got %q", err.Error())
	}
}
```

The message is the route, the reason and where the route was registered, so a test can pin all three:

```text
GET /users/{id}: the pattern has {id}, but NoPath has no field tagged path:"id"
	registered at users_test.go:59
```

Pin the start of the message and the presence of `registered at`, not the line number, which moves when the file does.

The same function checks the constructors of the [first-party middleware](./first-party-middleware.md) (a `CORS` with no origin), `Options.Limits` with a negative field, and a `Use` after `Check`.

## Testing a store you wrote

A store or a `Broker` of your own is held to the promises of its interface by a suite. A promise you did not read in the doc comment fails with its sentence.

`bitetest` has one suite for each:

- [`TestRateLimitStore`](../reference/bitetest.md#bitetesttestratelimitstore)
- [`TestSessionStore`](../reference/bitetest.md#bitetesttestsessionstore)
- [`TestIdempotencyStore`](../reference/bitetest.md#bitetesttestidempotencystore)
- [`TestBroker`](../reference/bitetest.md#bitetesttestbroker)

Each takes a function that returns a new store for each subtest (a new table, a new prefix), so no subtest hears another:

<!-- compiles-with: func newMyStore(*testing.T) limit.Store { return nil }; func newMySessions(*testing.T) session.SessionStore { return nil }; func newMyBroker(*testing.T) realtime.Broker { return nil } -->
<!-- compiles: decls -->
```go
func TestMyStoreKeepsTheContract(t *testing.T) {
	bitetest.TestRateLimitStore(t, func(t *testing.T) limit.Store { return newMyStore(t) })
	bitetest.TestSessionStore(t, func(t *testing.T) session.SessionStore { return newMySessions(t) })
	bitetest.TestBroker(t, bitetest.BrokerSuite{
		New: func(t *testing.T) (realtime.Broker, realtime.Broker) { return newMyBroker(t), newMyBroker(t) }, // two instances that reach each other
	})
}
```

The suites need nothing but the standard library and `bites`.

### A Broker across instances

A test of a `realtime.Topics` across instances uses [`bitetest.NewBroker`](../reference/bitetest.md#bitetestnewbroker). `app.Manage` takes it as a Component ([`Ready`](../reference/bitetest.md#bitetestbrokerready)). It delivers on the publisher's goroutine: a Publish has reached every Socket's queue when it returns, so `ExpectNothing` and a read need no wait.

`modules/pg/notify` and `modules/natsbroker` deliver on a goroutine of their own, and the order of events differs there. Call [`Async`](../reference/bitetest.md#bitetestbrokerasync) on the Broker for a test of a path that production reaches that way.

Call [`Settle`](../reference/bitetest.md#bitetestbrokersettle) on the Broker before asserting that a frame did not arrive. `ExpectNothing` alone passes before an asynchronous frame is queued.

- `Settle` returns once every queued delivery has run. The ping of `ExpectNothing` then waits for the connection side.
- So `broker.Publish(...)`, `broker.Settle()`, `outsider.ExpectNothing()` needs no sleep.
- `Settle` also covers deliveries that publish again.
- It panics when called from inside a subscription's callback.
- Reading the frame the test expects first still works.

Run `TestBroker` against the Broker in both modes if your own Broker's tests use both. `BrokerSuite` also takes the names `Accepts` must refuse and the largest payload the Broker carries, which are skipped when empty.

### Owner sessions

A store whose owner column is a foreign key to a users table cannot be saved under the owners the suite names ("alice", "bob"), and it refuses an empty owner. So `TestSessionStore` takes a third argument, a [`bitetest.SessionSuite`](../reference/bitetest.md#bitetestsessionsuite):

- Its `Owner` creates the real row for each name the suite asks for, after `newStore`, with that subtest's store. It returns the owner to save under.
- `NoEmptyOwner: true` skips the subtest about an empty owner and says so. That switch means the session type's `SessionOwner` must never return "", which `NewSessions` cannot check because the owner is read from each value at run time.

### What the suites hold

- The rate limit suite moves the `now` it gives `Take`, so it proves the store decides with that time and not its own clock.
- The session suite gives every call a context of an app on a `bitetest.Clock` and move that clock instead of sleeping. A session store judges expiry with `bites.Now(ctx)`. One that reads `time.Now()` finds the sessions of the suite expired at once and fails.
- A store that hands the expiry to a server, such as a Redis TTL, computes it as `expires` minus `bites.Now(ctx)`.
