package bites

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/servehook"
)

// File is a 200 whose body is a file (ADR 0043), sent with its Content-Length and its
// Last-Modified and read in chunks as it is written: a file is never held whole in memory.
//
// A File is made by one of four constructors, each of which says where the file is, so a File
// with no source or two cannot be written: FileRoot and FileFS read a file system, FileOpen opens
// bytes that are not in one (a store, a blob), and FileBytes sends bytes already in memory. The
// result's ContentType, Attachment, Header and Cookies are then set as fields:
//
//	f := bites.FileRoot(s.invoices, name)
//	f.Attachment = name
//	return f, nil
//
// The zero File has no source and is a logged 500 that names the constructors (File is a return
// value, so this cannot be caught at Registration).
//
// FileRoot and FileFS take the name of the file inside the directory, slash separated. A Root is
// an os.Root, which cannot leave its directory: a name with "..", a symbolic link that points out,
// and an absolute name are refused by the operating system call itself (Go 1.24). An FS is checked
// with fs.ValidPath first, so a name with "..", a leading slash or an empty element never reaches
// it. Either way the name, which may be data from the client, cannot spell a way out of the
// directory. A symbolic link inside it is another matter: an FS decides what it does, and os.DirFS
// follows one that points out, so only an os.Root (or its FS) refuses it. A name that is not valid
// (a NUL byte, a name too long, a file used as a directory, a loop of symbolic links), a file that
// does not exist or that is not a regular file (a directory, a device) is a 404 problem+json, the
// same for each, so an answer does not say which files exist. Any other failure to read the file is
// a 500, logged.
//
// FileOpen and FileBytes are for bytes that are not in a file system (ADR 0064); their name is not
// looked up, it only gives the type (through its extension) and a name for Attachment, and may be
// empty. Their modification time gives Last-Modified and the ETag; a zero time gives neither, so
// put an ETag in Header.
//
// ContentType is used when given; otherwise the type of the extension of the name (the system's
// MIME table and a built-in one), and application/octet-stream when that has none. A Content-Type
// in Header replaces both. A HEAD request, or the implicit HEAD of a GET route, gets the head with
// the same Content-Length and no body.
//
// The length and the modification time are those the first stat saw. A file that changes between
// that and the end of the answer is not sent whole: if its size differs when it is opened the
// answer is a 500, and if it shrinks while being sent the connection is closed after the bytes that
// existed, so the client sees a short body and not a wrong one.
//
// Validators, conditional and range requests (ADR 0064). A file with a modification time is sent
// with Last-Modified and a strong ETag made of that time in nanoseconds and the size, both in hex
// ("18c3b2a1f0e4d2c0-2a"); a file with none (an embed.FS) gets neither. An ETag or a
// Last-Modified in Header replaces the made one, in the answer and in every comparison below.
// If-Match, If-Unmodified-Since, If-None-Match and If-Modified-Since are evaluated in the order of
// RFC 9110 section 13.2.2: a 412 problem+json when a precondition fails, a 304 with the validators
// and no body when the client's copy is current. A GET with a Range of one byte range is a 206
// with Content-Range, or a 416 problem+json with "Content-Range: bytes */size" when the range
// starts past the end; a Range of several ranges, of another unit, or that does not parse is
// ignored and the whole file sent, and so is one whose If-Range no longer names the file. Every
// 200 says Accept-Ranges: bytes; an Accept-Ranges of "none" in Header turns ranges off.
//
// Middleware sees a File as a Response with Streaming() true and Size() 0 (ADR 0030): it is
// written by the same path as a Stream, with a declared length.
type File struct {
	// ContentType is the media type sent; empty infers it from the extension of the name, or uses
	// application/octet-stream.
	ContentType string
	// Attachment, when it is not empty, makes the answer a download saved under this name: the
	// answer carries Content-Disposition: attachment, with the name written by the standard
	// library's mime.FormatMediaType, which quotes it and encodes a name outside ASCII, a line
	// break or invalid UTF-8 as filename* (RFC 2231), so no name can split the response. Only the
	// part after the last "/" or "\" is used, so the file's name itself can be given
	// ("reports/q3.pdf" is saved as "q3.pdf"); a name with nothing usable left ("dir/", ".", "..")
	// sends "attachment" alone and the browser names the file. It is sent on a 200 and a 206, not on
	// a 304. A Content-Disposition in Header replaces it (an "inline" one, for instance). Empty
	// sends no Content-Disposition, and the browser shows the file when it can.
	Attachment string
	// Header holds the response headers; a Content-Type in it replaces ContentType.
	Header Header
	// Cookies are the cookies the response sets.
	Cookies []SetCookie

	src fileSource // where the file is, set by the constructor
}

// fileSourceKind is which constructor made a File; the zero kind is a File no constructor made.
type fileSourceKind uint8

const (
	srcNone fileSourceKind = iota
	srcRoot
	srcFS
	srcOpen
	srcBytes
)

// fileSource is where a File's bytes are: the arguments of its constructor.
type fileSource struct {
	kind    fileSourceKind
	root    *os.Root
	fsys    fs.FS
	open    func(ctx context.Context) (io.ReadSeekCloser, error)
	content []byte
	size    int64
	mod     time.Time
	name    string
}

// FileRoot is the file name inside root, read with the os.Root's own calls, which cannot leave
// its directory (see File). name is slash separated and may come from the client. A hidden name
// (.env, .git/config) inside root is served, unlike by Static: a handler whose name comes from the
// client refuses a part that starts with a dot itself. A nil root is a logged 500.
func FileRoot(root *os.Root, name string) File {
	return File{src: fileSource{kind: srcRoot, root: root, name: name}}
}

// FileFS is the file name inside fsys, an embed.FS or any fs.FS; name is checked with
// fs.ValidPath before it reaches fsys, and may come from the client (see File). A hidden name
// (.env, .git/config) inside fsys is served, unlike by Static: a handler whose name comes from the
// client refuses a part that starts with a dot itself. A nil fsys is a logged 500.
func FileFS(fsys fs.FS, name string) File {
	return File{src: fileSource{kind: srcFS, fsys: fsys, name: name}}
}

// FileOpen is a file that is not in a file system: size bytes, last changed at modTime, opened by
// open only when a body is to be sent, never for a HEAD, a 304, a 412 or a 416 (ADR 0064). open is
// called with the request's context, which is cancelled when the client leaves (ADR 0016), so a
// store call can carry it; it returns a reader positioned at the start, which the answer Seeks for
// a range and closes. What is sent is what the reader's Read returns; only an *os.File itself may
// be sent with sendfile(2) instead, never a type that embeds one. A reader whose length differs
// from size is a 500 naming both, and so is a negative size; an error returned by open honors
// located field errors, *StatusError, HasStatus and Options.ErrorMapper just like a handler return,
// otherwise an error that Is fs.ErrNotExist, fs.ErrInvalid or fs.ErrPermission is a 404, and any
// other is a 500, logged. name is not looked up: it gives the type by its extension and a name for
// Attachment, and may be empty. A zero modTime gives no Last-Modified and no made ETag. A nil open
// is a logged 500.
func FileOpen(name string, size int64, modTime time.Time, open func(ctx context.Context) (io.ReadSeekCloser, error)) File {
	return File{src: fileSource{kind: srcOpen, open: open, size: size, mod: modTime, name: name}}
}

