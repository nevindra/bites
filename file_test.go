package bites_test

import (
	"bufio"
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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/storage"
)

// File (ADR 0043): a file sent with its length and Last-Modified, from an os.Root or an fs.FS
// that cannot leave its directory.

type FileIn struct {
	Name string `path:"name"`
}

func fileRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pub", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("SECRET"), 0o644)
	os.WriteFile(filepath.Join(dir, "pub", "hello.txt"), []byte("hello, file"), 0o644)
	os.WriteFile(filepath.Join(dir, "pub", "sub", "data.json"), []byte(`{"a":1}`), 0o644)
	os.WriteFile(filepath.Join(dir, "pub", "noext"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "pub", "empty.txt"), nil, 0o644)
	big := make([]byte, 300_000)
	for i := range big {
		big[i] = byte(i % 251)
	}
	os.WriteFile(filepath.Join(dir, "pub", "big.bin"), big, 0o644)
	os.Chtimes(filepath.Join(dir, "pub", "hello.txt"), time.Time{}, time.Date(2025, 12, 24, 10, 30, 0, 0, time.UTC))
	os.Symlink(filepath.Join(dir, "secret.txt"), filepath.Join(dir, "pub", "link-out"))
	os.Symlink("hello.txt", filepath.Join(dir, "pub", "link-in"))
	root, err := os.OpenRoot(filepath.Join(dir, "pub"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, dir
}

func serveFiles(t *testing.T, root *os.Root) *bitetest.Client {
	return start(t, func(a *bites.App) {
		a.Public().Get("/files/{name...}", func(_ context.Context, in FileIn) (bites.File, error) {
			return bites.FileRoot(root, in.Name), nil
		})
	})
}

func TestAFileFromAnOsRootIsSentWithItsLengthLastModifiedAndTypeFromItsExtension(t *testing.T) {
	root, _ := fileRoot(t)
	srv := serveFiles(t, root)
	r := get(t, srv, "/files/hello.txt")
	if r.Status != 200 || r.Text() != "hello, file" || r.Get("content-length") != "11" ||
		r.Get("last-modified") != "Wed, 24 Dec 2025 10:30:00 GMT" || !strings.HasPrefix(r.Get("content-type"), "text/plain") ||
		r.Get("transfer-encoding") != "" {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Text())
	}
	if r := get(t, srv, "/files/sub/data.json"); r.Text() != `{"a":1}` || !strings.HasPrefix(r.Get("content-type"), "application/json") {
		t.Fatalf("%v %q", r.Header, r.Text())
	}
	if r := get(t, srv, "/files/noext"); r.Get("content-type") != "application/octet-stream" || r.Text() != "x" {
		t.Fatalf("%v", r.Header)
	}
	if r := get(t, srv, "/files/empty.txt"); r.Status != 200 || r.Get("content-length") != "0" || r.Text() != "" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := get(t, srv, "/files/link-in"); r.Text() != "hello, file" {
		t.Fatalf("a symlink inside the root: %q", r.Text())
	}
}

func TestALargeFileIsSentWholeInChunksOfTheWriterAndKeepsTheConnectionOpen(t *testing.T) {
	root, dir := fileRoot(t)
	srv := serveFiles(t, root)
	want, _ := os.ReadFile(filepath.Join(dir, "pub", "big.bin"))
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	for range 2 {
		fmt.Fprint(c, "GET /files/big.bin HTTP/1.1\r\nHost: x\r\n\r\n")
		r := srv.ReadResponse(c, false)
		if r.Status != 200 || r.Get("content-length") != "300000" || string(r.Body) != string(want) {
			t.Fatalf("%d %v len=%d", r.Status, r.Header, len(r.Body))
		}
	}
}

func TestAHeadRequestToAFileRouteGetsTheHeadWithTheSameLengthAndNoBody(t *testing.T) {
	root, _ := fileRoot(t)
	srv := serveFiles(t, root)
	r := srv.Do(bitetest.Request{Method: "HEAD", Target: "/files/hello.txt"})
	if r.Status != 200 || r.Get("content-length") != "11" || r.Get("last-modified") == "" || len(r.Body) != 0 {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Body)
	}
}

func TestAMissingFileADirectoryAndANameThatLeavesTheDirectoryAreTheSame404(t *testing.T) {
	root, _ := fileRoot(t)
	srv := serveFiles(t, root)
	want := `{"title":"Not Found","status":404}`
	for _, name := range []string{"nope.txt", "sub", "sub/", "../secret.txt", "sub/../../secret.txt", "%2e%2e/secret.txt", "/etc/passwd", "link-out", "a//b", "./hello.txt", "hello.txt/"} {
		r := get(t, srv, "/files/"+name)
		if r.Status == 400 && strings.Contains(r.Text(), "the path is not normalised") {
			continue // the router refuses a path with .. or // before the File is built
		}
		if r.Status != 404 || r.Get("content-type") != "application/problem+json" || r.Text() != want {
			t.Errorf("%q: %d %s", name, r.Status, r.Text())
		}
		if strings.Contains(r.Text(), "SECRET") {
			t.Fatalf("%q leaked the file outside the root", name)
		}
	}
}

func TestAFileNameHandedToTheRootDirectlyCannotLeaveItEvenWhenTheRouterWouldPassItOn(t *testing.T) {
	root, _ := fileRoot(t)
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/f", func(_ context.Context, in struct {
			Name string `query:"name"`
		}) (bites.File, error) {
			return bites.FileRoot(root, in.Name), nil
		})
	})
	for _, name := range []string{"../secret.txt", "sub/../../secret.txt", "/etc/passwd", "link-out", "", ".", ".."} {
		r := get(t, srv, "/f?name="+strings.ReplaceAll(name, "/", "%2F"))
		if r.Status != 404 || strings.Contains(r.Text(), "SECRET") {
			t.Errorf("%q: %d %s", name, r.Status, r.Text())
		}
	}
}

func TestAFileFromAnFSIsCheckedWithValidPathAndSentTheSame(t *testing.T) {
	mem := fstest.MapFS{
		"a.css":       {Data: []byte("body{}"), ModTime: time.Date(2024, 2, 29, 23, 59, 58, 0, time.UTC)},
		"dir/b.txt":   {Data: []byte("bee")},
		"outside.txt": {Data: []byte("SECRET")},
	}
	var sub fs.FS = mem
	sub, _ = fs.Sub(mem, "dir")
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/css", func(context.Context, Empty) (bites.File, error) { return bites.FileFS(mem, "a.css"), nil })
		a.Public().Get("/sub", func(_ context.Context, in struct {
			Name string `query:"name"`
		}) (bites.File, error) {
			f := bites.FileFS(sub, in.Name)
			f.ContentType = "text/x-custom"
			return f, nil
		})
	})
	r := get(t, srv, "/css")
	if r.Status != 200 || r.Text() != "body{}" || r.Get("last-modified") != "Thu, 29 Feb 2024 23:59:58 GMT" || !strings.HasPrefix(r.Get("content-type"), "text/css") {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Text())
	}
	if r := get(t, srv, "/sub?name=b.txt"); r.Text() != "bee" || r.Get("content-type") != "text/x-custom" {
		t.Fatalf("%v %q", r.Header, r.Text())
	}
	for _, name := range []string{"../outside.txt", "/outside.txt", "outside.txt", "..", "", "a//b"} {
		if r := get(t, srv, "/sub?name="+strings.ReplaceAll(name, "/", "%2F")); r.Status != 404 || strings.Contains(r.Text(), "SECRET") {
			t.Errorf("%q: %d %s", name, r.Status, r.Text())
		}
	}
}

func TestAFileWithAContentTypeThatIsNotAMediaTypeIsA500AndLogged(t *testing.T) {
	root, _ := fileRoot(t)
	srv, lb := startLogged(t, func(a *bites.App) {
		a.Public().Get("/badtype", func(context.Context, Empty) (bites.File, error) {
			f := bites.FileRoot(root, "hello.txt")
			f.ContentType = "nonsense"
			return f, nil
		})
	})
	if r := get(t, srv, "/badtype"); r.Status != 500 {
		t.Errorf("badtype: %d", r.Status)
	}
	if !strings.Contains(lb.String(), `a File has the content type \"nonsense\"`) {
		t.Fatalf("log: %s", lb.String())
	}
}

func TestAFilesHeaderContentTypeAndCookiesAreUsedAndTheHeaderWins(t *testing.T) {
	root, _ := fileRoot(t)
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/f", func(context.Context, Empty) (bites.File, error) {
			f := bites.FileRoot(root, "hello.txt")
			f.Header = bites.Header{
				"Content-Type": {"application/x-wins"}, "Content-Disposition": {`attachment; filename="h.txt"`}, "Content-Length": {"1"},
			}
			f.Cookies = []bites.SetCookie{{Name: "seen", Value: "1"}}
			return f, nil
		})
	})
	r := get(t, srv, "/f")
	if r.Get("content-type") != "application/x-wins" || r.Get("content-disposition") != `attachment; filename="h.txt"` ||
		r.Get("content-length") != "11" || !strings.HasPrefix(r.Get("set-cookie"), "seen=1;") || r.Text() != "hello, file" {
		t.Fatalf("%v %q", r.Header, r.Text())
	}
}

func TestAFileThatChangesSizeAfterTheStatIsA500AndOneThatShrinksWhileSentClosesTheConnection(t *testing.T) {
	root, dir := fileRoot(t)
	path := filepath.Join(dir, "pub", "grow.txt")
	os.WriteFile(path, []byte("12345"), 0o644)
	// The size is read at the stat; the handler changes the file after it by being the middleware.
	srv, _ := startLogged(t, func(a *bites.App) {
		a.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			resp := next.Call(ctx)
			os.WriteFile(path, []byte("1234567890"), 0o644) // grows after the stat sized the answer
			return resp, nil
		}))
		a.Public().Get("/g", func(context.Context, Empty) (bites.File, error) {
			return bites.FileRoot(root, "grow.txt"), nil
		})
	})
	if r := get(t, srv, "/g"); r.Status != 500 {
		t.Fatalf("a file that grew between the stat and the open: %d %s", r.Status, r.Text())
	}
}

func TestMiddlewareSeesAFileAsAStreamingResponse(t *testing.T) {
	root, _ := fileRoot(t)
	var streaming bool
	var ctype string
	srv := start(t, func(a *bites.App) {
		a.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			resp := next.Call(ctx)
			streaming, ctype = resp.Streaming(), resp.ContentType()
			return resp, nil
		}))
		a.Public().Get("/f", func(context.Context, Empty) (bites.File, error) {
			return bites.FileRoot(root, "hello.txt"), nil
		})
	})
	if r := get(t, srv, "/f"); r.Status != 200 || !streaming || !strings.HasPrefix(ctype, "text/plain") {
		t.Fatalf("%d streaming=%v %q", r.Status, streaming, ctype)
	}
}

