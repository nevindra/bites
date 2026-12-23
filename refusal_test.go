package bites_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/observe"
)

// The refusal table of ADR 0007: one row per mistake, each asserting the whole message, route and
// file:line included. The rows sit in one file per area, refusal_<area>_test.go, so agents that
// work on different areas edit different files; this file is the harness they share: here,
// hereFirst, at, atBoth and atFirst, which mark the line a row's message names, the runner, and
// the fixtures that more than one file uses. A row's registration and the call to here() sit on
// one line, so the line the message names is the line the row is on.

var hereLine, firstLine, thirdLine int

// hereFirst is here for the earlier of two places a row's message names.
func hereFirst() { firstLine = callLine() }

// here records the line of the statement it marks: its own line when it shares one with the
// statement (here(); a.Get(...)), and the next line when gofmt has put it on a line of its own,
// so the rows stay right whichever way the file is formatted.
func here() { hereLine = callLine() }

// callLine is the line of the statement marked by the here or hereFirst that called it.
func callLine() int {
	_, file, line, _ := runtime.Caller(2)
	src, err := os.ReadFile(file)
	if err != nil {
		return line
	}
	lines := strings.Split(string(src), "\n")
	if line-1 < len(lines) {
		if t := strings.TrimSpace(lines[line-1]); t == "here()" || t == "hereFirst()" {
			return line + 1
		}
	}
	return line
}

// at is here() for a row gofmt keeps on several lines: it records the line it is called from,
// which is the line of the constructor call that takes it as an argument.
func at[T any](v T) T {
	_, _, hereLine, _ = runtime.Caller(1)
	return v
}

// atBoth is at for a row whose message names two places that are the same line.
func atBoth[T any](v T) T {
	_, _, hereLine, _ = runtime.Caller(1)
	firstLine = hereLine
	return v
}

// atFirst is at for the earlier of two registrations a row compares.
func atFirst[T any](v T) T {
	_, _, firstLine, _ = runtime.Caller(1)
	return v
}

// atThird is at for a row whose message names a third place, which it formats as %[3]d.
func atThird[T any](v T) T {
	_, _, thirdLine, _ = runtime.Caller(1)
	return v
}

// refusal is one row of a refusal table: a registration that must panic or be refused by Check,
// and the message it must be refused with.
type refusal struct {
	name string
	reg  func(a *bites.App)
	want string // without the "\n\tregistered at file:line" tail, or the whole message when full
	full bool
}

// runRefusals runs rows, the refusal table of file, which is the file the rows sit in: a row's
// message ends with "registered at" file and the line its here() or at() marked, and a full
// row names file itself.
func runRefusals(t *testing.T, file string, rows []refusal) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			a := bites.New(bites.Options{Clock: bitetest.NewClock()})
			// A mistake that depends on nothing else panics at its call; every other is returned
			// by Check (ADR 0007).
			got := recoverMessage(func() { row.reg(a) })
			if got == "" {
				got = recoverMessage(func() {
					if err := a.Check(); err != nil {
						panic(err)
					}
				})
			}
			if got == "" {
				t.Fatal("registered and checked without a refusal")
			}
			got = inThisDir(got)
			want := row.want
			switch {
			case !row.full:
				want += fmt.Sprintf("\n\tregistered at %s:%d", file, hereLine)
			case strings.Contains(want, "%[3]d"):
				want = fmt.Sprintf(want, hereLine, firstLine, thirdLine)
			case strings.Count(want, "%d") == 2 || strings.Contains(want, "%[2]d"):
				want = fmt.Sprintf(want, hereLine, firstLine)
			default:
				want = fmt.Sprintf(want, hereLine)
			}
			if got != want {
				t.Errorf("\n got  %q\n want %q", got, want)
			}
		})
	}
}

// inThisDir drops this package's directory from the places msg names, so a row writes the file
// and the line alone. A refusal names the directory too, which the tests of routing_test.go hold.
func inThisDir(msg string) string {
	wd, err := os.Getwd()
	if err != nil {
		return msg
	}
	return strings.ReplaceAll(msg, filepath.Base(wd)+"/", "")
}

// checked runs Check on an app a row made itself, panicking with its error as the harness does.
func checked(a *bites.App) {
	if err := a.Check(); err != nil {
		panic(err)
	}
}

func recoverMessage(f func()) (msg string) {
	defer func() {
		if v := recover(); v != nil {
			if err, ok := v.(error); ok {
				msg = err.Error()
			} else {
				msg = fmt.Sprint(v)
			}
		}
	}()
	f()
	return ""
}

// The fixtures below are used by rows of more than one area file, or by other test files.

// refuseAll is a UseEach function that refuses every route, naming its operation.
func refuseAll(r bites.RouteInfo) (bites.Middleware, error) {
	return nil, fmt.Errorf("no permission for %s", r.OperationID)
}

func streamOut(context.Context, Empty) (bites.Stream, error) { return bites.Stream{}, nil }

// The Inputs of the Upload rows.
type (
	UploadIn     struct{ Body bites.Upload }
	UploadInJSON struct {
		Body struct {
			Name string
			File bites.Upload
		}
	}
)

var passthru = bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
	return next.Call(ctx), nil
})

// The types of the Provider rows: PA needs PB in needsB, and PB needs PA in needsA.
type PA struct{}

func provA(context.Context, struct{}) (PA, error) { return PA{}, nil }

func ok[In any](context.Context, In) (struct{}, error) { return struct{}{}, nil }

// wsOK is the usual WebSocket handler of a row, short so gofmt keeps the row on one line.
var wsOK = wsHandler[Empty, wsOut, wsMsg]

// wsHandler is a WebSocket handler of the types a row names, for a refusal that never runs it.
func wsHandler[In, Out, Msg any](context.Context, In, *bites.Socket[Out]) (bites.Inbox[Msg], error) {
	return bites.Inbox[Msg]{}, nil
}

type (
	Empty     struct{}
	BodyOnGet struct{ Body struct{ Name string } }
	WithAuth  struct{ Auth string }
)

// The OneOf rows (ADR 0013): outOf is a handler that returns T.
func outOf[T any](context.Context, Empty) (T, error) {
	var v T
	return v, nil
}

type oneOfHolder struct{ Answer bites.OneOf2[User, Empty] }

// stamp stands for pgx's pgtype.Timestamptz: it writes and reads its own JSON, can write null, and
// has no text form, so the codec delegates to it and the API document cannot see inside it.
type stamp struct {
	at    time.Time
	valid bool
}

func (s stamp) MarshalJSON() ([]byte, error) {
	if !s.valid {
		return []byte("null"), nil
	}
	return s.at.MarshalJSON()
}

func (s *stamp) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*s = stamp{}
		return nil
	}
	s.valid = true
	return s.at.UnmarshalJSON(b)
}

func out[Out any](context.Context, Empty) (Out, error) { var o Out; return o, nil }

type idPathSection struct {
	ID int `path:"id"`
}

// The rows of the refusal table of ADR 0007 for the app's Options given to New (limits, text
// formats and JSON schemas, health, proxies, shutdown) and the serving calls (ListenAndServe,
// Serve, TLS, ListenUnix). The harness (here, at, the runner and the shared fixtures) is
// refusal_test.go.