// FileBytes is a file already in memory: content is the whole body, nil or empty for an empty one,
// and must not be modified until the answer is sent. name is not looked up: it gives the type by
// its extension and a name for Attachment, and may be empty. A zero modTime gives no
// Last-Modified and no made ETag.
func FileBytes(name string, content []byte, modTime time.Time) File {
	return File{src: fileSource{kind: srcBytes, content: content, mod: modTime, name: name}}
}

func isFileType(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == ownPkg && t.Name() == "File"
}

// fileAnswer is what a file answer is built from: the fields of a File, or what Static chose for
// a request (static.go).
type fileAnswer struct {
	root      *os.Root
	fsys      fs.FS
	opened    fs.File // opened once for an unconditional GET; closed by sendFile or fileRun.Done
	checkSize bool    // re-stat opened in fileRun.Run when middleware ran between writeFile and stream start
	open      func(ctx context.Context) (io.ReadSeekCloser, error)
	content   []byte
	hasBytes  bool // the File was made by FileBytes
	size      int64
	mod       time.Time
	ctx       context.Context
	name      string // the file that is opened
	typeName  string // the name whose extension gives the type; name when empty (a twin's original)
	ctype     string
	hdr       Header
	cookies   []SetCookie
	download  string // the Attachment of a File; "" for Static
	etag      string // a tag known before the stat (Static over an embed.FS); "" makes one
	cache     string // the Cache-Control when hdr has none (Static)
	encoding  string // the Content-Encoding of a precompressed twin (Static)
	vary      bool   // the answer depends on Accept-Encoding (Static, a type that may have twins)
}

// stat looks at the file without opening it.
func (fa *fileAnswer) stat() (fs.FileInfo, error) {
	if fa.root != nil {
		return fa.root.Stat(fa.name)
	}
	return fs.Stat(fa.fsys, fa.name)
}

// openAndStat opens the file once and reads its metadata from the open descriptor.
func (fa *fileAnswer) openAndStat() (fs.File, bool, int64, time.Time, error) {
	var file fs.File
	var err error
	if fa.root != nil {
		file, err = fa.root.Open(fa.name)
	} else {
		file, err = fa.fsys.Open(fa.name)
	}
	if err != nil {
		return nil, false, 0, time.Time{}, err
	}
	regular, size, mod, err := statOpenedFile(file)
	if err != nil {
		file.Close()
		return nil, false, 0, time.Time{}, err
	}
	return file, regular, size, mod, nil
}

// hasConditional reports whether hs carries any HTTP conditional precondition header.
// Conditional requests stat without opening so 304 and 412 open nothing.
func hasConditional(hs []h1.Header) bool {
	for i := range hs {
		n := hs[i].Name
		if len(n) < 8 || (n[0] != 'I' && n[0] != 'i') || (n[1] != 'f' && n[1] != 'F') || n[2] != '-' {
			continue
		}
		if bytes.EqualFold(n, []byte("if-none-match")) ||
			bytes.EqualFold(n, []byte("if-modified-since")) ||
			bytes.EqualFold(n, []byte("if-match")) ||
			bytes.EqualFold(n, []byte("if-unmodified-since")) {
			return true
		}
	}
	return false
}

// fileRunPool recycles fileRun structs, which are strictly framework-internal and never reach
// user code (ADR 0008). Done returns them once the stream ends or is dropped.
var fileRunPool = sync.Pool{New: func() any { return new(fileRun) }}

// fileRun is what the engine runs after the handler and the middleware have returned: it opens
// the file (or uses the descriptor opened at stat time) and sends n bytes from off.
type fileRun struct {
	a         *App
	root      *os.Root
	fsys      fs.FS
	opened    fs.File // already-open descriptor from writeFile/staticRoute.serve; nil when opened lazily
	open      func(ctx context.Context) (io.ReadSeekCloser, error)
	ctx       context.Context
	data      []byte // Content, when the source is bytes
	mem       bool
	checkSize bool // re-stat opened before streaming (middleware may have modified the file)
	name      string
	size      int64 // the whole file, as the stat saw it
	off       int64
	n         int64
}

// InternalStream marks fileRun as a framework-owned sized stream that never exposes its
// StreamWriter to user code, letting the engine reuse its scratch StreamWriter and read directly.
func (*fileRun) InternalStream() bool { return true }

// Done closes any unconsumed file descriptor (for example if middleware replaced the answer or
// panicked) and returns the runner to fileRunPool.
func (f *fileRun) Done() {
	if f.opened != nil {
		f.opened.Close()
		f.opened = nil
	}
	*f = fileRun{}
	fileRunPool.Put(f)
}

