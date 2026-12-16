package bites_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/internal/proxyproto"
	"github.com/nevindra/bites/internal/ws"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/session"
	"github.com/nevindra/bites/stdhttp"
)

// Exploration benchmarks for the response side: error answers, large JSON answers and bodies,
// gzip, files, conditional and range requests, a mounted net/http handler, the OpenAPI document,
// pipelining, and Registration. Not a guard: a harness for finding where CPU goes.

type xrItem struct {
	ID    int64    `json:"id"`
	Name  string   `json:"name"`
	Email string   `json:"email"`
	Age   int      `json:"age"`
	Tags  []string `json:"tags"`
	Score float64  `json:"score"`
}

func xrItems(n int) []xrItem {
	words := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india", "juliet"}
	out := make([]xrItem, n)
	for i := range out {
		out[i] = xrItem{ID: int64(i + 1), Name: words[i%10] + " " + words[(i*7+3)%10] + strconv.Itoa(i*31), Email: words[i%10] + strconv.Itoa(i) + "@example.com",
			Age: 18 + i%60, Tags: []string{words[(i*3)%10], words[(i*5)%10]}, Score: float64(i) * 1.25}
	}
	return out
}

type xrNoIn struct{}

type xrIDIn struct {
	ID int64 `path:"id"`
}

type xrBodyIn struct {
	Body struct {
		Title  string
		Author struct {
			Name  string
			Email string
			Age   int
		}
		Items []xrItem
	}
}

type xrBodyPathIn struct {
	ID   int64 `path:"id"`
	Body struct {
		Title string
		Items []xrItem
	}
}

type xrValidPathIn struct {
	ID   int64 `path:"id"`
	Body struct{ Age int }
}

func (in *xrValidPathIn) Validate() error { return nil }

type xrValidIn struct {
	Body struct{ Age int }
}

func (in *xrValidIn) Validate() error {
	if in.Body.Age < 0 {
		return bites.InvalidAt("body.age", "must not be negative")
	}
	return nil
}

type xrFileIn struct {
	Name string `path:"name"`
}

var xrMu sync.Mutex

// xrRead reads one answer: the status code, and the head when keep is not nil. The body is
// skipped by Content-Length or chunk by chunk; a 304 or 204 has none.
func xrRead(br *bufio.Reader, keep *strings.Builder) (int, error) {
	line, err := br.ReadSlice('\n')
	if err != nil {
		return 0, err
	}
	if keep != nil {
		keep.Write(line)
	}
	if len(line) < 12 {
		return 0, fmt.Errorf("short status line %q", line)
	}
	status := int(line[9]-'0')*100 + int(line[10]-'0')*10 + int(line[11]-'0')
	clen, chunked := -1, false
	for {
		line, err = br.ReadSlice('\n')
		if err != nil {
			return 0, err
		}
		if keep != nil {
			keep.Write(line)
		}
		if len(line) <= 2 {
			break
		}
		if len(line) > 16 && bytes.EqualFold(line[:15], []byte("content-length:")) {
			clen, _ = strconv.Atoi(strings.TrimSpace(string(line[15:])))
		} else if len(line) > 20 && bytes.EqualFold(line[:18], []byte("transfer-encoding:")) && bytes.Contains(bytes.ToLower(line), []byte("chunked")) {
			chunked = true
		}
	}
	switch {
	case status == 304 || status == 204 || status/100 == 1:
		return status, nil
	case chunked:
		for {
			line, err = br.ReadSlice('\n')
			if err != nil {
				return 0, err
			}
			n, _ := strconv.ParseInt(strings.TrimSpace(string(line)), 16, 64)
			if _, err = br.Discard(int(n) + 2); err != nil {
				return 0, err
			}
			if n == 0 {
				return status, nil
			}
		}
	case clen >= 0:
		_, err = br.Discard(clen)
		return status, err
	}
	return 0, fmt.Errorf("answer %d has no length", status)
}

// xrRun runs one sub-benchmark: the request bytes are written in one Write and `answers`
// answers read, one connection a RunParallel goroutine. The status is checked once before timing.
func xrRun(b *testing.B, request []byte, answers, wantStatus int, register func(a *bites.App), opts ...func(*bites.Options)) {
	o := bites.Options{Clock: clock.Real(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)

	register(app)
	ln := memconn.Listen(bites.ClockForTest(app))
	go app.Serve(context.Background(), ln)
	defer bites.CloseForTest(app)
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		b.Fatal(err)
	}
	var head strings.Builder
	br := bufio.NewReaderSize(c, 64<<10)
	c.Write(request)
	for range answers {
		got, err := xrRead(br, &head)
		if err != nil || got != wantStatus {
			b.Fatalf("status %d (err %v), want %d:\n%s", got, err, wantStatus, head.String())
		}
	}
	c.Close()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		xrMu.Lock()
		c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
		xrMu.Unlock()
		if err != nil {
			b.Error(err)
			return
		}
		defer c.Close()
		br := bufio.NewReaderSize(c, 64<<10)
		for pb.Next() {
			c.Write(request)
			for range answers {
				if _, err := xrRead(br, nil); err != nil {
					b.Error(err)
					return
				}
			}
		}
	})
}

func xrGet(target, extra string) []byte {
	return []byte("GET " + target + " HTTP/1.1\r\nHost: x\r\n" + extra + "\r\n")
}

