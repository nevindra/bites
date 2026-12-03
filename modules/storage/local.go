package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nevindra/bites"
)

// LocalOptions configure a Local disk. The zero value is a disk that accepts objects up to
// DefaultMaxSize.
type LocalOptions struct {
	// MaxSize is the largest object Put accepts, in bytes. Zero is DefaultMaxSize (1 GiB); a
	// negative value is refused.
	MaxSize int64
	// Signer and URL make Local a Presigner: a temporary URL is a bites signed URL (ADR 0101) of a
	// route the application registers. URL is where the route lives, "/files" or
	// "https://app.example.com/files": the URL of an object is URL + "/" + the key, percent-encoded,
	// and the route is "GET /files/{key...}" given bites.SignedBy(Signer) and bites.Public(), which
	// returns storage.File (and, for an upload, "PUT /files/{key...}" with a bites.BodyReader and a
	// MaxBody, which calls Put with the "size" query parameter). Both are given or neither: Local with
	// neither answers PresignGet and PresignPut with an error that says so. URL has no query, no
	// fragment and no trailing "/".
	Signer *bites.Signer
	URL    string
	// Clock gives the expiry of a temporary URL its starting point. Nil is the system clock.
	Clock bites.Clock
}

// Local keeps objects as files in one directory. A key "a/b.png" is the file b.png in the folder a
// of that directory, so the directory can be backed up, served by a web server or read by another
// program as it is. It never reads or writes a path outside its directory: it opens it as an
// os.Root, which the operating system holds to, so even a symbolic link inside the directory that
// points out is refused.
//
// Put writes to a temporary file in the target's folder (a name that starts with ".put-"), writes it to
// disk and renames it over the key, so a reader sees the old object or the new one and never a
// half-written file. A crash leaves a ".put-" file behind, which no listing shows and which can be
// deleted. Files are created readable by the owner and its group (0640), folders 0750.
//
// Local does not store a content type, is a Presigner only when LocalOptions gives it a Signer, and a key may not be both an object and a folder
// (ErrConflict). List is in key order whatever the file system's own order is, and its memory is a
// folder's listing for each level of depth.
type Local struct {
	root   *os.Root
	max    int64
	signer *bites.Signer
	prefix string // URL, without a trailing slash
	clock  bites.Clock
}

// NewLocal returns the disk that keeps its objects in dir, creating dir when it does not exist.
// It fails when dir cannot be created or opened. Close the disk at shutdown.
func NewLocal(dir string, o LocalOptions) (*Local, error) {
	if dir == "" {
		return nil, errors.New("storage.NewLocal: dir is empty: give the directory that holds the files, for example var/uploads")
	}
	if o.MaxSize < 0 {
		return nil, fmt.Errorf("storage.NewLocal: MaxSize %d is negative: give a number of bytes, or 0 for %d", o.MaxSize, DefaultMaxSize)
	}
	if o.MaxSize == 0 {
		o.MaxSize = DefaultMaxSize
	}
	if (o.Signer == nil) != (o.URL == "") {
		return nil, errors.New("storage.NewLocal: Signer and URL go together: give both to make temporary URLs, or neither")
	}
	if o.URL != "" {
		if u, err := url.Parse(o.URL); err != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(o.URL, "/") || (u.Host == "") != (u.Scheme == "") || (u.Host == "" && !strings.HasPrefix(o.URL, "/")) {
			return nil, fmt.Errorf("storage.NewLocal: URL %q is not where the route is: give \"/files\" or \"https://app.example.com/files\", with no query and no trailing slash", o.URL)
		}
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("storage.NewLocal: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("storage.NewLocal: %w", err)
	}
	return &Local{root: root, max: o.MaxSize, signer: o.Signer, prefix: o.URL, clock: o.Clock}, nil
}

// Close releases the directory. Calls after it fail.
func (l *Local) Close() error { return l.root.Close() }

func notFound(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

func (l *Local) etag(fi fs.FileInfo) string {
	return fmt.Sprintf("%x-%x", fi.ModTime().UnixNano(), fi.Size())
}

func (l *Local) object(key string, fi fs.FileInfo) Object {
	return Object{Key: key, Size: fi.Size(), ModTime: fi.ModTime(), ETag: l.etag(fi)}
}

// Put implements Store.
func (l *Local) Put(ctx context.Context, key string, r io.Reader, size int64) (Object, error) {
	if err := checkKey("put", key); err != nil {
		return Object{}, err
	}
	if err := checkSize("put", key, size, l.max); err != nil {
		return Object{}, err
	}
	if err := ctx.Err(); err != nil {
		return Object{}, refused("put", key, err)
	}
	dir := path.Dir(key)
	if dir != "." {
		if err := l.root.MkdirAll(dir, 0o750); err != nil {
			return Object{}, l.putErr(key, err)
		}
	}
	// The key must not already be a folder, and no part of it a file.
	if fi, err := l.root.Stat(key); err == nil && fi.IsDir() {
		return Object{}, newErr("put", key, fmt.Errorf("%w: %q is a folder holding other objects", ErrConflict, key))
	}
	tmp, f, err := l.createTemp(dir)
	if err != nil {
		return Object{}, l.putErr(key, err)
	}
	b := newBody(ctx, r, size, l.max)
	buf := make([]byte, 32<<10)
	_, err = io.CopyBuffer(f, struct{ io.Reader }{b}, buf)
	if err == nil {
		err = b.verify()
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		l.root.Remove(tmp)
		var e *Error
		if errors.As(err, &e) {
			return Object{}, err
		}
		return Object{}, newErr("put", key, err)
	}
	if err := l.root.Rename(tmp, key); err != nil {
		l.root.Remove(tmp)
		return Object{}, l.putErr(key, err)
	}
	fi, err := l.root.Stat(key)
	if err != nil {
		return Object{}, newErr("put", key, err)
	}
	return l.object(key, fi), nil
}

// putErr turns the file system's refusal to hold a key into ErrConflict when that is what it is.
func (l *Local) putErr(key string, err error) error {
	if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EEXIST) || errors.Is(err, syscall.EISDIR) {
		return newErr("put", key, fmt.Errorf("%w: a part of %q is an object, or %q is a folder (%v)", ErrConflict, key, key, err))
	}
	return newErr("put", key, err)
}

func (l *Local) createTemp(dir string) (string, *os.File, error) {
	for range 8 {
		var b [8]byte
		rand.Read(b[:])
		name := path.Join(dir, ".put-"+hex.EncodeToString(b[:]))
		f, err := l.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return name, f, err
	}
	return "", nil, errors.New("no free temporary name")
}

// Open implements Store.
func (l *Local) Open(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	if err := checkKey("open", key); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, refused("open", key, err)
	}
	f, err := l.root.Open(key)
	if err != nil {
		return nil, l.readErr("open", key, err)
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, newErr("open", key, ErrNotFound)
	}
	return f, nil
}

