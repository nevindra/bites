# Forms and uploads

**A form is a `Form` section of the Input, read into a typed struct (urlencoded, or multipart when it holds a file), and an upload is read part by part while it arrives, so a large file is never held whole in memory.**

**Reference:** [`Form`, `Upload`, `Part`](../reference/input.md) · **Design:** [Request input](../design/request-input.md)

## Reading a form

**A [`Form`](../reference/input.md#form) section of the Input, with no file field, is read as `application/x-www-form-urlencoded`, and its fields decode exactly like a Query section.** It is a struct beside `Path`, `Query`, `Header`, `Cookie` and `Body`, so the handler reads `in.Form.Name` ([ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md)). The same field types, `Opt`, constraint types, lists from repeated keys and wire names apply ([Requests](./requests.md#text-values-are-decoded-by-type), [ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)).

<!-- compiles: decls -->
```go
type Signup struct {
	Form struct {
		Name bites.NonEmpty
		Tags []string
		Age  bites.Opt[int]
	}
}

func signup(ctx context.Context, in Signup) (bites.SeeOther, error) {
	f := in.Form
	if f.Age.Or(18) < 13 {
		return bites.SeeOther{}, bites.Forbidden("too young")
	}
	return bites.SeeOther{Location: "/welcome?name=" + string(f.Name)}, nil
}
```

<!-- compiles: body -->
```go
app.Post("/signup", signup)
```

A mistake is a 400 located as `body.name`, and a list element as `body.tags[1]`. Unlike a Query section, a form refuses a field the type does not have, exactly as a JSON body refuses an unknown member, because a misspelt field silently dropped is a lost write. Opt out with [`AcceptUnknownMembers`](../reference/input.md#acceptunknownmembers).

```http
POST /signup HTTP/1.1
Content-Type: application/x-www-form-urlencoded

name=Bob&tags=a&tags=b&age=x&zip=1

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"errors":[{"location":"body.age","message":"expected an integer"},{"location":"body.zip","message":"unknown field"}]}
```

A form with no file field is read as urlencoded only: a `multipart/form-data` body sent to it is a 415 that says the form has no file field, so it is not read as multipart. It stays a body read whole, like JSON, so [`Decompress`](../reference/input.md#decompress), `Idempotency` and the allocation budget apply to it, and the API document states one media type. `Form` must be a struct taken by value, and a `Body` beside it is refused (a request has one body). A `Null` field or a nested struct in it is refused at Registration with the text a Query field gets, and so is a `Form` on a `GET` route. A form has at most 64 fields and 8 lists, and at most `Limits.MaxFields` (100) keys in a request; raise that app-wide with [`WithLimits`](../reference/app.md#withlimits) ([Limits and timeouts](./limits.md)).

## Receiving an upload

**A `Body` of type [`Upload`](../reference/input.md#upload) is a `multipart/form-data` request the handler reads one part at a time.** [`in.Body.Each`](../reference/input.md#uploadeach) calls your function with each [`Part`](../reference/input.md#part), which has its `Name`, `FileName` and `ContentType` as strings and a `Read` for its body. Nothing is buffered whole: the window the bytes pass through is 32 KiB, so a 2 GiB upload costs the handler's own choices ([ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md)).

<!-- compiles: decls -->
```go
type SetAvatar struct {
	Path struct{ ID int64 }
	Body bites.Upload
}

// store stands for your storage: a file, an object store writer.
func setAvatar(store func(name string) io.Writer) func(context.Context, SetAvatar) (bites.NoContent, error) {
	return func(ctx context.Context, in SetAvatar) (bites.NoContent, error) {
		err := in.Body.Each(func(part bites.Part) error {
			if part.Name != "avatar" {
				return nil // skipped: what the part had left is passed over
			}
			_, err := io.Copy(store(part.ContentType), part)
			return err
		})
		return bites.NoContent{}, err // a status error from the upload (400, 408, 413, 431) is already the answer
	}
}
```

`Each` returns nil after the last part, and stops at the first error, whether your function returned it or reading the upload did, so the handler returns it as it is; the parts after it are not read. It is the loop over [`Next`](../reference/input.md#uploadnext), which returns the next part or `io.EOF` after the last; use `Next` when the parts are read one call at a time, such as a metadata field that decides where the file after it goes.

The other sections are decoded and `Validate` runs before the handler, and the body has not been read by then. A request the Input refuses never gets a `100 Continue` and never sends its body. `Each`, `Next` and `Read` return a [`StatusError`](../reference/errors.md#statuserror) for what the client got wrong (400, 408, 413, 431), so returning the error answers with the right status. The connection is closed after the answer either way.

`Upload` is the whole `Body`: it cannot be a field of a JSON body, a list, or a text section. `Name`, `FileName` and `ContentType` are data the client sent. `FileName` may be `../../etc/passwd`; the framework never opens it, and a handler that joins it to a directory has chosen to trust the client (open files through an `os.Root`, which refuses to leave its directory).

## Receiving a raw body as it arrives

**A `Body` of type [`BodyReader`](../reference/input.md#bodyreader) is the request body, whatever its media type, as an `io.Reader` the handler reads while it arrives.** It is for what is sent as the raw body of a `PUT` or `PATCH`: a chunk of a resumable upload, or a file sent as it is. A `[]byte` Body would hold the whole body in memory first; a `BodyReader` holds only what the handler's own buffer holds ([ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md)).

<!-- compiles: decls -->
```go
type PutPart struct {
	Path   struct{ ID string }
	Header struct {
		ContentType string `wire:"Content-Type"`
	}
	Body bites.BodyReader
}

// store stands for your storage: a file, an object store writer.
func putPart(store func(id string) io.Writer) func(context.Context, PutPart) (bites.NoContent, error) {
	return func(ctx context.Context, in PutPart) (bites.NoContent, error) {
		_, err := io.Copy(store(in.Path.ID), in.Body)
		return bites.NoContent{}, err // a status error from the body (400, 408, 413) is already the answer
	}
}
```

It has the rules of an `Upload`: the route must state `MaxBody` (refused at Registration without), `BodyTimeout` defaults to the larger of 30 s and `MaxBody` at 128 KiB/s and covers the whole body from the first `Read`, `MaxInFlight` bounds the bodies in flight, and `Read` returns a [`StatusError`](../reference/errors.md#statuserror) for a body that is too large (413), too slow (408) or cut short (400), so returning it answers correctly and the connection is closed after the answer. A `BodyReader` is valid only while the handler runs: after it returns, `Read` fails with `ErrUploadClosed`. The media type is not checked; a handler that wants `application/pdf` reads the `Header` section.

## Receiving a form with its files

**A [`Form`](../reference/input.md#form) section that holds a file field is read as `multipart/form-data` and decoded into the struct before the handler runs.** There is no second type to choose: the file field is what makes the form multipart. Ask one question to choose between it and an `Upload`: does the handler need the bytes while they arrive? If it streams a file to a store, checks a signature on the way, or takes a file larger than it can keep, the body is an `Upload`. If it wants the fields and the files together as values (a title and a photo, a CSV and its options), the body is a multipart `Form` ([ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md)).

A text field is declared as in a urlencoded `Form`. A file field is a [`FormFile`](../reference/input.md#formfile), or a named struct that embeds one when the field must say what it accepts (`Accept` lists the media types the content may be, `MaxSize` the most bytes and `Dimensions` the pixels of an image: three methods, read once at Registration). A bare file is exactly one and required, `Opt[F]` is at most one, and `[]F` is any number under one name.

<!-- compiles: decls -->
```go
type CoverPhoto struct{ bites.FormFile }

func (CoverPhoto) Accept() []string { return []string{"image/png", "image/jpeg"} }
func (CoverPhoto) MaxSize() int64   { return 5 << 20 }
func (CoverPhoto) Dimensions() bites.Dimensions {
	return bites.Dimensions{MaxWidth: 4096, MaxHeight: 4096, MinWidth: 64, MinHeight: 64}
}

type NewListing struct {
	Form struct {
		Title   bites.NonEmpty
		Price   int64
		Cover   CoverPhoto            // exactly one file, required
		Gallery Photos                // zero to 8 files under one name
		Floor   bites.Opt[CoverPhoto] // at most one file
	}
}

// Photos is a list of files: its Items method says how many.
type Photos []CoverPhoto

func (Photos) Items() (min, max int) { return 0, 8 }

// save stands for your storage.
func create(save func(title string, size int64, r io.Reader) error) func(context.Context, NewListing) (bites.Created[string], error) {
	return func(ctx context.Context, in NewListing) (bites.Created[string], error) {
		f := in.Form
		r, err := f.Cover.Open() // an independent reader over this request's copy
		if err != nil {
			return bites.Created[string]{}, err
		}
		defer r.Close()
		if err := save(string(f.Title), f.Cover.Size, r); err != nil { // copy it out here
			return bites.Created[string]{}, err
		}
		return bites.Created[string]{Location: "/listings/1"}, nil
	}
}
```

Route it with no `MaxBody` at all: `app.Post("/listings", create(save))`. **The most the route may receive is derived at Registration** from the form: the `MaxSize` of every file field (a list of files is `MaxSize` times the maximum of its `Items`, so `CoverPhoto` once, `Photos` 8 times and `Floor` once is 10 files of 5 MiB), plus `Limits.MaxFormBytes` (1 MiB by default) when the form has any text field, plus 1 KiB of framing for each of the route's `MaxParts` parts (128 by default, so 128 KiB). A browser writes about 200 bytes of framing for a part; 1 KiB covers a boundary line, a `Content-Disposition` with a 255-byte file name and a `Content-Type`. The start-up log says so, as `upload POST /listings: max body bytes, derived from the Form's MaxSize, MaxFormBytes and MaxParts` with `source=default`, and the body timeout is derived from it as for any upload. A `MaxBody` you give, on the route or a group above it, is kept when it is at least the derived number and refused, naming that number, when it is smaller; a number written by hand drifts from the types, which is why none is needed. A file type with no `MaxSize` (a bare `FormFile`), or a list of files with no `Items`, cannot be derived from, so the route is refused until it is given `MaxBody`. Files past the maximum of `Items` are a 400 at the field and are not received.

- **A file is valid only while the handler runs.** After the handler returns, `Open` and every reader from it return `ErrUploadClosed`, whether the file is small or large, so a goroutine that kept one fails the same way every time. A handler that wants the file after it returns (a queue, a worker) copies it inside the handler.
- **Small files stay in memory and large ones go to a temporary file.** Up to 256 KiB of files a request, and 32 MiB for the whole app (`Limits.UploadMemory`), are kept in memory; a file that would pass either goes to an unlinked temporary file in `Limits.UploadDir` (`os.TempDir()` by default) and the client is told nothing. Both figures are judgements, not measurements of your workload. The framework closes the file when the request ends, so a panic or a crash leaves nothing in the directory. If the directory is on `tmpfs`, the start-up log warns that a file written there is memory.
- **Mistakes are located and listed together.** `body.title` `required`, `body.cover` `required` for a missing file, `body.cover` `expected one file, got 2`, `body.cover` `the file must be image/png or image/jpeg, and its content is application/pdf` (a 400: see the next section), `body.cover` `the image is 5000 pixels wide, at most 4096 are allowed`, `body.price` `expected an integer`. A file over `MaxSize` is a 413 at `body.cover` and so is a text field over `Limits.MaxFieldBytes` (64 KiB) or all the text over `Limits.MaxFormBytes` (1 MiB).
- **The other sections are decoded first.** A mistake in the path, the query, a header or a cookie is a 400 answered before a byte of the body is read, so a client that asked for `100-continue` never sends the body; the body mistakes are listed once those are right. `Validate` runs after the body is read and may call `Size` and `ContentType` of a file.
- **The whole body is read before the handler.** A route that wants to refuse after the first field (a quota on the owner named in field one) pays for the whole body, where an `Upload` could stop at once.
- `Name`, `FileName` and `ContentType` of a file are data the client sent, as for a `Part`.

Test it without building the body by hand: `srv.Do(bitetest.Request{Method: "POST", Target: "/listings", Form: listingForm{Title: "Flat"}, Files: []bitetest.File{{Field: "cover", FileName: "c.png", Content: png}}})` writes the text fields under the route's wire names and the files as parts ([Testing](./testing.md)).

## Checking what a file is

**`Accept` checks the bytes of the file, never its name or the type the client sent, because both are what an attacker types.** The first bytes are matched against the signatures of the types in [`SniffedTypes`](../reference/input.md#sniffedtypes) (PNG, JPEG, GIF, WebP, BMP, ICO, AVIF, HEIC, PDF, ZIP, gzip, MP3, WAV, Ogg, MP4, WebM, `text/plain` and `application/octet-stream`), so a PDF sent as `image/png` is a 400 at `body.cover` that says `its content is application/pdf`, and a PNG sent as `application/octet-stream` (what curl and many phones declare) passes. A file of a type you did not list is never kept in memory or on disk: it is refused on its first 32 KiB and the rest is discarded as it arrives.

- **List the types, not the extensions.** A `.docx` or an `.xlsx` is a ZIP, so its type is `application/zip`; a CSV, a JSON document, an HTML page and an SVG are all `text/plain`. An `Accept` entry the sniffer cannot name (`text/csv`) is refused at Registration with the list it can, since it could never match. For text, list `text/plain` and check the rest in `Validate`. SVG is never an image here (it is text, and `image/*` does not admit it): a service that takes SVG must treat it as the script carrier it is.
- **Bound the pixels with `Dimensions`.** `MaxWidth` and `MaxHeight` are required: only the header of the image is read, so a 33-byte PNG that declares 60000 by 60000 pixels is refused by the bound before anything is allocated for it. It applies to PNG, JPEG and GIF, the formats the standard library measures; WebP is not among them, so a `Dimensions` beside an `Accept` that lists anything else is refused at Registration.
- **`f.Sniffed` is what the file is.** Use it to choose the extension of the key you store under, and `f.ContentType` only as what the client claimed. A file served back must still go out under the type of its key with `X-Content-Type-Options: nosniff`: the check says what a file starts as, not that it is harmless.
- **An `Upload` has `bites.SniffMediaType`.** The framework does not check a part the handler reads. `typ, whole, err := bites.SniffMediaType(part)` reads at most 512 bytes, names the type, and returns a reader that yields the whole part again, so the handler refuses a type it does not store and passes `whole` to `Put` of the [storage module](./storage.md), with no buffering of the file.

```go
type Avatar struct{ bites.FormFile }

func (Avatar) Accept() []string { return []string{"image/png", "image/jpeg"} }
func (Avatar) MaxSize() int64   { return 2 << 20 }
func (Avatar) Dimensions() bites.Dimensions {
	return bites.Dimensions{MaxWidth: 2048, MaxHeight: 2048}
}
```

## Stating the limits an upload needs

**An `Upload` or `BodyReader` route must state `MaxBody`, on the route or on a group above it, or it is refused at Registration; a multipart `Form` derives it.** How much an `Upload` may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default; a multipart `Form` has files whose `MaxSize` the types state, so the framework adds them up. `MaxBody` set only through `WithLimits` does not count, because it is the default for every other route ([ADR 0024](../adr/0024-limits-are-on-by-default.md)).

<!-- compiles: body -->
```go
upload := app.Group("/uploads", bites.MaxBody(2<<20))
upload.Post("/users/{id}/avatar", setAvatar(func(string) io.Writer { return io.Discard }),
	bites.MaxParts(4),     // at most 4 parts in one upload; 128 by default
	bites.MaxInFlight(16), // at most 16 uploads of this route at once
	bites.BodyTimeout(time.Minute),
)
```

- [`MaxBody`](../reference/input.md#maxbody): a `Content-Length` over it is a 413 before `100 Continue`, and a chunked body over it is a 413 when the byte past the limit arrives.
- [`MaxParts`](../reference/input.md#maxparts): more parts than allowed is a 413; the default is 128.
- [`MaxInFlight`](../reference/input.md#maxinflight): a request over the count is a 503 with `Retry-After` and the connection closed, before `100 Continue`, so the client never sends the body. There is no default, and it is counted per route even when given to a group.
- [`BodyTimeout`](../reference/input.md#bodytimeout): optional; it defaults to the larger of 30 s and `MaxBody` at 128 KiB/s, and covers the whole body, started when the handler first asks for a part. A client that is slow but steady is cut when it passes.

A part header block over 8 KiB or 16 fields is a 431, a boundary over 70 bytes or a missing one is a 400, and a content type other than `multipart/form-data` is a 415 (for a urlencoded `Form`, other than `application/x-www-form-urlencoded`). The parser is the framework's own (`mime/multipart` cannot bound its parts and headers), and a body that ends inside a part is a 400. The [start-up log](./limits.md) says `unlimited` for an upload route without `MaxInFlight`.

## Why a part cannot be kept

**An `Upload` and every `Part` from it work only while the handler runs, and a `Part` that `Each` gives only until your function returns.** Read afterwards they return [`ErrUploadClosed`](../reference/input.md#erruploadclosed), and a `Part` read after `Next` moved on returns [`ErrPartClosed`](../reference/input.md#errpartclosed), never another request's data ([ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)). The window the bytes pass through is reused, so a goroutine that keeps a part and reads it after the handler returned is cut short, and the connection never waits for it.

```go
part, _ := in.Body.Next()
go func() {
	_, err := io.Copy(dst, part) // ErrUploadClosed (or ErrPartClosed) once the handler has returned
	_ = err
}()
return bites.NoContent{}, nil
```

Copy what you need before returning, or stream it to its destination inside the handler. A handler that returns before the closing delimiter leaves a body unread, and the connection is closed after its answer.

## What is refused at Registration

**Each of these panics naming the route** ([ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)):

```text
POST /up: Up.Body is an Upload, but the route has no MaxBody: how much a route may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default; give MaxBody(n) to the route or to a group above it
	registered at main.go:15
```

- an `Upload` route with no `MaxBody`, on the route or a group;
- an `Upload` on a `GET`, `HEAD` or `DELETE` route;
- an `Upload` held by a JSON body, a list, or a text section;
- a `BodyReader` with no `MaxBody`, on a `GET`, `HEAD` or `DELETE` route, or held by a JSON body or a list;
- a `Form` on a `GET`, `HEAD` or `DELETE` route, that is not a struct taken by value, beside a `Body` or an `Upload` in one Input;
- a multipart `Form` whose most cannot be derived (a bare `FormFile`, a file type with no `MaxSize`, a list of files with no `Items`) and has no `MaxBody`, and a `MaxBody` smaller than the derived number;
- a `FormFile` in a Query, a Header, a Path, a Cookie or a JSON `Body`, a file field that is a pointer, a map, an array, a `[]byte`, a `*multipart.FileHeader` or an `io.Reader`, an `Accept` entry that is not a media type or that bites cannot tell by content, a `Dimensions` with no maximum, with a minimum over its maximum, or beside an `Accept` that lists more than PNG, JPEG and GIF, and a `MaxSize` under 1 or over `MaxBody`;
- a `Limits.UploadMemory`, `MaxFieldBytes` or `MaxFormBytes` below zero, and a `Limits.UploadDir` that does not exist or cannot be written;
- `MaxInFlight` or `MaxParts` with 0 or a negative number;
- a `Null` field or a nested struct in a `Form`.

A `MaxInFlight` on a route with no `Upload` or `BodyReader` is not refused, since a group's option reaches routes of every kind.

## Where to go next

- [Limits and timeouts](./limits.md): every limit and where each is set.
- [Errors](./errors.md): the status errors a part returns.
- [Testing](./testing.md): sending a form and its files over memory.
