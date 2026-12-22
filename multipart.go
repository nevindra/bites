package bites

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"maps"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/mpart"
	"github.com/nevindra/bites/internal/sniff"
	"github.com/nevindra/bites/internal/testcodec"
	"github.com/nevindra/bites/internal/wire"
)

// FormFile is one file received in a multipart form: the type of a file member of an Input's Form
// field. A Form that holds a file member is read as multipart/form-data, and its text members are
// decoded exactly like a urlencoded Form's (ADR 0042, ADR 0044); a file member is a FormFile, an
// Opt of one, or a slice of one, and its rules are its validate tag:
//
//	type NewListing struct {
//		Form struct {
//			Title   string                    `form:"title" validate:"min=1"`
//			Cover   bites.FormFile            `form:"cover" validate:"accept=image/png image/jpeg,maxsize=5MiB,width=64-4096,height=64-4096"`
//			Gallery []bites.FormFile          `form:"gallery" validate:"max=10,accept=image/png,maxsize=5MiB"`
//			Floor   bites.Opt[bites.FormFile] `form:"floor" validate:"accept=application/pdf,maxsize=20MiB"`
//		}
//	}
//
// accept lists the media types the content may be (image/png, image/*): the first bytes are
// sniffed, never the file name or the type the client sent, which are data and can lie, and an
// entry bites cannot tell apart is refused at Registration (SniffedTypes lists the ones it can).
// maxsize is the most bytes of one file, and is required. width and height bound an image's
// pixels (PNG, JPEG or GIF); only its header is read, so a small file that declares a huge image
// is refused before anything is allocated for it. On a list, min and max count the files.
//
// The route's MaxBody is derived at Registration from the form: the maxsize of every file (times
// the max of a list of files), Limits.MaxFormBytes for its text, and 1 KiB of framing for each of
// its MaxParts parts; the start-up log states the number. A MaxBody given to the route or a group
// above it that is smaller is refused, naming the derived number. A list of files with no max
// leaves nothing to derive from, so such a route must be given MaxBody. Choose Upload instead when
// the handler must see the bytes while they arrive (a file larger than it can keep, a signature
// checked on the way); choose a Form when it wants the fields and the files together as values. A
// mistake is located as form.title, a list element as form.tags[1], a file as form.cover.
//
// A file that breaks a rule is a 400 at its field (form.cover) saying what was found; one over
// maxsize is a 413. A file whose content is not allowed stops being read after its first 32 KiB,
// so a 2 GiB file of the wrong type costs 32 KiB.
//
// A FormFile is valid only while the handler runs. Once it has returned, Open and every reader
// from it fail with ErrUploadClosed, whether the file lives in memory or on disk, so a goroutine
// that kept one fails the same way for a small file and a large one; a handler that wants the
// file after it returns copies it first. The zero FormFile (an Opt that was not sent) has no
// file: its Open fails.
type FormFile struct {
	// FileName is the file name the client sent, as data: never a path, and never opened by the
	// framework (see Part).
	FileName string
	// ContentType is the media type of the file's first bytes, one of SniffedTypes: image/png for
	// a PNG whatever the client declared, and the one to trust. It is application/octet-stream for
	// bytes no signature matches and for an empty file, and text/plain for bytes with no binary
	// byte (a CSV, JSON, HTML or SVG file). It is empty only on the zero FormFile.
	ContentType string
	// DeclaredType is the media type the client declared for the part, as data. It is never
	// checked: use ContentType for what the file is.
	DeclaredType string
	// Size is the bytes actually received, not the bytes declared.
	Size int64
	f    *engine.UploadFile
}

// Ext is the file name extension of the sniffed ContentType, with its dot: ".png" for image/png,
// ".txt" for text/plain, ".bin" for application/octet-stream, and "" on the zero FormFile. It is
// the extension to give a file stored under a name of the application's choosing, never one taken
// from FileName.
func (f FormFile) Ext() string { return sniffedExt[f.ContentType] }

// sniffedExt is the extension of each type of sniff.Types; a test holds the two lists together.
var sniffedExt = map[string]string{
	"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp", "image/bmp": ".bmp",
	"image/x-icon": ".ico", "image/avif": ".avif", "image/heic": ".heic",
	"application/pdf": ".pdf", "application/zip": ".zip", "application/gzip": ".gz",
	"audio/mpeg": ".mp3", "audio/wav": ".wav", "application/ogg": ".ogg", "video/mp4": ".mp4", "video/webm": ".webm",
	"text/plain": ".txt", sniff.Binary: ".bin",
}

var errNoFile = errors.New("bites: FormFile.Open on a FormFile that holds no file; an Opt[FormFile] that was not sent is the zero value")

// FormFileReader is the reader returned by FormFile.Open. It supports sequential reading, seeking
// and random-access reading via io.ReaderAt (for packages such as archive/zip) without changing
// the seek offset. It is valid only while the handler runs; after that its methods fail with
// ErrUploadClosed.
type FormFileReader interface {
	io.ReadSeekCloser
	io.ReaderAt
}

// Open returns an independent reader over the file each time it is called. The reader implements
// io.ReadSeekCloser and io.ReaderAt so callers such as archive/zip.NewReader can read directly
// without copying the file into memory. It is valid while the handler runs; after that its Read,
// ReadAt and Seek return ErrUploadClosed.
func (f FormFile) Open() (FormFileReader, error) {
	if f.f == nil {
		return nil, errNoFile
	}
	return f.f.Open()
}

