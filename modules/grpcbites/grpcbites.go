// Package grpcbites serves gRPC services from a bites app (ADR 0121): grpc-go on a listener of its
// own, run as a Component of the app, with every service registered under the app's policies or
// stated public, as every HTTP route is (ADR 0102).
//
//	srv := grpcbites.New(app, grpcbites.Options{Addr: ":9090"})
//	healthgrpc.RegisterHealthServer(srv.Public(), health.NewServer())
//	orderpb.RegisterOrdersServer(srv.Require(bites.Authenticated[User]()), orders)
//
// A gRPC method's types are the Go types generated from its .proto, the contract between services;
// HTTP routes keep Go types as theirs. The *Server has no RegisterService, so a service that states
// neither a policy nor Public does not compile: register it on the Registrar that Public or Require
// returns, which is a grpc.ServiceRegistrar, so the Register function protoc-gen-go-grpc generates
// takes it.
//
// The policies are those of the app, run through App.Guard: a Policy given to Require is checked
// before each call of each method of the service, with the Providers given to app.Provide, and its
// 401 is codes.Unauthenticated, its 403 codes.PermissionDenied. A handler's error is translated as
// an HTTP route's is answered: a bites.StatusError or HasStatus to the code of its status, located
// field errors (bites.InvalidAt) to codes.InvalidArgument with an errdetails.BadRequest, an error
// that is already a gRPC status as it is, and anything else to codes.Internal with no message, its
// text logged. A panic is recovered, logged with its stack and answered codes.Internal. Each call is
// one log record, "grpc", through the app's logger.
//
// The server drains with the app (ADR 0079): it goes on answering during the ShutdownDelay, then
// stops accepting, sends GOAWAY and lets the calls in flight end beside the drain of the HTTP
// requests, within the same grace. A live stream (Registrar.Live, the health service's Watch, the
// reflection services) is cancelled as that drain starts.
//
// Metrics and spans are not built here: give otelgrpc's stats handler in Options.StatsHandlers.
package grpcbites

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/stats"
)

// The defaults of Options, and grpc-go's own (v1.85.0, server.go and internal/transport/defaults.go)
// that they replace.
const (
	// DefaultMaxConcurrentStreams is the calls one connection may have in flight; grpc-go's is
	// math.MaxUint32, no limit.
	DefaultMaxConcurrentStreams = 100
	// DefaultMaxHeaderListSize is the bytes of a call's metadata, the 8 KiB of bites' request head
	// (Limits.MaxHead); grpc-go's is 16 MiB.
	DefaultMaxHeaderListSize = 8 << 10
	// DefaultMaxRecvMsgSize is the bytes of one message a call receives, grpc-go's own 4 MiB.
	DefaultMaxRecvMsgSize = 4 << 20
	// DefaultMaxSendMsgSize is the bytes of one message a call sends, matching DefaultMaxRecvMsgSize
	// (4 MiB); grpc-go's own is math.MaxInt32.
	DefaultMaxSendMsgSize = 4 << 20
	// DefaultConnectionTimeout is how long a new connection has to finish its handshake, bites'
	// HeadTimeout; grpc-go's is 120 s.
	DefaultConnectionTimeout = 10 * time.Second
	// DefaultKeepaliveMinTime is the shortest interval between a client's keepalive pings that
	// the server accepts; a client that pings more often is sent GOAWAY. It is grpc-go's own.
	DefaultKeepaliveMinTime = 5 * time.Minute
	// DefaultMaxConnectionIdle is how long an idle connection stays open before the server sends
	// GOAWAY and closes it; grpc-go's default is infinity.
	DefaultMaxConnectionIdle = 5 * time.Minute
)