func xrPost(target, body string) []byte {
	return []byte("POST " + target + " HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body)
}

func xrJSONBody(items int) string {
	var sb strings.Builder
	sb.WriteString(`{"title":"a report with a title","author":{"name":"Ada Lovelace","email":"ada@example.com","age":36},"items":[`)
	for i, it := range xrItems(items) {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"id":%d,"name":%q,"email":%q,"age":%d,"tags":["%s","%s"],"score":%v}`, it.ID, it.Name, it.Email, it.Age, it.Tags[0], it.Tags[1], it.Score)
	}
	sb.WriteString(`]}`)
	return sb.String()
}

func BenchmarkExploreResponses(b *testing.B) {
	items := map[int][]xrItem{}
	for _, n := range []int{45, 100, 700, 1000} {
		items[n] = xrItems(n)
	}
	list := func(n int) func(a *bites.App) {
		return func(a *bites.App) {
			a.Public().Get("/l", func(context.Context, xrNoIn) ([]xrItem, error) { return items[n], nil })
		}
	}
	dir := b.TempDir()
	small, big := make([]byte, 4<<10), make([]byte, 1<<20)
	for i := range small {
		small[i] = byte('a' + i%23)
	}
	for i := range big {
		big[i] = byte('a' + (i*7)%251%26)
	}
	os.WriteFile(filepath.Join(dir, "small.txt"), small, 0o644)
	os.WriteFile(filepath.Join(dir, "big.txt"), big, 0o644)
	root, err := os.OpenRoot(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer root.Close()
	fileRoute := func(a *bites.App) {
		a.Public().Get("/files/{name}", func(_ context.Context, in xrFileIn) (bites.File, error) {
			return bites.FileRoot(root, in.Name), nil
		})
	}
	// The ETag of small.txt, asked once from a throwaway app.
	etag := func() string {
		app := bites.New(bites.Options{Clock: clock.Real(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

		fileRoute(app)
		ln := memconn.Listen(bites.ClockForTest(app))
		go app.Serve(context.Background(), ln)
		defer bites.CloseForTest(app)
		c, _ := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
		defer c.Close()
		c.Write(xrGet("/files/small.txt", ""))
		var h strings.Builder
		xrRead(bufio.NewReader(c), &h)
		for _, l := range strings.Split(h.String(), "\r\n") {
			if strings.HasPrefix(strings.ToLower(l), "etag:") {
				return strings.TrimSpace(l[5:])
			}
		}
		b.Fatalf("no etag:\n%s", h.String())
		return ""
	}()
	gz := func(o *bites.Options) { o.Compression = &bites.Compression{} }

	hello := func(a *bites.App) {
		a.Public().Get("/users/{id}", func(_ context.Context, in xrIDIn) (xrItem, error) { return items[45][0], nil })
		a.Public().Post("/users", func(_ context.Context, in xrBodyIn) (xrItem, error) { return items[45][0], nil })
		a.Public().Post("/valid", func(_ context.Context, in xrValidIn) (xrItem, error) { return items[45][0], nil })
	}
	pipe := bytes.Repeat(xrGet("/users/42", ""), 16)
	openapiApp := func(a *bites.App) {
		for i := range 50 {
			p := fmt.Sprintf("/r%d/{id}", i)
			switch i % 3 {
			case 0:
				a.Public().Get(p, func(_ context.Context, in xrIDIn) (xrItem, error) { return xrItem{}, nil })
			case 1:
				a.Public().Post(p, func(_ context.Context, in xrBodyPathIn) (xrItem, error) { return xrItem{}, nil })
			default:
				a.Public().Put(p, func(_ context.Context, in xrValidPathIn) ([]xrItem, error) { return nil, nil })
			}
		}
		a.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
	}
	type v struct {
		name    string
		req     []byte
		answers int
		status  int
		reg     func(a *bites.App)
		opts    []func(*bites.Options)
	}
	for _, c := range []v{
		{"err_404", xrGet("/nope", ""), 1, 404, hello, nil},
		{"err_405", []byte("DELETE /users/42 HTTP/1.1\r\nHost: x\r\n\r\n"), 1, 405, hello, nil},
		{"err_400_path", xrGet("/users/abc", ""), 1, 400, hello, nil},
		{"err_400_json", xrPost("/users", `{"title": "x", "author": {`), 1, 400, hello, nil},
		{"err_400_validate", xrPost("/valid", `{"age": -1}`), 1, 400, hello, nil},
		{"list_100", xrGet("/l", ""), 1, 200, list(100), nil},
		{"list_1000", xrGet("/l", ""), 1, 200, list(1000), nil},
		{"body_16KiB_in", xrPost("/users", xrJSONBody(100)), 1, 200, hello, nil},
		{"gzip_4KiB", xrGet("/l", "Accept-Encoding: gzip\r\n"), 1, 200, list(45), []func(*bites.Options){gz}},
		{"gzip_64KiB", xrGet("/l", "Accept-Encoding: gzip\r\n"), 1, 200, list(700), []func(*bites.Options){gz}},
		{"nogzip_4KiB_ref", xrGet("/l", ""), 1, 200, list(45), nil},
		{"nogzip_64KiB_ref", xrGet("/l", ""), 1, 200, list(700), nil},
		{"file_4KiB", xrGet("/files/small.txt", ""), 1, 200, fileRoute, nil},
		{"file_1MiB", xrGet("/files/big.txt", ""), 1, 200, fileRoute, nil},
		{"file_304", xrGet("/files/small.txt", "If-None-Match: "+etag+"\r\n"), 1, 304, fileRoute, nil},
		{"file_range", xrGet("/files/big.txt", "Range: bytes=1000-5095\r\n"), 1, 206, fileRoute, nil},
		{"static_4KiB", xrGet("/s/small.txt", ""), 1, 200, func(a *bites.App) { a.Public().Static("/s", bites.Static{Root: root}) }, nil},
		{"html_bytes", xrGet("/h", ""), 1, 200, func(a *bites.App) {
			page := bytes.Repeat([]byte("<p>hello</p>"), 300)
			a.Public().Get("/h", func(context.Context, xrNoIn) (bites.Bytes, error) {
				return bites.Bytes{ContentType: "text/html; charset=utf-8", Body: page}, nil
			})
		}, nil},
		{"stdhttp_mount", xrGet("/plain", ""), 1, 200, func(a *bites.App) {
			stdhttp.Handle(a.Public(), "/plain", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"id":42,"name":"Ada Lovelace","email":"ada@example.com","age":36}`))
			}))
		}, nil},
		{"openapi_50routes", xrGet("/openapi.json", ""), 1, 200, openapiApp, nil},
		{"pipelined_16_GET", pipe, 16, 200, hello, nil},
		{"single_GET_ref", xrGet("/users/42", ""), 1, 200, hello, nil},
	} {
		b.Run(c.name, func(b *testing.B) { xrRun(b, c.req, c.answers, c.status, c.reg, c.opts...) })
	}
}