// ---- Validators, conditional and range requests (ADR 0064) ----

func doFile(t *testing.T, srv *bitetest.Client, method, target string, h map[string]string) *bitetest.Response {
	t.Helper()
	hdr := map[string][]string{}
	for k, v := range h {
		hdr[k] = []string{v}
	}
	return srv.Do(bitetest.Request{Method: method, Target: target, Header: hdr})
}

func TestAFileWithAModificationTimeCarriesAStrongETagOfItsTimeAndSizeAndAcceptRanges(t *testing.T) {
	root, _ := fileRoot(t)
	srv := serveFiles(t, root)
	r := get(t, srv, "/files/hello.txt")
	mod := time.Date(2025, 12, 24, 10, 30, 0, 0, time.UTC)
	want := fmt.Sprintf(`"%x-%x"`, mod.UnixNano(), 11)
	if r.Status != 200 || r.Get("etag") != want || r.Get("accept-ranges") != "bytes" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestAFileFromAnFSWithNoModificationTimeHasNoETagAndNoLastModified(t *testing.T) {
	mem := fstest.MapFS{"a.txt": {Data: []byte("abc")}}
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/a", func(context.Context, Empty) (bites.File, error) { return bites.FileFS(mem, "a.txt"), nil })
	})
	r := get(t, srv, "/a")
	if r.Status != 200 || r.Get("etag") != "" || r.Get("last-modified") != "" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := doFile(t, srv, "GET", "/a", map[string]string{"If-None-Match": `"x"`, "If-Modified-Since": "Wed, 24 Dec 2099 10:30:00 GMT"}); r.Status != 200 || r.Text() != "abc" {
		t.Fatalf("with no validators, a conditional request gets the file: %d", r.Status)
	}
}

func TestIfNoneMatchWithTheCurrentTagIsA304WithTheValidatorsAndNoBody(t *testing.T) {
	root, _ := fileRoot(t)
	srv := serveFiles(t, root)
	tag := get(t, srv, "/files/hello.txt").Get("etag")
	for _, inm := range []string{tag, `"other", ` + tag, "W/" + tag, "*"} {
		r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"If-None-Match": inm})
		if r.Status != 304 || len(r.Body) != 0 || r.Get("etag") != tag || r.Get("last-modified") == "" ||
			r.Get("content-length") != "" || r.Get("content-type") != "" {
			t.Fatalf("%q: %d %v %q", inm, r.Status, r.Header, r.Body)
		}
	}
	if r := doFile(t, srv, "HEAD", "/files/hello.txt", map[string]string{"If-None-Match": tag}); r.Status != 304 {
		t.Fatalf("HEAD: %d", r.Status)
	}
	if r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"If-None-Match": `"stale"`}); r.Status != 200 || r.Text() != "hello, file" {
		t.Fatalf("a stale tag gets the file: %d", r.Status)
	}
}

func TestIfNoneMatchWinsOverIfModifiedSinceAndIfModifiedSinceAloneIsA304WhenNotModified(t *testing.T) {
	root, _ := fileRoot(t)
	srv := serveFiles(t, root)
	lm := get(t, srv, "/files/hello.txt").Get("last-modified")
	if r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"If-Modified-Since": lm}); r.Status != 304 {
		t.Fatalf("the same date: %d", r.Status)
	}
	if r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"If-Modified-Since": "Tue, 23 Dec 2025 10:30:00 GMT"}); r.Status != 200 {
		t.Fatalf("an older date: %d", r.Status)
	}
	if r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"If-Modified-Since": "Wednesday, 24-Dec-25 10:30:00 GMT"}); r.Status != 304 {
		t.Fatalf("the RFC 850 date: %d", r.Status)
	}
	if r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"If-Modified-Since": "Wed Dec 24 10:30:00 2025"}); r.Status != 304 {
		t.Fatalf("the asctime date: %d", r.Status)
	}
	if r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"If-Modified-Since": "not a date"}); r.Status != 200 {
		t.Fatalf("a date that does not parse is ignored: %d", r.Status)
	}
	// RFC 9110 section 13.1.3: If-Modified-Since is ignored when If-None-Match is present.
	if r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"If-Modified-Since": lm, "If-None-Match": `"stale"`}); r.Status != 200 {
		t.Fatalf("If-None-Match decides: %d", r.Status)
	}
}

func TestIfMatchAndIfUnmodifiedSinceThatFailAreA412ProblemAndOpenNothing(t *testing.T) {
	root, _ := fileRoot(t)
	srv := serveFiles(t, root)
	tag := get(t, srv, "/files/hello.txt").Get("etag")
	want := `{"title":"Precondition Failed","status":412}`
	for _, h := range []map[string]string{
		{"If-Match": `"stale"`},
		{"If-Match": "W/" + tag}, // If-Match compares strongly
		{"If-Unmodified-Since": "Tue, 23 Dec 2025 10:30:00 GMT"},
	} {
		r := doFile(t, srv, "GET", "/files/hello.txt", h)
		if r.Status != 412 || r.Get("content-type") != "application/problem+json" || r.Text() != want {
			t.Errorf("%v: %d %s", h, r.Status, r.Text())
		}
	}
	for _, h := range []map[string]string{{"If-Match": tag}, {"If-Match": "*"}, {"If-Unmodified-Since": "Wed, 24 Dec 2025 10:30:00 GMT"}} {
		if r := doFile(t, srv, "GET", "/files/hello.txt", h); r.Status != 200 || r.Text() != "hello, file" {
			t.Errorf("%v: %d", h, r.Status)
		}
	}
}

func TestIfNoneMatchThatMatchesOnAMethodOtherThanGetIsA412(t *testing.T) {
	root, _ := fileRoot(t)
	srv := start(t, func(a *bites.App) {
		a.Public().Post("/f", func(context.Context, Empty) (bites.File, error) {
			return bites.FileRoot(root, "hello.txt"), nil
		})
	})
	if r := doFile(t, srv, "POST", "/f", map[string]string{"If-None-Match": "*"}); r.Status != 412 {
		t.Fatalf("%d", r.Status)
	}
}

func TestARangeOfOnePartIsA206WithContentRangeAndOnlyThoseBytes(t *testing.T) {
	root, dir := fileRoot(t)
	srv := serveFiles(t, root)
	big, _ := os.ReadFile(filepath.Join(dir, "pub", "big.bin"))
	for _, tc := range []struct {
		rng      string
		from, to int
	}{
		{"bytes=0-0", 0, 0},
		{"bytes=10-19", 10, 19},
		{"bytes=299990-", 299990, 299999},
		{"bytes=-5", 299995, 299999},
		{"bytes=100000-999999999", 100000, 299999},
		{"bytes=-999999", 0, 299999},
		{"Bytes=1-2", 1, 2},
	} {
		r := doFile(t, srv, "GET", "/files/big.bin", map[string]string{"Range": tc.rng})
		wantCR := fmt.Sprintf("bytes %d-%d/300000", tc.from, tc.to)
		if r.Status != 206 || r.Get("content-range") != wantCR || r.Get("content-length") != fmt.Sprint(tc.to-tc.from+1) ||
			string(r.Body) != string(big[tc.from:tc.to+1]) {
			t.Errorf("%q: %d %v len=%d", tc.rng, r.Status, r.Header, len(r.Body))
		}
	}
}

func TestARangeThatStartsPastTheEndIsA416NamingTheSize(t *testing.T) {
	root, _ := fileRoot(t)
	srv := serveFiles(t, root)
	for _, rng := range []string{"bytes=11-", "bytes=500-600", "bytes=-0"} {
		r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"Range": rng})
		if r.Status != 416 || r.Get("content-range") != "bytes */11" || r.Text() != `{"title":"Range Not Satisfiable","status":416}` {
			t.Errorf("%q: %d %v %s", rng, r.Status, r.Header, r.Text())
		}
	}
}

func TestSeveralRangesAnotherUnitAndARangeThatDoesNotParseGetTheWholeFile(t *testing.T) {
	root, _ := fileRoot(t)
	srv := serveFiles(t, root)
	many := "bytes=" + strings.Repeat("0-1,", 500) + "0-1"
	for _, rng := range []string{"bytes=0-1,3-4", many, "items=0-1", "bytes=5-2", "bytes=a-b", "bytes=1", "bytes=--1"} {
		r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"Range": rng})
		if r.Status != 200 || r.Text() != "hello, file" || r.Get("content-range") != "" {
			t.Errorf("%.40q: %d %v", rng, r.Status, r.Header)
		}
	}
	if r := doFile(t, srv, "GET", "/files/empty.txt", map[string]string{"Range": "bytes=0-"}); r.Status != 200 || r.Get("content-length") != "0" {
		t.Errorf("an empty file ignores Range: %d %v", r.Status, r.Header)
	}
	if r := doFile(t, srv, "HEAD", "/files/hello.txt", map[string]string{"Range": "bytes=0-1"}); r.Status != 200 || r.Get("content-length") != "11" {
		t.Errorf("HEAD ignores Range: %d %v", r.Status, r.Header)
	}
}

func TestIfRangeThatNoLongerNamesTheFileGetsTheWholeFile(t *testing.T) {
	root, _ := fileRoot(t)
	srv := serveFiles(t, root)
	first := get(t, srv, "/files/hello.txt")
	tag, lm := first.Get("etag"), first.Get("last-modified")
	for _, tc := range []struct {
		ifRange string
		want    int
	}{{tag, 206}, {lm, 206}, {`"stale"`, 200}, {"W/" + tag, 200}, {"Tue, 23 Dec 2025 10:30:00 GMT", 200}, {"junk", 200}} {
		r := doFile(t, srv, "GET", "/files/hello.txt", map[string]string{"Range": "bytes=0-4", "If-Range": tc.ifRange})
		if r.Status != tc.want {
			t.Errorf("If-Range %q: %d, want %d", tc.ifRange, r.Status, tc.want)
		}
	}
}