// Options configures a Server. A zero limit is its default, a negative one panics in New: no limit
// can be turned off.
//
// There is no limit on a call's duration, and the app's Limits.HandlerTimeout does not reach a
// gRPC method: a client's deadline is the only one, so set context.WithTimeout in a handler that
// must be bounded.
type Options struct {
	// Addr is the TCP address the server listens on, ":9090". Exactly one of Addr and Listener is
	// set.
	Addr string
	// Listener is a listener the server accepts on instead of Addr: a test's bufconn, a socket the
	// process was handed. The server closes it when it stops.
	Listener net.Listener
	// TLS, when not nil, serves TLS with it, and an mTLS client's verified chains reach the
	// policies as Request.VerifiedChains. Nil serves plain HTTP/2, for a network that encrypts
	// for you (a service mesh).
	TLS *tls.Config
	// MaxConcurrentStreams is the calls one connection may have in flight; 0 is
	// DefaultMaxConcurrentStreams (100).
	MaxConcurrentStreams int
	// MaxHeaderListSize is the bytes of a call's metadata; 0 is DefaultMaxHeaderListSize (8 KiB).
	// It is not read from the app's Limits, which a module cannot see.
	MaxHeaderListSize int
	// MaxRecvMsgSize is the bytes of one message a call receives; 0 is DefaultMaxRecvMsgSize
	// (4 MiB). A larger message is codes.ResourceExhausted.
	MaxRecvMsgSize int
	// MaxSendMsgSize is the bytes of one message a call sends; 0 is DefaultMaxSendMsgSize (4 MiB).
	// A larger message is codes.ResourceExhausted.
	MaxSendMsgSize int
	// MaxConns is the most simultaneous connections the listener accepts; 0 is 90% of the
	// process's file descriptor limit (10000 when unknown), matching bites' Limits.MaxConns.
	MaxConns int
	// ConnectionTimeout is how long a new connection has to finish its handshake; 0 is
	// DefaultConnectionTimeout (10 s).
	ConnectionTimeout time.Duration
	// KeepaliveMinTime is the shortest interval between keepalive pings a client may send; one
	// that pings more often is sent GOAWAY. 0 is DefaultKeepaliveMinTime (5 min).
	KeepaliveMinTime time.Duration
	// MaxConnectionIdle is how long an idle connection stays open before the server sends GOAWAY
	// and closes it; 0 is DefaultMaxConnectionIdle (5 min).
	MaxConnectionIdle time.Duration
	// StatsHandlers are given to grpc-go as grpc.StatsHandler, in order: otelgrpc's server
	// handler records the metrics and spans this module does not. Nil adds none.
	StatsHandlers []stats.Handler
}

// Server is a gRPC server of an app (ADR 0121): New makes it and gives it to app.Manage, so it
// starts after the app has checked its registration and bound its HTTP listener, and drains beside
// the app's drain. Services are registered on the Registrar of Public or Require; the Server has
// no RegisterService of its own.
type Server struct {
	app  *bites.App
	name string
	o    Options
	g    *grpc.Server
	// unaryInt is s.unary, made once so that a call does not allocate the method value.
	unaryInt grpc.UnaryServerInterceptor

	mu       sync.Mutex
	services map[string]*service // by the full service name, "orders.v1.Orders"
	started  bool
	ln       net.Listener
	lnOnce   sync.Once
	life     context.Context // the Component's life: it carries the app's logger and clock
	log      *slog.Logger

	// leaving ends when the drain starts: the context of every live stream is cancelled with it.
	leaving context.Context
	leave   context.CancelFunc

	stopping     atomic.Bool
	drained      atomic.Bool // the Component's Drain ran, so its Stop has nothing left to drain
	gracefulOnce sync.Once
	gracefulDone chan struct{}
	hardStopOnce sync.Once
}

// listenerSeq gives each Server made with Options.Listener (empty Addr) a unique Component name.
var listenerSeq atomic.Uint64

// service is one registered gRPC service: who may call it and where it was registered.
type service struct {
	guard  bites.Guard
	public bool
	live   bool // its streams are cancelled when the drain starts
	where  string
}

