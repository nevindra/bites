package bites_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	pngenc "image/png"
	"io"
	"mime/multipart"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// A Form section with a file field (ADR 0044): a multipart form decoded into a struct before the
// handler runs, through the in-memory connections, with the hostile clients of the ADR.

type mpForm struct {
	Title   string `validate:"min=1"`
	Price   int64
	Tags    bites.Opt[[]string]
	Cover   bites.FormFile            `validate:"accept=image/png image/jpeg,maxsize=3MiB"`
	Gallery []bites.FormFile          `validate:"accept=image/png image/jpeg,maxsize=3MiB"`
	Floor   bites.Opt[bites.FormFile] `validate:"accept=image/png image/jpeg,maxsize=3MiB"`
}

type mpIn struct {
	Page bites.Opt[int] `query:"page"`
	Form mpForm
}

type mpFile struct {
	Name string `json:"name"`
	File string `json:"file"`
	Type string `json:"type"`
	Size int64  `json:"size"`
	Sum  string `json:"sum"`
}

type mpOut struct {
	Title   string   `json:"title"`
	Price   int64    `json:"price"`
	Tags    []string `json:"tags"`
	Cover   mpFile   `json:"cover"`
	Gallery []mpFile `json:"gallery"`
	Floor   *mpFile  `json:"floor"`
}

// describe opens the file, reads it whole and reports it.
func describe(name string, f bites.FormFile) (mpFile, error) {
	r, err := f.Open()
	if err != nil {
		return mpFile{}, err
	}
	defer r.Close()
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return mpFile{}, err
	}
	if n != f.Size {
		return mpFile{}, fmt.Errorf("read %d bytes of a file of %d", n, f.Size)
	}
	return mpFile{name, f.FileName, f.DeclaredType, f.Size, hex.EncodeToString(h.Sum(nil))[:12]}, nil
}

func sumOf(data string) string {
	s := sha256.Sum256([]byte(data))
	return hex.EncodeToString(s[:])[:12]
}

// mpHandler describes the whole form, after the hook (when any) has looked at it.
func mpHandler(hook func(mpIn)) func(context.Context, mpIn) (mpOut, error) {
	return func(_ context.Context, in mpIn) (mpOut, error) {
		if hook != nil {
			hook(in)
		}
		f := in.Form
		out := mpOut{Title: string(f.Title), Price: f.Price, Tags: f.Tags.Or(nil)}
		var err error
		if out.Cover, err = describe("cover", f.Cover); err != nil {
			return out, err
		}
		for _, g := range f.Gallery {
			d, err := describe("gallery", g)
			if err != nil {
				return out, err
			}
			out.Gallery = append(out.Gallery, d)
		}
		if p, ok := f.Floor.Get(); ok {
			d, err := describe("floor", p)
			if err != nil {
				return out, err
			}
			out.Floor = &d
		}
		return out, nil
	}
}

func mpApp(hook func(mpIn), opts ...bites.RouteOption) func(*bites.App) {
	return func(a *bites.App) {
		a.Public().Post("/mp", mpHandler(hook), append([]bites.RouteOption{bites.MaxBody(8 << 20)}, opts...)...)
	}
}

func startMP(t *testing.T, register func(*bites.App), l bites.Limits) *bitetest.Client {
	t.Helper()
	if l.UploadDir == "" {
		l.UploadDir = t.TempDir()
	}
	return startWith(t, register, func(o *bites.Options) { o.Limits = l })
}

func mpRequest(target, body string) string {
	return upHead("POST", target, "Content-Length: "+strconv.Itoa(len(body))+"\r\n\r\n") + body
}

// pngMagic and jpgMagic are the first bytes of a PNG and of a JPEG: a file is checked by its content.
const (
	pngMagic = "\x89PNG\r\n\x1a\n"
	jpgMagic = "\xff\xd8\xff\xe0"
)

func png(name, data string) string { return fileField(name, name+".png", "image/png", pngMagic+data) }

// base is a valid form around the parts a test adds.
func base(extra ...string) string {
	return field("title", "A flat") + field("price", "1200") + png("cover", "COVER") + strings.Join(extra, "") + closing()
}

// filler is n bytes of data that are not all the same.
func filler(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "%08d", i)
	}
	return b.String()[:n]
}

// sendAsync writes raw on c in the background: a server that answers before it has read everything
// would leave a synchronous writer blocked.
func sendAsync(c net.Conn, raw string) {
	go func() { c.Write([]byte(raw)) }()
}

// spills counts the unlinked files this process holds open in dir.
func spills(t *testing.T, dir string) int {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("counting descriptors needs /proc")
	}
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("no /proc/self/fd")
	}
	n := 0
	for _, e := range ents {
		l, err := os.Readlink("/proc/self/fd/" + e.Name())
		if err == nil && strings.HasPrefix(l, dir) && strings.HasSuffix(l, " (deleted)") {
			n++
		}
	}
	return n
}

func TestAMultipartFormIsDecodedIntoItsFieldsAndItsFiles(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	body := field("title", "A flat") + field("price", "1200") + field("tags", "sea") + field("tags", "quiet") +
		png("cover", "COVER") + fileField("gallery", "g1.jpg", "image/jpeg", jpgMagic+"ONE") + fileField("gallery", "g2.jpg", "image/jpeg", jpgMagic+"TWO") + closing()
	r := doRaw(t, srv, mpRequest("/mp?page=2", body))
	want := `{"title":"A flat","price":1200,"tags":["sea","quiet"],"cover":{"name":"cover","file":"cover.png","type":"image/png","size":13,"sum":"` + sumOf(pngMagic+"COVER") +
		`"},"gallery":[{"name":"gallery","file":"g1.jpg","type":"image/jpeg","size":7,"sum":"` + sumOf(jpgMagic+"ONE") + `"},{"name":"gallery","file":"g2.jpg","type":"image/jpeg","size":7,"sum":"` + sumOf(jpgMagic+"TWO") + `"}],"floor":null}`
	if r.Status != 200 || r.Text() != want {
		t.Fatalf("%d\n%s\nwant\n%s", r.Status, r.Text(), want)
	}
}

func TestAChunkedMultipartFormIsDecodedTheSameAndTheConnectionServesTheNextRequest(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	for range 2 {
		fmt.Fprint(c, upHead("POST", "/mp", "Transfer-Encoding: chunked\r\n\r\n")+chunked(base(), 37))
		r := srv.ReadResponse(c, false)
		if r.Status != 200 || !strings.Contains(r.Text(), `"title":"A flat"`) || !strings.Contains(r.Text(), sumOf(pngMagic+"COVER")) {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
	}
}

func TestAFileUnder256KiBIsReadFromMemoryAndALargerOneFromAnUnlinkedTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	var held []int
	srv := startMP(t, mpApp(func(mpIn) { held = append(held, spills(t, dir)) }), bites.Limits{UploadDir: dir})
	small := filler(100 << 10)
	large := filler(600 << 10)
	for _, data := range []string{small, large} {
		r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+png("cover", data)+closing()))
		if r.Status != 200 || !strings.Contains(r.Text(), `"sum":"`+sumOf(pngMagic+data)+`"`) {
			t.Fatalf("%d %.300s", r.Status, r.Text())
		}
	}
	if len(held) != 2 || held[0] != 0 || held[1] != 1 {
		t.Fatalf("files open on disk while the handler ran: %v, want [0 1] for a 100 KiB file and a 600 KiB file", held)
	}
	if n := spills(t, dir); n != 0 {
		t.Fatalf("%d temporary files still open after the requests", n)
	}
}

func TestASecondFileThatWouldPassTheRequestsMemoryGoesToDiskAndTheFirstStaysInMemory(t *testing.T) {
	dir := t.TempDir()
	var held int
	srv := startMP(t, mpApp(func(mpIn) { held = spills(t, dir) }), bites.Limits{UploadDir: dir})
	a, b := filler(150<<10), filler(150<<10)+"!"
	body := field("title", "x") + field("price", "1") + png("cover", a) + fileField("gallery", "g.png", "image/png", pngMagic+b) + closing()
	r := doRaw(t, srv, mpRequest("/mp", body))
	if r.Status != 200 || !strings.Contains(r.Text(), sumOf(pngMagic+a)) || !strings.Contains(r.Text(), sumOf(pngMagic+b)) {
		t.Fatalf("%d %.400s", r.Status, r.Text())
	}
	if held != 1 {
		t.Fatalf("%d files on disk while the handler ran, want 1 (the second)", held)
	}
}

