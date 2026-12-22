# storage

**The package that keeps files behind one interface with three disks (a directory, an S3-compatible store, memory), keys that cannot leave the store, a size limit on by default, an answer for a handler that serves an object, and temporary URLs for download and direct upload.**

**Guide:** [Storing files](../guide/storage.md) · **Design:** [File storage](../design/storage.md)

`github.com/nevindra/bites/storage` is a package of the core module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so an application that does not import it does not link it. It imports the `bites` package and [`httpclient`](./httpclient.md), for the one interface `httpclient.Doer` that `S3Options.HTTPClient` is; the S3 disk signs its own requests. Its tests are run with `go test ./storage/...` from the root, and the S3 ones read `BITES_S3_URL` (`http://access:secret@host:port`) and are skipped, saying so, without it. The decision is [ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md).

```go
store := storage.NewLocal("var/uploads")
app.Manage(store) // Check: the directory exists and can be written; Close lets go of it

obj, err := store.PutFile(ctx, "avatars/42"+in.Form.Avatar.Ext(), in.Form.Avatar) // in.Form.Avatar is a bites.FormFile
obj, err = store.Put(ctx, "avatars/42.png", in.Body, storage.PutOptions{ContentType: "image/png"}) // in.Body is a bites.BodyReader
f, err := storage.Serve(ctx, store, "avatars/42.png")                   // return f from a handler
```

### `storage.Store`

```go
type Store interface {
	Put(ctx context.Context, key string, r io.Reader, o PutOptions) (Object, error)
	PutFile(ctx context.Context, key string, f bites.FormFile) (Object, error)
	Open(ctx context.Context, key string) (io.ReadSeekCloser, error)
	Stat(ctx context.Context, key string) (Object, error)
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, o ListOptions) (Page, error)
}
```

Where an application keeps files; the least a disk must do. Anything beyond it is an optional interface the application asserts (`Presigner`, `Copier`), never a method added to `Store`; `PutFile` is the one method added before the first release, since a form's file is stored by every application that takes one. Every disk implements it with the same promises, held by `storagetest.TestStore` and, for `PutFile`, `storagetest.TestPutFile`. A key that breaks the rules is `ErrInvalidKey` before the disk is touched; a call stops when its context is done; a Store is safe for concurrent use.

### `storage.Store.Put`

`Put(ctx, key, r, o)` writes the bytes of `r` under `key` with the type and headers `o` says, replacing what the key held (the bytes and everything stored with them), and returns the Object as stored. Nothing is visible under the key until the whole body has been written: a failed Put leaves the old object, or none. See `PutOptions` for each field; the zero `PutOptions` is a body of unknown size with the type of the key's extension. A field a disk cannot keep is an error that names it. The body is streamed: Local, and S3 with a known `Size`, hold a buffer of 32 KiB, S3 with an unknown `Size` 8 MiB, Memory the object.

Do not use `r` again until `Put` has returned nil: on S3 with a known `Size`, a store that answers before it has read the body (a 403) ends `Put` while the HTTP client may still be inside one `Read` of `r`, as with `http.Request.Body`. A `BodyReader` and an opened `FormFile` are safe.

With `IfNoneMatch` on S3, a request whose answer was lost is an `*Error` with `Sent` true and is never retried: the object may be stored, and a retry would report `ErrExists` for the caller's own. `Stat` says which.

### `storage.Store.PutFile`

