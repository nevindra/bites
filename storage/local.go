package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/place"
)

// LocalOptions configure a Local disk with NewLocalWith. The zero value is a disk that accepts
// objects up to DefaultMaxSize and gives no temporary URL.
type LocalOptions struct {
	// MaxSize is the largest object Put accepts, in bytes. Zero is DefaultMaxSize (1 GiB); a
	// negative value is refused.
	MaxSize int64
	// GetLink and PutLink make Local a Presigner: each signs the URL of one of the application's own
	// routes, which a Local cannot know, so the application writes the line that does (ADR 0106,
	// ADR 0107). Both are given or neither. PresignGet and PresignPut call them with the key (already
	// checked) and the moment the link stops working (the clock's now plus the expiry the caller
	// asked for), and Signed.URL is what they return, as Signer.SignURL returns it, with the scheme
	// and host in front when the client is on another origin:
	//
	//	GetLink: func(key, attachment string, exp time.Time) (string, error) {
	//		return signer.SignURL(f.show, FileIn{Key: key, Attachment: attachment}, exp)
	//	},
	//	PutLink: func(key string, size int64, exp time.Time) (string, error) {
	//		return signer.SignURL(f.put, PutIn{Key: key, Size: size}, exp)
	//	},
	//
	// The routes are the application's, each behind seal.SignedURL(signer) and each stating its
	// policy: a GET that returns storage.Serve, and a PUT whose Body is a bites.BodyReader and that
	// calls Put with the signed size. GetLink gets the Attachment name of GetURL, "" for none, for
	// the GET route to set File.Attachment from. A Local with neither answers PresignGet and
	// PresignPut with an error that says so.
	GetLink func(key, attachment string, expires time.Time) (string, error)
	PutLink func(key string, size int64, expires time.Time) (string, error)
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
// The content type, Cache-Control and metadata of an object are kept in a small JSON file beside the
// objects, in the hidden folder ".meta" of the directory (".meta/a/.b.png.json" for "a/b.png"). It
// is a file and not an extended attribute because os.Root has no way to set one, tmpfs and many
// file systems refuse them, and a backup or an rsync of the directory would lose them silently. A
// part of a key never starts with a dot, so no key can name the file. The file records the ETag of
// the object it describes, and Stat ignores one whose ETag is not the object's (a Put that crashed
// between its two renames, or a file replaced by hand): the object then has no stored type and
// File sends the type of the key's extension. Put writes the sidecar before it renames the object
// over the key, so a failed Put leaves the old object and its type; two Puts of one key at once
// can leave the object of one with the sidecar of the other, which Stat then ignores. Delete
// removes both. A listing fills no stored field, so a sidecar is read only by Stat. Put with
// IfNoneMatch hard-links the new file to the key, so it needs a file system that has hard links
// (every Linux and macOS one but FAT and some network mounts, where it is an error naming that).
//
// Local is a Component (give it to App.Manage): its Check fails, naming the directory and the
// reason, when the directory does not exist or cannot be written, so the app does not start with a
// disk it cannot use, and its Close lets go of the directory. It opens the directory when it is
// first used, so a Local that was never given to Manage works in a test; a call on a directory that
// is missing is an error that says so, never a created directory. Local is a Presigner only when
// LocalOptions gives it GetLink and PutLink, and a key may not be both an object and a folder
// (ErrConflict). List is in key order whatever the file system's own order is, and its memory is a
// folder's listing for each level of depth, read again for each page (see Store.List).
type Local struct {
	dir     string
	max     int64
	getLink func(key, attachment string, expires time.Time) (string, error)
	putLink func(key string, size int64, expires time.Time) (string, error)
	clock   bites.Clock

	mu       sync.Mutex
	root     *os.Root // opened by the first call; read only after open() returned nil, and never set to nil again
	closed   bool
	commitMu sync.RWMutex // orders object+sidecar rename/delete/stat swaps without holding across slow I/O
}

// ComponentName is "storage", which makes it a Component of the app.
func (l *Local) ComponentName() string { return "storage" }

// NewLocal returns the disk that keeps its objects in dir, a directory that exists. Give it to
// App.Manage: its Check fails the start when dir is missing or cannot be written, and its Close
// lets go of the directory. NewLocal touches nothing on disk. It panics, "storage.NewLocal: reason"
// and "registered at file.go:N" on the next line, when dir is empty; use NewLocalWith for the
// options.
func NewLocal(dir string) *Local {
	return newLocal("NewLocal", dir, LocalOptions{})
}

// NewLocalWith is NewLocal with the options of LocalOptions: the largest object, the clock, and
// the two functions that make temporary URLs. It panics, "storage.NewLocalWith: reason" and
// "registered at file.go:N" on the next line, when dir is empty, MaxSize is negative, or only one of
// GetLink and PutLink is given.
func NewLocalWith(dir string, o LocalOptions) *Local {
	return newLocal("NewLocalWith", dir, o)
}

func newLocal(fn, dir string, o LocalOptions) *Local {
	refuse := func(format string, args ...any) {
		_, file, line, _ := runtime.Caller(3)
		panic(fmt.Sprintf("storage.%s: %s\n\tregistered at %s", fn, fmt.Sprintf(format, args...), place.Of(file, line)))
	}
	switch {
	case dir == "":
		refuse("dir is empty: give the directory that holds the files, for example var/uploads")
	case o.MaxSize < 0:
		refuse("MaxSize %d is negative: give a number of bytes, or 0 for %d", o.MaxSize, DefaultMaxSize)
	case (o.GetLink == nil) != (o.PutLink == nil):
		refuse("GetLink and PutLink go together: give both to make temporary URLs, or neither")
	}
	if o.MaxSize == 0 {
		o.MaxSize = DefaultMaxSize
	}
	return &Local{dir: dir, max: o.MaxSize, getLink: o.GetLink, putLink: o.PutLink, clock: o.Clock}
}

// open opens the directory on the first call. The mutex orders it before every use of l.root.
func (l *Local) open() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.closed:
		return errors.New("the disk is closed")
	case l.root != nil:
		return nil
	}
	root, err := os.OpenRoot(l.dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("the directory %q does not exist: create it (mkdir -p %s), or give NewLocal the directory that holds the files", l.dir, l.dir)
		}
		return fmt.Errorf("the directory %q cannot be opened: %w", l.dir, err)
	}
	l.root = root
	return nil
}