func BenchmarkExploreRegistration(b *testing.B) {
	for _, n := range []int{50, 500} {
		b.Run(fmt.Sprintf("routes_%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				app := bites.New(bites.Options{Clock: clock.Real(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

				for i := range n {
					p := fmt.Sprintf("/r%d/{id}", i)
					switch i % 4 {
					case 0:
						app.Public().Get(p, func(_ context.Context, in xrIDIn) (xrItem, error) { return xrItem{}, nil })
					case 1:
						app.Public().Post(p, func(_ context.Context, in xrBodyPathIn) (xrItem, error) { return xrItem{}, nil })
					case 2:
						app.Public().Put(p, func(_ context.Context, in xrValidPathIn) ([]xrItem, error) { return nil, nil })
					default:
						app.Public().Delete(p, func(_ context.Context, in xrIDIn) (bites.NoContent, error) { return bites.NoContent{}, nil })
					}
				}
				app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
				bites.StartForTest(app)
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(n), "ns/route")
		})
	}
}

// exploreRead reads one answer with a Content-Length body and returns its status code.
func exploreRead(br *bufio.Reader) (int, error) {
	line, err := br.ReadSlice('\n')
	if err != nil {
		return 0, err
	}
	code, _ := strconv.Atoi(string(line[9:12]))
	cl := 0
	for {
		line, err = br.ReadSlice('\n')
		if err != nil {
			return 0, err
		}
		if len(line) == 2 {
			break
		}
		if len(line) > 16 && (line[0] == 'C' || line[0] == 'c') && strings.EqualFold(string(line[:15]), "content-length:") {
			cl, _ = strconv.Atoi(strings.TrimSpace(string(line[15:])))
		}
	}
	_, err = br.Discard(cl)
	return code, err
}

func exploreGetHandler(_ context.Context, in struct {
	ID int64 `path:"id"`
}) (budgetOut, error) {
	return budgetOut{ID: in.ID, Name: "Ada Lovelace", Email: "ada@example.com", Age: 36}, nil
}

func getReq(target, extra string) []byte {
	return []byte("GET " + target + " HTTP/1.1\r\nHost: x\r\n" + extra + "\r\n")
}

