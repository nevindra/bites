package bites_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
)

type GetUser struct {
	ID     int64           `path:"id"`
	Expand bites.Opt[bool] `query:"expand"`
}

type User struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Expand bool   `json:"expand"`
}

func getUser(_ context.Context, in GetUser) (User, error) {
	return User{ID: in.ID, Name: "Ada", Expand: in.Expand.Or(false)}, nil
}

func start(t *testing.T, register func(app *bites.App)) *bitetest.Client {
	t.Helper()
	return startWith(t, register)
}

// wantSettings fails t unless log holds one "bites: settings" record with each of want, written
// key=value ("routes.POST /d.body_timeout=30s" for a member of a group), and lists a key in custom
// exactly when its want ends in " custom".
func wantSettings(t *testing.T, log string, want ...string) {
	t.Helper()
	var records []string
	for l := range strings.Lines(log) {
		if strings.Contains(l, `msg="bites: settings"`) {
			records = append(records, strings.TrimSuffix(l, "\n"))
		}
	}
	if len(records) != 1 {
		t.Fatalf("%d \"bites: settings\" records, want 1:\n%s", len(records), log)
	}
	attrs, custom, ok := strings.Cut(records[0], " custom=")
	if !ok {
		t.Fatalf("the settings record has no custom attribute:\n%s", records[0])
	}
	attrs += " "
	custom = " " + strings.Trim(custom, `"[]`) + " "
	for _, w := range want {
		kv, isCustom := strings.CutSuffix(w, " custom")
		key, value, _ := strings.Cut(kv, "=")
		written := key
		if strings.Contains(key, " ") {
			written = `"` + key + `"`
		}
		if !strings.Contains(attrs, " "+written+"="+value+" ") {
			t.Errorf("the settings lack %s:\n%s", kv, records[0])
		}
		if strings.Contains(custom, " "+key+" ") != isCustom {
			t.Errorf("custom lists %s: %v, want %v:\n%s", key, !isCustom, isCustom, records[0])
		}
	}
}

func TestAnAppSaysItsSettingsAtStartInOneRecordWithOneAttributeEach(t *testing.T) {
	lb := &logBuf{}
	bites.StartForTest(bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(lb, nil))}))
	log := lb.String()
	wantSettings(t, log,
		"naming=snake_case", "max_head_bytes=8192", "max_header_fields=100", "max_body_bytes=1048576",
		"head_timeout=10s", "body_timeout=30s", "idle_timeout=1m0s", "write_timeout=30s",
		"tls_handshake_timeout=10s", "handler_timeout=30s", "json_depth=64", "max_refused_drain_bytes=262144",
		"errors_listed_in_a_400=20", "shutdown_grace=25s", `health_paths="/livez, /readyz (public)"`,
		"hosts=any", "idle_connections_park=on", "unknown_query_keys=rejected", "trusted_proxies=none",
	)
	if !strings.Contains(log, " max_connections=") || !strings.HasSuffix(strings.TrimSpace(strings.Split(log[strings.Index(log, `msg="bites: settings"`):], "\n")[0]), " custom=[]") {
		t.Errorf("want max_connections, and custom=[] for an app that set nothing:\n%s", log)
	}
}

func TestASettingTheApplicationSetIsListedAsCustom(t *testing.T) {
	lb := &logBuf{}
	bites.StartForTest(bites.New(bites.Options{
		Logger: slog.New(slog.NewTextHandler(lb, nil)),
		Naming: bites.SnakeCase,
		Limits: bites.Limits{MaxBody: 2048, HandlerTimeout: time.Second},
	}))
	wantSettings(t, lb.String(), "naming=given custom", "max_body_bytes=2048 custom", "handler_timeout=1s custom", "idle_timeout=1m0s")
}

type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// startWith serves an app whose log lines go to a buffer the test can read, with extra options.
// serveUnix serves app on a Unix socket at path made with perm, until the app stops.
func serveUnix(app *bites.App, path string, perm fs.FileMode, opts ...bites.ListenOption) error {
	ln, err := bites.ListenUnix(path, perm)
	if err != nil {
		return err
	}
	return app.Serve(context.Background(), ln, opts...)
}