`PutFile(ctx, key, f)` stores the file a form uploaded under `key`: it opens `f`, writes its bytes with `Put`, closes it, and stores the size the framework received (`FormFile.Size`) and the type it sniffed from the bytes (`FormFile.ContentType`, never the client's `DeclaredType`), and returns the Object as stored, so a handler is one line and the object is served as what it is. Everything `Put` promises holds: the key rules are checked first, `MaxSize` and the size are `Put`'s, nothing is visible until the whole file is written, and the reader is closed whatever the outcome. It takes no `PutOptions`: `CacheControl`, `Metadata` and `IfNoneMatch` are `Put`'s, given by opening the file with `FormFile.Open` and calling `Put`. A zero `FormFile` (an `Opt[FormFile]` that was not sent) is an error, `the file cannot be read: bites: FormFile.Open on a FormFile that holds no file`, and nothing is stored. A disk of an application's own writes it in four lines: check the key, `f.Open()`, `defer r.Close()`, `Put(ctx, key, r, PutOptions{Size: f.Size, ContentType: f.ContentType})`.

### `storage.Store.Open`

`Open(ctx, key)` returns the object's bytes as a reader that seeks (a ranged request seeks) and must be closed. A key that holds no object is `ErrNotFound` at `Open`, not at the first `Read`. The reader reads the object as `Open` found it: an object replaced while it is read fails the read with `ErrChanged`, and the bytes are never a mix of two.

### `storage.Store.Stat`

`Stat(ctx, key)` returns the object's size, modification time, ETag, content type, Cache-Control and metadata without reading its bytes, or `ErrNotFound`.

### `storage.Store.Delete`

`Delete(ctx, key)` removes the object. A key that holds none is not an error: it says "make it not exist", and it does not.

### `storage.Copy`

```go
func Copy(ctx context.Context, s Store, from, to string) error
```

Writes the object at `from` under `to` with its bytes, content type, Cache-Control and metadata, replacing what `to` held; `from` must exist (`ErrNotFound` otherwise). It uses the disk's `Copier` when it has one (S3 copies inside the store without moving the bytes, up to 5 GiB; Memory copies under its lock) and otherwise reads with `Open` and writes with `Put`, so the application pays the transfer. Both keys are checked before the disk is touched. An object with a `ContentEncoding` is copied only by a `Copier`: `Put` has no field to store the encoding with, so any other disk is refused with an error and nothing is written.

### `storage.Copier`

```go
type Copier interface {
	Copy(ctx context.Context, from, to string) error
}
```

Implemented by a disk that copies an object itself (S3 and Memory). Call the function `storage.Copy`, which uses it, and do not assert it. `Copy` keeps the bytes, content type, Cache-Control and metadata.

### `storage.PutOptions`

```go
type PutOptions struct {
	Size         int64
	ContentType  string
	CacheControl string
	Metadata     map[string]string
	IfNoneMatch  bool
}
```

What `Put` stores with the bytes; the zero value is a body of unknown size, stored with the type of the key's extension and no other header. `Size` is the exact number of bytes the reader holds, or 0 when that is not known: 0 means unknown and not empty (an empty body is stored the same with either; only the check that the reader really was empty is lost). A size over `MaxSize` is `ErrTooLarge` before a byte is read; a reader with more or fewer bytes than a `Size` above 0 is `ErrSizeMismatch` and nothing is stored; with 0 the disk reads up to `MaxSize`; a negative `Size` is refused. `ContentType` is the media type served with the object and must parse as one; empty stores the type of the key's extension, or `application/octet-stream`, so an object has a type after every `Put`. `CacheControl` is stored and sent by `File`, at most 1024 bytes with no control character. `Metadata` keys are 1 to 64 bytes of lowercase letters, digits and `-` (an uppercase key is refused, not changed) and values printable ASCII, 2048 bytes together. `IfNoneMatch` makes the `Put` create-only: a key that holds an object is `ErrExists` and nothing is written. Every refusal names the field (`PutOptions.Metadata key "Upper" is not allowed: ...`) and happens before the body is read. A `Put` over a key replaces the type, Cache-Control and metadata along with the bytes.

### `storage.Store.List`

`List(ctx, ListOptions)` returns one page of the objects whose key starts with the prefix, in the order of their keys as bytes. See `ListOptions` and `Page`. It refuses a `Limit` outside 0 to 1000 and a prefix or `After` that is not a key. On Local each page reads and sorts the whole of every folder it looks into, so listing one folder page by page costs the square of the files in it, and a `Limit` of 1 costs as much as one of 1000. Keep a folder small by putting the first characters of an id in a part of the key (`avatars/ab/abc123.png`).

### `storage.Presigner`

```go
type Presigner interface {
	PresignGet(ctx context.Context, key string, o GetURL) (Signed, error)
	PresignPut(ctx context.Context, key string, o PutURL) (Signed, error)
}
```

Implemented by S3, Memory and Local (Local only when `LocalOptions` gives it `GetLink` and `PutLink`). Assert it where it is needed: `p, ok := store.(storage.Presigner)`. A URL is built from the key and a signature with no call to the store, so it is also given for a key that holds no object, and the client that uses it learns that from the store. `PresignGet` returns a URL that reads the object until `Expires`; `PresignPut` returns a URL that writes exactly `Size` bytes under the key, replacing what it held.

### `storage.GetURL`

```go
type GetURL struct {
	Expires    time.Duration
	Attachment string
}
```

`Expires` is how long the URL works, from now: zero is `DefaultExpires` (15 minutes), and a value below 1 second (including negative) or over `MaxExpires` (7 days) is refused. `Attachment`, when not empty, makes the browser save the file under that name (only the part after the last `/` or `\` is used); empty sends no `Content-Disposition` and the browser shows the file when it can.

### `storage.PutURL`

```go
type PutURL struct {
	Expires time.Duration
	Size    int64
}
```

`Expires` is as for `GetURL` (zero for `DefaultExpires`, otherwise 1 second to `MaxExpires`). `Size` is the exact number of bytes the client will send, from 1 to the disk's `MaxSize`: a `Size` of 0 or less is refused across Local, Memory and S3, and one over `MaxSize` is `ErrTooLarge`. `Size` is part of the signature, so a client that sends another length is refused by the store. There is no "unknown": an upload whose size the application cannot state goes through a `Put` in a handler.

### `storage.Signed`

```go
type Signed struct {
	Method  string
	URL     string
	Header  map[string]string
	Expires time.Time
}
```

A request the client makes against the store itself. `Method` is `GET` or `PUT`. `URL` is the whole address with its query string and works only with `Method` and `Header`; treat it as a secret until `Expires`. `Header` holds the headers the client must send exactly as given (an upload's `Content-Type` and `Content-Length`), and is empty for a download. S3's `PUT` URL signs both headers; Local and Memory return the same `Content-Type` and `Content-Length` in `Header`. Local signs nothing itself: its `PutLink` is given the size and signs it into the URL.

### `storage.Object`

```go
type Object struct {
	Key             string
	Size            int64
	ModTime         time.Time
	ETag            string
	ContentType     string
	CacheControl    string
	ContentEncoding string
	Metadata        map[string]string
}
```

What a disk knows of a stored object. `Put` and `Stat` fill every field; `List` fills `Key`, `Size`, `ModTime` and `ETag` only. `ContentType` is the media type stored with the object, empty only for an object written by something that stored none (a file put in a Local directory by hand), for which `File` sends the type of the key's extension. `ContentEncoding` is the `Content-Encoding` stored with the object, `gzip` for one another tool compressed before it uploaded it to S3 (`aws s3 cp --content-encoding gzip`), and empty when none: `Size`, `ETag` and the bytes of `Open` are then the compressed object's, and `Serve` sends the encoding so the browser unpacks it. `Put` stores none, so it is always empty on Local and Memory. `Metadata` is a copy: changing it changes nothing. `ETag` identifies this content of the key: it changes when the object is replaced and is the same on every read of it. It is opaque and has no quotes; its form depends on the disk, so compare two ETags of one disk and do not read one. On S3 the `ModTime` of the Object that `Put` returns is the time of the store's answer; `Stat` has the store's own.

### `storage.ListOptions`

```go
type ListOptions struct {
	Prefix string
	After  string
	Limit  int
}
```

`Prefix` limits the listing to the keys that start with it, as bytes and not as folders: `a/b` lists `a/b` and `a/bc`. It follows the key rules except that it may be empty, may end in `/` and may end in a part of a segment. `After` starts the listing after that key: the `Next` of the previous page, empty for the first. `Limit` is the most objects returned: zero is 1000, a negative value or one over it is refused.

### `storage.Page`

```go
type Page struct {
	Objects []Object
	Next    string
}
```

One page of a listing, in the order of the keys as bytes. Every key in `Objects` is one that `Open` accepts: an entry a disk holds under a name the key rules refuse (a `folder/` marker another tool made on S3, a dotfile on Local) is not listed. `Next` is the `After` of the next page and is empty when this is the last.

### `storage.Serve`

```go
func Serve(ctx context.Context, s Store, key string) (bites.File, error)
```

The answer of a handler that serves the object at `key`: a `bites.File` with its size, modification time and ETag, so ranges, `If-None-Match`, `If-Modified-Since` and `HEAD` are answered by the core and a 304 or a HEAD reads nothing from the store. The body is opened only when one is sent, with the request's context. The content type and Cache-Control are the ones stored with the object; an object with no stored type (one put in a Local directory by hand) gets the type of the key's extension, or `application/octet-stream`. Set `ContentType` on the result to say another. An object stored compressed is sent as it is stored, with its `Content-Encoding`, whatever the request's `Accept-Encoding` says. Only an explicit raster image allowlist (`image/png`, `image/jpeg`, `image/gif`, `image/webp`, `image/avif`, `image/bmp`, `image/x-icon`), `application/pdf`, `video/*` or `audio/*` is shown inline; anything else (including SVG and other `image/*` types) is a download, so the result has `Attachment` set to the last element of the key and `Content-Security-Policy: sandbox`, preventing an uploaded HTML or SVG file from running a script on the application's origin, and every result has `X-Content-Type-Options: nosniff`. Set `Attachment` to another name to save under it, or to `""` to show the object (it stays sandboxed); delete `Content-Security-Policy` from `Header` only for objects that people you trust put. A key that holds no object is `ErrNotFound` (404) and a key that breaks the rules is `ErrInvalidKey` (400). The store is asked twice, by `Stat` now and by `Open` when the body is sent (on S3 one `HEAD` and one `GET`, for the range asked for alone when there is one), and `Serve` checks ETag consistency between the two (via `If-Match` on S3, or comparing the opened reader's ETag on Local and Memory): an object replaced between them, even with an overwrite of the same size, fails that one answer with `ErrChanged`.

### `storage.MaxMetadataSize`

`const MaxMetadataSize = 2048`: the most bytes the keys and values of `PutOptions.Metadata` hold together, the limit of S3.

### `storage.MaxCacheControlLength`

`const MaxCacheControlLength = 1024`: the most bytes `PutOptions.CacheControl` has.

### `storage.MaxKeyLength`

`const MaxKeyLength = 1024`: the most bytes a key has, the limit of S3.

### `storage.DefaultMaxSize`

`const DefaultMaxSize int64 = 1 << 30`: the largest object a Local or S3 disk accepts when its options give no `MaxSize`, 1 GiB.

### `storage.DefaultMemoryMaxSize`

`const DefaultMemoryMaxSize int64 = 64 << 20`: the largest object a Memory disk accepts when its options give no `MaxSize`, 64 MiB, since it holds the object.

### `storage.MaxListLimit`

`const MaxListLimit = 1000`: the most objects a page of `List` holds, and what `Limit` 0 asks for.

### `storage.DefaultExpires`

`const DefaultExpires = 15 * time.Minute`: how long a temporary URL lasts when its options give no `Expires`.

### `storage.MaxExpires`

`const MaxExpires = 7 * 24 * time.Hour`: the longest a temporary URL may last, the limit of S3.

### `storage.ErrNotFound`

The key holds no object. It is a 404 whose message is `no such file` (never the key), and it is `fs.ErrNotExist`, so a `bites.File` whose `Open` returns it is a 404 too. Found with `errors.Is`; every disk's error wraps it in an `*Error`.

### `storage.ErrInvalidKey`

A key the rules refuse, a 400 whose message is `invalid file name: ` and the rule that failed, with no part of the key. A key is valid when it is 1 to 1024 bytes of UTF-8 with no control character and no backslash, and none of its `/`-separated segments is empty or starts with a dot: so no leading, trailing or doubled `/`, no `.` or `..` and no hidden file. Local also refuses a `Put` whose last part is over 249 bytes or whose other parts are over 255, since a file system holds a name of 255 bytes and the file kept beside the object adds 6; reading such a key is `ErrNotFound`. S3 takes such a key; a compatible store that keeps objects as files may not, and its `KeyTooLongError` is the same `ErrInvalidKey` on a `Put` or a `Copy` and `ErrNotFound` on a read. The text of the error names the rule that failed. A key is never changed to make it valid. Build a key from an id and an extension you chose, not from a client's file name.

### `storage.ErrTooLarge`

An object over the disk's `MaxSize`, a 413 whose message is `file too large`. It is also what a direct upload's `Size` over `MaxSize` is refused with.

### `storage.ErrConflict`

A key on Local or Memory that is also the folder of another (`a` and `a/b`), which a file system cannot hold and S3 can: a 409. Keep keys portable by never using one as the folder of another.

### `storage.ErrExists`

A `Put` with `IfNoneMatch` found an object under the key: a 409 whose message is `the file already exists`. Nothing was written.

### `storage.ErrSizeMismatch`

The reader of a `Put` held another number of bytes than `PutOptions.Size`. It carries no status: the size came from the application, so it is a 500 and a log line.

### `storage.ErrChanged`

The object was replaced between `Stat` or `Open` and a later read of it. It carries no status: the answer being sent cannot be finished, and the next one is right.

### `storage.Error`

```go
type Error struct {
	Op     string
	Key    string
	Status int
	Code   string
	Sent   bool
	Err    error
}
```

The error of a call to a disk. `Op` is `put`, `open`, `stat`, `delete`, `copy`, `list`, `presign` or `check`; `Key` the key (empty for a list); `Status` and `Code` the store's HTTP status and its name for the failure (`AccessDenied`, `NoSuchBucket`), zero and empty when there was none. `Sent` is whether the request may have reached the store: false means nothing was written, true includes "do not know" ([ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md) reads it the same way). `Err` is the cause: a sentinel above, the context's error, or the store's message with the option to check. The text of a call that passed its checks and was not sent ends in `(not sent: nothing was written, repeating it is safe)`; a call refused by a check (a key, a size, an option) does not say it, since it fails the same way each time. Find it with `errors.As`.

### `storage.Error.Error`

The text names the operation, the key, the status and code, the cause, and, for a request that was not sent, that repeating it is safe: `storage: put "a b": 403 AccessDenied: Access Denied (request id ...): check that the credentials may do this on the bucket`.

### `storage.Error.Unwrap`

Returns `Err`, so `errors.Is(err, storage.ErrNotFound)` and `errors.Is(err, context.Canceled)` work.

### `storage.NewLocal`

```go
func NewLocal(dir string) *Local
```

Returns the disk that keeps its objects in `dir`, a directory that exists. It touches nothing on disk: the directory is opened by the first call or by `Check`, so a Local that was never given to `App.Manage` (a test) works. Give it to `app.Manage`: it is a Component (a `Checker` and an `io.Closer`) whose `Check` fails the start, `storage: the directory "var/uploads" does not exist: create it (mkdir -p var/uploads), or give NewLocal the directory that holds the files` or `storage: the directory "..." cannot be written: ...`, so a mistyped path is a refused start and never a new empty disk; `Check` creates a file in the directory and removes it. A call before the directory exists is an `*Error` with `Sent` false that says the same. `Close` lets go of the directory; calls after it fail. It panics, `storage.NewLocal: dir is empty: give the directory that holds the files, for example var/uploads` and `registered at dir/file.go:N` on the next line, when `dir` is empty.

### `storage.NewLocalWith`

```go
func NewLocalWith(dir string, o LocalOptions) *Local
```

`NewLocal` with the options of `LocalOptions`. It panics, `storage.NewLocalWith: <reason>` and `registered at dir/file.go:N` on the next line, when `dir` is empty (`dir is empty: ...`), `MaxSize` is negative (`MaxSize -1 is negative: give a number of bytes, or 0 for 1073741824`), or only one of `GetLink` and `PutLink` is given (`GetLink and PutLink go together: give both to make temporary URLs, or neither`).

### `storage.LocalOptions`

```go
type LocalOptions struct {
	MaxSize int64
	GetLink func(key, attachment string, expires time.Time) (string, error)
	PutLink func(key string, size int64, expires time.Time) (string, error)
	Clock   bites.Clock
}
```

`MaxSize` is the largest object `Put` accepts: zero is `DefaultMaxSize`. `GetLink` and `PutLink` make Local a Presigner. A temporary URL of Local is a bites signed URL of a route the application registers, and `Signer.SignURL(route, in, expires)` signs the URL of a typed `Route`, which only the application holds, so the application gives Local the two lines that call it: `GetLink` for a download (with the `Attachment` name of `GetURL`, empty for none) and `PutLink` for an upload (with the exact `Size`). Each is called with the key (already checked) and the moment the link stops working (the clock's now plus the expiry asked for) and returns the URL the client uses, which `Signed.URL` carries as it is; a failure is an `*Error` that says `GetLink failed` or `PutLink failed` and wraps the cause. The routes are the application's: `GET /files/{key...}` on a Router from `app.Require(seal.SignedURL(signer))` that returns `storage.Serve` (and reads `attachment` from the query for `File.Attachment`), and `PUT /files/{key...}` with a `bites.BodyReader` and a `MaxBody` that calls `Put` with the signed `size`. Give both or neither; Local with neither answers `PresignGet` and `PresignPut` with an error that says what to give. `Clock` gives the expiry its starting point: nil is the system clock.

### `storage.Local`

A disk that keeps objects as files in one directory: the key `a/b.png` is the file `b.png` in the folder `a`. It opens the directory as an `os.Root`, so a name that leaves it, a symbolic link that points out included, is refused by the operating system. `Put` writes a temporary file in the target's folder (named `.put-...`), writes it to disk and renames it over the key; a crash leaves a `.put-` file that no listing shows. Files are created `0640`, folders `0750`. A key that is also a folder is `ErrConflict`. On Unix, the ETag includes the file's inode alongside its modification time and size, so a same-size overwrite within one timestamp tick still changes the ETag. `Delete` removes both the object and its sidecar and prunes empty parent folders up to the root and `.meta`. `List` is in the order of the keys as bytes whatever the file system's order is, and holds one folder's listing for each level of depth. It implements `Store`, `Presigner` (with `GetLink` and `PutLink`), `bites.Checker` and `io.Closer`. The content type, Cache-Control and metadata of an object are kept in a JSON sidecar at `.meta/<dir>/.<name>.json` (no key can name it), which records the ETag of the object it describes: `Stat` ignores a sidecar that does not match (a crash between two renames, a file replaced by hand), and the object then has no stored type and `File` sends the extension's. `IfNoneMatch` hard-links the new file to the key, so it needs a file system with hard links.

### `storage.Local.ComponentName`

```go
func (l *Local) ComponentName() string
```

ComponentName is `"storage"`, what the log and the errors of the app call it by; it makes the value a [`Component`](./app.md#component).

### `storage.Local.Check`

`Check(ctx)` is the start-up check `App.Manage` runs: it opens the directory and creates a file in it, which it removes, and returns an error that names the directory and says why when it does not exist (`mkdir -p` it) or cannot be written. It creates no directory.

### `storage.Local.Close`

`Close()` lets go of the directory; calls after it fail with `the disk is closed`. `App.Manage` calls it at shutdown, after the drain.

### `storage.Local.PutFile`, `storage.Memory.PutFile`, `storage.S3.PutFile`

`PutFile(ctx, key, f)` of each disk is [`Store.PutFile`](#storagestoreputfile): the size and the sniffed type of the form's file, stored with `Put`.

### `storage.NewMemory`

```go
func NewMemory(o MemoryOptions) *Memory
```

Returns an empty Memory disk. It panics, `storage.NewMemory: <reason>`, when `MaxSize` is negative.

### `storage.MemoryOptions`

```go
type MemoryOptions struct {
	MaxSize int64
	Clock   bites.Clock
}
```

`MaxSize` is the largest object `Put` accepts: zero is `DefaultMemoryMaxSize` (64 MiB). `Clock` gives an object's `ModTime` and a temporary URL's expiry: nil is the system clock, and a test gives the `bitetest.Clock` it moves.

### `storage.Memory`

The disk of a test: the one an application's tests give in place of Local or S3. It keeps the promises of `Store`, the key rules and the limits of the real disks, and it is as strict as the strictest of them: a key that is also the folder of another is `ErrConflict`. It is a Presigner whose URLs have the scheme `memory:` and name the key, the method, the expiry and the size (`memory://a/b.png?expires=...&method=GET`), so a test reads what a handler gave out; nothing serves them. It holds every object whole in memory: use it for tests, not for data.

### `storage.NewS3`

```go
func NewS3(o S3Options) *S3
```

Returns the S3 disk. It panics, `storage.NewS3: <reason>` and `registered at dir/file.go:N` on the next line, when `Region` or `Bucket` is empty, `Credentials` is nil, `Endpoint` is not an `http` or `https` address without a path, `Bucket` has a character a path-style address cannot carry, or `MaxSize` is negative or over 5 GiB. It calls nothing: call `Check` at start to learn that the credentials and the bucket work.

### `storage.Credentials`

```go
type Credentials struct {
	AccessKey, SecretKey string
	SessionToken         string
}
```

The keys a request to the store is signed with. `AccessKey` and `SecretKey` are the pair and both are required; `SessionToken` is the third part of temporary credentials and is empty for a long-lived key.

### `storage.CredentialsFunc`

```go
type CredentialsFunc func(ctx context.Context) (Credentials, error)
```

Returns the credentials to sign one request with. `S3` calls it for every request and every temporary URL and never holds the result, so a function that fetches rotating credentials caches them itself until shortly before they expire. It must be safe for concurrent use and return quickly: it runs on the request's path, with the request's context. An error, or an empty `AccessKey` or `SecretKey`, fails the call before anything is sent, with `Error.Sent` false and a message naming the credentials function. This is the door for an instance role, IRSA or a web identity; the module does not fetch those itself ([ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md)).

### `storage.StaticCredentials`

```go
func StaticCredentials(accessKey, secretKey, sessionToken string) CredentialsFunc
```

Returns a `CredentialsFunc` that always answers with these keys, read by the application from its configuration. It panics, `storage.StaticCredentials: <reason>` and `registered at dir/file.go:N` on the next line, when the access key or the secret key is empty.

### `storage.S3Options`

```go
type S3Options struct {
	Endpoint     string
	Region       string
	Bucket       string
	Credentials  CredentialsFunc
	MaxSize      int64
	HTTPClient   httpclient.Doer
	Clock        bites.Clock
}
```

`Endpoint` is the address of the store with a scheme and a host and no path; empty is AWS in `Region` (`https://s3.<Region>.amazonaws.com`). Cloudflare R2 is `https://<account>.r2.cloudflarestorage.com` with `Region` `auto`; MinIO is its address with any region (`us-east-1`). `Region` is the region the requests are signed for, `Bucket` the bucket, addressed in the path (`<endpoint>/<bucket>/<key>`). `Credentials` gives the keys every request is signed with: `StaticCredentials` for a key read from the application's configuration, or a `CredentialsFunc` of the application's own for temporary ones. Nothing is looked up in the environment or from an instance role by the module. `MaxSize` is zero for `DefaultMaxSize`, at most 5 GiB. `HTTPClient` is an [`httpclient.Doer`](./httpclient.md#httpclientdoer), the one method `Do(*http.Request) (*http.Response, error)` that an `*http.Client` and the `httpclient` module's `*Client` (timeouts, retries of what is safe, a trace) both have, and which this module and `jwt` take from that module instead of each naming its own; it must not follow redirects, which would send the signature somewhere the store did not name. `NewS3` refuses an `*httpclient.Client` whose `Timeout` is zero while `MaxSize` is over 30 MiB and one whose `MaxResponseBody` is under `MaxSize` (10 MiB when zero), which would stop a large object: give S3 a client of its own. Every call is declared idempotent with `httpclient.Idempotent` but the two that begin and end a multipart upload and a `Put` with `IfNoneMatch`, and a part held in memory has `GetBody`, so a client with `Retry` repeats them; a body streamed from the caller is sent once. Nil is a client that keeps up to 32 idle connections to the store, waits 60 seconds for its answer and has no timeout of its own, since an object is streamed and the context is the bound; a client given has the same responsibility. `Clock` nil is the system clock.

### `storage.S3`

A disk that keeps objects in a bucket of an S3-compatible store (AWS S3, Cloudflare R2, MinIO), speaking the S3 REST API with its own request signer. A body of known size is one request and is streamed; a body of unknown size is a multipart upload in parts of 8 MiB that is aborted when it fails. The payload is sent as `UNSIGNED-PAYLOAD`: use `https` to a store you do not own. Objects are read as they are stored: the disk asks for no compression, so an object stored with `Content-Encoding: gzip` is not unpacked. It does not retry: an `*Error` says whether the request was sent. It implements `Store` and `Presigner`.

### `storage.S3.ComponentName`

```go
func (s *S3) ComponentName() string
```

ComponentName is `"s3storage"`, what the log and the errors of the app call it by; it makes the value a [`Component`](./app.md#component).

### `storage.S3.Check`

`Check(ctx)` makes one request that lists nothing, and returns the error that says why the credentials, the bucket or the endpoint do not work (`check Credentials and Region of S3Options`, `the bucket does not exist at this Endpoint and Region`). Call it when the application starts.

### `storagetest.TestStore`

```go
func TestStore(t *testing.T, newStore func(t *testing.T) storage.Store, opts ...Options)
```

Runs one subtest for each promise of `storage.Store`, named as a sentence about behaviour, from the package `bites/storage/storagetest`. `newStore` is called once for each subtest and must return a disk with no object in it (a new directory, a new bucket), built with the `MaxSize` given in `Options`. Give at most one `Options`; a nil factory fails the test with what to give.

### `storagetest.TestPutFile`

```go
func TestPutFile(t *testing.T, newStore func(t *testing.T) storage.Store)
```

Holds a disk's `PutFile` to its promise: a file is stored whole with the size received and the type sniffed from its bytes (a PNG that the client called `text/plain` is `image/png`), an empty file is an empty object, a key the rules refuse is a 400 that stores nothing, a second file under one key replaces the first, and the zero `FormFile` is an error that says so and stores nothing. It serves a route of its own through `bitetest`, since a `FormFile` exists only inside a request, so it needs only the disk. `newStore` is called once for each subtest, as for `TestStore`.

### `storagetest.Options`

```go
type Options struct {
	MaxSize int64
}
```

`MaxSize` is the disk's `MaxSize` when the factory set a small one, so the suite can test the limit without writing a gigabyte. Zero skips the subtests about the limit, saying so; and a body of two parts of a multipart upload is tested only when the `MaxSize` is zero or at least 20 MiB.

### `storagetest.TestPresigner`

```go
func TestPresigner(t *testing.T, newStore func(t *testing.T) storage.Store)
```

Runs the promises of a `storage.Presigner` that do not depend on the disk: the method and expiry of each URL, the default and the bounds of `Expires`, the size of an upload, a key the rules refuse. The store `newStore` returns must implement `storage.Presigner`.

### `storage.Local.Put`, `storage.Local.Open`, `storage.Local.Stat`, `storage.Local.Delete`, `storage.Local.List`

The methods of [`storage.Store`](#storagestore) on a folder of the file system, with the behaviour the Store documents: `Put`, `Open`, `Stat`, `Delete` and `List`, each on a key that is a path inside the folder and nothing outside it.

### `storage.Local.PresignGet`, `storage.Local.PresignPut`

The methods of [`storage.Presigner`](#storagepresigner) on a folder. `PresignGet` signs the URL, and `Attachment`, when given, is the name it is asked to carry, for the application's route to set `File.Attachment` from. `PresignPut` signs the URL with the size, which the application's route passes to `Put`, so a body of another length is `ErrSizeMismatch`; it includes `Content-Type` (the type of the key's extension) and `Content-Length` in `Signed.Header`, matching S3 and Memory.

### `storage.Memory.Put`, `storage.Memory.Open`, `storage.Memory.Stat`, `storage.Memory.Delete`, `storage.Memory.List`, `storage.Memory.Copy`

The methods of [`storage.Store`](#storagestore) and [`storage.Copy`](#storagecopy) on the memory disk, with the behaviour the Store documents.

### `storage.Memory.PresignGet`, `storage.Memory.PresignPut`

The methods of [`storage.Presigner`](#storagepresigner) on the memory disk. The URL is `memory://` and the key, with the query `method=GET` and `expires` (Unix seconds), and for a put `method=PUT`, `expires` and `size`; the headers say the type and length to send.

### `storage.S3.Put`, `storage.S3.Open`, `storage.S3.Stat`, `storage.S3.Delete`, `storage.S3.List`, `storage.S3.Copy`

The methods of [`storage.Store`](#storagestore) and [`storage.Copy`](#storagecopy) on an S3 bucket, with the behaviour the Store documents.

### `storage.S3.PresignGet`, `storage.S3.PresignPut`

The methods of [`storage.Presigner`](#storagepresigner) on an S3 bucket. `PresignGet` answers with the content type stored with the object, and with `Content-Disposition` when `Attachment` is given. `PresignPut` signs `Content-Type` (the type of the key's extension) and `Content-Length`, so the client must send both as `Signed.Header` says.
