package bites

import (
	"errors"
	"io"
	"math"
	"os"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/mpart"
	"github.com/nevindra/bites/internal/sys"
)

// Upload is a Body whose handler reads a multipart/form-data request part by part while it arrives
// (ADR 0044). Nothing is buffered whole: the handler asks for the next part, reads it as far as it
// wants, and asks again, so a 2 GiB upload costs the handler's own choices and a 32 KiB window.
//
//	type Avatar struct {
//		ID   int64 `path:"id"`
//		Body bites.Upload
//	}
//
//	func setAvatar(ctx context.Context, in Avatar) (bites.NoContent, error) {
//		for {
//			part, err := in.Body.NextPart()
//			if err == io.EOF {
//				return bites.NoContent{}, nil
//			}
//			if err != nil {
//				return bites.NoContent{}, err
//			}
//			if part.Name != "avatar" {
//				continue // what is left of a part is skipped
//			}
//			if _, err := io.Copy(store, part); err != nil {
//				return bites.NoContent{}, err
//			}
//		}
//	}
//
// NextPart is multipart.Reader.NextPart's shape: it returns io.EOF after the last part.
//
// An Upload route must be given MaxBody, on the route or on a group above it: the most a route may
// receive is a decision of the application, so there is no default and a route without one is
// refused at Registration. BodyTimeout defaults to max(30 s, MaxBody / 128 KiB/s). MaxInFlight(n)
// bounds the uploads in flight and MaxParts(n) the parts of one (128 by default). A part header
// over 8 KiB or with more than 16 fields, and a boundary over 70 bytes, are refused.
//
// The error NextPart and Part.Read return when the body is refused (too large, too slow, cut short,
// malformed) is a *StatusError with the status the client should see, so returning it answers
// correctly; the connection is closed after the answer. The Input's other fields are decoded, and
// Validate has run, before the handler is called; the body has not been read.
//
// An Upload, and every Part from it, is valid only while the handler runs. Once the handler has
// returned, NextPart and Read fail with ErrUploadClosed and touch nothing, so a goroutine that kept
// one cannot read another request's bytes (ADR 0008). A handler that returns before the last part
// leaves a body unread, and the connection is closed after the answer.
type Upload struct{ m *engine.Multipart }

// Part is one part of an Upload. Read reads its body and returns io.EOF at its end. It is valid
// until NextPart is called again: a Read after that fails with ErrPartClosed.
//
// Name, FileName and DeclaredType are what the client sent, as data. FileName in particular is
// never a path: it may be "../../etc/passwd" or a Windows path, and the framework never opens
// it. A handler that stores a file under a name of its choosing (a generated one) is safe; one that
// joins FileName to a directory has chosen to trust the client. FileName is empty for a plain form
// field.
type Part struct {
	// Name is the form field name the client sent, as data.
	Name string
	// FileName is the file name the client sent, as data: never trust it as a path. Empty for a plain form field.
	FileName string
	// DeclaredType is the media type the client sent for the part, as data: never trust it as the
	// content's real type; sniff with SniffMediaType when it matters.
	DeclaredType string
	m            *engine.Multipart
	gen          uint32
}

// ErrUploadClosed is returned by an Upload or a Part used after its handler returned.
var ErrUploadClosed = engine.ErrUploadClosed

// ErrPartClosed is returned by a Part read after NextPart moved the upload on.
var ErrPartClosed = engine.ErrPartGone

// NextPart moves to the next part, skipping what is left of the current one, and returns it. It
// returns io.EOF after the last part. Shape: multipart.Reader.NextPart.
func (u Upload) NextPart() (Part, error) {
	if u.m == nil {
		return Part{}, ErrUploadClosed
	}
	h, err := u.m.Next()
	if err != nil {
		return Part{}, uploadError(err)
	}
	// One allocation holds the three strings: the bytes are views of the window, which is pooled.
	var arr [512]byte
	b := append(append(append(arr[:0], h.Name...), h.FileName...), h.ContentType...)
	s := string(b)
	return Part{
		Name:         s[:len(h.Name)],
		FileName:     s[len(h.Name) : len(h.Name)+len(h.FileName)],
		DeclaredType: s[len(h.Name)+len(h.FileName):],
		m:            u.m,
		gen:          h.Gen,
	}, nil
}

// Read reads the part's body.
func (p Part) Read(b []byte) (int, error) {
	if p.m == nil {
		return 0, ErrUploadClosed
	}
	n, err := p.m.ReadPart(p.gen, b)
	if err != nil && err != io.EOF {
		err = uploadError(err)
	}
	return n, err
}

// uploadError turns what the engine and the parser refuse with into a StatusError, so a handler
// that returns it answers with the right status. Errors that are not refusals pass through.
func uploadError(err error) error {
	if err == io.EOF {
		return err
	}
	var he *h1.Error
	if errors.As(err, &he) {
		return &StatusError{Status: he.Status, Message: he.Reason}
	}
	return err
}

var uploadType = reflect.TypeFor[Upload]()