func startWith(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) *bitetest.Client {
	t.Helper()
	srv, _ := startLogged(t, register, opts...)
	return srv
}

func startLogged(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) (*bitetest.Client, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	o := bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(lb, nil))}
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)

	register(app)
	return bitetest.New(t, app), lb
}

func TestAPlainValueIsA200WithItsJSON(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/users/{id}", getUser) })
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/42?expand=true"})
	if r.Status != 200 || r.Get("content-type") != "application/json" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if got, want := r.Text(), `{"id":42,"name":"Ada","expand":true}`; got != want {
		t.Fatalf("body %s, want %s", got, want)
	}
}

func TestAPathParamThatIsNotANumberIsA400NamingPathID(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/users/{id}", getUser) })
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/abc"})
	want := `{"title":"Bad Request","status":400,"detail":"path.id: expected an integer","errors":[{"location":"path.id","message":"expected an integer","rule":"type"}]}`
	if r.Status != 400 || r.Get("content-type") != "application/problem+json" || r.Text() != want {
		t.Fatalf("%d %s\n%s", r.Status, r.Get("content-type"), r.Text())
	}
}

// ---- TLS (ADR 0017) ----

func tlsConfigs(t *testing.T) (server, client *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "bites.test"}, DNSNames: []string{"bites.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		&tls.Config{RootCAs: pool, ServerName: "bites.test"}
}

func TestAnAppServesTypedRoutesOverTLSOnALoopbackListenerAndShutsDown(t *testing.T) {
	scfg, ccfg := tlsConfigs(t)
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/users/{id}", getUser)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Serve(context.Background(), ln, bites.TLS(scfg)) }()

	ccfg.NextProtos = []string{"h2", "http/1.1"}
	c, err := tls.Dial("tcp", ln.Addr().String(), ccfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if p := c.ConnectionState().NegotiatedProtocol; p != "http/1.1" {
		t.Fatalf("negotiated %q", p)
	}
	br := bufio.NewReader(c)
	for _, id := range []string{"1", "2"} {
		fmt.Fprintf(c, "GET /users/%s HTTP/1.1\r\nHost: x\r\n\r\n", id)
		status, _ := br.ReadString('\n')
		if !strings.Contains(status, " 200 ") {
			t.Fatalf("got %q", status)
		}
		for l, _ := br.ReadString('\n'); l != "\r\n"; l, _ = br.ReadString('\n') {
		}
		body := make([]byte, len(`{"id":1,"name":"Ada","expand":false}`))
		io.ReadFull(br, body)
		if !strings.Contains(string(body), `"id":`+id) {
			t.Fatalf("body %q", body)
		}
	}
	h2only := ccfg.Clone()
	h2only.NextProtos = []string{"h2"}
	if c2, err := tls.Dial("tcp", ln.Addr().String(), h2only); err == nil {
		c2.Close()
		t.Fatal("a client offering only h2 got a connection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := bites.ShutdownForTest(app, ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Serve with TLS returned %v, want nil after a clean drain", err)
	}
}

// ---- Several listeners and Unix sockets (ADR 0068) ----

func unixGet(t *testing.T, path, target string) (string, string) {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n", target)
	b, _ := io.ReadAll(c)
	head, body, _ := strings.Cut(string(b), "\r\n\r\n")
	status, _, _ := strings.Cut(head, "\r\n")
	return status, body
}

func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("nothing listens on %s", path)
}

