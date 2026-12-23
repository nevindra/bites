# Forms and uploads

**Read a form into a typed `Form` field, and read an upload part by part with `Upload` so a large file is never held whole in memory.**

**Reference:** [`Form`, `FormFile`, `Upload`, `Part`](../reference/input.md) · **Design:** [Request input](../design/request-input.md)

## Reading a form

A [`Form`](../reference/input.md#form) field with no file member is read as `application/x-www-form-urlencoded`. It is a struct field named `Form`, in place of `Body`, so the handler reads `in.Form.Name`.

Its members decode exactly like query fields. A member takes its name from a `form:"name"` tag, written as the client sends it, and otherwise from the app's naming policy. The same field types, `Opt`, rule tags, defaults, lists from repeated keys and names apply. See [Requests](./requests.md#text-values-are-decoded-by-type).

<!-- compiles: decls -->
```go
type Signup struct {
	Form struct {
		Name string `form:"name" validate:"min=1"`
		Tags []string
		Age  bites.Opt[int]
	}
}

func signup(ctx context.Context, in Signup) (bites.SeeOther, error) {
	f := in.Form
	if f.Age.Or(18) < 13 {
		return bites.SeeOther{}, bites.Forbidden("too young")
	}
	return bites.SeeOther{Location: "/welcome?name=" + url.QueryEscape(string(f.Name))}, nil
}
```

<!-- compiles: body -->
```go
app.Public().Post("/signup", signup)
```

A mistake is a 400 located as `form.name`, and a list element as `form.tags[1]`.

Unlike the query, a form refuses a member the type does not have, as a JSON body does. A misspelt field silently dropped is a lost write. Opt out with [`AcceptUnknownMembers`](../reference/input.md#acceptunknownmembers).

```http
POST /signup HTTP/1.1
Content-Type: application/x-www-form-urlencoded

name=Bob&tags=a&tags=b&age=x&zip=1

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"detail":"form.age: expected an integer (and 1 more)","errors":[{"location":"form.age","message":"expected an integer","rule":"type"},{"location":"form.zip","message":"unknown field"}]}
```

Rules of a form without a file field:

- It is read as urlencoded only. A `multipart/form-data` body sent to it is a 415 that says the form has no file field.
- It stays a body read whole, like JSON. [`Decompress`](../reference/input.md#decompress), `Idempotency` and the allocation budget apply to it, and the API document states one media type.
- `Form` must be a struct taken by value. A `Body` beside it is refused, because a request has one body.
- A `Null` member or a nested struct in it is refused at Registration with the text a query field gets. So is a `Form` on a `GET` route.
- A form has at most **64** fields and **8** lists, and at most `Limits.MaxFields` (**100**) keys in a request. Raise that app-wide with [`Options.Limits`](../reference/app.md#options). See [Limits and timeouts](./limits.md).

## Receiving an upload

A `Body` of type [`Upload`](../reference/input.md#upload) is a `multipart/form-data` request the handler reads one part at a time.

[`in.Body.NextPart()`](../reference/input.md#uploadnextpart) returns the next [`Part`](../reference/input.md#part), and `io.EOF` after the last. A `Part` has `Name`, `FileName` and `DeclaredType` as strings and a `Read` for its body.

Nothing is buffered whole. The window the bytes pass through is **32 KiB**, so a 2 GiB upload costs the handler's own choices.

<!-- compiles: decls -->
```go
type SetAvatar struct {
	ID   int64 `path:"id"`
	Body bites.Upload
}

// store stands for your storage: a file, an object store writer.
func setAvatar(store func(name string) io.Writer) func(context.Context, SetAvatar) (bites.NoContent, error) {
	return func(ctx context.Context, in SetAvatar) (bites.NoContent, error) {
		for {
			part, err := in.Body.NextPart()
			if err == io.EOF {
				return bites.NoContent{}, nil
			}
			if err != nil {
				return bites.NoContent{}, err // a status error from the upload (400, 408, 413, 431) is already the answer
			}
			if part.Name != "avatar" {
				continue // skipped: what the part had left is passed over
			}
			if _, err := io.Copy(store(part.DeclaredType), part); err != nil {
				return bites.NoContent{}, err
			}
		}
	}
}
```

`NextPart` moves to the next part, skipping what is left of the current one. Any other error, whether the upload's or your own, ends the loop. The handler returns it as it is, and the parts after it are not read.

It has the shape of `multipart.Reader.NextPart`. A metadata field that decides where the file after it goes is read by one call, then the file by the next.

The other fields are decoded and `Validate` runs before the handler. The body has not been read by then. A request the Input refuses never gets a `100 Continue` and never sends its body.

`NextPart` and `Read` return a [`StatusError`](../reference/errors.md#statuserror) for what the client got wrong (400, 408, 413, 431), so returning the error answers with the right status. The connection is closed after the answer either way.

`Upload` is the whole `Body`. It cannot be a member of a JSON body, a list, or a text field.

`Name`, `FileName` and `DeclaredType` are data the client sent. `FileName` may be `../../etc/passwd`. The framework never opens it, and a handler that joins it to a directory has chosen to trust the client. Open files through an `os.Root`, which refuses to leave its directory.

## Receiving a raw body as it arrives

A `Body` of type [`BodyReader`](../reference/input.md#bodyreader) is the request body, whatever its media type, as an `io.Reader` the handler reads while it arrives.

Use it for the raw body of a `PUT` or `PATCH`: a chunk of a resumable upload, or a file sent as it is. A `[]byte` Body would hold the whole body in memory first. A `BodyReader` holds only what the handler's own buffer holds.

<!-- compiles: decls -->
```go
type PutPart struct {
	ID          string `path:"id"`
	ContentType string `header:"Content-Type"`
	Body        bites.BodyReader
}

// store stands for your storage: a file, an object store writer.
func putPart(store func(id string) io.Writer) func(context.Context, PutPart) (bites.NoContent, error) {
	return func(ctx context.Context, in PutPart) (bites.NoContent, error) {
		_, err := io.Copy(store(in.ID), in.Body)
		return bites.NoContent{}, err // a status error from the body (400, 408, 413) is already the answer
	}
}
```

It has the rules of an `Upload`:

- The route must state `MaxBody`. Without it the route is refused at Registration.
- `BodyTimeout` defaults to the larger of **30 s** and `MaxBody` at **128 KiB/s**, and covers the whole body from the first `Read`.
- `MaxInFlight` bounds the bodies in flight.
- `Read` returns a [`StatusError`](../reference/errors.md#statuserror) for a body that is too large (413), too slow (408) or cut short (400). Returning it answers correctly, and the connection is closed after the answer.
- A `BodyReader` is valid only while the handler runs. After it returns, `Read` fails with `ErrUploadClosed`.

The media type is not checked. A handler that wants `application/pdf` reads a `header:"Content-Type"` field.

## Receiving a form with its files

A [`Form`](../reference/input.md#form) field that holds a file member is read as `multipart/form-data` and decoded into the struct before the handler runs. There is no second type to choose: the file member is what makes the form multipart.

To choose between it and an `Upload`, ask whether the handler needs the bytes while they arrive.

- It streams a file to a store, checks a signature on the way, or takes a file larger than it can keep: use an `Upload`.
- It wants the fields and the files together as values (a title and a photo, a CSV and its options): use a multipart `Form`.

A text member is declared as in a urlencoded `Form`. A file member is a [`FormFile`](../reference/input.md#formfile) whose rules are a `validate` tag:

| Rule | Meaning |
|---|---|
| `accept` | the media types the content may be, separated by spaces |
| `maxsize` | the most bytes (`5MiB`); required, since the route's most is derived from it |
| `width`, `height` | the pixels of an image as a range (`64-4096`) |
| `max` | on a list, the most files |

The type says how many files:

- A bare file is exactly one and required.
- `Opt[FormFile]` is at most one.
- `[]FormFile` is any number under one name, bounded by `max` in the same tag.

A struct that embeds `FormFile` with `Accept`, `MaxSize` and `Dimensions` methods is refused at Registration, naming the tag to write.

<!-- compiles: decls -->
```go
type NewListing struct {
	Form struct {
		Title   string `validate:"min=1"`
		Price   int64
		Cover   bites.FormFile            `validate:"accept=image/png image/jpeg,maxsize=5MiB,width=64-4096,height=64-4096"` // exactly one file, required
		Gallery []bites.FormFile          `validate:"max=8,accept=image/png image/jpeg,maxsize=5MiB"`                        // zero to 8 files under one name
		Floor   bites.Opt[bites.FormFile] `validate:"accept=image/png image/jpeg,maxsize=5MiB"`                              // at most one file
	}
}

// save stands for your storage.
func create(save func(title string, size int64, r io.Reader) error) func(context.Context, NewListing) (bites.Created[string], error) {
	return func(ctx context.Context, in NewListing) (bites.Created[string], error) {
		f := in.Form
		r, err := f.Cover.Open() // an independent reader over this request's copy
		if err != nil {
			return bites.Created[string]{}, err
		}
		defer r.Close()
		if err := save(f.Title+f.Cover.Ext(), f.Cover.Size, r); err != nil { // copy it out here
			return bites.Created[string]{}, err
		}
		return bites.Created[string]{Location: "/listings/1"}, nil
	}
}
```

### The body limit is derived

Route it with no `MaxBody` at all: `app.Public().Post("/listings", create(save))`. The most the route may receive is derived at Registration from the form. It is the sum of:

- the `maxsize` of every file member. A list of files is `maxsize` times its `max`, so `Cover` once, `Gallery` 8 times and `Floor` once is 10 files of 5 MiB;
- `Limits.MaxFormBytes` (**1 MiB** by default), when the form has any text field;
- **1 KiB** of framing for each of the route's `MaxParts` parts (**128** by default, so 128 KiB).

A browser writes about 200 bytes of framing for a part. 1 KiB covers a boundary line, a `Content-Disposition` with a 255-byte file name and a `Content-Type`.

The start-up log says so: `routes.POST /listings.max_body_bytes`, with `max_body_bytes_derived_from`, and not in `custom`. The body timeout is derived from it as for any upload.

- A `MaxBody` you give the route is kept when it is at least the derived number, and refused, naming that number, when it is smaller. A number written by hand drifts from the types, which is why none is needed.
- A list of files with no `max` cannot be derived from, so the route is refused until it is given `MaxBody`.
- A file with no `maxsize` is refused as a rule mistake.
- Files past the `max` are a 400 at the field and are not received.

### What to know about a multipart form

- **A file is valid only while the handler runs.** After the handler returns, `Open` and every reader from it return `ErrUploadClosed`, whether the file is small or large, so a goroutine that kept one fails the same way every time. A handler that wants the file after it returns (a queue, a worker) copies it inside the handler.
- **`Open` supports random access.** `FormFile.Open` returns a [`FormFileReader`](../reference/input.md#formfilereader) (`io.ReadSeekCloser` and `io.ReaderAt`). Pass it straight to `archive/zip.NewReader(r, f.Size)` without copying the upload into a `[]byte`.
- **Small files stay in memory and large ones go to a temporary file.** Up to **256 KiB** of files a request, and **32 MiB** for the whole app (`Limits.UploadMemory`), are kept in memory. A file that would pass either goes to an unlinked temporary file in `Limits.UploadDir` (`os.TempDir()` by default), and the client is told nothing.
  - Both figures are judgements, not measurements of your workload. The framework closes the file when the request ends, so a panic or a crash leaves nothing in the directory. If the directory is on `tmpfs`, the start-up log warns that a file written there is memory.
- **Mistakes are located and listed together.** See the table below.
- **The other fields are decoded first.** A mistake in the path, the query, a header or a cookie is a 400 answered before a byte of the body is read, so a client that asked for `100-continue` never sends the body. The body mistakes are listed once those are right. `Validate` runs after the body is read and may read `Size`, `ContentType` and `Ext()` of a file.
- **The whole body is read before the handler.** A route that wants to refuse after the first field (a quota on the owner named in field one) pays for the whole body, where an `Upload` could stop at once.
- **A `FormFile` says what the client sent and what the file is.** `FileName` and `DeclaredType` are data the client sent, as for a `Part`. `ContentType` is the type the framework found in the file's own bytes, the one to trust. `Size` is the bytes received. `Ext()` is the extension of `ContentType`, with its dot (`.png`), the one to give a file stored under a name of your choosing.

| Location | Message |
|---|---|
| `form.title` | `required` |
| `form.cover` | `required` for a missing file |
| `form.cover` | `expected one file, got 2` |
| `form.cover` | `the file must be image/png or image/jpeg, and its content is application/pdf` (a 400: see the next section) |
| `form.cover` | `the image is 5000 pixels wide, at most 4096 are allowed` |
| `form.price` | `expected an integer` |

A file over `maxsize` is a 413 at `form.cover`. So is a text field over `Limits.MaxFieldBytes` (**64 KiB**) or all the text over `Limits.MaxFormBytes` (**1 MiB**).

To test without building the body by hand, use `c.PostForm("/listings", bitetest.Form{"title": "Flat", "cover": bitetest.File("c.png", png)})`. It writes the text fields under the names given and the files as parts. See [Testing](./testing.md).

## Checking what a file is

The `accept` rule checks the bytes of the file, never its name or the type the client sent, because both are what an attacker types.

The first bytes are matched against the signatures of the types in [`SniffedTypes`](../reference/input.md#sniffedtypes): PNG, JPEG, GIF, WebP, BMP, ICO, AVIF, HEIC, PDF, ZIP, gzip, MP3, WAV, Ogg, MP4, WebM, `text/plain` and `application/octet-stream`.

- A PDF sent as `image/png` is a 400 at `form.cover` that says `its content is application/pdf`.
- A PNG sent as `application/octet-stream` (what curl and many phones declare) passes.
- A file of a type you did not list is never kept in memory or on disk. It is refused on its first 32 KiB and the rest is discarded as it arrives.

Rules for choosing what to accept:

- **List the types, not the extensions.** A `.docx` or an `.xlsx` is a ZIP, so its type is `application/zip`. A CSV, a JSON document, an HTML page and an SVG are all `text/plain`.
  - An `accept` entry the sniffer cannot name (`text/csv`) is refused at Registration with the list it can, since it could never match. For text, list `text/plain` and check the rest in `Validate`. SVG is never an image here: it is text, and `image/*` does not admit it. A service that takes SVG must treat it as the script carrier it is.
- **Bound the pixels with `width` and `height`.** Each is a range, `width=64-4096`. Only the header of the image is read, so a 33-byte PNG that declares 60000 by 60000 pixels is refused by the bound before anything is allocated for it. They apply to PNG, JPEG and GIF, the formats the standard library measures. WebP is not among them, so a `width` or `height` beside an `accept` that lists anything else is refused at Registration.
- **`f.ContentType` is what the file is, and `f.DeclaredType` is only what the client claimed.** Use `f.Ext()` to choose the extension of the key you store under. A file served back must still go out under the type of its key with `X-Content-Type-Options: nosniff`. The check says what a file starts as, not that it is harmless.
- **An `Upload` has `bites.SniffMediaType`.** The framework does not check a part the handler reads. `typ, whole, err := bites.SniffMediaType(part)` reads at most 512 bytes, names the type, and returns a reader that yields the whole part again. The handler refuses a type it does not store and passes `whole` to `Put` of the [storage module](./storage.md), with no buffering of the file.

<!-- compiles: decls -->
```go
type ProfileForm struct {
	Form struct {
		Avatar bites.FormFile `validate:"accept=image/png image/jpeg,maxsize=2MiB,width=1-2048,height=1-2048"`
	}
}
```

## Stating the limits an upload needs

An `Upload` or `BodyReader` route must state `MaxBody` on the route, or it is refused at Registration. A multipart `Form` derives it.

How much an `Upload` may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default. A multipart `Form` has files whose `maxsize` the tags state, so the framework adds them up. `MaxBody` set only through `Options.Limits` does not count, because it is the default for every other route.

<!-- compiles: body -->
```go
upload := app.Public().Group("/uploads")
upload.Post("/users/{id}/avatar", setAvatar(func(string) io.Writer { return io.Discard }),
	bites.MaxBody(2<<20),
	bites.MaxParts(4),     // at most 4 parts in one upload; 128 by default
	bites.MaxInFlight(16), // at most 16 uploads of this route at once
	bites.BodyTimeout(time.Minute),
)
```

- [`MaxBody`](../reference/input.md#maxbody): a `Content-Length` over it is a 413 before `100 Continue`. A chunked body over it is a 413 when the byte past the limit arrives.
- [`MaxParts`](../reference/input.md#maxparts): more parts than allowed is a 413. The default is **128**.
- [`MaxInFlight`](../reference/input.md#maxinflight): a request over the count is a 503 with `code: "upload_busy"`, `Retry-After` (**5 s** by default via `Limits.UploadRetryAfter`), and the connection closed, before `100 Continue`, so the client never sends the body. There is no default, and it is counted per route even when given to a group.
- [`BodyTimeout`](../reference/input.md#bodytimeout): optional. It defaults to the larger of **30 s** and `MaxBody` at **128 KiB/s**, and covers the whole body, started when the handler first asks for a part. A client that is slow but steady is cut when it passes.

Other limits of the parser:

- A part header block over **8 KiB** or **16** fields is a 431.
- A boundary over **70** bytes or a missing one is a 400.
- A content type other than `multipart/form-data` is a 415. For a urlencoded `Form`, it is a type other than `application/x-www-form-urlencoded`.
- A body that ends inside a part is a 400.

The parser is the framework's own, because `mime/multipart` cannot bound its parts and headers. The [start-up log](./limits.md) says `unlimited` for an upload route without `MaxInFlight`.

## Why a part cannot be kept

An `Upload` and every `Part` from it work only while the handler runs. A `Part` works only until `NextPart` is called again.

- Read afterwards, they return [`ErrUploadClosed`](../reference/input.md#erruploadclosed).
- A `Part` read after `NextPart` moved on returns [`ErrPartClosed`](../reference/input.md#errpartclosed), never another request's data.

The window the bytes pass through is reused. A goroutine that keeps a part and reads it after the handler returned is cut short, and the connection never waits for it.

<!-- compiles-with: var in struct{ Body bites.Upload }; var dst io.Writer -->
<!-- compiles: body returns (bites.NoContent, error) -->
```go
part, _ := in.Body.NextPart()
go func() {
	_, err := io.Copy(dst, part) // ErrUploadClosed (or ErrPartClosed) once the handler has returned
	_ = err
}()
return bites.NoContent{}, nil
```

Copy what you need before returning, or stream it to its destination inside the handler. A handler that returns before the closing delimiter leaves a body unread, and the connection is closed after its answer.

## What is refused at Registration

Each of these panics naming the route:

```text
POST /up: Up.Body is an Upload, but the route has no MaxBody: how much a route may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default; give the route MaxBody(n)
	registered at main.go:15
```

- an `Upload` route with no `MaxBody`;
- an `Upload` on a `GET`, `HEAD` or `DELETE` route;
- an `Upload` held by a JSON body, a list, or a text field;
- a `BodyReader` with no `MaxBody`, on a `GET`, `HEAD` or `DELETE` route, or held by a JSON body or a list;
- a `Form` on a `GET`, `HEAD` or `DELETE` route, that is not a struct taken by value, beside a `Body` or an `Upload` in one Input;
- a multipart `Form` whose most cannot be derived (a list of files with no `max`) and has no `MaxBody`, and a `MaxBody` smaller than the derived number;
- a `FormFile` in a query, header, path or cookie field or a JSON `Body`;
- a file member that is a pointer, a map, an array, a `[]byte`, a `*multipart.FileHeader` or an `io.Reader`;
- a struct that embeds `FormFile` (the wrapper-type style with `Accept`, `MaxSize` and `Dimensions` methods);
- a file with no `maxsize`, an `accept` entry that is not a media type or that bites cannot tell by content, and a `maxsize` over `MaxBody`;
- a `width` or `height` beside an `accept` that lists more than PNG, JPEG and GIF, and a range whose minimum is over its maximum;
- a `Limits.UploadMemory`, `MaxFieldBytes` or `MaxFormBytes` below zero, and a `Limits.UploadDir` that does not exist or cannot be written;
- `MaxInFlight` or `MaxParts` with 0 or a negative number;
- a `Null` member or a nested struct in a `Form`.

A `MaxInFlight` on a route with no `Upload` or `BodyReader` is not refused, since a group's option reaches routes of every kind.

## Where to go next

- [Limits and timeouts](./limits.md): every limit and where each is set.
- [Errors](./errors.md): the status errors a part returns.
- [Testing](./testing.md): sending a form and its files over memory.