var formFileType = reflect.TypeFor[FormFile]()

// fileKind is how a field holds files.
type fileKind uint8

const (
	fileNone fileKind = iota
	fileOne           // F: exactly one, required
	fileOpt           // Opt[F]: at most one
	fileMany          // []F: any number under one name
)

// fileSpec is what Registration found about a file field.
type fileSpec struct {
	kind    fileKind
	elem    reflect.Type // F, the field's file type
	accept  []string     // lower-cased media types the type allows; nil when any
	maxSize int64        // most bytes; 0 when the type does not say (MaxBody alone)
	items   *wire.Items  // a list of files: its count rule (validate:"max=10"), nil when it has none
	dims    *pixelBounds // pixel bounds of an image (validate:"width=...,height=..."); nil when none
	flagOff uintptr      // Opt: where the presence flag is, relative to the section
	valOff  uintptr      // Opt: where the file is, relative to the section
	elemSz  uintptr
}

// isFormFileType reports whether t is FormFile or a struct that embeds one, the file types of
// earlier versions, which a file member now refuses with the tags to write.
func isFormFileType(t reflect.Type) bool {
	if t == formFileType {
		return true
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	for i := range t.NumField() {
		if f := t.Field(i); f.Anonymous && f.Type == formFileType {
			return true
		}
	}
	return false
}

// holdsFile reports whether t is, or holds at any depth, a file type.
func holdsFile(t reflect.Type, seen map[reflect.Type]bool) bool {
	if isFormFileType(t) {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return holdsFile(t.Elem(), seen)
	case reflect.Map:
		return holdsFile(t.Key(), seen) || holdsFile(t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			if holdsFile(t.Field(i).Type, seen) {
				return true
			}
		}
	}
	return false
}

// formHoldsFile reports whether the Form section t is read as multipart: a field holds a file type,
// or is a type another framework uses for a file ([]byte, *multipart.FileHeader, io.Reader), which
// the multipart compile refuses with the sentence that says what to use instead.
func formHoldsFile(t reflect.Type) bool {
	if holdsFile(t, map[reflect.Type]bool{}) {
		return true
	}
	for i := range t.NumField() {
		ft := t.Field(i).Type
		if k, elem, _, _ := wire.PresenceOf(ft); k == wire.Optional {
			ft = elem
		}
		if foreignFileType(ft) {
			return true
		}
		if t.Field(i).Anonymous && ft.Kind() == reflect.Struct && formHoldsFile(ft) {
			return true
		}
	}
	return false
}

var cleanFirstFile sync.Map // reflect.Type -> struct{}

// firstFile returns the Go path of the first file field inside t, or "".
func firstFile(path string, t reflect.Type) string {
	if _, ok := cleanFirstFile.Load(t); ok {
		return ""
	}
	seen := map[reflect.Type]bool{}
	if p := firstFileWalk(path, t, seen); p != "" {
		return p
	}
	for u := range seen {
		cleanFirstFile.Store(u, struct{}{})
	}
	return ""
}

func firstFileWalk(path string, t reflect.Type, seen map[reflect.Type]bool) string {
	if isFormFileType(t) {
		return path
	}
	if seen[t] {
		return ""
	}
	if _, ok := cleanFirstFile.Load(t); ok {
		return ""
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return firstFileWalk(path, t.Elem(), seen)
	case reflect.Map:
		return firstFileWalk(path, t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			if p := firstFileWalk(path+"."+f.Name, f.Type, seen); p != "" {
				return p
			}
		}
	}
	return ""
}

const (
	msgFileNeedsName   = "a file part needs a filename"
	msgTextSentAsFile  = "a text field was sent as a file"
	msgMultipartType   = "the body must be sent as multipart/form-data"
	fileRefusalTail    = "a file field is a FormFile, an Opt of one, or a slice of one"
	fileHeaderSentence = "(bites has no multipart.FileHeader; FormFile.Open returns the reader)"
)

// multipartForm compiles a Form section that holds a file: t becomes a section whose location
// prefix is body, with files beside the text, read as multipart/form-data. The route's MaxBody is
// derived from it (formMaxBody).
func (c *compiler) multipartForm(goPath string, t reflect.Type, off uintptr) (*bodyPlan, error) {
	s, err := c.section(secMultipart, goPath, t, off)
	if err != nil {
		return nil, err
	}
	s.unknown = c.cfg.unknown
	return &bodyPlan{kind: bodyMultipart, off: off, form: s}, nil
}

// formPartFraming is the bytes a derived MaxBody allows for each part of a multipart form beside
// its content: the boundary line (at most 74 bytes, RFC 2046), the Content-Disposition with the
// field's name and a file name (255 bytes is the longest most file systems keep), a Content-Type,
// and the blank line and CRLF around the content, which a browser writes in about 200 bytes. 1 KiB
// leaves a client room for a long file name without making a margin worth attacking: at the 128
// parts of MaxParts it adds 128 KiB, against the MiB of the files it frames.
const formPartFraming = 1 << 10

// formMaxBody settles the MaxBody of a route whose Form holds a file (ADR 0044): the most a valid
// request can be, the MaxSize of each file (times the Items maximum of a list of them),
// Limits.MaxFormBytes when the form has a text field, and formPartFraming for each part MaxParts
// allows. A MaxBody given by the route or a group above it may be larger, never smaller. A file
// type with no MaxSize, or a list of files with no max (a min alone is none), has no bound to add, and the route must
// then be given MaxBody, as an Upload route must.
func (c *compiler) formMaxBody(goPath string, s *textSection) error {
	var total int64
	add := func(n int64) {
		if total > math.MaxInt64-n {
			total = math.MaxInt64
			return
		}
		total += n
	}
	hasText := false
	unbounded := false
	for i := range s.fields {
		f := &s.fields[i]
		spec := f.file
		if spec == nil {
			hasText = true
			continue
		}
		// Checked for each route and not where the field is parsed: the parse is shared between
		// Apps, and MaxBody is the route's.
		if c.cfg.maxBodySet && spec.maxSize > c.cfg.maxBody {
			return refusalf("%s: maxsize is %d bytes, above the route's MaxBody(%d), so a file of that size could never arrive: lower maxsize, or leave MaxBody off the route so it is derived", f.goPath, spec.maxSize, c.cfg.maxBody)
		}
		switch {
		case spec.maxSize == 0:
			if c.cfg.maxBodySet {
				unbounded = true
				continue
			}
			return refusalf("%s is a FormFile with no maxsize, so the most the route may receive cannot be derived from %s: give it validate:\"maxsize=5MiB\" (with accept for the types it takes), or give the route MaxBody", f.goPath, goPath)
		case spec.kind == fileMany && (spec.items == nil || !spec.items.Bounded || spec.items.Max == math.MaxInt):
			if c.cfg.maxBodySet {
				unbounded = true
				continue
			}
			return refusalf("%s is a list of files with no max, so how many files it holds, and the most the route may receive, cannot be derived from %s: state the most it holds with validate:\"max=4\" on the field, or give the route MaxBody", f.goPath, goPath)
		case spec.kind == fileMany:
			if m := int64(spec.items.Max); spec.maxSize > math.MaxInt64/m {
				add(math.MaxInt64)
			} else {
				add(spec.maxSize * m)
			}
		default:
			add(spec.maxSize)
		}
	}
	if hasText {
		add(int64(c.a.limits.MaxFormBytes))
	}
	parts := c.cfg.maxParts
	if parts == 0 {
		parts = engine.DefaultMaxParts
	}
	add(int64(parts) * formPartFraming)
	if !c.cfg.maxBodySet {
		c.cfg.maxBody, c.cfg.maxBodyDerived = total, true
		return nil
	}
	if !unbounded && c.cfg.maxBody < total {
		return refusalf("%s: the route is given MaxBody(%d), but a valid request to this form can be %d bytes (the maxsize of its files, %d bytes of text by Limits.MaxFormBytes when it has a text field, and %d bytes of framing for each of %d parts by MaxParts): leave MaxBody off the route so it is derived, or give at least MaxBody(%d)", goPath, c.cfg.maxBody, total, c.a.limits.MaxFormBytes, formPartFraming, parts, total)
	}
	return nil
}

// badFileShape is the refusal of ADR 0044 for a Form member at goPath whose type t holds a file
// in a shape the framework does not receive: a pointer, a map, an array, an Opt of a list.
func badFileShape(goPath string, t reflect.Type) error {
	msg := goPath + " is a " + strings.ReplaceAll(wire.PublicName(t), "github.com/nevindra/bites.", "bites.") + "; " + fileRefusalTail
	if foreignFileType(t) {
		msg += " " + fileHeaderSentence
	}
	return refusalf("%s", msg)
}

// fileShapeOK reports whether t is a shape a file member may have: a FormFile, an Opt of one or
// a slice of one.
func fileShapeOK(t reflect.Type) bool {
	if pk, elem, _, _ := wire.PresenceOf(t); pk == wire.Optional {
		return isFormFileType(elem)
	}
	return isFormFileType(t) || t.Kind() == reflect.Slice && isFormFileType(t.Elem())
}

// fileField compiles a member of a multipart Form that holds files, or reports ok false for a
// member that is text. A member of a type that cannot hold a file the framework would receive is
// refused with the sentence of ADR 0044, and a struct embedding FormFile with the sentence that
// gives the tags to write.
func (c *compiler) fileField(tf textField, t reflect.Type, off uintptr) (textField, bool, error) {
	bad := func() (textField, bool, error) { return tf, true, badFileShape(tf.goPath, t) }
	pk, elem, vOff, fOff := wire.PresenceOf(t)
	spec := &fileSpec{}
	switch {
	case pk == wire.Optional:
		if !isFormFileType(elem) {
			if holdsFile(elem, map[reflect.Type]bool{}) || foreignFileType(elem) {
				return bad()
			}
			return tf, false, nil
		}
		spec.kind, spec.elem = fileOpt, elem
		spec.flagOff, spec.valOff = off+fOff, off+vOff
	case isFormFileType(t):
		spec.kind, spec.elem = fileOne, t
	case t.Kind() == reflect.Slice && isFormFileType(t.Elem()):
		spec.kind, spec.elem = fileMany, t.Elem()
		spec.elemSz = t.Elem().Size()
		if it := tf.rules.Items; it != nil && it.Bounded {
			spec.items = it
		}
	case foreignFileType(t) || holdsFile(t, map[reflect.Type]bool{}):
		return bad()
	default:
		return tf, false, nil
	}
	if err := refuseWrappedFile(tf.goPath, t); err != nil {
		return tf, true, err
	}
	if err := c.fileRules(tf.goPath, spec, tf.rules.File); err != nil {
		return tf, true, err
	}
	tf.file = spec
	tf.required = spec.kind == fileOne
	tf.typ = t
	if spec.kind == fileMany {
		tf.list = 0 // assigned by the section
		tf.listOff, tf.sliceT, tf.elemSize = off, t, spec.elemSz
	}
	return tf, true, nil
}

// refuseWrappedFile refuses a member whose file type is a struct that embeds FormFile (or an Opt or
// a slice of one), the file types of earlier versions whose rules were methods.
func refuseWrappedFile(goPath string, t reflect.Type) error {
	if k, elem, _, _ := wire.PresenceOf(t); k == wire.Optional {
		t = elem
	} else if t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	if t == formFileType || !isFormFileType(t) {
		return nil
	}
	return refusalf("%s is a %s, a struct that embeds FormFile, which bites no longer reads: a file member is a bites.FormFile (or an Opt or a slice of one) whose rules are its validate tag, as validate:\"accept=image/png image/jpeg,maxsize=5MiB\", in place of the Accept, MaxSize and Dimensions methods", goPath, typeLabel(t))
}

// foreignFileType reports a type another framework uses for a file: a []byte, a
// *multipart.FileHeader, an io.Reader.
func foreignFileType(t reflect.Type) bool {
	if t == bytesType {
		return true
	}
	// A bounded unwrap: type Tree []Tree is its own element however far it is followed.
	for range 8 {
		if t.Kind() != reflect.Pointer && t.Kind() != reflect.Slice {
			break
		}
		t = t.Elem()
	}
	switch {
	case t.PkgPath() == "mime/multipart" && t.Name() == "FileHeader":
		return true
	case t.PkgPath() == "io" && (t.Name() == "Reader" || t.Name() == "ReadCloser" || t.Name() == "ReadSeeker"):
		return true
	}
	return false
}

// fileRules takes the file rules of a member's validate tag (accept, maxsize, width, height), parsed
// by wire.ParseFieldRules, once, at Registration. r is nil for a member with no rule tag, which is
// bounded by the route's MaxBody alone.
func (c *compiler) fileRules(goPath string, spec *fileSpec, r *wire.FileRules) error {
	if r == nil {
		return nil
	}
	for _, e := range r.Accept {
		spec.accept = append(spec.accept, strings.ToLower(strings.TrimSpace(e)))
	}
	if r.MaxSize > 0 {
		spec.maxSize = r.MaxSize
	}
	if r.Width != (wire.PixelRange{}) || r.Height != (wire.PixelRange{}) {
		readable := len(spec.accept) > 0
		for _, e := range spec.accept {
			if e != "image/png" && e != "image/jpeg" && e != "image/gif" {
				readable = false
			}
		}
		if !readable {
			return refusalf("%s: width and height need accept to list only image/png, image/jpeg and image/gif, the formats whose size the standard library reads (image/webp is not among them)", goPath)
		}
		b := pixelBounds{minW: r.Width.Min, maxW: r.Width.Max, minH: r.Height.Min, maxH: r.Height.Max}
		if b.maxW == 0 || b.maxH == 0 {
			return refusalf("%s: an image's width and height are bounded together, as validate:\"width=64-4096,height=64-4096\": a bound left out is a decompression bomb let in", goPath)
		}
		spec.dims = &b
	}
	return nil
}

// pixelBounds is the pixels an image member may have, from its width and height rules.
type pixelBounds struct{ minW, maxW, minH, maxH int }

// SniffedTypes returns every media type FormFile.ContentType and SniffMediaType can name, and so
// every type an accept rule may list (and every major type followed by /*), in a slice of the
// caller's own.
func SniffedTypes() []string { return append([]string(nil), sniff.Types...) }

// SniffMediaType names the media type of the first bytes of r (at most 512 are read) and returns
// a reader that yields all of r again: the bytes read, then the rest. It is what an Upload handler
// uses to check a part before it stores it, with the sniffer a FormFile's accept rule uses; the type is
// one of SniffedTypes.
//
//	typ, whole, err := bites.SniffMediaType(part)
//	if err != nil {
//		return err
//	}
//	if typ != "image/png" {
//		return bites.BadRequest("the file must be a PNG")
//	}
//	_, err = store.Put(ctx, key, whole, storage.PutOptions{})
//
// Only the first 512 bytes are buffered, never the file. A file shorter than that is read whole.
// A read error is returned with the type application/octet-stream and a reader that yields what
// was read before it.
func SniffMediaType(r io.Reader) (string, io.Reader, error) {
	buf := make([]byte, sniff.Window)
	n, err := io.ReadFull(r, buf)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = nil
	}
	buf = buf[:n]
	whole := io.MultiReader(bytes.NewReader(buf), r)
	if err != nil {
		return sniff.Binary, whole, err
	}
	return sniff.Detect(buf), whole, nil
}

