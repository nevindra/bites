# Handlers

**Write a handler as a function from a context and one Input to a value and an error, and register it on a `Router`.**

**Reference:** [`App`](../reference/app.md) · **Design:** [Typed handlers](../design/typed-handlers.md)

## The shape of a handler

Every typed handler has this signature:

```go
func(ctx context.Context, in In) (Out, error)
```

`In` is a struct you declare, the Input. `Out` is what the client receives. The framework reads both types once, when the route is registered. A type that cannot work is refused then, not at the first request.

A handler with nothing to read takes `struct{}`. One with nothing to say returns [`NoContent`](../reference/responses.md#nocontent):

<!-- compiles: decls -->
```go
type Item struct {
	ID   int64
	Name string
}

type ListItems struct {
	Limit bites.Opt[int] `query:"limit" validate:"min=1"`
}

func listItems(ctx context.Context, in ListItems) ([]Item, error) {
	limit := in.Limit.Or(20)
	return []Item{{ID: 1, Name: "first"}}[:min(limit, 1)], nil
}

func ping(ctx context.Context, in struct{}) (bites.NoContent, error) {
	return bites.NoContent{}, nil
}
```

<!-- compiles: body -->
```go
app.Public().Get("/items", listItems)
app.Public().Get("/ping", ping)
```

Both are registered as plain functions. A function literal and a method value are registered the same way.

Routes are added with these methods of the [`Router`](../reference/app.md#router) that `app.Public()` or `app.Require(...)` gives. A Group of it has the same ones.

| Method | Registers |
|---|---|
| [`Router.Get`](../reference/app.md#routerget) | `GET` |
| [`Router.Post`](../reference/app.md#routerpost) | `POST` |
| [`Router.Put`](../reference/app.md#routerput) | `PUT` |
| [`Router.Patch`](../reference/app.md#routerpatch) | `PATCH` |
| [`Router.Delete`](../reference/app.md#routerdelete) | `DELETE` |
| [`Router.Head`](../reference/app.md#routerhead) | `HEAD` |
| [`Router.Options`](../reference/app.md#routeroptions) | `OPTIONS` |
| [`Router.Handle`](../reference/app.md#routerhandle) | any other method |

## The Input and its fields

An Input is a flat struct. Each field says where it comes from:

| Field | Reads |
|---|---|
| `path:"id"` | a path segment |
| `query:"page"` | a query parameter |
| `header:"X-Token"` | a request header |
| `cookie:"session"` | a cookie |
| `Body` or `Form` | the body: a struct, list, map, `[]byte`, `Raw[T]`, `Upload` or `BodyReader` |
| `bites.Request` | the read-only [request view](../reference/middleware.md#request), with no tag |
| any other untagged field | a provided type, which a Provider fills |

The tag is the exact wire name ([Source tags](../reference/input.md#source-tags)). Providers are in [Providers](./providers.md).

A struct of tagged fields may be embedded in an Input to share them between routes.

A plain field is required. `Opt[T]` may be absent. A decoding mistake is a 400 that names the field. [Requests](./requests.md) covers each source. [Validation](./validation.md) covers the [rule tags](../reference/input.md#rule-tags) and the rules a type cannot say.

## The output

A handler that returns a value answers **200** with that value as JSON. A struct, a slice, a map, a number or a string all work.

- An empty `Opt` field is left out of the JSON.
- A `Null` is written as `null`.
- A type that cannot be written as JSON is refused at Registration.

To answer another status, return a wrapper such as [`Created`](../reference/responses.md#created), [`NoContent`](../reference/responses.md#nocontent) or [`Redirect`](../reference/responses.md#redirect). Every wrapper also carries headers and cookies. See [Responses](./responses.md).

## Returning an error

An error return is the only way to answer with a failure status.

<!-- compiles: decls -->
```go
type GetItem struct {
	ID int64 `path:"id"`
}

var errNoRow = errors.New("no rows")

func findItem(ctx context.Context, id int64) (Item, error) {
	if id != 1 {
		return Item{}, errNoRow
	}
	return Item{ID: 1, Name: "first"}, nil
}

func getItem(ctx context.Context, in GetItem) (Item, error) {
	item, err := findItem(ctx, in.ID)
	if errors.Is(err, errNoRow) {
		return Item{}, bites.NotFound("no such item")
	}
	return item, err
}
```

```http
GET /items/2 HTTP/1.1

HTTP/1.1 404 Not Found
Content-Type: application/problem+json

{"title":"Not Found","status":404,"detail":"no such item"}
```

Return a [`StatusError`](../reference/errors.md#statuserror) made by a constructor such as [`NotFound`](../reference/errors.md#notfound), and the client gets that status with your message.

Return any other error, and the client gets a 500 with no message. The error is logged with the method and path.

The value you return alongside an error is dropped.

[Errors](./errors.md) covers the shapes of the answers, wrapping with `%w`, extra members and panics.

## Handlers that need a service

A service is a plain Go value, and a handler is a method on it. There is no container, no injection and no registry. The struct you build holds the database or client, and `items.Get` is a method value that carries it.

Declare the dependency as a small interface, and a test passes a fake.

<!-- compiles: decls -->
```go
type ItemStore interface {
	Find(ctx context.Context, id int64) (Item, error)
}

type Items struct {
	store ItemStore
}

func (s *Items) Get(ctx context.Context, in GetItem) (Item, error) {
	item, err := s.store.Find(ctx, in.ID)
	if errors.Is(err, errNoRow) {
		return Item{}, bites.NotFound("no such item")
	}
	return item, err
}

type memStore struct{}

func (memStore) Find(ctx context.Context, id int64) (Item, error) {
	return findItem(ctx, id)
}

func register(app *bites.App, store ItemStore) {
	items := &Items{store: store}
	app.Public().Get("/items/{id}", items.Get)
}
```

Registration reads the method's types exactly as it reads a function's.

What a request-scoped value needs, such as the signed-in user, is not a service. It is a Provider's job. See [Providers](./providers.md).

## The context

`ctx` is cancelled when the client goes away and when the handler returns. Hand it to every call that can block, such as a database query or an outgoing request, so work stops when nobody is waiting for the answer.

A handler that never looks at its context pays nothing for the watching. The watching starts the first time `Done` is used.

<!-- compiles: decls -->
```go
func slowSearch(ctx context.Context, in struct{}) (string, error) {
	select {
	case <-time.After(2 * time.Second):
		return "done", nil
	case <-ctx.Done():
		return "", ctx.Err() // the client left: nothing is written, nothing is logged as an error
	}
}
```

When the client disconnected, the framework writes nothing and does not log an error. Returning `ctx.Err()` is correct.

To tell a client that left from other cancellation, compare [`bites.Cause(ctx)`](../reference/errors.md#cause) with [`bites.ErrClientGone`](../reference/errors.md#errclientgone). `context.Cause` cannot see that cause and says `context.Canceled`.

Ending the context given to `ListenAndServe` does not cancel the context of a request in flight. The drain waits for it. The engine cancels the contexts of the requests it is closing itself: a live stream at once, the rest when the grace runs out. See [Deploying](./deploying.md).

A handler whose request has a deadline sees it as `context.DeadlineExceeded`. See [`Timeout`](../reference/middleware.md#timeout) in [First-party middleware](./first-party-middleware.md).

## What a handler must not do

A handler never holds a writer, because there is none. Status, headers, cookies and body all come from the value you return, and the framework writes the response once.

So a handler cannot write twice, set a header after the body, or send an error body and then a success body. A body written over time is a return type of its own, a [`Stream`](../reference/responses.md#stream). See [Streaming and SSE](./streaming.md).

Two smaller rules follow from the same design:

- **An Input is yours to keep.** Strings in it, a `[]byte` body and `ctx` are never reused for another request, so a goroutine may keep them. An `Upload`, a `Part`, a `StreamWriter` and a `Socket` are the exceptions. Each works only while the handler or its function runs, and fails with an error afterwards.
- **A handler with more than one answer returns a `OneOf` of them, not an interface.** A [`OneOf2`](../reference/responses.md#oneof2) to `OneOf4` is checked by the compiler and needs no option. A handler that returns an interface must declare each type with [`Returns`](../reference/responses.md#returns), and an undeclared one is a 500. See [Responses](./responses.md#answering-with-one-of-several-types).

## Where to go next

- [Routing](./routing.md): patterns, groups and the order a request goes through.
- [Requests](./requests.md): reading a path, a query, a header, a cookie and a body.
- [Responses](./responses.md): statuses, headers and cookies.