func (f *fileRun) Run(w *engine.StreamWriter) error {
	if f.mem {
		_, err := w.Write(f.data[f.off : f.off+f.n])
		return err
	}
	if f.open != nil {
		return f.runOpen(w)
	}
	var file fs.File
	var err error
	if f.opened != nil {
		file = f.opened
		f.opened = nil
		defer file.Close()
		if f.checkSize {
			regular, size, _, err := statOpenedFile(file)
			if err != nil {
				return err
			}
			if !regular || size != f.size {
				return errFileChanged
			}
		}
	} else {
		if f.root != nil {
			file, err = f.root.Open(f.name)
		} else {
			file, err = f.fsys.Open(f.name)
		}
		if err != nil {
			return err
		}
		defer file.Close()
		regular, size, _, err := statOpenedFile(file)
		if err != nil {
			return err
		}
		if !regular || size != f.size {
			return errFileChanged
		}
	}
	if f.off > 0 {
		if err := skipTo(file, f.off); err != nil {
			return err
		}
	}
	if f.n == 0 {
		return nil
	}
	n, err := w.ReadFrom(file)
	if err == nil && n != f.n {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// runOpen sends n bytes from off of what the File's Open returns, opened with the request's
// context. It checks the length against Size first, which catches an Open that was given no Size.
func (f *fileRun) runOpen(w *engine.StreamWriter) error {
	rc, err := f.open(f.ctx)
	if err != nil {
		return err
	}
	defer rc.Close()
	end, err := rc.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if end != f.size {
		return fmt.Errorf("a FileOpen's open returned %d bytes and its size says %d: the size given to FileOpen must be the length of what open returns", end, f.size)
	}
	if _, err := rc.Seek(f.off, io.SeekStart); err != nil {
		return err
	}
	if l, ok := rc.(servehook.LimitedReader); ok {
		l.LimitRead(servehook.ReadLimit(f.n))
	}
	got, err := w.ReadFrom(io.LimitReader(rc, f.n))
	if err == nil && got != f.n {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// skipTo moves a file to off: by Seek when it can (an os.File, an embed.FS file), else by reading
// and discarding, which an fs.FS of another kind may need.
func skipTo(file fs.File, off int64) error {
	if s, ok := file.(io.Seeker); ok {
		_, err := s.Seek(off, io.SeekStart)
		return err
	}
	_, err := io.CopyN(io.Discard, file, off)
	return err
}

var errFileChanged = errors.New("bites: the file changed between the stat that sized the answer and the open")

// Fail answers an error returned before the first byte of the file is sent, such as from a lazy
// FileOpen callback or a file that was removed between stat and open. Located errors, *StatusError,
// HasStatus and Options.ErrorMapper are answered as from a handler; otherwise fs.ErrNotExist,
// fs.ErrInvalid and fs.ErrPermission become 404, and anything else is a logged 500.
func (f *fileRun) Fail(ex *engine.Exchange, err error) {
	if f.a.tryAnswerError(ex, err) {
		return
	}
	if notThere(err) {
		problem(ex, 404, "")
		return
	}
	f.a.internalError(ex, err)
}

// noSuchName reports whether err, from looking a name up in a Root or an FS, means that the name
// names no file: notThere, or an errno that only says the name cannot be one (a file used as a
// directory, a NUL byte, a name too long, a loop of symbolic links).
func noSuchName(err error) bool {
	return notThere(err) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, syscall.ELOOP)
}

// notThere reports whether err means "no such file, or none this route may name".
func notThere(err error) bool {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) || errors.Is(err, fs.ErrPermission) {
		return true
	}
	// os.Root refuses a name that leaves the directory with an error that has no sentinel.
	var pe *fs.PathError
	return errors.As(err, &pe) && pe.Err != nil && pe.Err.Error() == "path escapes from parent"
}

// writeFile builds the answer of a File. It stats the file now, so a missing one is an ordinary
// 404 before anything is sent, and opens it only when the body is written, so a HEAD request, a
// 304 and a 412 open nothing and a file is never left open by a response that is not written.
func (p *outPlan) writeFile(a *App, ex *engine.Exchange, src unsafe.Pointer, ctx context.Context) {
	fsrc := (*fileSource)(unsafe.Add(src, p.srcOff))
	fa := fileAnswer{
		root:     fsrc.root,
		fsys:     fsrc.fsys,
		name:     fsrc.name,
		ctype:    *(*string)(unsafe.Add(src, p.ctOff)),
		hdr:      *(*Header)(unsafe.Add(src, p.hdrOff)),
		cookies:  *(*[]SetCookie)(unsafe.Add(src, p.cookOff)),
		download: *(*string)(unsafe.Add(src, p.attOff)),
		open:     fsrc.open,
		content:  fsrc.content,
		hasBytes: fsrc.kind == srcBytes,
		size:     fsrc.size,
		mod:      fsrc.mod,
		ctx:      ctx,
	}
	switch {
	case fsrc.kind == srcNone:
		a.internalError(ex, refusalf("a File was not made by a constructor, so it says no file: make it with bites.FileRoot, FileFS, FileOpen or FileBytes, then set its ContentType, Attachment, Header and Cookies"))
		return
	case fsrc.kind == srcRoot && fsrc.root == nil:
		a.internalError(ex, refusalf("FileRoot was given a nil *os.Root: open the directory with os.OpenRoot when the app starts"))
		return
	case fsrc.kind == srcFS && fsrc.fsys == nil:
		a.internalError(ex, refusalf("FileFS was given a nil fs.FS"))
		return
	case fsrc.kind == srcOpen && fsrc.open == nil:
		a.internalError(ex, refusalf("FileOpen was given a nil open function"))
		return
	case fsrc.kind == srcOpen && fsrc.size < 0:
		a.internalError(ex, refusalf("FileOpen was given the size %d; it is the length in bytes of what open returns and cannot be negative", fsrc.size))
		return
	}
	if fa.ctype != "" && !validContentType(fa.ctype) {
		a.internalError(ex, refusalf("a File has the content type %q, which is not type/subtype", fa.ctype))
		return
	}
	if fa.hasBytes {
		a.sendFile(ex, &fa, int64(len(fa.content)), fa.mod)
		return
	}
	if fa.open != nil {
		a.sendFile(ex, &fa, fa.size, fa.mod)
		return
	}
	if !fs.ValidPath(fa.name) || fa.name == "." {
		problem(ex, 404, "")
		return
	}
	head := ex.Head()
	if string(head.Method) == "GET" && !hasConditional(head.Headers) {
		file, regular, size, mod, err := fa.openAndStat()
		if err != nil {
			if noSuchName(err) {
				problem(ex, 404, "")
				return
			}
			a.internalError(ex, err)
			return
		}
		if !regular {
			file.Close()
			problem(ex, 404, "")
			return
		}
		fa.opened = file
		fa.checkSize = len(a.mw) > 0 || a.hasRouteMW
		a.sendFile(ex, &fa, size, mod)
		return
	}
	fi, err := fa.stat()
	if err != nil {
		if noSuchName(err) {
			problem(ex, 404, "")
			return
		}
		a.internalError(ex, err)
		return
	}
	if !fi.Mode().IsRegular() {
		problem(ex, 404, "")
		return
	}
	a.sendFile(ex, &fa, fi.Size(), fi.ModTime())
}

// sendFile answers a file that exists and is regular, of size bytes modified at mod: the
// preconditions, the range, then the head and the function that sends the body (ADR 0064).
func (a *App) sendFile(ex *engine.Exchange, fa *fileAnswer, size int64, mod time.Time) {
	if fa.opened != nil {
		defer func() {
			if fa.opened != nil {
				fa.opened.Close()
				fa.opened = nil
			}
		}()
	}
	head := ex.Head()
	hs := head.Headers
	method := head.Method
	isGet := string(method) == "GET"
	v := validators{isGetOr: isGet || string(method) == "HEAD"}

	// The validators: the handler's own from Header, else the ones the file offers.
	userTag, userMod := headerValue(fa.hdr, "ETag"), headerValue(fa.hdr, "Last-Modified")
	var tagBuf [48]byte
	switch {
	case userTag != "":
		if !validETag(userTag) {
			a.internalError(ex, refusalf("a File has the ETag %q in its Header, which is not an entity-tag (a quoted string, W/ before it for a weak one)", userTag))
			return
		}
		v.etag = unsafe.Slice(unsafe.StringData(userTag), len(userTag)) // read, never written
	case fa.etag != "":
		v.etag = unsafe.Slice(unsafe.StringData(fa.etag), len(fa.etag))
	case mod.Unix() > 0:
		v.etag = appendETag(tagBuf[:0], mod, size)
	}
	if userMod != "" {
		var ok bool
		v.mod, ok = parseHTTPDate(unsafe.Slice(unsafe.StringData(userMod), len(userMod)))
		if !ok {
			a.internalError(ex, refusalf("a File has the Last-Modified %q in its Header, which is not an HTTP-date", userMod))
			return
		}
		v.hasMod = true
	} else if mod.Unix() > 0 {
		v.mod, v.hasMod = mod.UTC().Truncate(time.Second), true
	}

	switch v.evaluate(hs) {
	case condNotModified:
		a.notModified(ex, fa, &v, userTag != "", userMod != "")
		return
	case condFailed:
		problem(ex, 412, "")
		return
	}

	status, off, n := 200, int64(0), size
	rangesOn := !foldEq(headerValue(fa.hdr, "Accept-Ranges"), "none")
	if rv, ok := firstHeader(hs, "range"); ok && isGet && rangesOn {
		ir, hasIR := firstHeader(hs, "if-range")
		if !hasIR || v.ifRangeHolds(ir) {
			switch kind, o, k := parseRange(rv, size); kind {
			case rangeOne:
				status, off, n = 206, o, k
			case rangeUnsatisfiable:
				var buf [40]byte
				b := strconv.AppendInt(append(buf[:0], "bytes */"...), size, 10)
				problem(ex, 416, "").HeaderBytes("Content-Range", b)
				return
			}
		}
	}

	r := ex.Respond(status)
	needType := true
	writeFileHeaders(r, fa.hdr, false, &needType)
	writeAttachment(r, fa.hdr, fa.download)
	if needType {
		r.Header("Content-Type", fa.contentType())
	}
	if fa.encoding != "" {
		r.Header("Content-Encoding", fa.encoding)
	}
	a.writeValidators(r, fa, &v, userTag != "", userMod != "")
	if rangesOn && !hasHeader(fa.hdr, "Accept-Ranges") {
		r.Header("Accept-Ranges", "bytes")
	}
	if status == 206 {
		var buf [64]byte
		b := append(buf[:0], "bytes "...)
		b = strconv.AppendInt(b, off, 10)
		b = append(b, '-')
		b = strconv.AppendInt(b, off+n-1, 10)
		b = append(b, '/')
		b = strconv.AppendInt(b, size, 10)
		r.HeaderBytes("Content-Range", b)
	}
	if !a.writeCookies(ex, r, fa.cookies) {
		return
	}
	fr := fileRunPool.Get().(*fileRun)
	*fr = fileRun{
		a: a, root: fa.root, fsys: fa.fsys, opened: fa.opened,
		open: fa.open, ctx: fa.ctx, data: fa.content, mem: fa.hasBytes,
		checkSize: fa.checkSize, name: fa.name, size: size, off: off, n: n,
	}
	fa.opened = nil
	ex.StreamSized(n, fr)
}

// notModified writes the 304 of RFC 9110 section 15.4.5: the validators and the headers a cache
// updates its copy with, and no representation metadata, no body and nothing opened.
func (a *App) notModified(ex *engine.Exchange, fa *fileAnswer, v *validators, userTag, userMod bool) {
	r := ex.Respond(304)
	needType := false
	writeFileHeaders(r, fa.hdr, true, &needType)
	a.writeValidators(r, fa, v, userTag, userMod)
	a.writeCookies(ex, r, fa.cookies)
}

// writeValidators adds ETag, Last-Modified, Cache-Control and Vary where the handler's Header did
// not already give them.
func (a *App) writeValidators(r *engine.Response, fa *fileAnswer, v *validators, userTag, userMod bool) {
	if len(v.etag) > 0 && !userTag {
		r.HeaderBytes("ETag", v.etag)
	}
	if v.hasMod && !userMod {
		var buf [40]byte
		r.HeaderBytes("Last-Modified", appendHTTPDate(buf[:0], v.mod))
	}
	if fa.cache != "" && !hasHeader(fa.hdr, "Cache-Control") {
		r.Header("Cache-Control", fa.cache)
	}
	if fa.vary && !hasHeader(fa.hdr, "Vary") {
		r.Header("Vary", "Accept-Encoding")
	}
}

func (a *App) writeCookies(ex *engine.Exchange, r *engine.Response, cookies []SetCookie) bool {
	for _, c := range cookies {
		v, err := appendSetCookie(nil, &c)
		if err != nil {
			a.internalError(ex, err)
			return false
		}
		r.Header("Set-Cookie", string(v))
	}
	return true
}

// contentType is the type the answer is sent with when Header has none: the File's own, else
// the extension's, else application/octet-stream.
func (fa *fileAnswer) contentType() string {
	if fa.ctype != "" {
		return fa.ctype
	}
	name := fa.typeName
	if name == "" {
		name = fa.name
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// writeFileHeaders writes a File's Header in name order, skipping the names the engine and the
// file answer own. For a 304 (notModified) only the headers a cache updates its stored copy with
// are written (RFC 9110 section 15.4.5).
func writeFileHeaders(r *engine.Response, h Header, notModified bool, needType *bool) {
	switch len(h) {
	case 0:
		return
	case 1: // the usual one: nothing to put in order
		for n, vs := range h {
			writeFileHeader(r, n, vs, notModified, needType)
		}
		return
	}
	names := make([]string, 0, len(h))
	for n := range h {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		writeFileHeader(r, n, h[n], notModified, needType)
	}
}

// Which way a File's Header name is written.
const (
	hdrWrite   = iota // an ordinary header: written on a 200 and a 206, not on a 304
	hdrKeep           // a header a cache updates its stored copy with: written on a 304 too
	hdrOwned          // the engine and the file answer own it: never written from Header
	hdrContent        // the Content-Type: written on a 200 and a 206, and it replaces the made one
)

// fileHeaderClass says how the header called n is written, matched without regard to case and
// without making a lower-case copy of n.
func fileHeaderClass(n string) int {
	switch len(n) {
	case 4:
		switch {
		case foldEq(n, "date"):
			return hdrOwned
		case foldEq(n, "etag"), foldEq(n, "vary"):
			return hdrKeep
		}
	case 7:
		if foldEq(n, "expires") {
			return hdrKeep
		}
	case 10:
		if foldEq(n, "connection") {
			return hdrOwned
		}
	case 12:
		if foldEq(n, "content-type") {
			return hdrContent
		}
	case 13:
		switch {
		case foldEq(n, "content-range"):
			return hdrOwned
		case foldEq(n, "cache-control"), foldEq(n, "last-modified"):
			return hdrKeep
		}
	case 14:
		if foldEq(n, "content-length") {
			return hdrOwned
		}
	case 16:
		if foldEq(n, "content-location") {
			return hdrKeep
		}
	case 17:
		if foldEq(n, "transfer-encoding") {
			return hdrOwned
		}
	}
	return hdrWrite
}

// writeFileHeader writes one header of a File's Header, unless the engine or the file answer own
// its name, or this is a 304 and the name is not one a cache updates its copy with.
func writeFileHeader(r *engine.Response, n string, vs []string, notModified bool, needType *bool) {
	switch fileHeaderClass(n) {
	case hdrOwned:
		return
	case hdrKeep:
	case hdrContent:
		if notModified {
			return
		}
		*needType = false
	default:
		if notModified {
			return
		}
	}
	for _, v := range vs {
		r.Header(n, v)
	}
}

// headerValue is the first value of the header called name in h, matched without regard to case.
func headerValue(h Header, name string) string {
	for n, vs := range h {
		if len(vs) > 0 && foldEq(n, name) {
			return vs[0]
		}
	}
	return ""
}

// writeAttachment adds the Content-Disposition of a download saved as name, the Attachment field
// of a File, a Bytes or a Stream (ADR 0043). It adds nothing for an empty name or when the
// handler's Header has a Content-Disposition of its own.
func writeAttachment(r *engine.Response, h Header, name string) {
	if name == "" || hasHeader(h, "Content-Disposition") {
		return
	}
	r.Header("Content-Disposition", contentDisposition(name))
}

// contentDisposition is the attachment header for name: its last element after any "/" or "\",
// written by mime.FormatMediaType, or "attachment" alone when no element is left. The type and
// the parameter name are constant tokens, so FormatMediaType never returns "" here.
func contentDisposition(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if name == "" || name == "." || name == ".." {
		return "attachment"
	}
	return mime.FormatMediaType("attachment", map[string]string{"filename": name})
}

// Static is a directory of files served under a path prefix (ADR 0065): the assets of a web
// application, from an os.Root, an fs.FS or an embed.FS. Router.Static registers it.
//
// What is served is every regular file under the directory, except a hidden one: a path with a
// part that starts with a dot (.env, .git/config, docs/.cache/x) is answered as a file that does
// not exist, whatever the source, unless Dotfiles is set. .well-known (RFC 8615) is not hidden.
// The access log line of such a request says static=hidden. Everything else under the directory is
// published, so give the directory the build writes and keep other files outside it. A //go:embed
// of a directory leaves out the names that start with "." or "_" unless it says all:.
//
// Every file is answered as a File is (ADR 0043, ADR 0064): Content-Length, the validators, 304,
// 412, a single Range, and the same 404 problem+json for a name that is missing, that is not a
// regular file or that tries to leave the directory. A path is matched as raw segments and a
// path with "..", "." or "//" is refused by the router before it gets here; the rest is
// percent-decoded and checked with fs.ValidPath. An os.Root refuses a symbolic link out; an FS
// decides for itself, and os.DirFS follows it. Any other failure to read a file (too many open
// files, an I/O error) is a 500, logged, as a File's is.
//
// A path that ends in a slash (the prefix itself, "/docs/") is answered with its Index file;
// a directory named without the slash is a 404, never a redirect (ADR 0018).
//
// Precompressed twins: a file app.js with app.js.br, app.js.zst or app.js.gz beside it is answered
// with the twin a client's Accept-Encoding weighs highest (RFC 9110 section 12.5.3; br, then zstd,
// then gzip on a tie), with Content-Encoding and the type of app.js. Every answer of a type that
// may have a twin says Vary: Accept-Encoding. Twins are looked for only for a compressible type
// (not an image, a video, a font or an archive) and only for an encoding the client accepts.
// Where files can change, a twin whose modification time is before the file's (to the second) is
// not served, and that is logged once; which twins a file has is looked for once for each version
// of it (its size and time), so a twin added later beside an unchanged file is found after a
// restart.
//
// Cache-Control: a name that holds a content hash (Immutable, below) is "max-age=31536000,
// immutable"; the Index and the Fallback are always "no-cache", because they name the hashed
// files and must never be stale; every other name is "no-cache", or "max-age=N" with MaxAge.
// no-cache lets a browser keep the file and ask with its ETag, which costs a 304 and no body.
//
// An embed.FS cannot change while the program runs, so it is read once at Registration: every
// file is hashed (SHA-256) into a strong ETag, since embedded files have no modification time,
// and its twins are known, so a request makes no stat. So is any fs.FS whose files have no
// modification time (an embed.FS reached through fs.Sub): such a source has no way to say it
// changed. Any other source, an os.Root above all, is looked at on each request and sees files
// as they are now.
type Static struct {
	// Root and FS: exactly one says where the files are.
	Root *os.Root
	// FS is the file system the files are read from, when Root is not set.
	FS fs.FS
	// Index is the file answered for a path that ends in a slash; "index.html" when empty. It is
	// a plain name, with no slash.
	Index string
	// Fallback is the file a single-page application answers for a path that names no file, so
	// that its own router can show the page: "index.html" for most. It is answered only for a
	// navigation: a GET or HEAD whose Accept lists text/html, whose last segment has no
	// extension, and whose first segment under the prefix is not one that another route of the
	// app uses. So /api/nothing is still the API's 404 when /api/... routes exist, and a missing
	// /app.js is a 404 and not the page. Empty is no fallback.
	Fallback string
	// MaxAge is the max-age of a name with no content hash; zero sends "no-cache". It is written
	// in whole seconds, so a fraction is dropped (1500 ms is max-age=1), and a value under a
	// second is refused.
	MaxAge time.Duration
	// Immutable reports whether a name (slash separated, inside the directory) holds a content
	// hash, so it can be cached for a year. Nil is the default rule: one part of the base name,
	// between dots or dashes, of 8 to 64 characters that is lower-case hex with a digit and a
	// letter (webpack's [contenthash]), or letters and digits with an upper-case letter and a
	// digit (Vite's and esbuild's [hash]): app-3f2a1b9c.js, index-BxR3k9aQ.js,
	// chunk-ABCD1234.js, main.3f2a1b9c.chunk.css. It is asked once for each name of a file that
	// exists, and the answer is kept, so it must depend on the name alone.
	Immutable func(name string) bool
	// Dotfiles serves hidden files too: a path with a part that starts with a dot. False, the
	// zero value, answers such a path as a file that does not exist, so the Fallback applies to it
	// as to any missing file; a part that is .well-known is served either way. An Index or a
	// Fallback that names a hidden file while Dotfiles is false is refused at Registration.
	Dotfiles bool
}

// staticRoute is a Static after Registration.
type staticRoute struct {
	root      *os.Root
	fsys      fs.FS
	prefix    string // the full prefix, "" for the root of the app
	index     string
	fallback  string
	cache     string // the Cache-Control of a name with no content hash
	immutable func(string) bool
	dotfiles  bool
	embedded  map[string]embedEntry // every file of an embed.FS or a source without times; nil for any other source
	rt        *route
	log       *slog.Logger

	seen sync.Map // name -> *seenTwins, for a source that can change
	// facts is what a name says by itself: its type, whether it holds a hash, whether a twin may
	// exist. One entry for each file that exists and was asked for, never for a name a client invents.
	facts sync.Map // name -> *nameFacts

	owned    map[string]bool // first segments under the prefix that another route uses, set when serving starts
	ownedAny bool            // another route has a wildcard as its first segment there
}

// embedEntry is what Registration learned about one file of an embed.FS.
type embedEntry struct {
	etag  string
	size  int64
	twins uint8 // the encodings it has a twin for: twinBr, twinZstd, twinGzip
}

// The precompressed twins, in the server's order of preference.
const (
	twinBr = 1 << iota
	twinZstd
	twinGzip
)

// twinKind is one encoding a twin may have: its bit, the extension of its file and its
// Content-Encoding.
type twinKind struct {
	bit      uint8
	ext, enc string
}

var twinExt = [...]twinKind{{twinBr, ".br", "br"}, {twinZstd, ".zst", "zstd"}, {twinGzip, ".gz", "gzip"}}

const (
	cacheImmutable = "max-age=31536000, immutable"
	cacheNone      = "no-cache"
)

// registerStatic is the Registration of Router.Static, run by Check: the files of s under prefix
// (ADR 0065), "/" for the root of the Router, or a path such as "/assets" (a slash first, none
// last, no wildcard). The route is GET (and HEAD) of prefix + "/{path...}", so a more specific
// route of the app wins over it, and it runs the app's middleware and any given with Use. It runs
// the policies of its Router before the file is looked for. It is left out of the API document.
func registerStatic(a *App, outer, prefix string, s Static, opts []RouteOption, where string) error {
	label := "Static " + outer + prefix
	fail := func(format string, args ...any) *RegistrationError {
		return &RegistrationError{msg: label + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where}
	}
	if prefix != "/" && (!strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || strings.ContainsAny(prefix, "{}")) {
		return fail("the prefix is \"/\" or starts with a slash, does not end with one, and has no wildcard")
	}
	if (s.Root == nil) == (s.FS == nil) {
		return fail("give exactly one of Root and FS")
	}
	st := &staticRoute{root: s.Root, fsys: s.FS, index: s.Index, fallback: s.Fallback, immutable: s.Immutable, dotfiles: s.Dotfiles, log: a.log}
	if st.index == "" {
		st.index = "index.html"
	}
	if !fs.ValidPath(st.index) || st.index == "." || strings.Contains(st.index, "/") {
		return fail("Index %q is not a plain file name: give a name with no slash, such as index.html", s.Index)
	}
	if !st.dotfiles && hidden(st.index) {
		return fail("Index %q is a hidden file, which Static does not serve: name a file that does not start with a dot, or set Dotfiles to serve hidden files", s.Index)
	}
	switch {
	case s.MaxAge < 0 || (s.MaxAge > 0 && s.MaxAge < time.Second):
		return fail("MaxAge(%v) is not a cache lifetime: give whole seconds, or zero for no-cache", s.MaxAge)
	case s.MaxAge > 0:
		st.cache = "max-age=" + strconv.FormatInt(int64(s.MaxAge/time.Second), 10)
	default:
		st.cache = cacheNone
	}
	if st.immutable == nil {
		st.immutable = fingerprinted
	}
	if fsys, ok := embeddedFS(s.FS); ok || (s.FS != nil && timeless(s.FS)) {
		if !ok {
			fsys = s.FS
		}
		m, err := indexEmbedded(fsys)
		if err != nil {
			return fail("reading the embedded files: %v", err)
		}
		st.embedded = m
	}
	if s.Fallback != "" {
		if !fs.ValidPath(s.Fallback) || s.Fallback == "." {
			return fail("Fallback %q is not a file name inside the directory", s.Fallback)
		}
		if !st.dotfiles && hidden(s.Fallback) {
			return fail("Fallback %q is a hidden file, which Static does not serve: name a file with no part that starts with a dot, or set Dotfiles to serve hidden files", s.Fallback)
		}
		if _, err := st.lookup(s.Fallback); err != nil {
			if !noSuchName(err) {
				return fail("Fallback %q could not be read: %v", s.Fallback, err)
			}
			return fail("Fallback %q is not a regular file in the directory: a fallback that does not exist would answer every navigation with a 404", s.Fallback)
		}
	}
	full := outer + prefix
	if prefix == "/" {
		full = outer
	}
	st.prefix = full

	a.mu.Lock()
	defer a.mu.Unlock()
	cfg := routeConfig{maxBody: a.limits.MaxBody, bodyTimeout: a.limits.BodyTimeout}
	if err := applyOptions(&cfg, opts); err != nil {
		return registrationFailure(label, err, where)
	}
	if cfg.summary != "" || cfg.description != "" || cfg.operationID != "" || len(cfg.returns) > 0 {
		return fail("Summary, Description, OperationID and Returns describe an operation of the API document, which leaves static files out: drop them, or give them to a typed route")
	}
	if name := cfg.answerOption(cfg.depth); name != "" {
		return fail("%s states answers in the API document, which leaves static files out: give it to the typed routes instead", name)
	}
	if err := cfg.unused(routeUse{static: true, method: "GET"}); err != nil {
		return refused(label, err, where)
	}
	info := RouteInfo{Method: "GET", Pattern: full + "/{path...}", Tags: slices.Clone(cfg.tags), Deprecated: cfg.deprecated, Static: true, requires: cfg.requires()}
	a.noteRoute(info)
	if len(cfg.each) > 0 {
		if err := cfg.addEach(info, label, where); err != nil {
			return err
		}
	}
	rt := newRoute(full + "/{path...}") // what Outcome.Route says, as RouteInfo.Pattern does
	if err := a.router.Add("GET", full+"/{path...}", rt, where); err != nil {
		return &RegistrationError{msg: err.Error()}
	}
	a.methods["GET"] = true
	st.rt = rt
	rt.serve = st.serve
	if err := a.bindMiddleware(cfg.mw, where); err != nil {
		return registrationFailure(label, err, where)
	}
	if err := cfg.statesPolicy(howRoute); err != nil {
		return registrationFailure(label, err, where)
	}
	a.useOn(rt, cfg.mw)
	rt.chain = len(cfg.mw) > 0
	if err := a.guard(rt, &cfg, label, false, patternParams(full+"/{path...}")); err != nil {
		return registrationFailure(label, err, where)
	}
	a.statics = append(a.statics, st)
	return nil
}

// embeddedFS reports whether fsys is an embed.FS, which cannot change while the program runs.
func embeddedFS(fsys fs.FS) (fs.FS, bool) {
	switch e := fsys.(type) {
	case embed.FS:
		return e, true
	case *embed.FS:
		return e, e != nil
	}
	return nil, false
}

// timeless reports whether the files of fsys have no modification time, as those of an embed.FS
// reached through fs.Sub have: such a source cannot say it changed, so it is taken not to change
// and is indexed like an embed.FS. The first regular file decides.
func timeless(fsys fs.FS) bool {
	found := false
	zero := true
	fs.WalkDir(fsys, ".", func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			found = true
			zero = fi.ModTime().IsZero()
		}
		return fs.SkipAll
	})
	return found && zero
}

// indexEmbedded hashes every file of an embed.FS once and notes its twins.
func indexEmbedded(fsys fs.FS) (map[string]embedEntry, error) {
	m := map[string]embedEntry{}
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		f, err := fsys.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		n, err := io.Copy(h, f)
		if err != nil {
			return err
		}
		sum := h.Sum(nil)
		m[name] = embedEntry{etag: `"` + base64.RawURLEncoding.EncodeToString(sum[:16]) + `"`, size: n}
		return nil
	})
	for name, e := range m {
		for _, t := range twinExt {
			if _, ok := m[name+t.ext]; ok {
				e.twins |= t.bit
			}
		}
		m[name] = e
	}
	return m, err
}