// shortTempDir is a temporary directory whose path leaves room for a socket's name: macOS bounds a
// socket path at 104 bytes, and t.TempDir there is under /var/folders and named after the test.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "nilo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestOneAppServesTCPTLSAndAUnixSocketAtOnceAndShutdownEndsThemAll(t *testing.T) {
	scfg, ccfg := tlsConfigs(t)
	lb := &logBuf{}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(lb, nil))})

	app.Public().Get("/addr", func(context.Context, Empty) (bites.Text, error) { return bites.Text{Body: "ok"}, nil })
	app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		resp := next.Call(ctx)
		resp.AddHeader("X-Remote", req.RemoteAddr().String())
		return resp, nil
	}))
	plain, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	secure, _ := net.Listen("tcp", "127.0.0.1:0")
	sock := filepath.Join(shortTempDir(t), "app.sock")
	done := make(chan error, 3)
	go func() { done <- app.Serve(context.Background(), plain) }()
	go func() { done <- app.Serve(context.Background(), secure, bites.TLS(scfg)) }()
	go func() { done <- serveUnix(app, sock, 0o660) }()
	waitForSocket(t, sock)

	if st, body := unixGet(t, sock, "/addr"); !strings.Contains(st, " 200 ") || body != "ok" {
		t.Fatalf("unix: %q %q", st, body)
	}
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o660 {
		t.Fatalf("the socket's permission: %v %v", fi.Mode(), err)
	}
	c, err := net.Dial("tcp", plain.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(c, "GET /addr HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if b, _ := io.ReadAll(c); !strings.Contains(string(b), "X-Remote: 127.0.0.1:") {
		t.Fatalf("tcp: %q", b)
	}
	c.Close()
	if st, _, err := tlsGet(secure.Addr().String(), ccfg, "/addr"); err != nil || !strings.Contains(st, " 200 ") {
		t.Fatalf("tls: %q %v", st, err)
	}
	for _, want := range []string{
		`msg="bites: listening" network=tcp addr=` + plain.Addr().String() + " tls=false",
		`msg="bites: listening" network=tcp addr=` + secure.Addr().String() + " tls=true",
		`msg="bites: listening" network=unix addr=` + sock + " tls=false",
	} {
		if !strings.Contains(lb.String(), want) {
			t.Errorf("the start-up log has no %q:\n%s", want, lb.String())
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := bites.ShutdownForTest(app, ctx); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := <-done; err != nil {
			t.Fatalf("a listener returned %v, want nil after a clean drain", err)
		}
	}
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("the socket file is still there: %v", err)
	}
}

func TestAUnixConnectionHasNoPeerAddress(t *testing.T) {
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	var got atomic.Value
	app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		got.Store(req.RemoteAddr())
		return next.Call(ctx), nil
	}))
	app.Public().Get("/x", ok[Empty])
	sock := filepath.Join(shortTempDir(t), "a.sock")
	go serveUnix(app, sock, 0o600)
	t.Cleanup(func() { bites.CloseForTest(app) })
	waitForSocket(t, sock)
	unixGet(t, sock, "/x")
	if ap := got.Load().(netip.AddrPort); ap.IsValid() {
		t.Fatalf("%v", ap)
	}
}

