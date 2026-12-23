package grpcbites

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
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
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/protoadapt"
)

// call is what one call knows for its log record.
type call struct {
	method string
	begin  time.Time
	peer   netip.AddrPort
	reqID  string
	trace  observe.Trace
	traced bool
	policy string      // the policy that refused the call, when one did
	cause  error       // the error behind an Internal or a context error, for the record
	lost   error       // the transport's failure to receive or send a message: the client's answer
	md     metadata.MD // the call's metadata, grpc-go's copy, read once
	finish func([]slog.Attr) []slog.Attr
}

type callKey struct{}

// method is the handler of one unary method, registered as a stream with neither direction, which
// is what grpc-go itself makes of a MethodDesc. It is so that one function sees everything the call
// can end with: a request that cannot be received or unmarshaled, the handler's error, and a reply
// that cannot be sent, of which an interceptor sees only the handler's (ADR 0121). The policies
// run before the request is unmarshaled, and the call is one record.
func (s *Server) method(h grpc.MethodHandler, public bool) grpc.StreamHandler {
	return func(srv any, ss grpc.ServerStream) (err error) {
		// The method is the one the client called (the :path), not the one the generated handler
		// names, so a service desc registered under another name is checked under its own.
		name, _ := grpc.Method(ss.Context())
		c := s.begin(ss.Context(), name)
		ctx := s.callContext(ss.Context(), c)
		defer func() {
			if v := recover(); v != nil {
				err = s.panicked(c, v)
			}
			s.end(ctx, c, err)
		}()
		if !public {
			if err := s.check(ctx, c); err != nil {
				return err
			}
		}
		reply, err := h(srv, ctx, func(m any) error {
			err := ss.RecvMsg(m)
			c.lose(err)
			return err
		}, s.unaryInt)
		if err != nil {
			return err
		}
		err = ss.SendMsg(reply)
		c.lose(err)
		return err
	}
}

// unary is the interceptor a unary method's handler calls with the decoded request: it translates
// the error of the application's handler.
func (s *Server) unary(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	resp, err := handler(ctx, req)
	if err != nil {
		c, _ := ctx.Value(callKey{}).(*call)
		if c == nil { // a MethodDesc.Handler that passes a context of its own making
			c = &call{}
		}
		return nil, s.toStatus(c, err)
	}
	return resp, nil
}

// stream is the interceptor of every streaming call, as method is of a unary one.
func (s *Server) stream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	c := s.begin(ss.Context(), info.FullMethod)
	parent := ss.Context()
	// A stream with neither direction is a unary method a hand-written desc states as a stream.
	svc := s.services[serviceOf(info.FullMethod)]
	live := svc != nil && svc.live && (info.IsClientStream || info.IsServerStream)
	if live {
		cctx, cancel := context.WithCancelCause(parent)
		defer cancel(nil)
		defer context.AfterFunc(s.leaving, func() { cancel(bites.ErrServerClosed) })()
		parent = cctx
	}
	ctx := s.callContext(parent, c)
	defer func() {
		if v := recover(); v != nil {
			err = s.panicked(c, v)
		}
		s.end(ctx, c, err)
	}()
	if err := s.check(ctx, c); err != nil {
		return err
	}
	stream := &callStream{ServerStream: ss, ctx: ctx, call: c}
	if live {
		err = handler(srv, liveStream{stream})
	} else {
		err = handler(srv, stream)
	}
	cut := live && context.Cause(parent) == bites.ErrServerClosed
	if cut && cutShort(err) {
		return errLeaving
	}
	if err != nil {
		return s.toStatus(c, err)
	}
	return nil
}

// cutShort is whether err, from a live stream the drain cancelled, says no more than that: nil, a
// cancelled or unknown result, or the cause itself. Its client is told to call again.
func cutShort(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, bites.ErrServerClosed) {
		return true
	}
	st, ok := status.FromError(err)
	return ok && (st.Code() == codes.Canceled || st.Code() == codes.Unknown)
}

// errLeaving is what a live stream the drain cut ends with: codes.Unavailable to the client, and
// bites.ErrServerClosed to errors.Is in a handler whose RecvMsg returned it.
var errLeaving error = leavingError{}

type leavingError struct{}

func (leavingError) Error() string { return "grpcbites: the server is shutting down" }

func (leavingError) Unwrap() error { return bites.ErrServerClosed }

func (leavingError) GRPCStatus() *status.Status {
	return status.New(codes.Unavailable, "the server is shutting down")
}