// prepare learns, when the app starts serving, which first segments under the prefix other routes
// use, so the fallback never answers for them.
func (st *staticRoute) prepare(a *App) {
	if st.fallback == "" {
		return
	}
	st.owned = map[string]bool{}
	a.router.Each(func(_, pattern string, rt *route) {
		if rt == st.rt {
			return
		}
		rest, ok := strings.CutPrefix(pattern, st.prefix+"/")
		if !ok {
			return
		}
		seg, _, _ := strings.Cut(rest, "/")
		switch {
		case seg == "" || seg == "{$}":
		case strings.HasPrefix(seg, "{"):
			st.ownedAny = true
		default:
			st.owned[seg] = true
		}
	})
}

// meta is what a request needs to know about a file before it is opened.
type meta struct {
	size  int64
	mod   time.Time
	etag  string
	twins uint8
}

// lookup finds a regular file: in the embedded index, or by a stat. Its error is one noSuchName
// accepts when there is no such file, and anything else when the file system failed.
func (st *staticRoute) lookup(name string) (meta, error) {
	if st.embedded != nil {
		e, ok := st.embedded[name]
		if !ok {
			return meta{}, fs.ErrNotExist
		}
		return meta{size: e.size, etag: e.etag, twins: e.twins}, nil
	}
	var fi fs.FileInfo
	var err error
	if st.root != nil {
		fi, err = st.root.Stat(name)
	} else {
		fi, err = fs.Stat(st.fsys, name)
	}
	if err != nil {
		return meta{}, err
	}
	if !fi.Mode().IsRegular() {
		return meta{}, fs.ErrNotExist
	}
	return meta{size: fi.Size(), mod: fi.ModTime()}, nil
}