// exploreMem serves register over memory and times request on one connection a goroutine.
func exploreMem(b *testing.B, opts []bites.Option, register func(*bites.App), request []byte, wantStatus int) {
	app := newWith(append([]bites.Option{bites.WithClock(clock.Real()), bites.WithLogger(quiet())}, opts...)...)

	register(app)
	ln := memconn.Listen(bites.ClockForTest(app))
	go app.Serve(context.Background(), ln)
	defer bites.CloseForTest(app)
	var mu sync.Mutex
	dial := func() (net.Conn, *bufio.Reader) {
		mu.Lock()
		defer mu.Unlock()
		c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
		if err != nil {
			b.Fatal(err)
		}
		return c, bufio.NewReaderSize(c, 8192)
	}
	c, br := dial()
	c.Write(request)
	if code, err := exploreRead(br); err != nil || code != wantStatus {
		b.Fatalf("first answer: %d %v, want %d", code, err, wantStatus)
	}
	c.Close()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		c, br := dial()
		defer c.Close()
		for pb.Next() {
			c.Write(request)
			if _, err := exploreRead(br); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

func exploreTLSConfig(b *testing.B) (*tls.Config, *x509.CertPool) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "x.test"}, DNSNames: []string{"x.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		b.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}, pool
}

func exploreProxyV2() []byte {
	b := []byte{0x0D, 0x0A, 0x0D, 0x0A, 0x00, 0x0D, 0x0A, 0x51, 0x55, 0x49, 0x54, 0x0A, 0x21, 0x11, 0, 0}
	addr := append([]byte{198, 51, 100, 9, 203, 0, 113, 1}, 0, 0, 0, 0)
	binary.BigEndian.PutUint16(addr[8:], 5123)
	binary.BigEndian.PutUint16(addr[10:], 443)
	binary.BigEndian.PutUint16(b[14:], uint16(len(addr)))
	return append(b, addr...)
}

type exploreCount struct{ n int }

func (w *exploreCount) Write(p []byte) (int, error) { w.n += len(p); return len(p), nil }

func BenchmarkExploreSecurity(b *testing.B) {
	var k bites.Key
	for i := range k {
		k[i] = byte(i + 1)
	}
	seedApp := bites.New(bites.Options{})
	sc, err := coreapi.TryGetSession[bites.App, bites.SetCookie]().Issue(seedApp, session.NewSessions[budgetCart](seedApp, session.SessionOptions{Keys: []bites.Key{k}}), budgetCart{Items: []string{"tea", "milk"}})
	if err != nil {
		b.Fatal(err)
	}
	cookie := "Cookie: " + sc.Name + "=" + sc.Value + "\r\n"
	const target = "/users/42?expand=true&page=3"
	const token = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJhZGEifQ.c2lnbmF0dXJlLXNpZ25hdHVyZQ"
	const csrfTok = "q1w2e3r4t5y6u7i8o9p0a1s2d3f4g5h6j7k8l9z0x1c"
	csrfMW := middleware.CSRF(middleware.CSRFOptions{Origins: []string{"https://app.example.com"}})
	trusted := bites.WithTrustedProxies(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}})
	verifyBearer := func(_ context.Context, tok bites.BearerCredential) (budgetUser, error) {
		if string(tok) != token {
			return budgetUser{}, bites.Unauthorized("the token is not valid")
		}
		return budgetUser{ID: "ada"}, nil
	}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("ada:secret"))
	m := observe.NewMetrics()

	for _, v := range []struct {
		name    string
		opts    []bites.Option
		reg     func(a *bites.App)
		request []byte
	}{
		{"baseline_GET", nil, func(a *bites.App) { a.Public().Get("/users/{id}", exploreGetHandler) }, getReq("/users/42", "")},
		{"baseline_POST", nil, func(a *bites.App) { a.Public().Post("/users/{id}", budgetHandler) }, post(target, typedBody)},
		{"Sessions_read", nil, func(a *bites.App) {
			session.NewSessions[budgetCart](a, session.SessionOptions{Keys: []bites.Key{k}})
			a.Public().Get("/c/{id}", func(_ context.Context, in budgetCartIn) (budgetCart, error) { v, _ := in.S.Get(); return v, nil })
		}, getReq("/c/1", cookie)},
		{"Sessions_save", nil, func(a *bites.App) {
			session.NewSessions[budgetCart](a, session.SessionOptions{Keys: []bites.Key{k}})
			a.Public().Get("/c/{id}", func(_ context.Context, in budgetCartIn) (budgetCart, error) {
				v, _ := in.S.Get()
				in.S.Set(v)
				return v, nil
			})
		}, getReq("/c/1", cookie)},
		{"CSRF_POST_token", nil, func(a *bites.App) { a.Use(csrfMW); a.Public().Post("/users/{id}", budgetHandler) },
			postWith(target, "Cookie: s=1; __Host-csrf="+csrfTok+"\r\nX-CSRF-Token: "+csrfTok+"\r\n", typedBody)},
		{"CSRF_POST_origin", nil, func(a *bites.App) { a.Use(csrfMW); a.Public().Post("/users/{id}", budgetHandler) },
			postWith(target, "Cookie: s=1\r\nSec-Fetch-Site: same-origin\r\n", typedBody)},
		{"CSRF_GET_issues", nil, func(a *bites.App) { a.Use(csrfMW); a.Public().Get("/users/{id}", exploreGetHandler) }, getReq("/users/42", "")},
		{"BasicCredential", nil, func(a *bites.App) {
			a.Provide(func(_ context.Context, c bites.BasicCredential) (budgetUser, error) {
				if c.User != "ada" || c.Password != "secret" {
					return budgetUser{}, bites.Unauthorized("the credentials are not valid")
				}
				return budgetUser{ID: c.User}, nil
			})
			a.Public().Post("/users/{id}", budgetAuthedHandler)
		}, postWith(target, "Authorization: "+basic+"\r\n", typedBody)},
		{"BearerCredential", nil, func(a *bites.App) { a.Provide(verifyBearer); a.Public().Post("/users/{id}", budgetAuthedHandler) },
			postWith(target, "Authorization: Bearer "+token+"\r\n", typedBody)},
		{"APIKeyCredential", nil, func(a *bites.App) {
			a.Provide(func(_ context.Context, d struct {
				Key bites.APIKeyCredential `header:"X-API-Key"`
			}) (budgetUser, error) {
				if string(d.Key) != "k_live_0123456789abcdef" {
					return budgetUser{}, bites.Unauthorized("the key is not valid")
				}
				return budgetUser{ID: "svc"}, nil
			})
			a.Public().Post("/users/{id}", budgetAuthedHandler)
		}, postWith(target, "X-API-Key: k_live_0123456789abcdef\r\n", typedBody)},
		{"BearerToken", nil, func(a *bites.App) {
			a.Require(bites.BearerToken(bites.NewSecret(token))).Post("/users/{id}", budgetHandler)
		},
			postWith(target, "Authorization: Bearer "+token+"\r\n", typedBody)},
		{"APIKey", nil, func(a *bites.App) {
			a.Require(bites.APIKey("X-API-Key", bites.NewSecret("k_live_0123456789abcdef"))).Post("/users/{id}", budgetHandler)
		}, postWith(target, "X-API-Key: k_live_0123456789abcdef\r\n", typedBody)},
		{"SecurityHeaders", nil, func(a *bites.App) { a.Use(middleware.SecurityHeaders()); a.Public().Post("/users/{id}", budgetHandler) }, post(target, typedBody)},
		{"CORS_preflight", nil, func(a *bites.App) {
			a.Use(middleware.CORS(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, Credentials: true}))
			a.Public().Post("/users/{id}", budgetHandler)
		}, []byte("OPTIONS /users/42 HTTP/1.1\r\nHost: x\r\nOrigin: https://app.example.com\r\nAccess-Control-Request-Method: POST\r\nAccess-Control-Request-Headers: content-type\r\n\r\n")},
		{"Metrics_request", nil, func(a *bites.App) { bites.WithObserver(m)(a); a.Public().Post("/users/{id}", budgetHandler) }, post(target, typedBody)},
		{"Health_livez", []bites.Option{bites.WithHealth(bites.Health{Live: "/livez", Ready: "/readyz"})}, func(a *bites.App) { a.Public().Get("/users/{id}", exploreGetHandler) }, getReq("/livez", "")},
		{"TrustedProxy_XFF5", []bites.Option{trusted}, func(a *bites.App) { a.Use(readsClient); a.Public().Post("/users/{id}", budgetHandler) },
			postWith(target, "X-Forwarded-For: 1.1.1.1, 2.2.2.2, 3.3.3.3, 198.51.100.9, 203.0.113.7\r\nX-Forwarded-Proto: https\r\n", typedBody)},
	} {
		code := 200
		if v.name == "CORS_preflight" {
			code = 204
		}
		b.Run(v.name, func(b *testing.B) { exploreMem(b, v.opts, v.reg, v.request, code) })
	}

	// The limit.Rate cases are BenchmarkRate in limit/bench_test.go.

	b.Run("Metrics_scrape_50routes", func(b *testing.B) {
		mm := observe.NewMetrics()
		app := bites.New(bites.Options{Clock: clock.Real(), Logger: quiet(), Observers: []bites.Observer{mm}})

		observe.ServeMetrics(app.Public(), "/metrics", mm)
		for i := range 50 {
			app.Public().Get("/r"+strconv.Itoa(i)+"/{id}", exploreGetHandler)
		}
		ln := memconn.Listen(bites.ClockForTest(app))
		go app.Serve(context.Background(), ln)
		defer bites.CloseForTest(app)
		c, _ := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
		defer c.Close()
		br := bufio.NewReaderSize(c, 1<<16)
		for i := range 50 {
			c.Write(getReq("/r"+strconv.Itoa(i)+"/7", ""))
			if code, err := exploreRead(br); err != nil || code != 200 {
				b.Fatalf("%d %v", code, err)
			}
		}
		scrape := getReq("/metrics", "")
		c.Write(scrape)
		if code, err := exploreRead(br); err != nil || code != 200 {
			b.Fatalf("scrape: %d %v", code, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			c.Write(scrape)
			if _, err := exploreRead(br); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		var w exploreCount
		mm.WriteTo(&w)
		b.ReportMetric(float64(w.n), "scrape_bytes")
	})

	b.Run("ProxyProto_v1_parse", func(b *testing.B) {
		in := []byte("PROXY TCP4 198.51.100.9 203.0.113.1 5123 443\r\nGET / HTTP/1.1\r\n")
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if h, err := proxyproto.Parse(in); err != nil || !h.Named {
				b.Fatal(err)
			}
		}
	})
	b.Run("ProxyProto_v2_parse", func(b *testing.B) {
		in := exploreProxyV2()
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if h, err := proxyproto.Parse(in); err != nil || !h.Named {
				b.Fatal(err)
			}
		}
	})

	tlsRig := func(b *testing.B) (string, *tls.Config) {
		cfg, pool := exploreTLSConfig(b)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			b.Skip(err)
		}
		app := bites.New(bites.Options{Logger: quiet()})

		app.Public().Post("/users/{id}", budgetHandler)
		go app.Serve(context.Background(), ln, bites.TLS(cfg))
		b.Cleanup(func() { bites.CloseForTest(app) })
		return ln.Addr().String(), &tls.Config{RootCAs: pool, ServerName: "x.test"}
	}
	b.Run("TLS_request_established", func(b *testing.B) {
		addr, ccfg := tlsRig(b)
		c, err := tls.Dial("tcp", addr, ccfg)
		if err != nil {
			b.Fatal(err)
		}
		defer c.Close()
		br := bufio.NewReaderSize(c, 8192)
		req := post(target, typedBody)
		c.Write(req)
		if code, err := exploreRead(br); err != nil || code != 200 {
			b.Fatalf("%d %v", code, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			c.Write(req)
			if _, err := exploreRead(br); err != nil {
				b.Fatal(err)
			}
		}
	})
	for _, resume := range []bool{false, true} {
		name := "TLS_handshake_full"
		if resume {
			name = "TLS_handshake_resumed"
		}
		b.Run(name, func(b *testing.B) {
			addr, ccfg := tlsRig(b)
			if resume {
				ccfg.ClientSessionCache = tls.NewLRUClientSessionCache(4)
			}
			req := []byte(strings.Replace(string(post(target, typedBody)), "Host: x\r\n", "Host: x\r\nConnection: close\r\n", 1))
			one := func() {
				c, err := tls.Dial("tcp", addr, ccfg)
				if err != nil {
					b.Fatal(err)
				}
				c.Write(req)
				br := bufio.NewReaderSize(c, 4096)
				if code, err := exploreRead(br); err != nil || code != 200 {
					b.Fatalf("%d %v", code, err)
				}
				io.Copy(io.Discard, br)
				c.Close()
			}
			one()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				one()
			}
			b.StopTimer()
			if resume {
				c, err := tls.Dial("tcp", addr, ccfg)
				if err == nil {
					b.ReportMetric(map[bool]float64{true: 1, false: 0}[c.ConnectionState().DidResume], "resumed")
					c.Close()
				}
			}
		})
	}
}

