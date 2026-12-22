package bites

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
	"log/slog"
	"math"
	"math/big"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/internal/wire"
)

// RaceEnabled lets the external tests skip an allocation count the race detector changes.
const RaceEnabled = raceEnabled

// StartForTest runs Check, panicking with its RegistrationErrors, then freezes the app and builds
// what start-up builds (the API document), without serving.
func StartForTest(a *App) {
	a.mustCheck()
	a.start()
}

// CloseForTest closes the app at once, as the end of a process does: every connection is closed
// and the Components are stopped with a context already done.
func CloseForTest(a *App) error { return a.close() }

// ShutdownForTest drains the app within ctx, as the end of the context given to Serve does.
func ShutdownForTest(a *App, ctx context.Context) error { return a.shutdown(ctx) }

// ClockForTest is the clock the app measures its deadlines on.
func ClockForTest(a *App) Clock { return a.clk }

// The rig and the fixtures of the allocation budget, for the rows that measure a subpackage. Those
// rows are in the external test package, because a test of this package cannot import a package
// that imports it.

type (
	BudgetIn         = budgetIn
	BudgetOut        = budgetOut
	BudgetAuthedIn   = budgetAuthedIn
	BudgetProvidedIn = budgetProvidedIn
	BudgetUser       = budgetUser
	NoopObserver     = noopObserver
)

var (
	MemRig                = memRig
	NewWith               = newWith
	MemRigWith            = memRigWith
	TCPRig                = tcpRig
	Post                  = post
	PostAuth              = postAuth
	FormPost              = formPost
	Quiet                 = quiet
	BudgetHandler         = budgetHandler
	BudgetAuthedHandler   = budgetAuthedHandler
	BudgetValidHandler    = budgetValidHandler
	BudgetFormHandler     = budgetFormHandler
	BudgetOptHandler      = budgetOptHandler
	BudgetSessionOf       = budgetSessionOf
	BudgetCallerOf        = budgetCallerOf
	BudgetStatic          = &budgetStatic
	ReadsHeader           = readsHeader
	ReadsClient           = readsClient
	PassThrough           = passThrough
	WaitComponentsStarted = waitComponentsStarted
)

// PlainOf is the part of a BudgetProvidedIn that BudgetHandler takes.
func PlainOf(in BudgetProvidedIn) BudgetIn { return in.plain() }

// BudgetRoute serves the typed POST /users/{id} of the budget behind mw (none when nil) on an app
// served in memory, and returns the client's connection, so a budget test of a first-party
// middleware in a package of its own (bites/idempotency) measures the route the budget of ADR
// 0003 measures.
func BudgetRoute(t *testing.T, mw Middleware) net.Conn {
	return memRigWith(t, nil, func(a *App) {
		if mw == nil {
			a.Public().Post("/users/{id}", budgetHandler)
			return
		}
		a.Public().Post("/users/{id}", budgetHandler, Use(mw))
	})
}

// KeepAlive is keepAlive: the mallocs per request of one request driven again and again on c.
func KeepAlive(t *testing.T, c net.Conn, request []byte, wantStatus string) float64 {
	return keepAlive(t, c, request, wantStatus)
}

// PostWith is postWith, and TypedBody the body of the budget's typed POST.
var PostWith = postWith

const TypedBody = typedBody

// The internal tests set an app the way New's Options do, on an app they built: Option and the
// With functions below apply one setting each, through the same checks Options goes through.
type Option = option

func WithObserver(obs ...Observer) Option        { return withObserver(obs, "test") }
func WithHealth(h Health) Option                 { return withHealth(h, "test") }
func WithTraceContext(tc TraceContext) Option    { return withTraceContext(tc, "test") }
func WithTrustedProxies(p TrustedProxies) Option { return withTrustedProxies(p, "test") }
func WithoutParking() Option                     { return func(a *App) { a.noPark = true } }
func WithErrorMapper(fn func(error) *StatusError) Option {
	return func(a *App) { a.errMapper = fn }
}
func WithLogger(l *slog.Logger) Option { return func(a *App) { a.log = l; a.info.Log = l } }
func WithClock(c Clock) Option         { return func(a *App) { a.clk = c; a.info.Clock = c } }

// newWith is New with the settings opts apply.
func newWith(opts ...Option) *App {
	a := New()
	for _, o := range opts {
		o(a)
	}
	return a
}

func WithHosts(hosts ...string) Option { return withHosts(hosts, "test") }