// New returns the gRPC server of app with the options o and gives it to app.Manage (ADR 0121): do
// not give it to Manage again. It panics for a nil app, when neither or both of Addr and Listener
// are set, for a negative limit or one past what HTTP/2 can state, and when called after app.Check.
func New(app *bites.App, o Options) *Server {
	where := callerWhere(1)
	if app == nil {
		panic(refusal("New", where, "the app is nil: give the *bites.App the server belongs to, as grpcbites.New(app, grpcbites.Options{Addr: \":9090\"})"))
	}
	if err := o.fill(); err != nil {
		panic(refusal("New", where, "%s", err))
	}
	s := &Server{app: app, o: o, ln: o.Listener, services: map[string]*service{}, gracefulDone: make(chan struct{})}
	s.unaryInt = s.unary
	s.leaving, s.leave = context.WithCancel(context.Background())
	if o.Addr != "" {
		s.name = "grpc" + o.Addr
	} else {
		s.name = fmt.Sprintf("grpc-%d", listenerSeq.Add(1))
	}
	opts := []grpc.ServerOption{
		grpc.MaxConcurrentStreams(uint32(o.MaxConcurrentStreams)),
		grpc.MaxHeaderListSize(uint32(o.MaxHeaderListSize)),
		grpc.MaxRecvMsgSize(o.MaxRecvMsgSize),
		grpc.MaxSendMsgSize(o.MaxSendMsgSize),
		grpc.ConnectionTimeout(o.ConnectionTimeout),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: o.KeepaliveMinTime}),
		grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionIdle: o.MaxConnectionIdle}),
		grpc.ChainStreamInterceptor(s.stream),
		grpc.UnknownServiceHandler(s.unknown),
	}
	if o.TLS != nil {
		tlsCfg := o.TLS.Clone()
		if tlsCfg.MinVersion == 0 {
			tlsCfg.MinVersion = tls.VersionTLS12
		}
		opts = append(opts, grpc.Creds(credentials.NewTLS(tlsCfg)))
	}
	for _, h := range o.StatsHandlers {
		opts = append(opts, grpc.StatsHandler(h))
	}
	s.g = grpc.NewServer(opts...)
	func() {
		defer func() {
			if v := recover(); v != nil {
				s.closeListener()
				panic(v)
			}
		}()
		defer rewhere(where)
		app.Manage(
			grpcRunner{s: s},
			bites.Service{Name: s.name + ":drain", Drain: s.drain, Stop: s.stop},
		)
	}()
	return s
}

// fill checks o and fills in the defaults.
func (o *Options) fill() error {
	switch {
	case o.Addr == "" && o.Listener == nil:
		return errors.New("Options has no Addr and no Listener: set Addr to the address to listen on, \":9090\"")
	case o.Addr != "" && o.Listener != nil:
		return fmt.Errorf("Options sets both Addr (%q) and Listener: set one", o.Addr)
	}
	if o.Addr != "" {
		_, port, err := net.SplitHostPort(o.Addr)
		if err != nil || port == "" || strings.ContainsFunc(o.Addr, func(r rune) bool { return r == ' ' || r == '"' || r == '\'' || r == '`' || r < 0x20 || r == 0x7f }) {
			return fmt.Errorf("Options.Addr %q is not a valid host:port address: give an address like \":9090\" or \"127.0.0.1:9090\"", o.Addr)
		}
	}
	for _, l := range []struct {
		name string
		v    *int
		def  int
		max  int64
	}{
		{"MaxConcurrentStreams", &o.MaxConcurrentStreams, DefaultMaxConcurrentStreams, math.MaxUint32},
		{"MaxHeaderListSize", &o.MaxHeaderListSize, DefaultMaxHeaderListSize, math.MaxUint32},
		{"MaxRecvMsgSize", &o.MaxRecvMsgSize, DefaultMaxRecvMsgSize, math.MaxInt32},
		{"MaxSendMsgSize", &o.MaxSendMsgSize, DefaultMaxSendMsgSize, math.MaxInt32},
	} {
		switch {
		case *l.v < 0:
			return fmt.Errorf("Options.%s is %d: a limit cannot be turned off; leave it 0 for its default (%d) or give a positive number", l.name, *l.v, l.def)
		case int64(*l.v) > l.max:
			return fmt.Errorf("Options.%s is %d, past the most HTTP/2 can state (%d)", l.name, *l.v, l.max)
		case *l.v == 0:
			*l.v = l.def
		}
	}
	switch {
	case o.MaxConns < 0:
		return fmt.Errorf("Options.MaxConns is %d: a limit cannot be turned off; leave it 0 for the default (90%% of the file descriptor limit) or give a positive number", o.MaxConns)
	case o.MaxConns == 0:
		o.MaxConns = defaultMaxConns()
	}
	for _, d := range []struct {
		name string
		v    *time.Duration
		def  time.Duration
	}{
		{"ConnectionTimeout", &o.ConnectionTimeout, DefaultConnectionTimeout},
		{"KeepaliveMinTime", &o.KeepaliveMinTime, DefaultKeepaliveMinTime},
		{"MaxConnectionIdle", &o.MaxConnectionIdle, DefaultMaxConnectionIdle},
	} {
		switch {
		case *d.v < 0:
			return fmt.Errorf("Options.%s is %v: a limit cannot be turned off; leave it 0 for its default (%v) or give a positive duration", d.name, *d.v, d.def)
		case *d.v == 0:
			*d.v = d.def
		}
	}
	if o.TLS != nil {
		if len(o.TLS.Certificates) == 0 && o.TLS.GetCertificate == nil && o.TLS.GetConfigForClient == nil {
			return errors.New("Options.TLS has no certificate: set Certificates, GetCertificate or GetConfigForClient")
		}
		if o.TLS.ClientAuth >= tls.VerifyClientCertIfGiven && o.TLS.ClientCAs == nil && o.TLS.GetConfigForClient == nil {
			return fmt.Errorf("Options.TLS verifies client certificates (ClientAuth %v) but has no ClientCAs, so crypto/tls would accept any certificate the system's roots trust, which is any public CA's: set ClientCAs to the CAs that issue your clients' certificates", o.TLS.ClientAuth)
		}
		if o.TLS.MinVersion != 0 && o.TLS.MinVersion < tls.VersionTLS12 {
			return fmt.Errorf("Options.TLS has MinVersion 0x%04x, below TLS 1.2: leave MinVersion 0 for TLS 1.2 or set tls.VersionTLS12 or tls.VersionTLS13", o.TLS.MinVersion)
		}
	}
	for i, h := range o.StatsHandlers {
		if h == nil {
			return fmt.Errorf("Options.StatsHandlers[%d] is nil", i)
		}
	}
	return nil
}