// ready is open, as the *Error of a call that stopped before it began.
func (l *Local) ready(op, key string) error {
	if err := l.open(); err != nil {
		return notSent(op, key, err)
	}
	return nil
}

// Check implements bites.Checker: the directory exists and a file can be created in it. It leaves
// nothing behind.
func (l *Local) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	if err := l.open(); err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	tmp, f, err := l.createTemp(".")
	if err != nil {
		return fmt.Errorf("storage: the directory %q cannot be written: %w", l.dir, err)
	}
	f.Close()
	l.root.Remove(tmp)
	return nil
}

// Close lets go of the directory. Calls after it fail.
func (l *Local) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.root == nil {
		return nil
	}
	// l.root stays set: a call that passed open() before the Close reads it without the mutex and
	// gets the error of a closed directory, not a nil pointer.
	return l.root.Close()
}

// notFound includes a name the file system cannot hold: nothing is there.
func notFound(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ENAMETOOLONG)
}

const (
	maxFileName  = 255 // bytes, on every file system this runs on in practice
	sidecarAdded = len(".") + len(".json")
)

// checkNames refuses a key one of whose parts, or whose sidecar, is a longer name than a file has.
func checkNames(key string) error {
	dir, base := path.Split(key)
	if len(base) > maxFileName-sidecarAdded {
		return refused("put", printable(key), invalidKey(fmt.Sprintf("the last part of the key is over the %d bytes this disk holds", maxFileName-sidecarAdded)))
	}
	for part := range strings.SplitSeq(dir, "/") {
		if len(part) > maxFileName {
			return refused("put", printable(key), invalidKey(fmt.Sprintf("a part of the key is over the %d bytes this disk holds", maxFileName)))
		}
	}
	return nil
}

func (l *Local) etag(fi fs.FileInfo) string {
	if ino, ok := fileIno(fi); ok {
		return fmt.Sprintf("%x-%x-%x", fi.ModTime().UnixNano(), fi.Size(), ino)
	}
	return fmt.Sprintf("%x-%x", fi.ModTime().UnixNano(), fi.Size())
}

func (l *Local) object(key string, fi fs.FileInfo) Object {
	return Object{Key: key, Size: fi.Size(), ModTime: fi.ModTime(), ETag: l.etag(fi)}
}