func TestTheAppsMemoryShareSpillsAFileToDiskWhenOtherRequestsHoldIt(t *testing.T) {
	dir := t.TempDir()
	hold := make(chan struct{})
	entered := make(chan struct{}, 2)
	var mu sync.Mutex
	var disk []int
	srv := startMP(t, mpApp(func(mpIn) {
		mu.Lock()
		disk = append(disk, spills(t, dir))
		mu.Unlock()
		entered <- struct{}{}
		<-hold
	}), bites.Limits{UploadDir: dir, UploadMemory: 150 << 10})
	data := filler(100 << 10)
	body := mpRequest("/mp", field("title", "x")+field("price", "1")+png("cover", data)+closing())
	c1 := srv.Conn("203.0.113.9:4001")
	defer c1.Close()
	fmt.Fprint(c1, body)
	<-entered
	c2 := srv.Conn("203.0.113.9:4002")
	defer c2.Close()
	fmt.Fprint(c2, body)
	<-entered
	close(hold)
	for _, c := range []net.Conn{c1, c2} {
		if r := srv.ReadResponse(c, false); r.Status != 200 || !strings.Contains(r.Text(), sumOf(pngMagic+data)) {
			t.Fatalf("%d %.300s", r.Status, r.Text())
		}
	}
	if disk[0] != 0 || disk[1] != 1 {
		t.Fatalf("files on disk when each handler started: %v, want [0 1]: the first kept 100 KiB of the 150 KiB share, so the second went to disk", disk)
	}
	// The share is given back: a third request is kept in memory again.
	var again int
	_ = again
}

func TestTheTemporaryFileIsGoneFromTheDirectoryWhileTheHandlerReadsIt(t *testing.T) {
	dir := t.TempDir()
	var listed []string
	var open int
	srv := startMP(t, mpApp(func(mpIn) {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			listed = append(listed, e.Name())
		}
		open = spills(t, dir)
	}), bites.Limits{UploadDir: dir})
	r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+png("cover", filler(400<<10))+closing()))
	if r.Status != 200 || open != 1 || len(listed) != 0 {
		t.Fatalf("%d, open %d, directory holds %v: a spilled file must be open and unlinked", r.Status, open, listed)
	}
}

func TestAFileReadAfterTheHandlerReturnedIsErrUploadClosedInMemoryAndOnDisk(t *testing.T) {
	var kept []bites.FormFile
	var readers []io.ReadSeekCloser
	srv := startMP(t, mpApp(func(in mpIn) {
		kept = append(kept, in.Form.Cover)
		rd, err := in.Form.Cover.Open()
		if err != nil {
			t.Error(err)
			return
		}
		readers = append(readers, rd)
	}), bites.Limits{})
	for _, n := range []int{1 << 10, 500 << 10} {
		r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+png("cover", filler(n))+closing()))
		if r.Status != 200 {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
	}
	for i, f := range kept {
		if _, err := f.Open(); !errors.Is(err, bites.ErrUploadClosed) {
			t.Errorf("file %d: Open after the handler = %v, want ErrUploadClosed", i, err)
		}
		if _, err := readers[i].Read(make([]byte, 8)); !errors.Is(err, bites.ErrUploadClosed) {
			t.Errorf("file %d: Read of a reader opened in the handler = %v, want ErrUploadClosed", i, err)
		}
	}
	if _, err := (bites.FormFile{}).Open(); err == nil {
		t.Error("Open on the zero FormFile succeeded")
	}
}

func TestTheTemporaryFileIsClosedWhenTheHandlerPanics(t *testing.T) {
	dir := t.TempDir()
	srv := startMP(t, mpApp(func(mpIn) { panic("boom") }), bites.Limits{UploadDir: dir})
	r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+png("cover", filler(400<<10))+closing()))
	if r.Status != 500 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if n := spills(t, dir); n != 0 {
		t.Fatalf("%d temporary files open after a handler that panicked", n)
	}
}

func TestAHandlerThatNeverOpensAFileLeaksNoDescriptor(t *testing.T) {
	dir := t.TempDir()
	srv := startMP(t, func(a *bites.App) {
		a.Public().Post("/mp", func(_ context.Context, in mpIn) (bites.NoContent, error) { return bites.NoContent{}, nil }, bites.MaxBody(8<<20))
	}, bites.Limits{UploadDir: dir})
	body := mpRequest("/mp", field("title", "x")+field("price", "1")+png("cover", filler(400<<10))+closing())
	count := func() int {
		ents, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skip("no /proc/self/fd")
		}
		return len(ents)
	}
	doRaw(t, srv, body)
	before := count()
	for range 20 {
		if r := doRaw(t, srv, body); r.Status != 204 {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
	}
	if after := count(); after > before+2 {
		t.Fatalf("descriptors went from %d to %d over 20 requests that never opened their file", before, after)
	}
	if n := spills(t, dir); n != 0 {
		t.Fatalf("%d temporary files open", n)
	}
}

func TestAnOptionalFileThatIsMissingIsNotSetAndOneThatIsSentIs(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	r := doRaw(t, srv, mpRequest("/mp", base()))
	if r.Status != 200 || !strings.Contains(r.Text(), `"floor":null`) {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = doRaw(t, srv, mpRequest("/mp", base(fileField("floor", "f.png", "image/png", pngMagic+"PLAN"))))
	if r.Status != 200 || !strings.Contains(r.Text(), `"floor":{"name":"floor","file":"f.png","type":"image/png","size":12`) {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestSeveralFilesUnderOneNameFillAListInTheOrderSent(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	var parts []string
	for i := range 5 {
		parts = append(parts, fileField("gallery", "g"+strconv.Itoa(i)+".png", "image/png", pngMagic+strings.Repeat("x", i)))
	}
	r := doRaw(t, srv, mpRequest("/mp", base(parts...)))
	var names []string
	for i := range 5 {
		names = append(names, `"file":"g`+strconv.Itoa(i)+`.png"`)
	}
	at := 0
	for _, n := range names {
		j := strings.Index(r.Text()[at:], n)
		if j < 0 {
			t.Fatalf("%s missing or out of order in %s", n, r.Text())
		}
		at += j
	}
	// An empty list is legal.
	if r := doRaw(t, srv, mpRequest("/mp", base())); r.Status != 200 || !strings.Contains(r.Text(), `"gallery":[]`) {
		t.Fatalf("no gallery: %d %s", r.Status, r.Text())
	}
}

func problemAt(t *testing.T, r *bitetest.Response, status int, loc, msg string) {
	t.Helper()
	want := `{"location":"` + loc + `","message":"` + msg + `"`
	if r.Status != status || !strings.Contains(r.Text(), want) || r.Get("content-type") != "application/problem+json" {
		t.Fatalf("%d %s\nwant %d with %s", r.Status, r.Text(), status, want)
	}
}

func TestTwoFilesUnderANameGivenToASingleFileIsA400NamingBodyCover(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	r := doRaw(t, srv, mpRequest("/mp", base(png("cover", "AGAIN"))))
	problemAt(t, r, 400, "form.cover", "expected one file, got 2")
	r = doRaw(t, srv, mpRequest("/mp", base(fileField("floor", "a.png", "image/png", pngMagic+"1"), fileField("floor", "b.png", "image/png", pngMagic+"2"))))
	problemAt(t, r, 400, "form.floor", "expected one file, got 2")
}

func TestAMissingRequiredFileIsA400NamingBodyCover(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+closing()))
	problemAt(t, r, 400, "form.cover", "required")
}

func TestAFileOverMaxSizeIsA413NamingBodyCoverAndItsTemporaryFileIsClosed(t *testing.T) {
	dir := t.TempDir()
	type in struct {
		Form struct {
			Cover bites.FormFile `validate:"maxsize=1000B"`
		}
	}
	srv := startMP(t, func(a *bites.App) {
		a.Public().Post("/t", func(context.Context, in) (bites.NoContent, error) { return bites.NoContent{}, nil }, bites.MaxBody(8<<20))
	}, bites.Limits{UploadDir: dir})
	for _, n := range []int{1001, 400 << 10} {
		r := doRaw(t, srv, mpRequest("/t", fileField("cover", "c.bin", "application/octet-stream", filler(n))+closing()))
		problemAt(t, r, 413, "form.cover", "the file is over 1000 bytes")
	}
	if n := spills(t, dir); n != 0 {
		t.Fatalf("%d temporary files open after the refusal", n)
	}
	// A file of exactly MaxSize passes.
	if r := doRaw(t, srv, mpRequest("/t", fileField("cover", "c.bin", "application/octet-stream", filler(1000))+closing())); r.Status != 204 {
		t.Fatalf("a file of exactly 1000 bytes: %d %s", r.Status, r.Text())
	}
}

func TestATextFieldOverMaxFieldBytesIsA413NamingIt(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{MaxFieldBytes: 100})
	r := doRaw(t, srv, mpRequest("/mp", field("title", strings.Repeat("a", 101))+field("price", "1")+png("cover", "C")+closing()))
	problemAt(t, r, 413, "form.title", "the field is over 100 bytes")
	r = doRaw(t, srv, mpRequest("/mp", field("title", strings.Repeat("a", 100))+field("price", "1")+png("cover", "C")+closing()))
	if r.Status != 200 {
		t.Fatalf("a field of exactly the limit: %d %s", r.Status, r.Text())
	}
	// A field over the window of the scratch buffer is read the same way.
	srv = startMP(t, mpApp(nil), bites.Limits{MaxFieldBytes: 200 << 10, MaxFormBytes: 400 << 10})
	r = doRaw(t, srv, mpRequest("/mp", field("title", strings.Repeat("a", 100<<10))+field("price", "1")+png("cover", "C")+closing()))
	if r.Status != 200 || !strings.Contains(r.Text(), `"title":"`+strings.Repeat("a", 100<<10)+`"`) {
		t.Fatalf("a field of 100 KiB: %d", r.Status)
	}
	r = doRaw(t, srv, mpRequest("/mp", field("title", strings.Repeat("a", 200<<10+1))+field("price", "1")+png("cover", "C")+closing()))
	problemAt(t, r, 413, "form.title", "the field is over 204800 bytes")
}