type budgetCart struct {
	Items []string `json:"items"`
}

type budgetCartIn struct {
	S  session.Session[budgetCart]
	ID int64 `path:"id"`
}

// BenchmarkExploreStreams measures the streaming and body-heavy paths over memory on the real
// clock, to find where the framework's own CPU goes: WebSocket echo, realtime.Topics fan-out, bites.Events[string], bites.Upload
// and a urlencoded Form section, and the upgrade itself. The multipart rows use bites.Upload, as
// they did when the tree had no multipart Form, and the fan-out rows use Topic.

type (
	exploreEchoIn  struct{ Text string }
	exploreEchoOut struct {
		Text string `json:"text"`
	}
	exploreNoIn struct{}
)

// The file is in the external test package: a type declared inside package nilogo that is named
// like a response type is refused as a WebSocket message, so the dot import keeps the names short.
func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type feedTick struct {
	N    int64  `json:"n"`
	Room string `json:"room"`
	OK   bool   `json:"ok"`
}

const exploreWSHead = "GET /ws HTTP/1.1\r\nHost: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"

func exploreApp(b *testing.B, reg func(a *bites.App)) (*memconn.Listener, func()) {
	b.Helper()
	app := bites.New(bites.Options{Clock: clock.Real(), Logger: quiet()})

	reg(app)
	ln := memconn.Listen(bites.ClockForTest(app))
	go app.Serve(context.Background(), ln)
	return ln, func() { bites.CloseForTest(app) }
}

