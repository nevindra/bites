// Package storage keeps files behind one interface, Store, with three disks: Local (a directory),
// S3 (AWS S3, Cloudflare R2, MinIO, anything that speaks the S3 API) and Memory (for tests) (ADR 0106).
//
// A key names an object: "avatars/42.png". Every disk checks it the same way, and a key the rules
// refuse is an error before any disk is touched (see ErrInvalidKey). Every object is private:
// nothing here makes one public. A file leaves the application in one of two ways: through a handler
// that returns File (the route's Policy decides who reads it), or through a temporary URL from a
// Presigner, which the client uses against the store directly.
//
//	store, err := storage.NewLocal("var/uploads", storage.LocalOptions{})
//
//	// in a handler whose Input has Body bites.BodyReader, with MaxBody on the route:
//	obj, err := store.Put(ctx, "avatars/"+id+".png", in.Body, storage.Unknown)
//
//	// in a handler that serves it, with ranges and conditional requests answered:
//	f, err := storage.File(ctx, store, "avatars/"+id+".png")
//
// An error that means the client's request was wrong carries its status (ErrNotFound is a 404,
// ErrInvalidKey a 400, ErrTooLarge a 413), so a handler returns it as it is. Every other error is a
// 500 whose cause is in the log.
//
// A test uses NewMemory in place of a disk, and a disk of an application's own is held to the same
// promises by storagetest.TestStore. The only dependency is the core of bites.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"time"
	"unicode/utf8"

	"github.com/nevindra/bites"
)

const (
	// Unknown is the size to give Put when the reader's length is not known (a chunked upload).
	// The disk then reads up to its MaxSize and fails with ErrTooLarge past it.
	Unknown int64 = -1

	// MaxKeyLength is the most bytes a key has, the limit of S3.
	MaxKeyLength = 1024

	// DefaultMaxSize is the largest object a disk accepts when its options give no MaxSize: 1 GiB.
	DefaultMaxSize int64 = 1 << 30

	// MaxListLimit is the most objects a page of List holds, and what Limit 0 asks for.
	MaxListLimit = 1000

	// DefaultExpires is how long a temporary URL lasts when its options give no Expires.
	DefaultExpires = 15 * time.Minute

	// MaxExpires is the longest a temporary URL may last, the limit of S3 (seven days).
	MaxExpires = 7 * 24 * time.Hour
)

// Store is where an application keeps files. Every disk of this package implements it with the
// same promises, held by storagetest.TestStore: an application written against Store runs on Local
// in development, on Memory in tests and on S3 in production.
//
// Every method takes the key as the application wrote it; no disk changes a key, and a key that
// breaks the rules (see ErrInvalidKey) is refused before the disk is touched. A call stops when its
// context is done. A Store is safe for concurrent use.
type Store interface {
	// Put writes the bytes of r under key, replacing what the key held, and returns the object as
	// stored. Nothing is visible under the key until the whole body has been written: a failed Put
	// leaves the old object, or none, and a reader that was reading the old one is not changed.
	//
	// size is the exact number of bytes r holds, or Unknown. A known size over the disk's MaxSize
	// is ErrTooLarge before a byte is read. A reader that holds more or fewer bytes than size is
	// ErrSizeMismatch and nothing is stored. With Unknown the disk reads up to MaxSize, and a longer
	// body is ErrTooLarge. Any other negative size is an error that says to give the byte count.
	//
	// The body is streamed. Local, and S3 with a known size, hold a buffer of 32 KiB; S3 with
	// Unknown holds 8 MiB; Memory holds the object, being the disk of tests. A content type is not
	// stored: it is the type of the key's extension (see File).
	Put(ctx context.Context, key string, r io.Reader, size int64) (Object, error)

	// Open returns the object's bytes. The reader is at the start, seeks (a ranged request seeks)
	// and must be closed. A key that holds no object is ErrNotFound at Open, not at the first Read.
	// The reader reads the object as Open found it: an object replaced while it is read fails the
	// read with ErrChanged, and the bytes are never a mix of two objects.
	Open(ctx context.Context, key string) (io.ReadSeekCloser, error)

	// Stat returns the object's size, modification time and ETag without reading its bytes, or
	// ErrNotFound.
	Stat(ctx context.Context, key string) (Object, error)

	// Delete removes the object. A key that holds none is not an error: Delete says "make it not
	// exist", and it does not.
	Delete(ctx context.Context, key string) error

	// Copy writes the object at from under to, replacing what to held. from must exist
	// (ErrNotFound otherwise). S3 copies inside the store without moving the bytes, up to 5 GiB.
	Copy(ctx context.Context, from, to string) error

	// List returns one page of the objects whose key starts with ListOptions.Prefix, in the order
	// of their keys as bytes. See ListOptions and Page.
	List(ctx context.Context, o ListOptions) (Page, error)
}