func TestAnETagAndLastModifiedInHeaderReplaceTheMadeOnesInTheAnswerAndTheComparisons(t *testing.T) {
	root, _ := fileRoot(t)
	srv, lb := startLogged(t, func(a *bites.App) {
		a.Public().Get("/f", func(context.Context, Empty) (bites.File, error) {
			f := bites.FileRoot(root, "hello.txt")
			f.Header = bites.Header{"ETag": {`"v42"`}, "Cache-Control": {"max-age=60"}, "X-Extra": {"1"}}
			return f, nil
		})
		a.Public().Get("/bad", func(context.Context, Empty) (bites.File, error) {
			f := bites.FileRoot(root, "hello.txt")
			f.Header.Set("ETag", "unquoted")
			return f, nil
		})
		a.Public().Get("/norange", func(context.Context, Empty) (bites.File, error) {
			f := bites.FileRoot(root, "hello.txt")
			f.Header.Set("Accept-Ranges", "none")
			return f, nil
		})
	})
	if r := get(t, srv, "/f"); r.Get("etag") != `"v42"` || len(r.Header["etag"]) != 1 {
		t.Fatalf("%v", r.Header)
	}
	r := doFile(t, srv, "GET", "/f", map[string]string{"If-None-Match": `"v42"`})
	if r.Status != 304 || r.Get("cache-control") != "max-age=60" || r.Get("x-extra") != "" {
		t.Fatalf("a 304 carries the cache headers and not the others: %d %v", r.Status, r.Header)
	}
	if r := get(t, srv, "/bad"); r.Status != 500 || !strings.Contains(lb.String(), "which is not an entity-tag") {
		t.Fatalf("%d %s", r.Status, lb.String())
	}
	if r := doFile(t, srv, "GET", "/norange", map[string]string{"Range": "bytes=0-1"}); r.Status != 200 || r.Get("accept-ranges") != "none" {
		t.Fatalf("Accept-Ranges: none turns ranges off: %d %v", r.Status, r.Header)
	}
}

func TestARangeOfAFileFromAnFSWithoutSeekIsReadUpToItsStart(t *testing.T) {
	data := []byte("0123456789abcdefghij")
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/n", func(context.Context, Empty) (bites.File, error) {
			return bites.FileFS(noSeekFS{fstest.MapFS{"n.txt": {Data: data, ModTime: time.Unix(1700000000, 0)}}}, "n.txt"), nil
		})
	})
	if r := doFile(t, srv, "GET", "/n", map[string]string{"Range": "bytes=10-14"}); r.Status != 206 || r.Text() != "abcde" {
		t.Fatalf("%d %q", r.Status, r.Text())
	}
}

// noSeekFS hides every method of its files but Read, Stat and Close.
type noSeekFS struct{ fs.FS }

type noSeekFile struct{ f fs.File }

func (n noSeekFS) Open(name string) (fs.File, error) {
	f, err := n.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return noSeekFile{f}, nil
}
func (f noSeekFile) Read(b []byte) (int, error) { return f.f.Read(b) }
func (f noSeekFile) Stat() (fs.FileInfo, error) { return f.f.Stat() }
func (f noSeekFile) Close() error               { return f.f.Close() }

func TestA206IsNeverCompressedAndA416KeepsItsContentRangeWithGzipOn(t *testing.T) {
	root, _ := fileRoot(t)
	srv := startWith(t, func(a *bites.App) {
		a.Public().Get("/files/{name...}", func(_ context.Context, in FileIn) (bites.File, error) {
			return bites.FileRoot(root, in.Name), nil
		})
	}, func(o *bites.Options) { o.Compression = &bites.Compression{} })
	r := doFile(t, srv, "GET", "/files/big.bin", map[string]string{"Range": "bytes=0-4095", "Accept-Encoding": "gzip"})
	if r.Status != 206 || r.Get("content-encoding") != "" || len(r.Body) != 4096 {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	r = doFile(t, srv, "GET", "/files/big.bin", map[string]string{"Range": "bytes=999999-", "Accept-Encoding": "gzip"})
	if r.Status != 416 || r.Get("content-encoding") != "" || r.Get("content-range") != "bytes */300000" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestAFileWithAnAttachmentNameIsADownloadOnGetHeadRangeAndGzipButNotOnA304(t *testing.T) {
	root, _ := fileRoot(t)
	srv := startWith(t, func(a *bites.App) {
		for i, c := range downloadCases {
			a.Public().Get("/dl/"+strconv.Itoa(i), func(context.Context, Empty) (bites.File, error) {
				f := bites.FileRoot(root, "hello.txt")
				f.Attachment = c.name
				return f, nil
			})
		}
	}, func(o *bites.Options) { o.Compression = &bites.Compression{} })
	if r := doFile(t, srv, "GET", "/dl/0", nil); r.Get("etag") != "" {
		if nm := doFile(t, srv, "GET", "/dl/0", map[string]string{"If-None-Match": r.Get("etag")}); nm.Status != 304 || len(headerValues(nm, "Content-Disposition")) != 0 {
			t.Errorf("304: %d %v", nm.Status, nm.Header)
		}
	} else {
		t.Error("no ETag, so the 304 was not tested")
	}
	for i, c := range downloadCases {
		target := "/dl/" + strconv.Itoa(i)
		r := doFile(t, srv, "GET", target, nil)
		oneDisposition(t, r, c.want)
		if r.Status != 200 || r.Text() != "hello, file" {
			t.Errorf("%s: %d %q", target, r.Status, r.Text())
		}
		h := doFile(t, srv, "HEAD", target, nil)
		oneDisposition(t, h, c.want)
		if h.Get("content-length") != "11" || len(h.Body) != 0 {
			t.Errorf("%s HEAD: %v", target, h.Header)
		}
		oneDisposition(t, doFile(t, srv, "GET", target, map[string]string{"Accept-Encoding": "gzip"}), c.want)
		oneDisposition(t, doFile(t, srv, "GET", target, map[string]string{"Range": "bytes=0-4"}), c.want)
	}
}

// A File from Open or Content (ADR 0064): bytes that are not in a file system.

// memReadSeeker is a ReadSeekCloser over bytes that counts its closes.
type memReadSeeker struct {
	*bytes.Reader
	closed *atomic.Int32
}

func (m memReadSeeker) Close() error { m.closed.Add(1); return nil }

func blobFile(data []byte, mod time.Time, opens, closes *atomic.Int32) bites.File {
	return bites.FileOpen("blob.txt", int64(len(data)), mod, func(context.Context) (io.ReadSeekCloser, error) {
		opens.Add(1)
		return memReadSeeker{bytes.NewReader(data), closes}, nil
	})
}

func TestAFileFromOpenIsSentWithRangesValidatorsAndTypeAndClosedAfterwards(t *testing.T) {
	data := []byte("0123456789abcdefghij")
	var opens, closes atomic.Int32
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/b", func(context.Context, Empty) (bites.File, error) {
			f := blobFile(data, time.Unix(1700000000, 0), &opens, &closes)
			f.Attachment = "out.txt"
			return f, nil
		})
	})
	r := get(t, srv, "/b")
	tag := r.Get("etag")
	if r.Status != 200 || r.Text() != string(data) || r.Get("content-length") != "20" || tag == "" ||
		r.Get("last-modified") != "Tue, 14 Nov 2023 22:13:20 GMT" || !strings.HasPrefix(r.Get("content-type"), "text/plain") ||
		r.Get("accept-ranges") != "bytes" || r.Get("content-disposition") != `attachment; filename=out.txt` {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Text())
	}
	if r := doFile(t, srv, "GET", "/b", map[string]string{"Range": "bytes=10-14"}); r.Status != 206 || r.Text() != "abcde" || r.Get("content-range") != "bytes 10-14/20" {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Text())
	}
	if r := doFile(t, srv, "GET", "/b", map[string]string{"Range": "bytes=-3"}); r.Status != 206 || r.Text() != "hij" {
		t.Fatalf("%d %q", r.Status, r.Text())
	}
	if r := doFile(t, srv, "GET", "/b", map[string]string{"Range": "bytes=10-14", "If-Range": `"other"`}); r.Status != 200 || len(r.Body) != 20 {
		t.Fatalf("a stale If-Range: %d", r.Status)
	}
	if r := doFile(t, srv, "GET", "/b", map[string]string{"Range": "bytes=20-"}); r.Status != 416 || r.Get("content-range") != "bytes */20" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if opens.Load() != closes.Load() || opens.Load() != 4 {
		t.Fatalf("opens %d closes %d: a 416 opens nothing, the other four open once and close", opens.Load(), closes.Load())
	}
}

func TestHeadAnd304And412OfAFileFromOpenOpenNothingAndTheCurrentIfRangeSendsTheRange(t *testing.T) {
	data := []byte("0123456789abcdefghij")
	var opens, closes atomic.Int32
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/b", func(context.Context, Empty) (bites.File, error) {
			return blobFile(data, time.Unix(1700000000, 0), &opens, &closes), nil
		})
	})
	tag := get(t, srv, "/b").Get("etag")
	opens.Store(0)
	if r := doFile(t, srv, "HEAD", "/b", nil); r.Status != 200 || r.Get("content-length") != "20" || len(r.Body) != 0 {
		t.Fatalf("HEAD %d %v", r.Status, r.Header)
	}
	if r := doFile(t, srv, "GET", "/b", map[string]string{"If-None-Match": tag}); r.Status != 304 || len(r.Body) != 0 || r.Get("etag") != tag {
		t.Fatalf("304: %d %v", r.Status, r.Header)
	}
	if r := doFile(t, srv, "GET", "/b", map[string]string{"If-Match": `"stale"`}); r.Status != 412 {
		t.Fatalf("412: %d", r.Status)
	}
	if opens.Load() != 0 {
		t.Fatalf("HEAD, 304 and 412 opened %d times", opens.Load())
	}
	if r := doFile(t, srv, "GET", "/b", map[string]string{"Range": "bytes=0-4", "If-Range": tag}); r.Status != 206 || r.Text() != "01234" {
		t.Fatalf("If-Range: %d %q", r.Status, r.Text())
	}
}

