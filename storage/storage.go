// Package storage keeps files behind one interface, Store, with three disks: Local (a directory),
// S3 (AWS S3, Cloudflare R2, MinIO, anything that speaks the S3 API) and Memory (for tests) (ADR 0106).
//
// A key names an object: "avatars/42.png". Every disk checks it the same way, and a key the rules
// refuse is an error before any disk is touched (see ErrInvalidKey). Every object is private:
// nothing here makes one public. A file leaves the application in one of two ways: through a handler
// that returns File (the route's Policy decides who reads it), or through a temporary URL from a
// Presigner, which the client uses against the store directly.
//
//	store := storage.NewLocal("var/uploads")
//	app.Manage(store) // its Check fails the start when the directory is missing or cannot be written
//
//	// in a handler whose Input has a Form with a bites.FormFile:
//	obj, err := store.PutFile(ctx, "avatars/"+id+".png", in.Form.Avatar)
//
//	// in a handler whose Input has Body bites.BodyReader, with MaxBody on the route:
//	obj, err := store.Put(ctx, "avatars/"+id+".png", in.Body, storage.PutOptions{ContentType: "image/png"})
//
//	// in a handler that serves it, with ranges and conditional requests answered:
//	f, err := storage.Serve(ctx, store, "avatars/"+id+".png")
//
// Store is the least a disk must do: Put, PutFile, Open, Stat, Delete and List. PutFile is the one
// way a form's file is stored, so every disk has it (it is Put with the file's size and sniffed
// type, and a disk of an application's own writes it as one line, putting the file's reader through
// its own Put). Anything beyond that is an
// optional interface the application asserts where it needs it, as it does Presigner: Copier (a
// copy the store makes without moving the bytes) and Presigner (temporary URLs). A new capability
// is added as another optional interface and never as a method of Store, so a disk written
// against an earlier Store keeps compiling (a GCS or an Azure disk of an application's own);
// PutFile was a part of Store before the first release, which is why it is not one of them. Copy
// is the function Copy, which uses a Copier when the disk is one and reads and writes otherwise.
// List stays in Store because every store lists, and a disk that cannot has nothing to give a
// cleanup job; a write-only disk is not a Store.
//
// An error that means the client's request was wrong carries its status (ErrNotFound is a 404,
// ErrInvalidKey a 400, ErrTooLarge a 413), so a handler returns it as it is. Every other error is a
// 500 whose cause is in the log.
//
// A test uses NewMemory in place of a disk, and a disk of an application's own is held to the same
// promises by storagetest.TestStore. The only dependencies are the core of bites and, for the one
// interface S3's HTTPClient is given (httpclient.Doer), the httpclient module beside it.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"mime"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nevindra/bites"
)