// containsUpload reports whether t is, or holds at any depth, an Upload.
func containsUpload(t reflect.Type) bool {
	return containsType(t, uploadType)
}

// readUpload opens the request body as an upload. It reads none of it: the handler does. It
// reports false when it has answered (415, 413 or 503), and adds the 400 "required" for a request
// with no body at all.
func (b *bodyPlan) readUpload(a *App, ex *engine.Exchange, in unsafe.Pointer, errs *jsoncodec.Errors, cfg *routeConfig) bool {
	head := ex.Head()
	if !head.Chunked && head.ContentLength == 0 {
		addRequired(errs, "body")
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
	})
	if err != nil {
		a.answerUploadOpenError(ex, err)
		return false
	}
	*(*Upload)(unsafe.Add(in, b.off)) = Upload{m}
	return true
}

// answerUploadOpenError writes the problem+json answer when opening an Upload, BodyReader or
// multipart Form fails before reading the body. ErrUploadBusy carries code "upload_busy" and
// Retry-After from Limits.UploadRetryAfter (rounded up to whole seconds, at least 1).
func (a *App) answerUploadOpenError(ex *engine.Exchange, err error) {
	var he *h1.Error
	if errors.As(err, &he) {
		if he == engine.ErrUploadBusy {
			// Divided before it is rounded up: adding a second first overflows for a duration
			// near the largest, and the header then said 1.
			secs := int64((a.limits.UploadRetryAfter-1)/time.Second) + 1
			a.statusAnswer(ex, ServiceUnavailable("%s", he.Reason).
				WithCode("upload_busy").
				WithHeader("Retry-After", strconv.FormatInt(secs, 10)))
			return
		}
		problem(ex, he.Status, he.Reason)
		return
	}
	problem(ex, 400, "")
}

// uploadRoute is what the start-up log says about an Upload route (ADR 0026).
type uploadRoute struct {
	label           string
	maxBody         int64
	timeout         time.Duration
	timeoutExplicit bool
	maxInFlight     int
	multipart       bool // a route with a multipart Form: its files wait in memory or on disk (ADR 0044)
	derived         bool // maxBody was derived from the Form's files and fields, not given
	plain           bool // a route whose body is read whole: only its limits are logged, and only when MaxBody moved the timeout
}

// multiparts reports whether any route reads a multipart Form.
func (a *App) multiparts() bool {
	for _, u := range a.uploads {
		if u.multipart {
			return true
		}
	}
	return false
}

// uploadRate is the rate floor the default body timeout assumes (ADR 0044): a judgement, not a
// measurement.
const uploadRate = 128 << 10

// bodyTimeoutFor is the default body timeout of a route with this MaxBody: the time it takes to
// arrive at uploadRate, 30 s at least, and at most the whole seconds a time.Duration holds (a
// MaxBody of about 1 PiB and up is past that, and the product would wrap).
func bodyTimeoutFor(maxBody int64) time.Duration {
	seconds := min(maxBody/uploadRate, int64(math.MaxInt64/time.Second))
	return max(engine.DefaultBodyTimeout, time.Duration(seconds)*time.Second)
}

// planUpload settles the limits of an Upload route at Registration: the body timeout is derived
// from MaxBody unless the route, a group or the app gave one, the parts get their default, and the
// route gets its counter.
func (a *App) planUpload(label string, cfg *routeConfig, multipart bool) {
	explicit := cfg.bodyTimeoutSet || a.given.BodyTimeout > 0
	if !explicit {
		cfg.bodyTimeout = bodyTimeoutFor(cfg.maxBody)
	}
	if cfg.maxParts == 0 {
		cfg.maxParts = engine.DefaultMaxParts
	}
	if cfg.maxInFlight > 0 {
		cfg.inflight = new(atomic.Int64)
	}
	a.uploads = append(a.uploads, uploadRoute{label, cfg.maxBody, cfg.bodyTimeout, explicit, cfg.maxInFlight, multipart, cfg.maxBodyDerived, false})
}

// planBody settles the body timeout of a route whose body is read whole (JSON, Raw[T], []byte, a
// form). Like an Upload's it is derived from MaxBody unless the route, a group or the app gave one
// (ADR 0044, ADR 0024): a body of 8 MiB with the default 30 s would need 2.2 Mbit/s to arrive in
// time, and a slower link would get a 408 on every request. The derivation changes nothing at or
// below 3.75 MiB, where max(30 s, MaxBody / 128 KiB/s) is the default; a route above that is
// logged at start with the timeout it got.
func (a *App) planBody(label string, cfg *routeConfig) {
	if cfg.bodyTimeoutSet || a.given.BodyTimeout > 0 {
		return
	}
	d := bodyTimeoutFor(cfg.maxBody)
	if d <= cfg.bodyTimeout {
		return
	}
	cfg.bodyTimeout = d
	a.uploads = append(a.uploads, uploadRoute{label: label, maxBody: cfg.maxBody, timeout: d, plain: true})
}