// Registrar is where gRPC services are registered (ADR 0121): Server.Public or Server.Require
// returns one, and nothing else does, so a service states who may call it or that anyone may. It
// is a grpc.ServiceRegistrar, so the Register function protoc-gen-go-grpc generates takes it:
//
//	orderpb.RegisterOrdersServer(srv.Require(bites.Authenticated[User]()), orders)
type Registrar struct {
	s      *Server
	guard  bites.Guard
	public bool
	live   bool
}

var _ grpc.ServiceRegistrar = (*Registrar)(nil)

// Public returns a Registrar whose services anyone may call: no policy runs before their methods.
// The health service, a reflection service on an internal port: what is meant to be open.
func (s *Server) Public() *Registrar {
	s.mustServer("Public", callerWhere(1))
	return &Registrar{s: s, public: true}
}

// Require returns a Registrar whose services run p and every policy in more, in order, before each
// call of each of their methods; each must allow. They are the app's policies, checked by an
// App.Guard with the Providers given to app.Provide: a Router's own Providers do not reach them.
// app.Check refuses a policy a Guard cannot evaluate (a SignedURL, a bundle field tagged header,
// cookie or query, a Session), naming the line the policy was made on. A zero Policy panics, naming
// its position, and so does a call after app.Check.
func (s *Server) Require(p bites.Policy, more ...bites.Policy) *Registrar {
	where := callerWhere(1)
	s.mustServer("Require", where)
	defer rewhere(where)
	return &Registrar{s: s, guard: s.app.Guard(p, more...)}
}

// Live returns a Registrar with r's policies whose streaming methods are live, for a stream that
// ends only when its client leaves: a subscription, a chat. When the drain starts, the context of
// each is cancelled with the cause bites.ErrServerClosed, and a RecvMsg waiting on it returns an
// error that is that cause too, so a deploy does not wait the grace for them. Their clients get
// codes.Unavailable, so they call again elsewhere, whatever cancelled or nil result the handler
// returns; a status of another code is answered as it is. A stream of a Registrar that is not live
// drains within the grace, as a plain bites.Stream does. Live changes nothing for a unary method,
// and twice is once. The health service's Watch and the reflection services are live on any
// Registrar. It panics for a nil Registrar.
//
//	feedpb.RegisterFeedServer(srv.Require(bites.Authenticated[User]()).Live(), feed)
func (r *Registrar) Live() *Registrar {
	if r == nil || r.s == nil {
		panic(refusal("Live", callerWhere(1), "the Registrar is nil: get one from srv.Public() or srv.Require(policy)"))
	}
	live := *r
	live.live = true
	return &live
}

// alwaysLive is true for the services whose streams end only when their client leaves and whose
// code the application does not write, so they are live on any Registrar.
func alwaysLive(service string) bool {
	switch service {
	case "grpc.health.v1.Health", "grpc.reflection.v1.ServerReflection", "grpc.reflection.v1alpha.ServerReflection":
		return true
	}
	return false
}