// liveStream is the ServerStream of a live method: its RecvMsg returns when the drain starts.
// grpc-go ends a RecvMsg only with its stream, and the context of the call does not reach it, so
// the message is received on a goroutine of its own into a value of its own; the goroutine ends
// once the handler has returned and grpc-go has closed the stream.
type liveStream struct{ *callStream }

func (l liveStream) RecvMsg(m any) error {
	left := func() bool { return context.Cause(l.ctx) == bites.ErrServerClosed }
	if left() {
		return errLeaving // and a receive left behind is never joined by a second one
	}
	into, move := emptyLike(m)
	if into == nil {
		return l.callStream.RecvMsg(m)
	}
	got := make(chan error, 1)
	go func() { got <- l.ServerStream.RecvMsg(into) }()
	var err error
	select {
	case err = <-got:
	case <-l.ctx.Done():
		if left() {
			return errLeaving
		}
		err = <-got // the call is over for another reason: grpc-go's own answer
	}
	if err == nil {
		move()
	}
	l.call.lose(err)
	return err
}

// emptyLike is a new empty message of m's type, and what moves it into m without copying what it
// holds. It is nil when m is not a pointer, which no codec can decode into.
func emptyLike(m any) (into any, move func()) {
	v := reflect.ValueOf(m)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return nil, nil
	}
	if pm, ok := m.(proto.Message); ok {
		into = pm.ProtoReflect().New().Interface() // the only way an empty dynamicpb message is usable
	} else {
		into = reflect.New(v.Type().Elem()).Interface()
	}
	return into, func() { v.Elem().Set(reflect.ValueOf(into).Elem()) }
}

// lose records a failure to receive or send a message. grpc-go has written it to the client as the
// call's status, whatever the handler returns afterwards, so it is the record's code; an Internal
// or Unknown one is the record's cause too.
func (c *call) lose(err error) {
	if err == nil || err == io.EOF || c.lost != nil {
		return
	}
	c.lost = err
	if code := status.Code(err); code == codes.Internal || code == codes.Unknown {
		c.cause = err
	}
}

// unknown answers a call of a service no Registrar registered: Unimplemented, logged as a call.
func (s *Server) unknown(_ any, ss grpc.ServerStream) error {
	method, _ := grpc.MethodFromServerStream(ss)
	return status.Errorf(codes.Unimplemented, "unknown service or method %s", method)
}

// callStream is a ServerStream whose Context is the call's, with the app's logger and the trace,
// and which keeps a failure to receive or send a message for the record.
type callStream struct {
	grpc.ServerStream
	ctx  context.Context
	call *call
}

func (c *callStream) Context() context.Context { return c.ctx }

func (c *callStream) RecvMsg(m any) error {
	err := c.ServerStream.RecvMsg(m)
	c.call.lose(err)
	return err
}

func (c *callStream) SendMsg(m any) error {
	err := c.ServerStream.SendMsg(m)
	c.call.lose(err)
	return err
}

// begin reads what the record needs from the call's context.
func (s *Server) begin(ctx context.Context, method string) *call {
	c := &call{method: method, begin: s.now()}
	if p, ok := peer.FromContext(ctx); ok {
		c.peer = addrPort(p.Addr)
	}
	tc := s.app.TraceContext()
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		c.md = md
		if v := md.Get("x-request-id"); len(v) == 1 && validID(v[0]) {
			c.reqID = v[0]
		}
		if tc.On || tc.Begin {
			if v := md.Get("traceparent"); len(v) == 1 {
				if t, ok := observe.ParseTraceparent(v[0]); ok {
					// The caller's span is the parent of this call's own, as on an HTTP request.
					t.State = strings.Join(md.Get("tracestate"), ",")
					c.trace, c.traced = observe.Trace{ID: t.ID, Span: t.Parent, Flags: t.Flags, State: t.State}.Child(), true
				}
			}
		}
	}
	if !c.traced && tc.Begin {
		c.trace, c.traced = newRootTrace(), true
	}
	return c
}

func newRootTrace() observe.Trace {
	var id observe.TraceID
	for id == (observe.TraceID{}) {
		_, _ = rand.Read(id[:])
	}
	var span observe.SpanID
	for span == (observe.SpanID{}) {
		_, _ = rand.Read(span[:])
	}
	return observe.Trace{ID: id, Span: span}
}

func (s *Server) now() time.Time {
	if s.life != nil {
		return bites.Now(s.life)
	}
	return time.Now()
}