// fileReject is a file the content refuses; msg is what the 400 says.
type fileReject struct{ msg string }

func (e *fileReject) Error() string { return e.msg }

// CheckHead is asked about the first bytes of a file as they arrive (engine.FileChecker): it names
// the type and refuses one the accept rule does not list.
func (f *fileSpec) CheckHead(head []byte) (string, error) {
	t := sniff.Detect(head)
	if f.accept == nil {
		return t, nil
	}
	for _, a := range f.accept {
		if sniff.Matches(a, t) {
			return t, nil
		}
	}
	return t, &fileReject{f.acceptMessage(t)}
}

// checkDimensions reads the header of a received image and says what is wrong with its size, or
// "" when it fits. It decodes no pixel.
func (f *fileSpec) checkDimensions(u *engine.UploadFile) string {
	rd, err := u.Open()
	if err != nil {
		return "the image cannot be read"
	}
	defer rd.Close()
	cfg, _, err := image.DecodeConfig(rd)
	if err != nil {
		return "the image header cannot be read: the file is not a valid " + u.Sniffed()
	}
	d := f.dims
	switch {
	case cfg.Width > d.maxW:
		return fmt.Sprintf("the image is %d pixels wide, at most %d are allowed", cfg.Width, d.maxW)
	case cfg.Height > d.maxH:
		return fmt.Sprintf("the image is %d pixels high, at most %d are allowed", cfg.Height, d.maxH)
	case cfg.Width < d.minW:
		return fmt.Sprintf("the image is %d pixels wide, at least %d are required", cfg.Width, d.minW)
	case cfg.Height < d.minH:
		return fmt.Sprintf("the image is %d pixels high, at least %d are required", cfg.Height, d.minH)
	}
	return ""
}

