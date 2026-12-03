package bites

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // image.DecodeConfig reads the size of a GIF, a JPEG and a PNG (Dimensions)
	_ "image/jpeg" // see above
	_ "image/png"  // see above
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/mpart"
	"github.com/nevindra/bites/internal/sniff"
	"github.com/nevindra/bites/internal/wire"
)

// FormFile is one file received in a multipart form: the type of a file field of an Input's Form
// section, or the type a named struct embeds when the field must say what it accepts. A Form that
// holds a file field is read as multipart/form-data, and its text fields are decoded exactly like
// a urlencoded Form's (ADR 0042, ADR 0044); a file field is a FormFile, an Opt of one, or a slice
// of one:
//
//	type NewListing struct {
//		Form struct {
//			Title   bites.NonEmpty
//			Cover   Photo            // exactly one file, required
//			Gallery Photos           // zero or more files under one name: []Photo with Items
//			Floor   bites.Opt[Photo] // at most one file
//		}
//	}
//
// The route's MaxBody is derived at Registration from the form: the MaxSize of every file (times
// the Items maximum of a list of files), Limits.MaxFormBytes for its text, and 1 KiB of framing
// for each of its MaxParts parts; the start-up log states the number. A MaxBody given to the route
// or a group above it that is smaller is refused, naming the derived number. A file type with no
// MaxSize, or a list of files whose type has no Items, leaves nothing to derive from, so such a
// route must be given MaxBody. Choose Upload instead when the handler must see the bytes while
// they arrive (a file larger than it can keep, a signature checked on the way); choose a Form when
// it wants the fields and the files together as values. A mistake is located as body.title, a list
// element as body.tags[1], a file as body.cover.
//
// Three methods on a file type state what a file must be, and each is checked on the file's content, never on the file name or
// the media type the client sent, which are data and can lie:
//
//   - Accept() []string lists the media types the content may be (image/png, image/*). The first
//     bytes are sniffed; an entry bites cannot tell apart is refused at Registration
//     (SniffedTypes lists the ones it can).
//
//   - MaxSize() int64 is the most bytes of the file.
//
//   - Dimensions() Dimensions bounds the pixels of an image (PNG, JPEG or GIF).
//
//     type Photo struct{ bites.FormFile }
//
//     func (Photo) Accept() []string { return []string{"image/png", "image/jpeg"} }
//     func (Photo) MaxSize() int64   { return 5 << 20 }
//     func (Photo) Dimensions() bites.Dimensions {
//     return bites.Dimensions{MaxWidth: 4096, MaxHeight: 4096, MinWidth: 64, MinHeight: 64}
//     }
//
// A file that breaks a rule is a 400 at its field (body.cover) saying what was found; one over
// MaxSize is a 413. A file whose content is not allowed stops being read after its first 32 KiB,
// so a 2 GiB file of the wrong type costs 32 KiB. A bare FormFile accepts any type and is bounded
// by the route's MaxBody, which the route must then be given.
//
// A FormFile is valid only while the handler runs. Once it has returned, Open and every reader
// from it fail with ErrUploadClosed, whether the file lives in memory or on disk, so a goroutine
// that kept one fails the same way for a small file and a large one; a handler that wants the
// file after it returns copies it first. The zero FormFile (an Opt that was not sent) has no
// file: its Open fails.
type FormFile struct {
	// Name is the form field the file was sent under, as the Input names it.
	Name string
	// FileName is the file name the client sent, as data: never a path, and never opened by the
	// framework (see Part).
	FileName string
	// ContentType is the media type the client declared for the part, as data. It is never
	// checked: use Sniffed for what the file is.
	ContentType string
	// Sniffed is the media type of the file's first bytes, one of SniffedTypes: image/png for a
	// PNG whatever the client declared. It is application/octet-stream for bytes no signature
	// matches and for an empty file, and text/plain for bytes with no binary byte (a CSV, JSON,
	// HTML or SVG file). It is empty only on the zero FormFile.
	Sniffed string
	// Size is the bytes actually received, not the bytes declared.
	Size int64
	f    *engine.UploadFile
}