const (
	// MaxMetadataSize is the most bytes the keys and values of PutOptions.Metadata hold together, the
	// limit of S3 (2 KiB).
	MaxMetadataSize = 2048

	// MaxCacheControlLength is the most bytes PutOptions.CacheControl has.
	MaxCacheControlLength = 1024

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
	// Put writes the bytes of r under key with the type and headers o says, replacing what the key
	// held (the bytes and everything stored with them), and returns the object as stored. Nothing
	// is visible under the key until the whole body has been written: a failed Put leaves the old
	// object, or none, and a reader that was reading the old one is not changed. See PutOptions
	// for each field; the zero PutOptions is a body of unknown size with the type of the key's
	// extension. A field a disk cannot keep is an error that names it, never dropped in silence.
	//
	// The body is streamed. Local, and S3 with a known Size, hold a buffer of 32 KiB; S3 with an
	// unknown Size holds 8 MiB; Memory holds the object, being the disk of tests.
	//
	// r is not to be used again until Put has returned nil. On S3 with a known Size, a store that
	// answers before it has read the body (a 403) ends Put while the HTTP client may still be inside
	// one Read of r, as with http.Request.Body, so a caller that reuses the reader's memory or its
	// source after an error races with that Read. A BodyReader and an opened FormFile are safe.
	Put(ctx context.Context, key string, r io.Reader, o PutOptions) (Object, error)

	// PutFile stores the file a form uploaded under key: it opens the file, writes its bytes with
	// Put, closes it, and stores what the framework knows of it, the size it received and the type
	// it sniffed from the bytes (FormFile.ContentType, never the client's claim), so a handler is
	// one line and the stored object is served with the type of what it is:
	//
	//	obj, err := store.PutFile(ctx, "avatars/"+id+f.Ext(), in.Form.Avatar)
	//
	// Everything Put promises holds: the key rules, MaxSize, nothing visible until the whole file
	// is written. A zero FormFile (an Opt that was not sent) is an error that says so, and nothing is
	// stored. The cache control, the metadata and the create-only check of PutOptions are Put's:
	// open the file and call Put to give them.
	PutFile(ctx context.Context, key string, f bites.FormFile) (Object, error)

	// Open returns the object's bytes. The reader is at the start, seeks (a ranged request seeks)
	// and must be closed. A key that holds no object is ErrNotFound at Open, not at the first Read.
	// The reader reads the object as Open found it: an object replaced while it is read fails the
	// read with ErrChanged, and the bytes are never a mix of two objects.
	Open(ctx context.Context, key string) (io.ReadSeekCloser, error)

	// Stat returns the object's size, modification time, ETag, content type, Cache-Control and
	// metadata without reading its bytes, or ErrNotFound.
	Stat(ctx context.Context, key string) (Object, error)

	// Delete removes the object. A key that holds none is not an error: Delete says "make it not
	// exist", and it does not.
	Delete(ctx context.Context, key string) error

	// List returns one page of the objects whose key starts with ListOptions.Prefix, in the order
	// of their keys as bytes. See ListOptions and Page. On Local each page reads and sorts the whole
	// of every folder it looks into, so listing one folder page by page costs the square of what it
	// holds: 10,000 files take 50 ms, 40,000 take over a second. Keep a folder small by putting the
	// first characters of an id in a part of the key ("avatars/ab/abc123.png").
	List(ctx context.Context, o ListOptions) (Page, error)
}

// Copier is implemented by a disk that copies an object itself, without the bytes passing through
// the application (S3 and Memory). Call the function Copy, which uses it when the disk has it, and
// do not assert it.
type Copier interface {
	// Copy writes the object at from under to, with its bytes, content type, Cache-Control and
	// metadata, replacing what to held. from must exist (ErrNotFound otherwise).
	Copy(ctx context.Context, from, to string) error
}

// Copy writes the object at from under to with its bytes, content type, Cache-Control and
// metadata, replacing what to held. from must exist (ErrNotFound otherwise). S3 copies inside the
// store without moving the bytes, up to 5 GiB; a disk that is not a Copier is read and written
// again, so the application pays the transfer. Both keys are checked before the disk is touched.
func Copy(ctx context.Context, s Store, from, to string) error {
	if err := checkKey("copy", from); err != nil {
		return err
	}
	if err := checkKey("copy", to); err != nil {
		return err
	}
	if c, ok := s.(Copier); ok {
		return c.Copy(ctx, from, to)
	}
	o, err := s.Stat(ctx, from)
	if err != nil {
		return retag("copy", from, err)
	}
	src, err := s.Open(ctx, from)
	if err != nil {
		return retag("copy", from, err)
	}
	defer src.Close()
	if o.ContentEncoding != "" {
		return refused("copy", from, fmt.Errorf("the object is stored with Content-Encoding %q, which Put cannot store, and this disk is not a Copier: copy it on the S3 disk itself, or read it, unpack it and Put the plain bytes", o.ContentEncoding))
	}
	if _, err := s.Put(ctx, to, src, PutOptions{Size: o.Size, ContentType: o.ContentType, CacheControl: o.CacheControl, Metadata: o.Metadata}); err != nil {
		return retag("copy", to, err)
	}
	return nil
}