// acceptMessage is the sentence for a file whose content is not allowed: what was allowed and what
// the bytes are.
func (f *fileSpec) acceptMessage(got string) string {
	list := f.accept
	want := list[0]
	if len(list) > 1 {
		want = strings.Join(list[:len(list)-1], ", ") + " or " + list[len(list)-1]
	}
	return "the file must be " + want + ", and its content is " + got
}

// mpRun is one multipart form being decoded.
type mpRun struct {
	textRun
	ex      *engine.Exchange
	m       *engine.Multipart
	cfg     *routeConfig
	a       *App
	text    int                      // bytes of text so far
	fileN   [maxSectionFields]uint16 // files sent under each field, stopping at 65535
	fileSeq int
	over    uint64 // text list fields that received more items than f.items.Max
	badList uint64 // text list fields where at least one item failed to decode
}

// readMultipart reads the whole body as a multipart form and decodes it into the Input. It
// reports false when it has answered (415, 413, or a body that cannot be read).
func (b *bodyPlan) readMultipart(a *App, ex *engine.Exchange, in unsafe.Pointer, st *reqState, cfg *routeConfig) (bool, *reqState) {
	head := ex.Head()
	if !head.Chunked && head.ContentLength == 0 {
		_, st = decodeMultipart(b, a, nil, ex, in, st, cfg)
		return true, st
	}
	var boundary []byte
	var cerr error = mpart.ErrNotMultipart
	for i := range head.Headers {
		if h := &head.Headers[i]; equalFold(h.Name, "content-type") {
			boundary, cerr = mpart.ParseContentType(h.Value)
			break
		}
	}
	if cerr != nil {
		var he *h1.Error
		errors.As(cerr, &he)
		problem(ex, he.Status, he.Reason)
		return false, st
	}
	m, err := ex.OpenMultipart(engine.UploadOptions{
		Boundary: boundary, Max: cfg.maxBody, Timeout: cfg.bodyTimeout, MaxParts: cfg.maxParts,
		InFlight: cfg.inflight, Limit: int64(cfg.maxInFlight),
		Share: &a.uploadMem, ShareMax: a.limits.UploadMemory, MemRequest: uploadRequestMemory, Dir: a.limits.UploadDir,
	})
	if err != nil {
		a.answerUploadOpenError(ex, err)
		return false, st
	}
	return decodeMultipart(b, a, m, ex, in, st, cfg)
}