// find is lookup, and with open it opens the file once and reads its metadata from the open
// descriptor, so a GET walks the path one time. Its error is lookup's.
func (st *staticRoute) find(name string, open bool) (fs.File, meta, error) {
	if !open {
		m, err := st.lookup(name)
		return nil, m, err
	}
	var file fs.File
	var err error
	if st.root != nil {
		file, err = st.root.Open(name)
	} else {
		file, err = st.fsys.Open(name)
	}
	if err != nil {
		return nil, meta{}, err
	}
	regular, size, mod, err := statOpenedFile(file)
	if err == nil && !regular {
		err = fs.ErrNotExist
	}
	if err != nil {
		file.Close()
		return nil, meta{}, err
	}
	return file, meta{size: size, mod: mod}, nil
}

// hidden reports whether a part of name starts with a dot, .well-known aside (RFC 8615): a file or
// a directory a Static does not serve. The parts are those of the file system: on Windows a
// backslash separates them too.
func hidden(name string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(name), "/") {
		if strings.HasPrefix(part, ".") && part != ".well-known" {
			return true
		}
	}
	return false
}

// serve answers one request for a static file.
func (st *staticRoute) serve(a *App, ex *engine.Exchange, ps *router.Params, ctx context.Context, _ *Request) {
	raw := ps.Values[0]
	ex.AddSlab(len(raw))
	rel, err := ex.Slab().Unescape(raw, false)
	if err != nil {
		problem(ex, 404, "")
		return
	}
	name, entry := rel, false
	if rel == "" || strings.HasSuffix(rel, "/") {
		name, entry = rel+st.index, true
	}
	if !fs.ValidPath(name) {
		problem(ex, 404, "")
		return
	}
	head := ex.Head()
	if !st.dotfiles && hidden(rel) {
		// Answered as a file that does not exist, without looking at it: the Fallback or a 404.
		AddLogAttrs(ctx, slog.String("static", "hidden"))
		if st.fallback == "" || !st.navigation(head.Headers, rel) {
			problem(ex, 404, "")
			return
		}
		name, entry = st.fallback, true
	}
	canOpen := st.embedded == nil && string(head.Method) == "GET" && !hasConditional(head.Headers)
	// Fast path for a file on os.Root or fs.FS whose precompressed twins are already known: stat
	// the file and open (or stat) the preferred twin, without opening a file that is not sent.
	if st.embedded == nil {
		if v, ok := st.seen.Load(name); ok {
			if s := v.(*seenTwins); s.twins != 0 {
				t, tf, tm, ok, err := st.openKnownTwin(head.Headers, name, s, canOpen)
				if err != nil {
					a.internalError(ex, err)
					return
				}
				if ok {
					nf := st.factsOf(name)
					fa := fileAnswer{
						root:      st.root,
						fsys:      st.fsys,
						opened:    tf,
						checkSize: len(a.mw) > 0 || st.rt.chain,
						name:      name + t.ext,
						typeName:  name,
						encoding:  t.enc,
						etag:      tm.etag,
						ctype:     nf.ctype,
						vary:      true,
					}
					switch {
					case entry:
						fa.cache = cacheNone
					case nf.immutable:
						fa.cache = cacheImmutable
					default:
						fa.cache = st.cache
					}
					a.sendFile(ex, &fa, tm.size, tm.mod)
					return
				}
			}
		}
	}
	opened, m, err := st.find(name, canOpen)
	if err != nil && noSuchName(err) && st.fallback != "" && st.navigation(head.Headers, rel) {
		name, entry = st.fallback, true
		opened, m, err = st.find(name, canOpen)
	}
	if err != nil {
		if noSuchName(err) {
			problem(ex, 404, "")
			return
		}
		a.internalError(ex, err)
		return
	}
	nf := st.factsOf(name)
	fa := fileAnswer{root: st.root, fsys: st.fsys, opened: opened, checkSize: len(a.mw) > 0 || st.rt.chain, name: name, etag: m.etag, ctype: nf.ctype}
	switch {
	case entry:
		fa.cache = cacheNone
	case nf.immutable:
		fa.cache = cacheImmutable
	default:
		fa.cache = st.cache
	}
	if st.embedded != nil {
		fa.vary = m.twins != 0
	} else {
		fa.vary = nf.compressible
	}
	if fa.vary {
		t, tf, tm, ok, err := st.twin(head.Headers, name, m, canOpen)
		if err != nil {
			if fa.opened != nil {
				fa.opened.Close()
			}
			a.internalError(ex, err)
			return
		}
		if ok {
			if fa.opened != nil {
				fa.opened.Close()
			}
			fa.opened = tf
			fa.name, fa.typeName, fa.encoding, m = name+t.ext, name, t.enc, tm
			fa.etag = tm.etag
		}
	}
	a.sendFile(ex, &fa, m.size, m.mod)
}