// BodyReader is a Body whose handler reads the request body as it arrives, as an io.Reader, whatever
// its media type (ADR 0044). It is Upload for a body that is not multipart: a resumable upload's
// chunk sent as the raw body of a PUT or PATCH, or a file sent as it is (PUT /files/{name} with
// Content-Type: application/pdf). Nothing is buffered whole: a Read fills the slice the handler
// passes, so an 8 MiB body costs the handler's own choices, not 8 MiB.
//
//	type PutPart struct {
//		ID   string `path:"id"`
//		Body bites.BodyReader
//	}
//
//	func putPart(ctx context.Context, in PutPart) (bites.NoContent, error) {
//		_, err := io.Copy(store.Writer(in.ID), in.Body)
//		return bites.NoContent{}, err
//	}
//
// A BodyReader route must be given MaxBody, on the route or on a group above it: the most a route
// may receive is a decision of the application, so there is no default and a route without one is
// refused at Registration. BodyTimeout defaults to max(30 s, MaxBody / 128 KiB/s), as for an
// Upload, and covers the whole body from the first Read. MaxInFlight(n) bounds the bodies in
// flight. The media type is not checked: a handler that wants one reads the Content-Type header into a field of its Input (`header:"Content-Type"`). A
// request with no body reads as an empty one: the first Read returns io.EOF.
//
// The error Read returns when the body is refused (too large, too slow, cut short, malformed) is a
// *StatusError with the status the client should see, so returning it answers correctly; the
// connection is closed after the answer. The other fields of the Input are decoded, and
// Validate has run, before the handler is called; the body has not been read.
//
// A BodyReader is valid only while the handler runs. Once the handler has returned, Read fails
// with ErrUploadClosed and touches nothing, so a goroutine that kept one cannot read another
// request's bytes (ADR 0008); the zero value fails the same way. A handler that returns before the
// end of the body leaves bytes unread, and the connection is closed after the answer.
type BodyReader struct{ m *engine.Multipart }

// Read reads the next bytes of the body into b and returns io.EOF at its end. It waits for the
// client on the connection's goroutine, up to the route's BodyTimeout for the whole body.
func (r BodyReader) Read(b []byte) (int, error) {
	if r.m == nil {
		return 0, ErrUploadClosed
	}
	n, err := r.m.ReadRaw(b)
	if err != nil && err != io.EOF {
		err = uploadError(err)
	}
	return n, err
}

var bodyReaderType = reflect.TypeFor[BodyReader]()

type typePair struct{ t, target reflect.Type }

var cleanContainsType sync.Map // typePair -> struct{}

// containsType reports whether t is target, or holds it at any depth.
func containsType(t, target reflect.Type) bool {
	if _, ok := cleanContainsType.Load(typePair{t, target}); ok {
		return false
	}
	seen := map[reflect.Type]bool{}
	if containsTypeWalk(t, target, seen) {
		return true
	}
	for u := range seen {
		cleanContainsType.Store(typePair{u, target}, struct{}{})
	}
	return false
}

func containsTypeWalk(t, target reflect.Type, seen map[reflect.Type]bool) bool {
	if t == target {
		return true
	}
	if seen[t] {
		return false
	}
	if _, ok := cleanContainsType.Load(typePair{t, target}); ok {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return containsTypeWalk(t.Elem(), target, seen)
	case reflect.Map:
		return containsTypeWalk(t.Key(), target, seen) || containsTypeWalk(t.Elem(), target, seen)
	case reflect.Struct:
		for i := range t.NumField() {
			if containsTypeWalk(t.Field(i).Type, target, seen) {
				return true
			}
		}
	}
	return false
}

// readBodyReader opens the request body to be read by the handler. It reads none of it. It
// reports false when it has answered (413 or 503).
func (b *bodyPlan) readBodyReader(a *App, ex *engine.Exchange, in unsafe.Pointer, _ *jsoncodec.Errors, cfg *routeConfig) bool {
	m, err := ex.OpenBody(engine.UploadOptions{
		Max: cfg.maxBody, Timeout: cfg.bodyTimeout, InFlight: cfg.inflight, Limit: int64(cfg.maxInFlight),
	})
	if err != nil {
		a.answerUploadOpenError(ex, err)
		return false
	}
	*(*BodyReader)(unsafe.Add(in, b.off)) = BodyReader{m}
	return true
}

// checkUploadDir reports why dir cannot hold an upload's temporary file: it is made and removed
// at once, so a typo or a read-only directory is a failure at start-up and not a 500 on the first
// large file (ADR 0044).
func checkUploadDir(dir string) error {
	st, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("it does not exist")
		}
		return err
	}
	if !st.IsDir() {
		return errors.New("it is not a directory")
	}
	f, err := os.CreateTemp(dir, "bites-check-*")
	if err != nil {
		return errors.New("it is not writable")
	}
	f.Close()
	os.Remove(f.Name())
	return nil
}

// uploadDirIsMemory reports whether the directory files are spilled to is on tmpfs or ramfs,
// where a file written is memory (ADR 0044).
func (a *App) uploadDirIsMemory() (string, bool) {
	dir := a.limits.UploadDir
	if dir == "" {
		dir = os.TempDir()
	}
	return dir, sys.OnTmpfs(dir)
}