// sidecar is what Local keeps beside an object.
type sidecar struct {
	ETag  string            `json:"etag"`
	Type  string            `json:"type,omitempty"`
	Cache string            `json:"cache,omitempty"`
	Meta  map[string]string `json:"meta,omitempty"`
}

// metaPath is where the sidecar of a key lives. Its last part starts with a dot, as no part of a key does.
func metaPath(key string) string {
	dir, base := path.Split(key)
	return ".meta/" + dir + "." + base + ".json" // adds sidecarAdded bytes to the name
}

// stageSidecar writes and fsyncs the sidecar JSON to a temp file in the sidecar's directory
// without touching any existing sidecar until the object rename/link succeeds.
func (l *Local) stageSidecar(key string, sc sidecar) (tmp, target, dir string, err error) {
	b, err := json.Marshal(sc)
	if err != nil {
		return "", "", "", err
	}
	p := metaPath(key)
	dir = path.Dir(p)
	tmp, f, err := l.createTempIn(dir)
	if err != nil {
		return "", "", "", err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		l.root.Remove(tmp)
		return "", "", "", err
	}
	return tmp, p, dir, nil
}

// withSidecar fills the stored fields of o from its sidecar, when there is one that is o's.
func (l *Local) withSidecar(o Object) Object {
	b, err := l.root.ReadFile(metaPath(o.Key))
	if err != nil {
		return o
	}
	var sc sidecar
	if json.Unmarshal(b, &sc) != nil || sc.ETag != o.ETag {
		return o
	}
	o.ContentType, o.CacheControl, o.Metadata = sc.Type, sc.Cache, cloneMeta(sc.Meta)
	return o
}

