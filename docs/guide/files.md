# Files

**Return a `File` made by `FileRoot`, `FileFS`, `FileOpen` or `FileBytes` to send a file, and serve a whole directory with `Static`.**

**Reference:** [`File`, `Static`](../reference/responses.md) · **Design:** [Responses](../design/responses.md)

Revalidation and ranges are answered for you. Every name that is missing or not allowed is the same 404.

## Sending a file from a directory

Open the directory once as an `os.Root`. Return [`FileRoot`](../reference/responses.md#fileroot) of it and the client's path inside it.

<!-- compiles: decls -->
```go
type Download struct {
	Name string `path:"name"` // {name...}: the rest of the path
}

type Assets struct {
	root *os.Root
}

func openAssets(dir string) (*Assets, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Assets{root: root}, nil
}

// hidden reports whether a part of name starts with a dot, as in .env and .git/config.
func hidden(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	return false
}

func (a *Assets) Get(ctx context.Context, in Download) (bites.File, error) {
	if hidden(in.Name) {
		return bites.File{}, bites.NotFound("no such file")
	}
	return bites.FileRoot(a.root, in.Name), nil
}
```

<!-- compiles: body -->
```go
assets, err := openAssets("public")
if err != nil {
	log.Fatal(err)
}
app.Public().Get("/assets/{name...}", assets.Get)
```

An `os.Root` refuses, in the operating system call itself, any name that leaves its directory: a `..`, an absolute name and a symbolic link that points out (Go 1.24). A name from the client cannot name a file outside the directory, even when the handler passes it straight through.

It can name a hidden file inside it. `FileRoot` and `FileFS` serve the name they are given, so a handler refuses hidden names from the client itself.

The answer carries `Content-Length`, `Last-Modified`, an `ETag` and `Accept-Ranges`. The body is read in **64 KiB** chunks as it is written, so a file is never held whole in memory, however large.

```http
GET /assets/logo.svg HTTP/1.1

HTTP/1.1 200 OK
Content-Type: image/svg+xml
Last-Modified: Fri, 30 Oct 2026 16:15:29 GMT
ETag: "18a3b5c2d1e0f4a7-4f9"
Accept-Ranges: bytes
Content-Length: 1273
```

## Sending a file from an fs.FS

Return [`FileFS`](../reference/responses.md#filefs) for an embedded or in-memory file system.

<!-- compiles: decls -->
```go
func fromFS(fsys fs.FS) func(context.Context, Download) (bites.File, error) {
	return func(ctx context.Context, in Download) (bites.File, error) {
		if hidden(in.Name) {
			return bites.File{}, bites.NotFound("no such file")
		}
		return bites.FileFS(fsys, in.Name), nil
	}
}
```

<!-- compiles: body -->
```go
root, err := os.OpenRoot("public")
if err != nil {
	panic(err)
}
app.Public().Get("/static/{name...}", fromFS(root.FS()))
```

An `fs.FS` is only ever handed a name that passes `fs.ValidPath` (no `..`, no leading slash, no empty element). What a symbolic link does is the file system's own rule. `os.DirFS` follows one that points out of its directory; an `os.Root`, and its `FS()`, refuses it.

A `File` is made by one of the four constructors, each of which says where the file is. A `File` with no source or two cannot be written. The zero `File{}` has none, and is a 500, logged, naming the constructors.

## Sending an object from a store, or bytes in memory

Return [`FileOpen`](../reference/responses.md#fileopen) for an object in S3, GCS or a database. Return [`FileBytes`](../reference/responses.md#filebytes) for bytes you already hold.

<!-- compiles: decls -->
```go
type Object struct {
	Name, Version string
	Size          int64
	Modified      time.Time
}

type Blobs interface {
	Stat(ctx context.Context, id string) (Object, error)
	Reader(ctx context.Context, id string) (io.ReadSeekCloser, error)
}

func fromStore(ctx context.Context, store Blobs, id string) (bites.File, error) {
	obj, err := store.Stat(ctx, id) // size, modified, content type: no body read
	if err != nil {
		return bites.File{}, bites.NotFound("no such upload")
	}
	f := bites.FileOpen(obj.Name, obj.Size, obj.Modified, func(ctx context.Context) (io.ReadSeekCloser, error) {
		return store.Reader(ctx, id)
	})
	f.Header.Set("ETag", `"`+obj.Version+`"`) // a zero modification time gives no made ETag
	return f, nil
}
```

Neither is a file system, so neither needs a fake one. Both get the ranges, validators, conditional requests, HEAD and `Attachment` of the other sources.

- The open function is called only when a body is sent, with the request's context. The context is cancelled when the client leaves, so a viewer who closes a 2 GB video stops the read from the store. The store call can carry the request's deadline and trace.
- The size and the modification time come from the row you already read, so a HEAD, a 304 and a 412 open nothing.
- The size given to `FileOpen` must be the length of what its function returns. A reader of another length is a 500 that names both numbers, found when the body is written (a HEAD cannot tell).
- Errors returned from `open` honour `*StatusError`, `HasStatus` and `Options.ErrorMapper`, including codes, members and headers. Unmapped `fs.ErrNotExist` is a 404, and any other error is a 500.
- The name is not looked up for either. It only gives the content type through its extension and the saved name for `Attachment`.

For bytes in memory, `bites.FileBytes("snapshot.json", snapshot, built)` is the whole answer. Do not change the slice until the answer is sent. A nil slice is an empty body.

## What a missing or forbidden name answers

These are all the same 404 problem+json:

- a name that is invalid, such as one with `..`
- a file that does not exist
- a file that is not a regular file, such as a directory or a device
- a name an `os.Root` refuses, such as a symbolic link out of the directory

The answer does not say which files exist.

```http
GET /assets/..%2Fsecret HTTP/1.1

HTTP/1.1 404 Not Found
Content-Type: application/problem+json

{"title":"Not Found","status":404}
```

Any other failure to read the file is a 500, logged. A file whose size differs when it is opened from when it was looked at is a 500. A file that shrinks while it is sent closes the connection after the bytes that existed, so the client sees a short body and not a wrong one.

## Content types

The content type is the first of these that is set:

1. the `ContentType` field
2. the type of the file name's extension
3. `application/octet-stream`

The extension's type comes from the system's MIME table with a built-in fallback. It differs between machines for uncommon extensions, so set `ContentType` for those. A `Content-Type` in `Header` replaces all of these. `Header` and `Cookies` work as on any [wrapper](./responses.md#the-other-status-wrappers).

<!-- compiles: decls -->
```go
func (a *Assets) Report(ctx context.Context, in struct{}) (bites.File, error) {
	f := bites.FileRoot(a.root, "reports/latest.parquet")
	f.ContentType, f.Attachment = "application/vnd.apache.parquet", "report.parquet"
	f.Header.Set("Cache-Control", "private, max-age=300")
	return f, nil
}
```

## Sending a file as a download

Set `Attachment` to the name the browser saves the file under.

<!-- compiles: decls -->
```go
func (a *Assets) Download(ctx context.Context, in Download) (bites.File, error) {
	if hidden(in.Name) {
		return bites.File{}, bites.NotFound("no such file")
	}
	f := bites.FileRoot(a.root, in.Name)
	f.Attachment = in.Name // reports/q3.pdf is saved as q3.pdf
	return f, nil
}
```

The answer carries `Content-Disposition: attachment`. The name is written by the standard library's `mime.FormatMediaType`: quoted when it needs it, and as `filename*=utf-8''...` (RFC 2231) when it is outside ASCII, which every browser reads.

The same field is on [`Bytes`](./responses.md#answering-with-text-or-bytes) and [`Stream`](./streaming.md#streaming-a-large-export). The header is sent on GET, HEAD, a 206 and with [`Options.Compression`](../reference/app.md#options) on. It is not sent on a 304.

Only the last element of the name is used, after the last `/` or `\`. A client's path or a database path can be given as it is and never names a directory on the user's disk. The tests `TestAFileWithAnAttachmentNameIsADownloadOnGetHeadRangeAndGzipButNotOnA304` and its twins for `Bytes` and `Stream` hold every row:

| `Attachment` | `Content-Disposition` |
|---|---|
| `report.pdf` | `attachment; filename=report.pdf` |
| `my report.pdf` | `attachment; filename="my report.pdf"` |
| `a"b.pdf` | `attachment; filename="a\"b.pdf"` |
| `laporan-é.pdf` | `attachment; filename*=utf-8''laporan-%C3%A9.pdf` |
| `reports/q3.pdf` | `attachment; filename=q3.pdf` |
| `../../etc/passwd` | `attachment; filename=passwd` |
| `dir/`, `.`, `..` | `attachment` (the browser names the file) |
| empty | no `Content-Disposition`: the browser shows the file when it can |

A line break or invalid UTF-8 in the name is percent-encoded into `filename*`, so a name cannot split the response.

To show a file in the browser with a name for when it is saved, put `inline; filename=...` in `Header`. A `Content-Disposition` there replaces `Attachment`.

## HEAD requests

A HEAD request, including the implicit one of a GET route, gets the head with the same `Content-Length` and no body. It opens nothing. The file is looked at, not opened, so a HEAD costs one stat. See [Routing](./routing.md#404-405-and-head).

## Revalidation: ETag, 304 and 412

Every `File` answers conditional requests itself. A browser that has the file gets a 304 with no body, and nothing is opened.

A file with a modification time is sent with `Last-Modified` and a strong `ETag`. The `ETag` is made of that time in nanoseconds and the size. The conditions are evaluated in the order RFC 9110 gives:

- `If-None-Match` and `If-Modified-Since` that still match give a 304.
- `If-Match` and `If-Unmodified-Since` that no longer match give a 412 problem+json.

```http
GET /assets/logo.svg HTTP/1.1
If-None-Match: "18a3b5c2d1e0f4a7-4f9"

HTTP/1.1 304 Not Modified
ETag: "18a3b5c2d1e0f4a7-4f9"
Last-Modified: Fri, 30 Oct 2026 16:15:29 GMT
```

A file with no modification time, as in an `embed.FS`, gets no validator from `File`. Serve it with [`Static`](#serving-a-directory), which hashes an `embed.FS` once into tags.

When the file is really a function of something else (a row, a version), put your own `ETag` in `Header`. It replaces the made one in the answer and in every comparison.

<!-- compiles: decls -->
```go
func (a *Assets) Export(ctx context.Context, in struct{}) (bites.File, error) {
	f := bites.FileRoot(a.root, "exports/latest.csv")
	f.Header.Set("ETag", `"export-v42"`)
	return f, nil
}
```

## Ranges

A GET with one byte range gets a 206 with those bytes. This is how a video seeks and a download resumes.

```http
GET /assets/intro.mp4 HTTP/1.1
Range: bytes=1048576-

HTTP/1.1 206 Partial Content
Content-Range: bytes 1048576-7340031/7340032
Content-Length: 6291456
```

- A range that starts past the end is a 416 problem+json with `Content-Range: bytes */size`.
- A request with several ranges gets the whole file with a 200, which RFC 9110 allows. A list of hundreds of overlapping ranges costs one scan and sends the file once.
- `If-Range` is honoured. A resumed download whose file changed gets the whole new file, never a splice of two versions.
- `Accept-Ranges: none` in `Header` turns ranges off for that answer.
- A 206 and a 416 are never compressed by [`Options.Compression`](../reference/app.md#options).

## Serving a directory

[`Router.Static(prefix, bites.Static{...})`](../reference/responses.md#routerstatic) serves every file under a prefix, from an `os.Root`, an `fs.FS` or an `embed.FS`, as a `File` is served.

<!-- compiles: decls -->
```go
//go:embed dist
var dist embed.FS

func serveFrontEnd(app *bites.App) error {
	site, err := fs.Sub(dist, "dist")
	if err != nil {
		return err
	}
	app.Public().Static("/", bites.Static{FS: site, Fallback: "index.html"})
	return nil
}
```

It is one route, `GET prefix/{path...}`. A more specific route wins over it, it runs your middleware, and it is left out of the API document.

- A path that ends in a slash is answered with `index.html` (or `Index`).
- A directory named without its slash is a 404, never a redirect.
- No directory is listed.
- An `embed.FS`, and any `fs.FS` whose files have no modification time such as one reached through `fs.Sub`, is read once at Registration. Every file is hashed into an `ETag`, so a request makes no stat.
- Any other source, an `os.Root` above all, is looked at on each request and sees files as they are now.
- A missing or unusable name is a 404. A file that cannot be read (too many open files, an I/O error) is a 500, logged.

**What is served:** every regular file under the directory, except hidden ones.

| Path | Answer |
|---|---|
| a part starts with `.` (`/.env`, `/.git/config`) | as a missing file: a 404, or the fallback; the access log says `static=hidden` |
| under `.well-known` (`/.well-known/security.txt`) | served |
| any path, with `Dotfiles: true` | served |

An `Index` or `Fallback` that names a hidden file without `Dotfiles` is refused at Registration. Everything else is published, so serve the directory the build writes:

<!-- compiles: body -->
```go
root, err := os.OpenRoot("web/dist")
if err != nil {
	panic(err)
}
app.Public().Static("/", bites.Static{Root: root})
```

A `//go:embed dist` also leaves out names that start with `.` or `_`.

**Precompressed twins:** put `app.js.br`, `app.js.zst` or `app.js.gz` beside `app.js` (Vite, esbuild or a build step make them). A browser gets the one its `Accept-Encoding` weighs highest, with `Content-Encoding` and the type of `app.js`. Every answer of a compressible type says `Vary: Accept-Encoding`. Nothing is compressed on the fly. A twin older than its file is not served, and the log says to compress it again.

**Cache headers by name:**

| Name | `Cache-Control` |
|---|---|
| with a content hash (`app-3f2a1b9c.js`, `index-BxR3k9aQ.js`) | `max-age=31536000, immutable` |
| `index.html` and the fallback | `no-cache`, because they name the hashed files |
| every other name | `no-cache`, which keeps the file in the browser and revalidates it with a 304, or `max-age=N` with `MaxAge` |

A build with another naming scheme gives `Immutable` its own test.

**The single-page-app fallback:** with `Fallback`, a browser loading `/dashboard/settings` gets `index.html`, so the app's own router can show the page. It is answered only for a navigation: a GET or HEAD whose `Accept` lists `text/html`, whose last segment has no extension, and whose first segment no other route uses.

So with `/api/...` routes registered, `/api/nothing` is still the API's 404 problem+json. A `fetch` never gets HTML. A missing `app.js` is a 404, not a page the browser tries to run.

```http
GET /api/nothing HTTP/1.1
Accept: text/html

HTTP/1.1 404 Not Found
Content-Type: application/problem+json
```

Middleware sees a `File` as a response with `Streaming()` true and a `Size()` of 0, because it is written by the same path as a [`Stream`](../reference/responses.md#stream) with a declared length. See [Middleware](./middleware.md). A body written this way is not compressed by [`Options.Compression`](../reference/app.md#options).

## Where to go next

- [Streaming and SSE](./streaming.md): bodies of unknown length.
- [Deploying](./deploying.md): putting a CDN or proxy in front of assets, and serving on several listeners.
