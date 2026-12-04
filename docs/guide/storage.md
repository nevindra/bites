# Storing files

**Keep uploaded files with the `storage` module: one interface with a directory, an S3-compatible store and a memory disk, keys that cannot name a place outside the store, a size limit on by default, a handler that serves an object with ranges, and temporary URLs for downloading and uploading directly.**

**Reference:** [`storage`](../reference/storage.md) · **Design:** [File storage](../design/storage.md)

A file a user uploads has to live somewhere that is not the process: a directory in development, S3 or R2 in production, memory in a test. `storage.Store` is that place, and your handlers hold it as a field, so the same handler runs on all three.

```sh
go get github.com/nevindra/bites/modules/storage
```

## Choosing a disk

**A disk is a value you make once and put in the struct your handlers are methods of.** There is no registry to look a disk up by name.

```go
// development: a directory, created when it is missing
local, err := storage.NewLocal("var/uploads", storage.LocalOptions{})

// production: AWS S3, Cloudflare R2 or MinIO
s3 := storage.NewS3(storage.S3Options{
	Endpoint:    cfg.S3.Endpoint, // empty is AWS in Region
	Region:      cfg.S3.Region,   // "auto" for R2
	Bucket:      cfg.S3.Bucket,
	Credentials: storage.StaticCredentials(cfg.S3.AccessKey, cfg.S3.SecretKey, ""),
})
if err := s3.Check(ctx); err != nil { // at start: credentials, bucket and endpoint
	log.Fatal(err)
}

// a test
mem := storage.NewMemory(storage.MemoryOptions{})
```

Every disk has a `MaxSize`, 1 GiB unless you give another (64 MiB for memory), and every object is private. `NewS3` panics, naming the line, for an option that cannot work; `Check` is the one call that finds a wrong credential, bucket or endpoint, and its error says which option to look at. The credentials are yours to give, as a function the disk calls for every request: `storage.StaticCredentials` for a key from your configuration, or a `storage.CredentialsFunc` of your own for temporary ones (an instance role, a web identity), which must cache them until shortly before they expire. The module does not read the environment or an instance role itself. `HTTPClient` takes anything with `Do(*http.Request)`, so the `httpclient` module's client, with its timeouts and retries, fits.

## Keys

**A key is the name of an object: `avatars/42.png`.** Every disk checks it the same way and refuses, with a 400 that names the rule, a key that is empty, over 1024 bytes, not UTF-8, with a control character or a backslash, that starts or ends with `/`, has `//`, or has a part that starts with a dot (so `..` and hidden files). A key is never changed to make it valid.

**Make the key yourself, from an id and an extension you chose, and never from the client's file name.** When you give no `ContentType`, an object is stored with the type of its key's extension, so a client who names the file `x.html` and has it served inline has put a page on your origin. A list of the extensions you accept is the check.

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

**Give the Input a `bites.BodyReader` and hand it to `Put`.** The body is not held in memory: `Put` reads it as it arrives and the disk writes it as it reads. The route's `MaxBody` ends a body that is too large with a 413 as it arrives, and the disk's `MaxSize` does the same, so bound the route and set `MaxSize` to what an object may be. Leave `PutOptions.Size` at 0 when the length is not known, or give the `Content-Length` when you have read it and want a body of another length refused (0 means unknown, not empty). Say the type you checked in `PutOptions.ContentType`; it is stored with the object and `storage.Serve` serves it, so a key without an extension (`avatars/7`) still serves as `image/png`. `CacheControl`, `Metadata` (lowercase keys, printable ASCII) and `IfNoneMatch` (create only: a taken key is `ErrExists`, a 409) are the other fields; a value a disk cannot keep is an error that names it.

```go
type UploadAvatar struct {
	ID string `path:"id"`
	Body bites.BodyReader
}

func (h *Handlers) UploadAvatar(ctx context.Context, in UploadAvatar) (bites.NoContent, error) {
	key := "avatars/" + in.ID + ".png"
	if _, err := h.files.Put(ctx, key, in.Body, storage.PutOptions{ContentType: "image/png", CacheControl: "private, max-age=3600"}); err != nil {
		return bites.NoContent{}, err // a 413 for too large, a 400 for a key, a 500 and a log line otherwise
	}
	return bites.NoContent{}, nil
}
```

```go
app.Require(bites.Allow(h.isThatUser)).Put("/users/{id}/avatar", h.UploadAvatar, bites.MaxBody(5<<20))
```

Nothing is visible under the key until the whole body has been stored: a connection that breaks half way leaves the old avatar, or none. A multipart form works the same way with `bites.Upload`, one `Put` for each `Part`.