// A malformed tag cannot sit in a test fixture, since go vet refuses the literal; the refusal is
// held here on tagKeys, which every Input field's tag goes through at Registration.
func TestAMalformedTagIsRefusedWithHowToWriteIt(t *testing.T) {
	_, err := tagKeys(reflect.StructTag("query:q"))
	want := "its tag `query:q` is malformed, so Go reads none of it: write key:\"value\" pairs separated by spaces, as path:\"id\" validate:\"min=1\""
	if err == nil || err.Error() != want {
		t.Fatalf("tagKeys(`query:q`) = %v, want %q", err, want)
	}
}

func TestTheTwoSwitchesOnAMethodAgreeForEveryStandardMethodAndAnExtension(t *testing.T) {
	for i, m := range stdMethods {
		if got := methodIndex(m); got != i {
			t.Fatalf("methodIndex(%q) = %d, want %d", m, got, i)
		}
		if got := methodIndexOf([]byte(m)); got != i {
			t.Fatalf("methodIndexOf(%q) = %d, want %d", m, got, i)
		}
	}
	for _, m := range []string{"", "get", "PROPFIND"} {
		if methodIndex(m) != -1 || methodIndexOf([]byte(m)) != -1 {
			t.Fatalf("%q is no standard method, want -1 from both", m)
		}
	}
}

func TestAFileHeaderIsClassedByItsNameInAnyCaseTheWayTheEngineOwnsIt(t *testing.T) {
	for want, names := range map[int][]string{
		hdrOwned:   {"Content-Length", "transfer-ENCODING", "CONNECTION", "Date", "content-range"},
		hdrKeep:    {"Cache-Control", "content-LOCATION", "Expires", "VARY", "ETag", "last-modified"},
		hdrContent: {"Content-Type", "CONTENT-TYPE"},
		hdrWrite:   {"X-Custom", "Content-Disposition", "Accept-Ranges", "Content-Typ", "Datee", ""},
	} {
		for _, n := range names {
			if got := fileHeaderClass(n); got != want {
				t.Errorf("fileHeaderClass(%q) = %d, want %d", n, got, want)
			}
		}
	}
}

func TestAnOriginIsAHostAndAPortAndNothingAHostNeverCarries(t *testing.T) {
	for _, s := range []string{
		"https://app.example.com", "http://localhost:5173", "HTTPS://App.Example.com", "https://xn--bcher-kva.example",
		"https://my_host.internal", "https://example.com.", "https://10.0.0.1:8443", "https://[::1]", "https://[2001:db8::1]:65535",
		"https://app.example.com:80", "http://app.example.com:443", "https://app.example.com:4430",
	} {
		if why := badOrigin(s); why != "" {
			t.Errorf("%q is refused: %s", s, why)
		}
	}
	for _, s := range []string{
		"https://a\rb", "https://a\nb", "https://a\x00", "https://a\x7f", `https://a\b`, "https://a;b", "https://a,b", "https://bücher.example",
		"https://foo:bar:80", "https://::1", "https://a:b]", "https://a]", "https://example.com:+80", "https://example.com:-1",
		"https://example.com:0", "https://example.com:65536", "https://example.com:", "https://:80",
		"https://[::1:8080", "https://[::1]x", "https://[::1]:", "https://[10.0.0.1]", "https://[fe80::1%25eth0]", "https://[]",
		"https://.example.com", "https://a..b.com", "https://..", "https://example.com..",
		"https://app.example.com:443", "http://app.example.com:80", "HTTPS://App.Example.com:443", "https://[::1]:443", "http://example.com.:80",
	} {
		if badOrigin(s) == "" {
			t.Errorf("%q is taken for a full origin", s)
		}
	}
}

func TestAskingWhetherALowerCaseOriginIsOneAllocatesNothing(t *testing.T) {
	for _, s := range []string{"https://app.example.com:8443", "https://[2001:db8::1]:8443"} {
		if n := testing.AllocsPerRun(100, func() { badOrigin(s) }); n != 0 {
			t.Errorf("badOrigin(%q) allocates %v times", s, n)
		}
	}
}

func TestAZonedPeerInATrustedPrefixMaySendThePROXYHeader(t *testing.T) {
	app := New(Options{TrustedProxies: TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("fe80::/10")}}})
	trusts := app.proxyFor("Serve", false, true, "here").Trusts
	for peer, want := range map[string]bool{"fe80::1": true, "fe80::1%eth0": true, "2001:db8::1": false} {
		if got := trusts(netip.MustParseAddr(peer)); got != want {
			t.Errorf("Trusts(%s) = %v, want %v", peer, got, want)
		}
	}
}