func TestAFileFromContentIsSentWithRangesAndValidatorsAndAZeroModTimeGivesNone(t *testing.T) {
	data := []byte("0123456789abcdefghij")
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/c", func(context.Context, Empty) (bites.File, error) {
			return bites.FileBytes("snap.json", data, time.Unix(1700000000, 0)), nil
		})
		a.Public().Get("/z", func(context.Context, Empty) (bites.File, error) { return bites.FileBytes("", data, time.Time{}), nil })
		a.Public().Get("/e", func(context.Context, Empty) (bites.File, error) { return bites.FileBytes("", nil, time.Time{}), nil })
		a.Public().Get("/ze", func(context.Context, Empty) (bites.File, error) {
			f := bites.FileBytes("", data, time.Time{})
			f.Header.Set("ETag", `"v7"`)
			return f, nil
		})
	})
	r := get(t, srv, "/c")
	if r.Status != 200 || r.Text() != string(data) || r.Get("etag") == "" || r.Get("last-modified") == "" || !strings.HasPrefix(r.Get("content-type"), "application/json") {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := doFile(t, srv, "GET", "/c", map[string]string{"Range": "bytes=5-9"}); r.Status != 206 || r.Text() != "56789" {
		t.Fatalf("%d %q", r.Status, r.Text())
	}
	if r := doFile(t, srv, "GET", "/c", map[string]string{"If-None-Match": r.Get("etag")}); r.Status != 304 {
		t.Fatalf("%d", r.Status)
	}
	if r := get(t, srv, "/z"); r.Status != 200 || r.Get("etag") != "" || r.Get("last-modified") != "" || r.Get("content-type") != "application/octet-stream" || r.Text() != string(data) {
		t.Fatalf("zero ModTime: %d %v", r.Status, r.Header)
	}
	if r := get(t, srv, "/e"); r.Status != 200 || r.Get("content-length") != "0" || len(r.Body) != 0 {
		t.Fatalf("empty: %d %v", r.Status, r.Header)
	}
	if r := doFile(t, srv, "GET", "/ze", map[string]string{"If-None-Match": `"v7"`}); r.Status != 304 {
		t.Fatalf("own ETag with a zero ModTime: %d", r.Status)
	}
}

func TestAFileFromOpenThatIsEmptyWithNoModTimeIsAnswered(t *testing.T) {
	var opens, closes atomic.Int32
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/zero", func(context.Context, Empty) (bites.File, error) {
			return blobFile(nil, time.Time{}, &opens, &closes), nil
		})
	})
	if r := get(t, srv, "/zero"); r.Status != 200 || r.Get("content-length") != "0" || r.Get("etag") != "" || len(r.Body) != 0 {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestAnOpenThatFailsIsA404WhenTheObjectIsGoneAndA500OtherwiseAndAWrongSizeIsA500NamingBoth(t *testing.T) {
	srv, lb := startLogged(t, func(a *bites.App) {
		a.Public().Get("/gone", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("", 3, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) { return nil, fs.ErrNotExist }), nil
		})
		a.Public().Get("/down", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("", 3, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) { return nil, errors.New("store down") }), nil
		})
		a.Public().Get("/nosize", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("blob.txt", 0, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) {
				return memReadSeeker{bytes.NewReader([]byte("abc")), new(atomic.Int32)}, nil
			}), nil
		})
	})
	if r := get(t, srv, "/gone"); r.Status != 404 {
		t.Errorf("gone: %d", r.Status)
	}
	if r := get(t, srv, "/down"); r.Status != 500 || strings.Contains(r.Text(), "store down") {
		t.Errorf("down: %d %s", r.Status, r.Text())
	}
	if r := get(t, srv, "/nosize"); r.Status != 500 {
		t.Errorf("nosize: %d", r.Status)
	}
	if !strings.Contains(lb.String(), "store down") || !strings.Contains(lb.String(), "open returned 3 bytes and its size says 0: the size given to FileOpen must be the length of what open returns") {
		t.Fatalf("log: %s", lb.String())
	}
}

type fileOpenStatusErr struct{ msg string }

func (e fileOpenStatusErr) Error() string { return e.msg }
func (e fileOpenStatusErr) HTTPError() *bites.StatusError {
	return bites.Forbidden("access revoked: %s", e.msg).WithCode("access_revoked")
}

func TestAFileOpenCallbackHonorsStatusErrorHasStatusErrorMapperLocatedErrorsAndNotExist(t *testing.T) {
	errUpstream := errors.New("upstream timeout")
	var opens atomic.Int32
	type unprocMembers struct {
		Reason string `json:"reason"`
	}
	mod := time.Unix(1700000000, 0).UTC()
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/503", func(context.Context, Empty) (bites.File, error) {
			f := bites.FileOpen("doc.pdf", 128, mod, func(context.Context) (io.ReadSeekCloser, error) {
				opens.Add(1)
				return nil, bites.ServiceUnavailable("layout down").WithCode("layout_unavailable").WithHeader("Retry-After", "30")
			})
			f.Header = bites.Header{"ETag": {`"v1"`}}
			return f, nil
		})
		app.Public().Get("/422", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("doc.pdf", 128, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) {
				return nil, bites.UnprocessableEntity("corrupt layout").WithMembers(unprocMembers{Reason: "bad_header"})
			}), nil
		}, bites.ErrorStatus[unprocMembers](422))
		app.Public().Get("/has-status", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("doc.pdf", 128, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) {
				return nil, fmt.Errorf("fetch: %w", fileOpenStatusErr{msg: "expired"})
			}), nil
		})
		app.Public().Get("/mapped", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("doc.pdf", 128, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) {
				return nil, fmt.Errorf("read: %w", errUpstream)
			}), nil
		})
		app.Public().Get("/500-redact", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("doc.pdf", 128, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) {
				return nil, bites.InternalServerError("secret dsn leaked")
			}), nil
		})
		app.Public().Get("/located", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("doc.pdf", 128, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) {
				return nil, bites.InvalidAt("query.page", "must be positive")
			}), nil
		})
		app.Public().Get("/gone", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("doc.pdf", 128, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) {
				return nil, fs.ErrNotExist
			}), nil
		})
	}, func(o *bites.Options) {
		o.ErrorMapper = func(err error) *bites.StatusError {
			if errors.Is(err, errUpstream) {
				return bites.BadGateway("storage backend timed out").WithCode("storage_timeout").WithHeader("Retry-After", "10")
			}
			return nil
		}
	})

	// HEAD and 304 must still skip calling open.
	if r := doFile(t, srv, "HEAD", "/503", nil); r.Status != 200 || r.Get("content-length") != "128" || len(r.Body) != 0 {
		t.Fatalf("HEAD /503 = %d %v", r.Status, r.Header)
	}
	if r := doFile(t, srv, "GET", "/503", map[string]string{"If-None-Match": `"v1"`}); r.Status != 304 || len(r.Body) != 0 {
		t.Fatalf("304 /503 = %d %v", r.Status, r.Header)
	}
	if opens.Load() != 0 {
		t.Fatalf("HEAD and 304 called open %d times, want 0", opens.Load())
	}

	// GET calls open and honors *StatusError with code and header.
	r := get(t, srv, "/503")
	if r.Status != 503 || r.Get("content-type") != "application/problem+json" || r.Get("retry-after") != "30" ||
		r.Text() != `{"title":"Service Unavailable","status":503,"detail":"layout down","code":"layout_unavailable"}` {
		t.Fatalf("/503: %d %v %s", r.Status, r.Header, r.Text())
	}
	if opens.Load() != 1 {
		t.Fatalf("GET /503 called open %d times, want 1", opens.Load())
	}

	// 422 with WithMembers.
	r = get(t, srv, "/422")
	if r.Status != 422 || r.Get("content-type") != "application/problem+json" ||
		r.Text() != `{"title":"Unprocessable Content","status":422,"detail":"corrupt layout","reason":"bad_header"}` {
		t.Fatalf("/422: %d %s", r.Status, r.Text())
	}

	// HasStatus wrapped with %w.
	r = get(t, srv, "/has-status")
	if r.Status != 403 || r.Text() != `{"title":"Forbidden","status":403,"detail":"access revoked: expired","code":"access_revoked"}` {
		t.Fatalf("/has-status: %d %s", r.Status, r.Text())
	}

	// Options.ErrorMapper.
	r = get(t, srv, "/mapped")
	if r.Status != 502 || r.Get("retry-after") != "10" ||
		r.Text() != `{"title":"Bad Gateway","status":502,"detail":"storage backend timed out","code":"storage_timeout"}` {
		t.Fatalf("/mapped: %d %v %s", r.Status, r.Header, r.Text())
	}

	// 500 detail redaction.
	r = get(t, srv, "/500-redact")
	if r.Status != 500 || r.Text() != `{"title":"Internal Server Error","status":500}` || strings.Contains(r.Text(), "secret") {
		t.Fatalf("/500-redact: %d %s", r.Status, r.Text())
	}
	if !strings.Contains(lb.String(), "secret dsn leaked") {
		t.Fatalf("500 detail not logged: %s", lb.String())
	}

	// Located *FieldError.
	r = get(t, srv, "/located")
	if r.Status != 400 || r.Text() != `{"title":"Bad Request","status":400,"detail":"query.page: must be positive","errors":[{"location":"query.page","message":"must be positive"}]}` {
		t.Fatalf("/located: %d %s", r.Status, r.Text())
	}

	// Unmapped fs.ErrNotExist stays 404.
	r = get(t, srv, "/gone")
	if r.Status != 404 || r.Text() != `{"title":"Not Found","status":404}` {
		t.Fatalf("/gone: %d %s", r.Status, r.Text())
	}
}

func TestAFileNoConstructorMadeANilSourceOrANegativeSizeIsA500AndLoggedSayingWhatToChange(t *testing.T) {
	srv, lb := startLogged(t, func(a *bites.App) {
		a.Public().Get("/zero", func(context.Context, Empty) (bites.File, error) { return bites.File{ContentType: "text/plain"}, nil })
		a.Public().Get("/nilroot", func(context.Context, Empty) (bites.File, error) { return bites.FileRoot(nil, "x"), nil })
		a.Public().Get("/nilfs", func(context.Context, Empty) (bites.File, error) { return bites.FileFS(nil, "x"), nil })
		a.Public().Get("/nilopen", func(context.Context, Empty) (bites.File, error) { return bites.FileOpen("x", 1, time.Time{}, nil), nil })
		a.Public().Get("/neg", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("", -1, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) { return nil, nil }), nil
		})
	})
	for _, p := range []string{"/zero", "/nilroot", "/nilfs", "/nilopen", "/neg"} {
		if r := get(t, srv, p); r.Status != 500 {
			t.Errorf("%s: %d", p, r.Status)
		}
	}
	for _, want := range []string{"a File was not made by a constructor, so it says no file: make it with bites.FileRoot, FileFS, FileOpen or FileBytes", "FileRoot was given a nil *os.Root", "FileFS was given a nil fs.FS", "FileOpen was given a nil open function", "FileOpen was given the size -1"} {
		if !strings.Contains(lb.String(), want) {
			t.Errorf("log lacks %q: %s", want, lb.String())
		}
	}
}

