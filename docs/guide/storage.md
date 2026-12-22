# Storing files

**Keep uploaded files with the `storage` package: one interface over a directory, an S3-compatible store and a memory disk, with safe keys, a default size limit, ranged serving and temporary URLs.**

**Reference:** [`storage`](../reference/storage.md) · **Design:** [File storage](../design/storage.md)

A file a user uploads has to live somewhere that is not the process: a directory in development, S3 or R2 in production, memory in a test. `storage.Store` is that place. Your handlers hold it as a field, so the same handler runs on all three.

```sh
go get github.com/nevindra/bites/storage
```

## Choosing a disk

A disk is a value you make once and put in the struct your handlers are methods of. There is no registry to look a disk up by name.

<!-- compiles-with: var cfg struct{ S3 struct{ Endpoint, Region, Bucket, AccessKey, SecretKey string } } -->
<!-- compiles: body -->
```go
// development: a directory that exists; NewLocalWith(dir, storage.LocalOptions{...}) gives the knobs
local := storage.NewLocal("var/uploads")
app.Manage(local) // its Check stops the start, naming the directory, when it is missing or cannot be written

// production: AWS S3, Cloudflare R2 or MinIO
s3 := storage.NewS3(storage.S3Options{
	Endpoint:    cfg.S3.Endpoint, // empty is AWS in Region
	Region:      cfg.S3.Region,   // "auto" for R2
	Bucket:      cfg.S3.Bucket,
	Credentials: storage.StaticCredentials(cfg.S3.AccessKey, cfg.S3.SecretKey, ""),
})
app.Manage(s3) // its Check, at start: credentials, bucket and endpoint

// a test
mem := storage.NewMemory(storage.MemoryOptions{})
```

Every disk has a `MaxSize`, **1 GiB** unless you give another (**64 MiB** for memory). Every object is private.

`NewLocal`, `NewLocalWith` and `NewS3` panic, naming the line, for an option that cannot work: an empty directory, a `GetLink` without a `PutLink`, a bucket with a slash.

A Local and an S3 disk are Components, so `app.Manage` calls their `Check` before the app accepts a connection:

- Local's fails, naming the directory, when it does not exist or cannot be written. `NewLocal` creates nothing, so a mistyped path is not a new empty disk. Make the directory.
- S3's finds a wrong credential, bucket or endpoint and says which option to look at.

The credentials are yours to give, as a function the disk calls for every request. Use `storage.StaticCredentials` for a key from your configuration. For temporary ones (an instance role, a web identity), write a `storage.CredentialsFunc` that caches them until shortly before they expire. The module does not read the environment or an instance role itself.