// GetServiceInfo returns the metadata of every service registered on the Server, implementing
// reflection.GRPCServer so reflection.Register(srv.Public()) and reflection.Register(srv.Require(...))
// compile and work. It panics for a nil Registrar.
func (r *Registrar) GetServiceInfo() map[string]grpc.ServiceInfo {
	where := callerWhere(1)
	if r == nil || r.s == nil {
		panic(refusal("GetServiceInfo", where, "the Registrar is nil: get one from srv.Public() or srv.Require(policy)"))
	}
	return r.s.g.GetServiceInfo()
}

// RegisterService registers the gRPC service desc describes, served by impl, under the Registrar's
// policies or as public. It is the method of grpc.ServiceRegistrar that the generated
// RegisterXServer functions call. It panics, naming the line of the call, for a nil desc or impl,
// an impl that does not implement desc.HandlerType (naming a method it lacks), a service whose name
// is already registered on this Server, and a call after app.Check or once the Server has started:
// grpc-go itself would end the process for the first three.
func (r *Registrar) RegisterService(desc *grpc.ServiceDesc, impl any) {
	where := callerWhere(1)
	if r == nil || r.s == nil {
		panic(refusal("RegisterService", where, "the Registrar is nil: get one from srv.Public() or srv.Require(policy)"))
	}
	if desc == nil {
		panic(refusal("RegisterService", where, "the ServiceDesc is nil: give the generated one, &orderpb.Orders_ServiceDesc, or call the generated orderpb.RegisterOrdersServer(registrar, impl)"))
	}
	label := "RegisterService(" + desc.ServiceName + ")"
	if impl == nil || isNilPointer(impl) {
		panic(refusal(label, where, "the implementation is nil: give the value whose methods serve the service"))
	}
	if desc.HandlerType != nil {
		raw := reflect.TypeOf(desc.HandlerType)
		if raw.Kind() != reflect.Pointer || raw.Elem().Kind() != reflect.Interface {
			panic(refusal(label, where, "desc.HandlerType has type %v, which is not a pointer to an interface (such as (*OrdersServer)(nil)): pass a generated grpc.ServiceDesc", raw))
		}
		ht := raw.Elem()
		it := reflect.TypeOf(impl)
		if !it.Implements(ht) {
			missing := ""
			for i := range ht.NumMethod() {
				m := ht.Method(i)
				if _, ok := it.MethodByName(m.Name); !ok && m.IsExported() {
					missing = m.Name
					break
				}
			}
			why := "a method of it has another signature"
			if missing != "" {
				why = "it has no method " + missing
			}
			panic(refusal(label, where, "%v does not implement %v: %s; embed the generated Unimplemented%s to serve only some methods", it, ht, why, ht.Name()))
		}
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		panic(refusal(label, where, "called after the server started: register every service before app.Check, ListenAndServe or Serve"))
	}
	if appChecked(s.app) {
		panic(refusal(label, where, "called after app.Check: register every service before app.Check, ListenAndServe or Serve"))
	}
	if prev, ok := s.services[desc.ServiceName]; ok {
		panic(refusal(label, where, "the service is already registered (at %s): a service is registered once, under one Registrar", prev.where))
	}
	s.services[desc.ServiceName] = &service{guard: r.guard, public: r.public, live: r.live || alwaysLive(desc.ServiceName), where: where}
	// Every unary method is registered as a stream with neither direction, so that the call is seen
	// whole (see method). grpc-go runs no stream interceptor for such a stream, so one the desc
	// states itself is given it here.
	regDesc := *desc
	regDesc.Methods = nil
	regDesc.Streams = make([]grpc.StreamDesc, 0, len(desc.Streams)+len(desc.Methods))
	for _, sd := range desc.Streams {
		if h := sd.Handler; h != nil && !sd.ClientStreams && !sd.ServerStreams {
			info := &grpc.StreamServerInfo{FullMethod: "/" + desc.ServiceName + "/" + sd.StreamName}
			sd.Handler = func(srv any, ss grpc.ServerStream) error { return s.stream(srv, ss, info, h) }
		}
		regDesc.Streams = append(regDesc.Streams, sd)
	}
	for _, m := range desc.Methods {
		regDesc.Streams = append(regDesc.Streams, grpc.StreamDesc{StreamName: m.MethodName, Handler: s.method(m.Handler, r.public)})
	}
	s.g.RegisterService(&regDesc, impl)
}