// putFile is PutFile of every disk: the file's bytes, with the size and the sniffed type it has.
func putFile(ctx context.Context, s Store, key string, f bites.FormFile) (Object, error) {
	if err := checkKey("put", key); err != nil {
		return Object{}, err
	}
	r, err := f.Open()
	if err != nil {
		return Object{}, refused("put", key, fmt.Errorf("the file cannot be read: %w", err))
	}
	defer r.Close()
	return s.Put(ctx, key, r, PutOptions{Size: f.Size, ContentType: f.ContentType})
}

// retag gives the error of a call made for another the name of the call the application made.
func retag(op, key string, err error) error {
	var e *Error
	if errors.As(err, &e) {
		c := *e
		c.Op, c.Key = op, key
		return &c
	}
	return newErr(op, key, err)
}

// PutOptions say what Put stores with the bytes. The zero value is a body of unknown size, stored
// with the type of the key's extension and no other header.
type PutOptions struct {
	// Size is the exact number of bytes the reader holds, or 0 when that is not known (a chunked
	// upload, a stream). 0 means unknown and not "empty": an empty body is stored the same with
	// either, and the only thing lost is the check that the reader really was empty. A size over
	// the disk's MaxSize is ErrTooLarge before a byte is read. A reader that holds more or fewer
	// bytes than a Size above 0 is ErrSizeMismatch and nothing is stored. With 0 the disk reads up
	// to MaxSize, and a longer body is ErrTooLarge. A negative Size is refused.
	Size int64
	// ContentType is the media type served with the object, "image/png" or "text/html;
	// charset=utf-8"; it must parse as one. It is stored with the object and is what File sends.
	// Empty stores the type of the key's extension, or application/octet-stream when the
	// extension has none: the object always has a type after a Put.
	ContentType string
	// CacheControl is stored with the object and sent by File as Cache-Control, for example
	// "public, max-age=31536000, immutable". Empty stores none. It is at most MaxCacheControlLength
	// bytes with no control character.
	CacheControl string
	// Metadata is application data stored with the object and returned by Stat. A key is 1 to 64
	// bytes of lowercase letters, digits and "-" (S3 lowercases keys, so an uppercase one is
	// refused instead of changed); a value is printable ASCII. Keys and values together are at most
	// MaxMetadataSize bytes. Nil stores none.
	Metadata map[string]string
	// IfNoneMatch makes Put create the object only: when the key already holds one the Put is
	// ErrExists and nothing is written. The check and the write are one step on Local, Memory and
	// S3 (which sends If-None-Match: *; a store that ignores that header on a write is not held to
	// this, so test yours). False replaces.
	IfNoneMatch bool
}

// Presigner is implemented by a disk whose objects a client can reach itself with a temporary URL
// (S3, Memory, and a Local given GetLink and PutLink). Assert it where it is needed:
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
	// Size is the exact number of bytes the client will send, from 1 to the disk's MaxSize. It is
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

