package grpcbites

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"runtime/debug"
	"strings"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/observe"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"
)

// call is what one call knows for its log record.
type call struct {
	method  string
	begin   time.Time
	peer    netip.AddrPort
	reqID   string
	trace   observe.Trace
	traced  bool
	checked bool        // set when MethodDesc.Handler already ran s.check before unmarshaling
	policy  string      // the policy that refused the call, when one did
	cause   error       // the error behind an Internal or a context error, for the record
	md      metadata.MD // the call's metadata, grpc-go's copy, read once
}

type checkedCallKey struct{}

// unary is the interceptor of every unary call: recover, check the service's policies, call the
// handler, translate its error, and log one record.
func (s *Server) unary(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
	c, _ := ctx.Value(checkedCallKey{}).(*call)
	prechecked := c != nil && c.checked
	if !prechecked {
		// The method is the one the client called (the :path), not the one the generated handler
		// names, so a service desc registered under another name is checked under its own.
		method, _ := grpc.Method(ctx)
		c = s.begin(ctx, method)
		ctx = s.callContext(ctx, c)
	}
	defer func() {
		if v := recover(); v != nil {
			err = s.panicked(c, v)
		}
		s.end(ctx, c, err)
	}()
	if !prechecked {
		if err := s.check(ctx, c); err != nil {
			return nil, err
		}
	}
	resp, err = handler(ctx, req)
	if err != nil {
		return nil, s.toStatus(c, err)
	}
	return resp, nil
}

// stream is the interceptor of every streaming call, as unary is.
func (s *Server) stream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	c := s.begin(ss.Context(), info.FullMethod)
	ctx := s.callContext(ss.Context(), c)
	defer func() {
		if v := recover(); v != nil {
			err = s.panicked(c, v)
		}
		s.end(ctx, c, err)
	}()
	if err := s.check(ctx, c); err != nil {
		return err
	}
	if err := handler(srv, &callStream{ServerStream: ss, ctx: ctx}); err != nil {
		return s.toStatus(c, err)
	}
	return nil
}

// unknown answers a call of a service no Registrar registered: Unimplemented, logged as a call.
func (s *Server) unknown(_ any, ss grpc.ServerStream) error {
	method, _ := grpc.MethodFromServerStream(ss)
	return status.Errorf(codes.Unimplemented, "unknown service or method %s", method)
}

// callStream is a ServerStream whose Context is the call's, with the app's logger and the trace.
type callStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (c *callStream) Context() context.Context { return c.ctx }

// begin reads what the record needs from the call's context.
func (s *Server) begin(ctx context.Context, method string) *call {
	c := &call{method: method, begin: time.Now()}
	if p, ok := peer.FromContext(ctx); ok {
		c.peer = addrPort(p.Addr)
	}
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		c.md = md
		if v := md.Get("x-request-id"); len(v) == 1 && validID(v[0]) {
			c.reqID = v[0]
		}
		if v := md.Get("traceparent"); len(v) == 1 {
			if t, ok := observe.ParseTraceparent(v[0]); ok {
				// The caller's span is the parent of this call's own, as on an HTTP request.
				t.State = strings.Join(md.Get("tracestate"), ",")
				c.trace, c.traced = observe.Trace{ID: t.ID, Span: t.Parent, Flags: t.Flags, State: t.State}.Child(), true
			}
		}
	}
	return c
}

// callContext is the context the policies and the handler get: the call's, which also answers
// with the app's logger and clock (bites.Logger, bites.Now) and the caller's trace (observe.TraceFrom).
func (s *Server) callContext(ctx context.Context, c *call) context.Context {
	if c.traced {
		ctx = observe.ContextWithTrace(ctx, c.trace)
	}
	return appContext{Context: ctx, app: s.life, call: c}
}

// appContext is a call's context that falls back to the Component's life for a value it does not
// hold: the app's logger and clock, which the core keeps under a key of its own.
type appContext struct {
	context.Context
	app  context.Context
	call *call
}

func (c appContext) Value(key any) any {
	if key == (checkedCallKey{}) {
		return c.call
	}
	if v := c.Context.Value(key); v != nil {
		return v
	}
	return c.app.Value(key)
}