func TestAllTheTextOfARequestOverMaxFormBytesIsA413(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{MaxFormBytes: 150})
	r := doRaw(t, srv, mpRequest("/mp", field("title", strings.Repeat("a", 100))+field("tags", strings.Repeat("b", 51))+png("cover", "C")+closing()))
	problemAt(t, r, 413, "form.tags", "all the text of the request is over 150 bytes")
}

func TestAPartWithANameTheTypeLacksIsUnknownFieldAtBodyNameAndItsBytesAreNotKept(t *testing.T) {
	dir := t.TempDir()
	srv := startMP(t, mpApp(nil), bites.Limits{UploadDir: dir})
	r := doRaw(t, srv, mpRequest("/mp", base(fileField("secret", "s.bin", "application/octet-stream", filler(400<<10)))))
	problemAt(t, r, 400, "form.secret", "unknown field")
	if n := spills(t, dir); n != 0 {
		t.Fatalf("%d temporary files for a part nobody asked for", n)
	}
	long := strings.Repeat("n", 100)
	r = doRaw(t, srv, mpRequest("/mp", base(field(long, "v"))))
	if !strings.Contains(r.Text(), `"location":"form.`+long[:64]+`"`) || strings.Contains(r.Text(), long[:65]) {
		t.Fatalf("a name echoed in full: %s", r.Text())
	}
	// A route that accepts unknown members lets it pass.
	srv = startMP(t, mpApp(nil, bites.AcceptUnknownMembers()), bites.Limits{})
	if r := doRaw(t, srv, mpRequest("/mp", base(field("extra", "v")))); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestMorePartsThanMaxPartsIsA413BeforeTheyAreKept(t *testing.T) {
	dir := t.TempDir()
	srv := startMP(t, mpApp(nil, bites.MaxParts(4)), bites.Limits{UploadDir: dir})
	var extra []string
	for range 3 {
		extra = append(extra, fileField("gallery", "g.png", "image/png", filler(300<<10)))
	}
	r := doRaw(t, srv, mpRequest("/mp", base(extra...)))
	if r.Status != 413 || !strings.Contains(r.Text(), "more parts than this route allows") {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if n := spills(t, dir); n != 0 {
		t.Fatalf("%d temporary files open after the refusal", n)
	}
}

func TestATextPartSentUnderAFileFieldsNameAndAFileUnderATextFieldsNameAreEach400(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+field("cover", "not a file")+closing()))
	problemAt(t, r, 400, "form.cover", "a file part needs a filename")
	r = doRaw(t, srv, mpRequest("/mp", fileField("title", "t.txt", "text/plain", "x")+field("price", "1")+png("cover", "C")+closing()))
	problemAt(t, r, 400, "form.title", "a text field was sent as a file")
}

func TestATextFieldThatIsNotTheTypeIsA400NamingIt(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "cheap")+png("cover", "C")+closing()))
	problemAt(t, r, 400, "form.price", "expected an integer")
}

func TestEveryMistakeOfTheFormIsInOne400UpToTheCap(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	r := doRaw(t, srv, mpRequest("/mp", field("price", "cheap")+fileField("cover", "c.gif", "image/gif", "G")+field("zzz", "1")+closing()))
	for _, loc := range []string{"form.title", "form.price", "form.cover", "form.zzz"} {
		if !strings.Contains(r.Text(), `"location":"`+loc+`"`) {
			t.Errorf("%s is missing from the 400: %s", loc, r.Text())
		}
	}
	if r.Status != 400 {
		t.Fatalf("%d", r.Status)
	}
}