// Object is what a disk knows of a stored object. List fills Key, Size, ModTime and ETag only (a
// store does not list the rest); Put and Stat fill every field.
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
	// ContentType is the media type stored with the object. Empty only for an object written by
	// something that stored none (a file put in a Local directory by hand): File then sends the
	// type of the key's extension.
	ContentType string
	// CacheControl is the Cache-Control stored with the object, empty when none.
	CacheControl string
	// ContentEncoding is the Content-Encoding stored with the object, "gzip" for one another tool
	// compressed before it uploaded it to S3 (aws s3 cp --content-encoding gzip), and empty when none.
	// Size, ETag and the bytes Open returns are then those of the compressed object, and Serve sends
	// the encoding so that the browser unpacks it, whatever its Accept-Encoding says. Put stores none,
	// so it is always empty on Local and Memory, and Copy between two keys keeps it only on a disk
	// that is a Copier and is an error on another.
	ContentEncoding string
	// Metadata is the metadata stored with the object, nil when none. It is a copy: changing it
	// changes nothing.
	Metadata map[string]string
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
	// no hidden file and no way out of a directory. Local also refuses a Put whose last part is over
	// 249 bytes or whose other parts are over 255, which a file system cannot hold with the file it
	// keeps beside the object. The text of the error names the rule that failed, and so does the
	// detail of the 400, which holds no part of the key.
	// A key built from a client's file name should be replaced by one the application makes, an id
	// and an extension it chose.
	ErrInvalidKey error = &statusError{"invalid file name", 400, nil}
	// ErrTooLarge means an object over the disk's MaxSize, a 413.
	ErrTooLarge error = &statusError{"file too large", 413, nil}
	// ErrConflict means a key on Local or Memory that is also the folder of another ("a" and
	// "a/b"), which a file system cannot hold and S3 can. Keep keys portable by never using one as
	// the folder of another. It is a 409.
	ErrConflict error = &statusError{"a file and a folder have the same name", 409, nil}
	// ErrExists means a Put with IfNoneMatch found an object under the key, a 409. Nothing was written.
	ErrExists error = &statusError{"the file already exists", 409, nil}
	// ErrSizeMismatch means the reader of a Put held another number of bytes than PutOptions.Size.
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

func (e *statusError) Error() string                 { return e.msg }
func (e *statusError) HTTPError() *bites.StatusError { return bites.NewError(e.status, "%s", e.msg) }
func (e *statusError) Is(target error) bool          { return e.is != nil && target == e.is }

// Error is the error of a call to a disk. It names the operation and the key and wraps the cause:
// one of the sentinels above, the context's error, or a failure of the disk.
type Error struct {
	// Op is the call: "put", "open", "stat", "delete", "copy", "list", "presign" or "check" (S3.Check).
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

	refusal bool // refused by a check of the call itself, which fails the same way when repeated
}

// Error says what failed, on which key and why, and that repeating it is safe when the call passed
// its checks and nothing was sent.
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
	if !e.Sent && !e.refusal {
		s += " (not sent: nothing was written, repeating it is safe)"
	}
	return s
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

func newErr(op, key string, err error) error {
	return &Error{Op: op, Key: key, Sent: true, Err: err}
}

// refused is an Error for a call whose arguments a check refused: repeating it never helps.
func refused(op, key string, err error) error {
	return &Error{Op: op, Key: key, Err: err, refusal: true}
}

// notSent is an Error for a call that passed its checks and stopped before the disk was touched.
func notSent(op, key string, err error) error {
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
		return fmt.Sprintf("the key is over the %d bytes it may have", MaxKeyLength)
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
		return refused(op, printable(key), invalidKey(p))
	}
	return nil
}

// invalidKey is an ErrInvalidKey whose text, which the client reads as the detail of the 400, says
// the rule that failed. rule is text of this package and holds no part of the key.
func invalidKey(rule string) error {
	return &statusError{ErrInvalidKey.Error() + ": " + rule, 400, ErrInvalidKey}
}

// printable bounds and quotes a refused key for the text of an error.
func printable(key string) string {
	if len(key) > 80 {
		key = key[:80] + "..."
	}
	return fmt.Sprintf("%q", key)
}