// check runs the policies of the call's service, or none for a public one. A service nobody
// registered never gets here: grpc-go sends it to unknown.
func (s *Server) check(ctx context.Context, c *call) error {
	svc := s.services[serviceOf(c.method)]
	if svc == nil {
		return status.Errorf(codes.Unimplemented, "unknown service %s", serviceOf(c.method))
	}
	if svc.public {
		return nil
	}
	r := bites.GuardRequest{Method: "POST", Path: c.method, Peer: c.peer, Header: headerOf(c.md)}
	if p, ok := peer.FromContext(ctx); ok {
		if ti, ok := p.AuthInfo.(credentials.TLSInfo); ok {
			r.TLS = true
			r.VerifiedChains = ti.State.VerifiedChains
		}
	}
	err := svc.guard.Check(ctx, r)
	if err == nil {
		return nil
	}
	var ge *bites.GuardError
	if !errors.As(err, &ge) {
		c.cause = err
		return status.Error(codes.Internal, "internal error")
	}
	c.policy = ge.Policy
	if ge.Status >= 500 {
		c.cause = ge.Err
	}
	return statusOf(ge.Status, ge.Message, ge.Code, ge.Fields)
}

// headerOf is md, the call's own copy, made into the headers a policy reads, in place: gRPC's
// binary metadata ("-bin", not text) and its pseudo-headers are left out, and :authority is Host.
func headerOf(md metadata.MD) bites.Header {
	for k, v := range md {
		switch {
		case k == ":authority":
			delete(md, k)
			md["host"] = v
		case strings.HasPrefix(k, ":") || strings.HasSuffix(k, "-bin"):
			delete(md, k)
		}
	}
	return bites.Header(md)
}

// serviceOf is the service of a full method name, "orders.v1.Orders" of "/orders.v1.Orders/Get".
func serviceOf(method string) string {
	m := strings.TrimPrefix(method, "/")
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		return m[:i]
	}
	return m
}

// toStatus is the gRPC status of a handler's error, as an HTTP route answers it (ADR 0121).
func (s *Server) toStatus(c *call, err error) error {
	// A gRPC status, wrapped or not, as grpc-go itself reads it (its message is the whole text).
	if st, ok := status.FromError(err); ok {
		return st.Err()
	}
	// A context error keeps its code and loses its text, which may name a host or a query that the
	// wrapping added: the client reads a fixed message and the record holds the text.
	if errors.Is(err, context.DeadlineExceeded) {
		c.cause = err
		return status.Error(codes.DeadlineExceeded, "the deadline was exceeded")
	}
	if errors.Is(err, context.Canceled) {
		c.cause = err
		return status.Error(codes.Canceled, "the call was canceled")
	}
	var fields []bites.FieldError
	collectFields(err, &fields)
	if len(fields) > 0 {
		return statusOf(400, "the request is not valid", "", fields)
	}
	if se := findStatus(err); se != nil && se.Status >= 400 && se.Status <= 599 {
		if se.Status >= 500 {
			c.cause = err
		}
		return statusOf(se.Status, se.Message, "", nil)
	}
	c.cause = err
	return status.Error(codes.Internal, "internal error")
}