func TestEveryMistakeInTheAppsSettingsOrItsServingIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_test.go", []refusal{
		{"two Options given to New", func(*bites.App) { here(); bites.New(bites.Options{}, bites.Options{}) },
			"New: 2 Options are given: give one bites.Options holding every setting", false},
		{"Health.Off with a path", func(*bites.App) { here(); bites.New(bites.Options{Health: bites.Health{Off: true, Live: "/livez"}}) },
			"Options.Health: Off is true and a path is given: Off serves neither path, so a path would mean nothing; give one or the other", false},
		{"a negative ShutdownGrace", func(*bites.App) { here(); bites.New(bites.Options{ShutdownGrace: -time.Second}) },
			"Options.ShutdownGrace: -1s is not a time to shut down in: give a positive duration shorter than the orchestrator's kill timeout, such as 25*time.Second under Kubernetes' 30 s, or zero for that default", false},
		{"a ShutdownGrace under twice the ShutdownDelay", func(*bites.App) {
			here()
			bites.New(bites.Options{ShutdownGrace: 15 * time.Second, ShutdownDelay: 10 * time.Second})
		},
			"Options.ShutdownGrace: 15s is less than twice ShutdownDelay (10s): the delay is bounded by half of the grace, so it would be cut short; give a grace of at least 20s plus the time a request needs to finish", false},
		{"a ShutdownDelay over half of the default ShutdownGrace", func(*bites.App) { here(); bites.New(bites.Options{ShutdownDelay: 20 * time.Second}) },
			"Options.ShutdownDelay: 20s is more than half of the default ShutdownGrace (25s): the delay is bounded by half of the grace, so it would be cut short; set ShutdownGrace to at least 40s plus the time a request needs to finish", false},
		{"a negative ComponentTimeout", func(*bites.App) { here(); bites.New(bites.Options{ComponentTimeout: -time.Second}) },
			"Options.ComponentTimeout: -1s is not a time to wait: give a positive duration, or zero for 30s", false},
		{"a zero TypeInfo in Types", func(*bites.App) { here(); bites.New(bites.Options{Types: []bites.TypeInfo{{}}}) },
			"Options.Types: Types[0] is the zero TypeInfo: make each with bites.TextFormat or bites.JSONSchemaOf", false},
		{"AnyOrigin with a list of origins", func(*bites.App) {
			here()
			bites.New(bites.Options{AnyOrigin: true, Origins: []string{"https://a.example"}})
		},
			"Options.AnyOrigin: it is true and Origins lists origins: AnyOrigin lets every site in, so the list would mean nothing; keep one", false},
		{"an empty entry in Hosts", hostsRefused(""),
			"Options.Hosts: Hosts[0] \"\" is empty: list host names such as \"api.example.com\"; leave Hosts nil to serve every host", false},
		{"a URL in Hosts", hostsRefused("https://api.example.com"),
			"Options.Hosts: Hosts[0] \"https://api.example.com\" is a URL: list the host alone, such as \"api.example.com\", without a scheme or a path", false},
		{"a host with a path in Hosts", hostsRefused("api.example.com/v1"),
			"Options.Hosts: Hosts[0] \"api.example.com/v1\" has a path: list the host alone, such as \"api.example.com\"", false},
		{"a userinfo in Hosts", hostsRefused("user@api.example.com"),
			"Options.Hosts: Hosts[0] \"user@api.example.com\" has a userinfo: list the host alone, without user@", false},
		{"a percent sign in Hosts", hostsRefused("[fe80::1%25eth0]"),
			"Options.Hosts: Hosts[0] \"[fe80::1%25eth0]\" has a % sign: a Host never carries one (a percent-encoded name or an IPv6 zone); write the name or address as it is", false},
		{"a name that is not ASCII in Hosts", hostsRefused("bücher.example"),
			"Options.Hosts: Hosts[0] \"bücher.example\" is not ASCII: write an internationalised name in its xn-- form, as a client sends it in Host", false},
		{"a character a host never carries in Hosts", hostsRefused("api example.com"),
			"Options.Hosts: Hosts[0] \"api example.com\" has the character \" \", which a host name never carries: write letters, digits, '-', '_' and dots", false},
		{"an empty label in Hosts", hostsRefused("api..example.com"),
			"Options.Hosts: Hosts[0] \"api..example.com\" has an empty label: write a host such as \"api.example.com\", without two dots in a row or a dot in front", false},
		{"a star alone in Hosts", hostsRefused("*"),
			"Options.Hosts: Hosts[0] \"*\" matches every host, which is what leaving Hosts nil does: list the hosts the app serves, or leave Hosts nil", false},
		{"a wildcard that is not the whole first label in Hosts", hostsRefused("api*.example.com"),
			"Options.Hosts: Hosts[0] \"api*.example.com\" has a * that is not the whole first label: a wildcard is written \"*.example.com\" and matches one or more labels in front of example.com", false},
		{"a wildcard over an address in Hosts", hostsRefused("*.10.0.0.1"),
			"Options.Hosts: Hosts[0] \"*.10.0.0.1\" puts a wildcard over an address: list the address alone, or a prefix such as \"10.0.0.0/8\" for a range", false},
		{"a name ending in digits that is no address in Hosts", hostsRefused("10.0.1"),
			"Options.Hosts: Hosts[0] \"10.0.1\" ends in a label of digits but is not an IPv4 address: write the address whole, such as \"10.0.0.7\", or a prefix such as \"10.0.0.0/8\"", false},
		{"an IPv6 address without brackets in Hosts", hostsRefused("::1"),
			"Options.Hosts: Hosts[0] \"::1\" is an IPv6 address without brackets: write it as \"[::1]\", as a client sends it in Host", false},
		{"brackets around a name in Hosts", hostsRefused("[localhost]"),
			"Options.Hosts: Hosts[0] \"[localhost]\" has brackets around something that is not an IPv6 address: brackets are for an IPv6 address alone, such as \"[::1]\"", false},
		{"a port that is not one in Hosts", hostsRefused("api.example.com:99999"),
			"Options.Hosts: Hosts[0] \"api.example.com:99999\" has a port that is not one: write a port from 1 to 65535 after the colon, or none to match any port", false},
		{"a default port in Hosts", hostsRefused("api.example.com:443"),
			"Options.Hosts: Hosts[0] \"api.example.com:443\" names the port 443, which a client leaves out of Host for its scheme's default, so it would refuse every browser: drop :443, since an entry without a port matches any port", false},
		{"a prefix with a port in Hosts", hostsRefused("10.0.0.0/8:9090"),
			"Options.Hosts: Hosts[0] \"10.0.0.0/8:9090\" is not a prefix: write an address prefix in CIDR notation without brackets or a port, such as \"10.0.0.0/8\" or \"fd00::/8\"; a prefix matches every port", false},
		{"a prefix of length 0 in Hosts", hostsRefused("0.0.0.0/0"),
			"Options.Hosts: Hosts[0] \"0.0.0.0/0\" matches every address, so it would refuse no IP-literal host: list the networks the callers that use an address reach the app on, such as the pod network \"10.0.0.0/8\"", false},
		{"an IPv4-mapped address beside its IPv4 form in Hosts", hostsRefused("10.0.0.5", "[::ffff:10.0.0.5]"),
			"Options.Hosts: Hosts[1] \"[::ffff:10.0.0.5]\" is Hosts[0] \"10.0.0.5\" again once normalised (10.0.0.5): list each host once", false},
		{"a host listed twice in Hosts", hostsRefused("api.example.com", "API.example.com."),
			"Options.Hosts: Hosts[1] \"API.example.com.\" is Hosts[0] \"api.example.com\" again once normalised (api.example.com): list each host once", false},
		{"TLS with a nil config", func(*bites.App) { here(); bites.TLS(nil) },
			"TLS: the TLS config is nil; give a *tls.Config with a certificate", false},
		{"TLS with a config that has no certificate", func(*bites.App) { here(); bites.TLS(&tls.Config{}) },
			"TLS: the TLS config has no certificate: set Certificates, GetCertificate or GetConfigForClient", false},
		{"TLS with a config that offers h2", func(*bites.App) { here(); bites.TLS(tlsWith("h2", "http/1.1")) },
			`TLS: the TLS config offers "h2" in NextProtos, but bites speaks HTTP/1.1 only until its HTTP/2 engine exists (ADR 0017); a client that negotiated h2 would be sent HTTP/1.1 it cannot read. Remove "h2", or leave NextProtos empty`, false},
		{"TLS with a config that offers another protocol", func(*bites.App) { here(); bites.TLS(tlsWith("http/1.1", "spdy/3")) },
			`TLS: the TLS config offers "spdy/3" in NextProtos, but bites negotiates only "http/1.1", and "acme-tls/1" for a certificate challenge (ADR 0017); remove it, or leave NextProtos empty`, false},
		{"TLS with acme-tls/1 and only static certificates", func(*bites.App) { here(); bites.TLS(tlsWith("http/1.1", "acme-tls/1")) },
			`TLS: the TLS config offers "acme-tls/1" in NextProtos but has only static Certificates, which cannot answer a tls-alpn-01 challenge: set GetCertificate to the ACME client's (autocert's Manager.GetCertificate), or remove "acme-tls/1" (ADR 0017)`, false},
		{"TLS that verifies client certificates with no ClientCAs", func(*bites.App) { here(); bites.TLS(tlsVerifying(tls.RequireAndVerifyClientCert)) },
			"TLS: the TLS config verifies client certificates (ClientAuth RequireAndVerifyClientCert) but has no ClientCAs, so crypto/tls would accept any certificate the system's roots trust, which is any public CA's: set ClientCAs to the CAs that issue your clients' certificates (ADR 0066)", false},
		{"TLS that verifies a client certificate if given with no ClientCAs", func(*bites.App) { here(); bites.TLS(tlsVerifying(tls.VerifyClientCertIfGiven)) },
			"TLS: the TLS config verifies client certificates (ClientAuth VerifyClientCertIfGiven) but has no ClientCAs, so crypto/tls would accept any certificate the system's roots trust, which is any public CA's: set ClientCAs to the CAs that issue your clients' certificates (ADR 0066)", false},
		{"TLS given twice to one listener", func(a *bites.App) {
			cfg := tlsWith("http/1.1")
			here()
			a.Serve(context.Background(), nil, bites.TLS(cfg), bites.TLS(cfg))
		},
			"Serve: TLS is given twice: give one *tls.Config", false},
		{"a nil ListenOption", func(a *bites.App) { here(); a.Serve(context.Background(), nil, bites.ProxyProtocol(), nil) },
			"Serve: listen option 2 is nil", false},
		{"ListenUnix with no permission bits", func(*bites.App) { here(); bites.ListenUnix("/nonexistent/x.sock", 0) },
			"ListenUnix: the permission ---------- is not a set of permission bits: give the bits of the socket file, such as 0o660 for the owner and its group, which is who may connect", false},
		{"ListenUnix with bits beyond the permission bits", func(*bites.App) { here(); bites.ListenUnix("/nonexistent/x.sock", os.ModeSocket|0o660) },
			"ListenUnix: the permission Srw-rw---- is not a set of permission bits: give the bits of the socket file, such as 0o660 for the owner and its group, which is who may connect", false},
		{"Serve with a nil context", func(a *bites.App) { var ctx context.Context; here(); a.Serve(ctx, nil) },
			"Serve: the context is nil: give the context whose end stops the app, the one signal.NotifyContext returns for os.Interrupt and syscall.SIGTERM", false},
		{"ListenAndServe with a nil context", func(a *bites.App) { var ctx context.Context; here(); a.ListenAndServe(ctx, ":0") },
			"ListenAndServe: the context is nil: give the context whose end stops the app, the one signal.NotifyContext returns for os.Interrupt and syscall.SIGTERM", false},
		{"ProxyProtocol on an app that trusts no proxy is refused at the serving call", func(a *bites.App) {
			ln := closedListener()
			here()
			a.Serve(context.Background(), ln, bites.ProxyProtocol())
		},
			"Serve: ProxyProtocol is given but the app trusts no proxy, so no peer could send the header: name the balancers in Options.TrustedProxies (ADR 0058)", false},
		{"ProxyProtocol on a TCP listener when only Unix peers are trusted is refused", func(*bites.App) {
			b := bites.New(bites.Options{TrustedProxies: bites.TrustedProxies{UnixSockets: true}})
			ln := closedListener()
			here()
			b.Serve(context.Background(), ln, bites.ProxyProtocol())
		},
			"Serve: ProxyProtocol on a TCP listener, but TrustedProxies has no Prefixes, so no peer on it could send the header: list the networks the balancer connects from (ADR 0058)", false},
		{"a negative UploadMemory in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{UploadMemory: -1}}) },
			"Options.Limits: Limits.UploadMemory is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 32 MiB", false},
		{"a negative MaxFieldBytes in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxFieldBytes: -1}}) },
			"Options.Limits: Limits.MaxFieldBytes is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 64 KiB", false},
		{"a negative MaxFormBytes in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxFormBytes: -1}}) },
			"Options.Limits: Limits.MaxFormBytes is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 1 MiB", false},
		{"an UploadDir that does not exist", func(*bites.App) {
			here()
			bites.New(bites.Options{Limits: bites.Limits{UploadDir: "/nonexistent/bites-upload-dir"}})
		},
			`Options.Limits: Limits.UploadDir is "/nonexistent/bites-upload-dir", which cannot hold an upload: it does not exist; it is where a file too large for memory waits while a handler runs, so give a directory that exists and the process can write, or leave it empty for os.TempDir()`, false},
		{"a negative MaxHead in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxHead: -1}}) },
			"Options.Limits: Limits.MaxHead is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 8 KiB", false},
		{"a negative MaxFields in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxFields: -1}}) },
			"Options.Limits: Limits.MaxFields is -1, which is not a limit: a limit cannot be switched off, so give a positive number of fields, or zero for the default of 100", false},
		{"a negative MaxBody in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxBody: -1}}) },
			"Options.Limits: Limits.MaxBody is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 1 MiB", false},
		{"a negative HeadTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{HeadTimeout: -time.Second}}) },
			"Options.Limits: Limits.HeadTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 10 s", false},
		{"a negative BodyTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{BodyTimeout: -time.Second}}) },
			"Options.Limits: Limits.BodyTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 30 s", false},
		{"a negative IdleTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{IdleTimeout: -time.Second}}) },
			"Options.Limits: Limits.IdleTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 60 s", false},
		{"a negative WriteTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{WriteTimeout: -time.Second}}) },
			"Options.Limits: Limits.WriteTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 30 s", false},
		{"a negative MaxConns in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxConns: -1}}) },
			"Options.Limits: Limits.MaxConns is -1, which is not a limit: a limit cannot be switched off, so give a positive number of connections, or zero for the default of 90% of the file descriptor limit", false},
		{"a negative MaxDepth in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxDepth: -1}}) },
			"Options.Limits: Limits.MaxDepth is -1, which is not a limit: a limit cannot be switched off, so give a positive number of levels, or zero for the default of 64", false},
		{"a negative HandlerTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{HandlerTimeout: -1}}) },
			"Options.Limits: Limits.HandlerTimeout is -1ns, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 30 s", false},
		{"a negative HandshakeTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{HandshakeTimeout: -1}}) },
			"Options.Limits: Limits.HandshakeTimeout is -1ns, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 10 s", false},
		{"TextFormat for bites.ULID", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[bites.ULID]("ulid")}})
		},
			`TextFormat[ULID]: bites.ULID is read, written and described by the core as format "ulid" (ADR 0109): use it as it is, and register only a ULID type of another package`, false},
		{"TextFormat with no format", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[foreignText]("")}})
		},
			`TextFormat[foreignText]: the format is empty, which names no format: give the OpenAPI format, such as "uuid"`, false},
		{"TextFormat for a type with no UnmarshalText", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[writeOnlyText]("uuid")}})
		},
			"TextFormat[writeOnlyText]: *writeOnlyText has no UnmarshalText method, so a request could not be decoded into it", false},
		{"TextFormat for a type with no MarshalText", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[readOnlyText]("uuid")}})
		},
			"TextFormat[readOnlyText]: readOnlyText has no MarshalText method, so a response would write it as the encoding of its fields and not as a string with this format", false},
		{"TextFormat for a pointer type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[*foreignText]("uuid")}})
		},
			"TextFormat[*bites_test.foreignText]: it is a ptr, and the format belongs to the type a value has: register the concrete, non-pointer type", false},
		{"TextFormat for a type the core already knows", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[time.Time]("date-time")}})
		},
			"TextFormat[Time]: the core already reads and describes it with a format of its own", false},
		{"TextFormat twice with two formats", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[foreignText]("uuid"), bites.TextFormat[foreignText]("ulid")}})
		},
			`TextFormat[foreignText]: it is already registered with the format "uuid"`, false},
		{"JSONSchemaOf for a type with no JSON method", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[foreignText](bites.JSONSchema{Type: "string"})}})
		},
			"JSONSchemaOf[foreignText]: foreignText has no JSON method, so it is described by its fields and a registration would hide them: if it has a text form, use TextFormat", false},
		{"JSONSchemaOf with a type that is not a JSON type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "timestamp"})}})
		},
			`JSONSchemaOf[stamp]: the type is "timestamp", which is not a JSON type: give one of string, number, integer, boolean, object, array, any`, false},
		{"JSONSchemaOf with no type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Format: "date-time"})}})
		},
			`JSONSchemaOf[stamp]: the type is "", which is not a JSON type: give one of string, number, integer, boolean, object, array, any`, false},
		{"JSONSchemaOf with a format on an object", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "object", Format: "date-time"})}})
		},
			`JSONSchemaOf[stamp]: a format belongs to a string, number or integer, and the type is "object"`, false},
		{"JSONSchemaOf nullable and free-form", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "any", Nullable: true})}})
		},
			"JSONSchemaOf[stamp]: a free-form value already admits null: drop Nullable", false},
		{"JSONSchemaOf with both Type and Types", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string", Types: []string{"number", "string"}})}})
		},
			"JSONSchemaOf[stamp]: both Type and Types are set: give Type for one type or Types for several", false},
		{"JSONSchemaOf with empty Types", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Types: []string{}})}})
		},
			"JSONSchemaOf[stamp]: Types needs at least two types: for one type, set Type instead", false},
		{"JSONSchemaOf with single-element Types", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Types: []string{"string"}})}})
		},
			"JSONSchemaOf[stamp]: Types needs at least two types: for one type, set Type instead", false},
		{"JSONSchemaOf with unknown type in Types", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Types: []string{"string", "decimal"}})}})
		},
			`JSONSchemaOf[stamp]: Types contains "decimal", which is not a JSON Schema type: give one of string, number, integer, boolean, object, array, null`, false},
		{"JSONSchemaOf with duplicate in Types", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Types: []string{"string", "string"}})}})
		},
			`JSONSchemaOf[stamp]: Types lists "string" twice: list each JSON Schema type once`, false},
		{"JSONSchemaOf with null in Types and Nullable", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Types: []string{"string", "null"}, Nullable: true})}})
		},
			`JSONSchemaOf[stamp]: Types already includes "null": drop Nullable`, false},
		{"JSONSchemaOf with OneOf and Type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string", OneOf: []bites.JSONSchema{{Type: "string"}, {Type: "integer"}}})}})
		},
			"JSONSchemaOf[stamp]: OneOf cannot be combined with Type or Types: state the type on each element of OneOf", false},
		{"JSONSchemaOf with fewer than two OneOf entries", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{OneOf: []bites.JSONSchema{{Type: "string"}}})}})
		},
			"JSONSchemaOf[stamp]: OneOf needs at least two schemas: for one schema, write it directly", false},
		{"JSONSchemaOf with invalid nested OneOf element", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{OneOf: []bites.JSONSchema{{Type: "string"}, {Type: "object", Format: "uuid"}}})}})
		},
			`JSONSchemaOf[stamp]: a format belongs to a string, number or integer, and the type is "object" (property "oneOf[1]")`, false},
		{"JSONSchemaOf with empty Enum", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string", Enum: []any{}})}})
		},
			`JSONSchemaOf[stamp]: Enum is empty: list at least one allowed value, or leave Enum nil`, false},
		{"JSONSchemaOf with Enum on Type any", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "any", Enum: []any{"a"}})}})
		},
			`JSONSchemaOf[stamp]: Enum cannot be combined with Type "any": set Type or Types to the JSON type of the values`, false},
		{"JSONSchemaOf with Enum on object", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "object", Enum: []any{"a"}})}})
		},
			`JSONSchemaOf[stamp]: Enum belongs to a string, integer, number or boolean type, and the type is "object"`, false},
		{"JSONSchemaOf with Enum beside OneOf", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{OneOf: []bites.JSONSchema{{Type: "string"}, {Type: "integer"}}, Enum: []any{"a"}})}})
		},
			`JSONSchemaOf[stamp]: Enum belongs on an element of OneOf, not beside OneOf`, false},
		{"JSONSchemaOf with Enum value mismatched with Type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string", Enum: []any{"a", 1}})}})
		},
			`JSONSchemaOf[stamp]: Enum[1] (1) is a JSON integer, and the type is "string"`, false},
		{"JSONSchemaOf with Enum value not in Types", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Types: []string{"string", "integer"}, Enum: []any{"a", true}})}})
		},
			`JSONSchemaOf[stamp]: Enum[1] (true) is a JSON boolean, which is not in Types (string, integer)`, false},
		{"JSONSchemaOf with nil in Enum on non-nullable Type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string", Enum: []any{"a", nil}})}})
		},
			`JSONSchemaOf[stamp]: Enum[1] is nil, which does not match type "string": drop nil, or set Nullable`, false},
		{"JSONSchemaOf with nil in Enum and Nullable", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string", Nullable: true, Enum: []any{"a", nil}})}})
		},
			`JSONSchemaOf[stamp]: Enum lists nil, which Nullable already adds: drop nil from Enum`, false},
		{"JSONSchemaOf with duplicate value in Enum", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "number", Enum: []any{1, 1.0}})}})
		},
			`JSONSchemaOf[stamp]: Enum lists 1 twice: list each allowed value once`, false},
		{"JSONSchemaOf with non-scalar value in Enum", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string", Enum: []any{struct{}{}}})}})
		},
			`JSONSchemaOf[stamp]: Enum[0] has Go type struct {}, which is not a JSON scalar: give a string, integer, number, boolean or nil`, false},
		{"JSONSchemaOf with NaN in Enum", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "number", Enum: []any{math.NaN()}})}})
		},
			`JSONSchemaOf[stamp]: Enum[0] is NaN, which is not a JSON number: give a finite number`, false},
		{"JSONSchemaOf for a pointer type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[*stamp](bites.JSONSchema{Type: "string"})}})
		},
			"JSONSchemaOf[*bites_test.stamp]: it is a ptr, and the schema belongs to the type a value has: register the concrete, non-pointer type", false},
		{"JSONSchemaOf for a type the core already knows", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[time.Time](bites.JSONSchema{Type: "string"})}})
		},
			"JSONSchemaOf[Time]: the core already reads and describes it with a format of its own", false},
		{"JSONSchemaOf for json.RawMessage", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[json.RawMessage](bites.JSONSchema{Type: "any"})}})
		},
			"JSONSchemaOf[Value]: the core already describes it as free-form JSON, which needs no registration", false},
		{"JSONSchemaOf twice with two schemas", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string"}), bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "object"})}})
		},
			"JSONSchemaOf[stamp]: it is already registered with a different schema", false},
		{"JSONSchemaOf for a type registered with WithTextFormat", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[stampText]("date-time"), bites.JSONSchemaOf[stampText](bites.JSONSchema{Type: "string"})}})
		},
			"JSONSchemaOf[stampText]: it is already registered with TextFormat, and a type is described one way", false},
		{"TextFormat for a type registered with WithJSONSchema", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stampText](bites.JSONSchema{Type: "string"}), bites.TextFormat[stampText]("date-time")}})
		},
			"TextFormat[stampText]: it is already registered with JSONSchemaOf, and a type is described one way", false},
		{"Options.Health with a Live path that does not begin with a slash is refused", func(*bites.App) { here(); bites.New(bites.Options{Health: bites.Health{Live: "livez"}}) },
			`Options.Health: Health.Live is "livez", which is not a path: it must start with a slash and have no wildcard, query or fragment`, false},
		{"Options.Health with a Ready path that has a wildcard is refused", func(*bites.App) { here(); bites.New(bites.Options{Health: bites.Health{Ready: "/ready/{x}"}}) },
			`Options.Health: Health.Ready is "/ready/{x}", which is not a path: it must start with a slash and have no wildcard, query or fragment`, false},
		{"Options.Health with the same path for Live and Ready is refused", func(*bites.App) {
			bites.New(bites.Options{Health: at(bites.Health{Live: "/health", Ready: "/health"})})
		},
			`Options.Health: Health.Live and Health.Ready are both "/health": a probe could not tell liveness from readiness; give each its own path`, false},
		{"a route at the Live path of Options.Health is refused naming both", func(*bites.App) {
			a := bites.New(bites.Options{Health: atFirst(bites.Health{Live: "/livez", Ready: "/readyz"})})

			a.Public().Get(at("/livez"), ok[Empty])
			checked(a)
		},
			"GET /livez: /livez is the Live path of Options.Health (given at refusal_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Live another path, or set Health.Off\n\tregistered at refusal_test.go:%[1]d", true},
		{"a WebSocket route at the Ready path of Options.Health is refused naming both", func(*bites.App) {
			a := bites.New(bites.Options{Health: atFirst(bites.Health{Live: "/livez", Ready: "/readyz"})})

			a.Public().WebSocket(at("/readyz"), wsOK)
			checked(a)
		},
			"WebSocket /readyz: /readyz is the Ready path of Options.Health (given at refusal_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Ready another path, or set Health.Off\n\tregistered at refusal_test.go:%[1]d", true},
		{"a group route at the Live path of Options.Health is refused naming both", func(*bites.App) {
			a := bites.New(bites.Options{Health: atFirst(bites.Health{Live: "/ops/livez"})})

			a.Public().Group("/ops").Get(at("/livez"), ok[Empty])
			checked(a)
		},
			"GET /ops/livez: /ops/livez is the Live path of Options.Health (given at refusal_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Live another path, or set Health.Off\n\tregistered at refusal_test.go:%[1]d", true},
		{"the API document at the Ready path of Options.Health is refused naming both", func(*bites.App) {
			a := bites.New(bites.Options{Health: atFirst(bites.Health{Ready: "/readyz"})})

			a.Public().OpenAPI(at("/readyz"), bites.Info{Title: "t", Version: "1"})
			checked(a)
		},
			"OpenAPI /readyz: /readyz is the Ready path of Options.Health (given at refusal_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Ready another path, or set Health.Off\n\tregistered at refusal_test.go:%[1]d", true},
		{"a negative ShutdownDelay is refused", func(*bites.App) { here(); bites.New(bites.Options{ShutdownDelay: -time.Second}) },
			"Options.ShutdownDelay: the delay is -1s, which is not a delay: give zero for none, or a positive duration such as 5*time.Second", false},
		{"Options.TrustedProxies with a zero prefix is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), {}}})})
		},
			"Options.TrustedProxies: Prefixes[1] is not a valid prefix (the zero netip.Prefix, or a length past the address): build it with netip.ParsePrefix", false},
		{"Options.TrustedProxies with an IPv4 prefix of length 0 is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}})})
		},
			"Options.TrustedProxies: Prefixes[0] 0.0.0.0/0 trusts every peer, so any client could name any address in X-Forwarded-For: list the networks of your proxies", false},
		{"Options.TrustedProxies with an IPv6 prefix of length 0 is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("::/0")}, Header: "X-Real-IP"})})
		},
			"Options.TrustedProxies: Prefixes[0] ::/0 trusts every peer, so any client could name any address in X-Real-IP: list the networks of your proxies", false},
		{"Options.TrustedProxies with a header that is not a token is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Header: "X Real IP"})})
		},
			`Options.TrustedProxies: Header "X Real IP" is not an HTTP header name`, false},
		{"Options.TrustedProxies with the Forwarded header is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Header: "Forwarded"})})
		},
			`Options.TrustedProxies: Header "Forwarded" is not read: its elements are "for=...;proto=...;host=..." pairs, not one address, and only the X-Forwarded-* headers are read (ADR 0025); name X-Forwarded-For (the default), or the single-address header your proxy writes`, false},
		{"Options.TrustedProxies with X-Forwarded-Host as the address header is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Header: "X-Forwarded-Host"})})
		},
			`Options.TrustedProxies: Header "X-Forwarded-Host" does not carry the client's address: name X-Forwarded-For (the default), or the single-address header your proxy writes (CF-Connecting-IP, X-Real-IP); the forwarded host and prefix are ForwardedHost and ForwardedPrefix`, false},
		{"a negative WebSocketCloseSpread is refused", func(*bites.App) { here(); bites.New(bites.Options{WebSocketCloseSpread: -time.Second}) },
			"Options.WebSocketCloseSpread: the window is -1s, which is not a window: give a positive duration such as 10*time.Second, or zero for the default of 3s", false},
	})
}