// uploadRequestMemory is the file bytes one request may keep in memory (ADR 0044): a judgement,
// not a measurement of any workload.
const uploadRequestMemory = 256 << 10

// decodeMultipart reads the parts of m and fills the Input. It is a function of its own, never
// inlined, for the reason the other sections' decoders are.
//
//go:noinline
func decodeMultipart(b *bodyPlan, a *App, m *engine.Multipart, ex *engine.Exchange, in unsafe.Pointer, st *reqState, cfg *routeConfig) (bool, *reqState) {
	s := b.form
	r := mpRun{ex: ex, m: m, cfg: cfg, a: a}
	r.textRun = textRun{sec: s, base: unsafe.Add(in, s.off), slab: ex.Slab(), st: st, phase: 1}
	if m != nil && !r.parts() {
		return false, r.st
	}
	r.finishMP()
	return true, r.st
}

// fail answers a part the framework cannot read. It returns false for the caller to return.
func (r *mpRun) fail(err error) bool {
	var he *h1.Error
	if errors.As(err, &he) {
		problem(r.ex, he.Status, he.Reason)
	} else {
		problem(r.ex, 400, "")
	}
	return false
}

// tooLarge answers a 413 that names the field.
func (r *mpRun) tooLarge(loc, msg string) bool {
	addError(r.errList(), loc, msg)
	invalidInputAs(r.ex, 413, r.errList())
	return false
}