var errNoFile = errors.New("bites: FormFile.Open on a FormFile that holds no file; an Opt[FormFile] that was not sent is the zero value")

// Open returns an independent reader over the file each time it is called. The reader is valid
// while the handler runs; after that its Read returns ErrUploadClosed.
func (f FormFile) Open() (io.ReadSeekCloser, error) {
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
	items   *wire.Items  // a list of files: its type's Items bound, nil when it has none
	dims    *Dimensions  // pixel bounds of an image; nil when the type does not say
	flagOff uintptr      // Opt: where the presence flag is, relative to the section
	valOff  uintptr      // Opt: where the file is, relative to the section
	elemSz  uintptr
}

// isFormFileType reports whether t is FormFile or a struct that embeds one.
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

// firstFile returns the Go path of the first file field inside t, or "".
func firstFile(path string, t reflect.Type, seen map[reflect.Type]bool) string {
	if isFormFileType(t) {
		return path
	}
	if seen[t] {
		return ""
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return firstFile(path, t.Elem(), seen)
	case reflect.Map:
		return firstFile(path, t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			if p := firstFile(path+"."+f.Name, f.Type, seen); p != "" {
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
	if err := c.formMaxBody(goPath, s); err != nil {
		return nil, err
	}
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
// type with no MaxSize, or a list of files with no Items, has no bound to add, and the route must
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
	for i := range s.fields {
		f := &s.fields[i]
		spec := f.file
		if spec == nil {
			hasText = true
			continue
		}
		switch {
		case spec.maxSize == 0:
			if c.cfg.maxBodySet {
				return nil
			}
			if spec.elem == formFileType {
				return refusalf("%s is a bare FormFile, which has no MaxSize, so the most the route may receive cannot be derived from %s: make it a type that embeds FormFile with a method MaxSize() int64, or give the route or its group MaxBody", f.goPath, goPath)
			}
			return refusalf("%s is a %s, which has no MaxSize, so the most the route may receive cannot be derived from %s: give %s a method MaxSize() int64, or give the route or its group MaxBody", f.goPath, typeLabel(spec.elem), goPath, typeLabel(spec.elem))
		case spec.kind == fileMany && spec.items == nil:
			if c.cfg.maxBodySet {
				return nil
			}
			return refusalf("%s is a list of files with no Items method, so how many files it holds, and the most the route may receive, cannot be derived from %s: make it a named slice type with a method Items() (min, max int), or give the route or its group MaxBody", f.goPath, goPath)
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
	if c.cfg.maxBody < total {
		return refusalf("%s: the route is given MaxBody(%d), but a valid request to this form can be %d bytes (the MaxSize of its files, %d bytes of text by Limits.MaxFormBytes when it has a text field, and %d bytes of framing for each of %d parts by MaxParts): leave MaxBody off the route so it is derived, or give at least MaxBody(%d)", goPath, c.cfg.maxBody, total, c.a.limits.MaxFormBytes, formPartFraming, parts, total)
	}
	return nil
}

// fileField compiles a field of a multipart Form section that holds files, or reports ok false for a
// field that is text. A field of a type that cannot hold a file the framework would receive is
// refused with the sentence of ADR 0044.
func (c *compiler) fileField(tf textField, t reflect.Type, off uintptr) (textField, bool, error) {
	bad := func() (textField, bool, error) {
		msg := tf.goPath + " is a " + strings.ReplaceAll(wire.PublicName(t), "github.com/nevindra/bites.", "bites.") + "; " + fileRefusalTail
		if foreignFileType(t) {
			msg += " " + fileHeaderSentence
		}
		return tf, true, refusalf("%s", msg)
	}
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
		it, has, err := wire.ItemsOf(t)
		if err != nil {
			return tf, true, refusalf("%s: %v", tf.goPath, err)
		}
		if has && it.Bounded {
			spec.items = &it
		}
	case foreignFileType(t) || holdsFile(t, map[reflect.Type]bool{}):
		return bad()
	default:
		return tf, false, nil
	}
	if spec.elem != formFileType {
		if spec.elem.NumField() != 1 {
			return tf, true, refusalf("%s is a %s with fields besides the embedded FormFile; a file type is a FormFile or a struct whose only field is an embedded FormFile", tf.goPath, typeLabel(spec.elem))
		}
	}
	if err := c.fileRules(tf.goPath, spec); err != nil {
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

// foreignFileType reports a type another framework uses for a file: a []byte, a
// *multipart.FileHeader, an io.Reader.
func foreignFileType(t reflect.Type) bool {
	if t == bytesType {
		return true
	}
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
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

// fileRules reads Accept and MaxSize of a file type, once, at Registration.
func (c *compiler) fileRules(goPath string, spec *fileSpec) error {
	z := reflect.New(spec.elem)
	name := typeLabel(spec.elem)
	if m := z.MethodByName("Accept"); m.IsValid() {
		a, ok := z.Interface().(interface{ Accept() []string })
		if !ok {
			return refusalf("%s: %s.Accept is %s; it must be func() []string, the media types the file may have", goPath, name, m.Type())
		}
		list := a.Accept()
		if len(list) == 0 {
			return refusalf("%s: %s.Accept returns an empty list; an entry is a media type such as image/png or image/*", goPath, name)
		}
		for _, e := range list {
			typ, sub, ok := strings.Cut(strings.ToLower(strings.TrimSpace(e)), "/")
			if !ok || typ == "" || sub == "" || strings.ContainsAny(typ+sub, " ;,") || typ == "*" || strings.Contains(typ, "*") || (strings.Contains(sub, "*") && sub != "*") {
				return refusalf("%s: %s.Accept returns %q; an entry is a media type such as image/png or image/*", goPath, name, e)
			}
			if (sub == "*" && !sniff.KnownMajor(typ)) || (sub != "*" && !sniff.Known(typ+"/"+sub)) {
				return refusalf("%s: %s.Accept returns %q; the content of a file is checked, and bites can tell only %s: list one of those (text/plain is any text, such as CSV, JSON or HTML, so check the rest in Validate)", goPath, name, e, strings.Join(sniff.Types, ", "))
			}
			spec.accept = append(spec.accept, typ+"/"+sub)
		}
	}
	if m := z.MethodByName("MaxSize"); m.IsValid() {
		a, ok := z.Interface().(interface{ MaxSize() int64 })
		if !ok {
			return refusalf("%s: %s.MaxSize is %s; it must be func() int64, the most bytes of the file", goPath, name, m.Type())
		}
		n := a.MaxSize()
		if n < 1 || (c.cfg.maxBodySet && n > c.cfg.maxBody) {
			return refusalf("%s: %s.MaxSize returns %d; it is the most bytes of the file, and at most MaxBody", goPath, name, n)
		}
		spec.maxSize = n
	}
	if m := z.MethodByName("Dimensions"); m.IsValid() {
		a, ok := z.Interface().(interface{ Dimensions() Dimensions })
		if !ok {
			return refusalf("%s: %s.Dimensions is %s; it must be func() bites.Dimensions, the pixels an image may have", goPath, name, m.Type())
		}
		d := a.Dimensions()
		if d.MaxWidth < 1 || d.MaxHeight < 1 {
			return refusalf("%s: %s.Dimensions returns MaxWidth %d and MaxHeight %d; both are the most pixels an image may have, and both are needed because a small file can declare a huge image (a decompression bomb)", goPath, name, d.MaxWidth, d.MaxHeight)
		}
		if d.MinWidth < 0 || d.MinHeight < 0 || d.MinWidth > d.MaxWidth || d.MinHeight > d.MaxHeight {
			return refusalf("%s: %s.Dimensions returns MinWidth %d, MinHeight %d, MaxWidth %d and MaxHeight %d; a minimum is zero or more and at most its maximum", goPath, name, d.MinWidth, d.MinHeight, d.MaxWidth, d.MaxHeight)
		}
		readable := len(spec.accept) > 0
		for _, e := range spec.accept {
			if e != "image/png" && e != "image/jpeg" && e != "image/gif" {
				readable = false
			}
		}
		if !readable {
			return refusalf("%s: %s.Dimensions needs %s.Accept to list only image/png, image/jpeg and image/gif, the formats whose size the standard library reads (image/webp is not among them)", goPath, name, name)
		}
		spec.dims = &d
	}
	return nil
}

// Dimensions bounds the pixels of an image in a file field: it is what the method
// Dimensions() Dimensions of a file type returns (see FormFile). Only the image's header is read
// for its size, never a pixel, so a small file that declares a huge image (a decompression bomb)
// is refused before anything is allocated for it.
//
// MaxWidth and MaxHeight are required and at least 1: a bound left out is a bomb let in.
// MinWidth and MinHeight are zero or more, zero being no minimum, and at most their maximum.
// Dimensions needs Accept to list only image/png, image/jpeg and image/gif.
type Dimensions struct {
	// MaxWidth is the most pixels across. Required, at least 1.
	MaxWidth int
	// MaxHeight is the most pixels down. Required, at least 1.
	MaxHeight int
	// MinWidth is the fewest pixels across; zero is no minimum.
	MinWidth int
	// MinHeight is the fewest pixels down; zero is no minimum.
	MinHeight int
}

// SniffedTypes returns every media type FormFile.Sniffed and SniffMediaType can name, and so every
// type an Accept may list (and every major type followed by /*), in a slice of the caller's own.
func SniffedTypes() []string { return append([]string(nil), sniff.Types...) }

// SniffMediaType names the media type of the first bytes of r (at most 512 are read) and returns
// a reader that yields all of r again: the bytes read, then the rest. It is what an Upload handler
// uses to check a part before it stores it, with the sniffer a FormFile's Accept uses; the type is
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
// the type and refuses one Accept does not list.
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
	case cfg.Width > d.MaxWidth:
		return fmt.Sprintf("the image is %d pixels wide, at most %d are allowed", cfg.Width, d.MaxWidth)
	case cfg.Height > d.MaxHeight:
		return fmt.Sprintf("the image is %d pixels high, at most %d are allowed", cfg.Height, d.MaxHeight)
	case cfg.Width < d.MinWidth:
		return fmt.Sprintf("the image is %d pixels wide, at least %d are required", cfg.Width, d.MinWidth)
	case cfg.Height < d.MinHeight:
		return fmt.Sprintf("the image is %d pixels high, at least %d are required", cfg.Height, d.MinHeight)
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
}

// readMultipart reads the whole body as a multipart form and decodes it into the Input. It
// reports false when it has answered (415, 413, or a body that cannot be read).
func (b *bodyPlan) readMultipart(a *App, ex *engine.Exchange, in unsafe.Pointer, errs *jsoncodec.Errors, cfg *routeConfig) bool {
	head := ex.Head()
	if !head.Chunked && head.ContentLength == 0 {
		decodeMultipart(b, a, nil, ex, in, errs, cfg)
		return true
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
		return false
	}
	m, err := ex.OpenMultipart(engine.UploadOptions{
		Boundary: boundary, Max: cfg.maxBody, Timeout: cfg.bodyTimeout, MaxParts: cfg.maxParts,
		InFlight: cfg.inflight, Limit: int64(cfg.maxInFlight),
		Share: &a.uploadMem, ShareMax: a.limits.UploadMemory, MemRequest: uploadRequestMemory, Dir: a.limits.UploadDir,
	})
	if err != nil {
		var he *h1.Error
		if errors.As(err, &he) {
			r := problem(ex, he.Status, he.Reason)
			if he == engine.ErrUploadBusy {
				r.Header("Retry-After", "5")
			}
		} else {
			problem(ex, 400, "")
		}
		return false
	}
	return decodeMultipart(b, a, m, ex, in, errs, cfg)
}

// uploadRequestMemory is the file bytes one request may keep in memory (ADR 0044): a judgement,
// not a measurement of any workload.
const uploadRequestMemory = 256 << 10

// decodeMultipart reads the parts of m and fills the Input. It is a function of its own, never
// inlined, for the reason the other sections' decoders are.
//
//go:noinline
func decodeMultipart(b *bodyPlan, a *App, m *engine.Multipart, ex *engine.Exchange, in unsafe.Pointer, errs *jsoncodec.Errors, cfg *routeConfig) bool {
	s := b.form
	r := mpRun{ex: ex, m: m, cfg: cfg, a: a}
	r.textRun = textRun{sec: s, base: unsafe.Add(in, s.off), slab: ex.Slab(), errs: errs, phase: 1}
	if m != nil && !r.parts() {
		return false
	}
	r.finishMP()
	return true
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
	addError(r.errs, loc, msg)
	invalidInputAs(r.ex, 413, r.errs)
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
			if !s.unknown {
				addError(r.errs, "body."+clipKey(string(h.Name)), msgUnknownField)
			}
			continue
		}
		f := &s.fields[idx]
		if f.file == nil {
			if h.HasFileName {
				addError(r.errs, f.loc, msgTextSentAsFile)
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
			addError(r.errs, f.loc, msgFileNeedsName)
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
				addError(r.errs, f.loc, rej.msg)
				r.seen |= 1 << idx
				continue
			}
			return r.fail(err)
		}
		if spec.dims != nil {
			if msg := spec.checkDimensions(u); msg != "" {
				addError(r.errs, f.loc, msg)
				r.seen |= 1 << idx
				continue
			}
		}
		r.storeFile(idx, FormFile{Name: f.wire, FileName: str[:len(h.FileName)], ContentType: str[len(h.FileName):], Sniffed: u.Sniffed(), Size: u.Size(), f: u})
	}
}

// storeText hands one text value to its field, as a Form's field takes it.
func (r *mpRun) storeText(idx int, s string) {
	f := &r.sec.fields[idx]
	bit := uint64(1) << idx
	if f.list < 0 {
		if r.seen&bit != 0 {
			if r.dup&bit == 0 {
				r.dup |= bit
				addError(r.errs, f.loc, msgRepeated)
			}
			return
		}
		r.seen |= bit
		if err := f.dec(unsafe.Add(r.base, f.off), s); err != nil {
			addText(r.errs, f.loc, err)
		}
		return
	}
	v := reflect.NewAt(f.sliceT, unsafe.Add(r.base, f.listOff)).Elem()
	n := v.Len()
	v.Grow(1)
	v.SetLen(n + 1)
	if n == 0 && f.hasFlag {
		*(*bool)(unsafe.Add(r.base, f.flagOff)) = true
	}
	r.seen |= bit
	if err := f.dec(unsafe.Add(v.UnsafePointer(), uintptr(n)*f.elemSize), s); err != nil {
		addText(r.errs, f.loc+"["+strconv.Itoa(n)+"]", err)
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
				addError(r.errs, f.loc, fmt.Sprintf("expected one file, got %d", r.fileN[i]))
				r.seen |= 1 << i
			}
			if it := f.file.items; it != nil && r.fileN[i] > 0 && !it.OK(int(r.fileN[i])) {
				addRule(r.errs, f.loc, it.Message, wire.RuleItems, int64(it.Min), int64(it.Max))
			}
			continue
		}
		if f.list >= 0 && f.items != nil && r.seen&(1<<i) != 0 {
			n := reflect.NewAt(f.sliceT, unsafe.Add(r.base, f.listOff)).Elem().Len()
			if !f.items.OK(n) {
				addRule(r.errs, f.loc, f.items.Message, wire.RuleItems, int64(f.items.Min), int64(f.items.Max))
			}
		}
	}
	r.textRun.finish()
}