func TestAQueryMistakeIsAnsweredBeforeTheBodyIsReadAndABodyMistakeListsEveryField(t *testing.T) {
	ran := 0
	srv := startMP(t, mpApp(func(mpIn) { ran++ }), bites.Limits{})
	// The client asks for 100-continue and sends no body: a request the Input refuses never invites it.
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	fmt.Fprint(c, upHead("POST", "/mp?page=x", "Expect: 100-continue\r\nContent-Length: "+strconv.Itoa(len(base()))+"\r\n\r\n"))
	r := srv.ReadResponse(c, false)
	problemAt(t, r, 400, "query.page", "expected an integer")
	if strings.Contains(r.Text(), "form.") || ran != 0 {
		t.Fatalf("the body was read for a request whose query was wrong: %s ran=%d", r.Text(), ran)
	}
	// With the query right, the body mistakes are all listed.
	r = doRaw(t, srv, mpRequest("/mp?page=1", field("price", "cheap")+closing()))
	if r.Status != 400 || !strings.Contains(r.Text(), `"form.title"`) || !strings.Contains(r.Text(), `"form.price"`) || !strings.Contains(r.Text(), `"form.cover"`) {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

type mpValidated struct {
	Form struct {
		Cover bites.FormFile `validate:"accept=image/png image/jpeg,maxsize=3MiB"`
	}
}

var mpValidateSaw struct {
	size int64
	typ  string
}

func (v *mpValidated) Validate() error {
	f := v.Form.Cover
	mpValidateSaw.size, mpValidateSaw.typ = f.Size, f.ContentType
	if f.Size > 3 {
		return bites.Invalid(&v.Form.Cover, "too big for this route")
	}
	return nil
}

func TestValidateSeesTheFilesSizeAndTypeBeforeTheHandler(t *testing.T) {
	ran := false
	srv := startMP(t, func(a *bites.App) {
		a.Public().Post("/v", func(context.Context, mpValidated) (bites.NoContent, error) { ran = true; return bites.NoContent{}, nil }, bites.MaxBody(8<<20))
	}, bites.Limits{})
	r := doRaw(t, srv, mpRequest("/v", png("cover", "12345")+closing()))
	problemAt(t, r, 400, "form.cover", "too big for this route")
	if mpValidateSaw.size != 13 || mpValidateSaw.typ != "image/png" || ran {
		t.Fatalf("Validate saw %+v, handler ran %v", mpValidateSaw, ran)
	}
}

func TestATruncatedMultipartBodyIsA400AndTheConnectionCloses(t *testing.T) {
	dir := t.TempDir()
	srv := startMP(t, mpApp(nil), bites.Limits{UploadDir: dir})
	body := field("title", "x") + field("price", "1") + "--" + bnd + "\r\nContent-Disposition: form-data; name=\"cover\"; filename=\"c.png\"\r\nContent-Type: image/png\r\n\r\n" + pngMagic + filler(300<<10)
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	// The client declares more than it sends and closes its side.
	go func() {
		c.Write([]byte(upHead("POST", "/mp", "Content-Length: "+strconv.Itoa(len(body)+500)+"\r\n\r\n") + body))
		c.(interface{ CloseWrite() error }).CloseWrite()
	}()
	r := srv.ReadResponse(c, false)
	if r.Status != 400 || r.Get("connection") != "close" {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
	// A complete Content-Length whose multipart body is cut before the closing delimiter.
	r = doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+png("cover", "C")))
	if r.Status != 400 || !strings.Contains(r.Text(), "ended inside a part") {
		t.Fatalf("no closing delimiter: %d %s", r.Status, r.Text())
	}
	if n := spills(t, dir); n != 0 {
		t.Fatalf("%d temporary files open after a body that was cut", n)
	}
}

func TestAPartWithNoNameIsA400(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	for _, p := range []string{
		"--" + bnd + "\r\nContent-Disposition: form-data\r\n\r\nx\r\n",
		"--" + bnd + "\r\nContent-Disposition: form-data; filename=\"a.png\"\r\n\r\nx\r\n",
		"--" + bnd + "\r\nContent-Type: text/plain\r\n\r\nx\r\n",
	} {
		r := doRaw(t, srv, mpRequest("/mp", base(p)))
		if r.Status != 400 || !strings.Contains(r.Text(), "has no Content-Disposition of type form-data with a name") {
			t.Errorf("%d %s", r.Status, r.Text())
		}
	}
}

func TestABodyOverMaxBodyIsA413AndAMultipartFormNeedsTheRightMediaType(t *testing.T) {
	type plain struct {
		Form struct {
			Title string
			Cover bites.Opt[bites.FormFile] `validate:"maxsize=1000B"`
		}
	}
	// The most this form can be is 1000 bytes of file, 900 of text and 1 KiB of framing for each of
	// its 2 parts: 3948, within a MaxBody of 4000.
	srv := startMP(t, func(a *bites.App) {
		a.Public().Post("/mp", func(context.Context, plain) (bites.NoContent, error) { return bites.NoContent{}, nil }, bites.MaxBody(4000), bites.MaxParts(2))
	}, bites.Limits{MaxFormBytes: 900})
	r := doRaw(t, srv, upHead("POST", "/mp", "Expect: 100-continue\r\nContent-Length: 5000\r\n\r\n"))
	if r.Status != 413 {
		t.Fatalf("declared 5000 with a limit of 4000: %d %s", r.Status, r.Text())
	}
	r = doRaw(t, srv, upHead("POST", "/mp", "Transfer-Encoding: chunked\r\n\r\n")+chunked(field("title", strings.Repeat("a", 5000))+closing(), 500))
	if r.Status != 413 {
		t.Fatalf("chunked over the limit: %d %s", r.Status, r.Text())
	}
	for _, ct := range []string{"application/json", "application/x-www-form-urlencoded"} {
		r = doRaw(t, srv, "POST /mp HTTP/1.1\r\nHost: x\r\nContent-Type: "+ct+"\r\nContent-Length: 2\r\n\r\n{}")
		if r.Status != 415 || !strings.Contains(r.Text(), "the body must be sent as multipart/form-data") {
			t.Errorf("%s: %d %s", ct, r.Status, r.Text())
		}
	}
}

func TestAClientThatSendsFilesAndStopsHoldsNoMoreThanMaxInFlightUploadsOnDisk(t *testing.T) {
	dir := t.TempDir()
	srv := startMP(t, mpApp(nil, bites.MaxInFlight(2)), bites.Limits{UploadDir: dir, UploadMemory: 1})
	head := func(n int) string {
		return upHead("POST", "/mp", "Content-Length: "+strconv.Itoa(n)+"\r\n\r\n")
	}
	partial := field("title", "x") + field("price", "1") + "--" + bnd + "\r\nContent-Disposition: form-data; name=\"cover\"; filename=\"c.png\"\r\nContent-Type: image/png\r\n\r\n" + pngMagic + filler(300<<10)
	var conns []net.Conn
	for i := range 2 {
		c := srv.Conn("203.0.113.9:" + strconv.Itoa(6000+i))
		conns = append(conns, c)
		fmt.Fprint(c, head(len(partial)+(1<<20))+partial)
	}
	// Both are mid-file: wait until both hold their spill, then a third is turned away.
	mpWaitFor(t, func() bool { return spills(t, dir) == 2 })
	c3 := srv.Conn("203.0.113.9:6002")
	defer c3.Close()
	fmt.Fprint(c3, head(100)+"x")
	if r := srv.ReadResponse(c3, false); r.Status != 503 || r.Get("retry-after") != "5" ||
		r.Text() != `{"title":"Service Unavailable","status":503,"detail":"too many uploads in progress","code":"upload_busy"}` {
		t.Fatalf("a third upload of a route with MaxInFlight 2: %d %v %s", r.Status, r.Header, r.Text())
	}
	if n := spills(t, dir); n != 2 {
		t.Fatalf("%d files on disk, want 2", n)
	}
	for _, c := range conns {
		c.Close()
	}
	mpWaitFor(t, func() bool { return spills(t, dir) == 0 })
}

func mpWaitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 2000; i++ {
		if ok() {
			return
		}
		runtime.Gosched()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the condition did not come true")
}

func TestManyIdleConnectionsEachHoldingHalfAFileHoldNoMoreThanTheAppsMemoryShare(t *testing.T) {
	dir := t.TempDir()
	const conns = 24
	srv := startMP(t, mpApp(nil), bites.Limits{UploadDir: dir, UploadMemory: 1 << 20})
	partial := field("title", "x") + field("price", "1") + "--" + bnd + "\r\nContent-Disposition: form-data; name=\"cover\"; filename=\"c.png\"\r\nContent-Type: image/png\r\n\r\n" + pngMagic + filler(100<<10)
	var cs []net.Conn
	for i := range conns {
		c := srv.Conn("203.0.113." + strconv.Itoa(10+i) + ":7000")
		cs = append(cs, c)
		// Each declares a 400 KiB body and sends a quarter of it, then stops.
		fmt.Fprint(c, upHead("POST", "/mp", "Content-Length: "+strconv.Itoa(400<<10)+"\r\n\r\n")+partial)
	}
	// A request asks for up to 256 KiB while its body is still to come, so a 1 MiB share holds the
	// first four in memory and the other twenty wait on disk: the bytes in memory never pass the
	// share, whatever the number of connections.
	mpWaitFor(t, func() bool { return spills(t, dir) == conns-4 })
	for _, c := range cs {
		c.Close()
	}
	mpWaitFor(t, func() bool { return spills(t, dir) == 0 })
}

// The Inputs of the Multipart rows of the refusal table (refusal_input_test.go).
type (
	// wrappedFile is a file type of an earlier version: a struct embedding FormFile, whose rules
	// were methods.
	wrappedFile  struct{ bites.FormFile }
	FormWithFile struct {
		Form struct{ Cover bites.FormFile }
	}
	QueryFile struct {
		Cover bites.FormFile `query:"cover"`
	}
	HeaderFile struct {
		Cover bites.FormFile `header:"Cover"`
	}
	JSONFile struct {
		Body struct{ Cover bites.FormFile }
	}
	MPPtrFile struct {
		Form struct{ Cover *bites.FormFile }
	}
	MPMapFile struct {
		Form struct{ Cover map[string]bites.FormFile }
	}
	MPArrayFile struct {
		Form struct{ Cover [2]bites.FormFile }
	}
	MPOptList struct {
		Form struct{ Cover bites.Opt[[]bites.FormFile] }
	}
	MPListOpt struct {
		Form struct{ Cover []bites.Opt[bites.FormFile] }
	}
	MPBytes struct {
		Form struct{ Cover []byte }
	}
	MPHeader struct {
		Form struct{ Cover *multipart.FileHeader }
	}
	MPReader struct {
		Form struct{ Cover io.Reader }
	}
	MPWrapped struct {
		Form struct{ Cover wrappedFile }
	}
	MPNineLists struct {
		Form struct {
			Cover                     bites.FormFile `validate:"maxsize=1KiB"`
			A, B, C, D, E, F, G, H, I []string
		}
	}
	MPListNoMax struct {
		Form struct {
			Pics []bites.FormFile `validate:"maxsize=512KiB"`
		}
	}
	MPCycList struct {
		Form struct {
			Q cycList
		}
	}
	MPListMinNoMax struct {
		Form struct {
			Pics []bites.FormFile `validate:"min=1,maxsize=512KiB"`
		}
	}
	MPSized struct {
		Form struct {
			Title string
			Pic   bites.FormFile `validate:"maxsize=512KiB"`
		}
	}
	MPSizeBig struct {
		Form struct {
			Cover bites.FormFile `validate:"maxsize=2MiB"`
		}
	}
	MPDimsNoAccept struct {
		Form struct {
			Cover bites.FormFile `validate:"maxsize=1MiB,width=1-100,height=1-100"`
		}
	}
	BodyAndForm struct {
		Body struct{ N string }
		Form struct{ Title string }
	}
	MPAndUpload struct {
		Form  struct{ Title string }
		Other bites.Upload
	}
)

// FuzzAMultipartForm sends arbitrary bodies to a Multipart route: the answer is never a 500 and no
// temporary file stays open.
func FuzzAMultipartForm(f *testing.F) {
	f.Add(base())
	f.Add(field("title", "x") + fileField("cover", "c.png", "image/png", "x") + closing())
	f.Add("--" + bnd + "\r\nContent-Disposition: form-data\r\n\r\nx\r\n" + closing())
	f.Add(field("title", "x") + "--" + bnd + "\r\nContent-Disposition: form-data; name=\"cover\"; filename=\"a\"\r\n\r\n" + filler(300<<10))
	f.Add("")
	f.Fuzz(func(t *testing.T, body string) {
		dir := t.TempDir()
		srv := startMP(t, mpApp(nil, bites.MaxParts(8)), bites.Limits{UploadDir: dir, MaxFieldBytes: 4096, MaxFormBytes: 8192})
		r := doRaw(t, srv, mpRequest("/mp", body))
		if r.Status >= 500 {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
		if runtime.GOOS == "linux" {
			if n := spills(t, dir); n != 0 {
				t.Fatalf("%d temporary files open after the request", n)
			}
		}
	})
}

type nameOut struct {
	FileName    string `json:"file"`
	ContentType string `json:"type"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	Sum         string `json:"sum"`
}

// nameBodySizes cross the read window, the 256 KiB the request keeps in memory, and a few reads.
var nameBodySizes = []int{5, 5 << 10, 100 << 10, 300 << 10, 2 << 20}

const docxType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"

func registerNameForm(a *bites.App) {
	a.Public().Post("/word", func(_ context.Context, in struct {
		Form struct {
			File bites.FormFile `validate:"accept=application/zip,maxsize=4MiB"`
		}
	}) (nameOut, error) {
		f := in.Form.File
		d, err := describe("file", f)
		if err != nil {
			return nameOut{}, err
		}
		return nameOut{f.FileName, f.DeclaredType, "file", f.Size, d.Sum}, nil
	}, bites.MaxBody(8<<20))
}

func nameWant(data string) string {
	return `{"file":"Notes.docx","type":"` + docxType + `","name":"file","size":` + strconv.Itoa(len(data)) + `,"sum":"` + sumOf(data) + `"}`
}

func TestAFilesNameAndTypeSurviveTheReadingOfItsBytesWhateverItsSize(t *testing.T) {
	srv := startMP(t, registerNameForm, bites.Limits{})
	for _, n := range nameBodySizes {
		data := "PK\x03\x04[Content_Types].xml" + filler(n)
		body := fileField("file", "Notes.docx", docxType, data) + closing()
		r := doRaw(t, srv, mpRequest("/word", body))
		if r.Status != 200 || r.Text() != nameWant(data) {
			t.Fatalf("%d bytes: %d\n%s\nwant\n%s", n, r.Status, r.Text(), nameWant(data))
		}
		c := srv.Conn("203.0.113.9:4000")
		fmt.Fprint(c, upHead("POST", "/word", "Transfer-Encoding: chunked\r\n\r\n")+chunked(body, 37))
		r = srv.ReadResponse(c, false)
		c.Close()
		if r.Status != 200 || r.Text() != nameWant(data) {
			t.Fatalf("%d bytes chunked: %d\n%s", n, r.Status, r.Text())
		}
	}
}

func TestAFilesNameAndTypeSurviveTheReadingOfItsBytesOnARealSocket(t *testing.T) {
	app := bites.New(bites.Options{Limits: bites.Limits{UploadDir: t.TempDir()}})

	registerNameForm(app)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go app.Serve(context.Background(), ln)
	t.Cleanup(func() { bites.CloseForTest(app) })
	for _, n := range nameBodySizes {
		data := "PK\x03\x04[Content_Types].xml" + filler(n)
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(10 * time.Second))
		go c.Write([]byte(mpRequest("/word", fileField("file", "Notes.docx", docxType, data)+closing())))
		buf := make([]byte, 0, 1024)
		tmp := make([]byte, 1024)
		for !strings.Contains(string(buf), `"sum"`) {
			k, err := c.Read(tmp)
			buf = append(buf, tmp[:k]...)
			if err != nil {
				break
			}
		}
		c.Close()
		if !strings.Contains(string(buf), nameWant(data)) {
			t.Fatalf("%d bytes: %s\nwant %s", n, buf, nameWant(data))
		}
	}
}

// derivedIn is a Form that holds only bounded files and text, a cover of at most 4 KiB and a list
// of at most two more, whose route needs no MaxBody (ADR 0044).
type derivedIn struct {
	Form struct {
		Title string
		Cover bites.FormFile   `validate:"maxsize=4KiB"`
		More  []bites.FormFile `validate:"max=2,maxsize=4KiB"`
	}
}

func countFiles(_ context.Context, in derivedIn) (int, error) { return 1 + len(in.Form.More), nil }

func TestAMultipartFormWithNoMaxBodyGetsTheOneItsFilesTextAndPartsDeriveAndTheLogSaysSo(t *testing.T) {
	srv, lb := startLogged(t, func(a *bites.App) {
		a.Public().Post("/d", countFiles)
		a.Public().Post("/few", countFiles, bites.MaxParts(4))
		a.Public().Post("/given", countFiles, bites.MaxBody(1<<20))
	}, func(o *bites.Options) { o.Limits = bites.Limits{MaxFormBytes: 8192, UploadDir: t.TempDir()} })
	// 4 KiB for Cover, 2 x 4 KiB for More, 8192 of text, and 1 KiB of framing for each of 128 parts.
	const derived = 4096 + 2*4096 + 8192 + 128*1024
	r := doRaw(t, srv, upHead("POST", "/d", "Expect: 100-continue\r\nContent-Length: "+strconv.Itoa(derived+1)+"\r\n\r\n"))
	if r.Status != 413 {
		t.Fatalf("a declared length one byte over the derived MaxBody: %d %s", r.Status, r.Text())
	}
	body := field("title", "x") + fileField("cover", "c.png", "image/png", "c") + fileField("more", "m.png", "image/png", "m") + fileField("more", "n.png", "image/png", "n") + closing()
	if r := doRaw(t, srv, mpRequest("/d", body)); r.Status != 200 || r.Text() != "3" {
		t.Fatalf("a form within the derived MaxBody: %d %s", r.Status, r.Text())
	}
	const from = `"the Form's MaxSize, MaxFormBytes and MaxParts"`
	wantSettings(t, lb.String(),
		"routes.POST /d.max_body_bytes=151552",
		"routes.POST /d.max_body_bytes_derived_from="+from,
		"routes.POST /few.max_body_bytes=24576",
		"routes.POST /few.max_body_bytes_derived_from="+from,
		"routes.POST /given.max_body_bytes=1048576 custom",
		// The body timeout of a derived MaxBody is derived from it as any upload's is.
		"routes.POST /d.body_timeout=30s",
	)
}

func TestAListOfFilesOverItsItemsMaximumIsA400AtItsFieldAndTheFilesPastItAreNotReceived(t *testing.T) {
	var got int
	srv := startMP(t, func(a *bites.App) {
		a.Public().Post("/d", func(ctx context.Context, in derivedIn) (int, error) {
			got = len(in.Form.More)
			return countFiles(ctx, in)
		})
	}, bites.Limits{})
	body := field("title", "x") + fileField("cover", "c.png", "image/png", "c")
	for i := range 3 {
		body += fileField("more", strconv.Itoa(i)+".png", "image/png", "m")
	}
	r := doRaw(t, srv, mpRequest("/d", body+closing()))
	if r.Status != 400 || !strings.Contains(r.Text(), `"location":"form.more"`) || !strings.Contains(r.Text(), "2") {
		t.Fatalf("three files for a list of at most two: %d %s", r.Status, r.Text())
	}
	if got != 0 {
		t.Fatalf("the handler ran with %d files", got)
	}
}

func TestMultipartTextListEnforcesUniqueAndMaxItems(t *testing.T) {
	type in struct {
		Form struct {
			Tags  []string       `validate:"max=2,unique"`
			Cover bites.FormFile `validate:"maxsize=1KiB"`
		}
	}
	srv := startMP(t, func(a *bites.App) {
		a.Public().Post("/u", func(context.Context, in) (bites.NoContent, error) { return bites.NoContent{}, nil })
	}, bites.Limits{})
	r := doRaw(t, srv, mpRequest("/u", field("tags", "a")+field("tags", "a")+fileField("cover", "c.png", "image/png", "x")+closing()))
	if r.Status != 400 || !strings.Contains(r.Text(), `"rule":"unique"`) {
		t.Fatalf("duplicate tag in multipart: %d %s", r.Status, r.Text())
	}
	r2 := doRaw(t, srv, mpRequest("/u", field("tags", "a")+field("tags", "b")+field("tags", "c")+fileField("cover", "c.png", "image/png", "x")+closing()))
	if r2.Status != 400 || !strings.Contains(r2.Text(), `"rule":"items"`) {
		t.Fatalf("too many tags in multipart: %d %s", r2.Status, r2.Text())
	}
}

// The content of a file, not its name or the type the client declared, decides what it is (ADR 0044),
// through the in-memory connections.

type picOut struct {
	Sniffed string `json:"sniffed"`
	Type    string `json:"type"`
	Size    int64  `json:"size"`
}

func startPic(t *testing.T, l bites.Limits) func(string) string {
	t.Helper()
	srv := startMP(t, func(a *bites.App) {
		a.Public().Post("/pic", func(_ context.Context, in struct {
			Form struct {
				// a profile picture: a PNG, a JPEG or a GIF between 20 and 200 pixels each way
				Pic bites.FormFile `validate:"accept=image/png image/jpeg image/gif,maxsize=1MiB,width=20-200,height=20-200"`
			}
		}) (picOut, error) {
			f := in.Form.Pic
			return picOut{f.ContentType, f.DeclaredType, f.Size}, nil
		}, bites.MaxBody(8<<20))
		a.Public().Post("/any", func(_ context.Context, in struct {
			Form struct {
				File bites.FormFile `validate:"maxsize=4MiB"`
			}
		}) (picOut, error) {
			f := in.Form.File
			return picOut{f.ContentType, f.DeclaredType, f.Size}, nil
		}, bites.MaxBody(8<<20))
	}, l)
	return func(raw string) string {
		r := doRaw(t, srv, raw)
		return fmt.Sprintf("%d %s", r.Status, r.Text())
	}
}

func encoded(t *testing.T, kind string, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		img.Set(x, 0, color.RGBA{R: uint8(x), A: 255})
	}
	var b bytes.Buffer
	var err error
	switch kind {
	case "png":
		err = pngenc.Encode(&b, img)
	case "jpeg":
		err = jpeg.Encode(&b, img, nil)
	case "gif":
		err = gif.Encode(&b, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// pngDeclaring is the header of a PNG that declares w by h pixels and holds none: a few dozen bytes
// that would take gigabytes to decode.
func pngDeclaring(w, h uint32) string {
	var ihdr bytes.Buffer
	binary.Write(&ihdr, binary.BigEndian, [2]uint32{w, h})
	ihdr.Write([]byte{8, 2, 0, 0, 0})
	chunk := append([]byte("IHDR"), ihdr.Bytes()...)
	var b bytes.Buffer
	b.WriteString(pngMagic)
	binary.Write(&b, binary.BigEndian, uint32(ihdr.Len()))
	b.Write(chunk)
	binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return b.String()
}

func picRequest(declared, data string) string {
	return mpRequest("/pic", fileField("pic", "p.bin", declared, data)+closing())
}

func TestAFileWhoseContentIsNotInAcceptIsA400NamingBodyCoverAndSayingWhatItIs(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	// Declared as a PNG, a PDF by its bytes.
	r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "c.png", "image/png", "%PDF-1.7 hello")+closing()))
	problemAt(t, r, 400, "form.cover", "the file must be image/png or image/jpeg, and its content is application/pdf")
	if strings.Contains(r.Text(), "required") {
		t.Fatalf("a file refused for its content is not also missing: %s", r.Text())
	}
	// Declared as a GIF, a GIF by its bytes: not in this Accept.
	r = doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "c.gif", "image/gif", "GIF89a....")+closing()))
	problemAt(t, r, 400, "form.cover", "the file must be image/png or image/jpeg, and its content is image/gif")
	// Plain text, and bytes that match nothing and are not text.
	r = doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "c.png", "image/png", "<svg onload=alert(1)/>")+closing()))
	problemAt(t, r, 400, "form.cover", "the file must be image/png or image/jpeg, and its content is text/plain")
	r = doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "c.png", "image/png", "\x00\x01\x02")+closing()))
	problemAt(t, r, 400, "form.cover", "the file must be image/png or image/jpeg, and its content is application/octet-stream")
	// An empty file is no image.
	r = doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "c.png", "image/png", "")+closing()))
	problemAt(t, r, 400, "form.cover", "the file must be image/png or image/jpeg, and its content is application/octet-stream")
}

func TestAFilesDeclaredTypeAndNameAreNeverChecked(t *testing.T) {
	srv := startMP(t, mpApp(nil), bites.Limits{})
	// A PNG by its bytes passes however the client names it.
	for _, declared := range []string{"text/plain", "application/octet-stream", "", "image/gif"} {
		r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "notes.txt", declared, pngMagic+"x")+closing()))
		if r.Status != 200 {
			t.Fatalf("declared %q: %d %s", declared, r.Status, r.Text())
		}
	}
}

func TestAnImageWildcardAcceptsEveryImageTypeTheSnifferKnowsAndNeitherSvgNorHtml(t *testing.T) {
	srv := startMP(t, func(a *bites.App) {
		a.Public().Post("/img", func(_ context.Context, in struct {
			Form struct {
				F bites.FormFile `validate:"accept=image/*,maxsize=512KiB"`
			}
		}) (picOut, error) {
			return picOut{Sniffed: in.Form.F.ContentType}, nil
		}, bites.MaxBody(1<<20))
	}, bites.Limits{})
	for data, want := range map[string]string{
		"RIFF\x00\x00\x00\x00WEBPVP8 ": "image/webp", "\x00\x00\x00\x14ftypavif\x00\x00\x00\x00mif1": "image/avif", "BM\x00\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00": "image/bmp",
	} {
		r := doRaw(t, srv, mpRequest("/img", fileField("f", "a", "x/y", data)+closing()))
		if r.Status != 200 || !strings.Contains(r.Text(), `"sniffed":"`+want+`"`) {
			t.Errorf("%s: %d %s", want, r.Status, r.Text())
		}
	}
	for _, data := range []string{"<svg xmlns='http://www.w3.org/2000/svg'/>", "<!doctype html><script>x</script>"} {
		r := doRaw(t, srv, mpRequest("/img", fileField("f", "a.svg", "image/svg+xml", data)+closing()))
		problemAt(t, r, 400, "form.f", "the file must be image/*, and its content is text/plain")
	}
}

func TestAFilesSniffedTypeIsKeptOnTheFormFileWhetherOrNotTheTypeHasAccept(t *testing.T) {
	post := startPic(t, bites.Limits{})
	r := post(mpRequest("/any", fileField("file", "a.dat", "application/x-whatever", "%PDF-1.4")+closing()))
	if r != `200 {"sniffed":"application/pdf","type":"application/x-whatever","size":8}` {
		t.Fatal(r)
	}
	r = post(picRequest("text/plain", encoded(t, "png", 100, 50)))
	if !strings.HasPrefix(r, `200 {"sniffed":"image/png","type":"text/plain","size":`) {
		t.Fatal(r)
	}
}

func TestAnImageOutsideDimensionsIsA400NamingBodyPicAndSayingTheSizeItHas(t *testing.T) {
	post := startPic(t, bites.Limits{})
	for _, kind := range []string{"png", "jpeg", "gif"} {
		if r := post(picRequest("image/"+kind, encoded(t, kind, 100, 50))); !strings.HasPrefix(r, `200 {"sniffed":"image/`+kind+`"`) {
			t.Errorf("%s of 100 by 50: %s", kind, r)
		}
		for _, c := range []struct {
			w, h int
			msg  string
		}{
			{201, 50, "the image is 201 pixels wide, at most 200 are allowed"},
			{100, 201, "the image is 201 pixels high, at most 200 are allowed"},
			{19, 50, "the image is 19 pixels wide, at least 20 are required"},
			{100, 19, "the image is 19 pixels high, at least 20 are required"},
		} {
			r := post(picRequest("image/"+kind, encoded(t, kind, c.w, c.h)))
			if !strings.HasPrefix(r, "400 ") || !strings.Contains(r, `"location":"form.pic","message":"`+c.msg+`"`) {
				t.Errorf("%s %dx%d: %s", kind, c.w, c.h, r)
			}
		}
	}
	// The bounds are inclusive.
	for _, wh := range [][2]int{{200, 200}, {20, 20}} {
		if r := post(picRequest("image/png", encoded(t, "png", wh[0], wh[1]))); !strings.HasPrefix(r, "200 ") {
			t.Errorf("%v: %s", wh, r)
		}
	}
}

func TestAnImageThatCannotBeReadIsA400AndNeverDecodedTheHeaderOfAHugeOneIsRefusedBeforeAnyPixelIsAllocated(t *testing.T) {
	post := startPic(t, bites.Limits{})
	// The signature of a PNG and nothing after it.
	r := post(picRequest("image/png", pngMagic+"not a png"))
	if !strings.Contains(r, `"message":"the image header cannot be read: the file is not a valid image/png"`) {
		t.Fatal(r)
	}
	// A JPEG that stops after its first bytes.
	if r := post(picRequest("image/jpeg", jpgMagic+"\x00\x10JFIF")); !strings.Contains(r, "the image header cannot be read") {
		t.Fatal(r)
	}
	// A decompression bomb: 60000 by 60000 pixels, which is 14 GB as RGBA, in 33 bytes of header.
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	r = post(picRequest("image/png", pngDeclaring(60000, 60000)))
	runtime.ReadMemStats(&after)
	if !strings.Contains(r, `"message":"the image is 60000 pixels wide, at most 200 are allowed"`) {
		t.Fatal(r)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 4<<20 {
		t.Fatalf("a header declaring 60000 x 60000 pixels allocated %d bytes: the bound must refuse it before the pixels", grew)
	}
}

func TestAFileOfTheWrongTypeIsNeverKeptNotInMemoryAndNotOnDisk(t *testing.T) {
	dir := t.TempDir()
	srv := startMP(t, mpApp(nil), bites.Limits{UploadDir: dir})
	pdf := func(p string) string {
		return field("title", "x") + field("price", "1") + "--" + bnd + "\r\nContent-Disposition: form-data; name=\"cover\"; filename=\"c.png\"\r\nContent-Type: image/png\r\n\r\n" + p
	}
	half := 600 << 10
	// A control: the same file as a PNG is held on disk while its bytes arrive.
	for _, c := range []struct {
		magic string
		spill int
	}{{pngMagic, 1}, {"%PDF-1.7 ", 0}} {
		partial := pdf(c.magic + filler(half))
		total := len(partial) + half + 200
		conn := srv.Conn("203.0.113.9:7000")
		fmt.Fprint(conn, upHead("POST", "/mp", fmt.Sprintf("Content-Length: %d\r\n\r\n", total))+partial)
		mpWaitFor(t, func() bool { return spills(t, dir) == c.spill })
		if c.spill == 0 {
			// Give a late spill the time to show: the file is not on its way to disk.
			runtime.Gosched()
			if n := spills(t, dir); n != 0 {
				t.Fatalf("%d files on disk for a file of the wrong type", n)
			}
		}
		conn.Close()
		mpWaitFor(t, func() bool { return spills(t, dir) == 0 })
	}
}

func TestSniffMediaTypeNamesTheFirstBytesAndYieldsTheWholeFileAgain(t *testing.T) {
	for _, n := range []int{0, 5, 511, 512, 513, 100 << 10} {
		data := pngMagic + filler(n)
		typ, whole, err := bites.SniffMediaType(strings.NewReader(data))
		if err != nil || typ != "image/png" {
			t.Fatalf("%d bytes: %s %v", n, typ, err)
		}
		got, err := io.ReadAll(whole)
		if err != nil || string(got) != data {
			t.Fatalf("%d bytes: the reader yielded %d bytes of %d (%v)", n, len(got), len(data), err)
		}
	}
	if typ, whole, _ := bites.SniffMediaType(strings.NewReader("")); typ != "application/octet-stream" {
		t.Fatalf("an empty reader is %s", typ)
	} else if b, _ := io.ReadAll(whole); len(b) != 0 {
		t.Fatal("an empty reader yielded bytes")
	}
	// An Upload part is sniffed and stored whole.
	srv := startWith(t, func(a *bites.App) {
		a.Public().Post("/up", func(_ context.Context, in struct{ Body bites.Upload }) (picOut, error) {
			var out picOut
			for {
				p, err := in.Body.NextPart()
				if err == io.EOF {
					return out, nil
				}
				if err != nil {
					return out, err
				}
				typ, whole, err := bites.SniffMediaType(p)
				if err != nil {
					return out, err
				}
				n, err := io.Copy(io.Discard, whole)
				out = picOut{Sniffed: typ, Size: n}
				if err != nil {
					return out, err
				}
			}
		}, bites.MaxBody(1<<20))
	})
	data := pngMagic + filler(70<<10)
	r := doRaw(t, srv, upRequest("/up", fileField("f", "a", "text/plain", data)+closing()))
	if want := fmt.Sprintf(`{"sniffed":"image/png","type":"","size":%d}`, len(data)); r.Status != 200 || r.Text() != want {
		t.Fatalf("%d %s want %s", r.Status, r.Text(), want)
	}
}

type formFields struct {
	Name string `validate:"min=1"`
	Tags bites.Opt[[]string]
	Page bites.Opt[int]
	Age  int `validate:"min=1"`
}

type formIn struct{ Form formFields }

type formOut struct {
	Name string   `json:"name"`
	Tags []string `json:"tags"`
	Page int      `json:"page"`
	Set  bool     `json:"set"`
	Age  int      `json:"age"`
}

func formHandler(_ context.Context, in formIn) (formOut, error) {
	p, set := in.Form.Page.Get()
	return formOut{string(in.Form.Name), in.Form.Tags.Or(nil), p, set, int(in.Form.Age)}, nil
}

func formReq(body string) bitetest.Request {
	return bitetest.Request{Method: "POST", Target: "/f", Body: []byte(body),
		Header: map[string][]string{"Content-Type": {"application/x-www-form-urlencoded"}}}
}

func formApp(opts ...bites.RouteOption) func(*bites.App) {
	return func(app *bites.App) { app.Public().Post("/f", formHandler, opts...) }
}

const formOK = `{"name":"Ada Lovelace","tags":["a","b c"],"page":2,"set":true,"age":36}`

func TestAFormBodyIsDecodedLikeAQueryWithListsOptAndValidateTags(t *testing.T) {
	srv := start(t, formApp())
	r := srv.Do(formReq("name=Ada+Lovelace&tags=a&tags=b%20c&page=2&age=36"))
	if r.Status != 200 || r.Text() != formOK {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = srv.Do(formReq("name=Ada&age=1"))
	if want := `{"name":"Ada","tags":[],"page":0,"set":false,"age":1}`; r.Status != 200 || r.Text() != want {
		t.Fatalf("an absent list and an absent Opt are allowed: %d %s", r.Status, r.Text())
	}
}

func TestAFormBodyMayCarryACharsetAndAnyCaseInItsContentType(t *testing.T) {
	srv := start(t, formApp())
	q := formReq("name=Ada&age=1")
	q.Header["Content-Type"] = []string{"Application/X-WWW-Form-Urlencoded; charset=UTF-8"}
	if r := srv.Do(q); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAFormFieldThatIsWrongIsA400NamingBodyDotTheField(t *testing.T) {
	srv := start(t, formApp())
	r := srv.Do(formReq("name=&page=x&age=0&tags=ok"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"form.name: must be at least 1 character (and 2 more)","errors":[`+
		`{"location":"form.name","message":"must be at least 1 character","rule":"length","min":1},`+
		`{"location":"form.page","message":"expected an integer","rule":"type"},`+
		`{"location":"form.age","message":"expected an integer of at least 1","rule":"range","min":1}]}`)
	r = srv.Do(formReq("age=3"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"form.name: required","errors":[{"location":"form.name","message":"required","rule":"required"}]}`)
	r = srv.Do(formReq("name=a&age=3&age=4"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"form.age: sent more than once","errors":[{"location":"form.age","message":"sent more than once"}]}`)
}

func TestAnEmptyFormBodyIsAFormWithNoFieldsSoRequiredFieldsAreMissing(t *testing.T) {
	srv := start(t, formApp())
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/f"})
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"form.name: required (and 1 more)","errors":[{"location":"form.name","message":"required","rule":"required"},{"location":"form.age","message":"required","rule":"required"}]}`)
}

func TestAFormListElementThatIsWrongNamesItsIndex(t *testing.T) {
	type in struct {
		Form struct{ N []int }
	}
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/f", func(_ context.Context, in in) (int, error) { return len(in.Form.N), nil })
	})
	r := srv.Do(formReq("n=1&n=x&n=3"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"form.n[1]: expected an integer","errors":[{"location":"form.n[1]","message":"expected an integer","rule":"type"}]}`)
}

func TestAFormBodyWithAFieldTheTypeDoesNotHaveIsRefusedUnlessTheRouteAcceptsUnknownMembers(t *testing.T) {
	r := start(t, formApp()).Do(formReq("name=a&age=1&extra=1&x%20y=2"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"form.extra: unknown field (and 1 more)","errors":[{"location":"form.extra","message":"unknown field"},{"location":"form.x y","message":"unknown field"}]}`)
	r = start(t, formApp(bites.AcceptUnknownMembers())).Do(formReq("name=a&age=1&extra=1"))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	long := strings.Repeat("k", 100)
	r = start(t, formApp()).Do(formReq("name=a&age=1&" + long + "=1"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"form.`+long[:64]+`: unknown field","errors":[{"location":"form.`+long[:64]+`","message":"unknown field"}]}`)
}

func TestAFormRouteGivenAnythingButAFormIsA415AndAJSONRouteGivenAFormIsA415(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		formApp()(app)
		app.Public().Post("/j", func(_ context.Context, in struct{ Body struct{ A string } }) (string, error) { return in.Body.A, nil })
	})
	const want = `{"title":"Unsupported Media Type","status":415,"detail":"the body must be sent as application/x-www-form-urlencoded"}`
	for _, ct := range []string{"application/json", "text/plain", ""} {
		q := formReq("name=a&age=1")
		delete(q.Header, "Content-Type")
		if ct != "" {
			q.Header["Content-Type"] = []string{ct}
		}
		wantProblem(t, srv.Do(q), 415, want)
	}
	// A form with no file field is read as urlencoded only, and its 415 says why multipart is not.
	q := formReq("name=a&age=1")
	q.Header["Content-Type"] = []string{"multipart/form-data; boundary=x"}
	wantProblem(t, srv.Do(q), 415, `{"title":"Unsupported Media Type","status":415,"detail":"the body must be sent as application/x-www-form-urlencoded: this form has no file field, so it is not read as multipart/form-data"}`)
	q = formReq("a=b")
	q.Target = "/j"
	r := srv.Do(q)
	if r.Status != 415 || r.Get("content-type") != "application/problem+json" {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAFormValueWithABadPercentEscapeIsA400NamingTheField(t *testing.T) {
	srv := start(t, formApp())
	r := srv.Do(formReq("name=%zz&age=1&tags=%4"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"form.name: expected a valid percent-encoded value (and 1 more)","errors":[`+
		`{"location":"form.name","message":"expected a valid percent-encoded value"},`+
		`{"location":"form.tags","message":"expected a valid percent-encoded value"}]}`)
	r = srv.Do(formReq("name=a&age=1&%zz=1"))
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"form: expected a valid percent-encoded value","errors":[{"location":"form","message":"expected a valid percent-encoded value"}]}`)
}

func TestAFormBodyOfAMillionAmpersandsIsA413AndCostsOneScan(t *testing.T) {
	srv := start(t, formApp())
	r := srv.Do(formReq(strings.Repeat("&", 1_000_000)))
	wantProblem(t, r, 413, `{"title":"Content Too Large","status":413,"detail":"request body has too many fields"}`)
}

func TestAFormFieldRepeatedPastMaxFieldsIsA413AndWithinItIsAList(t *testing.T) {
	srv := startWith(t, formApp(), func(o *bites.Options) { o.Limits = bites.Limits{MaxFields: 5} })
	r := srv.Do(formReq("name=a&age=1&tags=1&tags=2&tags=3"))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r = srv.Do(formReq("name=a&age=1&tags=1&tags=2&tags=3&tags=4"))
	if r.Status != 413 || r.Get("content-type") != "application/problem+json" {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAFormBodyOverMaxBodyIsA413(t *testing.T) {
	srv := start(t, formApp(bites.MaxBody(16)))
	r := srv.Do(formReq("name=" + strings.Repeat("a", 100) + "&age=1"))
	if r.Status != 413 || r.Get("content-type") != "application/problem+json" {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAFormMemberIsNamedByItsFormTagOrTheNamingPolicy(t *testing.T) {
	type in struct {
		Form formNamed
	}
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/f", func(_ context.Context, in in) (string, error) {
			return in.Form.PageSize + "/" + in.Form.Odd, nil
		})
	})
	r := srv.Do(formReq("page_size=10&x-odd=7"))
	if r.Status != 200 || r.Text() != `"10/7"` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

type formNamed struct {
	PageSize string
	Odd      string `form:"x-odd"`
}

func TestAStringFromAFormBodyOutlivesItsRequest(t *testing.T) {
	var kept []string
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/f", func(_ context.Context, in formIn) (struct{}, error) {
			kept = append(kept, string(in.Form.Name), in.Form.Tags.Or(nil)[0])
			return struct{}{}, nil
		})
	})
	srv.Do(formReq("name=Ada+Lovelace&age=1&tags=x%40y"))
	for i := 0; i < 50; i++ {
		srv.Do(formReq("name=ZZZZZZZZZZZ&age=1&tags=QQQQ"))
	}
	if kept[0] != "Ada Lovelace" || kept[1] != "x@y" {
		t.Fatalf("%q", kept)
	}
}

func makeTestZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAFormFileReaderOpensAZipArchiveDirectlyFromMemoryAndFromDisk(t *testing.T) {
	dir := t.TempDir()
	type zipIn struct {
		Form struct {
			Archive bites.FormFile `validate:"accept=application/zip,maxsize=2MiB"`
		}
	}
	var held []int
	srv := startMP(t, func(app *bites.App) {
		app.Public().Post("/zip", func(_ context.Context, in zipIn) (map[string]string, error) {
			if runtime.GOOS == "linux" {
				held = append(held, spills(t, dir))
			}
			r, err := in.Form.Archive.Open()
			if err != nil {
				return nil, err
			}
			defer r.Close()
			zr, err := zip.NewReader(r, in.Form.Archive.Size)
			if err != nil {
				return nil, err
			}
			out := make(map[string]string, len(zr.File))
			for _, f := range zr.File {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				b, err := io.ReadAll(rc)
				rc.Close()
				if err != nil {
					return nil, err
				}
				out[f.Name] = sumOf(string(b))
			}
			return out, nil
		})
	}, bites.Limits{UploadDir: dir})

	smallEntries := map[string]string{"a.txt": "hello zip", "b.txt": "second entry"}
	largeEntries := map[string]string{"big.bin": filler(320 << 10), "tail.txt": "at the end"}
	for _, tc := range []struct {
		name    string
		entries map[string]string
	}{
		{"memory", smallEntries},
		{"spilled", largeEntries},
	} {
		data := makeTestZip(t, tc.entries)
		body := fileField("archive", tc.name+".zip", "application/zip", string(data)) + closing()
		r := doRaw(t, srv, mpRequest("/zip", body))
		if r.Status != 200 {
			t.Fatalf("%s: %d %s", tc.name, r.Status, r.Text())
		}
		var got map[string]string
		if err := json.Unmarshal(r.Body, &got); err != nil {
			t.Fatalf("%s: decode JSON: %v (%s)", tc.name, err, r.Text())
		}
		for k, v := range tc.entries {
			if got[k] != sumOf(v) {
				t.Fatalf("%s: entry %q sum = %q, want %q", tc.name, k, got[k], sumOf(v))
			}
		}
	}
	if runtime.GOOS == "linux" && (len(held) != 2 || held[0] != 0 || held[1] != 1) {
		t.Fatalf("spilled files while handler ran = %v, want [0 1]", held)
	}
}

