package grpcbites_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/grpcbites"
	"github.com/nevindra/bites/seal"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthgrpc "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/test/bufconn"
)

// The refusal table of the module (ADR 0007, ADR 0121): every mistake a call can make panics at
// that call, naming its line, and a policy a Guard cannot evaluate is refused by app.Check, naming
// the line the policy was made on. Each row asserts the whole message.

var line, first int

// here records the line of the call a row's message names: its own line when it shares one with
// the call, the next when gofmt has put it on a line of its own. hereFirst records the earlier of
// two.
func here()      { line = callLine() }
func hereFirst() { first = callLine() }

func callLine() int {
	_, file, n, _ := runtime.Caller(2)
	src, err := os.ReadFile(file)
	if err != nil {
		return n
	}
	if t := strings.TrimSpace(strings.Split(string(src), "\n")[n-1]); t == "here()" || t == "hereFirst()" {
		return n + 1
	}
	return n
}

// halfEcho has test.Echo's Echo and not its Count.
type halfEcho struct{}

func (halfEcho) Echo(context.Context, any) {}

func newServer(a *bites.App) *grpcbites.Server {
	return grpcbites.New(a, grpcbites.Options{Listener: bufconn.Listen(1024)})
}

func TestEveryMistakeIsRefusedWithTheMessageWrittenForIt(t *testing.T) {
	for _, row := range []struct {
		name string
		reg  func(a *bites.App)
		want string // with %d for the line here() marked
	}{
		{"a nil app", func(*bites.App) { here(); grpcbites.New(nil, grpcbites.Options{Addr: ":9090"}) },
			"grpcbites: New: the app is nil: give the *bites.App the server belongs to, as grpcbites.New(app, grpcbites.Options{Addr: \":9090\"})\n\tregistered at refusal_test.go:%d"},
		{"no Addr and no Listener", func(a *bites.App) { here(); grpcbites.New(a, grpcbites.Options{}) },
			"grpcbites: New: Options has no Addr and no Listener: set Addr to the address to listen on, \":9090\"\n\tregistered at refusal_test.go:%d"},
		{"both Addr and Listener", func(a *bites.App) {
			here()
			grpcbites.New(a, grpcbites.Options{Addr: ":9090", Listener: bufconn.Listen(1)})
		}, "grpcbites: New: Options sets both Addr (\":9090\") and Listener: set one\n\tregistered at refusal_test.go:%d"},
		{"a negative limit", func(a *bites.App) {
			here()
			grpcbites.New(a, grpcbites.Options{Addr: ":9090", MaxConcurrentStreams: -1})
		},
			"grpcbites: New: Options.MaxConcurrentStreams is -1: a limit cannot be turned off; leave it 0 for its default (100) or give a positive number\n\tregistered at refusal_test.go:%d"},
		{"a negative timeout", func(a *bites.App) { here(); grpcbites.New(a, grpcbites.Options{Addr: ":9090", ConnectionTimeout: -1}) },
			"grpcbites: New: Options.ConnectionTimeout is -1ns: a limit cannot be turned off; leave it 0 for its default (10s) or give a positive duration\n\tregistered at refusal_test.go:%d"},
		{"a negative MaxSendMsgSize", func(a *bites.App) { here(); grpcbites.New(a, grpcbites.Options{Addr: ":9090", MaxSendMsgSize: -1}) },
			"grpcbites: New: Options.MaxSendMsgSize is -1: a limit cannot be turned off; leave it 0 for its default (4194304) or give a positive number\n\tregistered at refusal_test.go:%d"},
		{"a negative MaxConns", func(a *bites.App) { here(); grpcbites.New(a, grpcbites.Options{Addr: ":9090", MaxConns: -1}) },
			"grpcbites: New: Options.MaxConns is -1: a limit cannot be turned off; leave it 0 for the default (90%% of the file descriptor limit) or give a positive number\n\tregistered at refusal_test.go:%d"},
		{"a negative MaxConnectionIdle", func(a *bites.App) {
			here()
			grpcbites.New(a, grpcbites.Options{Addr: ":9090", MaxConnectionIdle: -1})
		}, "grpcbites: New: Options.MaxConnectionIdle is -1ns: a limit cannot be turned off; leave it 0 for its default (5m0s) or give a positive duration\n\tregistered at refusal_test.go:%d"},
		{"TLS without server certificate", func(a *bites.App) {
			here()
			grpcbites.New(a, grpcbites.Options{Addr: ":9090", TLS: &tls.Config{}})
		}, "grpcbites: New: Options.TLS has no certificate: set Certificates, GetCertificate or GetConfigForClient\n\tregistered at refusal_test.go:%d"},
		{"TLS verifying client certs without ClientCAs", func(a *bites.App) {
			here()
			grpcbites.New(a, grpcbites.Options{Addr: ":9090", TLS: &tls.Config{
				GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, nil },
				ClientAuth:     tls.RequireAndVerifyClientCert,
			}})
		}, "grpcbites: New: Options.TLS verifies client certificates (ClientAuth RequireAndVerifyClientCert) but has no ClientCAs, so crypto/tls would accept any certificate the system's roots trust, which is any public CA's: set ClientCAs to the CAs that issue your clients' certificates\n\tregistered at refusal_test.go:%d"},
		{"TLS with MinVersion below TLS 1.2", func(a *bites.App) {
			here()
			grpcbites.New(a, grpcbites.Options{Addr: ":9090", TLS: &tls.Config{
				GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, nil },
				MinVersion:     tls.VersionTLS11,
			}})
		}, "grpcbites: New: Options.TLS has MinVersion 0x0302, below TLS 1.2: leave MinVersion 0 for TLS 1.2 or set tls.VersionTLS12 or tls.VersionTLS13\n\tregistered at refusal_test.go:%d"},
		{"a limit past what HTTP/2 states", func(a *bites.App) {
			here()
			grpcbites.New(a, grpcbites.Options{Addr: ":9090", MaxHeaderListSize: 1 << 33})
		},
			"grpcbites: New: Options.MaxHeaderListSize is 8589934592, past the most HTTP/2 can state (4294967295)\n\tregistered at refusal_test.go:%d"},
		{"a nil ServiceDesc", func(a *bites.App) { s := newServer(a); here(); s.Public().RegisterService(nil, &echo{}) },
			"grpcbites: RegisterService: the ServiceDesc is nil: give the generated one, &orderpb.Orders_ServiceDesc, or call the generated orderpb.RegisterOrdersServer(registrar, impl)\n\tregistered at refusal_test.go:%d"},
		{"a nil implementation", func(a *bites.App) { s := newServer(a); here(); s.Public().RegisterService(&echoDesc, (*echo)(nil)) },
			"grpcbites: RegisterService(test.Echo): the implementation is nil: give the value whose methods serve the service\n\tregistered at refusal_test.go:%d"},
		{"an implementation without a method of the service", func(a *bites.App) { s := newServer(a); here(); s.Public().RegisterService(&echoDesc, halfEcho{}) },
			"grpcbites: RegisterService(test.Echo): grpcbites_test.halfEcho does not implement grpcbites_test.EchoServer: it has no method Count; embed the generated UnimplementedEchoServer to serve only some methods\n\tregistered at refusal_test.go:%d"},
		{"a service registered twice", func(a *bites.App) {
			s := newServer(a)
			hereFirst()
			s.Public().RegisterService(&echoDesc, &echo{})
			here()
			s.Require(adminOnly).RegisterService(&echoDesc, &echo{})
		}, "grpcbites: RegisterService(test.Echo): the service is already registered (at refusal_test.go:%[2]d): a service is registered once, under one Registrar\n\tregistered at refusal_test.go:%[1]d"},
		{"a zero Policy", func(a *bites.App) { s := newServer(a); here(); s.Require(bites.Policy{}) },
			"Guard: policy 1 is the zero Policy, which checks nothing: make one with bites.Allow, bites.Authenticated, bites.APIKey or bites.BearerToken\n\tregistered at refusal_test.go:%d"},
		{"a nil Server", func(*bites.App) { var s *grpcbites.Server; here(); s.Public() },
			"grpcbites: Public: the Server is nil: make one with grpcbites.New(app, options)\n\tregistered at refusal_test.go:%d"},
		{"a nil Registrar Live", func(*bites.App) { var r *grpcbites.Registrar; here(); r.Live() },
			"grpcbites: Live: the Registrar is nil: get one from srv.Public() or srv.Require(policy)\n\tregistered at refusal_test.go:%d"},
		{"a nil Registrar GetServiceInfo", func(*bites.App) { var r *grpcbites.Registrar; here(); r.GetServiceInfo() },
			"grpcbites: GetServiceInfo: the Registrar is nil: get one from srv.Public() or srv.Require(policy)\n\tregistered at refusal_test.go:%d"},
		{"an invalid Options.Addr", func(a *bites.App) { here(); grpcbites.New(a, grpcbites.Options{Addr: "bad addr"}) },
			"grpcbites: New: Options.Addr \"bad addr\" is not a valid host:port address: give an address like \":9090\" or \"127.0.0.1:9090\"\n\tregistered at refusal_test.go:%d"},
		{"a non-pointer HandlerType", func(a *bites.App) {
			s := newServer(a)
			d := grpc.ServiceDesc{ServiceName: "test.Bad", HandlerType: "not-a-ptr"}
			here()
			s.Public().RegisterService(&d, &echo{})
		}, "grpcbites: RegisterService(test.Bad): desc.HandlerType has type string, which is not a pointer to an interface (such as (*OrdersServer)(nil)): pass a generated grpc.ServiceDesc\n\tregistered at refusal_test.go:%d"},
		{"a pointer to non-interface HandlerType", func(a *bites.App) {
			s := newServer(a)
			d := grpc.ServiceDesc{ServiceName: "test.Bad", HandlerType: (*int)(nil)}
			here()
			s.Public().RegisterService(&d, &echo{})
		}, "grpcbites: RegisterService(test.Bad): desc.HandlerType has type *int, which is not a pointer to an interface (such as (*OrdersServer)(nil)): pass a generated grpc.ServiceDesc\n\tregistered at refusal_test.go:%d"},
		{"RegisterService after app.Check", func(a *bites.App) {
			s := newServer(a)
			reg := s.Public()
			if err := a.Check(); err != nil {
				panic(err)
			}
			here()
			reg.RegisterService(&echoDesc, &echo{})
		}, "grpcbites: RegisterService(test.Echo): called after app.Check: register every service before app.Check, ListenAndServe or Serve\n\tregistered at refusal_test.go:%d"},
		{"Require after app.Check", func(a *bites.App) {
			s := newServer(a)
			if err := a.Check(); err != nil {
				panic(err)
			}
			here()
			s.Require(adminOnly)
		}, "app: Guard is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at refusal_test.go:%d"},
		{"a policy a Guard cannot evaluate, refused by app.Check", func(a *bites.App) {
			s := newServer(a)
			here()
			signed := seal.SignedURL(seal.NewSigner(bites.Key(bytes.Repeat([]byte{7}, 32))))
			s.Require(signed)
			if err := a.Check(); err != nil {
				panic(err)
			}
		}, "Guard: seal.SignedURL (at refusal_test.go:%[1]d) is a SignedURL, which reads the query a Guard's request does not have, so it could never allow one: check the caller with BearerToken, APIKey or a Provider of a credential\n\tregistered at refusal_test.go:%[1]d"},
	} {
		t.Run(row.name, func(t *testing.T) {
			line, first = 0, 0
			a := bites.New()
			a.Provide(userOf)
			got := recovered(func() { row.reg(a) })
			got = strings.ReplaceAll(got, "grpcbites/refusal_test.go:", "refusal_test.go:") // a place is dir/file
			want := row.want
			if !strings.Contains(want, "%d") && !strings.Contains(want, "%[1]d") {
				t.Fatalf("the row's message has no %%d for its line")
			}
			if strings.Contains(want, "%[2]d") {
				want = fmt.Sprintf(want, line, first)
			} else {
				want = fmt.Sprintf(want, line)
			}
			if got != want {
				t.Errorf("\n got  %q\n want %q", got, want)
			}
		})
	}
}

// A service cannot be registered once the server has started: grpc-go would end the process.
func TestRegisteringAfterTheServerStartedPanics(t *testing.T) {
	a := bites.New()
	s := newServer(a)
	reg := s.Public()
	bitetest.New(t, a)
	got := recovered(func() { healthgrpc.RegisterHealthServer(reg, health.NewServer()) })
	if !strings.Contains(got, "called after the server started: register every service before app.Check, ListenAndServe or Serve") {
		t.Fatalf("got %q", got)
	}
}

func recovered(f func()) (msg string) {
	defer func() {
		if v := recover(); v != nil {
			err, ok := v.(error)
			if !ok {
				msg = fmt.Sprintf("non-error panic: %v", v)
				return
			}
			var re *bites.RegistrationError
			if !errors.As(err, &re) {
				msg = fmt.Sprintf("not a *bites.RegistrationError (%T): %s", err, err.Error())
				return
			}
			msg = err.Error()
		}
	}()
	f()
	return ""
}