func (r *mpRun) parts() bool {
	s := r.sec
	lim := &r.a.limits
	for {
		h, err := r.m.Next()
		if err == io.EOF {
			return true
		}
		if err != nil {
			return r.fail(err)
		}
		idx, ok := s.lookup(h.Name)
		if !ok {
			if !s.unknown && !full(r.errList()) {
				addError(r.errList(), "form."+clipKey(string(h.Name)), msgUnknownField)
			}
			continue
		}
		f := &s.fields[idx]
		if f.file == nil {
			if h.HasFileName {
				addError(r.errList(), f.loc, msgTextSentAsFile)
				r.seen |= 1 << idx
				continue
			}
			room := min(lim.MaxFieldBytes, lim.MaxFormBytes-r.text)
			text, err := r.m.ReadText(h.Gen, max(room, 0), r.slab)
			if err != nil {
				if err == engine.ErrPartTooLarge {
					if room < lim.MaxFieldBytes {
						return r.tooLarge(f.loc, "all the text of the request is over "+strconv.Itoa(lim.MaxFormBytes)+" bytes")
					}
					return r.tooLarge(f.loc, "the field is over "+strconv.Itoa(lim.MaxFieldBytes)+" bytes")
				}
				return r.fail(err)
			}
			r.text += len(text)
			r.storeText(idx, text)
			continue
		}
		spec := f.file
		if !h.HasFileName {
			addError(r.errList(), f.loc, msgFileNeedsName)
			r.seen |= 1 << idx
			continue
		}
		if r.fileN[idx] < math.MaxUint16 {
			r.fileN[idx]++
		}
		if spec.kind != fileMany && r.fileN[idx] > 1 {
			continue
		}
		if spec.items != nil && int(r.fileN[idx]) > spec.items.Max {
			// Counted for the 400 that finishMP writes, never received.
			continue
		}
		bound := r.cfg.maxBody
		if spec.maxSize > 0 {
			bound = spec.maxSize
		}
		// The header's slices are views of the parser's window, which reading the file's bytes
		// overwrites (PartInfo): the name and type are copied before ReceiveFile, never after.
		var arr [256]byte
		nb := append(append(arr[:0], h.FileName...), h.ContentType...)
		str := r.slab.Copy(nb)
		u, err := r.m.ReceiveFile(h.Gen, bound, spec)
		if err != nil {
			if err == engine.ErrPartTooLarge {
				return r.tooLarge(f.loc, "the file is over "+strconv.FormatInt(bound, 10)+" bytes")
			}
			var rej *fileReject
			if errors.As(err, &rej) {
				addError(r.errList(), f.loc, rej.msg)
				r.seen |= 1 << idx
				continue
			}
			return r.fail(err)
		}
		if spec.dims != nil {
			if msg := spec.checkDimensions(u); msg != "" {
				addError(r.errList(), f.loc, msg)
				r.seen |= 1 << idx
				continue
			}
		}
		r.storeFile(idx, FormFile{FileName: str[:len(h.FileName)], DeclaredType: str[len(h.FileName):], ContentType: u.Sniffed(), Size: u.Size(), f: u})
	}
}

// storeText hands one text value to its field, as a Form's field takes it.
func (r *mpRun) storeText(idx int, s string) {
	f := &r.sec.fields[idx]
	bit := uint64(1) << idx
	// A part's text is UTF-8, as any form value is; a refused element still counts to its list.
	valid := utf8.ValidString(s)
	if f.list < 0 {
		if r.seen&bit != 0 {
			if r.dup&bit == 0 {
				r.dup |= bit
				addError(r.errList(), f.loc, msgRepeated)
			}
			return
		}
		r.seen |= bit
		if !valid {
			addRule(r.errList(), f.loc, msgUTF8, wire.RuleType, 0, 0)
		} else if err := f.dec(unsafe.Add(r.base, f.off), s); err != nil {
			addText(r.errList(), f.loc, err)
		}
		return
	}
	v := reflect.NewAt(f.sliceT, unsafe.Add(r.base, f.listOff)).Elem()
	n := v.Len()
	r.seen |= bit
	if f.items != nil && n >= f.items.Max {
		r.over |= bit
		return
	}
	v.Grow(1)
	v.SetLen(n + 1)
	if n == 0 && f.hasFlag {
		*(*bool)(unsafe.Add(r.base, f.flagOff)) = true
	}
	if !valid {
		r.badList |= bit
		addRule(r.errList(), f.loc, msgUTF8, wire.RuleType, 0, 0)
	} else if err := f.dec(unsafe.Add(v.UnsafePointer(), uintptr(n)*f.elemSize), s); err != nil {
		r.badList |= bit
		addText(r.errList(), f.loc+"["+strconv.Itoa(n)+"]", err)
	}
}

// storeFile puts one received file in its field.
func (r *mpRun) storeFile(idx int, ff FormFile) {
	f := &r.sec.fields[idx]
	spec := f.file
	r.seen |= uint64(1) << idx
	switch spec.kind {
	case fileMany:
		v := reflect.NewAt(f.sliceT, unsafe.Add(r.base, f.listOff)).Elem()
		n := v.Len()
		v.Grow(1)
		v.SetLen(n + 1)
		*(*FormFile)(unsafe.Add(v.UnsafePointer(), uintptr(n)*f.elemSize)) = ff
	case fileOpt:
		*(*FormFile)(unsafe.Add(r.base, spec.valOff)) = ff
		*(*bool)(unsafe.Add(r.base, spec.flagOff)) = true
	default:
		*(*FormFile)(unsafe.Add(r.base, f.off)) = ff
	}
}