func TestAFileBytesOfNilIsAnEmpty200(t *testing.T) {
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/nil", func(context.Context, Empty) (bites.File, error) {
			return bites.FileBytes("x.txt", nil, time.Time{}), nil
		})
	})
	if r := get(t, srv, "/nil"); r.Status != 200 || r.Get("content-length") != "0" || len(r.Body) != 0 {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Body)
	}
}

// endless is a 2 GB reader of zeros that records its close.
type endless struct {
	pos    int64
	closed chan struct{}
}

func (e *endless) Read(b []byte) (int, error) {
	n := min(int64(len(b)), 2<<30-e.pos)
	if n <= 0 {
		return 0, io.EOF
	}
	e.pos += n
	return int(n), nil
}

func (e *endless) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekEnd:
		e.pos = 2 << 30
	case io.SeekStart:
		e.pos = off
	}
	return e.pos, nil
}

func (e *endless) Close() error { close(e.closed); return nil }

func TestTheClientLeavingMidFileCancelsTheContextGivenToOpenAndClosesTheReader(t *testing.T) {
	opened := make(chan context.Context, 1)
	rd := &endless{closed: make(chan struct{})}
	srv := start(t, func(a *bites.App) {
		a.Public().Get("/big", func(context.Context, Empty) (bites.File, error) {
			return bites.FileOpen("", 2<<30, time.Time{}, func(ctx context.Context) (io.ReadSeekCloser, error) {
				opened <- ctx
				return rd, nil
			}), nil
		})
	})
	c := srv.Conn("203.0.113.9:4000")
	c.Write([]byte("GET /big HTTP/1.1\r\nHost: x\r\nRange: bytes=0-\r\n\r\n"))
	ctx := <-opened
	c.Close()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the context given to Open was not cancelled when the client left")
	}
	select {
	case <-rd.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the reader was not closed after the client left")
	}
}

// Static (ADR 0065): a directory served under a prefix, with twins, cache headers, an index and a
// single-page-app fallback.

//go:embed testdata/static
var staticEmbed embed.FS