// The codec reads a JSONSchema member by member and by name (wire.SchemaFrom), so a field added to
// one and not the other would be dropped in silence.
func TestJSONSchemaAndJSONPropertyHaveTheFieldsOfTheSchemaTheCodecReads(t *testing.T) {
	for _, pair := range [][2]reflect.Type{
		{reflect.TypeFor[JSONSchema](), reflect.TypeFor[wire.JSONSchema]()},
		{reflect.TypeFor[JSONProperty](), reflect.TypeFor[wire.JSONProperty]()},
	} {
		root, w := pair[0], pair[1]
		if root.NumField() != w.NumField() {
			t.Fatalf("%s has %d fields, %s has %d", root, root.NumField(), w, w.NumField())
		}
		for i := range root.NumField() {
			rf, wf := root.Field(i), w.Field(i)
			if rf.Name != wf.Name || rf.Type.Kind() != wf.Type.Kind() {
				t.Errorf("%s.%s (%s) is %s.%s (%s) in the codec", root, rf.Name, rf.Type.Kind(), w, wf.Name, wf.Type.Kind())
			}
		}
	}
}

func TestASchemaWithPropertiesAndItemsReachesTheCodecWhole(t *testing.T) {
	s := JSONSchema{Type: "object", Nullable: true, Open: true, Properties: []JSONProperty{
		{Name: "tags", Required: true, Schema: JSONSchema{Type: "array", Items: &JSONSchema{Type: "string", Format: "email"}}},
	}}
	want := wire.JSONSchema{Type: "object", Nullable: true, Open: true, Properties: []wire.JSONProperty{
		{Name: "tags", Required: true, Schema: wire.JSONSchema{Type: "array", Items: &wire.JSONSchema{Type: "string", Format: "email"}}},
	}}
	if got := s.wire(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if err := (JSONSchema{}).Check(); err == nil {
		t.Error("the zero JSONSchema passes Check")
	}
}

// The idle-memory gate of ADR 0033, through the whole app: the engine's own test holds a bare
// handler, this one holds a typed route, so anything Registration or the framework adds to a
// connection (a field, a pool, a goroutine) shows here.

type Ping struct {
	ID int64       `path:"id"`
	Q  Opt[string] `query:"q"`
}

type Pong struct {
	ID int64 `json:"id"`
}

const idleRequest = "GET /ping/7?q=x HTTP/1.1\r\nHost: x\r\n\r\n"

var lastStacks uint64

func heapAndStack() uint64 {
	runtime.GC()
	runtime.GC()
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/memory/classes/heap/stacks:bytes"}}
	metrics.Read(s)
	lastStacks = s[1].Value.Uint64()
	return s[0].Value.Uint64() + s[1].Value.Uint64()
}

// settle is how long the test waits after opening connections: past the engine's 100 ms, so every
// idle connection has parked, or with Options.NoParking waits on a fresh goroutine's stack (ADR 0005).
// tlsIdleCeiling is 20% over the 11.9 KB measured in docs/research/tls-idle at 4d6702c (ADR 0017), for a
// connection kept on a goroutine (Options.NoParking).
const tlsIdleCeiling uint64 = 14500

// The ceilings of a parked connection (ADR 0005, ADR 0003): about 15% over what this test measures
// in its own 1,000-connection steps, 1,153 to 1,191 B plain, 1,177 to 1,292 B with the PROXY
// protocol and 7,606 B over TLS (docs/research/parking), not over the 894 B that 10,000 to 20,000
// connections give, which a test of 2,200 connections cannot reach. Design review 2026-12-06
// item 43 tightened the plain ceiling from 1,400 B and gave the PROXY one its own; the final pass
// of that review must run this test three times to confirm both hold.
const (
	parkedIdleCeiling      uint64 = 1370
	parkedPROXYIdleCeiling uint64 = 1480
	parkedTLSIdleCeiling   uint64 = 9100
)

const settle = 300 * time.Millisecond

// TestIdleClientHelper is the client half, run as a child process so the client's own sockets are
// not counted against the server.
func TestIdleClientHelper(t *testing.T) {
	addr := os.Getenv("BITES_IDLE_ADDR")
	if addr == "" {
		t.Skip("helper for TestTheMarginalHeapAndStackOfAnIdleConnectionThroughTheWholeApp")
	}
	var conns []net.Conn
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		n, _ := strconv.Atoi(strings.TrimPrefix(in.Text(), "open "))
		for range n {
			var c net.Conn
			var err error
			if os.Getenv("BITES_IDLE_TLS") != "" {
				c, err = tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
			} else {
				c, err = net.Dial("tcp", addr)
			}
			if err != nil {
				fmt.Println("error", err)
				return
			}
			if os.Getenv("BITES_IDLE_PROXY") != "" {
				c.Write([]byte("PROXY TCP4 198.51.100.9 127.0.0.1 5123 443\r\n" + idleRequest))
			} else {
				c.Write([]byte(idleRequest))
			}
			b := make([]byte, 1024)
			got := 0
			for !strings.HasSuffix(string(b[:got]), "}") {
				m, err := c.Read(b[got:])
				if err != nil {
					fmt.Println("error", err)
					return
				}
				got += m
			}
			conns = append(conns, c)
		}
		fmt.Println("ready")
	}
}