// Put implements Store.
func (l *Local) Put(ctx context.Context, key string, r io.Reader, po PutOptions) (Object, error) {
	if err := checkKey("put", key); err != nil {
		return Object{}, err
	}
	if err := checkNames(key); err != nil {
		return Object{}, err
	}
	po, err := checkPut(key, po, l.max)
	if err != nil {
		return Object{}, err
	}
	if err := ctx.Err(); err != nil {
		return Object{}, notSent("put", key, err)
	}
	if err := l.ready("put", key); err != nil {
		return Object{}, err
	}
	if po.IfNoneMatch {
		if fi, err := l.root.Lstat(key); err == nil && !fi.IsDir() {
			return Object{}, newErr("put", key, ErrExists)
		}
	}
	dir := path.Dir(key)
	// The key must not already be a non-empty folder, and no part of it a file.
	if fi, err := l.root.Stat(key); err == nil && fi.IsDir() {
		l.commitMu.Lock()
		rerr := l.root.Remove(key)
		l.commitMu.Unlock()
		if rerr != nil && !notFound(rerr) {
			return Object{}, newErr("put", key, fmt.Errorf("%w: %q is a folder holding other objects", ErrConflict, key))
		}
	}
	tmp, f, err := l.createTempIn(dir)
	if err != nil {
		return Object{}, l.putErr(key, err)
	}
	b := newBody(ctx, r, sizeOf(po), l.max)
	buf := make([]byte, 32<<10)
	_, err = io.CopyBuffer(f, struct{ io.Reader }{b}, buf)
	if err == nil {
		err = b.verify()
	}
	if err == nil {
		err = f.Sync()
	}
	var fi fs.FileInfo
	var etag string
	if err == nil {
		// A rename keeps the modification time, size and inode, so the object's Stat info and ETag
		// are known now without a racy post-rename Stat.
		if fi, err = f.Stat(); err == nil {
			etag = l.etag(fi)
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		l.root.Remove(tmp)
		l.commitMu.Lock()
		l.pruneEmptyDirs(dir, ".")
		l.commitMu.Unlock()
		var e *Error
		if errors.As(err, &e) {
			return Object{}, err
		}
		return Object{}, newErr("put", key, err)
	}
	sc := sidecar{ETag: etag, Type: po.ContentType, Cache: po.CacheControl, Meta: po.Metadata}
	scTmp, scTarget, scDir, err := l.stageSidecar(key, sc)
	if err != nil {
		l.root.Remove(tmp)
		l.commitMu.Lock()
		l.pruneEmptyDirs(dir, ".")
		l.commitMu.Unlock()
		return Object{}, newErr("put", key, fmt.Errorf("the content type and metadata could not be stored: %w", err))
	}
	l.commitMu.Lock()
	if kfi, kerr := l.root.Lstat(key); kerr == nil && kfi.IsDir() {
		l.root.Remove(key) // succeeds only if empty
	}
	if po.IfNoneMatch {
		// Create-only: the link fails when the key is taken, which a rename would not.
		err := l.root.Link(tmp, key)
		l.root.Remove(tmp)
		switch {
		case errors.Is(err, fs.ErrExist):
			l.root.Remove(scTmp)
			l.commitMu.Unlock()
			return Object{}, newErr("put", key, ErrExists)
		case err != nil:
			l.root.Remove(scTmp)
			l.commitMu.Unlock()
			return Object{}, l.putErr(key, fmt.Errorf("IfNoneMatch needs hard links and this file system refused one: %w", err))
		}
		if err := l.root.Rename(scTmp, scTarget); err != nil {
			l.root.Remove(scTmp)
			// Only remove key if it is still the exact object we just linked.
			if cur, serr := l.root.Lstat(key); serr == nil && l.etag(cur) == etag {
				l.root.Remove(key)
			}
			l.commitMu.Unlock()
			return Object{}, newErr("put", key, fmt.Errorf("the content type and metadata could not be stored: %w", err))
		}
	} else {
		if err := l.root.Rename(tmp, key); err != nil {
			l.root.Remove(tmp)
			l.root.Remove(scTmp)
			l.commitMu.Unlock()
			return Object{}, l.putErr(key, err)
		}
		if err := l.root.Rename(scTmp, scTarget); err != nil {
			l.root.Remove(scTmp)
			l.commitMu.Unlock()
			return Object{}, newErr("put", key, fmt.Errorf("the content type and metadata could not be stored: %w", err))
		}
	}
	l.commitMu.Unlock()
	if err := syncDir(l.root, dir); err != nil && !notFound(err) {
		return Object{}, newErr("put", key, err)
	}
	if err := syncDir(l.root, scDir); err != nil && !notFound(err) {
		return Object{}, newErr("put", key, err)
	}
	o := l.object(key, fi)
	o.ContentType, o.CacheControl, o.Metadata = po.ContentType, po.CacheControl, cloneMeta(po.Metadata)
	return o, nil
}

// PutFile implements Store.
func (l *Local) PutFile(ctx context.Context, key string, f bites.FormFile) (Object, error) {
	return putFile(ctx, l, key, f)
}

// putErr turns the file system's refusal to hold a key into ErrConflict when that is what it is.
func (l *Local) putErr(key string, err error) error {
	if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EEXIST) || errors.Is(err, syscall.EISDIR) {
		return newErr("put", key, fmt.Errorf("%w: a part of %q is an object, or %q is a folder (%v)", ErrConflict, key, key, err))
	}
	if errors.Is(err, syscall.ENAMETOOLONG) { // a file system whose names are shorter than maxFileName
		return newErr("put", printable(key), invalidKey("a part of the key is longer than this disk's file system holds"))
	}
	return newErr("put", key, err)
}

// createTempIn ensures dir exists and creates a temp file in it, retrying if a concurrent Delete
// pruned dir between MkdirAll and OpenFile.
func (l *Local) createTempIn(dir string) (string, *os.File, error) {
	for range 4 {
		if dir != "." {
			if err := l.root.MkdirAll(dir, 0o750); err != nil {
				return "", nil, err
			}
		}
		name, f, err := l.createTemp(dir)
		if err != nil && errors.Is(err, fs.ErrNotExist) && dir != "." {
			continue
		}
		return name, f, err
	}
	return l.createTemp(dir)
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
	return l.openObject(ctx, key, "")
}

func (l *Local) openIfMatch(ctx context.Context, key, wantETag string, _ int64) (io.ReadSeekCloser, error) {
	return l.openObject(ctx, key, wantETag)
}

func (l *Local) openObject(ctx context.Context, key, wantETag string) (io.ReadSeekCloser, error) {
	if err := checkKey("open", key); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, notSent("open", key, err)
	}
	if err := l.ready("open", key); err != nil {
		return nil, err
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
	tag := l.etag(fi)
	if wantETag != "" && tag != wantETag {
		f.Close()
		return nil, newErr("open", key, ErrChanged)
	}
	return &localFile{File: f, tag: tag}, nil
}

type localFile struct {
	*os.File
	tag string
}