// Presigner is implemented by a disk whose objects a client can reach itself with a temporary URL
// (S3 and Memory; Local has no address to give). Assert it where it is needed:
//
//	p, ok := store.(storage.Presigner)
//
// A URL is built from the key and a signature with no call to the store, so it is also given for a
// key that holds no object, and the client that uses it learns that from the store.
type Presigner interface {
	// PresignGet returns a URL that reads the object until GetURL.Expires.
	PresignGet(ctx context.Context, key string, o GetURL) (Signed, error)
	// PresignPut returns a URL that writes exactly PutURL.Size bytes under key, replacing what it held.
	PresignPut(ctx context.Context, key string, o PutURL) (Signed, error)
}

// GetURL says how long a temporary download URL lasts and what the browser does with the file.
type GetURL struct {
	// Expires is how long the URL works, from now. Zero is DefaultExpires (15 minutes); a negative
	// value or one over MaxExpires (7 days) is refused.
	Expires time.Duration
	// Attachment, when not empty, makes the browser save the file under this name (the store
	// answers with Content-Disposition: attachment); only the part after the last "/" or "\" is
	// used. Empty sends no Content-Disposition and the browser shows the file when it can.
	Attachment string
}

// PutURL says how long a temporary upload URL lasts and what it accepts.
type PutURL struct {
	// Expires is how long the URL works, from now. Zero is DefaultExpires (15 minutes); a negative
	// value or one over MaxExpires (7 days) is refused.
	Expires time.Duration
	// Size is the exact number of bytes the client will send, from 0 to the disk's MaxSize. It is
	// part of the signature: a client that sends another length is refused by the store. There is
	// no "unknown": an upload whose size the application cannot state goes through a Put in a handler.
	Size int64
}

// Signed is a request the client makes against the store itself.
type Signed struct {
	// Method is "GET" or "PUT".
	Method string
	// URL is the whole address with its query string, and works only with Method and Header. Treat
	// it as a secret until Expires: whoever holds it can use it.
	URL string
	// Header holds the headers the client must send exactly as given (an upload's Content-Type and
	// Content-Length); empty for a download. A browser sets Content-Length by itself.
	Header map[string]string
	// Expires is the moment the URL stops working.
	Expires time.Time
}

// Object is what a disk knows of a stored object.
type Object struct {
	// Key is the object's key as it was given.
	Key string
	// Size is the length in bytes.
	Size int64
	// ModTime is when the object was last written. On S3 the Object that Put returns carries the
	// time of the store's answer; Stat has the store's own.
	ModTime time.Time
	// ETag identifies this content of the key: it changes when the object is replaced and is the
	// same on every read of it. It is opaque and has no quotes; its form depends on the disk (an MD5
	// on S3), so compare two ETags of one disk and do not read one.
	ETag string
}

// ListOptions says which page of a listing to return.
type ListOptions struct {
	// Prefix limits the listing to the keys that start with it, as bytes and not as folders: "a/b"
	// lists "a/b" and "a/bc". Empty lists everything. A prefix follows the key rules except that it
	// may be empty, may end in "/" and may end in a part of a segment.
	Prefix string
	// After starts the listing after this key: the Next of the previous page; empty for the first.
	After string
	// Limit is the most objects returned. Zero is MaxListLimit (1000); a negative value or one over
	// it is refused.
	Limit int
}

// Page is one page of a listing, in the order of the keys as bytes.
type Page struct {
	// Objects are the objects, each with a key that Open accepts: an entry a disk holds under a name
	// the key rules refuse (a "folder/" marker another tool made on S3, a dotfile on Local) is not
	// listed.
	Objects []Object
	// Next is the After of the next page, and empty when this is the last.
	Next string
}

// Errors a disk returns, found with errors.Is.
var (
	// ErrNotFound means the key holds no object. It is a 404, and it Is fs.ErrNotExist, so a
	// bites.File whose Open returns it is answered 404 too.
	ErrNotFound error = &statusError{"no such file", 404, fs.ErrNotExist}
	// ErrInvalidKey means a key the rules refuse, a 400. A key is valid when it is 1 to MaxKeyLength
	// bytes of UTF-8 with no control character and no backslash, and none of its "/"-separated
	// segments is empty or starts with a dot: so no leading, trailing or doubled "/", no "." or "..",
	// no hidden file and no way out of a directory. The text of the error names the rule that failed.
	// A key built from a client's file name should be replaced by one the application makes, an id
	// and an extension it chose.
	ErrInvalidKey error = &statusError{"invalid file name", 400, nil}
	// ErrTooLarge means an object over the disk's MaxSize, a 413.
	ErrTooLarge error = &statusError{"file too large", 413, nil}
	// ErrConflict means a key on Local or Memory that is also the folder of another ("a" and
	// "a/b"), which a file system cannot hold and S3 can. Keep keys portable by never using one as
	// the folder of another. It is a 409.
	ErrConflict error = &statusError{"a file and a folder have the same name", 409, nil}
	// ErrSizeMismatch means the reader of a Put held another number of bytes than the size given.
	// It carries no status: the size came from the application, so it is a 500 and a log line.
	ErrSizeMismatch = errors.New("the body is not as long as the size given")
	// ErrChanged means the object was replaced between Stat or Open and a later read of it. It
	// carries no status: the answer being sent cannot be finished, and the next one is right.
	ErrChanged = errors.New("the object was replaced while it was being read")
)