// finishMP reports what the form lacked or held wrongly: a file field sent twice to a single
// file, the length of a list, and the required fields with none.
func (r *mpRun) finishMP() {
	for i := range r.sec.fields {
		f := &r.sec.fields[i]
		if f.file != nil {
			if f.file.kind != fileMany && r.fileN[i] > 1 {
				addError(r.errList(), f.loc, fmt.Sprintf("expected one file, got %d", r.fileN[i]))
				r.seen |= 1 << i
			}
			if it := f.file.items; it != nil && r.fileN[i] > 0 && !it.OK(int(r.fileN[i])) {
				addRule(r.errList(), f.loc, it.Message, wire.RuleItems, int64(it.Min), int64(it.Max))
			}
			continue
		}
		if f.list >= 0 && f.items != nil && r.seen&(1<<i) != 0 {
			v := reflect.NewAt(f.sliceT, unsafe.Add(r.base, f.listOff)).Elem()
			n := v.Len()
			if r.over&(1<<i) != 0 || !f.items.OK(n) {
				addRule(r.errList(), f.loc, f.items.Message, wire.RuleItems, int64(f.items.Min), int64(f.items.Max))
			} else if f.items.Dup != nil && n > 1 && r.badList&(1<<i) == 0 {
				if dup := f.items.Dup(v.UnsafePointer(), n); dup >= 0 {
					addRule(r.errList(), f.loc+"["+strconv.Itoa(dup)+"]", wire.UniqueMessage, wire.RuleUnique, 0, 0)
				}
			}
		}
	}
	r.textRun.finish()
}

func init() {
	testcodec.Form = func(app any, v any) ([][2]string, []string, bool, error) { return app.(*App).formPairs(v) }
}

// formPairs writes v, the value of a Form section, as a client of the app sends it, for bitetest:
// the section is compiled as a route's is, and each text field written as Route.URL writes a
// query parameter.
func (a *App) formPairs(v any) (pairs [][2]string, files []string, multipart bool, err error) {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() || rv.Kind() != reflect.Struct {
		return nil, nil, false, fmt.Errorf("a Form is a struct whose fields are the form fields, not %T", v)
	}
	t := rv.Type()
	c := &compiler{a: a, method: "POST", inName: typeLabel(t), cfg: routeConfig{maxBody: math.MaxInt64, maxBodySet: true}}
	multipart = formHoldsFile(t)
	kind := secForm
	if multipart {
		kind = secMultipart
	}
	s, err := c.section(kind, typeLabel(t), t, 0)
	if err != nil {
		return nil, nil, false, err
	}
	p := reflect.New(t)
	p.Elem().Set(rv)
	for i := range s.fields {
		f := &s.fields[i]
		if f.file != nil {
			files = append(files, f.wire)
			continue
		}
		q := url.Values{}
		if err := appendQuery(q, f, f.ft, unsafe.Add(p.UnsafePointer(), f.off)); err != nil {
			return nil, nil, false, fmt.Errorf("%s %v", f.goPath, err)
		}
		for _, k := range slices.Sorted(maps.Keys(q)) {
			for _, val := range q[k] {
				pairs = append(pairs, [2]string{k, val})
			}
		}
	}
	return pairs, files, multipart, nil
}

// maxEchoedKey bounds a client-supplied field name echoed in a location (ADR 0012).
const maxEchoedKey = 64

const (
	msgUnknownField = "unknown field"
	msgUnknownQuery = "unknown query parameter"
	msgFormType     = "the body must be sent as application/x-www-form-urlencoded"
	msgFormNotMP    = "the body must be sent as application/x-www-form-urlencoded: this form has no file field, so it is not read as multipart/form-data"
	msgFormFields   = "request body has too many fields"
)

// formSection compiles the Form section of an Input (ADR 0044). t is a struct whose fields are
// the form's fields, decoded exactly like a Query section's (ADR 0042). A Form that holds a file
// field is read as multipart/form-data (multipart.go); one that holds none is read as
// application/x-www-form-urlencoded only, so that its body is read whole like a JSON body, with
// Decompress and Idempotency, and a multipart body sent to it is a 415 that says so.
func (c *compiler) formSection(goPath string, t reflect.Type, off uintptr) (*bodyPlan, error) {
	if t.Kind() == reflect.Pointer {
		return nil, refusalf("%s is a pointer; a section is a struct taken by value, and a pointer cannot say whether nil meant absent or null", goPath)
	}
	if k, _, _, _ := wire.PresenceOf(t); k != wire.None || t.Kind() != reflect.Struct {
		return nil, refusalf("%s is %s; a Form is a struct whose fields are the form fields, and a field that may be missing is an Opt inside it", goPath, typeLabel(t))
	}
	if formHoldsFile(t) {
		return c.multipartForm(goPath, t, off)
	}
	s, err := c.section(secForm, goPath, t, off)
	if err != nil {
		return nil, err
	}
	s.unknown = c.cfg.unknown
	return &bodyPlan{kind: bodyForm, off: off, form: s}, nil
}

// readForm reads and decodes a urlencoded Form body. It answers 415 for another media type, 413 for a body
// over the limit or a form with more than maxFields fields, and collects every field error.
// It reports false when it has already answered.
func (b *bodyPlan) readForm(ex *engine.Exchange, in unsafe.Pointer, st *reqState, cfg *routeConfig, maxFields int) (bool, *reqState) {
	head := ex.Head()
	if head.Chunked || head.ContentLength > 0 {
		if msg := formContentType(head); msg != "" {
			problem(ex, 415, msg)
			return false, st
		}
	}
	body, err := ex.ReadBody(cfg.maxBody, cfg.bodyTimeout)
	if err != nil {
		var he *h1.Error
		if errors.As(err, &he) {
			problem(ex, he.Status, he.Reason)
		} else {
			problem(ex, 400, "")
		}
		return false, st
	}
	body, ok := decoded(ex, body, cfg)
	if !ok {
		return false, st
	}
	// Counted before anything is decoded, so a body of a million '&' costs one scan. n separators
	// bound n+1 fields, so the form is over the limit when the separators reach it.
	if maxFields > 0 && bytes.Count(body, ampersand) >= maxFields {
		problem(ex, 413, msgFormFields)
		return false, st
	}
	st = decodeForm(b.form, body, in, ex.Slab(), st)
	return true, st
}