// checkPut validates PutOptions for a disk with the given MaxSize and returns them with the
// content type filled in. Every disk calls it first, so the same options are refused the same way.
func checkPut(key string, o PutOptions, max int64) (PutOptions, error) {
	if err := checkSize("put", key, o.Size, max); err != nil {
		return o, err
	}
	if o.ContentType == "" {
		o.ContentType = typeOf(key)
	} else if _, _, err := mime.ParseMediaType(o.ContentType); err != nil || strings.ContainsAny(o.ContentType, "\r\n") {
		return o, refused("put", key, fmt.Errorf("PutOptions.ContentType %q is not a media type: give \"image/png\" or \"text/html; charset=utf-8\", or leave it empty for the type of the extension", o.ContentType))
	}
	if len(o.CacheControl) > MaxCacheControlLength {
		return o, refused("put", key, fmt.Errorf("PutOptions.CacheControl is %d bytes, over the %d it may have", len(o.CacheControl), MaxCacheControlLength))
	}
	for _, r := range o.CacheControl {
		if r < 0x20 || r == 0x7f {
			return o, refused("put", key, errors.New("PutOptions.CacheControl has a control character: give one header value, \"public, max-age=3600\""))
		}
	}
	total := 0
	for k, v := range o.Metadata {
		if !metaKey(k) {
			return o, refused("put", key, fmt.Errorf("PutOptions.Metadata key %q is not allowed: use 1 to 64 lowercase letters, digits and \"-\" (keys are not case-folded for you)", k))
		}
		for _, r := range v {
			if r < 0x20 || r > 0x7e {
				return o, refused("put", key, fmt.Errorf("PutOptions.Metadata value of %q has a character that is not printable ASCII: encode it (base64 or percent) before storing", k))
			}
		}
		total += len(k) + len(v)
	}
	if total > MaxMetadataSize {
		return o, refused("put", key, fmt.Errorf("PutOptions.Metadata is %d bytes, over the %d it may have", total, MaxMetadataSize))
	}
	o.Metadata = cloneMeta(o.Metadata)
	return o, nil
}