`HTTPClient` is an [`httpclient.Doer`](../reference/httpclient.md#httpclientdoer): the one `Do(*http.Request)` method that an `*http.Client` and the `httpclient` module's `*Client`, with its timeouts and retries, both have.

Give S3 an `httpclient.Client` of its own. `NewS3` refuses one that cannot carry `MaxSize`:

| Client | Refused when | Raise |
|---|---|---|
| `Timeout` | **0** (30 seconds for an attempt, body included) and `MaxSize` is over **30 MiB** | `Timeout`, for your largest object over your slowest link |
| `MaxResponseBody` | under `MaxSize` (**10 MiB** by default) | `MaxResponseBody` to `MaxSize` |

With `Retry` set, the client repeats a read, a delete and a part held in memory that failed. A body you stream to `Put` is sent once, and so is a `Put` with `IfNoneMatch`: when its answer is lost, ask `Stat` whether the object is there.

## Keys

A key is the name of an object: `avatars/42.png`. Every disk checks it the same way. A key is never changed to make it valid.

A key is refused, with a 400 that names the rule, when it:

- is empty or over **1024 bytes**;
- is not UTF-8;
- has a control character or a backslash;
- starts or ends with `/`, or has `//`;
- has a part that starts with a dot, which covers `..` and hidden files.

Local also refuses a `Put` whose last part is over **249 bytes**, or another part over **255**: a file system holds no longer name. The message is `invalid file name: ` and the rule, never the key.

Make the key yourself, from an id and an extension you chose, and never from the client's file name. When you give no `ContentType`, an object is stored with the type of its key's extension. A client who names the file `x.html` and has it served inline has put a page on your origin. A list of the extensions you accept is the check.

<!-- compiles: decls -->
```go
var types = map[string]string{"image/png": ".png", "image/jpeg": ".jpg"}

func avatarKey(userID, contentType string) (string, error) {
	ext, ok := types[contentType]
	if !ok {
		return "", bites.NewError(415, "an avatar is a PNG or a JPEG")
	}
	return "avatars/" + userID + ext, nil
}
```

## Receiving a file

A file a form uploaded is one call: `store.PutFile(ctx, key, file)`. It opens the file, writes it with `Put` and closes it. It stores the size the framework received and the type it sniffed from the bytes, never the client's, so the object is served as what it is. It is on every disk, and the key rules and `MaxSize` hold as for `Put`.

<!-- compiles-with: type Handlers struct{ files storage.Store }; func (h *Handlers) isThatUser(context.Context, bites.Request) error { return nil } -->
<!-- compiles: decls -->
```go
type UploadAvatar struct {
	ID   string `path:"id"`
	Form struct {
		Avatar bites.FormFile `validate:"accept=image/png image/jpeg,maxsize=5MiB"`
	}
}

func (h *Handlers) UploadAvatar(ctx context.Context, in UploadAvatar) (bites.NoContent, error) {
	_, err := h.files.PutFile(ctx, "avatars/"+in.ID+in.Form.Avatar.Ext(), in.Form.Avatar)
	return bites.NoContent{}, err
}
```

`PutFile` takes no `PutOptions`. For `CacheControl`, `Metadata` or `IfNoneMatch`, open the file (`in.Form.Avatar.Open()`) and call `Put`.

### A body that is not a form

Give the Input a `bites.BodyReader` and hand it to `Put`. The body is not held in memory: `Put` reads it as it arrives and the disk writes it as it reads.

<!-- compiles: decls -->
```go
type PutAvatar struct {
	ID   string `path:"id"`
	Body bites.BodyReader
}

func (h *Handlers) PutAvatar(ctx context.Context, in PutAvatar) (bites.NoContent, error) {
	key := "avatars/" + in.ID + ".png"
	if _, err := h.files.Put(ctx, key, in.Body, storage.PutOptions{ContentType: "image/png", CacheControl: "private, max-age=3600"}); err != nil {
		return bites.NoContent{}, err // a 413 for too large, a 400 for a key, a 500 and a log line otherwise
	}
	return bites.NoContent{}, nil
}
```

<!-- compiles-with: var h *Handlers -->
<!-- compiles: body -->
```go
app.Require(bites.Allow(h.isThatUser)).Put("/users/{id}/avatar", h.UploadAvatar, bites.MaxBody(5<<20))
```

The route's `MaxBody` ends a body that is too large with a 413 as it arrives, and the disk's `MaxSize` does the same. Bound the route, and set `MaxSize` to what an object may be.

| `PutOptions` field | Meaning |
|---|---|
| `Size` | Leave at 0 when the length is not known. Give the `Content-Length` when you have read it and want a body of another length refused. 0 means unknown, not empty. |
| `ContentType` | The type you checked. It is stored with the object and `storage.Serve` serves it, so a key without an extension (`avatars/7`) still serves as `image/png`. |
| `CacheControl` | The object's `Cache-Control`. |
| `Metadata` | Lowercase keys, printable ASCII. |
| `IfNoneMatch` | Create only: a taken key is `ErrExists`, a 409. |

A value a disk cannot keep is an error that names it.

Nothing is visible under the key until the whole body has been stored. A connection that breaks half way leaves the old avatar, or none. A streamed multipart body works the same way with `bites.Upload`, one `Put` for each `Part`.

### Checking the bytes

Check what the file is before it is stored. The type the client sends is what an attacker types.

- With a multipart `Form`, give the file field a `validate:"accept=image/png image/jpeg"` rule. Use `f.Ext()` for the extension of the key, which comes from the sniffed `f.ContentType`. A file that is not on the list never reaches your handler.
- With an `Upload`, `typ, whole, err := bites.SniffMediaType(part)` names the type from the first 512 bytes. It returns a reader that yields the whole part, which you pass to `Put`.

[Checking what a file is](./forms-and-uploads.md#checking-what-a-file-is) has the rules and the types.

### Errors

Return what `Put` returned. The errors that mean the client's request was wrong are statuses, so `return ..., err` answers correctly:

| Error | Status |
|---|---|
| `ErrInvalidKey` | 400 |
| `ErrTooLarge` | 413 |
| `ErrConflict` | 409 |

Everything else is a 500 whose cause is in the log, with the operation, the key and, for S3, the store's own code.

## Serving a file

Return `storage.Serve` from a handler. It answers `Range`, `If-None-Match`, `If-Modified-Since` and `HEAD` itself. A 304 or a HEAD reads nothing from the store, and a viewer who closes the page stops the read. The route states who may read it: a `Policy`, like any other route.

<!-- compiles-with: type GetAvatar struct{ ID string `path:"id"` }; type GetInvoice struct{ ID string `path:"id"` } -->
<!-- compiles: decls -->
```go
func (h *Handlers) Avatar(ctx context.Context, in GetAvatar) (bites.File, error) {
	return storage.Serve(ctx, h.files, "avatars/"+in.ID+".png")
}

func (h *Handlers) Invoice(ctx context.Context, in GetInvoice) (bites.File, error) {
	f, err := storage.Serve(ctx, h.files, "invoices/"+in.ID+".pdf")
	f.Attachment = "invoice-" + in.ID + ".pdf" // the browser saves it under this name
	return f, err
}
```

A key that holds nothing is a 404 with the message `no such file`, never the key. If the object is replaced between `Stat` and `Open` (even with a same-size file), `Serve` checks the ETag and fails that response with `ErrChanged` (a 500, logged) instead of mixing versions.

**Compressed objects:** an object another tool stored with `Content-Encoding: gzip` on S3 is sent as it is stored, with that header, and the browser unpacks it. `Stat` gives the encoding in `ContentEncoding`.

**What the browser shows.** Safe raster images (`image/png`, `image/jpeg`, `image/gif`, `image/webp`, `image/avif`, `image/bmp`, `image/x-icon`), PDF, video and audio are shown in the page. Any other type, HTML and SVG included, is sent as a download.

| Answer | Sent for a type outside the list |
|---|---|
| `Content-Disposition` | `attachment`, saved under the last part of the key |
| `Content-Security-Policy` | `sandbox` |
| `X-Content-Type-Options` | `nosniff`, on every answer |

An uploaded page then cannot run a script with your cookies. To show such an object, set `f.Attachment = ""`. It is still sandboxed, so its scripts do not run. Delete `Content-Security-Policy` from `f.Header` only for objects that people you trust upload.

## Letting the client talk to the store

A temporary URL lets a browser download or upload without the bytes passing through your server. Assert `storage.Presigner`, which S3, Local (with `GetLink` and `PutLink`) and Memory implement.

<!-- compiles-with: type Link struct{ URL string; Expires time.Time } -->
<!-- compiles: decls -->
```go
func (h *Handlers) AvatarLink(ctx context.Context, in GetAvatar) (Link, error) {
	p := h.files.(storage.Presigner)
	s, err := p.PresignGet(ctx, "avatars/"+in.ID+".png", storage.GetURL{Expires: time.Hour})
	return Link{URL: s.URL, Expires: s.Expires}, err
}
```

A temporary URL works until `Expires`: **15 minutes** when zero, and at least **1 second** up to **7 days** when set. With `Attachment`, the browser saves a download under that name.

`PresignPut` requires `Size > 0` (up to `MaxSize`) and `Expires` of 0 or at least **1 second**. It signs the exact size and the key's `Content-Type`, returning both in `Signed.Header` on S3, Local and Memory. The client must send those headers, and a body of another length is refused by the store.

<!-- compiles-with: var p storage.Presigner; var id string; var in struct{ Body struct{ Size int64 } } -->
<!-- compiles: body -->
```go
s, err := p.PresignPut(ctx, "uploads/"+id+".pdf", storage.PutURL{Size: in.Body.Size, Expires: 10 * time.Minute})
// answer {url, method, headers} and the browser does: fetch(url, {method: "PUT", headers, body: file})
```

A URL is built with no call to the store, so it is also given for a key that holds nothing. Treat it as a secret until it expires.

### On the local disk

Local has no address of its own, so a temporary URL is a [signed URL](./security.md#signed-links) of two routes you register. You give Local the two lines that sign them.

`Signer.SignURL(route, in, expires)` signs the URL of a typed route, so only your code can: it holds the routes and the `Signer`. Register the routes on a Router from `app.Require(seal.SignedURL(signer))`, since the link is the credential. Keep each `Route`, and give `NewLocalWith` a `GetLink` and a `PutLink` that call `SignURL` for them:

<!-- compiles: decls -->
```go
type GetFile struct {
	Key        string `path:"key"` // {key...}
	Attachment string `query:"attachment"`
}

type PutFile struct {
	Key  string `path:"key"`
	Size int64  `query:"size"` // signed with the URL
	Body bites.BodyReader
}

type Files struct {
	disk   *storage.Local
	signer *seal.Signer
	show   bites.Route[GetFile]
	put    bites.Route[PutFile]
}

func newFiles(dir string, signer *seal.Signer) *Files {
	f := &Files{signer: signer}
	f.disk = storage.NewLocalWith(dir, storage.LocalOptions{
		GetLink: func(key, attachment string, exp time.Time) (string, error) {
			return f.signer.SignURL(f.show, GetFile{Key: key, Attachment: attachment}, exp)
		},
		PutLink: func(key string, size int64, exp time.Time) (string, error) {
			return f.signer.SignURL(f.put, PutFile{Key: key, Size: size}, exp)
		},
	})
	return f
}

func (f *Files) Routes(app *bites.App) {
	signed := app.Require(seal.SignedURL(f.signer))
	f.show = signed.Get("/files/{key...}", func(ctx context.Context, in GetFile) (bites.File, error) {
		file, err := storage.Serve(ctx, f.disk, in.Key)
		file.Attachment = in.Attachment
		return file, err
	})
	f.put = signed.Put("/files/{key...}", func(ctx context.Context, in PutFile) (bites.NoContent, error) {
		_, err := f.disk.Put(ctx, in.Key, in.Body, storage.PutOptions{Size: in.Size})
		return bites.NoContent{}, err
	}, bites.MaxBody(100<<20))
}

func newFilesApp(files *Files) *bites.App {
	app := bites.New(bites.Options{Hosts: []string{"api.example.com"}}) // the hosts the app serves
	files.Routes(app)
	return app
}
```

- **Name your hosts.** `app.Check` refuses a `SignedURL` route on an app with no `Options.Hosts`, since the links are given to people whole.
- The signature covers the path and the query. Another key or another size is a 403, and so is an expired link, whose message says when it expired.
- A body that is not the signed size is refused by `Put`.
- The links work once `app.Check` has run, which `ListenAndServe` and `bitetest.New` do.
- `GetLink` and `PutLink` return the path `SignURL` returns, with the scheme and host in front when the browser is on another origin. The `Signed.URL` your handler gives out is what they return.
- Give both or neither. A Local with neither answers `PresignGet` and `PresignPut` with an error that says to give them.
- The code that asks for the URLs is the same as for S3.
- When a file's link is all your app ever hands out, skip `Presigner` and call `SignURL` from the handler, as [signed links](./security.md#signed-links) does.

## Listing and removing

`List` returns a page in the order of the keys, and `Next` is the `After` of the next page. A prefix matches bytes, so `avatars/4` lists `avatars/42.png` and `avatars/4.png`. End it with `/` to mean a folder.

<!-- compiles: body returns (error) -->
```go
after := ""
for {
	page, err := h.files.List(ctx, storage.ListOptions{Prefix: "exports/", After: after, Limit: 100})
	if err != nil {
		return err
	}
	for _, o := range page.Objects {
		fmt.Println(o.Key, o.Size, o.ModTime)
	}
	if page.Next == "" {
		break
	}
	after = page.Next
}
```

- On Local, a page reads and sorts the whole folder: **10,000** files in one folder take about 50 ms to list, **40,000** over a second. Split a large one by the start of the id, `avatars/ab/abc123.png`.
- `Delete` of a key that holds nothing is not an error.
- `storage.Copy(ctx, store, from, to)` is one request on S3 and keeps the type, Cache-Control and metadata. On a disk that cannot copy itself it reads and writes, and refuses an object that has a `ContentEncoding`.
- There is no `Move`. Copy, then delete, and decide what a failure between them means.

## Testing

Give the handlers `storage.NewMemory`. It has the same keys, limits and errors, so a test that passes on it fails for the reasons a real disk would. The `Presigner` it implements gives `memory:` URLs a test can read.

<!-- compiles-with: var png []byte; func newApp(storage.Store) *bites.App { return nil } -->
<!-- compiles: decls -->
```go
func TestAvatarIsServed(t *testing.T) {
	files := storage.NewMemory(storage.MemoryOptions{})
	files.Put(context.Background(), "avatars/7.png", bytes.NewReader(png), storage.PutOptions{Size: int64(len(png)), ContentType: "image/png"})
	c := bitetest.New(t, newApp(files))
	c.Get("/users/7/avatar").Expect(200).ExpectHeader("Content-Type", "image/png")
}
```

A disk of your own is held to the same promises by `storagetest.TestStore(t, newStore)`, one subtest for each. Its `PutFile` is held by `storagetest.TestPutFile(t, newStore)`, which serves a route of its own through `bitetest`.

The S3 disk of the module is tested against a store in the test's own process, and against a real one when `BITES_S3_URL` is set (`http://access:secret@127.0.0.1:9000`, a MinIO). Without it those tests are skipped, saying so.

## What is not here

The module has no public files, no sniffing, no image variants and no resumable uploads.

- A public asset is a [`Static`](./files.md) route.
- The module stores the type you state and never guesses one from the bytes.
- A variant is something you make and store under a key of its own.
- An upload that must resume is chunks you `Put` under keys of their own.