func TestListenUnixRemovesASocketNobodyAnswersOnAndNothingElse(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "stale.sock")
	ln, err := net.Listen("unix", stale)
	if err != nil {
		t.Skip(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // a server killed without removing its socket
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/x", ok[Empty])
	t.Cleanup(func() { bites.CloseForTest(app) })
	go serveUnix(app, stale, 0o600)
	waitForSocket(t, stale)
	if st, _ := unixGet(t, stale, "/x"); !strings.Contains(st, " 200 ") {
		t.Fatalf("%q", st)
	}
	// The socket now in use belongs to the app: a second ListenUnix on it is an error.
	if _, err := bites.ListenUnix(stale, 0o600); err == nil || !strings.Contains(err.Error(), "another process is listening") {
		t.Fatalf("%v", err)
	}
	regular := filepath.Join(dir, "regular")
	os.WriteFile(regular, []byte("keep me"), 0o600)
	if _, err := bites.ListenUnix(regular, 0o600); err == nil {
		t.Fatal("listened over a regular file")
	}
	if b, _ := os.ReadFile(regular); string(b) != "keep me" {
		t.Fatal("a regular file at the path was touched")
	}
}

func TestNowIsTheAppsClockInAProviderAHandlerAndAContextKeptAfterTheRequest(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	type seen struct{ At time.Time }
	var kept context.Context
	app.Provide(func(ctx context.Context, _ struct{}) (seen, error) { return seen{bites.Now(ctx)}, nil })
	app.Public().Get("/now", func(ctx context.Context, in struct{ S seen }) (bites.NoContent, error) {
		kept = context.WithValue(ctx, struct{}{}, 1)
		if got := bites.Now(kept); !got.Equal(in.S.At) {
			return bites.NoContent{}, fmt.Errorf("the handler's derived context says %v and the Provider %v", got, in.S.At)
		}
		return bites.NoContent{}, nil
	})
	srv := bitetest.New(t, app)
	clk.Advance(90 * time.Minute)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/now"}); r.Status != 204 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	want := clk.Now()
	if got := bites.Now(kept); !got.Equal(want) {
		t.Fatalf("a context kept after its request reads %v, not the app's clock at %v", got, want)
	}
	if got := bites.Now(context.Background()); got.Sub(time.Now()).Abs() > time.Minute {
		t.Fatalf("a context that is not a request's reads %v, not the real time", got)
	}
}

// BenchmarkHotPaths is the CPU profile's load for step 17 of the roadmap: each hot path of the
// reference workload over memory on the real clock, one connection a goroutine, so a profile of
// it shows the framework's own work (router, decoders, middleware, Providers, Observers) without
// the kernel. The engine's syscalls, deadlines on a real socket and parking are measured over TCP
// on Linux instead (docs/research/profile-fib). The routes and requests are those of bench/ and
// of the allocation rows in budget_test.go.
func BenchmarkHotPaths(b *testing.B) {
	type getIn struct {
		ID int64 `path:"id"`
	}
	getHandler := func(_ context.Context, in getIn) (budgetOut, error) {
		return budgetOut{ID: in.ID, Name: "Ada Lovelace", Email: "ada@example.com", Age: 36}, nil
	}
	callerHandler := func(ctx context.Context, in budgetProvidedIn) (budgetOut, error) {
		out, err := budgetHandler(ctx, bites.PlainOf(in))
		out.Name, out.Email = in.Caller.Name, in.S.Token
		return out, err
	}
	text := slog.New(slog.NewTextHandler(io.Discard, nil))
	jsonLog := slog.New(slog.NewJSONHandler(io.Discard, nil))
	cors := middleware.CORS(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, Credentials: true, ExposeHeaders: []string{"X-Request-ID"}})
	dir := b.TempDir()
	os.WriteFile(filepath.Join(dir, "app-3f2a1b9c.js"), []byte("console.log(1)"), 0o644)
	os.WriteFile(filepath.Join(dir, "plain.js"), []byte("console.log(2)"), 0o644)
	root, err := os.OpenRoot(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { root.Close() })
	fileHandler := func(_ context.Context, _ struct{}) (bites.File, error) {
		f := bites.FileRoot(root, "plain.js")
		f.Header = bites.Header{"X-Kind": {"script"}}
		return f, nil
	}
	const browser = "Accept-Encoding: gzip, deflate, br, zstd\r\n"
	const target = "/users/42?expand=true&page=3"
	const origin = "Origin: https://app.example.com\r\n"
	for _, v := range []struct {
		name    string
		request []byte
		reg     func(a *bites.App)
	}{
		{"GET", []byte("GET /users/42 HTTP/1.1\r\nHost: x\r\n\r\n"), func(a *bites.App) { a.Public().Get("/users/{id}", getHandler) }},
		{"File_root", []byte("GET /f HTTP/1.1\r\nHost: x\r\n\r\n"), func(a *bites.App) { a.Public().Get("/f", fileHandler) }},
		{"Static_root", []byte("GET /r/app-3f2a1b9c.js HTTP/1.1\r\nHost: x\r\n" + browser + "\r\n"), func(a *bites.App) { a.Public().Static("/r", bites.Static{Root: root}) }},
		{"Static_embed", []byte("GET /e/testdata/static/style.css HTTP/1.1\r\nHost: x\r\n" + browser + "\r\n"), func(a *bites.App) { a.Public().Static("/e", bites.Static{FS: budgetStatic}) }},
		{"POST", post(target, typedBody), func(a *bites.App) { a.Public().Post("/users/{id}", budgetHandler) }},
		{"POST_validate", post(target, typedBody), func(a *bites.App) { a.Public().Post("/users/{id}", budgetValidHandler) }},
		{"POST_form", formPost(target, "name=Ada+Lovelace&email=ada%40example.com&age=36"), func(a *bites.App) { a.Public().Post("/users/{id}", budgetFormHandler) }},
		{"POST_mw1", post(target, typedBody), func(a *bites.App) { a.Public().Post("/users/{id}", budgetHandler, bites.Use(readsHeader)) }},
		{"POST_mw3", post(target, typedBody), func(a *bites.App) {
			a.Public().Post("/users/{id}", budgetHandler, bites.Use(readsHeader, readsHeader, readsHeader))
		}},
		{"POST_providers", postAuth(target, typedBody), func(a *bites.App) {
			a.Provide(budgetSessionOf)
			a.Provide(budgetCallerOf)
			a.Public().Post("/users/{id}", callerHandler)
		}},
		{"POST_requestid", post(target, typedBody), func(a *bites.App) { a.Use(middleware.RequestID()); a.Public().Post("/users/{id}", budgetHandler) }},
		{"POST_cors", postWith(target, origin, typedBody), func(a *bites.App) { a.Use(cors); a.Public().Post("/users/{id}", budgetHandler) }},
		{"POST_timeout", post(target, typedBody), func(a *bites.App) { a.Public().Post("/users/{id}", budgetHandler, bites.Timeout(time.Second)) }},
		{"POST_accesslog_text", post(target, typedBody), func(a *bites.App) {
			bites.WithObserver(observe.AccessLog(observe.AccessLogOptions{Logger: text}))(a)
			a.Public().Post("/users/{id}", budgetHandler)
		}},
		{"POST_accesslog_json", post(target, typedBody), func(a *bites.App) {
			bites.WithObserver(observe.AccessLog(observe.AccessLogOptions{Logger: jsonLog}))(a)
			a.Public().Post("/users/{id}", budgetHandler)
		}},
		{"POST_all_four", postWith(target, origin+"X-Request-ID: abc\r\n", typedBody), func(a *bites.App) {
			bites.WithObserver(observe.AccessLog(observe.AccessLogOptions{Logger: jsonLog}))(a)
			a.Use(middleware.RequestID(), cors)
			a.Public().Post("/users/{id}", budgetHandler, bites.Timeout(time.Second))
		}},
	} {
		b.Run(v.name, func(b *testing.B) {
			app := bites.New(bites.Options{Clock: clock.Real(), Logger: quiet()})

			v.reg(app)
			ln := memconn.Listen(bites.ClockForTest(app))
			go app.Serve(context.Background(), ln)
			defer bites.CloseForTest(app)
			// The answer's length, taken once, so each goroutine reads exactly one answer a request.
			c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
			if err != nil {
				b.Fatal(err)
			}
			buf := make([]byte, 4096)
			c.Write(v.request)
			want, _ := c.Read(buf)
			if string(buf[:12]) != "HTTP/1.1 200" {
				b.Fatalf("the first answer is not a 200:\n%s", buf[:want])
			}
			c.Close()
			var mu sync.Mutex
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				mu.Lock()
				c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
				mu.Unlock()
				if err != nil {
					b.Error(err)
					return
				}
				defer c.Close()
				buf := make([]byte, want)
				for pb.Next() {
					c.Write(v.request)
					if _, err := io.ReadFull(c, buf); err != nil {
						b.Error(err)
						return
					}
				}
			})
		})
	}
}