// closedListener is a TCP listener already closed: a row refused before it is served on.
func closedListener() net.Listener {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	ln.Close()
	return ln
}

// tlsWith is a config with a certificate source and the given NextProtos; the refusals fire
// before the certificate is looked at.
func tlsWith(protos ...string) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{{}}, NextProtos: protos}
}

// tlsVerifying is a config that verifies client certificates and names no ClientCAs.
func tlsVerifying(auth tls.ClientAuthType) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{{}}, ClientAuth: auth}
}

// stampText has a text form and a JSON form, so the JSON methods win and it is stamp's case.
type stampText struct{ stamp }

func (s stampText) MarshalText() ([]byte, error)  { return s.at.MarshalText() }
func (s *stampText) UnmarshalText(b []byte) error { s.valid = true; return s.at.UnmarshalText(b) }

type foreignText [4]byte

func (f foreignText) MarshalText() ([]byte, error)  { return f[:], nil }
func (f *foreignText) UnmarshalText(b []byte) error { copy(f[:], b); return nil }

type writeOnlyText [4]byte

func (f writeOnlyText) MarshalText() ([]byte, error) { return f[:], nil }

type readOnlyText [4]byte

func (f *readOnlyText) UnmarshalText(b []byte) error { copy(f[:], b); return nil }