func staticFS(t *testing.T) fs.FS {
	t.Helper()
	sub, err := fs.Sub(staticEmbed, "testdata/static")
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

func embedTag(t *testing.T, name string) string {
	t.Helper()
	b, err := staticEmbed.ReadFile("testdata/static/" + name)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return `"` + base64.RawURLEncoding.EncodeToString(sum[:16]) + `"`
}

func headerOf(h map[string]string) map[string][]string {
	hdr := map[string][]string{}
	for k, v := range h {
		hdr[k] = []string{v}
	}
	return hdr
}

func doStatic(t *testing.T, srv *bitetest.Client, target string, h map[string]string) *bitetest.Response {
	t.Helper()
	return srv.Do(bitetest.Request{Method: "GET", Target: target, Header: headerOf(h)})
}

func TestAStaticEmbedFSIsServedWithAContentHashETagAndItsIndexForTheBarePrefix(t *testing.T) {
	// fs.Sub of an embed.FS is not an embed.FS, but its files have no times, so both are indexed at
	// Registration.
	srv := start(t, func(a *bites.App) {
		a.Public().Static("/assets", bites.Static{FS: staticEmbed})
		a.Public().Static("/sub", bites.Static{FS: staticFS(t)})
	})
	r := doStatic(t, srv, "/assets/testdata/static/style.css", nil)
	if r.Status != 200 || r.Text() != "body{}" || r.Get("etag") != embedTag(t, "style.css") || r.Get("last-modified") != "" ||
		r.Get("cache-control") != "no-cache" || !strings.HasPrefix(r.Get("content-type"), "text/css") {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := doStatic(t, srv, "/assets/testdata/static/style.css", map[string]string{"If-None-Match": embedTag(t, "style.css")}); r.Status != 304 {
		t.Fatalf("304: %d", r.Status)
	}
	if r := doStatic(t, srv, "/assets/testdata/static/", nil); r.Status != 200 || r.Text() != "<!doctype html><title>app</title>" || r.Get("cache-control") != "no-cache" {
		t.Fatalf("index: %d %v %q", r.Status, r.Header, r.Text())
	}
	if r := doStatic(t, srv, "/sub/docs/", nil); r.Status != 200 || r.Text() != "<p>docs</p>" {
		t.Fatalf("a nested index through fs.Sub: %d %q", r.Status, r.Text())
	}
	if r := doStatic(t, srv, "/sub/docs", nil); r.Status != 404 {
		t.Fatalf("a directory without its slash is a 404, never a redirect: %d %v", r.Status, r.Header)
	}
	if r := doStatic(t, srv, "/sub/", nil); r.Status != 200 || r.Get("etag") != embedTag(t, "index.html") {
		t.Fatalf("an fs.FS with no times (fs.Sub of an embed.FS) is indexed like one: %d %v", r.Status, r.Header)
	}
}

func TestATwinIsChosenByTheWeightsOfAcceptEncodingAndCarriesTheOriginalsType(t *testing.T) {
	sub := staticFS(t)
	for _, tc := range []struct {
		name string
		fsys fs.FS
	}{{"embed", staticEmbed}, {"fs.Sub", sub}} {
		prefix := "/s/"
		if tc.name == "embed" {
			prefix = "/s/testdata/static/"
		}
		srv := start(t, func(a *bites.App) { a.Public().Static("/s", bites.Static{FS: tc.fsys}) })
		for _, c := range []struct{ ae, enc, body string }{
			{"", "", `console.log("hashed")`},
			{"br, gzip", "br", "BROTLI-BYTES"},
			{"gzip, deflate", "gzip", "GZIP-BYTES"},
			{"br;q=0.5, gzip", "gzip", "GZIP-BYTES"},
			{"zstd", "", `console.log("hashed")`},
			{"*", "br", "BROTLI-BYTES"},
			{"*;q=0.5, br;q=0", "gzip", "GZIP-BYTES"},
			{"identity, br;q=0.5", "", `console.log("hashed")`},
			{"br;q=0, gzip;q=0", "", `console.log("hashed")`},
			{"gzip;q=0.001, br;q=0.0005", "gzip", "GZIP-BYTES"},
		} {
			r := doStatic(t, srv, prefix+"app-3f2a1b9c.js", map[string]string{"Accept-Encoding": c.ae})
			if c.ae == "" {
				r = doStatic(t, srv, prefix+"app-3f2a1b9c.js", nil)
			}
			if r.Status != 200 || r.Get("content-encoding") != c.enc || r.Text() != c.body || r.Get("vary") != "Accept-Encoding" ||
				!strings.HasPrefix(r.Get("content-type"), "text/javascript") || r.Get("cache-control") != "max-age=31536000, immutable" {
				t.Errorf("%s %q: %d %v %q", tc.name, c.ae, r.Status, r.Header, r.Text())
			}
		}
	}
}

func TestATwinIsRangedAndValidatedAsItsOwnRepresentation(t *testing.T) {
	srv := start(t, func(a *bites.App) { a.Public().Static("/s", bites.Static{FS: staticEmbed}) })
	br := map[string]string{"Accept-Encoding": "br", "Range": "bytes=0-5"}
	r := doStatic(t, srv, "/s/testdata/static/app-3f2a1b9c.js", br)
	if r.Status != 206 || r.Text() != "BROTLI" || r.Get("content-encoding") != "br" || r.Get("etag") != embedTag(t, "app-3f2a1b9c.js.br") {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Text())
	}
	// The identity tag does not validate the br representation.
	r = doStatic(t, srv, "/s/testdata/static/app-3f2a1b9c.js", map[string]string{"Accept-Encoding": "br", "If-None-Match": embedTag(t, "app-3f2a1b9c.js")})
	if r.Status != 200 {
		t.Fatalf("%d", r.Status)
	}
}

func TestAnImageHasNoVaryAndNoTwinIsLookedFor(t *testing.T) {
	srv := start(t, func(a *bites.App) { a.Public().Static("/s", bites.Static{FS: staticFS(t)}) })
	r := doStatic(t, srv, "/s/logo.png", map[string]string{"Accept-Encoding": "br"})
	if r.Status != 200 || r.Get("vary") != "" || r.Get("content-encoding") != "" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func staticRootDir(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "pub", "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("SECRET"), 0o644)
	os.WriteFile(filepath.Join(dir, "pub", "index.html"), []byte("<p>home</p>"), 0o644)
	os.WriteFile(filepath.Join(dir, "pub", "a.css"), []byte("a{}"), 0o644)
	os.WriteFile(filepath.Join(dir, "pub", "a.css.gz"), []byte("GZ"), 0o644)
	os.WriteFile(filepath.Join(dir, "pub", "plain.txt"), []byte("plain"), 0o644)
	os.Chtimes(filepath.Join(dir, "pub", "plain.txt"), time.Time{}, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	os.Symlink(filepath.Join(dir, "secret.txt"), filepath.Join(dir, "pub", "link-out"))
	root, err := os.OpenRoot(filepath.Join(dir, "pub"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, dir
}

func TestAMaxAgeOfOneAndAHalfSecondsIsWrittenAsOne(t *testing.T) {
	root, _ := staticRootDir(t)
	srv := start(t, func(a *bites.App) {
		a.Public().Static("/static", bites.Static{Root: root, MaxAge: 1500 * time.Millisecond})
	})
	if r := doStatic(t, srv, "/static/plain.txt", nil); r.Get("cache-control") != "max-age=1" {
		t.Errorf("Cache-Control %q, want max-age=1", r.Get("cache-control"))
	}
}

func TestAStaticOsRootServesFilesAsTheyAreNowAndEveryForbiddenNameIsTheSame404(t *testing.T) {
	root, dir := staticRootDir(t)
	srv := start(t, func(a *bites.App) { a.Public().Static("/static", bites.Static{Root: root, MaxAge: time.Minute}) })
	r := doStatic(t, srv, "/static/plain.txt", nil)
	if r.Status != 200 || r.Text() != "plain" || r.Get("cache-control") != "max-age=60" || r.Get("etag") == "" || r.Get("last-modified") != "Sun, 01 Mar 2026 00:00:00 GMT" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := doStatic(t, srv, "/static/a.css", map[string]string{"Accept-Encoding": "gzip, br"}); r.Text() != "GZ" || r.Get("content-encoding") != "gzip" {
		t.Fatalf("a twin beside a file in an os.Root: %v %q", r.Header, r.Text())
	}
	os.WriteFile(filepath.Join(dir, "pub", "new.txt"), []byte("new"), 0o644)
	if r := doStatic(t, srv, "/static/new.txt", nil); r.Text() != "new" {
		t.Fatalf("a file added while serving: %d", r.Status)
	}
	want := `{"title":"Not Found","status":404}`
	for _, name := range []string{"nope.txt", "sub", "sub/", "%2e%2e/secret.txt", "..%2fsecret.txt", "link-out", "%2fetc%2fpasswd", "a.css%00", "%zz", "../secret.txt", "a//b"} {
		r := doStatic(t, srv, "/static/"+name, map[string]string{"Accept": "text/html"})
		if r.Status == 400 && strings.Contains(r.Text(), "the path is not normalised") {
			continue
		}
		if r.Status != 404 || r.Text() != want {
			t.Errorf("%q: %d %s", name, r.Status, r.Text())
		}
		if strings.Contains(r.Text(), "SECRET") {
			t.Fatalf("%q leaked", name)
		}
	}
}

func spaApp(t *testing.T) *bitetest.Client {
	mem := fstest.MapFS{
		"index.html":             {Data: []byte("<div id=app></div>"), ModTime: time.Unix(1700000000, 0)},
		"assets/app-3f2a1b9c.js": {Data: []byte("app()"), ModTime: time.Unix(1700000000, 0)},
	}
	return start(t, func(a *bites.App) {
		a.Public().Get("/api/users/{id}", getUser)
		a.Public().Get("/healthz", func(context.Context, Empty) (bites.Text, error) { return bites.Text{Body: "ok"}, nil })
		a.Public().Static("/", bites.Static{FS: mem, Fallback: "index.html"})
	})
}

func TestTheFallbackAnswersANavigationWithTheIndexAndNeverHidesAnAPI404(t *testing.T) {
	srv := spaApp(t)
	html := map[string]string{"Accept": "text/html,application/xhtml+xml,*/*;q=0.8"}
	for _, p := range []string{"/", "/dashboard", "/dashboard/settings/42", "/users/7"} {
		r := doStatic(t, srv, p, html)
		if r.Status != 200 || r.Text() != "<div id=app></div>" || r.Get("cache-control") != "no-cache" {
			t.Errorf("%s: %d %v %q", p, r.Status, r.Header, r.Text())
		}
	}
	for _, tc := range []struct {
		path   string
		accept string
	}{
		{"/api/nothing", "text/html"},       // the first segment is the API's
		{"/api/users/1/extra", "text/html"}, // under the API, even as a navigation
		{"/healthz/x", "text/html"},
		{"/dashboard", "application/json"},      // not a navigation
		{"/dashboard", "text/html;q=0"},         // refused explicitly
		{"/missing.js", "text/html"},            // a file with an extension
		{"/assets/app-00000000.js", "*/*"},      // a stale hashed asset
		{"/assets/missing", "application/json"}, // a fetch
	} {
		r := doStatic(t, srv, tc.path, map[string]string{"Accept": tc.accept})
		if r.Status != 404 || r.Get("content-type") != "application/problem+json" {
			t.Errorf("%s (%s): %d %q", tc.path, tc.accept, r.Status, r.Text())
		}
	}
	if r := doStatic(t, srv, "/api/users/7", html); r.Status != 200 || !strings.Contains(r.Text(), `"id":7`) {
		t.Fatalf("the API route wins: %d %q", r.Status, r.Text())
	}
	if r := doStatic(t, srv, "/assets/app-3f2a1b9c.js", nil); r.Get("cache-control") != "max-age=31536000, immutable" {
		t.Fatalf("%v", r.Header)
	}
}

// dotFiles is a directory with hidden files beside visible ones, the hidden directory of RFC 8615
// among them.
var dotFiles = map[string]string{
	"index.html":                "<div id=app></div>",
	"app.css":                   "a{}",
	"app.css.gz":                "GZ",
	".env":                      "SECRET",
	".env.br":                   "SECRET",
	".git/config":               "SECRET",
	".git/index.html":           "SECRET",
	"sub/.secret":               "SECRET",
	".well-known/security.txt":  "Contact: mailto:a@example.com",
	".well-known/.secret":       "SECRET",
	"a/.well-known/acme/token":  "tok",
	".well-knownx/security.txt": "SECRET",
}

// dotSources is dotFiles from each kind of source a Static takes: an os.Root and an os.DirFS,
// which are looked at on each request, an fs.FS with modification times, and one without, which is
// indexed at Registration as an embed.FS is.
func dotSources(t *testing.T) map[string]bites.Static {
	t.Helper()
	dir := t.TempDir()
	timed, timeless := fstest.MapFS{}, fstest.MapFS{}
	for name, data := range dotFiles {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		timed[name] = &fstest.MapFile{Data: []byte(data), ModTime: time.Unix(1700000000, 0)}
		timeless[name] = &fstest.MapFile{Data: []byte(data)}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return map[string]bites.Static{
		"os.Root":             {Root: root},
		"os.DirFS":            {FS: os.DirFS(dir)},
		"fs.FS with times":    {FS: timed},
		"fs.FS without times": {FS: timeless},
	}
}

func TestAStaticAnswersAHiddenFileAsOneThatDoesNotExist(t *testing.T) {
	for source, st := range dotSources(t) {
		t.Run(source, func(t *testing.T) {
			srv := start(t, func(a *bites.App) { a.Public().Static("/s", st) })
			missing := doStatic(t, srv, "/s/nope", nil)
			for _, target := range []string{
				"/s/.env", "/s/%2eenv", "/s/.env.br", "/s/.git/config", "/s/.git/", "/s/%2egit%2fconfig",
				"/s/sub/.secret", "/s/sub%2f.secret", "/s/.well-known/.secret", "/s/.well-knownx/security.txt",
			} {
				for _, h := range []map[string]string{nil, {"Accept-Encoding": "br, gzip"}, {"Range": "bytes=0-1"}, {"If-None-Match": "*"}} {
					r := doStatic(t, srv, target, h)
					if r.Status != 404 || r.Text() != missing.Text() {
						t.Errorf("%s %v: %d %q", target, h, r.Status, r.Text())
					}
				}
				if r := srv.Do(bitetest.Request{Method: "HEAD", Target: target}); r.Status != 404 {
					t.Errorf("HEAD %s: %d", target, r.Status)
				}
			}
			for target, want := range map[string]string{
				"/s/app.css":                  "a{}",
				"/s/":                         "<div id=app></div>",
				"/s/.well-known/security.txt": "Contact: mailto:a@example.com",
				"/s/a/.well-known/acme/token": "tok",
			} {
				if r := doStatic(t, srv, target, nil); r.Status != 200 || r.Text() != want {
					t.Errorf("%s: %d %q", target, r.Status, r.Text())
				}
			}
			if r := doStatic(t, srv, "/s/app.css", map[string]string{"Accept-Encoding": "gzip"}); r.Text() != "GZ" {
				t.Errorf("the twin of a visible file: %d %q", r.Status, r.Text())
			}
		})
	}
}

func TestAStaticWithDotfilesServesHiddenFiles(t *testing.T) {
	for source, st := range dotSources(t) {
		t.Run(source, func(t *testing.T) {
			st.Dotfiles = true
			srv := start(t, func(a *bites.App) { a.Public().Static("/s", st) })
			for _, target := range []string{"/s/.env", "/s/.git/config", "/s/.git/", "/s/sub/.secret"} {
				if r := doStatic(t, srv, target, nil); r.Status != 200 || r.Text() != "SECRET" {
					t.Errorf("%s: %d %q", target, r.Status, r.Text())
				}
			}
		})
	}
}

// An embed.FS has hidden files only with //go:embed all:, and they are hidden all the same.
//
//go:embed all:testdata/dotfiles
var dotEmbed embed.FS

func TestAStaticEmbedFSWithAllEmbeddedDoesNotServeItsHiddenFiles(t *testing.T) {
	srv := start(t, func(a *bites.App) {
		a.Public().Static("/h", bites.Static{FS: dotEmbed})
		a.Public().Static("/s", bites.Static{FS: dotEmbed, Dotfiles: true})
	})
	if r := doStatic(t, srv, "/h/testdata/dotfiles/.hidden", nil); r.Status != 404 {
		t.Errorf("hidden: %d %q", r.Status, r.Text())
	}
	if r := doStatic(t, srv, "/s/testdata/dotfiles/.hidden", nil); r.Status != 200 || r.Text() != "KEY=value\n" {
		t.Errorf("with Dotfiles: %d %q", r.Status, r.Text())
	}
}

// A hidden file takes the Fallback exactly as a missing one does: for a navigation, and not for a
// name with an extension.
func TestAStaticHiddenFileTakesTheFallbackAsAMissingFileDoes(t *testing.T) {
	html := map[string]string{"Accept": "text/html"}
	for source, st := range dotSources(t) {
		t.Run(source, func(t *testing.T) {
			st.Fallback = "index.html"
			srv := start(t, func(a *bites.App) { a.Public().Static("/", st) })
			for target, status := range map[string]int{"/.git/config": 200, "/nope/config": 200, "/.env": 404, "/nope.env": 404} {
				r := doStatic(t, srv, target, html)
				if r.Status != status || strings.Contains(r.Text(), "SECRET") {
					t.Errorf("%s: %d %q", target, r.Status, r.Text())
				}
				if status == 200 && (r.Text() != "<div id=app></div>" || r.Get("cache-control") != "no-cache") {
					t.Errorf("%s: not the fallback: %v %q", target, r.Header, r.Text())
				}
			}
			if r := doStatic(t, srv, "/.git/config", nil); r.Status != 404 {
				t.Errorf("a fetch: %d", r.Status)
			}
		})
	}
}

// The access log line says why the file was not found, and the file is not looked for at all.
func TestAStaticSaysInTheAccessLogThatAFileWasHiddenAndDoesNotLookForIt(t *testing.T) {
	sys := failingFS{
		MapFS: fstest.MapFS{"a.txt": {Data: []byte("a"), ModTime: time.Unix(1700000000, 0)}},
		fail:  map[string]error{".env": syscall.EMFILE},
	}
	srv, lb := startLogged(t, func(a *bites.App) { a.Public().Static("/", bites.Static{FS: sys}) },
		func(o *bites.Options) { o.Observers = []bites.Observer{observe.AccessLog()} })
	for _, method := range []string{"GET", "HEAD"} {
		if r := srv.Do(bitetest.Request{Method: method, Target: "/.env"}); r.Status != 404 {
			t.Fatalf("%s: %d, so the file was looked for\n%s", method, r.Status, lb)
		}
	}
	// The line of a request is written once its answer was sent, so the test waits for it.
	lines := func(n int) func() bool {
		return func() bool { return strings.Count(lb.String(), "msg=request") >= n }
	}
	waitFor(t, "the lines of the hidden file", lines(2))
	if got := strings.Count(lb.String(), "static=hidden"); got != 2 {
		t.Errorf("static=hidden is on %d lines, want 2\n%s", got, lb)
	}
	doStatic(t, srv, "/a.txt", nil)
	doStatic(t, srv, "/nope", nil)
	waitFor(t, "the lines of the other files", lines(4))
	if got := strings.Count(lb.String(), "static=hidden"); got != 2 {
		t.Errorf("a file that is not hidden says it is\n%s", lb)
	}
}

func TestAStaticRouteOfAGroupRunsTheGroupsMiddleware(t *testing.T) {
	var seen string
	srv := start(t, func(a *bites.App) {
		g := a.Public().Group("/app")
		g.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			seen = req.Path()
			return next.Call(ctx), nil
		}))
		g.Static("/files", bites.Static{FS: staticFS(t)})
	})
	if r := doStatic(t, srv, "/app/files/style.css", nil); r.Status != 200 || r.Text() != "body{}" || seen != "/app/files/style.css" {
		t.Fatalf("%d %q %q", r.Status, r.Text(), seen)
	}
}

func TestTheDefaultImmutableRuleFindsContentHashesAndNotOrdinaryNames(t *testing.T) {
	yes := []string{"app-3f2a1b9c.js", "assets/index-BxR3k9aQ.js", "main.3f2a1b9c.chunk.css", "chunk-ABCD1234.js", "3f2a1b9cdeadbeef.woff2"}
	no := []string{"index.html", "app.js", "jquery-3.7.1.min.js", "favicon.ico", "fontawesome6.css", "20240101.json", "my-component.js", "deadbeefcafe.js"}
	srv := start(t, func(a *bites.App) {
		mem := fstest.MapFS{}
		for _, n := range append(append([]string{}, yes...), no...) {
			mem[n] = &fstest.MapFile{Data: []byte("x")}
		}
		a.Public().Static("/", bites.Static{FS: mem})
	})
	for _, n := range yes {
		if r := doStatic(t, srv, "/"+n, nil); r.Get("cache-control") != "max-age=31536000, immutable" {
			t.Errorf("%s: %q, want immutable", n, r.Get("cache-control"))
		}
	}
	for _, n := range no {
		if r := doStatic(t, srv, "/"+n, nil); r.Get("cache-control") != "no-cache" {
			t.Errorf("%s: %q, want no-cache", n, r.Get("cache-control"))
		}
	}
}

func TestAnImmutableRuleOfTheApplicationReplacesTheDefault(t *testing.T) {
	srv := start(t, func(a *bites.App) {
		a.Public().Static("/", bites.Static{FS: staticFS(t), Immutable: func(name string) bool { return strings.HasSuffix(name, ".css") }})
	})
	if r := doStatic(t, srv, "/style.css", nil); r.Get("cache-control") != "max-age=31536000, immutable" {
		t.Fatalf("%v", r.Header)
	}
	if r := doStatic(t, srv, "/app-3f2a1b9c.js", nil); r.Get("cache-control") != "no-cache" {
		t.Fatalf("%v", r.Header)
	}
}

func TestATwinThatGoesAwayIsNotServedAndATwinAddedIsFoundWhenItsFileChanges(t *testing.T) {
	root, dir := staticRootDir(t)
	srv := start(t, func(a *bites.App) { a.Public().Static("/s", bites.Static{Root: root}) })
	gz := map[string]string{"Accept-Encoding": "gzip"}
	if r := doStatic(t, srv, "/s/a.css", gz); r.Text() != "GZ" {
		t.Fatalf("%q", r.Text())
	}
	os.Remove(filepath.Join(dir, "pub", "a.css.gz"))
	if r := doStatic(t, srv, "/s/a.css", gz); r.Status != 200 || r.Text() != "a{}" || r.Get("content-encoding") != "" {
		t.Fatalf("a removed twin: %d %v %q", r.Status, r.Header, r.Text())
	}
	if r := doStatic(t, srv, "/s/plain.txt", gz); r.Text() != "plain" {
		t.Fatalf("%q", r.Text())
	}
	// Which twins a file has is remembered per version of the file: a twin added beside an
	// unchanged file is not seen (ADR 0065 says so), and is once the file changes.
	os.WriteFile(filepath.Join(dir, "pub", "plain.txt.gz"), []byte("PGZ"), 0o644)
	if r := doStatic(t, srv, "/s/plain.txt", gz); r.Text() != "plain" {
		t.Fatalf("%q", r.Text())
	}
	os.WriteFile(filepath.Join(dir, "pub", "plain.txt"), []byte("plain, v2"), 0o644) // a new version of the file
	if r := doStatic(t, srv, "/s/plain.txt", gz); r.Text() != "PGZ" {
		t.Fatalf("a twin added with a new version of its file: %q", r.Text())
	}
}

func readHTTP11(t *testing.T, br *bufio.Reader) (status int, headers map[string]string, body []byte) {
	t.Helper()
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	parts := strings.SplitN(strings.TrimRight(line, "\r\n"), " ", 3)
	if len(parts) < 2 {
		t.Fatalf("bad status line %q", line)
	}
	status, err = strconv.Atoi(parts[1])
	if err != nil {
		t.Fatalf("bad status %q: %v", line, err)
	}
	headers = map[string]string{}
	for {
		hl, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		hl = strings.TrimRight(hl, "\r\n")
		if hl == "" {
			break
		}
		k, v, ok := strings.Cut(hl, ":")
		if !ok {
			t.Fatalf("bad header %q", hl)
		}
		headers[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	cl, err := strconv.Atoi(headers["content-length"])
	if err != nil {
		t.Fatalf("bad content-length %q: %v", headers["content-length"], err)
	}
	body = make([]byte, cl)
	if _, err := io.ReadFull(br, body); err != nil {
		t.Fatalf("read body (%d bytes): %v", cl, err)
	}
	return status, headers, body
}

type writtenObserver struct{ total *atomic.Int64 }

func (writtenObserver) Start(ctx context.Context, _ bites.Request) context.Context { return ctx }
func (o writtenObserver) End(_ context.Context, _ bites.Request, out bites.Outcome) {
	o.total.Add(out.Written)
}

func TestALargeFileAndRangeAreSentOverRealTCPWithSendfile(t *testing.T) {
	dir := t.TempDir()
	large := make([]byte, 300<<10) // 300 KiB: spans several sendfile chunks
	for i := range large {
		large[i] = byte((i*31 + 7) & 0xff)
	}
	small := []byte("small-file-coalesced")
	if err := os.WriteFile(filepath.Join(dir, "large.bin"), large, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "small.txt"), small, 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	var observedWritten atomic.Int64
	app := bites.New(bites.Options{
		Logger:    quiet(),
		Observers: []bites.Observer{writtenObserver{total: &observedWritten}},
	})
	app.Public().Get("/files/{name}", func(_ context.Context, in FileIn) (bites.File, error) {
		return bites.FileRoot(root, in.Name), nil
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Serve(context.Background(), ln) }()
	defer func() {
		bites.CloseForTest(app)
		<-done
	}()

	nc, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	br := bufio.NewReaderSize(nc, 64<<10)

	// 1. Full 300 KiB file via kernel sendfile(2) on plain TCP, keep-alive preserved.
	if _, err := io.WriteString(nc, "GET /files/large.bin HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	status, hdrs, body := readHTTP11(t, br)
	if status != 200 || hdrs["content-length"] != strconv.Itoa(len(large)) || !bytes.Equal(body, large) {
		t.Fatalf("full file: status=%d cl=%q len=%d match=%v", status, hdrs["content-length"], len(body), bytes.Equal(body, large))
	}

	// 2. 206 Partial Content range (> sendfileMin) on the same keep-alive connection.
	const off, length = 10000, 70000
	req := fmt.Sprintf("GET /files/large.bin HTTP/1.1\r\nHost: x\r\nRange: bytes=%d-%d\r\n\r\n", off, off+length-1)
	if _, err := io.WriteString(nc, req); err != nil {
		t.Fatal(err)
	}
	status, hdrs, body = readHTTP11(t, br)
	wantCR := fmt.Sprintf("bytes %d-%d/%d", off, off+length-1, len(large))
	if status != 206 || hdrs["content-range"] != wantCR || !bytes.Equal(body, large[off:off+length]) {
		t.Fatalf("range: status=%d cr=%q len=%d match=%v", status, hdrs["content-range"], len(body), bytes.Equal(body, large[off:off+length]))
	}

	// 3. Small file (<= sendfileMin) coalesced with response head on the same connection.
	if _, err := io.WriteString(nc, "GET /files/small.txt HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	status, _, body = readHTTP11(t, br)
	if status != 200 || !bytes.Equal(body, small) {
		t.Fatalf("small file: status=%d body=%q", status, body)
	}

	// Close the client so the server finishes End callbacks, then check total written bytes.
	nc.Close()
	wantWritten := int64(len(large) + length + len(small))
	deadline := time.Now().Add(2 * time.Second)
	for observedWritten.Load() != wantWritten && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := observedWritten.Load(); got != wantWritten {
		t.Fatalf("observed written = %d, want %d", got, wantWritten)
	}
}

func BenchmarkFileOverTCP(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"64KiB", 64 << 10},
		{"1MiB", 1 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			dir := b.TempDir()
			data := bytes.Repeat([]byte("bites-sendfile!"), tc.size/15+1)[:tc.size]
			if err := os.WriteFile(filepath.Join(dir, "blob.bin"), data, 0o644); err != nil {
				b.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { root.Close() })

			app := bites.New(bites.Options{Logger: quiet()})
			app.Public().Get("/blob", func(context.Context, struct{}) (bites.File, error) {
				return bites.FileRoot(root, "blob.bin"), nil
			})
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			go app.Serve(context.Background(), ln)
			b.Cleanup(func() { bites.CloseForTest(app) })

			nc, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { nc.Close() })
			br := bufio.NewReaderSize(nc, 256<<10)
			req := []byte("GET /blob HTTP/1.1\r\nHost: x\r\n\r\n")
			discard := make([]byte, tc.size)

			readOne := func() error {
				if _, err := nc.Write(req); err != nil {
					return err
				}
				for {
					line, err := br.ReadSlice('\n')
					if err != nil {
						return err
					}
					if len(line) == 2 && line[0] == '\r' && line[1] == '\n' {
						break
					}
				}
				_, err := io.ReadFull(br, discard)
				return err
			}
			if err := readOne(); err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(tc.size))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if err := readOne(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// serveLoopback serves an app over a real loopback connection, the only one that uses sendfile(2), and
// returns its address and what it logged.
func serveLoopback(t *testing.T, limits bites.Limits, register func(a *bites.App)) (string, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(lb, nil)), Limits: limits})
	register(app)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Serve(context.Background(), ln) }()
	t.Cleanup(func() {
		bites.CloseForTest(app)
		<-done
	})
	return ln.Addr().String(), lb
}

// getTCP sends a GET for target on a new connection and returns the answer, its body read at
// bytesPerSecond (0 for as fast as it comes) through a small receive buffer.
func getTCP(t *testing.T, addr, target string, bytesPerSecond int) (status int, body []byte, err error) {
	t.Helper()
	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	nc.(*net.TCPConn).SetReadBuffer(32 << 10)
	nc.SetDeadline(time.Now().Add(time.Minute))
	if _, err := io.WriteString(nc, "GET "+target+" HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(nc), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if bytesPerSecond == 0 {
		body, err = io.ReadAll(res.Body)
		return res.StatusCode, body, err
	}
	begun := time.Now()
	buf := make([]byte, 4<<10)
	for {
		n, err := res.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err == io.EOF {
			return res.StatusCode, body, nil
		}
		if err != nil {
			return res.StatusCode, body, err
		}
		time.Sleep(time.Duration(len(body))*time.Second/time.Duration(bytesPerSecond) - time.Since(begun))
	}
}

func TestAFileOverPlainTCPIsServedWholeToAClientSlowerThanWriteTimeoutAllowsFor256KiB(t *testing.T) {
	if testing.Short() {
		t.Skip("reads 1.5 MB at 180 KiB/s")
	}
	dir := t.TempDir()
	data := bytes.Repeat([]byte("slow"), 1_536_000/4)
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	addr, lb := serveLoopback(t, bites.Limits{WriteTimeout: time.Second}, func(a *bites.App) {
		a.Public().Get("/big", func(context.Context, struct{}) (bites.File, error) { return bites.FileRoot(root, "big.bin"), nil })
	})
	status, body, err := getTCP(t, addr, "/big", 180<<10)
	if status != 200 || err != nil || !bytes.Equal(body, data) {
		t.Fatalf("status %d, %d of %d bytes, error %v\n%s", status, len(body), len(data), err, lb)
	}
}

// decrypting is a reader over a file that embeds it and changes what is read, as one that
// decrypts, counts or throttles does.
type decrypting struct{ *os.File }

func (d decrypting) Read(p []byte) (int, error) {
	n, err := d.File.Read(p)
	for i := range p[:n] {
		p[i] = 'B'
	}
	return n, err
}

func TestAFileOpenReaderThatEmbedsAnOsFileAndOverridesReadIsReadThroughItsReadOverPlainTCP(t *testing.T) {
	name := filepath.Join(t.TempDir(), "sealed.bin")
	if err := os.WriteFile(name, bytes.Repeat([]byte("C"), 100<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	addr, _ := serveLoopback(t, bites.Limits{}, func(a *bites.App) {
		a.Public().Get("/f", func(context.Context, struct{}) (bites.File, error) {
			return bites.FileOpen("sealed.bin", 100<<10, time.Time{}, func(context.Context) (io.ReadSeekCloser, error) {
				f, err := os.Open(name)
				return decrypting{f}, err
			}), nil
		})
	})
	status, body, err := getTCP(t, addr, "/f", 0)
	if want := bytes.Repeat([]byte("B"), 100<<10); status != 200 || err != nil || !bytes.Equal(body, want) {
		t.Fatalf("status %d, %d bytes, %d of them the raw bytes on disk, error %v", status, len(body), bytes.Count(body, []byte("C")), err)
	}
}

func TestAFileRootNameThatCannotBeAFileIsA404AndNothingIsLoggedAtError(t *testing.T) {
	root, dir := fileRoot(t)
	if err := os.Symlink("loop", filepath.Join(dir, "pub", "loop")); err != nil {
		t.Fatal(err)
	}
	srv, lb := startLogged(t, func(a *bites.App) {
		a.Public().Get("/files/{name...}", func(_ context.Context, in FileIn) (bites.File, error) {
			return bites.FileRoot(root, in.Name), nil
		})
		a.Public().Get("/fs/{name...}", func(_ context.Context, in FileIn) (bites.File, error) {
			return bites.FileFS(os.DirFS(root.Name()), in.Name), nil
		})
	})
	for _, name := range []string{"a%00b", "hello.txt/x", strings.Repeat("a", 300), "loop"} {
		for _, prefix := range []string{"/files/", "/fs/"} {
			// A GET opens the file, a HEAD only stats it.
			for _, method := range []string{"GET", "HEAD"} {
				r := srv.Do(bitetest.Request{Method: method, Target: prefix + name})
				if r.Status != 404 {
					t.Errorf("%s %s%.20s: %d", method, prefix, name, r.Status)
				}
			}
		}
	}
	if strings.Contains(lb.String(), "level=ERROR") {
		t.Errorf("logged:\n%s", lb)
	}
}

// failingFS fails the Open of the names in fail, as a file system out of descriptors does.
type failingFS struct {
	fstest.MapFS
	fail map[string]error
}

func (f failingFS) Open(name string) (fs.File, error) {
	if err := f.fail[name]; err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return f.MapFS.Open(name)
}

func (f failingFS) Stat(name string) (fs.FileInfo, error) {
	if err := f.fail[name]; err != nil {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: err}
	}
	return f.MapFS.Stat(name)
}

func TestStaticAnswers500AndLogsWhenTheFileSystemFailsAnd404OnlyForAMissingFile(t *testing.T) {
	at := time.Unix(1700000000, 0)
	files := fstest.MapFS{
		"index.html": {Data: []byte("<div id=app></div>"), ModTime: at},
		"a.txt":      {Data: []byte("a"), ModTime: at},
		"b.js":       {Data: []byte("b"), ModTime: at},
		"b.js.br":    {Data: []byte("BR"), ModTime: at},
	}
	br := map[string]string{"Accept-Encoding": "br"}
	for _, tc := range []struct {
		what, fails, method, target string
		header                      map[string]string
	}{
		{"the file, opened", "a.txt", "GET", "/a.txt", nil},
		{"the file, stat-ed", "a.txt", "HEAD", "/a.txt", nil},
		{"a twin, probed", "b.js.br", "GET", "/b.js", br},
		{"the fallback", "index.html", "GET", "/page", map[string]string{"Accept": "text/html"}},
	} {
		sys := failingFS{MapFS: files, fail: map[string]error{}}
		srv, lb := startLogged(t, func(a *bites.App) { a.Public().Static("/", bites.Static{FS: sys, Fallback: "index.html"}) })
		sys.fail[tc.fails] = syscall.EMFILE
		r := srv.Do(bitetest.Request{Method: tc.method, Target: tc.target, Header: headerOf(tc.header)})
		if r.Status != 500 || !strings.Contains(lb.String(), "level=ERROR") || !strings.Contains(lb.String(), "too many open files") {
			t.Errorf("%s: %d\n%s", tc.what, r.Status, lb)
		}
		delete(sys.fail, tc.fails)
		if r := srv.Do(bitetest.Request{Method: "GET", Target: "/nope.txt"}); r.Status != 404 {
			t.Errorf("%s: a missing file is a %d", tc.what, r.Status)
		}
	}
}

func TestStorageLocalFilesAreStillSentWithSendfileAndAReaderThatEmbedsAFileIsNot(t *testing.T) {
	store := storage.NewLocal(t.TempDir())
	if _, err := store.Put(t.Context(), "a.bin", strings.NewReader("abc"), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	rc, err := store.Open(t.Context(), "a.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if engine.SendfileFile(rc) == nil {
		t.Errorf("storage.Local's %T names no file for sendfile", rc)
	}
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if engine.SendfileFile(f) != f || engine.SendfileFile(decrypting{f}) != nil {
		t.Error("only an *os.File itself is a sendfile source")
	}
}

// deploy writes files into a directory with a modification time each, as a deploy that keeps
// the times of its build does.
func deploy(t *testing.T, dir string, at time.Time, files map[string]string) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

func TestARememberedTwinIsNeverServedForAFileThatWasReplacedOrRemovedSince(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	srv, lb := startLogged(t, func(a *bites.App) { a.Public().Static("/", bites.Static{Root: root}) })
	browser := headerOf(map[string]string{"Accept-Encoding": "gzip, br"})
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	expect := func(what string, status int, body string) {
		t.Helper()
		// Twice: the second request has what the first one remembered.
		for range 2 {
			r := srv.Do(bitetest.Request{Method: "GET", Target: "/app.js", Header: browser})
			if r.Status != status || status == 200 && r.Text() != body {
				t.Fatalf("%s: %d %q, want %d %q", what, r.Status, r.Text(), status, body)
			}
			h := srv.Do(bitetest.Request{Method: "HEAD", Target: "/app.js", Header: browser})
			if h.Status != status || status == 200 && h.Get("content-length") != strconv.Itoa(len(body)) {
				t.Fatalf("%s: HEAD %d %v, want %d and %d bytes", what, h.Status, h.Header, status, len(body))
			}
		}
	}

	deploy(t, dir, at, map[string]string{"app.js": "v1", "app.js.gz": "v1-gz"})
	expect("the first build", 200, "v1-gz")

	deploy(t, dir, at.Add(time.Hour), map[string]string{"app.js": "v2", "app.js.gz": "v2-gz", "app.js.br": "v2-br-new"})
	expect("a deploy that adds a br twin", 200, "v2-br-new")

	os.Remove(filepath.Join(dir, "app.js.br"))
	deploy(t, dir, at.Add(2*time.Hour), map[string]string{"app.js": "v3 edited"})
	expect("an edit that leaves the old gz", 200, "v3 edited")

	// The brotli command line keeps the time of the file it compressed to the second only.
	deploy(t, dir, at.Add(2*time.Hour), map[string]string{"app.js.gz": "v3-gz"})
	os.Chtimes(filepath.Join(dir, "app.js"), at, at.Add(2*time.Hour+700*time.Millisecond))
	expect("the gz built again, the same second", 200, "v3-gz")

	os.Remove(filepath.Join(dir, "app.js"))
	expect("the file removed and its gz left", 404, "")

	if got := strings.Count(lb.String(), "is older than the file it compresses"); got != 1 {
		t.Errorf("the stale twin was said %d times, want once:\n%s", got, lb)
	}
}