type noTextIn struct {
	ID int64 `path:"id"`
	N  int   `query:"n"`
}

func TestAGETWhoseInputHoldsNoTextStillAnswersABadNumberAndAPercentEscapeByName(t *testing.T) {
	app := bites.New()
	app.Public().Get("/users/{id}", func(_ context.Context, in noTextIn) (struct{}, error) { return struct{}{}, nil })
	c := bitetest.New(t, app)
	c.Get("/users/abc?n=1").Expect(400).ExpectInvalid("path.id")
	c.Get("/users/42?n=x").Expect(400).ExpectInvalid("query.n")
	c.Get("/users/42?n=%31%32").Expect(200)
	c.Get("/users/%34%32?n=1").Expect(200)
	c.Get("/users/42?n=%zz").Expect(400).ExpectInvalid("query.n")
}

type ctxKey struct{}

func TestCauseIsErrClientGoneForAHandlerWhoseClientLeftAlsoThroughDerivedContexts(t *testing.T) {
	started := make(chan struct{})
	got := make(chan [3]error, 1)
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (Empty, error) {
			v := context.WithValue(ctx, ctxKey{}, 1)
			c, cancel := context.WithCancel(v)
			defer cancel()
			close(started)
			<-c.Done()
			got <- [3]error{bites.Cause(ctx), bites.Cause(v), bites.Cause(c)}
			return Empty{}, ctx.Err()
		})
	})
	conn := srv.Conn("203.0.113.9:1")
	fmt.Fprint(conn, "GET /slow HTTP/1.1\r\nHost: x\r\n\r\n")
	<-started
	conn.Close()
	select {
	case causes := <-got:
		for i, c := range causes {
			if c != bites.ErrClientGone {
				t.Errorf("context %d: Cause = %v, want ErrClientGone", i, c)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler's context was not cancelled")
	}
}

func TestCauseReportsADerivedContextsOwnCauseAndIsContextCauseElsewhere(t *testing.T) {
	if c := bites.Cause(context.Background()); c != nil {
		t.Fatalf("a live context: %v", c)
	}
	mine := errors.New("mine")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(mine)
	if c := bites.Cause(ctx); c != mine {
		t.Fatalf("Cause = %v, want the cause given to cancel", c)
	}
	plain, stop := context.WithCancel(context.Background())
	stop()
	if c := bites.Cause(plain); c != context.Canceled {
		t.Fatalf("Cause = %v, want context.Canceled", c)
	}
}

func TestAHandlerThatTimesOutUnderADerivedDeadlineSeesDeadlineExceeded(t *testing.T) {
	got := make(chan error, 1)
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/d", func(ctx context.Context, _ Empty) (Empty, error) {
			c, cancel := context.WithTimeout(ctx, time.Millisecond)
			defer cancel()
			<-c.Done()
			got <- bites.Cause(c)
			return Empty{}, nil
		})
	})
	srv.Do(bitetest.Request{Method: "GET", Target: "/d"})
	if c := <-got; c != context.DeadlineExceeded {
		t.Fatalf("Cause = %v, want the derived context's own deadline", c)
	}
}