// mustServer panics for a nil Server, naming the method.
func (s *Server) mustServer(method, where string) {
	if s == nil || s.g == nil {
		panic(refusal(method, where, "the Server is nil: make one with grpcbites.New(app, options)"))
	}
}

// grpcRunner is the bites.Runner, bites.Checker and io.Closer registered with app.Manage: Check
// binds its own listener before the app serves its first request, Run serves until shutdown or a fatal Serve
// error (which stops the app instead of leaving it a zombie), and Close releases the listener if
// startup failed before Run started.
type grpcRunner struct{ s *Server }

func (r grpcRunner) ComponentName() string { return r.s.name }

func (r grpcRunner) Check(ctx context.Context) error { return r.s.bind(ctx) }

func (r grpcRunner) Run(life context.Context) error { return r.s.run(life) }

func (r grpcRunner) Close() error {
	r.s.closeListener()
	return nil
}

// bind opens the TCP listener (or wraps Options.Listener) during the app's Check phase so a port
// conflict refuses startup synchronously and the logger/clock context is ready before the first RPC.
func (s *Server) bind(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		s.closeListener()
		return err
	}
	ln := s.o.Listener
	if ln == nil {
		var err error
		if ln, err = net.Listen("tcp", s.o.Addr); err != nil {
			return fmt.Errorf("grpcbites: listen on %s: %w", s.o.Addr, err)
		}
	}
	ln = newLimitListener(ln, s.o.MaxConns)
	s.mu.Lock()
	s.started = true
	s.ln = ln
	s.life = context.WithoutCancel(ctx)
	s.log = bites.Logger(ctx)
	s.mu.Unlock()
	return nil
}

// run is the Runner's Run: serves on the bound listener and returns a fatal Serve error while the
// app is live so app.Serve/ListenAndServe stops instead of becoming a zombie.
func (s *Server) run(life context.Context) error {
	s.mu.Lock()
	ln := s.ln
	log := s.log
	s.mu.Unlock()
	if ln == nil {
		if err := s.bind(life); err != nil {
			return err
		}
		s.mu.Lock()
		ln = s.ln
		log = s.log
		s.mu.Unlock()
	}
	addr := ln.Addr().String()
	log.Info("bites: gRPC listening", "addr", addr, "tls", s.o.TLS != nil, "services", len(s.services))
	serveDone := make(chan error, 1)
	go func() {
		defer s.closeListener()
		serveDone <- s.g.Serve(ln)
	}()
	select {
	case err := <-serveDone:
		if s.stopping.Load() {
			<-life.Done()
			return nil
		}
		if life.Err() != nil {
			return nil
		}
		if err == nil {
			err = errors.New("gRPC server stopped unexpectedly")
		}
		log.Error("bites: the gRPC server stopped serving", "addr", addr, "err", err)
		return err
	case <-life.Done():
		s.beginGracefulStop()
		// Wait briefly for Serve to finish unwinding after Stop/GracefulStop without deadlocking.
		select {
		case <-serveDone:
		case <-time.After(250 * time.Millisecond):
		}
		return nil
	}
}

// beginGracefulStop stops accepting and sends GOAWAY, without waiting for the calls in flight,
// and cancels the live streams.
func (s *Server) beginGracefulStop() {
	s.stopping.Store(true)
	s.gracefulOnce.Do(func() {
		go func() {
			defer close(s.gracefulDone)
			s.g.GracefulStop()
		}()
	})
	s.leave()
}

func (s *Server) hardStop() {
	s.stopping.Store(true)
	s.leave()
	s.hardStopOnce.Do(func() {
		s.g.Stop()
		s.closeListener()
	})
}

func (s *Server) closeListener() {
	s.lnOnce.Do(func() {
		s.mu.Lock()
		ln := s.ln
		s.mu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}
	})
}

// appChecked reports whether app.Check has already frozen app, without mutating app.
func appChecked(app *bites.App) (checked bool) {
	defer func() {
		if recover() != nil {
			checked = true
		}
	}()
	app.Manage()
	return false
}

// drain is the Component's Drain, once the shutdown delay is over and beside the drain of the
// HTTP requests.
func (s *Server) drain(ctx context.Context) error {
	s.drained.Store(true)
	return s.shut(ctx)
}