func (l *Local) readErr(op, key string, err error) error {
	if notFound(err) {
		return newErr(op, key, ErrNotFound)
	}
	return newErr(op, key, err)
}

// Stat implements Store.
func (l *Local) Stat(ctx context.Context, key string) (Object, error) {
	if err := checkKey("stat", key); err != nil {
		return Object{}, err
	}
	if err := ctx.Err(); err != nil {
		return Object{}, refused("stat", key, err)
	}
	fi, err := l.root.Stat(key)
	if err != nil {
		return Object{}, l.readErr("stat", key, err)
	}
	if !fi.Mode().IsRegular() {
		return Object{}, newErr("stat", key, ErrNotFound)
	}
	return l.object(key, fi), nil
}

// Delete implements Store. A folder it leaves empty stays: removing it would race with a Put into
// the same folder.
func (l *Local) Delete(ctx context.Context, key string) error {
	if err := checkKey("delete", key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return refused("delete", key, err)
	}
	fi, err := l.root.Lstat(key)
	if err != nil {
		if notFound(err) {
			return nil
		}
		return newErr("delete", key, err)
	}
	if fi.IsDir() {
		return nil // a folder is not an object
	}
	if err := l.root.Remove(key); err != nil && !notFound(err) {
		return newErr("delete", key, err)
	}
	return nil
}