**Check what the file is before it is stored, by its bytes.** The type the client sends is what an attacker types. With a multipart `Form`, give the file field a `validate:"accept=image/png image/jpeg"` rule and use `f.Ext()` for the extension of the key, which comes from the sniffed `f.ContentType` (a file that is not on the list never reaches your handler); with an `Upload`, `typ, whole, err := bites.SniffMediaType(part)` names the type from the first 512 bytes and returns a reader that yields the whole part, which you pass to `Put`. [Checking what a file is](./forms-and-uploads.md#checking-what-a-file-is) has the rules and the types.

**Return what `Put` returned.** The errors that mean the client's request was wrong are statuses (`ErrInvalidKey` 400, `ErrTooLarge` 413, `ErrConflict` 409), so `return ..., err` answers correctly; everything else is a 500 whose cause is in the log, with the operation, the key and, for S3, the store's own code.

## Serving a file

**Return `storage.Serve` from a handler.** It answers `Range`, `If-None-Match`, `If-Modified-Since` and `HEAD` itself, a 304 or a HEAD reads nothing from the store, and a viewer who closes the page stops the read. The route states who may read it: a `Policy` like any other route.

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

A key that holds nothing is a 404 with the message `no such file`, never the key.

## Letting the client talk to the store

**A temporary URL lets a browser download or upload without the bytes passing through your server.** Assert `storage.Presigner`, which S3, Local (with a Signer) and Memory implement.

```go
func (h *Handlers) AvatarLink(ctx context.Context, in GetAvatar) (Link, error) {
	p := h.files.(storage.Presigner)
	s, err := p.PresignGet(ctx, "avatars/"+in.ID+".png", storage.GetURL{Expires: time.Hour})
	return Link{URL: s.URL, Expires: s.Expires}, err
}
```

**A download URL** works until `Expires` (15 minutes when zero, never more than 7 days). With `Attachment` the browser saves the file under that name. **An upload URL** signs the exact size and the type of the key: the client must send the `Header` the answer carries, and a body of another length is refused by the store.

```go
s, err := p.PresignPut(ctx, "uploads/"+id+".pdf", storage.PutURL{Size: in.Body.Size, Expires: 10 * time.Minute})
// answer {url, method, headers} and the browser does: fetch(url, {method: "PUT", headers, body: file})
```

A URL is built with no call to the store, so it is also given for a key that holds nothing. Treat it as a secret until it expires.

### On the local disk

**Local has no address of its own, so a temporary URL is a [signed URL](./security.md#signed-links) of two routes you register.** Give `NewLocal` the `Signer` and where the routes live, and register them on a Router from `app.Require(bites.SignedURL(signer))` (the link is the credential):

```go
files, err := storage.NewLocal("var/uploads", storage.LocalOptions{Signer: signer, URL: "https://app.example.com/files"})

type GetFile struct {
	Key string `path:"key"` // {key...}
	Attachment string `query:"attachment"`
}

type PutFile struct {
	Key string `path:"key"`
	Size int64 `query:"size"` // signed with the URL
	Body  bites.BodyReader
}

signed := app.Require(bites.SignedURL(signer))

signed.Get("/files/{key...}", func(ctx context.Context, in GetFile) (bites.File, error) {
	f, err := storage.Serve(ctx, files, in.Key)
	f.Attachment = in.Attachment
	return f, err
})

signed.Put("/files/{key...}", func(ctx context.Context, in PutFile) (bites.NoContent, error) {
	_, err := files.Put(ctx, in.Key, in.Body, storage.PutOptions{Size: in.Size})
	return bites.NoContent{}, err
}, bites.MaxBody(100<<20))
```

The signature covers the path and the query, so another key or another size is a 403 and an expired link a 410; a body that is not the signed size is refused by `Put`. The code that makes the URLs is the same as for S3.

## Listing and removing

**`List` returns a page in the order of the keys, and `Next` is the `After` of the next page.** A prefix matches bytes, so `avatars/4` lists `avatars/42.png` and `avatars/4.png`; end it with `/` to mean a folder.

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

`Delete` of a key that holds nothing is not an error. `storage.Copy(ctx, store, from, to)` is one request on S3 and keeps the type, Cache-Control and metadata; on a disk that cannot copy itself it reads and writes. There is no `Move`: copy, then delete, and decide what a failure between them means.

## Testing

**Give the handlers `storage.NewMemory`.** It has the same keys, limits and errors, so a test that passes on it fails for the reasons a real disk would, and the `Presigner` it implements gives `memory:` URLs a test can read.

```go
func TestAvatarIsServed(t *testing.T) {
	files := storage.NewMemory(storage.MemoryOptions{})
	files.Put(ctx, "avatars/7.png", bytes.NewReader(png), storage.PutOptions{Size: int64(len(png)), ContentType: "image/png"})
	srv := bitetest.Start(t, newApp(files))
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/7/avatar"})
	// r.Status == 200
}
```

**A disk of your own is held to the same promises** by `storagetest.TestStore(t, newStore)`, one subtest for each. The S3 tests of the module need a store: set `BITES_S3_URL` to `http://access:secret@127.0.0.1:9000` (a MinIO) and they run; without it they are skipped, saying so.

## What is not here

**No public files, no sniffing by the module, no image variants and no resumable uploads.** A public asset is a [`Static`](./files.md) route; the module stores the type you state and never guesses one from the bytes; a variant is something you make and store under a key of its own; an upload that must resume is chunks you `Put` under keys of their own. [ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md) says why each is left out.