func exploreDial(b *testing.B, ln *memconn.Listener) net.Conn {
	b.Helper()
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		b.Fatal(err)
	}
	return c
}

// exploreUpgrade sends the handshake and reads the answer up to the blank line.
func exploreUpgrade(b *testing.B, c net.Conn) {
	b.Helper()
	if _, err := c.Write([]byte(exploreWSHead)); err != nil {
		b.Fatal(err)
	}
	var acc []byte
	buf := make([]byte, 512)
	for !bytes.HasSuffix(acc, []byte("\r\n\r\n")) {
		n, err := c.Read(buf)
		if err != nil {
			b.Fatal(err)
		}
		acc = append(acc, buf[:n]...)
	}
	if !bytes.HasPrefix(acc, []byte("HTTP/1.1 101")) {
		b.Fatalf("handshake answered %q", acc)
	}
}

// exploreReadFrame reads one unmasked server frame and discards its payload; it returns the
// opcode and the payload length.
func exploreReadFrame(br *bufio.Reader) (byte, int, error) {
	var h [2]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return 0, 0, err
	}
	n := int(h[1] & 0x7f)
	switch n {
	case 126:
		var x [2]byte
		if _, err := io.ReadFull(br, x[:]); err != nil {
			return 0, 0, err
		}
		n = int(binary.BigEndian.Uint16(x[:]))
	case 127:
		var x [8]byte
		if _, err := io.ReadFull(br, x[:]); err != nil {
			return 0, 0, err
		}
		n = int(binary.BigEndian.Uint64(x[:]))
	}
	if _, err := br.Discard(n); err != nil {
		return 0, 0, err
	}
	return h[0] & 0x0f, n, nil
}

type exploreStruct2K struct {
	ID    int64             `json:"id"`
	Room  string            `json:"room"`
	Tags  []string          `json:"tags"`
	Attrs map[string]string `json:"attrs"`
	Blob  string            `json:"blob"`
}

func exploreBig(i int64) exploreStruct2K {
	return exploreStruct2K{ID: i, Room: "lobby", Tags: []string{"a", "b", "c"},
		Attrs: map[string]string{"k1": "v1", "k2": "v2"}, Blob: strings.Repeat("x", 1900)}
}

// exploreRoundTrip sends req on one connection over and over and reads the answer, whose length
// is taken from the first one.
func exploreRoundTrip(b *testing.B, ln *memconn.Listener, req []byte) {
	c := exploreDial(b, ln)
	buf := make([]byte, 64<<10)
	c.Write(req)
	want, _ := c.Read(buf)
	if string(buf[:12]) != "HTTP/1.1 200" {
		b.Fatalf("the first answer is not a 200:\n%s", buf[:want])
	}
	c.Close()
	c = exploreDial(b, ln)
	defer c.Close()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		c.Write(req)
		if _, err := io.ReadFull(c, buf[:want]); err != nil {
			b.Fatal(err)
		}
	}
}

func exploreMultipart(fields int, fileSize int, parts int, partSize int) []byte {
	const bd = "explore-boundary"
	var body bytes.Buffer
	for i := range fields {
		fmt.Fprintf(&body, "--%s\r\nContent-Disposition: form-data; name=\"t%d\"\r\n\r\nvalue number %d\r\n", bd, i, i)
	}
	if fileSize > 0 {
		file := bytes.Repeat([]byte("0123456789abcdef"), (fileSize+15)/16)[:fileSize]
		fmt.Fprintf(&body, "--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.bin\"\r\nContent-Type: application/octet-stream\r\n\r\n", bd)
		body.Write(file)
		body.WriteString("\r\n")
	}
	if parts > 0 {
		pd := bytes.Repeat([]byte("0123456789abcdef"), (partSize+15)/16)[:partSize]
		for i := range parts {
			fmt.Fprintf(&body, "--%s\r\nContent-Disposition: form-data; name=\"p%d\"; filename=\"p%d.bin\"\r\nContent-Type: application/octet-stream\r\n\r\n", bd, i, i)
			body.Write(pd)
			body.WriteString("\r\n")
		}
	}
	fmt.Fprintf(&body, "--%s--\r\n", bd)
	head := "POST /up HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=" + bd + "\r\nContent-Length: " + strconv.Itoa(body.Len()) + "\r\n\r\n"
	return append([]byte(head), body.Bytes()...)
}