// callContext is the context the policies and the handler get: the call's, which also answers
// with the app's logger, clock, method, request ID, AddLogAttrs (bites.Logger, bites.Now,
// bites.AddLogAttrs, middleware.RequestIDFrom) and the caller's trace (observe.TraceFrom).
func (s *Server) callContext(ctx context.Context, c *call) context.Context {
	if s.app != nil {
		ctx, c.finish = s.app.CallContext(ctx, c.method, c.reqID)
	} else if s.life != nil {
		ctx = appContext{Context: ctx, app: s.life}
	}
	if c.traced {
		ctx = observe.ContextWithTrace(ctx, c.trace)
	}
	return callCtx{Context: ctx, call: c}
}

// callCtx carries the *call through MethodDesc.Handler to the unary interceptor.
type callCtx struct {
	context.Context
	call *call
}

func (c callCtx) Value(key any) any {
	if key == (callKey{}) {
		return c.call
	}
	return c.Context.Value(key)
}

// appContext is a fallback context when Server has no *bites.App (e.g. unit tests).
type appContext struct {
	context.Context
	app context.Context
}

func (c appContext) Value(key any) any {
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

// maxFieldErrors matches core's default Limits.MaxErrors (ADR 0012).
const maxFieldErrors = 20

// toStatus is the gRPC status of a handler's error, as an HTTP route answers it (ADR 0121).
func (s *Server) toStatus(c *call, err error) error {
	// Located field errors first (matching core answerError). An unlocated bites.Invalid
	// (Location == "") is a programming mistake and becomes Internal.
	var fields []bites.FieldError
	if lost := collectFields(err, &fields); lost {
		c.cause = err
		return status.Error(codes.Internal, "internal error")
	}
	if len(fields) > 0 {
		return statusOf(400, "the request is not valid", "", fields)
	}
	// Explicit bites.StatusError / HasStatus next, preserving WithCode.
	if se := findStatus(err); se != nil {
		if se.Status < 400 || se.Status > 599 {
			c.cause = err
			return status.Error(codes.Internal, "internal error")
		}
		if se.Status >= 500 || codeOf(se.Status) == codes.Internal {
			c.cause = err
		}
		return statusOf(se.Status, se.Message, se.Code(), nil)
	}
	// Direct, unwrapped gRPC status error: pass through without leaking wrapped downstream errors.
	if gs, ok := err.(interface{ GRPCStatus() *status.Status }); ok {
		st := gs.GRPCStatus()
		if st == nil {
			c.cause = err
			return status.Error(codes.Internal, "internal error")
		}
		switch st.Code() {
		case codes.Internal:
			c.cause = err
			return status.Error(codes.Internal, "internal error")
		case codes.Unknown:
			c.cause = err
			return st.Err()
		default:
			return st.Err()
		}
	}
	// App's Options.ErrorMapper next, matching HTTP routes.
	if se := s.app.MapError(err); se != nil {
		if se.Status < 400 || se.Status > 599 {
			c.cause = err
			return status.Error(codes.Internal, "internal error")
		}
		if se.Status >= 500 || codeOf(se.Status) == codes.Internal {
			c.cause = err
		}
		return statusOf(se.Status, se.Message, se.Code(), nil)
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

// collectFields appends up to maxFieldErrors located field errors in err's tree and reports
// whether any FieldError was unlocated (Location == ""), matching core validate.go.
func collectFields(err error, out *[]bites.FieldError) (lost bool) {
	switch e := err.(type) {
	case nil:
		return false
	case *bites.FieldError:
		if e.Location == "" {
			return true
		}
		if len(*out) < maxFieldErrors {
			*out = append(*out, *e)
		}
		return false
	case interface{ Unwrap() []error }:
		for _, c := range e.Unwrap() {
			if collectFields(c, out) {
				lost = true
			}
		}
		return lost
	case interface{ Unwrap() error }:
		return collectFields(e.Unwrap(), out)
	}
	return false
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
	if c.lost != nil {
		err = c.lost
	}
	// The level is known before any attribute is built: an Internal is logged at Error, whatever
	// the Info level says, and a record the logger would drop costs nothing.
	// A context error of a call that is itself over is the client leaving or its own deadline, as a
	// client that is gone is on an HTTP route, and no client chooses that a record is an Error.
	level := slog.LevelInfo
	if c.cause != nil && (ctx.Err() == nil || !errors.Is(c.cause, context.Canceled) && !errors.Is(c.cause, context.DeadlineExceeded)) {
		level = slog.LevelError
	}
	lg := s.logger()
	finish := c.finish
	c.finish = nil
	if !lg.Enabled(ctx, level) {
		if finish != nil {
			finish(nil)
		}
		return
	}
	code := status.Code(err)
	at := make([]slog.Attr, 0, 9)
	at = append(at,
		slog.String("method", c.method),
		slog.String("code", code.String()),
		slog.Duration("duration", s.now().Sub(c.begin)),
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
	if finish != nil {
		at = finish(at)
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