// statusError is a sentinel that is also a bites.HasStatus.
type statusError struct {
	msg    string
	status int
	is     error
}

func (e *statusError) Error() string             { return e.msg }
func (e *statusError) HTTPStatus() (int, string) { return e.status, e.msg }
func (e *statusError) Is(target error) bool      { return e.is != nil && target == e.is }

// Error is the error of a call to a disk. It names the operation and the key and wraps the cause:
// one of the sentinels above, the context's error, or a failure of the disk.
type Error struct {
	// Op is the call: "put", "open", "stat", "delete", "copy", "list" or "presign".
	Op string
	// Key is the key the call was about; empty for a list.
	Key string
	// Status is the HTTP status of the store's answer, 0 when there was none (Local, Memory, or a
	// call that got no answer).
	Status int
	// Code is the store's name for the failure ("AccessDenied", "NoSuchBucket"), empty when it
	// gave none.
	Code string
	// Sent is whether the request may have reached the store. False means nothing was written and
	// repeating the call is safe; true includes "do not know" (ADR 0097 reads it the same way).
	// Local and Memory set it true for a failure after the call started and false for a refusal
	// before it.
	Sent bool
	// Err is the cause.
	Err error
}

// Error says what failed, on which key and why, and whether repeating it is safe.
func (e *Error) Error() string {
	s := "storage: " + e.Op
	if e.Key != "" {
		s += " " + e.Key
	}
	if e.Status != 0 {
		s += fmt.Sprintf(": %d", e.Status)
		if e.Code != "" {
			s += " " + e.Code
		}
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	if !e.Sent {
		s += " (not sent: nothing was written, repeating it is safe)"
	}
	return s
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

func newErr(op, key string, err error) error {
	return &Error{Op: op, Key: key, Sent: true, Err: err}
}

// refused is an Error for a call that was refused before it began.
func refused(op, key string, err error) error {
	return &Error{Op: op, Key: key, Err: err}
}

// keyProblem returns the reason a key (or, with prefix, a prefix) is refused, or "".
func keyProblem(key string, prefix bool) string {
	if key == "" {
		if prefix {
			return ""
		}
		return "the key is empty"
	}
	if len(key) > MaxKeyLength {
		return fmt.Sprintf("the key is %d bytes, over the %d it may have", len(key), MaxKeyLength)
	}
	if !utf8.ValidString(key) {
		return "the key is not valid UTF-8"
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return "the key has a control character"
		}
		if r == '\\' {
			return `the key has a backslash: use "/" between parts`
		}
	}
	if key[0] == '/' {
		return `the key starts with "/": a key is relative, "a/b.png" and not "/a/b.png"`
	}
	start := 0
	for i := 0; i <= len(key); i++ {
		if i < len(key) && key[i] != '/' {
			continue
		}
		seg := key[start:i]
		last := i == len(key)
		switch {
		case seg == "" && last && prefix:
			// A prefix may end in "/".
		case seg == "" && last:
			return `the key ends with "/": it names a folder, not an object`
		case seg == "":
			return `the key has an empty part ("//")`
		case seg[0] == '.':
			return `a part of the key starts with ".": "." and ".." are refused, and so are hidden files`
		}
		start = i + 1
	}
	return ""
}

func checkKey(op, key string) error {
	if p := keyProblem(key, false); p != "" {
		return refused(op, printable(key), fmt.Errorf("%w: %s", ErrInvalidKey, p))
	}
	return nil
}

// printable bounds and quotes a refused key for the text of an error.
func printable(key string) string {
	if len(key) > 80 {
		key = key[:80] + "..."
	}
	return fmt.Sprintf("%q", key)
}

func checkSize(op, key string, size, max int64) error {
	if size < Unknown {
		return refused(op, key, fmt.Errorf("size %d is not a size: give the exact byte count, or storage.Unknown when it is not known", size))
	}
	if size > max {
		return refused(op, key, fmt.Errorf("%w: %d bytes, over the %d this disk accepts (MaxSize)", ErrTooLarge, size, max))
	}
	return nil
}

func checkList(o ListOptions) error {
	if p := keyProblem(o.Prefix, true); p != "" {
		return refused("list", "", fmt.Errorf("%w: prefix: %s", ErrInvalidKey, p))
	}
	if o.Limit < 0 || o.Limit > MaxListLimit {
		return refused("list", "", fmt.Errorf("limit %d is outside 0 to %d: give 0 for %d and page with After", o.Limit, MaxListLimit, MaxListLimit))
	}
	if o.After != "" {
		if p := keyProblem(o.After, false); p != "" {
			return refused("list", "", fmt.Errorf("%w: after: %s (give the Next of the previous page)", ErrInvalidKey, p))
		}
	}
	return nil
}

func limitOf(o ListOptions) int {
	if o.Limit == 0 {
		return MaxListLimit
	}
	return o.Limit
}

func checkExpires(d time.Duration) (time.Duration, error) {
	if d == 0 {
		return DefaultExpires, nil
	}
	if d < 0 || d > MaxExpires {
		return 0, refused("presign", "", fmt.Errorf("Expires %s is outside 0 to %s: give 0 for %s", d, MaxExpires, DefaultExpires))
	}
	return d, nil
}

// File returns the answer of a handler that serves the object at key: a bites.File with its size,
// modification time and ETag, so ranges, If-None-Match, If-Modified-Since and HEAD are answered by
// the core (ADR 0064) and a 304 or a HEAD reads nothing from the store. The body is opened only
// when one is sent, with the request's context.
//
// The content type is the type of the key's extension, or application/octet-stream; set ContentType
// on the result to say another, and Attachment to make the browser save the file. A key that holds
// no object is ErrNotFound, a 404, and a key that breaks the rules is ErrInvalidKey, a 400, so a
// handler that serves a name from the client returns what File returned.
//
// The Store is asked twice, by Stat now and by Open when the body is sent; an object replaced
// between them fails that one answer with ErrChanged (a 500, logged) and the next answer is right.
func File(ctx context.Context, s Store, key string) (bites.File, error) {
	o, err := s.Stat(ctx, key)
	if err != nil {
		return bites.File{}, err
	}
	h := bites.Header{}
	if o.ETag != "" {
		h.Set("ETag", `"`+o.ETag+`"`)
	}
	return bites.File{
		Name:    key,
		Size:    o.Size,
		ModTime: o.ModTime,
		Header:  h,
		Open:    func(ctx context.Context) (io.ReadSeekCloser, error) { return s.Open(ctx, key) },
	}, nil
}

// ctxReader stops a read when the context is done, so a Put whose caller left stops copying.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// body is the reader of a Put: it gives at most limit bytes (the size said, or the maximum) and
// counts them. When the reader still has a byte after the limit, its Read fails with the reason
// instead of ending, so a disk that streams (Local, S3) abandons the write and nothing is stored.
type body struct {
	r      io.Reader
	n      int64
	limit  int64
	size   int64
	probed bool
	short  bool // the reader ended before the limit
	err    error
}

func newBody(ctx context.Context, r io.Reader, size, max int64) *body {
	limit := max
	if size >= 0 {
		limit = size
	}
	return &body{r: ctxReader{ctx, r}, limit: limit, size: size}
}

func (b *body) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	room := b.limit - b.n
	if room <= 0 {
		if !b.probe() {
			return 0, b.err
		}
		return 0, io.EOF
	}
	if int64(len(p)) > room {
		p = p[:room]
	}
	n, err := b.r.Read(p)
	b.n += int64(n)
	switch {
	case err == io.EOF:
		b.probed = true
		b.short = b.n < b.limit
	case err == nil && b.n == b.limit:
		// The last bytes: look for one more before handing these on, so a disk that streams has not
		// yet written the end of a body that is too long and can abandon it.
		if !b.probe() {
			return 0, b.err
		}
	}
	return n, err
}

// probe looks for a byte past the limit, once. It reports false, with b.err set, when there is one.
func (b *body) probe() bool {
	if b.probed {
		return true
	}
	b.probed = true
	var one [1]byte
	if n, _ := io.ReadFull(b.r, one[:]); n == 1 {
		if b.size < 0 {
			b.err = fmt.Errorf("%w: the body is longer than %d bytes (MaxSize)", ErrTooLarge, b.limit)
		} else {
			b.err = fmt.Errorf("%w: the reader holds more than the %d bytes said", ErrSizeMismatch, b.size)
		}
		return false
	}
	return true
}

// verify is called when the whole body has been read without an error, and says whether it was
// as long as the size said.
func (b *body) verify() error {
	if b.err != nil {
		return b.err
	}
	if b.size >= 0 && b.n != b.size {
		return fmt.Errorf("%w: the reader held %d bytes and the size said %d", ErrSizeMismatch, b.n, b.size)
	}
	if b.n == b.limit {
		b.probe()
	}
	return b.err
}