var ampersand = []byte{'&'}

//go:noinline
func decodeForm(s *textSection, body []byte, in unsafe.Pointer, slab *wire.Slab, st *reqState) *reqState {
	r := textRun{sec: s, base: unsafe.Add(in, s.off), slab: slab, st: st}
	for r.phase = 0; r.phase < 2; r.phase++ {
		if r.phase == 0 && s.lists == 0 {
			continue
		}
		wire.EachQuery(body, r.formPair)
	}
	r.finish()
	return r.st
}

// formPair looks up one key and hands its value to the field. A key the type does not have is an
// error naming it, unless the route accepts unknown members (ADR 0015); it is reported in the
// second pass only, so that a list's count pass does not report it twice.
func (r *textRun) formPair(key, value []byte) bool {
	var idx int
	var ok bool
	var name string
	if bytes.IndexByte(key, '%') < 0 && bytes.IndexByte(key, '+') < 0 {
		if idx, ok = r.sec.lookup(key); !ok && r.phase == 1 {
			name = string(key)
		}
	} else if k, err := r.slab.Unescape(key, true); err == nil {
		idx, ok = r.sec.lookup(unsafe.Slice(unsafe.StringData(k), len(k)))
		name = k
	} else {
		if r.phase == 1 {
			addError(r.errList(), "form", msgEscape)
		}
		return true
	}
	switch {
	case ok:
		r.offer(idx, value)
	case r.phase == 1 && !r.sec.unknown:
		if full(r.errList()) {
			return false
		}
		addError(r.errList(), "form."+clipKey(name), msgUnknownField)
	}
	return true
}

// clipKey cuts a client-supplied name to 64 bytes on a rune boundary.
func clipKey(n string) string {
	if len(n) <= maxEchoedKey {
		return n
	}
	i := maxEchoedKey
	for i > 0 && n[i]&0xC0 == 0x80 {
		i--
	}
	return n[:i]
}

// formContentType checks application/x-www-form-urlencoded and optional UTF-8 charset parameter.
func formContentType(head *h1.Request) string {
	v, params, _ := bytes.Cut(head.ContentType, []byte{';'})
	if !equalFold(bytes.TrimSpace(v), "application/x-www-form-urlencoded") {
		if isMultipartContentType(head) {
			return msgFormNotMP
		}
		return msgFormType
	}
	return charsetRefusal(params)
}

// isMultipartContentType reports whether the body is declared multipart/form-data, for the 415 of
// a form with no file field. It runs on the error path only.
func isMultipartContentType(head *h1.Request) bool {
	for i := range head.Headers {
		h := &head.Headers[i]
		if equalFold(h.Name, "content-type") {
			v, _, _ := bytes.Cut(h.Value, []byte{';'})
			return equalFold(bytes.TrimSpace(v), "multipart/form-data")
		}
	}
	return false
}

// maxListedKeys is how many declared query keys the message of an unknown one lists.
const maxListedKeys = 8

// unknownQueryMessage is the sentence for a query key the section does not name: the plain
// sentence, then the declared key nearest to it when one is close, then the keys the route takes
// (ADR 0042). It runs on the error path only, so the strings it builds cost the success path
// nothing. Only names the route declares are written, and the route's middleware has already run
// by the time a query is decoded, so a client the route's sign-in refuses never sees them.
func (s *textSection) unknownQueryMessage(key string) string {
	if len(s.keys) == 0 {
		return msgUnknownQuery + "; this route takes no query parameters"
	}
	var b strings.Builder
	b.WriteString(msgUnknownQuery)
	if near, ok := nearestKey(key, s.keys, s.folded); ok {
		b.WriteString(`; did you mean "`)
		b.WriteString(near)
		if s.fields[s.byName[near]].mapT != nil {
			b.WriteString("[key]")
		}
		b.WriteString(`"?`)
	}
	b.WriteString("; this route takes ")
	for i, k := range s.keys {
		if i == maxListedKeys {
			b.WriteString(", and ")
			b.WriteString(strconv.Itoa(len(s.keys) - maxListedKeys))
			b.WriteString(" more")
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(k)
		if s.fields[i].mapT != nil {
			b.WriteString("[key]")
		}
	}
	return b.String()
}

// nearestKey is the declared key closest to key, if one is close enough to be a misspelling and
// not another parameter. Case, '_' and '-' are not differences (userId, user_id and user-id are
// one name), and past that a key is near when an edit distance of one (two for a name of eight
// bytes or more, three for sixteen or more) turns one into the other, a swap of two neighbours
// counting as one edit. folded is declared, each through foldKey. A tie goes to the key declared first. A declared key that is the sent
// key with its separators removed is always near, however long.
func nearestKey(key string, declared, folded []string) (string, bool) {
	k := foldKey(key)
	best, bestD := "", 1<<30
	for i, dk := range folded {
		dist := wire.EditDistance(k, dk)
		longer := max(len(k), len(dk))
		limit := 1 + longer/8
		if dist <= limit && dist < bestD {
			best, bestD = declared[i], dist
		}
	}
	return best, bestD != 1<<30
}

// foldKey lower-cases a key and drops '_' and '-'.
func foldKey(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '_' || c == '-':
		case 'A' <= c && c <= 'Z':
			b.WriteByte(c + 'a' - 'A')
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