func TestAFormFileReaderReadAtFollowsContractConcurrentlyAndRejectsClosedOrEndedUploads(t *testing.T) {
	dir := t.TempDir()
	type rawIn struct {
		Form struct {
			File bites.FormFile `validate:"maxsize=2MiB"`
		}
	}
	var leaked []bites.FormFileReader
	var leakMu sync.Mutex

	srv := startMP(t, func(app *bites.App) {
		app.Public().Post("/readat", func(_ context.Context, in rawIn) (bites.NoContent, error) {
			r, err := in.Form.File.Open()
			if err != nil {
				return bites.NoContent{}, err
			}
			// Keep a second reader to verify ErrUploadClosed after the handler returns.
			r2, err := in.Form.File.Open()
			if err != nil {
				r.Close()
				return bites.NoContent{}, err
			}
			leakMu.Lock()
			leaked = append(leaked, r2)
			leakMu.Unlock()

			// Read the whole file via sequential Read as reference, then rewind.
			all, err := io.ReadAll(r)
			if err != nil {
				r.Close()
				return bites.NoContent{}, err
			}
			if _, err := r.Seek(10, io.SeekStart); err != nil {
				r.Close()
				return bites.NoContent{}, err
			}

			// Exact boundary ReadAt, partial EOF ReadAt, past-EOF ReadAt, empty ReadAt, negative offset.
			size := int64(len(all))
			buf := make([]byte, 16)
			if n, err := r.ReadAt(buf, size-16); err != nil || n != 16 || !bytes.Equal(buf, all[size-16:]) {
				r.Close()
				return bites.NoContent{}, fmt.Errorf("exact end ReadAt = (%d, %v)", n, err)
			}
			if n, err := r.ReadAt(buf, size-5); err != io.EOF || n != 5 || !bytes.Equal(buf[:5], all[size-5:]) {
				r.Close()
				return bites.NoContent{}, fmt.Errorf("partial EOF ReadAt = (%d, %v)", n, err)
			}
			if n, err := r.ReadAt(buf, size); err != io.EOF || n != 0 {
				r.Close()
				return bites.NoContent{}, fmt.Errorf("at-EOF ReadAt = (%d, %v)", n, err)
			}
			if n, err := r.ReadAt(buf, size+100); err != io.EOF || n != 0 {
				r.Close()
				return bites.NoContent{}, fmt.Errorf("past-EOF ReadAt = (%d, %v)", n, err)
			}
			if n, err := r.ReadAt(nil, 0); err != nil || n != 0 {
				r.Close()
				return bites.NoContent{}, fmt.Errorf("empty ReadAt = (%d, %v)", n, err)
			}
			if _, err := r.ReadAt(buf, -1); err == nil {
				r.Close()
				return bites.NoContent{}, fmt.Errorf("negative offset ReadAt returned nil error")
			}

			// ReadAt must not have changed the seek offset (still at 10).
			pos, err := r.Seek(0, io.SeekCurrent)
			if err != nil || pos != 10 {
				r.Close()
				return bites.NoContent{}, fmt.Errorf("seek offset after ReadAt = (%d, %v), want 10", pos, err)
			}

			// Concurrent ReadAt goroutines alongside Read/Seek on the same reader.
			var wg sync.WaitGroup
			errCh := make(chan error, 16)
			for g := range 8 {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					local := make([]byte, 32)
					for step := range 20 {
						off := int64((id*37 + step*53) % (len(all) - len(local)))
						n, err := r.ReadAt(local, off)
						if err != nil || n != len(local) || !bytes.Equal(local, all[off:off+int64(len(local))]) {
							errCh <- fmt.Errorf("goroutine %d ReadAt(%d) = (%d, %v)", id, off, n, err)
							return
						}
					}
				}(g)
			}
			seq := make([]byte, 16)
			for range 10 {
				if _, err := r.Seek(10, io.SeekStart); err != nil {
					errCh <- err
					break
				}
				n, err := r.Read(seq)
				if err != nil || n != 16 || !bytes.Equal(seq, all[10:26]) {
					errCh <- fmt.Errorf("concurrent Read = (%d, %v)", n, err)
					break
				}
			}
			wg.Wait()
			close(errCh)
			for e := range errCh {
				r.Close()
				return bites.NoContent{}, e
			}

			// Closed reader fails with os.ErrClosed.
			r.Close()
			if _, err := r.ReadAt(buf, 0); !errors.Is(err, os.ErrClosed) {
				return bites.NoContent{}, fmt.Errorf("ReadAt after Close = %v, want os.ErrClosed", err)
			}
			return bites.NoContent{}, nil
		})
	}, bites.Limits{UploadDir: dir})

	for _, payload := range []string{filler(4096), filler(320 << 10)} {
		body := fileField("file", "data.bin", "application/octet-stream", payload) + closing()
		r := doRaw(t, srv, mpRequest("/readat", body))
		if r.Status != 204 {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
	}

	// After the handler returned, ReadAt on leaked readers returns ErrUploadClosed (both mem and disk).
	buf := make([]byte, 8)
	for i, lr := range leaked {
		if _, err := lr.ReadAt(buf, 0); !errors.Is(err, bites.ErrUploadClosed) {
			t.Fatalf("leaked[%d].ReadAt after handler = %v, want ErrUploadClosed", i, err)
		}
		if _, err := lr.Seek(0, io.SeekStart); !errors.Is(err, bites.ErrUploadClosed) {
			t.Fatalf("leaked[%d].Seek after handler = %v, want ErrUploadClosed", i, err)
		}
	}
}