// stop is the Component's Stop. After a drain there is nothing left to do; without one (a failed
// start, a close) it ends the server itself.
func (s *Server) stop(ctx context.Context) error {
	if s.drained.Load() {
		s.closeListener()
		return nil
	}
	return s.shut(ctx)
}

// shut stops the server: GracefulStop lets the calls in flight end within ctx, the drain's grace,
// and Stop cuts what is left without deadlocking on wedged handlers.
func (s *Server) shut(ctx context.Context) error {
	defer s.closeListener()
	if ctx.Err() != nil {
		s.hardStop()
		// app.Close, or a test's end: no grace was given, so nothing is reported.
		if errors.Is(context.Cause(ctx), bites.ErrServerClosed) {
			return nil
		}
		// Shutdown grace ran out before Stop began: report that in-flight calls were hard-stopped.
		return fmt.Errorf("grpcbites: the calls in flight did not end within the shutdown grace and were cut: %w", context.Cause(ctx))
	}
	s.beginGracefulStop()
	// If ctx has a deadline, trigger hard-stop slightly before it expires so Stop returns cleanly
	// inside the deadline instead of racing with the lifecycle runner abandoning Stop.
	var cutoff <-chan time.Time
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			s.hardStop()
			return fmt.Errorf("grpcbites: the calls in flight did not end within the shutdown grace and were cut: %w", context.DeadlineExceeded)
		}
		margin := min(50*time.Millisecond, rem/5)
		t := time.NewTimer(rem - margin)
		defer t.Stop()
		cutoff = t.C
	}
	select {
	case <-s.gracefulDone:
		return nil
	case <-cutoff:
	case <-ctx.Done():
	}
	s.hardStop()
	// Give GracefulStop a short bounded window to unwind after Stop(), without blocking forever if
	// a handler ignores ctx.Done().
	unwind := 250 * time.Millisecond
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl) - 5*time.Millisecond; rem < unwind {
			unwind = max(rem, 0)
		}
	}
	if unwind > 0 {
		t := time.NewTimer(unwind)
		defer t.Stop()
		select {
		case <-s.gracefulDone:
		case <-t.C:
		}
	}
	cause := context.Cause(ctx)
	if errors.Is(cause, bites.ErrServerClosed) { // app.Close during the drain: no grace to report
		return nil
	}
	if cause == nil {
		cause = context.DeadlineExceeded
	}
	return fmt.Errorf("grpcbites: the calls in flight did not end within the shutdown grace and were cut: %w", cause)
}

// refusal is the panic value of a mistake at a call: what was called, why, and the line.
func refusal(label, where, format string, args ...any) error {
	return bites.NewRegistrationError("grpcbites: " + label + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where)
}

// rewhere, deferred, re-panics a *bites.RegistrationError the core raised for a call this package
// made on the application's behalf with the application's line, which the core cannot see.
func rewhere(where string) {
	v := recover()
	if v == nil {
		return
	}
	var re *bites.RegistrationError
	if err, ok := v.(error); ok && errors.As(err, &re) {
		msg, _, _ := strings.Cut(re.Error(), "\n\tregistered at ")
		panic(bites.NewRegistrationError(msg + "\n\tregistered at " + where))
	}
	panic(v)
}

// callerWhere is "file.go:line" of the caller skip frames above the function that calls it.
func callerWhere(skip int) string {
	_, file, line, ok := runtime.Caller(skip + 1)
	if !ok {
		return "unknown"
	}
	return fmt.Sprintf("%s:%d", filepath.Base(file), line)
}

func isNilPointer(v any) bool {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Interface, reflect.Slice, reflect.Chan:
		return rv.IsNil()
	}
	return false
}

func defaultMaxConns() int {
	n := fileLimit() / 10 * 9
	if n <= 0 {
		n = 10000
	}
	return n
}

// limitListener bounds the number of simultaneous open connections accepted from a net.Listener.
type limitListener struct {
	net.Listener
	sem  chan struct{}
	done chan struct{}
	once sync.Once
}

func newLimitListener(l net.Listener, n int) net.Listener {
	return &limitListener{
		Listener: l,
		sem:      make(chan struct{}, n),
		done:     make(chan struct{}),
	}
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case l.sem <- struct{}{}:
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitListenerConn{Conn: c, release: func() { <-l.sem }}, nil
}

func (l *limitListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitListenerConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitListenerConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