// hostsRefused is a row that gives New the Hosts list hosts; here() and New share its line.
func hostsRefused(hosts ...string) func(*bites.App) {
	return func(*bites.App) { here(); bites.New(bites.Options{Hosts: hosts}) }
}

// The rows of the refusal table of ADR 0007 for a route and its scope: the handler, the method and
// pattern, Routers and their policies, Static, ServeMetrics and the API document's route, what the
// document needs of a route, and what comes after Check. A route that states no policy, Public
// under a policy and Policy beside Public do not compile (testdata/compilefail). The harness
// (here, at, the runner and the shared fixtures) is refusal_test.go.

// registerTwins registers two routes whose outputs are different types with one name and one
// package path, which no stable component name can tell apart.
func registerTwins(a *bites.App) {
	{
		type Twin struct{ A int }
		a.Public().Get("/a", func(context.Context, Empty) (Twin, error) { return Twin{}, nil })
	}
	{
		type Twin struct{ B int }
		a.Public().Get("/b", func(context.Context, Empty) (Twin, error) { return Twin{}, nil })
	}
}

func TestEveryMistakeInARouteOrItsScopeIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_test.go", []refusal{
		{"a nil handler", func(a *bites.App) { here(); a.Public().Get("/x", (func(context.Context, Empty) (Empty, error))(nil)) },
			"GET /x: the handler is nil", false},
		{"a typed route with no method", func(a *bites.App) { here(); a.Public().Handle("", "/x", ok[Empty]) },
			" /x: a typed route needs a method; a method-less pattern is for mounting a plain http.Handler", false},
		{"a method that is not a token", func(a *bites.App) { here(); a.Public().Handle("GE T", "/x", ok[Empty]) },
			`invalid method "GE T" registered at refusal_test.go:%d: a method is a token`, true},
		{"a pattern without a leading slash", func(a *bites.App) { here(); a.Public().Get("x", ok[Empty]) },
			`invalid pattern "x" registered at refusal_test.go:%d: must start with '/'`, true},
		{"a group route pattern without a leading slash", func(a *bites.App) { here(); a.Public().Group("/api").Get("users", ok[Empty]) },
			`GET /apiusers: the pattern "users" does not start with '/': write "/users" (or "" for the group's own path)`, false},
		{"two patterns that match the same requests", func(a *bites.App) {
			hereFirst()
			a.Public().Get("/dup", ok[Empty])
			here()
			a.Public().Get("/dup", ok[Empty])
		},
			`pattern "GET /dup" (registered at refusal_test.go:%d) conflicts with pattern "GET /dup" (registered at refusal_test.go:%d): they match the same requests`, true},
		{"a colon segment", func(a *bites.App) { here(); a.Public().Get("/u/:id", ok[Empty]) },
			`invalid pattern "/u/:id" registered at refusal_test.go:%d: segment ":id" is not a path parameter, it matches only that text: write "{id}", one segment of the path`, true},
		{"a star segment", func(a *bites.App) { here(); a.Public().Get("/files/*", ok[Empty]) },
			`invalid pattern "/files/*" registered at refusal_test.go:%d: segment "*" is not a catch-all, it matches only that text: write "{rest...}" for the rest of the path, or {name} for one segment`, true},
		{"a query in a pattern", func(a *bites.App) { here(); a.Public().Get("/search?q=1", ok[Empty]) },
			`invalid pattern "/search?q=1" registered at refusal_test.go:%d: segment "search?q=1" holds a "?", so it never matches: a pattern is a path and has no query: write "search", and read the query in the Input with a query tag`, true},
		{"a fragment in a pattern", func(a *bites.App) { here(); a.Public().Get("/x#y", ok[Empty]) },
			`invalid pattern "/x#y" registered at refusal_test.go:%d: segment "x#y" holds a "#", so it never matches: a client never sends a fragment: write "x"`, true},
		{"a space or a byte above 0x7f in a pattern", func(a *bites.App) { here(); a.Public().Get("/a café", ok[Empty]) },
			`invalid pattern "/a café" registered at refusal_test.go:%d: segment "a café" holds a byte a client sends percent-encoded, so it never matches: write "a%%20caf%%C3%%A9"`, true},
		{"a percent sign that begins no encoding", func(a *bites.App) { here(); a.Public().Get("/100%", ok[Empty]) },
			`invalid pattern "/100%%" registered at refusal_test.go:%d: segment "100%%" holds a "%%" that does not begin a percent-encoding, so no client sends it: write "%%25" for a percent sign`, true},
		{"a standard method in lower case", func(a *bites.App) { here(); a.Public().Handle("get", "/low", ok[Empty]) },
			`invalid method "get" registered at refusal_test.go:%d: a method is case-sensitive and clients send this one as "GET", so the route answers nobody: write "GET"`, true},
		{"an empty group prefix", func(a *bites.App) { here(); a.Public().Group("") },
			"group \"\": the prefix is empty, and a Group is the routes under a prefix: give one, such as \"/api\", or register the routes on this Router itself (routes that share options and no prefix take a []bites.RouteOption with opts...)", false},
		{"a group prefix that is a slash", func(a *bites.App) { here(); a.Public().Group("/") },
			"group \"/\": the prefix adds nothing to a route's path: register the routes on this Router itself (routes that share options and no prefix take a []bites.RouteOption with opts...)", false},
		{"a zero App", func(*bites.App) { here(); new(bites.App).Public() },
			"app: Public: the App was not made by bites.New: make the App with bites.New(bites.Options{})", false},
		{"a zero Router", func(*bites.App) { here(); new(bites.Router).Get("/x", ok[Empty]) },
			"Router.Get: the Router is the zero Router, which belongs to no app: get one from app.Public() or app.Require(policy)", false},
		{"Serve with no listener", func(a *bites.App) { here(); _ = a.Serve(context.Background(), nil) },
			"Serve: the listener is nil: give the net.Listener that net.Listen or bites.ListenUnix returned, or use ListenAndServe with an address", false},
		{"a group prefix without a slash", func(a *bites.App) { here(); a.Public().Group("admin") },
			"group \"admin\": a group prefix starts with a slash and does not end with one: write \"/admin\"", false},
		{"a group prefix that takes the rest of the path", func(a *bites.App) { here(); a.Public().Group("/files/{path...}") },
			"group \"/files/{path...}\": a group prefix may hold {name}, one segment of the path, and not {name...} or {$}, which end a pattern: a route under the group could not follow them; put the catch-all in the route's own pattern", false},
		{"a group prefix that repeats a wildcard of the prefix it is made from", func(a *bites.App) { here(); a.Public().Group("/orgs/{org}").Group("/teams/{org}") },
			"group \"/orgs/{org}/teams/{org}\": the prefix repeats {org}, which an enclosing prefix already names: a name is one value of the path, so rename the inner one", false},
		{"a route pattern that repeats a wildcard of its group's prefix", func(a *bites.App) { here(); a.Public().Group("/orgs/{org}").Get("/members/{org}", ok[Empty]) },
			"GET /orgs/{org}/members/{org}: the pattern repeats {org}, which the prefix \"/orgs/{org}\" already names: every route under the group has it, so read it in the Input with a path:\"org\" field, or rename this wildcard", false},
		{"a route pattern that ends in a slash", func(a *bites.App) { here(); a.Public().Group("/users").Get("/", ok[Empty]) },
			"GET /users/: the pattern \"/\" ends in a slash, which matches every path below it, not only this one: write \"/{$}\" for the path itself (under a group, \"\" is the group's own path), or \"/{rest...}\" for the path and everything under it", false},
		{"a route MaxBody of zero", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.MaxBody(0)) },
			"GET /x: MaxBody(0) is not a limit: it must be a positive number of bytes", false},
		{"a route BodyTimeout below zero", func(a *bites.App) { here(); a.Public().Post("/x", ok[Empty], bites.BodyTimeout(-time.Second)) },
			"POST /x: BodyTimeout(-1s) is not a limit: it must be a positive duration", false},
		{"a route of a group with a nil option", func(a *bites.App) { here(); a.Public().Group("/g").Get("/x", ok[Empty], nil) },
			"GET /g/x: an option is nil", false},
		{"a zero Policy given to Require", func(a *bites.App) { here(); a.Require(bites.Policy{}) },
			"Require: policy 1 is the zero Policy, which checks nothing: make one with bites.Allow, or use app.Public() if anyone may call the routes", false},
		{"a zero Policy among more given to a Router's Require", func(a *bites.App) { here(); a.Public().Require(bites.Allow(allowAll), bites.Policy{}) },
			"Require: policy 2 is the zero Policy, which checks nothing: make one with bites.Allow, or use app.Public() if anyone may call the routes", false},
		{"a nil policy function", func(a *bites.App) { here(); bites.Allow[struct{}](nil) },
			"Allow: the policy is nil: give the function that decides who may call the route, or use app.Public() if anyone may", false},
		{"a route on a nil Router", func(a *bites.App) { var r *bites.Router; here(); r.Get("/x", ok[Empty]) },
			"Router.Get: the Router is nil: get one from app.Public() or app.Require(policy)", false},
		{"a route added after Check", func(a *bites.App) {
			r := a.Public()
			_ = a.Check()
			here()
			r.Get("/late", ok[Empty])
		}, "route GET /late registered at refusal_test.go:%d after Check, which has compiled every route already: add every route before Check, ListenAndServe, Serve or bitetest.New", true},
		{"Use on a Router after Check", func(a *bites.App) {
			r := a.Public().Group("/g")
			_ = a.Check()
			here()
			r.Use(passthru)
		}, `group "/g": Use is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New`, false},
		{"app Provide after Check", func(a *bites.App) { _ = a.Check(); here(); a.Provide(provA) },
			"app: Provide is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New", false},
		{"a second Provider of one type on one Router", func(a *bites.App) { r := a.Public(); r.Provide(provA); here(); r.Provide(provA) },
			"router (made at refusal_test.go:%[1]d): Provide[PA]: this scope already has a Provider of PA (at refusal_test.go:%[1]d); a scope has one Provider for a type\n\tregistered at refusal_test.go:%[1]d", true},
		{"MaxInFlight of zero", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[UploadIn], bites.MaxBody(1<<20), bites.MaxInFlight(0))
		},
			"POST /x: MaxInFlight(0) is not a limit: it must be a positive number of uploads", false},
		{"MaxParts of zero", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[UploadIn], bites.MaxBody(1<<20), bites.MaxParts(0))
		},
			"POST /x: MaxParts(0) is not a limit: it must be a positive number of parts", false},
		{"Static with both Root and FS", func(a *bites.App) {
			here()
			a.Public().Static("/s", bites.Static{Root: &os.Root{}, FS: fstest.MapFS{}})
		},
			"Static /s: give exactly one of Root and FS", false},
		{"Static with neither Root nor FS", func(a *bites.App) { here(); a.Public().Static("/s", bites.Static{}) },
			"Static /s: give exactly one of Root and FS", false},
		{"Static with a prefix that ends in a slash", func(a *bites.App) { here(); a.Public().Static("/s/", bites.Static{FS: fstest.MapFS{}}) },
			`Static /s/: the prefix is "/" or starts with a slash, does not end with one, and has no wildcard`, false},
		{"Static with a wildcard in its prefix", func(a *bites.App) { here(); a.Public().Static("/{tenant}", bites.Static{FS: fstest.MapFS{}}) },
			`Static /{tenant}: the prefix is "/" or starts with a slash, does not end with one, and has no wildcard`, false},
		{"a group Static with a prefix that has no slash", func(a *bites.App) {
			g := a.Public().Group("/g")
			here()
			g.Static("s", bites.Static{FS: fstest.MapFS{}})
		},
			`Static /gs: the prefix is "/" or starts with a slash, does not end with one, and has no wildcard`, false},
		{"Static with an Index that has a slash", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}, Index: "pages/index.html"}))
		},
			`Static /s: Index "pages/index.html" is not a plain file name: give a name with no slash, such as index.html`, false},
		{"Static with a Fallback that does not exist", func(a *bites.App) {
			here()
			a.Public().Static("/", bites.Static{FS: fstest.MapFS{}, Fallback: "index.html"})
		},
			`Static /: Fallback "index.html" is not a regular file in the directory: a fallback that does not exist would answer every navigation with a 404`, false},
		{"Static with a Fallback that cannot be read", func(a *bites.App) {
			broken := failingFS{MapFS: fstest.MapFS{"index.html": {Data: []byte("x"), ModTime: time.Unix(1700000000, 0)}},
				fail: map[string]error{"index.html": syscall.EIO}}
			here()
			a.Public().Static("/", bites.Static{FS: broken, Fallback: "index.html"})
		},
			`Static /: Fallback "index.html" could not be read: stat index.html: input/output error`, false},
		{"Static with a Fallback that leaves the directory", func(a *bites.App) {
			a.Public().Static("/", at(bites.Static{FS: fstest.MapFS{}, Fallback: "../index.html"}))
		},
			`Static /: Fallback "../index.html" is not a file name inside the directory`, false},
		{"Static with a hidden Index and no Dotfiles", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}, Index: ".index.html"}))
		},
			`Static /s: Index ".index.html" is a hidden file, which Static does not serve: name a file that does not start with a dot, or set Dotfiles to serve hidden files`, false},
		{"Static with a hidden Fallback and no Dotfiles", func(a *bites.App) {
			a.Public().Static("/", at(bites.Static{FS: fstest.MapFS{".app/index.html": {}}, Fallback: ".app/index.html"}))
		},
			`Static /: Fallback ".app/index.html" is a hidden file, which Static does not serve: name a file with no part that starts with a dot, or set Dotfiles to serve hidden files`, false},
		{"Static with a negative MaxAge", func(a *bites.App) {
			here()
			a.Public().Static("/s", bites.Static{FS: fstest.MapFS{}, MaxAge: -time.Second})
		},
			"Static /s: MaxAge(-1s) is not a cache lifetime: give whole seconds, or zero for no-cache", false},
		{"Static with a MaxAge under a second", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}, MaxAge: 500 * time.Millisecond}))
		},
			"Static /s: MaxAge(500ms) is not a cache lifetime: give whole seconds, or zero for no-cache", false},
		{"Static with a Summary", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}}), bites.Summary("files"))
		},
			"Static /s: Summary, Description, OperationID and Returns describe an operation of the API document, which leaves static files out: drop them, or give them to a typed route", false},
		{"Static with a MaxBody", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}}), bites.MaxBody(10))
		},
			"Static /s: MaxBody bounds a request body, but a Static route reads none: it serves files. Drop MaxBody, or give it to a route whose Input has a Body or Form field", false},
		{"Static with a query option", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}}), bites.RejectUnknownQueryKeys())
		},
			"Static /s: RejectUnknownQueryKeys is about the query keys an Input names, but a Static route has no Input and reads no query. Drop RejectUnknownQueryKeys, or give it to a typed or WebSocket route", false},
		{"Static with Undocumented", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}}), bites.Undocumented())
		},
			"Static /s: Undocumented leaves a route out of the API document, which never holds a Static route. Drop Undocumented", false},
		{"MaxBody on a route with no body", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.MaxBody(10)) },
			"GET /x: MaxBody bounds a request body, but this route reads none: its Input has no Body or Form field. Drop MaxBody, or give it to a route whose Input has a Body or Form field", false},
		{"BodyTimeout on a route with no body", func(a *bites.App) { here(); a.Public().Post("/x", ok[Empty], bites.BodyTimeout(time.Second)) },
			"POST /x: BodyTimeout bounds the wait for a request body, but this route reads none: its Input has no Body or Form field. Drop BodyTimeout, or give it to a route whose Input has a Body or Form field", false},
		{"Decompress on a route with no body", func(a *bites.App) { here(); a.Public().Post("/x", ok[Empty], bites.Decompress()) },
			"POST /x: Decompress decodes the request body the Input reads, but this route reads none: its Input has no Body or Form field. Drop Decompress, or give it to a route whose Input has a Body or Form field", false},
		{"Decompress where only a middleware reads the body", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[Empty], bites.Use(idempotency.New(idempotency.Options{})), bites.Decompress())
		},
			"POST /x: Decompress decodes the request body the Input reads, but this route's Input has no Body or Form field, and a middleware reads the body as it was sent. Drop Decompress, or give it to a route whose Input has a Body or Form field", false},
		{"MaxParts on a route that is not multipart", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyPtrFree], bites.MaxParts(2)) },
			"POST /x: MaxParts bounds the parts of a multipart body, but this route receives none: only an Upload Body and a Form with a file are multipart. Drop MaxParts, or give it to such a route", false},
		{"MaxInFlight on a route that takes no upload", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyPtrFree], bites.MaxInFlight(2)) },
			"POST /x: MaxInFlight bounds the uploads running at once, but this route receives none: only an Upload Body, a BodyReader Body and a Form with a file are uploads. Drop MaxInFlight, or give it to such a route (limit.NewConcurrency bounds the requests of any route)", false},
		{"AcceptUnknownMembers on a route that decodes no members", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.AcceptUnknownMembers()) },
			"GET /x: AcceptUnknownMembers lets a body or a message carry members its type does not have, but nothing this route decodes has members: a JSON or XML Body, a Raw[T], a Form and a WebSocket message that is not []byte do. Drop AcceptUnknownMembers, or give it to such a route", false},
		{"MaxMessage on a route that is not a WebSocket", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.MaxMessage(10)) },
			"GET /x: MaxMessage bounds a message of a WebSocket, but this route is not one. Drop MaxMessage, or give it to a route made with WebSocket", false},
		{"AllowOrigins on a route that is not a WebSocket", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.AllowOrigins("https://a.example"))
		},
			"GET /x: AllowOrigins says which sites may open a WebSocket, but this route is not one. Drop AllowOrigins, or give it to a route made with WebSocket; to let another site call an HTTP route, give the app middleware.CORS", false},
		{"AllowAnyOrigin on a route that is not a WebSocket", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.AllowAnyOrigin()) },
			"GET /x: AllowAnyOrigin says which sites may open a WebSocket, but this route is not one. Drop AllowAnyOrigin, or give it to a route made with WebSocket; to let another site call an HTTP route, give the app middleware.CORS", false},
		{"MaxBody on a WebSocket", func(a *bites.App) {
			here()
			a.Public().WebSocket("/ws", wsHandler[Empty, wsOut, wsMsg], bites.MaxBody(10))
		},
			"WebSocket /ws: MaxBody bounds a request body, but a WebSocket handshake has none. Drop MaxBody, or give it to a route whose Input has a Body or Form field (MaxMessage bounds a message of the Socket)", false},
		{"a Summary on a method the document has no name for", func(a *bites.App) { here(); a.Public().Handle("PURGE", "/x", ok[Empty], bites.Summary("s")) },
			"PURGE /x: Summary describes an operation of the API document, which has no PURGE operation and leaves this route out. Drop Summary, or use a method it has: GET, PUT, POST, DELETE, OPTIONS, HEAD, PATCH or TRACE", false},
		{"ErrorStatuses on a method the document has no name for", func(a *bites.App) {
			here()
			a.Public().Handle("PURGE", "/x", ok[Empty], bites.ErrorStatuses(404))
		},
			"PURGE /x: ErrorStatuses states answers in the API document, which has no PURGE operation and leaves this route out. Drop ErrorStatuses, or use a method it has: GET, PUT, POST, DELETE, OPTIONS, HEAD, PATCH or TRACE", false},
		{"Static whose route conflicts with another", func(a *bites.App) {
			func() { hereFirst(); a.Public().Static("/s", bites.Static{FS: fstest.MapFS{}}) }()
			func() { here(); a.Public().Static("/s", bites.Static{FS: fstest.MapFS{}}) }()
		}, `pattern "GET /s/{path...}" (registered at refusal_test.go:%[1]d) conflicts with pattern "GET /s/{path...}" (registered at refusal_test.go:%[2]d): they match the same requests`, true},
		{"ServeMetrics with a nil Metrics", func(a *bites.App) { here(); observe.ServeMetrics(a.Public(), "/metrics", nil) },
			"ServeMetrics /metrics: the Metrics is nil: make one with NewMetrics and give the same one to Options.Observers", false},
		{"ServeMetrics at a path with no slash", func(a *bites.App) { here(); observe.ServeMetrics(a.Public(), "metrics", observe.NewMetrics()) },
			"ServeMetrics metrics: the path must start with a slash and have no wildcard, query or fragment", false},
		{"ServeMetrics at a path a route already has", func(a *bites.App) {
			a.Public().Get(atFirst("/metrics"), ok[Empty])
			observe.ServeMetrics(a.Public(), at("/metrics"), observe.NewMetrics())
		},
			`pattern "GET /metrics" (registered at refusal_test.go:%[1]d) conflicts with pattern "GET /metrics" (registered at refusal_test.go:%[2]d): they match the same requests`, true},
		{"an option that describes an operation, given to the API document's route, is refused", func(a *bites.App) {
			here()
			a.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"}, bites.Summary("the doc"))
		},
			"OpenAPI /openapi.json: an option that describes an operation (Summary, Description, OperationID, Tag, Deprecated, Undocumented) is not an option of a route the app registers for itself, which is not in the API document and has no Input: it takes Use and UseEach", false},
		{"an empty Summary", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Summary(" ")) },
			"GET /x: Summary is empty", false},
		{"an empty Description", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Description("")) },
			"GET /x: Description is empty", false},
		{"a Summary on an Undocumented route", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Summary("s"), bites.Undocumented()) },
			"GET /x: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"an OperationID on an Undocumented route", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.OperationID("x"), bites.Undocumented())
		},
			"GET /x: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"an OperationID a client generator cannot name a method by", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.OperationID("list users")) },
			`GET /x: OperationID "list users" is not an operationId a client generator can name a method by: start with a letter and use letters, digits, '_', '.' and '-'`, false},
		{"two OperationIDs a client generator makes one method of", func(a *bites.App) {
			a.Public().Get(atFirst("/a"), ok[Empty], bites.OperationID("listUsers"))
			a.Public().Get(at("/b"), ok[Empty], bites.OperationID("list_users"))
		},
			`GET /b: OperationID "list_users" names the same method of a generated client as the operationId "listUsers" of the route registered at refusal_test.go:%[2]d (given with OperationID): give each operation its own` + "\n\tregistered at refusal_test.go:%[1]d", true},
		{"two routes whose method and path make one operationId", func(a *bites.App) {
			a.Public().Get(atFirst("/x"), ok[Empty])
			a.Public().Get(at("/x/{$}"), ok[Empty])
		},
			`GET /x/{$}: the operationId made from the method and path, "getX", names the same method of a generated client as the operationId "getX" of the route registered at refusal_test.go:%[2]d (made from its method and path): give this route its own with OperationID` + "\n\tregistered at refusal_test.go:%[1]d", true},
		{"a Tag with no name", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Tag()) },
			"GET /x: Tag is given no name", false},
		{"a Tag with an empty name", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Tag("a", "")) },
			"GET /x: Tag is given an empty name", false},
		{"two paths that differ only in their wildcard names", func(a *bites.App) {
			a.Public().Get(atFirst("/u/{id}"), ok[GetUser])
			a.Public().Post(at("/u/{uid}"), ok[GetUser])
		},
			"POST /u/{uid}: the API document would hold /u/{uid} and /u/{id} as two paths, but OpenAPI treats paths that differ only in the names of their wildcards as one: use the same wildcard names in both (the other is registered at refusal_test.go:%[2]d)\n\tregistered at refusal_test.go:%[1]d", true},
		{"OpenAPI called twice", func(a *bites.App) {
			a.Public().OpenAPI(atFirst("/d"), bites.Info{Title: "t", Version: "1"})
			a.Public().OpenAPI(at("/e"), bites.Info{Title: "t", Version: "1"})
		},
			"OpenAPI /e: the document is already served at /d (registered at refusal_test.go:%[2]d)\n\tregistered at refusal_test.go:%[1]d", true},
		{"OpenAPI at a path with no slash", func(a *bites.App) { here(); a.Public().OpenAPI("d", bites.Info{Title: "t", Version: "1"}) },
			"OpenAPI d: the path must start with a slash and have no wildcard, query or fragment", false},
		{"OpenAPI with no title", func(a *bites.App) { here(); a.Public().OpenAPI("/d", bites.Info{Version: "1"}) },
			"OpenAPI /d: Info.Title is empty: OpenAPI requires a title", false},
		{"OpenAPI with no version", func(a *bites.App) { here(); a.Public().OpenAPI("/d", bites.Info{Title: "t"}) },
			"OpenAPI /d: Info.Version is empty: OpenAPI requires the version of the API (not of OpenAPI)", false},
		{"OpenAPIInfo with no title", func(a *bites.App) { here(); a.OpenAPIInfo(bites.Info{Version: "1"}) },
			"app: OpenAPIInfo: Info.Title is empty: OpenAPI requires a title", false},
		{"OpenAPIInfo with no version", func(a *bites.App) { here(); a.OpenAPIInfo(bites.Info{Title: "t"}) },
			"app: OpenAPIInfo: Info.Version is empty: OpenAPI requires the version of the API (not of OpenAPI)", false},
		{"OpenAPIInfo with a server URL that ends with a slash", func(a *bites.App) {
			a.OpenAPIInfo(at(bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "/api/"}}}))
		},
			`app: OpenAPIInfo: Info.Servers[0].URL "/api/" ends with a slash, and every path of the document begins with one, so a client would ask for //...: drop the trailing slash`, false},
		{"OpenAPIInfo called twice", func(a *bites.App) {
			a.OpenAPIInfo(atFirst(bites.Info{Title: "t", Version: "1"}))
			a.OpenAPIInfo(at(bites.Info{Title: "t", Version: "1"}))
		},
			"app: OpenAPIInfo: the document has its Info already (given at refusal_test.go:%[2]d): call app.OpenAPIInfo once\n\tregistered at refusal_test.go:%[1]d", true},
		{"OpenAPIInfo and then OpenAPI", func(a *bites.App) {
			a.OpenAPIInfo(atFirst(bites.Info{Title: "t", Version: "1"}))
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1"})
		},
			"OpenAPI /d: the document has its Info from app.OpenAPIInfo (at refusal_test.go:%[2]d) already, and r.OpenAPI gives it one too: keep one. Delete the OpenAPIInfo call to serve the document here, or delete this call if no route should serve it\n\tregistered at refusal_test.go:%[1]d", true},
		{"OpenAPI and then OpenAPIInfo", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1"})
			a.OpenAPIInfo(atFirst(bites.Info{Title: "t", Version: "1"}))
		},
			"OpenAPI /d: the document has its Info from app.OpenAPIInfo (at refusal_test.go:%[2]d) already, and r.OpenAPI gives it one too: keep one. Delete the OpenAPIInfo call to serve the document here, or delete this call if no route should serve it\n\tregistered at refusal_test.go:%[1]d", true},
		{"OpenAPIInfo after Check", func(a *bites.App) {
			_ = a.Check()
			here()
			a.OpenAPIInfo(bites.Info{Title: "t", Version: "1"})
		},
			"app: OpenAPIInfo is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New", false},
		{"OpenAPIInfo on a zero App", func(*bites.App) { here(); new(bites.App).OpenAPIInfo(bites.Info{Title: "t", Version: "1"}) },
			"app: OpenAPIInfo: the App was not made by bites.New: make the App with bites.New(bites.Options{})", false},
		{"a schema namer of OpenAPIInfo that gives two types one name", func(a *bites.App) {
			a.OpenAPIInfo(at(bites.Info{Title: "t", Version: "1", SchemaName: func(_, _ string) string { return "Same" }}))
			a.Public().Get("/a", outOf[docAdmin])
			a.Public().Get("/b", outOf[docMsg])
		},
			`app: OpenAPIInfo: the API document cannot be built: openapi: the schema namer gave github.com/nevindra/bites_test.docAdmin and github.com/nevindra/bites_test.docMsg the same name "Same", but each component needs its own`, false},
		{"OpenAPI with a server of no URL", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{Description: "production"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "" is empty: give the URL the API is served at, such as https://api.example.com or /api`, false},
		{"OpenAPI with a server URL that ends with a slash", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://api.example.com/"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://api.example.com/" ends with a slash, and every path of the document begins with one, so a client would ask for //...: drop the trailing slash`, false},
		{"OpenAPI with a server URL of the root path", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "/"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "/" is "/", which OpenAPI reads when servers is absent: leave Servers out`, false},
		{"OpenAPI with a server variable", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://{region}.example.com"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://{region}.example.com" has a server variable, which is not supported: write the URL in full`, false},
		{"OpenAPI with a server URL with a query", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://api.example.com?v=1"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://api.example.com?v=1" has a query or a fragment: a server URL is scheme://host[:port][/path] or /path`, false},
		{"OpenAPI with a server URL that is not http or https", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "api.example.com/v1"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "api.example.com/v1" is neither an http or https URL nor a path that starts with a slash`, false},
		{"OpenAPI with a server URL with a userinfo", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "https://ada:pw@api.example.com"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "https://ada:pw@api.example.com" has a host that is not a host name, an IPv4 address or a bracketed IPv6 address with an optional port (a userinfo or a space is refused)`, false},
		{"OpenAPI with a server path that climbs out", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "/api/../admin"}}})
		},
			`OpenAPI /d: Info.Servers[0].URL "/api/../admin" has a path that is not an absolute path of RFC 3986 path characters with no empty, "." or ".." segment`, false},
		{"OpenAPI with a server URL given twice", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", Servers: []bites.Server{{URL: "/api"}, {URL: "/api", Description: "again"}}})
		},
			`OpenAPI /d: Info.Servers[1].URL "/api" is given twice (also Servers[0])`, false},
		{"a schema namer that gives two types one name", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", SchemaName: func(_, _ string) string { return "Same" }})
			a.Public().Get("/a", outOf[docAdmin])
			a.Public().Get("/b", outOf[docMsg])
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: the schema namer gave github.com/nevindra/bites_test.docAdmin and github.com/nevindra/bites_test.docMsg the same name "Same", but each component needs its own`, false},
		{"a schema namer name with a character a component name cannot have", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", SchemaName: func(_, _ string) string { return "Commitment List" }})
			a.Public().Get("/a", outOf[docAdmin])
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: the schema namer named github.com/nevindra/bites_test.docAdmin "Commitment List", but a component name may use only A-Z a-z 0-9 . - and _`, false},
		{"a schema namer name that another type has by default", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1", SchemaName: func(_, n string) string {
				if n == "docAdmin" {
					return "docMsg"
				}
				return ""
			}})
			a.Public().Get("/a", outOf[docAdmin])
			a.Public().Get("/b", outOf[docMsg])
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: the schema namer named github.com/nevindra/bites_test.docAdmin "docMsg", which is the name github.com/nevindra/bites_test.docMsg has without it: name both or neither`, false},
		{"two types the document cannot name apart", func(a *bites.App) {
			a.Public().OpenAPI(at("/d"), bites.Info{Title: "t", Version: "1"})
			registerTwins(a)
			bites.StartForTest(a)
		},
			`OpenAPI /d: the API document cannot be built: openapi: two different types are both named github.com.nevindra.bites_test.Twin in package "github.com/nevindra/bites_test", so they cannot get distinct component names; give one of them another name`, false},
	})
}

func TestTwoTypesGivenOneSchemaNameAreRefusedByCheckAndNotWhenTheAppStarts(t *testing.T) {
	a := bites.New(bites.Options{Clock: bitetest.NewClock()})
	a.Public().OpenAPI("/d", bites.Info{Title: "t", Version: "1", SchemaName: func(_, _ string) string { return "Same" }})
	a.Public().Get("/a", outOf[docAdmin])
	a.Public().Get("/b", outOf[docMsg])
	err := a.Check()
	if err == nil || !strings.Contains(err.Error(), `OpenAPI /d: the API document cannot be built`) {
		t.Fatalf("Check returned %v, want the refusal of the document", err)
	}
}

// The rows of the refusal table of ADR 0007 for the Components given to Manage, Workers, Every and
// Cron. The harness
// (here, at, the runner and the shared fixtures) is refusal_test.go.

func TestEveryMistakeInAServiceOrATaskIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_test.go", []refusal{
		{"a Service with no name is refused", func(a *bites.App) { here(); a.Manage(bites.Service{Stop: svcNoop}) },
			"app: Manage: argument 1 is a Service with no usable name: set Name, the word the log and the errors call it by, with no space, quote or control character", false},
		{"a Service whose name has a space is refused", func(a *bites.App) { here(); a.Manage(bites.Service{Name: "order db", Stop: svcNoop}) },
			"app: Manage: argument 1 is a Service with no usable name: set Name, the word the log and the errors call it by, with no space, quote or control character", false},
		{"a Service whose name has a quote is refused", func(a *bites.App) { here(); a.Manage(bites.Service{Name: `a"b`, Stop: svcNoop}) },
			"app: Manage: argument 1 is a Service with no usable name: set Name, the word the log and the errors call it by, with no space, quote or control character", false},
		{"a Service with no function is refused", func(a *bites.App) { here(); a.Manage(bites.Service{Name: "queue"}) },
			`app: Manage: argument 1 is a Service "queue" with no Start, BeforeShutdown, Drain or Stop: a service with nothing to run is a mistake; set at least one of them`, false},
		{"a Service registered twice is refused naming both places", func(a *bites.App) {
			a.Manage(atFirst(bites.Service{Name: "queue", Stop: svcNoop}))
			a.Manage(at(bites.Service{Name: "queue", Stop: svcNoop}))
		},
			`app: Manage: "queue" is given twice, first at refusal_test.go:%[2]d: a name is one Component; give the second its own name` + "\n\tregistered at refusal_test.go:%[1]d", true},
		{"a Component given to Manage after Check is refused", func(a *bites.App) {
			a.Check()
			here()
			a.Manage(bites.Service{Name: "queue", Stop: svcNoop})
		},
			"app: Manage is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New", false},
		{"a nil Component is refused", func(a *bites.App) { here(); a.Manage(nil) },
			"app: Manage: argument 1 is nil: give the value whose life the app manages", false},
		{"a zero Task is refused", func(a *bites.App) { here(); a.Manage(job.Task{}) },
			"app: Manage: argument 1 is the zero Task: make one with job.Every, job.Cron or job.Worker", false},
		{"a nil pointer to a Component is refused", func(a *bites.App) { here(); a.Manage((*bites.Service)(nil)) },
			"app: Manage: argument 1 is a nil *bites.Service: give the value whose life the app manages", false},
		{"a Component with no method of a lifetime is refused naming them", func(a *bites.App) { here(); a.Manage(nameOnly("n")) },
			"app: Manage: argument 1 is a bites_test.nameOnly, which has a ComponentName and none of the methods a lifetime has: add Run(ctx) error, Check(ctx) error, Ready() bool, Migrate(ctx, ...migrate.Set) error, Migrations() migrate.Set or Close() error", false},
		{"a Component with an empty name is refused", func(a *bites.App) { here(); a.Manage(nameOnly("")) },
			"app: Manage: argument 1 is a bites_test.nameOnly whose ComponentName is empty: return the word the log and the errors call it by", false},
		{"a second Migrator is refused naming both", func(a *bites.App) {
			a.Manage(atFirst(migratorA{}))
			a.Manage(at(migratorB{}))
		},
			"app: Manage: b is a second Migrator (the first is a, given at refusal_test.go:%[2]d): an app runs its migrations through one; give one\n\tregistered at refusal_test.go:%[1]d", true},
		{"migrations with no Migrator are refused", func(a *bites.App) { here(); a.Manage(sourceOnly{}) },
			"app: Manage: src brings migrations, but no Component is a Migrator to run them: give Manage the database pool that runs them", false},
		{"a store on a second database that was not given to Manage is refused naming it", func(a *bites.App) {
			here()
			a.Manage(migratorA{}, targeted{to: migratorB{}})
		},
			"app: Manage: targeted keeps its tables in the database of b, which was not given to app.Manage, so its migrations would not run there and the first request that uses it fails on a missing table: give Manage that database too, as app.Manage(db, pool.Secondary(), store) with pool the one the store was made on", false},
		{"a negative ComponentTimeout is refused", func(*bites.App) { here(); bites.New(bites.Options{ComponentTimeout: -time.Second}) },
			"Options.ComponentTimeout: -1s is not a time to wait: give a positive duration, or zero for 30s", false},
		{"a Worker with no name is refused", func(*bites.App) { here(); job.Worker("", svcNoop) },
			`job.Worker: the name is empty or has a space, a quote or a control character: give the word the log and the errors call this worker by, such as "mail-sender"`, false},
		{"a Worker whose name has a space is refused", func(*bites.App) { here(); job.Worker("mail sender", svcNoop) },
			`job.Worker: the name is empty or has a space, a quote or a control character: give the word the log and the errors call this worker by, such as "mail-sender"`, false},
		{"a Worker with a nil run is refused", func(*bites.App) { here(); job.Worker("mail", nil) },
			`job.Worker("mail"): run is nil: give the function the worker runs until its ctx is cancelled`, false},
		{"an Every with no name is refused", func(*bites.App) { here(); job.Every("", time.Minute, svcNoop) },
			`job.Every: the name is empty or has a space, a quote or a control character: give the word the log and the errors call this job by, such as "purge-deleted"`, false},
		{"an Every with a nil fn is refused", func(*bites.App) { here(); job.Every("purge", time.Minute, nil) },
			`job.Every("purge"): fn is nil: give the function called once every interval`, false},
		{"an Every with an interval of zero is refused", func(*bites.App) { here(); job.Every("purge", 0, svcNoop) },
			`job.Every("purge"): the interval 0 is not a time between calls: give a positive duration, such as time.Minute`, false},
		{"an Every with a negative interval is refused", func(*bites.App) { here(); job.Every("purge", -time.Second, svcNoop) },
			`job.Every("purge"): the interval -1s is not a time between calls: give a positive duration, such as time.Minute`, false},
		{"an Every given two options values is refused", func(*bites.App) {
			here()
			job.Every("purge", time.Minute, svcNoop, job.EveryOptions{}, job.EveryOptions{AtStart: true})
		},
			`job.Every("purge"): 2 options values were given; give one EveryOptions`, false},
		{"a Cron with no name is refused", func(*bites.App) { here(); job.Cron("", "CRON_TZ=UTC @daily", svcNoop) },
			`job.Cron: the name is empty or has a space, a quote or a control character: give the word the log and the errors call this job by, such as "nightly-report"`, false},
		{"a Cron with a nil fn is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC @daily", nil) },
			`job.Cron("report"): fn is nil: give the function called at each time of the schedule`, false},
		{"a Cron whose spec names no time zone is refused showing the spec with one", func(*bites.App) { here(); job.Cron("report", "30 2 * * *", svcNoop) },
			`job.Cron("report"): spec "30 2 * * *" is not a schedule: it names no time zone: start it with one, such as "CRON_TZ=Asia/Jakarta 30 2 * * *" or "CRON_TZ=UTC 30 2 * * *"; a zone is never assumed, because the machine's own is a different schedule on another machine`, false},
		{"a Cron in Local is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=Local @daily", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=Local @daily" is not a schedule: the time zone is Local, the machine's own: two machines of one app would run the job at different times; name the place, such as "CRON_TZ=Asia/Jakarta @daily", or UTC`, false},
		{"a Cron with an empty time zone is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ= @daily", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ= @daily" is not a schedule: the time zone after CRON_TZ= is empty: name a place, such as "CRON_TZ=Asia/Jakarta @daily", or UTC`, false},
		{"a Cron with a time zone that does not load is refused naming zoneinfo", func(*bites.App) { here(); job.Cron("report", "TZ=Mars/Olympus @daily", svcNoop) },
			`job.Cron("report"): spec "TZ=Mars/Olympus @daily" is not a schedule: the time zone "Mars/Olympus" cannot be loaded (unknown time zone Mars/Olympus): check its spelling against the IANA names, such as Asia/Jakarta; if it is spelled right the machine has no zoneinfo, so import _ "time/tzdata" in the main package or build with -tags timetzdata`, false},
		{"a Cron with an empty spec is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC" is not a schedule: the spec is empty: give five fields (minute hour day-of-month month day-of-week) such as "30 2 * * *", or a shortcut such as "@daily"`, false},
		{"a Cron with four fields is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 9 * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 9 * *" is not a schedule: it has 4 fields, want 5 (minute hour day-of-month month day-of-week)`, false},
		{"a Cron with a seconds field is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 0 9 * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 0 9 * * *" is not a schedule: it has 6 fields, want 5 (minute hour day-of-month month day-of-week): a sixth field for seconds is not supported, the smallest step is a minute; use job.Every for a shorter interval`, false},
		{"a Cron with an hour out of range is refused naming the field", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 25 * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 25 * * *" is not a schedule: hour "25": 25 is outside 0-23`, false},
		{"a Cron with a step of zero is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC */0 * * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC */0 * * * *" is not a schedule: minute "*/0": the step: a step of 0 does nothing: give 1 or more`, false},
		{"a Cron with a step larger than its field is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC */90 * * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC */90 * * * *" is not a schedule: minute "*/90": the step: 90 is larger than the field 0-59, so it would name only the first value: give 60 or less, or list the values; a longer interval is job.Every`, false},
		{"a Cron with a month name as a step is refused saying a step is a number", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 9 1 */feb *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 9 1 */feb *" is not a schedule: month "*/feb": the step: "feb" is not a number: a step is a count, not a name: write a number from 1 to 12 after the slash, such as */2`, false},
		{"a Cron with a step on a single number is refused with the range to write", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 5/15 * * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 5/15 * * * *" is not a schedule: minute "5/15": a step needs a range or *: write 5-59/15`, false},
		{"a Cron with a range that runs backwards is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 22-2 * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 22-2 * * *" is not a schedule: hour "22-2": the range 22-2 runs backwards: write it as two ranges, such as 22-23,0-2`, false},
		{"a Cron with a month that is not a name is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 0 1 july *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 0 1 july *" is not a schedule: month "july": "july" is not a number or a three-letter name such as "feb"`, false},
		{"a Cron with ? is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 0 ? * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 0 ? * *" is not a schedule: day of month "?": ? is not supported: write * for any value`, false},
		{"a Cron with L is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 0 L * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 0 L * *" is not a schedule: day of month "L": "L" is not supported: the last day, the nearest weekday and the nth weekday are not part of the syntax`, false},
		{"a Cron with @every is refused pointing at Every", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC @every 5m", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC @every 5m" is not a schedule: @every is not a cron spec: an interval is job.Every(name, interval, fn), which has no clock time to line up and so cannot share one run between instances`, false},
		{"a Cron with @reboot is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC @reboot", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC @reboot" is not a schedule: @reboot is not supported: a job at start is job.EveryOptions{AtStart: true} on job.Every, or a job.Worker`, false},
		{"a Cron with an unknown shortcut is refused listing the shortcuts", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC @fortnightly", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC @fortnightly" is not a schedule: "@fortnightly" is not a shortcut: the shortcuts are @yearly, @annually, @monthly, @weekly, @daily, @midnight and @hourly, each alone`, false},
		{"a Cron that never matches a date is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 0 31 2 *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 0 31 2 *" is not a schedule: it never matches a date: day 31 is not in month 2, so no day of any year qualifies; check the day-of-month and month fields`, false},
	})
}

// nameOnly is a Component that has no method of a lifetime.
type nameOnly string

func (n nameOnly) ComponentName() string { return string(n) }

// migratorA and migratorB are two Components that run migrations; sourceOnly brings some.
type (
	migratorA  struct{}
	migratorB  struct{}
	sourceOnly struct{}
	targeted   struct{ to bites.Migrator }
)

func (migratorA) ComponentName() string                         { return "a" }
func (migratorA) Migrate(context.Context, ...migrate.Set) error { return nil }
func (migratorB) ComponentName() string                         { return "b" }
func (migratorB) Migrate(context.Context, ...migrate.Set) error { return nil }
func (sourceOnly) ComponentName() string                        { return "src" }
func (sourceOnly) Migrations() migrate.Set                      { return migrate.Set{Name: "src"} }
func (targeted) ComponentName() string                          { return "targeted" }
func (targeted) Migrations() migrate.Set                        { return migrate.Set{Name: "targeted"} }
func (t targeted) MigrationTarget() bites.Migrator              { return t.to }

// The rows of the refusal table of ADR 0007 for bites/limit and bites/idempotency. The harness
// (here, at, the runner and the shared fixtures) is refusal_test.go.

// refusalIdempotencyStore is an idempotency.Store for the rows that are refused before it is used.
type refusalIdempotencyStore struct{ idempotency.Store }

func TestEveryMistakeInALimitOrIdempotencyIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_test.go", []refusal{
		{"limit.NewConcurrency with no Limit is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports"}))
		},
			"limit.NewConcurrency: Limit is 0: give the most requests that may run at once, at least 1", false},
		{"limit.NewConcurrency with a negative Limit is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: -3}))
		},
			"limit.NewConcurrency: Limit is -3: give the most requests that may run at once, at least 1", false},
		{"limit.NewConcurrency with a Backlog and no Limit is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Backlog: 10}))
		},
			"limit.NewConcurrency: Backlog or MaxWait is given with no Limit: they only bound the requests waiting for a slot, so give Limit, the most requests that run at once, at least 1", false},
		{"limit.NewConcurrency with a MaxWait and no Limit is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", MaxWait: time.Second}))
		},
			"limit.NewConcurrency: Backlog or MaxWait is given with no Limit: they only bound the requests waiting for a slot, so give Limit, the most requests that run at once, at least 1", false},
		{"limit.NewConcurrency with a Limit too large to count is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: 1 << 31}))
		},
			"limit.NewConcurrency: Limit is 2147483648 and Backlog is 0: the limiter counts requests in 32 bits, so give each at most 1073741824", false},
		{"limit.NewConcurrency with a negative Backlog is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: 4, Backlog: -1}))
		},
			"limit.NewConcurrency: Backlog is -1, which is not a bound: give zero for Limit, or the most requests that may wait, or NoBacklog to refuse at once", false},
		{"limit.NewConcurrency with a negative MaxWait is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: 4, MaxWait: -time.Second}))
		},
			"limit.NewConcurrency: MaxWait is -1s, which is not a wait: give zero for one second, or how long a request may wait for a slot", false},
		{"limit.NewConcurrency with NoBacklog and a Backlog is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: 4, NoBacklog: true, Backlog: 2}))
		},
			"limit.NewConcurrency: NoBacklog is given with Backlog or MaxWait: NoBacklog refuses a request at once when Limit are running, so nothing waits, and drop one of the two", false},
		{"limit.NewConcurrency with NoBacklog and a MaxWait is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: 4, NoBacklog: true, MaxWait: time.Second}))
		},
			"limit.NewConcurrency: NoBacklog is given with Backlog or MaxWait: NoBacklog refuses a request at once when Limit are running, so nothing waits, and drop one of the two", false},
		{"limit.NewConcurrency with no Name is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Limit: 4}))
		},
			`limit.NewConcurrency: Name "" is not a name: give the limiter a short name such as "reports", at most 32 letters, digits, '-' or '_', for the 503, the log and Stats to name it by`, false},
		{"limit.NewConcurrency with a Name that is not a token is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "big reports", Limit: 4}))
		},
			`limit.NewConcurrency: Name "big reports" is not a name: give the limiter a short name such as "reports", at most 32 letters, digits, '-' or '_', for the 503, the log and Stats to name it by`, false},
		{"limit.NewRate with no limit is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Period: time.Minute}))
		},
			"limit.NewRate: Limit is 0: give the number of requests a key may make in a Period, at least 1", false},
		{"limit.NewRate with a period that is not whole seconds is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: 1500 * time.Millisecond}))
		},
			"limit.NewRate: Period is 1.5s, which is not a whole number of seconds: the RateLimit headers count in seconds, so give time.Second or more in whole seconds", false},
		{"limit.NewRate with no period is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10}))
		},
			"limit.NewRate: Period is 0s, which is not a whole number of seconds: the RateLimit headers count in seconds, so give time.Second or more in whole seconds", false},
		{"limit.NewRate with a negative burst is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: time.Minute, Burst: -1}))
		},
			"limit.NewRate: Burst is -1: give zero for Limit, or the most requests a key may make at once", false},
		{"limit.NewRate with a negative MaxKeys is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: time.Minute, MaxKeys: -1}))
		},
			"limit.NewRate: MaxKeys is -1, which is not a bound: give zero for 100,000, or a positive number", false},
		{"limit.NewRate with MaxKeys and a Store is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: time.Minute, MaxKeys: 10, Store: nopRateStore{}}))
		},
			"limit.NewRate: MaxKeys is given with a Store: MaxKeys bounds the in-memory store, which a Store replaces, so bound the Store's own memory instead", false},
		{"limit.NewRate with a Store and no OnStoreError is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: time.Minute, Store: nopRateStore{}}))
		},
			"limit.NewRate: Store is given with no OnStoreError: say what the limit does while the store is down, limit.FailClosed to answer every request it covers with a 500, or limit.FailOpen to let them through with a Warn in the log", false},
		{"limit.NewRate with an OnStoreError and no Store is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: time.Minute, OnStoreError: limit.FailOpen}))
		},
			"limit.NewRate: OnStoreError is given with no Store: it says what a failing Store does, and the in-memory store cannot fail, so remove it or give the Store", false},
		{"limit.NewRate with a name that is not a token is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: `per "user"`, Limit: 10, Period: time.Minute}))
		},
			`limit.NewRate: Name "per \"user\"" is not a name: give the limit a short name such as "login", at most 16 letters, digits, '-' or '_', for its RateLimit headers and the Store to name it by`, false},
		{"limit.NewRate with no Name is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Limit: 10, Period: time.Minute}))
		},
			`limit.NewRate: Name "" is not a name: give the limit a short name such as "login", at most 16 letters, digits, '-' or '_', for its RateLimit headers and the Store to name it by`, false},
		{"two limit.Rates of one Name, one on the app and one on a route, are refused naming both places", func(a *bites.App) {
			a.Use(atFirst(limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute})))
			a.Public().Post("/sign-in", ok[Empty], bites.Use(at(limit.NewRate(limit.RateOptions{Name: "login", Limit: 1, Period: time.Minute}))))
		}, `POST /sign-in: limit.Rate "login" is given here and another limit.Rate named "login" at refusal_test.go:%[2]d: a Store keeps a limit's buckets under its Name and the RateLimit headers name it, so the two would share buckets and headers; give each its own Name, or give the one limiter to both scopes to share one limit` + "\n\tregistered at refusal_test.go:%[1]d", true},
		{"two limit.Concurrency of one Name on two routes are refused naming both places", func(a *bites.App) {
			a.Public().Get("/a", ok[Empty], bites.Use(atFirst(limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 1}))))
			a.Public().Get("/b", ok[Empty], bites.Use(at(limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 1}))))
		}, `GET /b: limit.Concurrency "reports" is given here and another limit.Concurrency named "reports" at refusal_test.go:%[2]d: the 503, the log and Stats name a limit by its Name, so the two could not be told apart; give each its own Name, or give the one limiter to both scopes to share one limit` + "\n\tregistered at refusal_test.go:%[1]d", true},
		{"limit.NewRate with more than a request a nanosecond is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 2_000_000_000, Period: time.Second}))
		},
			"limit.NewRate: Limit 2000000000 in a Period of 1s is more than one request a nanosecond", false},
		{"idempotency.New with a header that is not a token is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{Header: "Idem key"}))
		},
			`idempotency.New: Header "Idem key" is not an HTTP header name: give a token such as "Idempotency-Key"`, false},
		{"idempotency.New with a negative MaxKeyLength is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxKeyLength: -1}))
		},
			"idempotency.New: MaxKeyLength is -1: give zero for 255, or a length from 1 to 1024", false},
		{"idempotency.New with a MaxKeyLength over 1024 is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxKeyLength: 2000}))
		},
			"idempotency.New: MaxKeyLength is 2000: give zero for 255, or a length from 1 to 1024", false},
		{"idempotency.New with a TTL under a second is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{TTL: 500 * time.Millisecond}))
		},
			"idempotency.New: TTL is 500ms: give zero for 24 hours, or how long an answer is kept, at least a second", false},
		{"idempotency.New with an InFlight over the TTL is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{TTL: time.Hour, InFlight: 2 * time.Hour}))
		},
			"idempotency.New: InFlight is 2h0m0s: give zero for a minute, or how long a claim holds while the handler runs, from a second to the TTL of 1h0m0s", false},
		{"idempotency.New with a negative MaxAnswer is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxAnswer: -1}))
		},
			"idempotency.New: MaxAnswer is -1, which is not a size: give zero for 64 KiB, or the largest answer kept in bytes, headers and body", false},
		{"idempotency.New with a negative MaxKeys is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxKeys: -1}))
		},
			"idempotency.New: MaxKeys is -1, which is not a bound: give zero for 10,000, or a positive number", false},
		{"idempotency.New with a negative MaxBytes is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxBytes: -1}))
		},
			"idempotency.New: MaxBytes is -1, which is not a bound: give zero for 16 MiB, or a positive number of bytes", false},
		{"idempotency.New with MaxKeys and a Store is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxKeys: 10, Store: refusalIdempotencyStore{}}))
		},
			"idempotency.New: MaxKeys or MaxBytes is given with a Store: they bound the in-memory store, which a Store replaces, so bound the Store's own memory instead", false},
		{"idempotency.New with a MaxBytes under twice MaxAnswer is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxAnswer: 100, MaxBytes: 150}))
		},
			"idempotency.New: MaxBytes is 150, under twice MaxAnswer of 100: the store must hold at least two of the largest answers, so give a larger MaxBytes or a smaller MaxAnswer", false},
		{"idempotency.New with a MaxBytes too small to keep one answer is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxAnswer: 100, MaxBytes: 403}))
		},
			"idempotency.New: MaxBytes is 403, too small to keep one answer of MaxAnswer (100) beside its key: give at least 404", false},
		{"idempotency with Required on a GET route is refused", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[struct{}], bites.Use(idempotency.New(idempotency.Options{Required: true})))
		},
			"GET /x: idempotency.Options.Required is set on a GET route, which needs no key: only POST and PATCH are claimed and every other method passes through, so Required does nothing here: take idempotency off this route, or put it on the POST or PATCH route that needs the key", false},
		{"idempotency on a route that may run longer than its InFlight is refused", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[struct{}], bites.Timeout(10*time.Minute), bites.Use(idempotency.New(idempotency.Options{})))
		},
			"POST /x: idempotency is on a route that may run for 10m0s, longer than its InFlight of 1m0s: the claim lapses while the handler still runs, so a request sent again runs the work a second time beside it: raise idempotency.Options.InFlight (and TTL, which bounds it) to at least 10m0s, or lower the route's bites.Timeout (without one, Limits.HandlerTimeout and, for a route with a body, its BodyTimeout)", false},
		{"idempotency given to the app is refused", func(a *bites.App) { here(); a.Use(idempotency.New(idempotency.Options{})) },
			"app: Use: middleware 1 is idempotency, declared NotOnApp (it keeps an answer for each route and reads the body with the route's limits, so on the app it has no route to do either): give it to a group or a route with Use", false},
		{"idempotency on a route that returns a stream is refused", func(a *bites.App) {
			here()
			a.Public().Post("/x", streamOut, bites.Use(idempotency.New(idempotency.Options{})))
		},
			"POST /x: idempotency is on a route that returns a File or a stream, whose body is written after the middleware has returned, so there is no answer to keep: take idempotency off this route, or return the answer whole", false},
		{"idempotency on a route that reads an Upload is refused", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[struct{ Body bites.Upload }], bites.MaxBody(1<<20), bites.Use(idempotency.New(idempotency.Options{})))
		},
			"POST /x: idempotency is on a route whose body is an Upload, a multipart form or a BodyReader, which is read part by part and cannot be compared whole: take idempotency off this route, or have the client create the resource with a JSON request and send the file to it", false},
		{"idempotency with no Scope on a POST behind an API key policy is refused", func(a *bites.App) {
			here()
			a.Require(bites.APIKey("X-API-Key", bites.NewSecret("k"))).Post("/x", ok[struct{}], bites.Use(idempotency.New(idempotency.Options{})))
		},
			"POST /x: idempotency is on a route that reads a credential from the header X-API-Key, which the default scope (the Authorization and Cookie headers) does not cover, so callers with different credentials would share their Idempotency-Key keys and one could be answered with another's answer: give this route an idempotency.New whose Options.Scope returns what names the caller, such as func(req bites.Request) string { return req.Header(\"X-API-Key\") }, which is hashed and never stored", false},
		{"idempotency with no Scope on a PATCH where an API key is one alternative of AnyOf is refused", func(a *bites.App) {
			here()
			a.Require(bites.AnyOf(bites.BearerToken(bites.NewSecret("t")), bites.APIKey("X-Partner", bites.NewSecret("k")))).Patch("/x", ok[struct{}], bites.Use(idempotency.New(idempotency.Options{})))
		},
			"PATCH /x: idempotency is on a route that reads a credential from the header X-Partner, which the default scope (the Authorization and Cookie headers) does not cover, so callers with different credentials would share their Idempotency-Key keys and one could be answered with another's answer: give this route an idempotency.New whose Options.Scope returns what names the caller, such as func(req bites.Request) string { return req.Header(\"X-Partner\") }, which is hashed and never stored", false},
		{"limit.NewRate with a bucket that takes more than ten years to refill is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 1, Period: 365 * 24 * time.Hour, Burst: 11}))
		},
			"limit.NewRate: a Burst of 11 at one request every 8760h0m0s takes more than ten years to refill: give a shorter Period or a smaller Burst", false},
	})
}

// nopRateStore is a limit.Store for the rows that only need one to be given.
type nopRateStore struct{}

func (nopRateStore) Take(context.Context, limit.Take) (limit.Decision, error) {
	return limit.Decision{Allowed: true}, nil
}

func (nopRateStore) Reset(context.Context, string, string) error { return nil }