func metaKey(k string) bool {
	if k == "" || len(k) > 64 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func cloneMeta(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}

// sizeOf is the size a body is held to: PutOptions.Size, or -1 for unknown.
func sizeOf(o PutOptions) int64 {
	if o.Size == 0 {
		return -1
	}
	return o.Size
}

func checkSize(op, key string, size, max int64) error {
	if size < 0 {
		return refused(op, key, fmt.Errorf("PutOptions.Size %d is not a size: give the exact byte count, or 0 when it is not known", size))
	}
	if size > max {
		return refused(op, key, fmt.Errorf("%w: %d bytes, over the %d this disk accepts (MaxSize)", ErrTooLarge, size, max))
	}
	return nil
}

func checkList(o ListOptions) error {
	if p := keyProblem(o.Prefix, true); p != "" {
		return refused("list", "", invalidKey("prefix: "+p))
	}
	if o.Limit < 0 || o.Limit > MaxListLimit {
		return refused("list", "", fmt.Errorf("limit %d is outside 0 to %d: give 0 for %d and page with After", o.Limit, MaxListLimit, MaxListLimit))
	}
	if o.After != "" {
		if p := keyProblem(o.After, false); p != "" {
			return refused("list", "", invalidKey("after: "+p+" (give the Next of the previous page)"))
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

func checkPutURLSize(key string, size, max int64) error {
	if size <= 0 {
		return refused("presign", key, fmt.Errorf("PutURL.Size %d must be at least 1: a direct upload states the exact byte count (1 to %d)", size, max))
	}
	if size > max {
		return refused("presign", key, fmt.Errorf("%w: Size %d is over %d (MaxSize): a direct upload states the exact size", ErrTooLarge, size, max))
	}
	return nil
}

func checkExpires(d time.Duration) (time.Duration, error) {
	if d == 0 {
		return DefaultExpires, nil
	}
	if d < time.Second || d > MaxExpires {
		return 0, refused("presign", "", fmt.Errorf("Expires %s is outside %s to %s: give 0 for %s", d, time.Second, MaxExpires, DefaultExpires))
	}
	return d, nil
}

type conditionalOpener interface {
	openIfMatch(ctx context.Context, key, etag string, size int64) (io.ReadSeekCloser, error)
}

type etagReader interface {
	objectETag() string
}

// openIfMatch opens the object Stat said has etag and size, or fails with ErrChanged.
func openIfMatch(ctx context.Context, s Store, key, etag string, size int64) (io.ReadSeekCloser, error) {
	if etag != "" {
		if c, ok := s.(conditionalOpener); ok {
			return c.openIfMatch(ctx, key, etag, size)
		}
	}
	rc, err := s.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	if etag != "" {
		if er, ok := rc.(etagReader); ok {
			if got := er.objectETag(); got != "" && got != etag {
				rc.Close()
				return nil, newErr("open", key, ErrChanged)
			}
		}
	}
	return rc, nil
}

// Serve returns the answer of a handler that serves the object at key: a bites.File with its size,
// modification time and ETag, so ranges, If-None-Match, If-Modified-Since and HEAD are answered by
// the core (ADR 0064) and a 304 or a HEAD reads nothing from the store. The body is opened only
// when one is sent, with the request's context.
//
// The content type and Cache-Control are the ones stored with the object (PutOptions). An object
// that has no type stored (one put in a Local directory by hand) gets the type of the key's
// extension, or application/octet-stream. Set ContentType on the result to say another. An object
// stored compressed (Object.ContentEncoding) is sent as it is stored, with its Content-Encoding.
//
// An object whose type is not an image other than SVG, a PDF, a video or an audio is served as a
// download, never shown on the application's origin: the answer carries Attachment set to the last
// element of the key and "Content-Security-Policy: sandbox", so an uploaded HTML or SVG file
// cannot run a script with the application's cookies. Every answer carries
// "X-Content-Type-Options: nosniff". Set Attachment to another name to save under it. To show such
// an object in the browser, set Attachment to "" (it is still sandboxed, so its scripts do not
// run), and delete "Content-Security-Policy" from Header only for objects that people you trust
// put. A key that holds
// no object is ErrNotFound, a 404, and a key that breaks the rules is ErrInvalidKey, a 400, so a
// handler that serves a name from the client returns what File returned.
//
// The Store is asked twice, by Stat now and by Open when the body is sent; an object replaced
// between them fails that one answer with ErrChanged (a 500, logged) and the next answer is right.
func Serve(ctx context.Context, s Store, key string) (bites.File, error) {
	o, err := s.Stat(ctx, key)
	if err != nil {
		return bites.File{}, err
	}
	f := bites.FileOpen(key, o.Size, o.ModTime, func(ctx context.Context) (io.ReadSeekCloser, error) {
		return openIfMatch(ctx, s, key, o.ETag, o.Size)
	})
	f.ContentType = o.ContentType
	f.Header.Set("X-Content-Type-Options", "nosniff")
	if !inlineSafe(o.ContentType, key) {
		f.Attachment = path.Base(key)
		f.Header.Set("Content-Security-Policy", "sandbox")
	}
	if o.ETag != "" {
		f.Header.Set("ETag", `"`+o.ETag+`"`)
	}
	if o.CacheControl != "" {
		f.Header.Set("Cache-Control", o.CacheControl)
	}
	if o.ContentEncoding != "" {
		f.Header.Set("Content-Encoding", o.ContentEncoding)
	}
	return f, nil
}

// inlineSafe says whether an object of this stored type (or, when none is stored, the type of the
// key's extension) may be shown by the browser on the application's origin: an explicit raster
// image type, a PDF, a video or an audio. Anything else, including SVG or a type that is empty or
// does not parse, is a download.
func inlineSafe(contentType, key string) bool {
	if contentType == "" {
		contentType = mime.TypeByExtension(path.Ext(key))
	}
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	switch mt {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif", "image/bmp", "image/x-icon", "application/pdf":
		return true
	}
	return strings.HasPrefix(mt, "video/") || strings.HasPrefix(mt, "audio/")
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

// probe looks for a byte past the limit, once. It reports false, with b.err set, when there is one
// or when reading past the limit returns a non-EOF error.
func (b *body) probe() bool {
	if b.probed {
		return b.err == nil
	}
	b.probed = true
	var one [1]byte
	n, err := io.ReadFull(b.r, one[:])
	if n == 1 {
		if b.size < 0 {
			b.err = fmt.Errorf("%w: the body is longer than %d bytes (MaxSize)", ErrTooLarge, b.limit)
		} else {
			b.err = fmt.Errorf("%w: the reader holds more than the %d bytes said", ErrSizeMismatch, b.size)
		}
		return false
	}
	if err != nil && err != io.EOF {
		b.err = err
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