// nameFacts is what the name of a file that exists says without looking at the file.
type nameFacts struct {
	immutable    bool   // the name holds a content hash
	compressible bool   // the type may have twins
	ctype        string // the Content-Type of the extension, application/octet-stream when it has none
}

// factsOf is the facts of name, which must name a file that exists: they are made once and kept,
// so the type table and the hash rule are not run for each request. name is the request's own
// text, so the key is a copy.
func (st *staticRoute) factsOf(name string) *nameFacts {
	if v, ok := st.facts.Load(name); ok {
		return v.(*nameFacts)
	}
	ct := mime.TypeByExtension(path.Ext(name))
	nf := &nameFacts{immutable: st.immutable(name), compressible: !engine.Incompressible(ct), ctype: ct}
	if ct == "" {
		nf.ctype = "application/octet-stream"
	}
	st.facts.Store(strings.Clone(name), nf)
	return nf
}

// openKnownTwin tries the client's preferred twin among those s saw, without opening the file it
// compresses. That file is still looked at: when it is gone, or is another version than s saw, or
// is newer than the twin, the answer is false and the caller, which opens the file, decides. If a
// previously seen twin disappeared, it clears the cache entry so the caller re-probes.
func (st *staticRoute) openKnownTwin(hs []h1.Header, name string, s *seenTwins, open bool) (t twinKind, f fs.File, m meta, ok bool, err error) {
	var w [len(twinExt) + 1]int
	if !acceptEncodingWeights(hs, &w) {
		return t, nil, m, false, nil
	}
	for range twinExt {
		best := -1
		for i := range twinExt {
			if w[i] > 0 && (best < 0 || w[i] > w[best]) {
				best = i
			}
		}
		if best < 0 || w[len(twinExt)] > w[best] {
			return t, nil, m, false, nil
		}
		cand := twinExt[best]
		w[best] = 0
		if s.twins&cand.bit == 0 {
			continue
		}
		base, err := st.lookup(name)
		if err != nil && !noSuchName(err) {
			return t, nil, m, false, err
		}
		if err != nil || base.size != s.size || !base.mod.Equal(s.mod) {
			st.seen.Delete(name)
			return t, nil, m, false, nil
		}
		tf, tm, err := st.find(name+cand.ext, open)
		if err == nil {
			if older(tm, base) {
				if tf != nil {
					tf.Close()
				}
				return t, nil, m, false, nil
			}
			return cand, tf, tm, true, nil
		}
		if !noSuchName(err) {
			return t, nil, m, false, err
		}
		st.seen.Delete(name)
	}
	return t, nil, m, false, nil
}