// findStatus is the nearest StatusError or HasStatus in err's chain, through Unwrap and the
// branches of a joined error, the walk the core makes for an HTTP route's error.
func findStatus(err error) *bites.StatusError {
	for err != nil {
		switch e := err.(type) {
		case *bites.StatusError:
			return e
		case bites.HasStatus:
			if se := e.HTTPError(); se != nil {
				return se
			}
		}
		switch u := err.(type) {
		case interface{ Unwrap() error }:
			err = u.Unwrap()
		case interface{ Unwrap() []error }:
			for _, c := range u.Unwrap() {
				if se := findStatus(c); se != nil {
					return se
				}
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

// collectFields appends every located field error in err's tree.
func collectFields(err error, out *[]bites.FieldError) {
	switch e := err.(type) {
	case nil:
	case *bites.FieldError:
		*out = append(*out, *e)
	case interface{ Unwrap() []error }:
		for _, c := range e.Unwrap() {
			collectFields(c, out)
		}
	case interface{ Unwrap() error }:
		collectFields(e.Unwrap(), out)
	}
}

// statusOf is the gRPC status of an HTTP status and its detail: field violations as an
// errdetails.BadRequest, a code as an errdetails.ErrorInfo's Reason. A 5xx other than those that
// say something to the client (501, 503, 504) carries no message, as the HTTP answer would not.
func statusOf(httpStatus int, msg, code string, fields []bites.FieldError) error {
	cd := codeOf(httpStatus)
	if cd == codes.Internal {
		msg = "internal error"
	}
	st := status.New(cd, msg)
	var details []protoadapt.MessageV1
	if len(fields) > 0 {
		br := &errdetails.BadRequest{}
		for _, f := range fields {
			br.FieldViolations = append(br.FieldViolations, &errdetails.BadRequest_FieldViolation{Field: f.Location, Description: f.Message})
		}
		details = append(details, br)
	}
	if code != "" {
		details = append(details, &errdetails.ErrorInfo{Reason: code, Domain: "bites"})
	}
	if len(details) > 0 {
		if withD, err := st.WithDetails(details...); err == nil {
			st = withD
		}
	}
	return st.Err()
}

// codeOf maps an HTTP status to the gRPC code that means the same, after the table of
// google.rpc.Code (code.proto), the one grpc-gateway answers with in reverse.
func codeOf(httpStatus int) codes.Code {
	switch httpStatus {
	case 400, 422:
		return codes.InvalidArgument
	case 401:
		return codes.Unauthenticated
	case 403:
		return codes.PermissionDenied
	case 404, 410:
		return codes.NotFound
	case 408, 504:
		return codes.DeadlineExceeded
	case 409:
		return codes.Aborted
	case 412, 428:
		return codes.FailedPrecondition
	case 413, 429:
		return codes.ResourceExhausted
	case 499:
		return codes.Canceled
	case 501:
		return codes.Unimplemented
	case 503:
		return codes.Unavailable
	}
	if httpStatus >= 400 && httpStatus < 500 {
		return codes.FailedPrecondition
	}
	return codes.Internal
}

// panicked is the status of a call whose handler or policy panicked, logged with the stack.
func (s *Server) panicked(c *call, v any) error {
	s.logger().Error("bites: panic in a gRPC call; answered Internal", "method", c.method, "panic", v, "stack", string(debug.Stack()))
	return status.Error(codes.Internal, "internal error")
}

// end writes the call's one record: method, code, duration, peer, and the request id, the trace,
// the policy that refused it and the cause of an Internal or a context error when there are.
func (s *Server) end(ctx context.Context, c *call, err error) {
	// The level is known before any attribute is built: an Internal is logged at Error, whatever
	// the Info level says, and a record the logger would drop costs nothing.
	// A context error of a call that is itself over is the client leaving or its own deadline, as a
	// client that is gone is on an HTTP route, and no client chooses that a record is an Error.
	level := slog.LevelInfo
	if c.cause != nil && (ctx.Err() == nil || !errors.Is(c.cause, context.Canceled) && !errors.Is(c.cause, context.DeadlineExceeded)) {
		level = slog.LevelError
	}
	lg := s.logger()
	if !lg.Enabled(ctx, level) {
		return
	}
	code := status.Code(err)
	at := make([]slog.Attr, 0, 9)
	at = append(at,
		slog.String("method", c.method),
		slog.String("code", code.String()),
		slog.Duration("duration", time.Since(c.begin)),
	)
	if c.peer.IsValid() {
		at = append(at, slog.String("peer", c.peer.String()))
	}
	if c.reqID != "" {
		at = append(at, slog.String("request_id", c.reqID))
	}
	if c.traced {
		at = append(at, slog.String("trace_id", c.trace.ID.String()), slog.String("span_id", c.trace.Span.String()))
	}
	if c.policy != "" {
		at = append(at, slog.String("policy", c.policy))
	}
	if c.cause != nil {
		at = append(at, slog.String("error", c.cause.Error()))
	}
	lg.LogAttrs(ctx, level, "grpc", at...)
}

func (s *Server) logger() *slog.Logger {
	if s.log != nil {
		return s.log
	}
	return slog.Default()
}

// addrPort is the address of a peer, or the zero AddrPort for one that is not IP (bufconn, a
// Unix socket).
func addrPort(a net.Addr) netip.AddrPort {
	switch v := a.(type) {
	case *net.TCPAddr:
		return v.AddrPort()
	case nil:
		return netip.AddrPort{}
	}
	ap, _ := netip.ParseAddrPort(a.String())
	return ap
}

// validID is a request id the record may carry: 1 to 128 printable ASCII characters.
func validID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