func TestTheMarginalHeapAndStackOfAnIdleConnectionThroughTheWholeAppStaysUnderItsCeiling(t *testing.T) {
	t.Run("parked", func(t *testing.T) { idleMarginal(t, false, false, false, parkedIdleCeiling) })
	t.Run("without parking", func(t *testing.T) { idleMarginal(t, false, true, false, 4500) })
}

// The same gate for a connection whose listener reads the PROXY protocol (ADR 0058): what it adds
// is the 80-byte proxyConn, within a ceiling of its own.
func TestTheMarginalHeapAndStackOfAnIdlePROXYProtocolConnectionStaysUnderItsCeiling(t *testing.T) {
	t.Run("parked", func(t *testing.T) { idleMarginal(t, false, false, true, parkedPROXYIdleCeiling) })
}

// The same gate over TLS (ADR 0017): every connection has done its handshake and been served one
// request, so what is measured is what a TLS connection holds while idle, crypto/tls state included.
func TestTheMarginalHeapAndStackOfAnIdleTLSConnectionStaysUnderItsCeiling(t *testing.T) {
	t.Run("parked", func(t *testing.T) { idleMarginal(t, true, false, false, parkedTLSIdleCeiling) })
	t.Run("without parking", func(t *testing.T) { idleMarginal(t, true, true, false, tlsIdleCeiling) })
}

func idleMarginal(t *testing.T, useTLS, noPark, proxy bool, ceiling uint64) {
	if runtime.GOOS != "linux" || testing.Short() || raceEnabled {
		t.Skip("Linux, not -short, not -race")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	opts := []Option{WithLogger(quiet())}
	if noPark {
		opts = append(opts, WithoutParking())
	}
	var lopts []ListenOption
	if proxy {
		opts = append(opts, WithTrustedProxies(TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}))
		lopts = append(lopts, ProxyProtocol())
	}
	app := newWith(opts...)

	app.Public().Get("/ping/{id}", func(_ context.Context, in Ping) (Pong, error) { return Pong{ID: in.ID}, nil })
	if useTLS {
		cfg := serverTLSConfig(t)
		go app.Serve(context.Background(), ln, append([]ListenOption{TLS(cfg)}, lopts...)...)
	} else {
		go app.Serve(context.Background(), ln, lopts...)
	}
	defer app.close()

	cmd := exec.Command(os.Args[0], "-test.run=^TestIdleClientHelper$")
	cmd.Env = append(os.Environ(), "BITES_IDLE_ADDR="+ln.Addr().String())
	if useTLS {
		cmd.Env = append(cmd.Env, "BITES_IDLE_TLS=1")
	}
	if proxy {
		cmd.Env = append(cmd.Env, "BITES_IDLE_PROXY=1")
	}
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { stdin.Close(); cmd.Wait() }()
	out := bufio.NewScanner(stdout)
	open := func(n int) {
		fmt.Fprintf(stdin, "open %d\n", n)
		for out.Scan() {
			if out.Text() == "ready" {
				return
			}
			if strings.HasPrefix(out.Text(), "error") {
				t.Fatal(out.Text())
			}
		}
		t.Fatal("client died")
	}
	open(1200) // warm the pool, the poller and the maps
	time.Sleep(settle)
	before := heapAndStack()
	// The numbers are of the whole process, so memory an earlier test gives back during a step is in
	// them, and a step can read zero or less. That passes, and what a connection costs does not: a
	// step out of range is measured again, and a rise is over the ceiling in every step.
	const steps = 4
	for step := 1; ; step++ {
		stacks := lastStacks
		open(1000)
		time.Sleep(settle)
		after := heapAndStack()
		per := (int64(after) - int64(before)) / 1000
		t.Logf("step %d: %d bytes per idle connection through the whole app, %d of them stacks; ADR 0005: 3.1 to 3.5 KB for the bare engine",
			step, per, (int64(lastStacks)-int64(stacks))/1000)
		if per > 0 && per <= int64(ceiling) {
			return
		}
		if step == steps {
			t.Fatalf("an idle connection costs %d B heap+stack in the last of %d steps, want more than 0 and at most the %d B ceiling", per, steps, ceiling)
		}
		before = after
	}
}

