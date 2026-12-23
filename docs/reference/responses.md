# Responses

**The values a handler returns to answer: JSON with a status, text, bytes, a file, a stream or server-sent events, with their headers and cookies.**

**Guide:** [responses](../guide/responses.md) · **Design:** [responses](../design/responses.md)

The response comes only from the return value; a handler never holds a writer ([ADR 0009](../adr/0009-the-response-comes-only-from-the-return-value.md)). A handler that returns a plain value `T` answers `200` with it as JSON. A handler whose whole return type is `*T` and that returns `nil, nil` answers a logged 500 with `mistake=true`, never a 200 `null`. Anything else is a type the handler returns: a status wrapper (`OK`, `Created`, `Accepted`, `NoContent`, `NotModified`), a redirect (`Redirect`, `RedirectPermanent`, `SeeOther`), a body that is not JSON (`Text`, `Bytes`, `File`), or a body written over time (`Stream`, `Events`). `OK`, `Created` and `Accepted` carry the version of their body in an `ETag` field, whose zero value sends none. Every wrapper has a `Header` and a `Cookies` field. Error statuses never come from the output type; they come from the returned error ([errors](./errors.md)).

A handler that can answer with more than one of these types returns a [`OneOf2`](#oneof2), [`OneOf3`](#oneof3) or [`OneOf4`](#oneof4) of them, which the compiler checks and which costs what a plain return costs; a handler that needs more than four, or an interface it already has, returns that interface and lists each type in [`Returns`](#returns). A pointer to a wrapper is accepted where the type is the wrapper's; a pointer to a `Stream`, `Events` or `File` is refused, and so is any of these as the Body of a wrapper.

Allocations: a plain typed JSON request is 2 (3 when the done channel of its context is used); a `OneOf` return is 2; an `OK` with an `ETag`, its 304, a tag made from the body and a `Created` with an `ETag` are 2; an interface return with `Returns` is 3; a `Stream` or `Events` is 4 a stream and 0 a write or an event; a `File` answer is 14 to 16 today, a ceiling of 16; a gzip-compressed answer is 2 ([ADR 0003](../adr/0003-the-trade-budget.md)).

What Registration refuses in an Output:

| Mistake | Reason in the message |
|---|---|
| an output JSON cannot write | `the output type cannot be written as JSON: chan int: a field of kind chan cannot be encoded` |
| a pointer type that holds itself, as `type P *P` | `the API description cannot describe the response P: P: P is a pointer type that holds itself, so the document cannot describe it: use a struct, a slice or a map type` (a list or a map that holds itself, as `type Tree []Tree`, is read, written and described) |
| `*Stream`, `*Events[T]` | `the handler returns *Stream; a stream is returned by value, because its function and its writer live for one response` |
| a Stream or Events as a wrapper's Body | `Events[User] is the Body of OK; a stream is the whole return type, not the body of a wrapper (its status and headers are its own fields)` |
| a HEAD route that returns a stream | `a HEAD route cannot return a stream: its answer has no body to stream` |
| `*File`, or a File as a wrapper's Body | `the handler returns *File; a File is returned by value, because the answer is built from its fields once` |
| an interface output with no `Returns` | see [`Returns`](#returns) |
| a `OneOf` variant that cannot be a return type, or a `OneOf` anywhere but the whole return type | see [`OneOf2`](#oneof2) |
| a tag another framework reads, at any depth of the type: a description (`doc`, `deprecated`, `nullable`), the values or the form of a member (`enum`, `format`), a bound (`minLength`, `maximum`) | `Order.State has a enum tag, which bites does not read: the values a field may hold are validate:"oneof=draft published"` |
| `json:",omitempty"` on a pointer, an interface, an `Opt` or a `Null`, at any depth of an answer, an event, a Socket's message or an [`ErrorStatus`](./openapi.md#errorstatus) type | `Order.Note is tagged ,omitempty on a *string, so a value written as "", [], {} or null is left out, not only a nil: write json:",omitzero", which leaves out only a nil` |
| a `validate` or `pattern` tag on a pointer | `Order.State: validate:"oneof=a b": a rule is not read on *string, which holds a pointer: write bites.Opt[string] (left out when unset) or bites.Null[string] (written as null), and keep the tag` |
| a struct with a `Body` and a field tagged `header` | `Output.ETag has header:"ETag" beside a Body, but an answer is written whole as JSON, both members in it: return bites.OK[T] with the value of Body as its Body and the header in its Header` |
| an XML struct an encoder cannot write | `the output type cannot be written as XML: Order.Qty has no xml tag; ...`, the refusals of an XML Body ([input](./input.md#body-types)) |

**An XML answer.** A plain return value, or the `Body` of `OK`, `Created` or `Accepted`, whose type is a struct with an `XMLName xml.Name` field is written as XML with `Content-Type: application/xml; charset=utf-8` ([ADR 0120](../adr/0120-a-struct-with-an-xmlname-is-an-xml-body-read-by-a-plan-of-our-own-over-rawtoken.md)): no XML declaration, the root element with its namespace as `xmlns`, attributes, the text of a `,chardata` member, `a>b` as nested elements, an absent `Opt` left out, a list as repeated elements, text escaped as `xml.EscapeText` does. A type with `MarshalText` or `AppendText` is written as text, with or without `UnmarshalText`. A value that cannot be written (a `MarshalText` error, a `NaN` or infinite float) is a 500 whose log names the field. An attribute tagged with the `xml` namespace is written `xml:lang`. The tag names each element, not the value of `XMLName`. Errors are still problem+json, and a route answers in one format: there is no `Accept` negotiation. The API document states the answer as `application/xml` with the OpenAPI `xml` object.

Guide: [responses](../guide/responses.md), [conditional requests](../guide/conditional-requests.md). Decisions: [ADR 0013](../adr/0013-other-statuses-are-wrapper-types.md), [ADR 0089](../adr/0089-an-answer-carries-a-validator-and-a-write-checks-the-version-it-read.md), [ADR 0043](../adr/0043-cookies-and-bodies-other-than-json.md), [ADR 0030](../adr/0030-streaming-is-a-return-type.md).

<!-- compiles: decls -->

```go
type Item struct {
	ID   int64
	Name string
}

type CreateItem struct {
	Body struct{ Name string }
}

func createItem(ctx context.Context, in CreateItem) (bites.Created[Item], error) {
	it := Item{ID: 7, Name: in.Body.Name}
	out := bites.Created[Item]{Body: it, Location: "/items/7", ETag: bites.ETagOf("1")}
	out.Header.Set("Cache-Control", "no-store")
	out.Cookies = []bites.SetCookie{{Name: "last", Value: "7"}}
	return out, nil
}
```

## JSON with a status

### `NewOK`

```go
func NewOK[T any](body T) OK[T]
```

NewOK is an `OK` of `body` with no `ETag`, `Header` or `Cookies`; set them on the value it returns, or write the `OK[T]` literal. The type argument is inferred from `body`, so `return bites.NewOK(user), nil` names no type twice. It is for a handler that returns `OK[T]` for its headers on some answers and a plain body on others; a handler whose every answer is bare returns `T`.

### `OK`

```go
type OK[T any] struct {
	Body    T
	ETag    ETag
	Header  Header
	Cookies []SetCookie
}
```

OK is a 200 with a JSON body and, if given, its `ETag`, headers and cookies. A plain `T` is an `OK[T]` with none of them.

A non-zero `ETag` is sent in the `ETag` header ([ADR 0089](../adr/0089-an-answer-carries-a-validator-and-a-write-checks-the-version-it-read.md)). On a GET or HEAD whose `If-None-Match` names the tag (weak comparison, a list, or `*`), the answer is a 304 with the `ETag`, the `Cache-Control`, `Content-Location`, `Expires` and `Vary` of `Header`, the cookies and no body, and when the tag is a version ([`ETagOf`](#etagof)) the body is not even encoded. On any other method the tag is only sent, so a PUT can answer with the new version of the record it changed. The tag has one place: an `ETag` in `Header` of an `OK`, a `Created` or an `Accepted` is a logged 500 that names the field, and so is a version that cannot be in a tag. The API document states `ETag` as an optional header of the 200, and a 304 on a GET or HEAD route. An `OK` with an `ETag` is a plain 2-allocation answer, and may be a variant of a `OneOf` or a type given to `Returns`.

<!-- compiles: decls -->

```go
type Room struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Version int64  `json:"version"`
}

func getRoom(ctx context.Context, in struct {
	ID int64 `path:"id"`
}) (bites.OK[Room], error) {
	r := Room{ID: in.ID, Name: "lobby", Version: 7}
	return bites.OK[Room]{Body: r, ETag: bites.ETagOf(strconv.FormatInt(r.Version, 10))}, nil
}
```

### `Created`

```go
type Created[T any] struct {
	Body     T
	Location string
	ETag     ETag
	Header   Header
	Cookies  []SetCookie
	// Has unexported fields.
}
```

Created is a 201 with a JSON body and, when `Location` is not empty, the `Location` of what was made. An empty `Location` sends the 201 with no header, for a record that no route shows, and the API document states the header as optional on every route that may answer a `Created` ([ADR 0013](../adr/0013-other-statuses-are-wrapper-types.md)). Where a route shows the record, build the `Location` with [`Route.URL`](./app.md#routeurl), so it cannot drift from the pattern ([ADR 0107](../adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md)): `bites.NewCreated(n, h.show.URL(GetNote{ID: n.ID}))`. A `URL` that cannot be built (the zero `Route`, an empty path value, a route checked by `SignedBy`) panics with a `*LinkError` naming the route and the field, which is a logged 500, so return the handler's error before building it: a failed write leaves an empty record, and an empty string ID is an empty path value. A PUT that creates the record at its own URL gives that URL. A non-zero `ETag` is sent in the `ETag` header, never with a 304, since a 201 answers a write.

<!-- compiles: decls -->

```go
type Note struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type GetNote struct {
	ID int64 `path:"id"`
}

type CreateNote struct {
	Body struct{ Title string }
}

type Notes struct {
	show bites.Route[GetNote] // assigned from app.Public().Get("/notes/{id}", notes.Get)
}

func (h *Notes) Create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	n := Note{ID: 7, Title: in.Body.Title}
	return bites.NewCreated(n, h.show.URL(GetNote{ID: n.ID})), nil
}
```

### `NewCreated`

```go
func NewCreated[T any](body T, location string) Created[T]
```

NewCreated is a `Created` of `body` whose `Location` is `location`; `""` sends no `Location` header. `ETag`, `Header` and `Cookies` are left unset: set them on the value it returns, or write the `Created[T]` literal. The type argument is inferred from `body`.

### `Accepted`

```go
type Accepted[T any] struct {
	Body     T
	Location string
	ETag     ETag
	Header   Header
	Cookies  []SetCookie
}
```

Accepted is a 202 with a JSON body: the work was taken and is not done. `Location`, when not empty, is sent in the `Location` header and says where the client asks how the work is going; the API document states it as an optional header of the 202. A non-zero `ETag` is sent in the `ETag` header.

### `NewAccepted`

```go
func NewAccepted[T any](body T) Accepted[T]
```

NewAccepted is an `Accepted` of `body` with no `Location`, `ETag`, `Header` or `Cookies`; set them on the value it returns, or write the `Accepted[T]` literal. The type argument is inferred from `body`.

### `NoContent`

```go
type NoContent struct {
	Header  Header
	Cookies []SetCookie
}
```

NoContent is a 204 with no body.

### `NotModified`

```go
type NotModified struct {
	Header  Header
	Cookies []SetCookie
}
```

NotModified is a 304 with no body. Put the validators (`ETag`) the client should keep in `Header`.

### `ETag`

```go
type ETag struct {
	// Has unexported fields.
}
```

ETag is the validator of one version of what an answer holds (RFC 9110 section 8.8.3): the opaque version a client sends back in `If-None-Match` to ask "has it changed?" and in `If-Match` to say "change it only if it is still this". It is the `ETag` field of an [`OK`](#ok), a [`Created`](#created) and an [`Accepted`](#accepted), and its version is the text an [`IfMatch.Check`](input.md#ifmatchcheck) compares. It is made by [`ETagOf`](#etagof), [`WeakETagOf`](#weaketagof) or [`ETagOfBody`](#etagofbody), and its fields are not exported, so a tag with no version cannot be written as a literal. The zero `ETag` is no tag: the answer sends none. A version that cannot be in a tag (empty, over 128 bytes, a double quote or a character that is not visible) is a logged 500, because it is a value the handler computes and Registration cannot see it. Two `ETag`s are equal with `==` when they hold the same version the same way.

### `ETagOf`

```go
func ETagOf(version string) ETag
```

ETagOf is the strong tag of `version`: a record's version counter, its update time, or a digest of what the answer shows, 1 to 128 visible characters without a double quote, so `"3"`, `"2026-11-17T10:00:00Z"` and `"9f86d0"` are all fine. The framework puts the quotes on. A strong tag is the one a write can be made conditional on with `If-Match`; the framework's gzip weakens a strong tag it compresses ([ADR 0031](../adr/0031-gzip-only-and-off-by-default.md)).

### `WeakETagOf`

```go
func WeakETagOf(version string) ETag
```

WeakETagOf is the weak tag of `version` (`W/"3"`): two answers with it mean the same and are not necessarily the same bytes. It is for a cache that revalidates a read, never for a write. The version is checked as `ETagOf`'s is.

### `ETagOfBody`

```go
func ETagOfBody() ETag
```

ETagOfBody asks the framework to make the tag from the JSON it writes: a weak tag of a SHA-256 of the body, cut to 128 bits and written in 22 characters of base64url, the same on every instance and across restarts. It costs one pass over the encoded body (about 0.4 ns a byte) and no allocation, and a 304 saves the write and not the encode. It is for a client that revalidates a read when the handler has no version of its own; it is not the version of a write, because the handler does not know it: give `ETagOf(version)` when a client will send the tag back in `If-Match`. A body that changes on every encode (a server time, an unordered list) gives a new tag every time.

### `Redirect`

```go
type Redirect struct {
	Location string
	Header   Header
	Cookies  []SetCookie
}
```

Redirect is a 307 Temporary Redirect to `Location`: the client asks there this time, with the same method and body. The redirects are three types, one per status, so the status is the type and the API document states it at Registration ([ADR 0013](../adr/0013-other-statuses-are-wrapper-types.md)); 301 and 302 are not offered, because a client may turn the POST they answer into a GET, which 303, 307 and 308 each say plainly. An empty `Location` is a logged 500 naming the route: `GET /old: a Redirect has an empty Location: a redirect names where to go, so set Location`.

### `RedirectPermanent`

```go
type RedirectPermanent struct {
	Location string
	Header   Header
	Cookies  []SetCookie
}
```

RedirectPermanent is a 308 Permanent Redirect to `Location`: the resource has moved, and the client asks there from now on, with the same method and body. An empty `Location` is a logged 500, as for `Redirect`.

### `SeeOther`

```go
type SeeOther struct {
	Location string
	Header   Header
	Cookies  []SetCookie
}
```

SeeOther is a 303 See Other to `Location`: the client fetches it with a GET, the answer to a POST that sends a browser to the page of what it made. An empty `Location` is a logged 500, as for `Redirect`.

## Other bodies

### `Text`

```go
type Text struct {
	Body    string
	Header  Header
	Cookies []SetCookie
}
```

Text is a 200 with a plain text body, `Content-Type: text/plain; charset=utf-8`. The body is written as it is, not as a JSON string.

### `Bytes`

```go
type Bytes struct {
	ContentType string
	Status      int
	Body        []byte
	Attachment  string
	Header      Header
	Cookies     []SetCookie
}
```

Bytes is a body of any content type, a 200 unless `Status` says otherwise. The content type is a value the handler computes, and Registration sees only the type `Bytes`, never a value, so an empty `ContentType` cannot be refused there; it is checked per response, and an empty one, or one that is not `type/subtype` or holds a control character, is a 500 and logged (`a Bytes has the content type "", which is not type/subtype`). A route whose type is the same on every answer states it with [`MediaType`](./openapi.md#mediatype), which puts it in the API document. The bytes are copied into the response before the handler's return value is gone. In the API document its content is `*/*` with no schema.

`Status` is the response status; zero means 200. It must have a body, so 1xx, 204, 304 and anything outside 200 to 599 are a logged 500 (`a Bytes has status 204; it must be a status that has a body, 200 to 599 except 204 and 304`), checked per response. An error status is for a protocol that fixes the body of its error, such as OAuth's `{"error": ...}`. An application's own error is returned as an [error](./errors.md), which is problem+json.

The API document states a 200 for a `Bytes`. State the error body with [`ErrorBody[T](status)`](./openapi.md#errorbody), for a `Bytes` or a [`Stream`](#stream). Without it, [`bitetest`](./bitetest.md) reports the error status as contract drift.

`Attachment`, when it is not empty, makes the answer a download saved under that name, as on a [`File`](#file).

### `File`

```go
type File struct {
	ContentType string
	Attachment  string
	Header      Header
	Cookies     []SetCookie
	// Has unexported fields.
}
```

File is a 200 whose body is a file, sent with its `Content-Length` and `Last-Modified` and read in chunks as it is written: a file is never held whole in memory. A `File` is made by one of four constructors, [`FileRoot`](#fileroot), [`FileFS`](#filefs), [`FileOpen`](#fileopen) and [`FileBytes`](#filebytes), each of which says where the file is, so a `File` with no source or two cannot be written; the result's `ContentType`, `Attachment`, `Header` and `Cookies` are then set as fields. The zero `File` has no source, and is a 500 logged as `a File was not made by a constructor, so it says no file: make it with bites.FileRoot, FileFS, FileOpen or FileBytes, then set its ContentType, Attachment, Header and Cookies` (a `File` is a return value, so it cannot be refused at Registration).

<!-- compiles: body -->

```go
var invoices *os.Root // os.OpenRoot("invoices") when the app starts
name := "invoice-7.pdf"
f := bites.FileRoot(invoices, name)
f.ContentType, f.Attachment = "application/pdf", name
_ = f
```

- `ContentType` is used when given; otherwise the type of the extension of the file's name, and `application/octet-stream` when that has none. A `Content-Type` in `Header` replaces both.
- `Attachment`, when it is not empty, makes the answer a download saved under that name: `Content-Disposition: attachment` with the name written by the standard library's `mime.FormatMediaType`, quoted, and as `filename*` (RFC 2231) when it is outside ASCII or holds a line break or invalid UTF-8, so no name can split the response. Only the part after the last `/` or `\` is used, so the file's name itself can be given (`reports/q3.pdf` is saved as `q3.pdf`); a name with nothing left (`dir/`, `.`, `..`) sends `attachment` alone. It is sent on a 200 and a 206, not on a 304. A `Content-Disposition` in `Header` replaces it. Empty sends none, and the browser shows the file when it can.
- A HEAD request gets the head with the same `Content-Length` and no body.
- Validators: a file with a modification time is sent with `Last-Modified` and a strong `ETag` of that time in nanoseconds and the size, both in hex (`"18e3f01f9870d1c7-493e0"`); a file with none (an `embed.FS`) gets neither. An `ETag` or `Last-Modified` in `Header` replaces the made one in the answer and in every comparison; an `ETag` there that is not an entity-tag is a 500, logged.
- Conditional requests, in RFC 9110's order: a failed `If-Match` or `If-Unmodified-Since` is a 412 problem+json; a matching `If-None-Match`, or an `If-Modified-Since` at or after the file's time, is a 304 with the validators and the cache headers of `Header` and nothing opened (a 412 on a method other than GET and HEAD).
- Ranges: a GET with one byte range is a 206 with `Content-Range`, or a 416 problem+json with `Content-Range: bytes */size` when it starts past the end. Several ranges, another unit, a range that does not parse, a range on HEAD, and one whose `If-Range` no longer names the file are ignored and the whole file sent. Every 200 says `Accept-Ranges: bytes`; `Accept-Ranges: none` in `Header` turns ranges off. Decision: [ADR 0064](../adr/0064-a-file-answers-its-own-conditional-and-range-requests.md).
- A file whose size differs from the first stat when it is opened is a 500; one that shrinks while being sent closes the connection after the bytes that existed.
- Middleware sees a File as a `Response` with `Streaming()` true and `Size()` 0.

Guide: [files](../guide/files.md).

### `FileRoot`

```go
func FileRoot(root *os.Root, name string) File
```

FileRoot is the file `name` inside `root`, slash separated, and may come from the client. An `os.Root` cannot leave its directory: a `name` with `..`, a symbolic link that points out and an absolute `name` are refused by the operating system call. A `name` that is not valid (a NUL byte, a name too long, a file used as a directory, a loop of symbolic links), a file that does not exist, or one that is not a regular file is the same 404 problem+json for each, so an answer does not say which files exist. Any other failure to read the file is a 500, logged. A nil `root` is a 500 logged as `FileRoot was given a nil *os.Root: open the directory with os.OpenRoot when the app starts`. A hidden name inside `root` (`.env`, `.git/config`) is served, unlike by [`Static`](#static): a handler whose name comes from the client refuses a part that starts with a dot itself.

### `FileFS`

```go
func FileFS(fsys fs.FS, name string) File
```

FileFS is the file `name` inside `fsys`, an `embed.FS` or any `fs.FS`; `name` is checked with `fs.ValidPath` before it reaches `fsys`, and is answered as `FileRoot`'s is. What a symbolic link does is `fsys`'s own rule: `os.DirFS` follows one that points out of its directory, so use `FileRoot`, or `root.FS()`, where that matters. A nil `fsys` is a logged 500. A hidden name inside `fsys` is served, unlike by [`Static`](#static): a handler whose name comes from the client refuses a part that starts with a dot itself.

### `FileOpen`

```go
func FileOpen(name string, size int64, modTime time.Time, open func(ctx context.Context) (io.ReadSeekCloser, error)) File
```

FileOpen is a body that is not in a file system (an object in S3, GCS or a database): `size` bytes, last changed at `modTime`, opened by `open` only when a body is to be sent, with the request's context, which is cancelled when the client leaves. A HEAD, 304, 412 and 416 do not call it. `open` returns a reader at the start that is `Seek`ed for a range and closed by the answer; what is sent is what its `Read` returns, and only an `*os.File` itself may be sent with `sendfile(2)` instead, never a type that embeds one; a reader whose length differs from `size` is a 500 logged with both numbers (`a FileOpen's open returned 3 bytes and its size says 0: the size given to FileOpen must be the length of what open returns`), and so is a negative `size` and a nil `open`. An error returned by `open` is resolved like a handler error first (located field errors, `*StatusError`, `HasStatus` and `Options.ErrorMapper`, carrying `code`, `WithMembers`, `WithHeader` and 500 detail redaction); otherwise an error that `Is(fs.ErrNotExist)`, `fs.ErrInvalid` or `fs.ErrPermission` is a 404, and any other is a 500, logged. `name` is not looked up: it gives the type by its extension and a name for `Attachment`, and may be empty. A zero `modTime` gives no `Last-Modified` and no made `ETag` (put an `ETag` in `Header`).

### `FileBytes`

```go
func FileBytes(name string, content []byte, modTime time.Time) File
```

FileBytes is a file already in memory: `content` is the whole body, nil or empty for an empty one, and must not be modified until the answer is sent. `name` and `modTime` are as for `FileOpen`. It is served with ranges and validators as any `File` is, which a [`Bytes`](#bytes) is not.

## Static files

A directory of files served under a prefix, every file answered as a [`File`](#file) is. Decision: [ADR 0065](../adr/0065-static-files-are-a-route-with-twins-cache-rules-and-a-fallback-that-never-hides-a-404.md).

### `Static`

```go
type Static struct {
	Root      *os.Root
	FS        fs.FS
	Index     string
	Fallback  string
	MaxAge    time.Duration
	Immutable func(name string) bool
	Dotfiles  bool
}
```

Static is the directory and its rules. Every regular file under the directory is served except a hidden one: a path with a part that starts with a dot (`.env`, `.git/config`, `docs/.cache/x`) is answered as a file that does not exist, from any source, and its access log line says `static=hidden`. `.well-known` is not hidden. Everything else in the directory is published, so give the directory the build writes and keep other files outside it. A `//go:embed` of a directory leaves out the names that start with `.` or `_` unless it says `all:`.

- `Root` and `FS`: exactly one says where the files are; an `embed.FS`, and any `fs.FS` whose files have no modification time (`fs.Sub` of an `embed.FS`), is read once at Registration, each file hashed into a strong `ETag` and its twins known, so a request makes no stat. Any other source is looked at on each request.
- `Index` is the file answered for a path that ends in a slash, the bare prefix included; `index.html` when empty. A directory named without its slash is a 404, never a redirect, and no directory is listed.
- `Fallback` is the file a single-page application answers for a path that names no file. It is answered only for a GET or HEAD whose `Accept` lists `text/html`, whose last segment has no extension, and whose first segment under the prefix is not one another route of the app uses, so an API's unknown path keeps its 404. Empty is no fallback.
- `MaxAge` is the `max-age` of a name with no content hash; zero sends `no-cache`. It is written in whole seconds, so a fraction is dropped (1500 ms is `max-age=1`), and a value under a second is refused. A name with a content hash is always `max-age=31536000, immutable`, and the index and fallback always `no-cache`.
- `Immutable` reports whether a name holds a content hash; nil is the default rule: one part of the base name, between dots or dashes, of 8 to 64 characters that is lower-case hex with a digit and a letter, or letters and digits with an upper-case letter and a digit (`app-3f2a1b9c.js`, `index-BxR3k9aQ.js`, `chunk-ABCD1234.js`).
- `Dotfiles` serves hidden files too. False, the zero value, answers a hidden path as a missing file, so `Fallback` applies to it as to any other: a browser loading `/.git/config` gets the fallback page, and `/.env`, which has an extension, is a 404.

Precompressed twins: `app.js.br`, `app.js.zst` and `app.js.gz` beside `app.js` are answered by the weights of `Accept-Encoding` (br, then zstd, then gzip on a tie), with `Content-Encoding` and the type of `app.js`; every answer of a type that may have one (not an image, a video, a font or an archive) says `Vary: Accept-Encoding`. Where files can change, every request looks at the file, so one replaced or removed is never answered with an earlier twin. A twin whose modification time is before the file's (to the second) is not served and is logged once. Which twins a file has is looked for once per version of the file (its size and time), so a twin added later beside an unchanged file is found after a restart. Every missing, invalid or forbidden name is the same 404 problem+json as `File`'s; any other failure to read a file, its twins included, is a 500, logged.

### `Router.Static`

```go
func (r *Router) Static(prefix string, s Static, opts ...RouteOption)
```

Static adds `GET prefix/{path...}` (and HEAD) serving `s`, below the Router's own prefix: `prefix` is `/` for the root of the Router, or a path that starts with a slash, does not end with one and has no wildcard. A more specific route wins over it, it runs the Router's policies before a file is looked for, the app's middleware and those given with `Use`, and it is left out of the API document. Refused at Registration, each a row of the refusal table:

| Mistake | Message (after `Static <prefix>: `) |
|---|---|
| both or neither of `Root` and `FS` | `give exactly one of Root and FS` |
| a prefix that is not `/` and has no leading slash, a trailing slash or a wildcard | `the prefix is "/" or starts with a slash, does not end with one, and has no wildcard` |
| an `Index` with a slash | `Index "pages/index.html" is not a plain file name: give a name with no slash, such as index.html` |
| a `Fallback` that is not a valid name | `Fallback "../index.html" is not a file name inside the directory` |
| a `Fallback` that is not a regular file in the directory | `Fallback "index.html" is not a regular file in the directory: a fallback that does not exist would answer every navigation with a 404` |
| a `Fallback` that the file system fails to read | `Fallback "index.html" could not be read: <the error>` |
| a negative `MaxAge`, or one under a second | `MaxAge(500ms) is not a cache lifetime: give whole seconds, or zero for no-cache` |
| an `Index` that is hidden, without `Dotfiles` | `Index ".index.html" is a hidden file, which Static does not serve: name a file that does not start with a dot, or set Dotfiles to serve hidden files` |
| a `Fallback` with a hidden part, without `Dotfiles` | `Fallback ".app/index.html" is a hidden file, which Static does not serve: name a file with no part that starts with a dot, or set Dotfiles to serve hidden files` |
| `Summary`, `Description`, `OperationID` or `Returns` | `Summary, Description, OperationID and Returns describe an operation of the API document, which leaves static files out: drop them, or give them to a typed route` |
| `ErrorStatuses`, `ErrorStatus`, `ErrorBody`, `MediaType` or `SendsHeader` | `ErrorStatuses states answers in the API document, which leaves static files out: give it to the typed routes instead` |
| a body, query or WebSocket option, or `Undocumented` | `MaxBody bounds a request body, but a Static route reads none: it serves files. Drop MaxBody, or give it to a route whose Input has a Body or Form field` (one for each option, [the list](./app.md#routerdefaults)) |

A static route that conflicts with another route is refused by the router, as any route is.

<!-- compiles: body -->

```go
root, err := os.OpenRoot("dist")
if err != nil {
	panic(err)
}
app.Public().Static("/", bites.Static{Root: root, Fallback: "index.html"})
```

## Headers and cookies

### `Header`

```go
type Header map[string][]string
```

Header is the response headers a wrapper carries. The framework adds `Date`, `Content-Length` and `Connection` itself, and leaves those names (and `Transfer-Encoding`) out if a handler or a middleware sets them, because two of them would make the response unparseable. A name that is not an HTTP token is left out too. Each is logged at Error, with the name. A `Content-Type` set here replaces the JSON one. A header whose name is decided at run time cannot appear in the API document.

The zero `Header` of a wrapper is empty and ready: [`Set`](#headerset) and [`Add`](#headeradd) make the map on first use, so a wrapper that sets no header allocates nothing for it, and none of them panics on a nil map. A map literal is the same value.

The type is named for the header fields of a message, a name to its values, written in the answer (`out.Header`); the request's header fields are the `header:"Name"` fields of an Input. A second name would teach two words for one idea. The cookie types differ, which is why the output one is [`SetCookie`](#setcookie).

<!-- compiles: body -->

```go
out := bites.OK[string]{Body: "hi"}
out.Header.Set("Cache-Control", "no-store")
out.Header.Add("Vary", "Accept-Language")
_ = out
```

### `Header.Add`

```go
func (h *Header) Add(name, value string)
```

Add appends a value to `name`, making the map when `h` is nil.

### `Header.Set`

```go
func (h *Header) Set(name, value string)
```

Set replaces `name`'s values with one, making the map when `h` is nil.

### `SetCookie`

```go
type SetCookie struct {
	Name, Value string
	// Path defaults to "/".
	Path   string
	Domain string
	// MaxAge is how long the browser keeps it; zero makes a session cookie and a negative value
	// deletes the cookie now.
	MaxAge  time.Duration
	Expires time.Time
	// SameSite defaults to Lax.
	SameSite SameSite
	// NotSecure drops the Secure attribute.
	NotSecure bool
	// NotHttpOnly drops HttpOnly, letting scripts in the page read the cookie.
	NotHttpOnly bool
}
```

SetCookie is a cookie a response sets, one `Set-Cookie` header, with safe defaults: `HttpOnly`, `Secure`, `SameSite=Lax` and `Path=/`. Loosening any of them is written out (`NotSecure`, `NotHttpOnly`, `SameSite`), so a cookie that browser scripts can read says so in the code that sets it. Browsers treat localhost as a secure context, so `Secure` does not get in the way of development over plain HTTP. It is named for the header it becomes, so it is not taken for a `cookie:"name"` field of an Input, which reads the `name=value` pairs a request sends back ([input](./input.md#source-tags)).

Decision: [ADR 0043](../adr/0043-cookies-and-bodies-other-than-json.md).

### `SameSite`

```go
type SameSite uint8
```

SameSite is a cookie's `SameSite` attribute. The zero value is `Lax`.

### `Lax`

```go
const Lax SameSite = iota
```

Lax is the default: the cookie is sent on top-level navigations and same-site requests.

### `Strict`

```go
const Strict SameSite = 1
```

Strict withholds the cookie from every cross-site request.

### `NoSameSite`

```go
const NoSameSite SameSite = 2
```

NoSameSite sends the cookie cross-site; browsers require `Secure` with it.

## More than one answer

### `OneOf2`

```go
type OneOf2[A, B any] struct {
	// unexported: which variant is chosen, and each variant's value
}
```

OneOf2 is the return type of a handler that answers with `A` or `B`, each one of the types a handler may return alone: a plain value, a status wrapper, `Text`, `Bytes`, `File`, `Stream` or `Events`. The handler chooses the answer with the method of the variant's letter, on any value of the type, usually the zero one; an alias names the type once. Registration compiles each variant as if the handler returned it alone, and the API document lists each variant's status and schema as [`Returns`](#returns) does (two variants with one status share a response, a `oneOf` when their schemas differ). The compiler refuses a handler that returns anything else, so there is no `Returns` to keep in step with the code.

The variant is held in the OneOf, not boxed in an interface: a OneOf return costs 2 allocations, what a plain return costs ([ADR 0003](../adr/0003-the-trade-budget.md)). Its size is the sum of its variants' sizes; it lives on the handler's stack.

A OneOf with no variant chosen (its zero value) returned with a nil error is a 500, logged with the method and path: `the handler returned a OneOf2 with no variant chosen and no error: choose one with the method of its letter, as in OneOf2{}.A(v)`. Returned with an error, the error answers and the OneOf is not read.

Refused at Registration:

| Mistake | Message (after the route label) |
|---|---|
| a variant JSON cannot write | `variant A of the OneOf2, chan int: the output type cannot be written as JSON: chan int: a field of kind chan cannot be encoded` (any refusal of a return type, after the variant's letter) |
| one type named twice | `variants A and C of the OneOf3 are both bites_test.User: each variant is a different answer, so name each type once` |
| a OneOf as a variant | `variant B of the OneOf2 is itself a OneOf2: list its types in the outer OneOf, which has room for up to four` |
| a pointer variant | `variant A of the OneOf2 is *bites_test.User, a pointer: name bites_test.User, which the OneOf holds by value` |
| an interface variant | `variant B of the OneOf2 is interface {}, an interface: a OneOf names the concrete types the handler returns` |
| a stream variant on a HEAD route | `variant B of the OneOf2, bites.Events[string]: a HEAD route cannot return a stream: its answer has no body to stream` |
| `Returns` on a route that returns a OneOf | `Returns[bites_test.User] is given, but the handler returns a OneOf2, whose type arguments already say what it may return: drop the Returns` |
| a OneOf given to `Returns` | `Returns[bites.OneOf2[...]] names a OneOf; make the OneOf2 the handler's return type, which needs no Returns` |
| a pointer to a OneOf as the return type | `the handler returns a pointer to a OneOf2; a OneOf is returned by value, its variant chosen with the method of its letter` |
| a OneOf as a wrapper's Body | `OneOf2 is the Body of OK; a OneOf is the whole return type, and each of its variants is a wrapper of its own` |
| a OneOf inside a returned value | `the output type oneOfHolder holds a OneOf2; a OneOf is the handler's whole return type, not a value written as JSON` |
| a OneOf in a request body | `OneOfBodyIn.Body holds a OneOf2; a OneOf is a handler's return type, not a request body` |
| a OneOf a Socket sends, or in an Inbox's message | `the handler's Socket sends OneOf2[...], one of the framework's response types; ...`; `the Inbox's message type holds a OneOf2; a OneOf is a handler's return type, not a WebSocket message` |

<!-- compiles: decls -->

```go
type Doc struct {
	ID   string
	Text string
}

type GetDoc struct {
	ID          string            `path:"id"`
	IfNoneMatch bites.Opt[string] `header:"If-None-Match"`
}

type DocAnswer = bites.OneOf2[bites.OK[Doc], bites.NotModified]

func getDoc(ctx context.Context, in GetDoc) (DocAnswer, error) {
	etag := `"v1"`
	if in.IfNoneMatch.Or("") == etag {
		return DocAnswer{}.B(bites.NotModified{Header: bites.Header{"ETag": {etag}}}), nil
	}
	return DocAnswer{}.A(bites.OK[Doc]{Body: Doc{ID: in.ID}, ETag: bites.ETagOf("v1")}), nil
}

func registerDoc(app *bites.App) {
	app.Public().Get("/docs/{id}", getDoc)
}
```

### `OneOf2.A`

```go
func (OneOf2[A, B]) A(v A) OneOf2[A, B]
```

A returns a OneOf2 that answers with `v`. The receiver is not read.

### `OneOf2.B`

```go
func (OneOf2[A, B]) B(v B) OneOf2[A, B]
```

B returns a OneOf2 that answers with `v`.

### `OneOf2.Value`

```go
func (o OneOf2[A, B]) Value() any
```

Value returns the variant `o` holds, boxed in an interface, or nil when none is chosen. It is for a test that calls a handler directly and switches on the type of its answer; the engine reads a OneOf without it.

### `OneOf3`

```go
type OneOf3[A, B, C any] struct {
	// unexported
}
```

OneOf3 is [`OneOf2`](#oneof2) with three variants.

### `OneOf3.A`

```go
func (OneOf3[A, B, C]) A(v A) OneOf3[A, B, C]
```

A returns a OneOf3 that answers with `v`.

### `OneOf3.B`

```go
func (OneOf3[A, B, C]) B(v B) OneOf3[A, B, C]
```

B returns a OneOf3 that answers with `v`.

### `OneOf3.C`

```go
func (OneOf3[A, B, C]) C(v C) OneOf3[A, B, C]
```

C returns a OneOf3 that answers with `v`.

### `OneOf3.Value`

```go
func (o OneOf3[A, B, C]) Value() any
```

Value returns the variant `o` holds, or nil when none is chosen.

### `OneOf4`

```go
type OneOf4[A, B, C, D any] struct {
	// unexported
}
```

OneOf4 is [`OneOf2`](#oneof2) with four variants. Go has no variadic type parameters, so each count is a type of its own, and four is the last: a handler with more answers than that returns an interface with [`Returns`](#returns).

### `OneOf4.A`

```go
func (OneOf4[A, B, C, D]) A(v A) OneOf4[A, B, C, D]
```

A returns a OneOf4 that answers with `v`.

### `OneOf4.B`

```go
func (OneOf4[A, B, C, D]) B(v B) OneOf4[A, B, C, D]
```

B returns a OneOf4 that answers with `v`.

### `OneOf4.C`

```go
func (OneOf4[A, B, C, D]) C(v C) OneOf4[A, B, C, D]
```

C returns a OneOf4 that answers with `v`.

### `OneOf4.D`

```go
func (OneOf4[A, B, C, D]) D(v D) OneOf4[A, B, C, D]
```

D returns a OneOf4 that answers with `v`.

### `OneOf4.Value`

```go
func (o OneOf4[A, B, C, D]) Value() any
```

Value returns the variant `o` holds, or nil when none is chosen.

Guide: [responses](../guide/responses.md). Decision: [ADR 0013](../adr/0013-other-statuses-are-wrapper-types.md).

## Interface returns

### `Returns`

```go
func Returns[T any]() RouteOption
```

Returns declares a type that a handler returning an interface may return; it is the fallback for a handler with more answers than [`OneOf4`](#oneof4) holds, or one that already returns an interface of its own. A route whose output is an interface needs one `Returns` for each type it may hold: the answer of each is compiled at Registration, and the API document gets its status and schema (two types with one status share a response, a `oneOf` when their schemas differ). `T` is the type itself (`OK[User]`, `Created[User]`, `NoContent`, a plain value); a handler may return it by value or by pointer. At run time a handler that returns an undeclared type gets a logged 500 naming the `Returns` to add.

Allocations: 3, the two of a plain output plus the one the handler makes boxing its wrapper ([ADR 0003](../adr/0003-the-trade-budget.md)).

Refused at Registration:

| Mistake | Message (after the route label) |
|---|---|
| an interface output with no `Returns` | `the handler returns interface {}, an interface, and the route has no Returns: declare each type it may return with Returns[T](), so the API description has its statuses and a wrong type is refused now and not answered with a 500` |
| `T` does not implement the output | `Returns[bites_test.Empty]: bites_test.Empty does not implement bites_test.namer, the type the handler returns` |
| the same `T` twice | `Returns[bites_test.User] is given twice` |
| the output is not an interface | `Returns[bites_test.User] is given, but the handler returns bites_test.User, which is not an interface: Returns declares what an interface return may hold` |
| `T` a pointer or an interface | `Returns[*bites_test.User] names a pointer; declare bites_test.User, which the handler may return by value or by pointer` |
| `T` a OneOf, or `Returns` on a route that returns one | see [`OneOf2`](#oneof2) |
| `T` a stream on a HEAD route, or on a WebSocket route | the HEAD refusal above; `Returns lists the answers of a handler that returns an interface, but a WebSocket handler returns an Inbox and answers 101: its messages are the Socket's and the Inbox's types` |

<!-- compiles: decls -->

```go
type Maybe interface{ maybe() }

type Found struct{ Name string }

func (Found) maybe() {}

type Gone struct{}

func (Gone) maybe() {}

func lookup(ctx context.Context, in struct{}) (Maybe, error) {
	return Found{Name: "x"}, nil
}

func registerLookup(app *bites.App) {
	app.Public().Get("/lookup", lookup, bites.Returns[Found](), bites.Returns[Gone]())
}
```

Guide: [responses](../guide/responses.md). Decision: [ADR 0013](../adr/0013-other-statuses-are-wrapper-types.md).

## Streams

### `Stream`

```go
type Stream struct {
	ContentType string
	Status      int
	Attachment  string
	Header      Header
	Cookies     []SetCookie
	// Live declares a stream with no end of its own (an NDJSON feed): Shutdown cancels its context
	// with ErrServerClosed instead of waiting for it. An Events is live by construction. A stream that is
	// not Live (a download) is drained.
	Live bool
	Write func(ctx context.Context, w *StreamWriter) error
	// Done is called exactly once when the response is over, whichever way it ends, and in place of
	// Write when Write never runs (a HEAD, a replaced answer, a nil Write, an error returned with the
	// Stream). Nil does nothing.
	Done func()
}
```

Stream is a response whose body is written over time: a large download, NDJSON, a feed. The handler returns it with the status and headers fixed, and `Write` writes the body. The headers are fixed before the first byte, so they cannot be set late.

- `Write` runs after the handler and after every middleware has returned, on the connection's goroutine, with the request's context, which is cancelled if the client leaves ([ADR 0016](../adr/0016-the-handler-context-is-cancelled-on-disconnect.md)).
- It ends the response by returning: nil ends it cleanly (the terminating chunk). An error returned after the first byte, or a panic, closes the connection with no terminating chunk, so a client cannot mistake a cut stream for a complete one. An error or a panic before the first byte is the ordinary answer to an error or a panic.
- The body is chunked on HTTP/1.1; an HTTP/1.0 client gets the body until the connection closes. A HEAD request gets the head and no body, and `Write` does not run.
- `Done`, when it is not nil, is called exactly once when the response is over, so a limit the handler took before it returned (a per-user turn, a semaphore slot) is given back whichever way the response ends. See [Giving back what the handler took](../guide/streaming.md#giving-back-what-the-handler-took).
- `Status` is 200 when zero and must be a status that has a body: 1xx, 204 and 304 are a 500. An error status is for a body a protocol fixes, stated with [`ErrorBody`](./openapi.md#errorbody). A nil `Write` is a 500, logged.
- `ContentType` is the media type of the body (`application/x-ndjson`, `text/csv; charset=utf-8`) and is required, as a [`Bytes`](#bytes)' is: it is checked per response, and an empty one, or one that is not `type/subtype` or holds a control character, is a 500, logged (`GET /export: a Stream has the content type "", which is not type/subtype: set ContentType, as ContentType: "application/x-ndjson"`). A `Content-Type` in `Header` is a logged 500 too: `ContentType` is the one place for it. A route whose type is the same on every answer also states it with [`MediaType`](./openapi.md#mediatype), which puts it in the API document.
- `Attachment`, when it is not empty, makes the answer a download saved under that name, as on a [`File`](#file).
- Middleware sees a Stream as a `Response` with `Streaming()` true and `Size()` 0, and a `Timeout` bounds only the time to produce it ([middleware](./middleware.md#timeout)).

Allocations: 4 a stream, 0 a write ([ADR 0003](../adr/0003-the-trade-budget.md)).

Guide: [streaming and Server-Sent Events](../guide/streaming.md). Decision: [ADR 0030](../adr/0030-streaming-is-a-return-type.md).

<!-- compiles: decls -->

```go
func feed(ctx context.Context, in struct{}) (bites.Stream, error) {
	return bites.Stream{
		ContentType: "application/x-ndjson",
		Live:        true,
		Write: func(ctx context.Context, w *bites.StreamWriter) error {
			for i := 0; i < 3; i++ {
				if _, err := fmt.Fprintf(w, "{\"n\":%d}\n", i); err != nil {
					return err
				}
				if err := w.Flush(); err != nil {
					return err
				}
			}
			return nil
		},
	}, nil
}
```

### `StreamWriter`

```go
type StreamWriter struct { ... }
```

StreamWriter is the writer a Stream's function receives. It is valid only while that function runs: once the function has returned, `Write`, `WriteString`, `ReadFrom` and `Flush` fail with [`ErrStreamClosed`](#errstreamclosed) and touch nothing, so a goroutine that kept the writer cannot write into whatever connection owns it next ([ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)). It is safe for concurrent use.

Writes are buffered up to 64 KiB and sent as one chunk when the buffer fills, on `Flush`, and when the function returns. Nothing is sent before the first of those, not even the headers, so an error or a panic before it is still an ordinary 500. A write that fails (the client left, or took longer than `Limits.WriteTimeout` for one chunk) fails every later write too.

### `StreamWriter.Write`

```go
func (w *StreamWriter) Write(p []byte) (int, error)
```

Buffers `p` and flushes full chunks as needed, implementing `io.Writer`. Returns [`ErrStreamClosed`](#errstreamclosed) once the Stream's function has returned.

### `StreamWriter.WriteString`

```go
func (w *StreamWriter) WriteString(s string) (int, error)
```

Buffers `s` and flushes full chunks as needed, implementing `io.StringWriter`. Returns [`ErrStreamClosed`](#errstreamclosed) once the Stream's function has returned.

### `StreamWriter.ReadFrom`

```go
func (w *StreamWriter) ReadFrom(r io.Reader) (int64, error)
```

Reads `r` until EOF and writes what it read, implementing `io.ReaderFrom` so `io.Copy` needs no extra buffer. The writer is not locked while `r` is read, so a `Write` or `Flush` from another goroutine goes ahead. Returns [`ErrStreamClosed`](#errstreamclosed) once the Stream's function has returned.

### `StreamWriter.Flush`

```go
func (w *StreamWriter) Flush() error
```

Sends whatever is buffered now as one chunk. Returns [`ErrStreamClosed`](#errstreamclosed) once the Stream's function has returned.

### `StreamWriter.Live`

```go
func (w *StreamWriter) Live() bool
```

Reports whether the Stream was declared `Live` (a feed `Shutdown` cancels).

### `ErrStreamClosed`

```go
var ErrStreamClosed = engine.ErrStreamClosed
```

ErrStreamClosed is returned by a StreamWriter after its function has returned. Test with `errors.Is(err, bites.ErrStreamClosed)`.

## Server-sent events

### `Event`

```go
type Event struct {
	// ID becomes the Last-Event-ID the browser sends when it reconnects.
	ID string
	// Name is the event type; the browser's default, "message", when empty.
	Name string
	// Retry is how long the browser waits before reconnecting, in whole milliseconds; zero sends
	// nothing, and a negative or sub-millisecond value is ErrBadEvent.
	Retry time.Duration
}
```

Event is the head of one Server-Sent Event that [`EventSender.SendEvent`](#eventsendersendevent) sends: the fields that come before its data, which is the value sent. The zero value is an event of the browser's default type, `message`, with no id. A negative `Retry` or one under a millisecond (`0 < Retry < 1ms`) is refused with [`ErrBadEvent`](#errbadevent). There is no `Data` field: the data of an event is always the value, written as JSON, or as it is for a `string`.

### `Events`

```go
type Events[T any] struct {
	Header  Header
	Cookies []SetCookie
	Run     func(ctx context.Context, e EventSender[T]) error
	Done    func()
}
```

Events is a Server-Sent Events response whose events carry a `T`, written as JSON, and the one way to answer with Server-Sent Events. A `T` of exactly `string` is text: each event's data is the string as written, a line break in it starting a further `data:` field that the browser joins again with `\n`, so an `Events[string]` carries a log line or a rendered fragment as it is and not as a JSON string with quotes and escapes. `Run` is the function that sends the events: it runs after the handler and every middleware have returned, as a [`Stream`](#stream)'s `Write` does, and returning ends the stream. `Done` is the `Stream`'s. `T` is known at Registration, so its encoder is compiled there with the framework's codec and the field names of [`Options.Naming`](./app.md#options), a `T` that cannot be written as JSON is refused there, and the API document states `T`'s schema as the data of every event. It is live, it is `text/event-stream` with `Cache-Control: no-cache` unless `Header` says otherwise, its status is 200, and `Shutdown` cancels its context with `ErrServerClosed` and ends it cleanly with its terminating chunk. A `Run` that is nil is a 500, logged. It may be one of the types an interface return declares with [`Returns`](#returns).

[`realtime.Topics.Events`](./realtime.md#realtimetopicsevents) returns an `Events` fed by a topic, with the bounded queue, the slow-reader close, the opening comment and the keep-alive a Socket gets.

In the API document its content is `text/event-stream` with the schema `{"type": "string"}` and, under the extension `x-itemSchema`, one event: an object of `id`, `event`, `retry` and a required `data`, a string whose `contentMediaType` is `application/json` and whose `contentSchema` is `T` (for an `Events[string]` a plain string, with neither). It is the shape OpenAPI 3.2 gives an event under `itemSchema`, which 3.1 has no keyword for. An interface return that holds two `Events` states both under `oneOf`.

Allocations: 4 a stream, as for a `Stream`, and 0 an event; the runner carries a 512-byte buffer the events are built in ([ADR 0030](../adr/0030-streaming-is-a-return-type.md)).

Refused at Registration:

| Mistake | Reason in the message |
|---|---|
| `*Events[T]` | `the handler returns *Events[User]; a stream is returned by value, because its function and its writer live for one response` |
| an `Events` as a wrapper's Body | `Events[User] is the Body of OK; a stream is the whole return type, not the body of a wrapper (its status and headers are its own fields)` |
| a HEAD route that returns an `Events` | `a HEAD route cannot return a stream: its answer has no body to stream` |
| a `T` JSON cannot write | `the handler returns Events[chan int], whose event type cannot be written as JSON: chan int: a field of kind chan cannot be encoded` |
| `Events[[]byte]` | `the handler returns Events[[]byte]; an event's data is text, and []byte would be sent as base64 JSON: send text as an Events[string], or a struct that holds it` |
| a `T` that is one of the framework's response types | `the handler returns Events[Text]; Text is one of the framework's response types, and an event's data is a plain value, written as JSON, with no status or headers` |

Guide: [streaming and Server-Sent Events](../guide/streaming.md#sending-typed-events).

<!-- compiles: decls -->

```go
type Tick struct{ N int }

func ticks(ctx context.Context, in struct{}) (bites.Events[Tick], error) {
	return bites.Events[Tick]{Run: func(ctx context.Context, e bites.EventSender[Tick]) error {
		for i := 0; ; i++ {
			if err := e.SendEvent(bites.Event{ID: strconv.Itoa(i), Name: "tick"}, Tick{N: i}); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}}, nil
}
```

### `EventSender`

```go
type EventSender[T any] struct {
	// Has unexported fields.
}
```

EventSender sends the events of an `Events` response. It is valid only while the `Events`' `Run` function runs, like the StreamWriter under it, and it is safe for concurrent use: each event is built and written whole. Each `Send`, `SendEvent` and `Comment` goes out at once. A sender kept past its function, and the zero `EventSender`, send nothing and return `ErrStreamClosed`.

### `EventSender.Send`

```go
func (e EventSender[T]) Send(v T) error
```

Send writes `v` as the data of one event of the browser's default type, `message`, and flushes it. `v` is one line of JSON, so it is one `data` field; a string is the exception, sent as the text it is (see [`Events`](#events)); a line break a `MarshalJSON` wrote between tokens is sent as a space, which reads back to the same value. It fails with the encoder's error for a value JSON cannot hold (a NaN, a cycle), sending nothing, and with the writer's error once the client is gone or too slow.

### `EventSender.SendEvent`

```go
func (e EventSender[T]) SendEvent(ev Event, v T) error
```

SendEvent is `Send` with the `ID`, `Name` and `Retry` of `ev`, written in the order `id`, `event`, `retry`, `data`: the `Name` is the event type a browser's `addEventListener` names, and the `ID` becomes the `Last-Event-ID` the browser sends when it reconnects. An `ID` or `Name` with a line break (or a NUL in `ID`), or a `Retry` that is negative or positive under 1 millisecond (`0 < Retry < 1ms`), is an [`ErrBadEvent`](#errbadevent) and nothing is sent.

### `EventSender.Comment`

```go
func (e EventSender[T]) Comment(text string) error
```

Comment writes a comment line, which the browser ignores, and flushes it: the heartbeat that keeps a proxy from closing an idle stream, and the first write that opens a stream whose first event may be long in coming. Line breaks in `text` start further comment lines.

### `ErrBadEvent`

```go
var ErrBadEvent = errors.New("bites: invalid event head (line break in id/name, or negative/sub-millisecond retry)")
```

ErrBadEvent is returned by `EventSender.SendEvent` for an `ID` or `Name` with a line break (or a NUL in the `ID`), which would end the field and start another one of the sender's choosing, or for a `Retry` that is negative or sub-millisecond (`0 < Retry < 1ms`). Nothing is sent. Test with `errors.Is(err, bites.ErrBadEvent)`.
