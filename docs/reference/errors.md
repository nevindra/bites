# Errors

**The errors a handler returns to choose a status, the located errors a Validate method returns, the cause of a cancelled request, and the problem+json shape every error answer has.**

**Guide:** [errors](../guide/errors.md) · **Design:** [errors](../design/errors.md)

Every error answer the framework writes is `application/problem+json` with wire names ([ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)). There are two shapes. The 400 for a request that does not fit the Input lists its errors:

```json
{
  "title": "Bad Request",
  "status": 400,
  "detail": "path.id: expected an integer (and more)",
  "errors": [
    {"location": "path.id", "message": "expected an integer", "rule": "type"},
    {"location": "body.room", "message": "must be between 3 and 40 characters", "rule": "length", "min": 3, "max": 40},
    {"location": "body.items[2].qty", "message": "required", "rule": "required"}
  ],
  "truncated": true,
  "request_id": "9f3a..."
}
```

`detail` is made from the first entry: its `location`, a colon and its `message`, followed by ` (and 1 more)` with two entries (and so on), or ` (and more)` when the list was truncated. An entry with no location gives the message alone.

An entry has `location` and `message`, and may have `rule`, a machine-readable code, with `min` and `max` for the three rules that have bounds (a side the field does not bound, such as the top of `validate:"min=0"`, is left out; a `range` on a float type carries them as JSON numbers, `"min":0.01`), and a `format` member naming the format for the rule `format`. `type` is a value of the wrong type (a text value of a path, a query or a form that is not UTF-8 is one, with `expected valid UTF-8 text`), `required` a missing member, `length` a string outside its `min`, `max` or `len`, `range` an integer or a float outside its bounds, `items` a list outside its count, `members` a map outside its count (with `min` and `max`), `unique` an item that repeats an earlier one of a `unique` list (located at that item, no members), `multiple` a number that is not a multiple of its `multipleof` step (the step is the member `multiple`; a float `range` with `gt` or `lt` names that side `exclusive_min` or `exclusive_max` instead of `min` or `max`), `format` a string that is not of its checked format (`email`, `uri`, `hostname`, `ipv4`, `ipv6`, `ip`, `date`, `date-time` or `uuid`, `url` named `uri`; the entry names it in `format`), `pattern` a string that does not match its `pattern` tag (no bounds), `values` a value outside its `oneof`, and `readonly` a `Body` member only the server sends ([rule tags](./input.md#rule-tags)). A mistake with no code has no `rule` member, and an `Invalid` from `Validate` has none. A rule and its bounds never contain the client's value. Decision: [ADR 0012](../adr/0012-client-errors-are-400-problem-json.md).

Every other error answer (404, 405 with `Allow`, 413, 415, 431, 500, 503 and the status of a `StatusError`) has `title`, `status`, and `detail` when there is a message, and `request_id` as the last member when a middleware set one ([`RequestID`](./middleware.md#middlewarerequestid)). At most 20 errors are listed, with `"truncated": true` when there were more, and a message never echoes more than 64 bytes of the client's value. Decoding does not stop at the first error; a syntax error in a JSON body is the one that ends it. The two exceptions to 400 are about the request's form: a body the route does not accept is a 415 and a request over a limit is a 413 or a 431.

A handler's error is found through the whole chain (a `*StatusError`, or an error type with an `HTTPError` method, [`HasStatus`](#hasstatus)), so `fmt.Errorf("load user: %w", bites.NotFound("no user with id %d", id))` is a 404 and the outer text never reaches the client ([ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md)). Then the functions given to [`Options.ErrorMapper`](#optionserrormapper) are asked, for an error of a type the application does not own. Any error still without a status is a 500 with no message in the body, logged with the request. When the client disconnected, nothing is written and nothing is logged as an error. A `Timeout` answers 503 whatever the handler returned ([middleware](./middleware.md#timeout)). The framework maps no driver's errors: turning `sql.ErrNoRows` into a 404 is a line of the application's.

<!-- compiles: decls -->

```go
var errNoRows = errors.New("no rows")

func findUser(id int64) (string, error) {
	if id == 0 {
		return "", errNoRows
	}
	return "ada", nil
}

type GetUser struct {
	ID int64 `path:"id"`
}

func getUserName(ctx context.Context, in GetUser) (bites.Text, error) {
	name, err := findUser(in.ID)
	if errors.Is(err, errNoRows) {
		return bites.Text{}, fmt.Errorf("find user %d: %w", in.ID, bites.NotFound("no user with id %d", in.ID).WithCode("user_not_found"))
	}
	if err != nil {
		return bites.Text{}, err
	}
	return bites.Text{Body: name}, nil
}
```

Guide: [errors](../guide/errors.md).

## Status errors

### `StatusError`

```go
type StatusError struct {
	Status  int
	Message string
	// Has unexported fields.
}
```

StatusError is an error that carries its own HTTP status. A handler (or a Provider, a middleware, a `Validate` method) returns one, directly or wrapped with `%w`, and the answer has that status and `Message` as its `detail`. To read one from a returned error, use `errors.As(err, &se)` with `var se *bites.StatusError`. Upload reads return one for what the client got wrong (400, 408, 413, 431), so returning it answers correctly.

A `Status` below 400 or above 599 is answered as a 500 and logged, because it can only be a mistake.

### `StatusError.Error`

```go
func (e *StatusError) Error() string
```

Error returns `Message`, or the status and its text (`404 Not Found`) when the message is empty.

### `StatusError.Code`

```go
func (e *StatusError) Code() string
```

Code returns the machine-readable code set with [`WithCode`](#statuserrorwithcode), or `""` when the error has none and the answer carries no `code` member. It is how a test, an `ErrorMapper` or a middleware reads back what a constructor gave, without matching the message. The status and the message are the fields `Status` and `Message`, so they have no method.

### `StatusError.Member`

```go
func (e *StatusError) Member(name string) (any, bool)
```

Member returns the member that [`WithMembers`](#statuserrorwithmembers) gave, found by its wire name, and whether there is one. The wire name is the field's `json` tag name, or the snake_case or Go name of an untagged field (`BlockID` matches `block_id` and `BlockID`), including fields promoted from embedded structs. It is how a test, an `ErrorMapper` or a middleware reads back what an error sends without asserting the whole struct. The zero value, `nil` and `false`, is the answer for an error with no members, a name no field has, an unexported field, and a field written `json:"-"`. The value is the field as `WithMembers` received it, an `Opt` is not unwrapped, and the `code` of [`WithCode`](#statuserrorwithcode) is not a member: read it with [`Code`](#statuserrorcode).

<!-- compiles: decls -->

```go
type BlockDetails struct {
	BlockID int
}

func lastBlock(err *bites.StatusError) int {
	v, ok := err.Member("block_id")
	if !ok {
		return 0
	}
	return v.(int)
}
```

### `StatusError.WithCode`

```go
func (e *StatusError) WithCode(code string) *StatusError
```

WithCode returns a copy that also carries a machine-readable code, written as the problem+json member `code`: the string a client branches on, where `Message` is the text a person reads. Give it a stable snake_case name that says what happened, not a number. It comes after `detail` (and after the members of [`WithMembers`](#statuserrorwithmembers)), and before `request_id`. Every route's problem schema in the API document states the member. An empty code sends none, a second call replaces the first, and the receiver is not changed. A type given to `WithMembers` that has a field written as `code` wins over this method: the code of the type is left in the answer because the API document states it, `WithCode`'s is left out, and the clash is logged at `WARN`. The members `title`, `status`, `detail` and `request_id` were never open to an application; a member of any other name is a field of a struct given to [`WithMembers`](#statuserrorwithmembers) and stated with [`ErrorStatus`](./openapi.md#errorstatus), which is how the document knows it. Decision: [ADR 0088](../adr/0088-an-error-that-carries-data-states-its-type-with-error-status-and-sends-it-with-members.md).

<!-- compiles: body -->

```go
app.Public().Post("/orders/{id}/pay", func(ctx context.Context, in struct {
	ID int64 `path:"id"`
}) (bites.NoContent, error) {
	return bites.NoContent{}, bites.Conflict("order %d is already paid", in.ID).WithCode("order_paid")
}, bites.ErrorStatuses(409))
```

### `StatusError.WithMembers`

```go
func (e *StatusError) WithMembers[T any](members T) *StatusError
```

WithMembers returns a copy that also carries the fields of `members`, a struct, as problem+json members, written by the response codec: wire names by the app's naming policy, an empty `Opt` left out. They come after `detail`, then the `code` of [`WithCode`](#statuserrorwithcode), and before `request_id`. The route states the same type to the API document with [`ErrorStatus[T]`](./openapi.md#errorstatus), which refuses a field whose wire name is one of the problem's own (`type`, `title`, `status`, `detail`, `instance`, `errors`, `truncated`, `request_id`) at Registration. An error carries one `T`: a second call replaces the first. Members of a type no route states for that status are sent and logged at `WARN`, naming the option to give; a value that is not a struct, that the codec cannot write, or that is not written as a JSON object, is left out and logged at `ERROR`. The receiver is not changed. Allocations: none on a success; an error with members costs one more than one without. Decision: [ADR 0088](../adr/0088-an-error-that-carries-data-states-its-type-with-error-status-and-sends-it-with-members.md).

<!-- compiles: decls -->

```go
type StaleBlocks struct {
	Conflicts []string
}

func apply(ctx context.Context, in struct{}) (bites.NoContent, error) {
	return bites.NoContent{}, bites.Conflict("stale batch").WithMembers(StaleBlocks{Conflicts: []string{"b1"}})
}
```

### `StatusError.Header`

```go
func (e *StatusError) Header(name string) (string, bool)
```

Header returns the first value of the header called `name` that [`WithHeader`](#statuserrorwithheader) added, matched without regard to case, and whether there is one. The zero value is `""` and `false`: a nil receiver, an empty name, an error with no headers, and a name none of its headers has all return `""` and `false`. It is how a test, an `ErrorMapper` or a middleware reads back a header such as `Retry-After` or `WWW-Authenticate` without running the error through HTTP.

### `StatusError.WithHeader`

```go
func (e *StatusError) WithHeader(name, value string) *StatusError
```

WithHeader returns a copy whose answer also carries the response header `name: value`, after any it already carries. It is how a Provider, which answers only with an error, sends the `WWW-Authenticate` challenge of a 401 or the `Retry-After` of a 429. A header the engine writes itself (`Content-Type`, `Content-Length`, `Date`, `Connection`, `Transfer-Encoding`), or a name that is not an HTTP token, is left out and logged at Error; a CR, LF or NUL in the value is replaced by a space. The receiver is not changed.

```go
return User{}, bites.TooManyRequests("slow down").WithHeader("Retry-After", "30")
```

Guide: [security](../guide/security.md). Decision: [ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md).

### `HasStatus`

```go
type HasStatus interface {
	error
	HTTPError() *StatusError
}
```

HasStatus is implemented by an application's own error type to say which HTTP answer it is, so a handler returns it, wrapped or not, without converting it at each return: `func (e *NotFoundError) HTTPError() *bites.StatusError { return bites.NotFound("%s does not exist", e.What) }`. It is found by the same walk of the error chain as a [`StatusError`](#statuserror) (through `Unwrap` and through the branches of an `errors.Join`), and the nearer of the two wins: an application error wrapping a `StatusError` answers as itself, and a `StatusError` wrapping the application's error answers as the status error. The method returns the whole answer, so it may carry a code ([`WithCode`](#statuserrorwithcode)), members ([`WithMembers`](#statuserrorwithmembers)) and headers ([`WithHeader`](#statuserrorwithheader)) as a `StatusError` returned by a handler does. Build the value with [`NewError`](#newerror) or a named constructor. A nil return means the error has no answer of its own, and the walk goes on to the error it wraps. The answer's `detail` is the message of the returned value; the text of the errors that wrap it, and the error's own `Error()`, never reach the client. A status below 400 or above 599 is answered as a 500 and logged, as for `NewError`. A `Verify` function given to the auth Providers may return one, and a 401 gets its `WWW-Authenticate` challenge like a `StatusError`'s. The framework still maps no driver's errors: the application implements the method on its own type, or maps a type it does not own with [`Options.ErrorMapper`](#optionserrormapper).

### `RegistrationErrors.Unwrap`

```go
func (e RegistrationErrors) Unwrap() []error
```

Unwrap returns each mistake [`Check`](./app.md#appcheck) found as an error of its own, so `errors.As(err, &re)` with a `var re *bites.RegistrationError` reaches the first one, and a test that wants one mistake by its text reads it without parsing the list. The list itself is [`RegistrationErrors`](./app.md#registrationerrors), whose `Error` numbers each mistake (`1. GET /a/{id}: ...`) after the line `bites: N mistakes in the registration:`.

### `Options.ErrorMapper`

```go
ErrorMapper func(error) *StatusError
```

ErrorMapper is the field of [`Options`](./app.md#options) that gives the app a function that turns an error of a type the application does not own, and so cannot give an `HTTPError` method (a database driver's, say), into the answer it stands for. The function is given the error as it was returned, wrapped and joined as it came, so it uses `errors.Is` and `errors.As`, and returns a [`StatusError`](#statuserror), or nil for an error it does not know. The core knows no driver; the application writes the mapping:

```go
bites.Options{ErrorMapper: func(err error) *bites.StatusError {
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return bites.NotFound("no such record")
	case errors.As(err, &pg) && pg.Code == "23505":
		return bites.Conflict("already exists").WithCode("duplicate")
	case errors.As(err, &pg) && (pg.Code == "23503" || pg.Code == "23514"):
		return bites.BadRequest("the record breaks a rule")
	}
	return nil
}}
```

It is asked only when the error's chain has no `*StatusError` and no [`HasStatus`](#hasstatus), so an answer the application's own types give always wins, and it is asked for every error that is answered: a handler's, a Provider's (a `Verify` function's included), a middleware's, a stream's and a WebSocket upgrade's. It is not asked when the client has left. The answer is exactly a `StatusError`'s: the message is the `detail` and an empty one leaves it out, the code of `WithCode`, the members of `WithMembers` and `WithHeader` headers are sent, and the message of a 5xx is sent as written, so write one the client may read. A mapped 401 gets no `WWW-Authenticate` unless the mapper adds it with `WithHeader`.

Logging: a mapped 4xx is not logged, as a `StatusError` returned by a handler is not. A mapped 5xx is logged at Error with the original error, the status, the method and the path, because the mapper's message hides the reason. A status below 400 or above 599 is a 500 and is logged with the error, as for `NewError`. A function that panics is recovered: the panic and the original error are logged, the error is answered as unmapped (a 500 with no message).

It is one function: a module that maps errors of its own exports a function the application calls from its own. Nil maps nothing. It is the app's and not a Router's, because a driver's error means the same on every route.

Cost: none on a success, which stays at 2 allocations for a typed JSON request. On the error path a mapped error costs what the same `StatusError` returned by the handler costs; an unmapped error pays one call per function and, only if one panics, a deferred recover. Decision: [ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md).

### `NewError`

```go
func NewError(status int, format string, args ...any) *StatusError
```

NewError returns a StatusError for `status`, which should be 400 or above; any other status is answered as a 500 and logged. The message is `format` formatted with `args` as `fmt.Sprintf` does, and the client reads it as the `detail`; with no `args` it is `format` as written, so a percent sign in it reaches the client once. `go vet`, which `go test` runs, checks every constructor on this page as it checks `fmt.Errorf`: a verb with no argument, an argument no verb takes and a message from a variable with no `args` are reported, so write `NotFound("%s", msg)` for a message from data. Use it for a status that has no named constructor (423, 451); the named ones below cover the rest. State an answer with a constructor and not with a `&StatusError{...}` literal. The problem's `title` is the status's registered reason phrase (`NewError(423, "...")` is `Locked`), or `Status N` for a status IANA registers no phrase for.

### `BadRequest`

```go
func BadRequest(format string, args ...any) *StatusError
```

BadRequest is a 400 for a mistake the Input's types could not catch. Its answer carries the message as `detail` and an empty `errors` list, so it fits the API document's 400; a mistake of one field is [`InvalidAt`](#invalidat), which locates it.

### `Unauthorized`

```go
func Unauthorized(format string, args ...any) *StatusError
```

Unauthorized is a 401. It is what a Provider that authenticates returns ([providers](./providers.md#appprovide)). The value carries no `code`. What the client gets depends on who returns it:

| The 401 | `code` in the answer |
|---|---|
| made by the framework (a credential that is absent or not good, a session that ended) | `unauthorized` |
| returned, with no code, by a Provider that asks for a credential (`BearerCredential`, `APIKeyCredential`, `BasicCredential`) | `unauthorized`, added by the framework |
| returned, with no code, by any other Provider or by a handler | none: give `.WithCode("unauthorized")` |
| with a code of its own (`.WithCode`) | that code |

```go
// Asks for a credential: the answer carries "code":"unauthorized".
func userOfToken(ctx context.Context, token bites.BearerCredential) (User, error) {
	return User{}, bites.Unauthorized("the Bearer token is not valid")
}

// Asks for none: say the code.
func signedIn(ctx context.Context, _ struct{}) (Operator, error) {
	return Operator{}, bites.Unauthorized("not signed in").WithCode("unauthorized")
}

// In a test of a route that needs either:
c.Get("/me").Expect(401).Contains(`"code":"unauthorized"`)
```

### `Forbidden`

```go
func Forbidden(format string, args ...any) *StatusError
```

Forbidden is a 403.

### `NotFound`

```go
func NotFound(format string, args ...any) *StatusError
```

NotFound is a 404. The message is the `detail` the client reads, so the line that finds nothing says which one: `return Note{}, bites.NotFound("no note with id %d", in.ID)`.

### `Gone`

```go
func Gone(format string, args ...any) *StatusError
```

Gone is a 410: the resource was here and is not any more, and will not come back at this address. Use it for a one-time or expiring link that was used up or ran out (an invitation, a password reset, a magic link, a download link), so a client stops retrying and asks for a new one. Use [`NotFound`](#notfound) when the address may simply be wrong, or the resource may never have existed.

### `Conflict`

```go
func Conflict(format string, args ...any) *StatusError
```

Conflict is a 409.

### `PreconditionFailed`

```go
func PreconditionFailed(format string, args ...any) *StatusError
```

PreconditionFailed is a 412: a condition the request sent, such as `If-Match` with the version the client last read, does not hold for the resource now (RFC 9110 section 15.5.13). A handler that compares the version itself returns it, so the client reads the resource again instead of overwriting a change it has not seen. [`File`](./responses.md#file) answers 412 by itself for its own validators.

<!-- compiles: body -->

```go
app.Public().Put("/rooms/{id}", func(ctx context.Context, in struct {
	ID      int64  `path:"id"`
	IfMatch string `header:"If-Match"`
	Body    struct{ Name string }
}) (bites.NoContent, error) {
	if in.IfMatch != `"7"` {
		return bites.NoContent{}, bites.PreconditionFailed("the room changed since version 7 was read: read it again")
	}
	return bites.NoContent{}, nil
}, bites.ErrorStatuses(412))
```

### `PreconditionRequired`

```go
func PreconditionRequired(format string, args ...any) *StatusError
```

PreconditionRequired is a 428: the route changes a resource only when the request says which version it read, and this one sent no `If-Match` (RFC 6585 section 3). Return it when the header is missing, and [`PreconditionFailed`](#preconditionfailed) when it names an old version; the message says what to send. A required `Header` field would answer a missing `If-Match` with a 400 naming `header.If-Match`, which does not say which value to send, so an `Opt` field and this constructor are the way to say it.

<!-- compiles: body -->

```go
app.Public().Put("/notes/{id}", func(ctx context.Context, in struct {
	ID      int64             `path:"id"`
	IfMatch bites.Opt[string] `header:"If-Match"`
	Body    struct{ Text string }
}) (bites.NoContent, error) {
	tag, ok := in.IfMatch.Get()
	if !ok {
		return bites.NoContent{}, bites.PreconditionRequired(`send If-Match with the ETag you read, "3"`)
	}
	if tag != `"3"` {
		return bites.NoContent{}, bites.PreconditionFailed("the note changed since you read it: read it again")
	}
	return bites.NoContent{}, nil
}, bites.ErrorStatuses(412, 428))
```

### `UnprocessableEntity`

```go
func UnprocessableEntity(format string, args ...any) *StatusError
```

UnprocessableEntity is a 422, for an application that wants it; the framework itself answers every input mistake with 400.

### `TooManyRequests`

```go
func TooManyRequests(format string, args ...any) *StatusError
```

TooManyRequests is a 429. To send `Retry-After`, add it with [`WithHeader`](#statuserrorwithheader): `bites.TooManyRequests("slow down").WithHeader("Retry-After", "30")`.

### `ServiceUnavailable`

```go
func ServiceUnavailable(format string, args ...any) *StatusError
```

ServiceUnavailable is a 503.

### `MethodNotAllowed`

```go
func MethodNotAllowed(format string, args ...any) *StatusError
```

MethodNotAllowed is a 405, for a handler that decides by the resource's state that the method does not apply to it. A path with no route for the method is answered by the framework, with `Allow`.

### `RequestTimeout`

```go
func RequestTimeout(format string, args ...any) *StatusError
```

RequestTimeout is a 408: the client took too long to send what the handler waited for.

### `PayloadTooLarge`

```go
func PayloadTooLarge(format string, args ...any) *StatusError
```

PayloadTooLarge is a 413, for a size the handler checks after decoding (a decoded image, a count). The framework answers a body over its limit itself.

### `UnsupportedMediaType`

```go
func UnsupportedMediaType(format string, args ...any) *StatusError
```

UnsupportedMediaType is a 415, for a content the handler checks after decoding. The framework answers a `Content-Type` the route does not take itself.

### `InternalServerError`

```go
func InternalServerError(format string, args ...any) *StatusError
```

InternalServerError is a 500 that carries a message for the log: the client reads only the title, `Internal Server Error`, and the message goes to the error log with the whole chain, so a message built from an error (a table, a host) never reaches the client. An error that is not a `StatusError` is the same 500, so use this when a 500 needs its own words in the log. Every 5xx `StatusError` found in the chain, or mapped by `Options.ErrorMapper`, is logged at Error with the whole chain, the status, the method and the path; a 4xx is not logged.

### `NotImplemented`

```go
func NotImplemented(format string, args ...any) *StatusError
```

NotImplemented is a 501: the route is declared and the application does not do this yet.

### `BadGateway`

```go
func BadGateway(format string, args ...any) *StatusError
```

BadGateway is a 502: a service this one called answered with something unusable.

### `GatewayTimeout`

```go
func GatewayTimeout(format string, args ...any) *StatusError
```

GatewayTimeout is a 504: a service this one called did not answer in time.

## Located errors

### `Invalid`

```go
func Invalid[F any](field *F, format string, args ...any) *FieldError
```

Invalid is a located input error for the field `field` points to, from an Input's `Validate` method: the 400 lists it at the field's wire location (`path.id`, `query.limit`, `header.X-Token`, a `Form` member as `form.title`, `body.end`, `body.items[2].qty`), found from the field's address in the Input, so the location is the one the decoder itself gives and cannot drift from the field's name or tag. `field` must point into the Input that `Validate`'s pointer receiver points to: `&in.ID`, `&in.Body.End`, `&in.Body.Lines[2].Qty`, a member of a nested struct, an element of a slice or of a `,comma` list. `&in.Form` is `form`, `&in.Body` is `body` whatever its type, and an embedded struct whose fields all come from one source is that source (`query`); one that reads several sources has no location. The message is `format` formatted with `args` as `fmt.Sprintf` does, a short sentence about the field without the client's value. Several are returned together with `errors.Join`, and a located error wrapped with `%w` is found too. The 400 lists them in the order returned, within the same cap of 20 and the same `truncated`.

A pointer that is not into the Input (`Invalid(&local, ...)`, or a pointer into a copy, which is all a handler, a Provider or a middleware holds) cannot be located. It is a mistake of the code, answered 500 with the reason logged with `mistake=true` (which fails a [`bitetest`](./bitetest.md#bitetestnew) test), never a 400 that points nowhere. Those use [`InvalidAt`](#invalidat). A helper that `Validate` gives the Input, or a pointer into it, may use `Invalid` too. A generated application's `source_rules_test.go` fails for a `bites.Invalid` in a function no `Validate` method leads to.

`Validate` is a method of the Input, declared on the pointer receiver with the type `func() error`. It runs once, after every field has decoded without an error and before the handler, so it never sees a half-filled Input, and the pointer receiver is what lets `Invalid` find the field. It has no context and must not block; a check that needs a database is the handler's job. A nil `*FieldError` returned as an `error` is no error. An error from `Validate` with no located error in it is answered as a handler's error would be: its status if it carries one (`Conflict(...)`), else a 500 with no message, logged.

<!-- compiles: decls -->

```go
type Booking struct {
	Body struct {
		Start time.Time
		End   time.Time
	}
}

func (in *Booking) Validate() error {
	var errs []error
	if !in.Body.Start.After(time.Now()) {
		errs = append(errs, bites.Invalid(&in.Body.Start, "must be in the future"))
	}
	if !in.Body.End.After(in.Body.Start) {
		errs = append(errs, bites.Invalid(&in.Body.End, "must be after body.start"))
	}
	return errors.Join(errs...)
}
```

Refused at Registration:

| Mistake | Message (after the route label) |
|---|---|
| a `Validate` of another type | `WrongValidate has a Validate method of type func() string; it must be func() error on the pointer receiver, func (in *WrongValidate) Validate() error` |
| a value receiver | `ValueValidate.Validate has a value receiver, so it would run on a copy, and bites.Invalid(&in.Field, ...) would point into the copy: declare it func (in *ValueValidate) Validate() error` |
| a `Validate` on a `Body` or `Form` type | `BodyValidate.Body has a Validate method, but only the Input's Validate runs: move the checks to (*BodyValidate).Validate` |
| a `Validate` on a type nested in a `Body` or `Form` | `NestedValidate.Body.Items[]: bodyWithValidate has a Validate method, but only the Input's Validate runs: move the checks to (*NestedValidate).Validate` |

Allocations: a `Validate` that returns nil adds none (2 for a typed JSON request); one that fails with one `Invalid` allocates 3 ([ADR 0003](../adr/0003-the-trade-budget.md), [ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)).

Guide: [validation](../guide/validation.md).

### `InvalidAt`

```go
func InvalidAt(location, format string, args ...any) *FieldError
```

InvalidAt is a located input error by its wire location, for a handler, a Provider or a middleware that finds a field wrong only after a lookup (an order that names a product that does not exist): `bites.InvalidAt("body.sku", "names no product")`. They hold a copy of the Input, so a pointer into it, which `Invalid` needs, is not available. Found anywhere in the returned error's tree, it makes the answer the 400 that lists it, and a status elsewhere in the tree does not change that. `location` is written by hand in wire names (`path.id`, `query.limit`, `header.X-Token`, `body.items[2].qty`); write it as the problem+json prints it. The compiler cannot check it; [`bites vet`](./tools.md#bites-vet) reports a constant one the route's Input does not have. The message is `format` formatted with `args` as `fmt.Sprintf` does, a short sentence about the field without the client's value. It returns a `*FieldError`, never nil; add a rule code with [`WithRule`](#fielderrorwithrule). A location the route's Input does not have is still listed, and is logged at Error with `mistake=true`, which fails a [`bitetest`](./bitetest.md#bitetestnew) test unless [`ExpectMistake`](./bitetest.md#bitetestclientexpectmistake) covers it; a list index matches `[]`, and a location under a map, an XML body or a Provider's section is accepted.

### `FieldError`

```go
type FieldError struct {
	// Location is in wire names, never Go field names: body.name, query.limit, header.X-Token
	// (a header by its canonical name, which the naming policy does not touch, ADR 0011),
	// body.items[2].qty. Invalid finds it from the field's address; InvalidAt takes it as written.
	Location string
	// Message says what was expected. Write it as the framework's own are written: a short
	// sentence about the field, without the client's value in it.
	Message string
	// Rule is the machine-readable code a client branches on, written as the entry's "rule"
	// member; "" when there is none, and then the entry has no "rule". Set it with WithRule.
	Rule string
}
```

FieldError is one located input error: where in the request, and what is wrong with it. It is what `Invalid` and `InvalidAt` return (as a `*FieldError`) and what the 400 lists. To read the located errors out of a returned error, use `errors.As(err, &fe)` with `var fe *bites.FieldError`. On a WebSocket route, a message that did not decode is a `*MalformedError` whose `Errors` are `[]FieldError` located as `message.<field>` ([websocket](./websocket.md#malformederror)).

### `FieldError.WithRule`

```go
func (e *FieldError) WithRule(rule string) *FieldError
```

WithRule returns a copy that also carries a rule code, written as the `rule` member of the entry in the 400: the string a client branches on, where `Message` is the text a person reads. `bites.InvalidAt("body.sku", "no such product").WithRule("unknown_sku")` answers `{"location":"body.sku","message":"no such product","rule":"unknown_sku"}`. A second call replaces the first and the receiver is not changed. On the value `Invalid` returned it keeps the address, so the field is still located. The entry carries no `min` or `max`: those belong to the framework's rules.

The name is 1 to 64 bytes: a lower-case letter first, then lower-case letters, digits and underscores. It is refused at the call, as a panic naming the call, when it is not, and when it is one of the framework's own codes (`type`, `required`, `length`, `range`, `items`, `nonempty`, `positive`, `values`, `readonly`, `pattern`, `multiple`, `members`, `unique`, `format`), which a client reads with bounds a custom check does not send. The API document types `rule` as a string and lists the framework's codes in its description, since an application's own are values of it too. Decision: [ADR 0012](../adr/0012-client-errors-are-400-problem-json.md).

| Mistake | Message |
|---|---|
| a name that is not snake_case, or empty | `FieldError.WithRule: "Unknown SKU" is not a rule name: use 1 to 64 bytes of lower-case letters, digits and underscores, starting with a letter, such as "unknown_sku"` |
| one of the framework's codes | `FieldError.WithRule: "length" is one of the framework's own rule codes, which a client reads with bounds a custom check does not send: give your own name, such as "length_invalid"` |

### `FieldError.InvalidAddress`

```go
func (e *FieldError) InvalidAddress() uintptr
```

InvalidAddress returns the address `Invalid` was given, and 0 for an `InvalidAt`. It is for `modules/config`, which finds the setting an `Invalid` names by its address in the struct it loaded; an application reads `Location` and `Message`.

### `FieldError.InvalidMessage`

```go
func (e *FieldError) InvalidMessage() string
```

InvalidMessage returns the message, as the field `Message` does. It is the other half of what `modules/config` reads (see [`InvalidAddress`](#fielderrorinvalidaddress)).

### `FieldError.Error`

```go
func (e *FieldError) Error() string
```

Error returns the location, a colon and a space, and the message (`body.end: must be after body.start`).

## Cancellation

### `ErrClientGone`

```go
var ErrClientGone = reqctx.ErrClientGone
```

ErrClientGone is the cause of a request's context when the client disconnected while the handler ran ([ADR 0016](../adr/0016-the-handler-context-is-cancelled-on-disconnect.md)). Read it with [`Cause`](#cause), never with `context.Cause`, which cannot see it and returns `context.Canceled`; a generated application's `source_rules_test.go` fails for a call to `context.Cause`. When the cause is ErrClientGone and the handler returned an error, set no answer or panicked, nothing is written and the connection is closed; a value the handler returned is still written ([ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md)). Its text is `bites: client disconnected`.

### `Cause`

```go
func Cause(ctx context.Context) error
```

Cause reports why `ctx` was cancelled, or nil while it is live. For a request's context, and for a context derived from one with `WithValue`, `WithCancel` or `WithTimeout`, it is the request's own cause where `context.Cause` would only say `context.Canceled`: [`ErrClientGone`](#errclientgone) when the client left, [`ErrServerClosed`](./app.md#errserverclosed) when `Shutdown` cut a live stream, `context.DeadlineExceeded` after [`Timeout`](./middleware.md#timeout). A cause of the derived context's own, its deadline or the cause given to its cancel function, is reported as it is. For any other context it is `context.Cause`. It allocates nothing.

```go
if bites.Cause(ctx) == bites.ErrClientGone {
	return Empty{}, ctx.Err() // nobody is waiting
}
```