// serverTLSConfig is a self-signed ecdsa P-256 certificate made for the test; the client helper
// does not verify it, so the handshake costs what a real one does and nothing more.
func serverTLSConfig(t *testing.T) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "bites.test"}, DNSNames: []string{"bites.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
}

func TestAppNormalizesBuiltInNamingPoliciesForCodecPlanCaching(t *testing.T) {
	if pid, ok := New().codecCachePolicy(); !ok || pid != 1 {
		t.Fatalf("default New() codecCachePolicy = (%d, %v), want (1, true)", pid, ok)
	}
	if pid, ok := New(Options{Naming: SnakeCase}).codecCachePolicy(); !ok || pid != 1 {
		t.Fatalf("Options{Naming: SnakeCase} codecCachePolicy = (%d, %v), want (1, true)", pid, ok)
	}
	if pid, ok := New(Options{Naming: CamelCase}).codecCachePolicy(); !ok || pid != 2 {
		t.Fatalf("Options{Naming: CamelCase} codecCachePolicy = (%d, %v), want (2, true)", pid, ok)
	}
	custom := func(s string) string { return strings.ToLower(s) }
	if pid, ok := New(Options{Naming: custom}).codecCachePolicy(); ok || pid != 0 {
		t.Fatalf("custom Naming codecCachePolicy = (%d, %v), want (0, false)", pid, ok)
	}
}

func TestContractOpResolvesSingleRouteWithoutMarshalingWholeOpenAPIDocument(t *testing.T) {
	type item struct{ Name string }
	app := New(Options{Logger: quiet()})
	app.Public().Get("/items", func(context.Context, struct{}) (item, error) { return item{Name: "a"}, nil })
	app.Public().Get("/other", func(context.Context, struct{}) (item, error) { return item{Name: "b"}, nil })
	app.Public().OpenAPI("/openapi.json", Info{Title: "T", Version: "1"})
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	if app.doc != nil {
		t.Fatal("Check eagerly marshaled OpenAPI JSON")
	}
	root, op, ok, err := app.contractOp("GET", "/items")
	if err != nil || !ok || root == nil || op == nil {
		t.Fatalf("contractOp = (root=%v, op=%v, ok=%v, err=%v)", root != nil, op != nil, ok, err)
	}
	if app.doc != nil {
		t.Fatal("contractOp marshaled the full OpenAPI JSON instead of resolving the route in memory")
	}
}

func TestADocumentThatCannotBeBuiltIsALogged500AndNotAnEmpty200(t *testing.T) {
	var log strings.Builder
	app := New(Options{Logger: slog.New(slog.NewTextHandler(&log, nil))})
	app.Public().OpenAPI("/openapi.json", Info{Title: "x", Version: "1"})
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	// No set of types is known to make the marshal fail, so its result is set here.
	app.docOnce.Do(func() { app.docErr = errors.New("json: unsupported value: NaN") })
	ln := memconn.Listen(app.clk)
	go app.Serve(context.Background(), ln)
	defer app.close()
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "GET /openapi.json HTTP/1.1\r\nHost: x\r\n\r\n")
	status, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || status != "HTTP/1.1 500 Internal Server Error\r\n" || !strings.Contains(log.String(), "unsupported value") {
		t.Fatalf("%q %v\n%s", status, err, log.String())
	}
}

// go vet refuses such a tag in a struct, so the refusal is asked of the reader of tags.
func TestATagWithASingleBackslashSaysToWriteItTwice(t *testing.T) {
	_, err := tagKeys(reflect.StructTag(`query:"id" pattern:"^\d+$"`))
	if err == nil || !strings.Contains(err.Error(), `a backslash is written twice, as pattern:"^\\d+$"`) {
		t.Fatalf("%v", err)
	}
}

func TestAMaxBodyPastWhatADurationCanTimeGetsTheLongestBodyTimeoutNotTheDefault(t *testing.T) {
	a := New(Options{Logger: quiet()})
	for name, plan := range map[string]func(*routeConfig){
		"a body read whole": func(c *routeConfig) { a.planBody("POST /x", c) },
		"an upload":         func(c *routeConfig) { a.planUpload("POST /x", c, true) },
	} {
		cfg := routeConfig{maxBody: math.MaxInt64, bodyTimeout: engine.DefaultBodyTimeout}
		plan(&cfg)
		if cfg.bodyTimeout < 100*365*24*time.Hour {
			t.Errorf("%s: a MaxBody of %d bytes gets a body timeout of %v", name, cfg.maxBody, cfg.bodyTimeout)
		}
	}
}