type exploreUpIn struct{ Body bites.Upload }

type exploreForm20 struct {
	A1, A2, A3, A4, A5, A6, A7, A8 string
	N1, N2, N3, N4, N5, N6         int
	B1, B2                         bool
	F1, F2                         float64
}

type exploreFormIn struct{ Form exploreForm20 }

func BenchmarkExploreStreams(b *testing.B) {
	// 1. WebSocket echo, one Socket.
	for _, mode := range []string{"bytes", "json"} {
		for _, size := range []int{32, 1 << 10, 64 << 10} {
			b.Run(fmt.Sprintf("ws_echo_%s/%dB", mode, size), func(b *testing.B) {
				ln, stop := exploreApp(b, func(a *bites.App) {
					if mode == "bytes" {
						a.Public().WebSocket("/ws", func(_ context.Context, _ exploreNoIn, s *bites.Socket[[]byte]) (bites.Inbox[[]byte], error) {
							return bites.Inbox[[]byte]{OnMessage: func(_ context.Context, m []byte) error { return s.Send(m) }}, nil
						}, bites.MaxMessage(1<<20))
					} else {
						a.Public().WebSocket("/ws", func(_ context.Context, _ exploreNoIn, s *bites.Socket[exploreEchoOut]) (bites.Inbox[exploreEchoIn], error) {
							return bites.Inbox[exploreEchoIn]{OnMessage: func(_ context.Context, m exploreEchoIn) error {
								return s.Send(exploreEchoOut{Text: m.Text})
							}}, nil
						}, bites.MaxMessage(1<<20))
					}
				})
				defer stop()
				c := exploreDial(b, ln)
				defer c.Close()
				exploreUpgrade(b, c)
				br := bufio.NewReaderSize(c, 128<<10)
				payload := bytes.Repeat([]byte("a"), size)
				if mode == "json" {
					payload = []byte(`{"text":"` + string(payload) + `"}`)
				}
				frame := ws.AppendClientFrame(nil, true, ws.OpText, payload, [4]byte{9, 8, 7, 6})
				c.Write(frame)
				op, n, err := exploreReadFrame(br)
				wantOp := byte(ws.OpBinary)
				if mode == "json" {
					wantOp = byte(ws.OpText)
				}
				if err != nil || op != wantOp || n < size {
					b.Fatalf("first echo: op %d len %d err %v", op, n, err)
				}
				b.SetBytes(int64(size))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					c.Write(frame)
					if _, _, err := exploreReadFrame(br); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N), "ns/message")
			})
		}
	}

	// 2. realtime.Topics fan-out.
	for _, subs := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("topic_publish/%dsubs", subs), func(b *testing.B) {
			topic := realtime.NewTopics[exploreEchoOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[exploreEchoOut]{})
			ln, stop := exploreApp(b, func(a *bites.App) {
				a.Public().WebSocket("/ws", func(_ context.Context, _ exploreNoIn, s *bites.Socket[exploreEchoOut]) (bites.Inbox[exploreEchoIn], error) {
					topic.Subscribe("k", s)
					return bites.Inbox[exploreEchoIn]{}, nil
				})
			})
			defer stop()
			var got atomic.Int64
			for range subs {
				c := exploreDial(b, ln)
				exploreUpgrade(b, c)
				go func() {
					buf := make([]byte, 32<<10)
					for {
						n, err := c.Read(buf)
						if err != nil {
							return
						}
						got.Add(int64(n))
					}
				}()
				defer c.Close()
			}
			for topic.Len("k") < subs {
				runtime.Gosched()
			}
			msg := exploreEchoOut{Text: "hello"}
			perMsg := int64(2 + len(`{"text":"hello"}`))
			if err := topic.Publish("k", msg); err != nil {
				b.Fatal(err)
			}
			for got.Load() < perMsg*int64(subs) {
				runtime.Gosched()
			}
			got.Store(0)
			b.ReportAllocs()
			b.ResetTimer()
			var sent int64
			for b.Loop() {
				topic.Publish("k", msg)
				sent++
				for got.Load() < sent*perMsg*int64(subs) {
					runtime.Gosched()
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N), "ns/publish")
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(subs), "ns/delivery")
		})
	}

	// 3. bites.Events[string] and Events.
	const evN = 1000
	for _, tc := range []struct {
		name string
		reg  func(a *bites.App)
	}{
		{"sse_small", func(a *bites.App) {
			a.Public().Get("/feed", func(_ context.Context, _ exploreNoIn) (bites.Events[string], error) {
				return bites.Events[string]{Run: func(_ context.Context, e bites.EventSender[string]) error {
					for range evN {
						if err := e.SendEvent(bites.Event{ID: "42", Name: "tick"}, "a line of 30 bytes of event data"); err != nil {
							return err
						}
					}
					return nil
				}}, nil
			})
		}},
		{"events_small", func(a *bites.App) {
			a.Public().Get("/feed", func(_ context.Context, _ exploreNoIn) (bites.Events[feedTick], error) {
				return bites.Events[feedTick]{Run: func(_ context.Context, e bites.EventSender[feedTick]) error {
					for i := range int64(evN) {
						if err := e.SendEvent(bites.Event{ID: "42", Name: "tick"}, feedTick{N: i, Room: "lobby", OK: true}); err != nil {
							return err
						}
					}
					return nil
				}}, nil
			})
		}},
		{"events_2KiB", func(a *bites.App) {
			a.Public().Get("/feed", func(_ context.Context, _ exploreNoIn) (bites.Events[exploreStruct2K], error) {
				return bites.Events[exploreStruct2K]{Run: func(_ context.Context, e bites.EventSender[exploreStruct2K]) error {
					for i := range int64(evN) {
						if err := e.SendEvent(bites.Event{ID: "42", Name: "tick"}, exploreBig(i)); err != nil {
							return err
						}
					}
					return nil
				}}, nil
			})
		}},
	} {
		b.Run("stream_"+tc.name, func(b *testing.B) {
			ln, stop := exploreApp(b, tc.reg)
			defer stop()
			c := exploreDial(b, ln)
			defer c.Close()
			req := []byte("GET /feed HTTP/1.1\r\nHost: x\r\n\r\n")
			buf := make([]byte, 256<<10)
			do := func() int {
				c.Write(req)
				total := 0
				var tail []byte
				for {
					m, err := c.Read(buf)
					total += m
					tail = append(tail, buf[:m]...)
					if len(tail) > 5 {
						tail = tail[len(tail)-5:]
					}
					if err != nil || string(tail) == "0\r\n\r\n" {
						return total
					}
				}
			}
			n := do()
			if n < evN*30 {
				b.Fatalf("the stream answered %d bytes", n)
			}
			b.SetBytes(int64(n))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				do()
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/evN, "ns/event")
		})
	}

	// 5. Uploads, read part by part.
	for _, tc := range []struct {
		name                        string
		fields, file, parts, partSz int
	}{
		{"3fields+4KiB", 3, 4 << 10, 0, 0},
		{"3fields+1MiB", 3, 1 << 20, 0, 0},
		{"10parts_x_64KiB", 0, 0, 10, 64 << 10},
	} {
		b.Run("upload_"+tc.name, func(b *testing.B) {
			var seen atomic.Int64
			ln, stop := exploreApp(b, func(a *bites.App) {
				a.Public().Post("/up", func(_ context.Context, in exploreUpIn) (bites.Text, error) {
					var total int64
					var buf [32 << 10]byte
					for {
						p, err := in.Body.NextPart()
						if err == io.EOF {
							break
						}
						if err != nil {
							return bites.Text{}, err
						}
						for {
							n, err := p.Read(buf[:])
							total += int64(n)
							if err != nil {
								break
							}
						}
					}
					seen.Store(total)
					return bites.Text{Body: "ok"}, nil
				}, bites.MaxBody(64<<20))
			})
			defer stop()
			req := exploreMultipart(tc.fields, tc.file, tc.parts, tc.partSz)
			c := exploreDial(b, ln)
			c.Write(req)
			buf := make([]byte, 4096)
			n, _ := c.Read(buf)
			c.Close()
			if string(buf[:12]) != "HTTP/1.1 200" {
				b.Fatalf("the first answer is not a 200:\n%s", buf[:n])
			}
			if want := int64(tc.file + tc.parts*tc.partSz); seen.Load() < want {
				b.Fatalf("handler saw %d part bytes, want at least %d", seen.Load(), want)
			}
			b.SetBytes(int64(tc.file + tc.parts*tc.partSz))
			c = exploreDial(b, ln)
			defer c.Close()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				c.Write(req)
				if _, err := io.ReadFull(c, buf[:n]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}

	// 6. A Form section with 20 fields.
	b.Run("form_20fields", func(b *testing.B) {
		ln, stop := exploreApp(b, func(a *bites.App) {
			a.Public().Post("/form", func(_ context.Context, in exploreFormIn) (bites.Text, error) {
				return bites.Text{Body: "ok"}, nil
			})
		})
		defer stop()
		body := "a1=alpha&a2=beta+gamma&a3=delta%40x.io&a4=epsilon&a5=zeta&a6=eta&a7=theta&a8=iota&n1=1&n2=22&n3=333&n4=4444&n5=55555&n6=666666&b1=true&b2=false&f1=1.5&f2=2.25"
		req := []byte("POST /form HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body)
		exploreRoundTrip(b, ln, req)
	})

	// 7. The upgrade itself.
	b.Run("ws_upgrade_open_close", func(b *testing.B) {
		ln, stop := exploreApp(b, func(a *bites.App) {
			a.Public().WebSocket("/ws", func(_ context.Context, _ exploreNoIn, s *bites.Socket[[]byte]) (bites.Inbox[[]byte], error) {
				return bites.Inbox[[]byte]{}, nil
			})
		})
		defer stop()
		closeFrame := ws.AppendClientFrame(nil, true, ws.OpClose, binary.BigEndian.AppendUint16(nil, 1000), [4]byte{1, 2, 3, 4})
		one := func() {
			c := exploreDial(b, ln)
			exploreUpgrade(b, c)
			c.Write(closeFrame)
			io.Copy(io.Discard, c)
			c.Close()
		}
		one()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			one()
		}
	})
}