// twin picks the precompressed twin the client weighs highest, among those that exist.
func (st *staticRoute) twin(hs []h1.Header, name string, orig meta, open bool) (t twinKind, f fs.File, m meta, ok bool, err error) {
	have, known := orig.twins, st.embedded != nil
	var w [len(twinExt) + 1]int // the weights of br, zstd, gzip, then identity
	if !acceptEncodingWeights(hs, &w) {
		return t, nil, m, false, nil
	}
	for range twinExt {
		best := -1
		for i := range twinExt {
			if w[i] > 0 && (best < 0 || w[i] > w[best]) {
				best = i
			}
		}
		if best < 0 || w[len(twinExt)] > w[best] {
			return t, nil, m, false, nil // nothing acceptable is left, or the client prefers no coding
		}
		cand := twinExt[best]
		w[best] = 0
		if st.embedded == nil && !known {
			if have, err = st.twinsOf(name, orig); err != nil {
				return t, nil, m, false, err
			}
			known = true
		}
		if have&cand.bit == 0 {
			continue
		}
		if st.embedded != nil {
			e := st.embedded[name+cand.ext]
			return cand, nil, meta{size: e.size, etag: e.etag}, true, nil
		}
		tf, tm, err := st.find(name+cand.ext, open)
		if err == nil {
			if older(tm, orig) {
				if tf != nil {
					tf.Close()
				}
				st.sayOlder(name, cand)
				continue
			}
			return cand, tf, tm, true, nil
		}
		if !noSuchName(err) {
			return t, nil, m, false, err
		}
		st.seen.Delete(name) // the twin went away: look again next time
	}
	return t, nil, m, false, nil
}