func TestEarly413OverTCPDrains150KiBAndLogsMaxRefusedDrain(t *testing.T) {
	lb := &logBuf{}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(lb, nil))})
	app.Public().Post("/small", func(_ context.Context, in struct{ Body []byte }) (bites.NoContent, error) {
		return bites.NoContent{}, nil
	}, bites.MaxBody(1024))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	go app.Serve(context.Background(), ln)
	t.Cleanup(func() { bites.CloseForTest(app); ln.Close() })

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))

	payload := strings.Repeat("x", 150<<10)
	head := fmt.Sprintf("POST /small HTTP/1.1\r\nHost: x\r\nContent-Type: application/octet-stream\r\nContent-Length: %d\r\n\r\n", len(payload))
	if _, err := conn.Write([]byte(head)); err != nil {
		t.Fatalf("write head: %v", err)
	}
	if _, err := io.WriteString(conn, payload); err != nil {
		t.Fatalf("write 150 KiB body: %v", err)
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read 413 response without TCP RST: %v (partial=%q)", err, string(raw))
	}
	resp := string(raw)
	if !strings.HasPrefix(resp, "HTTP/1.1 413 ") || !strings.Contains(resp, `"status":413`) ||
		!strings.Contains(resp, `request body too large: this route reads at most 1024 bytes`) {
		t.Fatalf("got response:\n%s", resp)
	}
	wantSettings(t, lb.String(), "max_refused_drain_bytes=262144")
}