// Copy implements Store.
func (l *Local) Copy(ctx context.Context, from, to string) error {
	if err := checkKey("copy", from); err != nil {
		return err
	}
	if err := checkKey("copy", to); err != nil {
		return err
	}
	o, err := l.Stat(ctx, from)
	if err != nil {
		return retag("copy", from, err)
	}
	src, err := l.Open(ctx, from)
	if err != nil {
		return retag("copy", from, err)
	}
	defer src.Close()
	if _, err := l.Put(ctx, to, src, o.Size); err != nil {
		return retag("copy", to, err)
	}
	return nil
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

// List implements Store.
func (l *Local) List(ctx context.Context, o ListOptions) (Page, error) {
	if err := checkList(o); err != nil {
		return Page{}, err
	}
	limit := limitOf(o)
	var page Page
	more := false
	var walk func(dir string) (stop bool, err error)
	walk = func(dir string) (bool, error) {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		name := dir
		if name == "" {
			name = "."
		}
		entries, err := fs.ReadDir(l.root.FS(), name)
		if err != nil {
			if notFound(err) {
				return false, nil
			}
			return true, err
		}
		// The order of the keys as bytes puts a folder where "name/" sorts, not where "name" does.
		sortKey := func(e fs.DirEntry) string {
			if e.IsDir() {
				return e.Name() + "/"
			}
			return e.Name()
		}
		sort.Slice(entries, func(i, j int) bool { return sortKey(entries[i]) < sortKey(entries[j]) })
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			key := e.Name()
			if dir != "" {
				key = dir + "/" + e.Name()
			}
			switch {
			case e.IsDir():
				d := key + "/"
				if !strings.HasPrefix(d, o.Prefix) && !strings.HasPrefix(o.Prefix, d) {
					continue
				}
				if o.After != "" && !strings.HasPrefix(o.After, d) && o.After > d {
					continue
				}
				if stop, err := walk(key); stop || err != nil {
					return true, err
				}
			case e.Type().IsRegular():
				if !strings.HasPrefix(key, o.Prefix) || key <= o.After {
					continue
				}
				if len(page.Objects) == limit {
					more = true
					return true, nil
				}
				fi, err := e.Info()
				if err != nil {
					if notFound(err) {
						continue // deleted while listing
					}
					return true, err
				}
				page.Objects = append(page.Objects, l.object(key, fi))
			}
		}
		return false, nil
	}
	start := ""
	if i := strings.LastIndexByte(o.Prefix, '/'); i >= 0 {
		start = o.Prefix[:i]
	}
	if _, err := walk(start); err != nil {
		return Page{}, newErr("list", "", err)
	}
	if more {
		page.Next = page.Objects[len(page.Objects)-1].Key
	}
	return page, nil
}

var _ Store = (*Local)(nil)

func (l *Local) now() time.Time {
	if l.clock != nil {
		return l.clock.Now()
	}
	return time.Now()
}

var errNoSigner = errors.New("this Local has no Signer: give LocalOptions a Signer and the URL of the route that serves it to make temporary URLs, or serve the file through a handler that returns storage.File")

// signURL signs the URL of an object for a method. The path and query are signed; the scheme and
// host of URL are not, and are put back in front.
func (l *Local) signURL(method, key string, q url.Values, d time.Duration) (string, time.Time, error) {
	exp := l.now().Add(d)
	p := l.prefix
	host := ""
	if u, _ := url.Parse(p); u.Host != "" {
		host, p = u.Scheme+"://"+u.Host, u.EscapedPath()
	}
	signed, err := l.signer.Sign(method, p+"/"+uriEncode(key, true), q, exp)
	if err != nil {
		return "", time.Time{}, err
	}
	return host + signed, exp, nil
}

// PresignGet implements Presigner. The URL is signed for GET; Attachment, when given, is its
// "attachment" query parameter, which the route reads to set File.Attachment.
func (l *Local) PresignGet(ctx context.Context, key string, o GetURL) (Signed, error) {
	if err := checkKey("presign", key); err != nil {
		return Signed{}, err
	}
	if l.signer == nil {
		return Signed{}, refused("presign", key, errNoSigner)
	}
	d, err := checkExpires(o.Expires)
	if err != nil {
		return Signed{}, err
	}
	var q url.Values
	if o.Attachment != "" {
		q = url.Values{"attachment": {attachmentName(o.Attachment)}}
	}
	u, exp, err := l.signURL("GET", key, q, d)
	if err != nil {
		return Signed{}, refused("presign", key, err)
	}
	return Signed{Method: "GET", URL: u, Expires: exp}, nil
}

// PresignPut implements Presigner. The URL is signed for PUT with the "size" query parameter,
// which the route passes to Put as its size, so a body of another length is ErrSizeMismatch.
func (l *Local) PresignPut(ctx context.Context, key string, o PutURL) (Signed, error) {
	if err := checkKey("presign", key); err != nil {
		return Signed{}, err
	}
	if l.signer == nil {
		return Signed{}, refused("presign", key, errNoSigner)
	}
	d, err := checkExpires(o.Expires)
	if err != nil {
		return Signed{}, err
	}
	if o.Size < 0 || o.Size > l.max {
		return Signed{}, refused("presign", key, fmt.Errorf("%w: Size %d is outside 0 to %d (MaxSize): a direct upload states the exact size", ErrTooLarge, o.Size, l.max))
	}
	u, exp, err := l.signURL("PUT", key, url.Values{"size": {strconv.FormatInt(o.Size, 10)}}, d)
	if err != nil {
		return Signed{}, refused("presign", key, err)
	}
	return Signed{Method: "PUT", URL: u, Header: map[string]string{"Content-Length": strconv.FormatInt(o.Size, 10)}, Expires: exp}, nil
}

var _ Presigner = (*Local)(nil)