// older reports whether a twin was written before the file it compresses, so it holds an earlier
// version of it. Times are compared to the second, which is all the brotli command line keeps.
func older(twin, file meta) bool { return twin.mod.Unix() < file.mod.Unix() }

// sayOlder logs, once for each version of a file, that a twin of it is not served.
func (st *staticRoute) sayOlder(name string, t twinKind) {
	if v, ok := st.seen.Load(name); ok && v.(*seenTwins).said.Or(uint32(t.bit))&uint32(t.bit) == 0 {
		st.log.Warn("bites: a precompressed twin is older than the file it compresses and is not served: compress the file again",
			"twin", name+t.ext, "file", name)
	}
}

// seenTwins is which twins a file of an os.Root or an fs.FS had, the last time it was looked at
// with this size and modification time.
type seenTwins struct {
	size  int64
	mod   time.Time
	twins uint8
	said  atomic.Uint32 // the twins sayOlder has logged
}

// twinsOf says which twins name has, for a source that can change. They are looked for once per
// version of the file (its size and modification time) and remembered, so a file with no twin
// does not cost three failed stats on every request; the memory is one entry per file that exists
// and was asked for with an Accept-Encoding, never per name a client invents.
func (st *staticRoute) twinsOf(name string, orig meta) (uint8, error) {
	if v, ok := st.seen.Load(name); ok {
		if s := v.(*seenTwins); s.size == orig.size && s.mod.Equal(orig.mod) {
			return s.twins, nil
		}
	}
	var have uint8
	for _, k := range twinExt {
		switch _, err := st.lookup(name + k.ext); {
		case err == nil:
			have |= k.bit
		case !noSuchName(err):
			return 0, err // a twin not looked at is not remembered as missing
		}
	}
	st.seen.Store(strings.Clone(name), &seenTwins{size: orig.size, mod: orig.mod, twins: have})
	return have, nil
}

// acceptEncodingWeights reads the Accept-Encoding lines of a request into w, in thousandths:
// br, zstd, gzip, then identity (RFC 9110 section 12.5.3). A coding not listed takes the weight of
// "*" if that is listed, and 0 otherwise; identity not listed is acceptable at the lowest weight.
// It reports false when the request has no Accept-Encoding at all, which is answered identity.
func acceptEncodingWeights(hs []h1.Header, w *[len(twinExt) + 1]int) bool {
	listed := [len(twinExt) + 1]bool{}
	star, starListed, any := 0, false, false
	for i := range hs {
		if !bytes.EqualFold(hs[i].Name, []byte("accept-encoding")) {
			continue
		}
		any = true
		for v := hs[i].Value; len(v) > 0; {
			var item []byte
			if c := bytes.IndexByte(v, ','); c >= 0 {
				item, v = v[:c], v[c+1:]
			} else {
				item, v = v, nil
			}
			coding, params, _ := bytes.Cut(item, []byte(";"))
			coding = bytes.TrimSpace(coding)
			q := weight(params)
			k := -1
			switch {
			case bytes.EqualFold(coding, []byte("br")):
				k = 0
			case bytes.EqualFold(coding, []byte("zstd")):
				k = 1
			case bytes.EqualFold(coding, []byte("gzip")) || bytes.EqualFold(coding, []byte("x-gzip")):
				k = 2
			case bytes.EqualFold(coding, []byte("identity")):
				k = 3
			case len(coding) == 1 && coding[0] == '*':
				star, starListed = q, true
			}
			if k >= 0 && (!listed[k] || q < w[k]) { // listed twice: the lower weight wins
				w[k], listed[k] = q, true
			}
		}
	}
	if !any {
		return false
	}
	for k := range w {
		if !listed[k] && starListed {
			w[k] = star
		}
	}
	if !listed[3] && (!starListed || star > 0) {
		w[3] = 0 // acceptable, below any coding the client listed
	}
	return true
}

// weight reads q from the parameters after a coding or a media range, in thousandths: 1000 when
// there is none, 0 for one that does not parse (RFC 9110 section 12.4.2).
func weight(params []byte) int {
	for len(params) > 0 {
		var p []byte
		p, params, _ = bytes.Cut(params, []byte(";"))
		p = bytes.TrimSpace(p)
		if len(p) < 2 || (p[0] != 'q' && p[0] != 'Q') || p[1] != '=' {
			continue
		}
		v := p[2:]
		if len(v) == 0 || len(v) > 5 || (v[0] != '0' && v[0] != '1') {
			return 0
		}
		n := int(v[0]-'0') * 1000
		if len(v) > 1 {
			if v[1] != '.' {
				return 0
			}
			scale := 100
			for _, c := range v[2:] {
				if c < '0' || c > '9' {
					return 0
				}
				n += int(c-'0') * scale
				scale /= 10
			}
		}
		return min(n, 1000)
	}
	return 1000
}

// navigation reports whether a request for rel, which names no file, is a browser loading a page
// of the single-page application, which the Fallback answers.
func (st *staticRoute) navigation(hs []h1.Header, rel string) bool {
	if st.ownedAny {
		return false
	}
	if seg, _, _ := strings.Cut(rel, "/"); st.owned[seg] {
		return false
	}
	base := rel[strings.LastIndexByte(rel, '/')+1:]
	if strings.IndexByte(base, '.') >= 0 {
		return false // a missing file with an extension (app.js) is a 404, not the page
	}
	for i := range hs {
		if !bytes.EqualFold(hs[i].Name, []byte("accept")) {
			continue
		}
		for v := hs[i].Value; len(v) > 0; {
			var item []byte
			if c := bytes.IndexByte(v, ','); c >= 0 {
				item, v = v[:c], v[c+1:]
			} else {
				item, v = v, nil
			}
			mt, params, _ := bytes.Cut(item, []byte(";"))
			if bytes.EqualFold(bytes.TrimSpace(mt), []byte("text/html")) && weight(params) > 0 {
				return true
			}
		}
	}
	return false
}

// fingerprinted is the default rule of Static.Immutable: one part of the base name, between dots
// or dashes, looks like a content hash.
func fingerprinted(name string) bool {
	base := name[strings.LastIndexByte(name, '/')+1:]
	for part := range strings.FieldsFuncSeq(base, func(r rune) bool { return r == '.' || r == '-' }) {
		if len(part) < 8 || len(part) > 64 {
			continue
		}
		var digit, hexLetter, nonHex, upper, other bool
		for i := 0; i < len(part); i++ {
			switch c := part[i]; {
			case c >= '0' && c <= '9':
				digit = true
			case c >= 'a' && c <= 'f':
				hexLetter = true
			case c >= 'g' && c <= 'z' || c == '_':
				nonHex = true
			case c >= 'A' && c <= 'Z':
				upper = true
			default:
				other = true
			}
		}
		if other {
			continue
		}
		hexOnly := hexLetter && !nonHex && !upper
		if digit && (hexOnly || upper) {
			return true
		}
	}
	return false
}