func (f *localFile) objectETag() string { return f.tag }

// SendfileFile lets a File of a local object be sent with sendfile(2): reading f is reading the
// file, and the tag is beside it.
func (f *localFile) SendfileFile(engine.SendfileKey) *os.File { return f.File }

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
		return Object{}, notSent("stat", key, err)
	}
	if err := l.ready("stat", key); err != nil {
		return Object{}, err
	}
	l.commitMu.RLock()
	defer l.commitMu.RUnlock()
	fi, err := l.root.Stat(key)
	if err != nil {
		return Object{}, l.readErr("stat", key, err)
	}
	if !fi.Mode().IsRegular() {
		return Object{}, newErr("stat", key, ErrNotFound)
	}
	return l.withSidecar(l.object(key, fi)), nil
}

// Delete implements Store, pruning empty parent directories so a later Put can reuse a former
// folder name as an object key.
func (l *Local) Delete(ctx context.Context, key string) error {
	if err := checkKey("delete", key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return notSent("delete", key, err)
	}
	if err := l.ready("delete", key); err != nil {
		return err
	}
	l.commitMu.Lock()
	defer l.commitMu.Unlock()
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
	mp := metaPath(key)
	if err := l.root.Remove(mp); err != nil && !notFound(err) {
		return newErr("delete", key, err)
	}
	l.pruneEmptyDirs(path.Dir(key), ".")
	l.pruneEmptyDirs(path.Dir(mp), ".meta")
	return nil
}

func (l *Local) pruneEmptyDirs(dir, stop string) {
	for dir != "" && dir != "." && dir != "/" && dir != stop {
		if err := l.root.Remove(dir); err != nil {
			return
		}
		dir = path.Dir(dir)
	}
}

// List implements Store.
func (l *Local) List(ctx context.Context, o ListOptions) (Page, error) {
	if err := checkList(o); err != nil {
		return Page{}, err
	}
	if err := ctx.Err(); err != nil {
		return Page{}, notSent("list", "", err)
	}
	if err := l.ready("list", ""); err != nil {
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
			if keyProblem(key, false) != "" {
				continue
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

var errNoLinks = errors.New("this Local makes no temporary URLs: give NewLocalWith the GetLink and PutLink that sign the application's two routes (signer.SignURL), or serve the file through a handler that returns storage.Serve")

// PresignGet implements Presigner. GetLink signs the URL; Attachment, when given, is the name it is
// asked to carry, for the application's route to set File.Attachment from.
func (l *Local) PresignGet(ctx context.Context, key string, o GetURL) (Signed, error) {
	if err := checkKey("presign", key); err != nil {
		return Signed{}, err
	}
	if l.getLink == nil {
		return Signed{}, refused("presign", key, errNoLinks)
	}
	d, err := checkExpires(o.Expires)
	if err != nil {
		return Signed{}, err
	}
	exp := l.now().Add(d)
	attachment := ""
	if o.Attachment != "" {
		attachment = attachmentName(o.Attachment)
	}
	u, err := l.getLink(key, attachment, exp)
	if err != nil {
		return Signed{}, notSent("presign", key, fmt.Errorf("GetLink failed: %w", err))
	}
	return Signed{Method: "GET", URL: u, Expires: exp}, nil
}

// PresignPut implements Presigner. PutLink signs the URL with the size, which the application's
// route passes to Put, so a body of another length is ErrSizeMismatch.
func (l *Local) PresignPut(ctx context.Context, key string, o PutURL) (Signed, error) {
	if err := checkKey("presign", key); err != nil {
		return Signed{}, err
	}
	if l.putLink == nil {
		return Signed{}, refused("presign", key, errNoLinks)
	}
	d, err := checkExpires(o.Expires)
	if err != nil {
		return Signed{}, err
	}
	if err := checkPutURLSize(key, o.Size, l.max); err != nil {
		return Signed{}, err
	}
	exp := l.now().Add(d)
	u, err := l.putLink(key, o.Size, exp)
	if err != nil {
		return Signed{}, notSent("presign", key, fmt.Errorf("PutLink failed: %w", err))
	}
	return Signed{
		Method:  "PUT",
		URL:     u,
		Header:  map[string]string{"Content-Type": typeOf(key), "Content-Length": strconv.FormatInt(o.Size, 10)},
		Expires: exp,
	}, nil
}

var _ Presigner = (*Local)(nil)
