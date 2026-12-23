package grpcbites_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/modules/grpcbites"
	"github.com/nevindra/bites/observe"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthgrpc "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type User struct {
	ID    string
	Admin bool
}

// userOf is the app's Provider of a User from a Bearer token: "ada" is an admin, "bob" is not.
func userOf(_ context.Context, tok bites.BearerCredential) (User, error) {
	switch tok {
	case "ada":
		return User{ID: "ada", Admin: true}, nil
	case "bob":
		return User{ID: "bob"}, nil
	}
	return User{}, bites.Unauthorized("the token is not valid")
}

var adminOnly = bites.Allow(func(_ context.Context, u User) error {
	if !u.Admin {
		return bites.Forbidden("only an admin may call this")
	}
	return nil
})

// echo is the test.Echo service: what it answers depends on what it is sent.
type echo struct{ counted atomic.Int64 }

func (e *echo) Echo(ctx context.Context, in *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	switch v := in.GetValue(); v {
	case "notfound":
		return nil, fmt.Errorf("load order: %w", bites.NotFound("no order 7"))
	case "invalid":
		return nil, errors.Join(bites.InvalidAt("body.sku", "must name a product"), bites.InvalidAt("body.qty", "must be at least 1"))
	case "boom":
		return nil, errors.New("the database refused password=hunter2")
	case "panic":
		panic("the handler panicked")
	case "status":
		return nil, status.Error(codes.Aborted, "try again")
	case "wrapped":
		return nil, fmt.Errorf("charge: %w", status.Error(codes.Aborted, "try again"))
	case "coded":
		return nil, bites.Conflict("order already exists").WithCode("ORDER_EXISTS")
	case "unlocated":
		var sku string
		return nil, bites.Invalid(&sku, "must not be empty")
	case "manyfields":
		errs := make([]error, 25)
		for i := range errs {
			errs[i] = bites.InvalidAt(fmt.Sprintf("body.f%d", i), "bad")
		}
		return nil, errors.Join(errs...)
	case "joined-status":
		return nil, errors.Join(status.Error(codes.Unavailable, "downstream"), bites.NotFound("explicit not found").WithCode("MISSING"))
	case "direct-internal":
		return nil, status.Error(codes.Internal, "secret-internal-detail")
	case "direct-unknown":
		return nil, status.Error(codes.Unknown, "unknown-detail")
	case "mapped":
		return nil, errForeignNotFound
	case "limited":
		return nil, bites.TooManyRequests("slow down")
	case "deadline":
		return nil, fmt.Errorf("query db-7.internal as app_rw: %w", context.DeadlineExceeded)
	case "canceled":
		return nil, fmt.Errorf("query db-7.internal as app_rw: %w", context.Canceled)
	case "wait":
		<-ctx.Done()
		return nil, fmt.Errorf("query db-7.internal as app_rw: %w", ctx.Err())
	case "trace":
		t, ok := observe.TraceFrom(ctx)
		bites.AddLogAttrs(ctx, slog.String("order", "ord-9"))
		bites.Logger(ctx).Info("from the handler")
		return wrapperspb.String(fmt.Sprint(ok, " ", t.ID.String(), " ", middleware.RequestIDFrom(ctx))), nil
	default:
		return wrapperspb.String(v), nil
	}
}

var errForeignNotFound = errors.New("sql: no rows in result set")

func (e *echo) Count(in *wrapperspb.StringValue, st grpc.ServerStreamingServer[wrapperspb.StringValue]) error {
	e.counted.Add(1)
	if strings.HasPrefix(in.GetValue(), "deaf") {
		// A handler that ignores what Send returns: the client has its status already.
		_ = st.Send(in)
		return nil
	}
	for i := range 3 {
		if err := st.Send(wrapperspb.String(fmt.Sprint(in.GetValue(), i))); err != nil {
			return err
		}
	}
	return nil
}

// syncBuffer is a log the server's goroutines write while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// records are the log's records whose message is msg.
func (s *syncBuffer) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(s.b.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("a log line that is not JSON: %q", line)
		}
		if m["msg"] == msg {
			out = append(out, m)
		}
	}
	return out
}

// served is an app with the Provider of User, a gRPC server on an in-memory listener, health public
// and test.Echo behind adminOnly unless setup registers otherwise, running, and a client of it.
type served struct {
	conn *grpc.ClientConn
	log  *syncBuffer
	http *bitetest.Client
	echo *echo
}

func serve(t *testing.T, o grpcbites.Options, setup func(srv *grpcbites.Server, e *echo)) *served {
	t.Helper()
	log := &syncBuffer{}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewJSONHandler(log, nil))})
	app.Provide(userOf)
	lis := bufconn.Listen(1 << 20)
	o.Listener = lis
	srv := grpcbites.New(app, o)
	e := &echo{}
	if setup == nil {
		setup = func(srv *grpcbites.Server, e *echo) {
			healthgrpc.RegisterHealthServer(srv.Public(), health.NewServer())
			srv.Require(adminOnly).RegisterService(&echoDesc, e)
		}
	}
	setup(srv, e)
	c := bitetest.New(t, app)
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &served{conn: conn, log: log, http: c, echo: e}
}

func withToken(tok string) context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+tok)
}

func TestAPublicServiceIsCalledWithoutACredential(t *testing.T) {
	s := serve(t, grpcbites.Options{}, nil)
	res, err := healthgrpc.NewHealthClient(s.conn).Check(context.Background(), &healthgrpc.HealthCheckRequest{})
	if err != nil || res.GetStatus() != healthgrpc.HealthCheckResponse_SERVING {
		t.Fatalf("Check = %v, %v; want SERVING", res, err)
	}
}

func TestAServiceBehindRequireRunsTheAppsPoliciesBeforeEachCall(t *testing.T) {
	s := serve(t, grpcbites.Options{}, nil)
	c := echoClient{s.conn}
	t.Run("a call with no token is Unauthenticated", func(t *testing.T) {
		_, err := c.Echo(context.Background(), "hi")
		if st := status.Convert(err); st.Code() != codes.Unauthenticated {
			t.Fatalf("got %v, want Unauthenticated", err)
		}
	})
	t.Run("a call with a token the Provider refuses is Unauthenticated with its message", func(t *testing.T) {
		_, err := c.Echo(withToken("eve"), "hi")
		if st := status.Convert(err); st.Code() != codes.Unauthenticated || st.Message() != "the token is not valid" {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("a call by a caller the policy refuses is PermissionDenied with the policy's message", func(t *testing.T) {
		_, err := c.Echo(withToken("bob"), "hi")
		if st := status.Convert(err); st.Code() != codes.PermissionDenied || st.Message() != "only an admin may call this" {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("a call by a caller the policy allows is served", func(t *testing.T) {
		got, err := c.Echo(withToken("ada"), "hi")
		if err != nil || got != "hi" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("a streaming call the policy refuses never reaches its handler", func(t *testing.T) {
		_, err := c.Count(withToken("bob"), "n")
		if status.Code(err) != codes.PermissionDenied || s.echo.counted.Load() != 0 {
			t.Fatalf("got %v, the handler ran %d times", err, s.echo.counted.Load())
		}
		got, err := c.Count(withToken("ada"), "n")
		if err != nil || len(got) != 3 {
			t.Fatalf("allowed: got %v, %v", got, err)
		}
	})
	t.Run("a service nobody registered is Unimplemented", func(t *testing.T) {
		err := s.conn.Invoke(context.Background(), "/test.Nobody/Call", wrapperspb.String(""), new(wrapperspb.StringValue))
		if status.Code(err) != codes.Unimplemented {
			t.Fatalf("got %v", err)
		}
	})
}

func TestAHandlersErrorIsTheStatusAnHTTPRouteWouldAnswer(t *testing.T) {
	s := serve(t, grpcbites.Options{}, func(srv *grpcbites.Server, e *echo) {
		srv.Public().RegisterService(&echoDesc, e)
	})
	c := echoClient{s.conn}
	for _, tc := range []struct {
		send string
		code codes.Code
		msg  string
	}{
		{"notfound", codes.NotFound, "no order 7"},
		{"limited", codes.ResourceExhausted, "slow down"},
		{"status", codes.Aborted, "try again"},
		{"wrapped", codes.Internal, "internal error"}, // wrapped downstream gRPC status never leaks internal wrapping text
		{"unlocated", codes.Internal, "internal error"},
		{"direct-internal", codes.Internal, "internal error"},
		{"direct-unknown", codes.Unknown, "unknown-detail"},
		{"boom", codes.Internal, "internal error"},
		{"panic", codes.Internal, "internal error"},
	} {
		t.Run(tc.send, func(t *testing.T) {
			_, err := c.Echo(context.Background(), tc.send)
			if st := status.Convert(err); st.Code() != tc.code || st.Message() != tc.msg {
				t.Fatalf("got %v %q, want %v %q", st.Code(), st.Message(), tc.code, tc.msg)
			}
		})
	}
	t.Run("located field errors are InvalidArgument with a BadRequest naming each", func(t *testing.T) {
		_, err := c.Echo(context.Background(), "invalid")
		st := status.Convert(err)
		if st.Code() != codes.InvalidArgument {
			t.Fatalf("got %v", err)
		}
		var got []string
		for _, d := range st.Details() {
			if br, ok := d.(*errdetails.BadRequest); ok {
				for _, v := range br.GetFieldViolations() {
					got = append(got, v.GetField()+": "+v.GetDescription())
				}
			}
		}
		if strings.Join(got, "; ") != "body.sku: must name a product; body.qty: must be at least 1" {
			t.Fatalf("violations %q", got)
		}
	})
	t.Run("an Internal leaks nothing to the client and logs the cause with the method", func(t *testing.T) {
		var found bool
		for _, r := range s.log.records(t, "grpc") {
			if r["method"] == "/test.Echo/Echo" && r["code"] == "Internal" && strings.Contains(fmt.Sprint(r["error"]), "password=hunter2") && r["level"] == "ERROR" {
				found = true
			}
		}
		if !found {
			t.Fatal("no ERROR record of the Internal with its cause")
		}
		panics := s.log.records(t, "bites: panic in a gRPC call; answered Internal")
		if len(panics) != 1 || !strings.Contains(fmt.Sprint(panics[0]["stack"]), "goroutine") {
			t.Fatalf("the panic's record: %v", panics)
		}
	})
}

func TestEachCallIsOneLogRecordWithItsMethodCodeDurationRequestIDAndTrace(t *testing.T) {
	log := &syncBuffer{}
	app := bites.New(bites.Options{
		Logger:       slog.New(slog.NewJSONHandler(log, nil)),
		TraceContext: bites.TraceContext{On: true},
	})
	app.Provide(userOf)
	lis := bufconn.Listen(1 << 20)
	srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
	srv.Require(adminOnly).RegisterService(&echoDesc, &echo{})
	bitetest.New(t, app)
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })

	ctx := metadata.AppendToOutgoingContext(withToken("ada"), "x-request-id", "req-42", "traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	got, err := echoClient{conn}.Echo(ctx, "trace")
	if err != nil || got != "true 4bf92f3577b34da6a3ce929d0e0e4736 req-42" {
		t.Fatalf("the handler saw %q, %v", got, err)
	}
	if _, err := (echoClient{conn}).Echo(withToken("bob"), "hi"); status.Code(err) != codes.PermissionDenied {
		t.Fatal(err)
	}
	recs := log.records(t, "grpc")
	if len(recs) != 2 {
		t.Fatalf("%d records, want 2", len(recs))
	}
	ok := recs[0]
	if ok["method"] != "/test.Echo/Echo" || ok["code"] != "OK" || ok["request_id"] != "req-42" || ok["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || (ok["span_id"] == "00f067aa0ba902b7" || ok["span_id"] == "0000000000000000") || ok["duration"] == nil || ok["order"] != "ord-9" {
		t.Fatalf("the allowed call's record: %v", ok)
	}
	denied := recs[1]
	if denied["code"] != "PermissionDenied" || !strings.HasPrefix(fmt.Sprint(denied["policy"]), "grpcbites_test.init.func1 (at grpcbites/grpcbites_test.go:") {
		t.Fatalf("the refused call's record: %v", denied)
	}
	handlerLogs := log.records(t, "from the handler")
	if len(handlerLogs) != 1 || handlerLogs[0]["method"] != "/test.Echo/Echo" || handlerLogs[0]["request_id"] != "req-42" {
		t.Fatalf("bites.Logger(ctx) in handler: %v, want method and request_id", handlerLogs)
	}
}

func TestTheServersLimitsAreOnByDefault(t *testing.T) {
	s := serve(t, grpcbites.Options{MaxRecvMsgSize: 1024}, func(srv *grpcbites.Server, e *echo) {
		srv.Public().RegisterService(&echoDesc, e)
	})
	c := echoClient{s.conn}
	if _, err := c.Echo(context.Background(), strings.Repeat("x", 2048)); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("a message over MaxRecvMsgSize: got %v, want ResourceExhausted", err)
	}
	big := metadata.AppendToOutgoingContext(context.Background(), "x-big", strings.Repeat("y", 10<<10))
	if _, err := c.Echo(big, "hi"); err == nil {
		t.Fatal("metadata over the default 8 KiB MaxHeaderListSize was served")
	}
	if _, err := c.Echo(context.Background(), "hi"); err != nil {
		t.Fatalf("a call within the limits: %v", err)
	}
}

func TestTheServerStopsWithTheApp(t *testing.T) {
	s := serve(t, grpcbites.Options{}, nil)
	h := healthgrpc.NewHealthClient(s.conn)
	if _, err := h.Check(context.Background(), &healthgrpc.HealthCheckRequest{}); err != nil {
		t.Fatal(err)
	}
	s.http.Shutdown()
	_, err := h.Check(context.Background(), &healthgrpc.HealthCheckRequest{})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("after the app's shutdown: got %v, want Unavailable", err)
	}
}

func ignoreEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func TestAContextErrorAnswersItsCodeWithAFixedMessageAndTheTextStaysInTheRecord(t *testing.T) {
	for _, tc := range []struct {
		send  string
		code  codes.Code
		msg   string
		level string
	}{
		{"deadline", codes.DeadlineExceeded, "the deadline was exceeded", "ERROR"},
		{"canceled", codes.Canceled, "the call was canceled", "ERROR"},
	} {
		t.Run(tc.send, func(t *testing.T) {
			s := serve(t, grpcbites.Options{}, func(srv *grpcbites.Server, e *echo) {
				srv.Public().RegisterService(&echoDesc, e)
			})
			_, err := echoClient{s.conn}.Echo(context.Background(), tc.send)
			if st := status.Convert(err); st.Code() != tc.code || st.Message() != tc.msg {
				t.Errorf("got %v %q, want %v %q", st.Code(), st.Message(), tc.code, tc.msg)
			}
			rs := s.log.records(t, "grpc")
			if len(rs) != 1 || rs[0]["level"] != tc.level || !strings.Contains(fmt.Sprint(rs[0]["error"]), "db-7.internal") {
				t.Errorf("records %v, want one at %s with the error's text", rs, tc.level)
			}
		})
	}
}

// The client's own deadline is not the server's fault: the record is at Info, as an HTTP route logs
// nothing for a client that is gone.
func TestAContextErrorOfACallThatIsItselfOverIsNotLoggedAtError(t *testing.T) {
	s := serve(t, grpcbites.Options{}, func(srv *grpcbites.Server, e *echo) {
		srv.Public().RegisterService(&echoDesc, e)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := (echoClient{s.conn}).Echo(ctx, "wait"); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("got %v", err)
	}
	var rs []map[string]any
	for until := time.Now().Add(5 * time.Second); len(rs) == 0 && time.Now().Before(until); time.Sleep(time.Millisecond) {
		rs = s.log.records(t, "grpc")
	}
	if len(rs) != 1 || rs[0]["level"] != "INFO" || !strings.Contains(fmt.Sprint(rs[0]["error"]), "db-7.internal") {
		t.Fatalf("records %v, want one at INFO with the error's text", rs)
	}
}

func TestUnauthenticatedUnaryCallRejectsBeforeUnmarshalingAndChecksOnceWhenAllowed(t *testing.T) {
	var decCalls, providerCalls atomic.Int64
	app := bites.New(bites.Options{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	app.Provide(func(_ context.Context, tok bites.BearerCredential) (User, error) {
		providerCalls.Add(1)
		return userOf(context.Background(), tok)
	})
	lis := bufconn.Listen(1 << 20)
	srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
	desc := grpc.ServiceDesc{
		ServiceName: "test.Echo",
		HandlerType: (*EchoServer)(nil),
		Methods: []grpc.MethodDesc{{
			MethodName: "Echo",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				decCalls.Add(1)
				return echoHandler(srv, ctx, dec, interceptor)
			},
		}},
	}
	srv.Require(adminOnly).RegisterService(&desc, &echo{})
	bitetest.New(t, app)

	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c := echoClient{conn}

	if _, err := c.Echo(context.Background(), "unauth"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unauthenticated call: got %v, want Unauthenticated", err)
	}
	if decCalls.Load() != 0 {
		t.Fatalf("dec(in) ran %d times on unauthenticated call, want 0", decCalls.Load())
	}

	got, err := c.Echo(withToken("ada"), "ok")
	if err != nil || got != "ok" {
		t.Fatalf("authenticated call: got %q, %v", got, err)
	}
	if decCalls.Load() != 1 || providerCalls.Load() != 1 {
		t.Fatalf("after one allowed call: decCalls=%d providerCalls=%d, want 1 and 1", decCalls.Load(), providerCalls.Load())
	}
}

func TestMaxSendMsgSizeAndMaxConnsAreEnforced(t *testing.T) {
	t.Run("MaxSendMsgSize refuses oversized response", func(t *testing.T) {
		s := serve(t, grpcbites.Options{MaxSendMsgSize: 128}, func(srv *grpcbites.Server, e *echo) {
			srv.Public().RegisterService(&echoDesc, e)
		})
		if _, err := (echoClient{s.conn}).Echo(context.Background(), strings.Repeat("z", 256)); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("oversized response: got %v, want ResourceExhausted", err)
		}
	})
	t.Run("MaxConns limits simultaneous connections and releases on close", func(t *testing.T) {
		app := bites.New(bites.Options{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
		lis := bufconn.Listen(1 << 20)
		srv := grpcbites.New(app, grpcbites.Options{Listener: lis, MaxConns: 1})
		srv.Public().RegisterService(&echoDesc, &echo{})
		bitetest.New(t, app)

		dial := func() (*grpc.ClientConn, echoClient) {
			conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				t.Fatal(err)
			}
			return conn, echoClient{conn}
		}
		conn1, c1 := dial()
		if got, err := c1.Echo(context.Background(), "one"); err != nil || got != "one" {
			t.Fatalf("first connection: %q, %v", got, err)
		}
		conn2, c2 := dial()
		defer conn2.Close()
		ctx2, cancel2 := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel2()
		if _, err := c2.Echo(ctx2, "two"); status.Code(err) != codes.DeadlineExceeded {
			t.Fatalf("second connection while first holds MaxConns=1: got %v, want DeadlineExceeded", err)
		}
		// Closing conn1 frees the slot so conn2 succeeds.
		conn1.Close()
		ctx3, cancel3 := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel3()
		if got, err := c2.Echo(ctx3, "two"); err != nil || got != "two" {
			t.Fatalf("second connection after first closed: %q, %v", got, err)
		}
	})
}

func TestReflectionRegisterCompilesAndServesServiceList(t *testing.T) {
	s := serve(t, grpcbites.Options{}, func(srv *grpcbites.Server, e *echo) {
		srv.Public().RegisterService(&echoDesc, e)
		reflection.Register(srv.Public())
	})
	st, err := reflectionpb.NewServerReflectionClient(s.conn).ServerReflectionInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Send(&reflectionpb.ServerReflectionRequest{
		MessageRequest: &reflectionpb.ServerReflectionRequest_ListServices{ListServices: "*"},
	}); err != nil {
		t.Fatal(err)
	}
	resp, err := st.Recv()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, svc := range resp.GetListServicesResponse().GetService() {
		names = append(names, svc.GetName())
	}
	var hasEcho bool
	for _, n := range names {
		if n == "test.Echo" {
			hasEcho = true
		}
	}
	if !hasEcho {
		t.Fatalf("reflection listed %v, want test.Echo among them", names)
	}
	_ = st.CloseSend()
}

type closeTrackingListener struct {
	net.Listener
	closed atomic.Bool
}

func (l *closeTrackingListener) Close() error {
	l.closed.Store(true)
	return l.Listener.Close()
}

func TestTwoServersWithOptionsListenerCoexistAndListenerClosesOnFailedRegistration(t *testing.T) {
	t.Run("two servers with Options.Listener get unique Component names and both serve", func(t *testing.T) {
		app := bites.New(bites.Options{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
		lis1 := bufconn.Listen(1 << 20)
		lis2 := bufconn.Listen(1 << 20)
		s1 := grpcbites.New(app, grpcbites.Options{Listener: lis1})
		s2 := grpcbites.New(app, grpcbites.Options{Listener: lis2})
		s1.Public().RegisterService(&echoDesc, &echo{})
		s2.Public().RegisterService(&echoDesc, &echo{})
		bitetest.New(t, app)

		for i, lis := range []*bufconn.Listener{lis1, lis2} {
			conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			got, err := (echoClient{conn}).Echo(context.Background(), fmt.Sprintf("srv%d", i+1))
			if err != nil || got != fmt.Sprintf("srv%d", i+1) {
				t.Fatalf("server %d: got %q, %v", i+1, got, err)
			}
		}
	})
	t.Run("Options.Listener is closed if New fails during app.Manage after Check", func(t *testing.T) {
		app := bites.New(bites.Options{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
		if err := app.Check(); err != nil {
			t.Fatal(err)
		}
		ln := &closeTrackingListener{Listener: bufconn.Listen(1024)}
		func() {
			defer func() { _ = recover() }()
			grpcbites.New(app, grpcbites.Options{Listener: ln})
		}()
		if !ln.closed.Load() {
			t.Fatal("Options.Listener was not closed when New panicked in app.Manage")
		}
	})
}

type wedgedEcho struct {
	entered chan struct{}
	unblock chan struct{}
}

func (w *wedgedEcho) Echo(_ context.Context, in *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	close(w.entered)
	<-w.unblock
	return in, nil
}

func (w *wedgedEcho) Count(*wrapperspb.StringValue, grpc.ServerStreamingServer[wrapperspb.StringValue]) error {
	return nil
}

type failingAcceptListener struct {
	addr net.Addr
	err  error
}

func (l *failingAcceptListener) Accept() (net.Conn, error) { return nil, l.err }
func (l *failingAcceptListener) Close() error              { return nil }
func (l *failingAcceptListener) Addr() net.Addr            { return l.addr }

func TestShutdownDoesNotDeadlockOnWedgedHandlerAndSurfacesFatalServeFailure(t *testing.T) {
	t.Run("wedged handler ignoring ctx.Done does not deadlock shutdown", func(t *testing.T) {
		app := bites.New(bites.Options{
			Logger:        slog.New(slog.NewJSONHandler(io.Discard, nil)),
			ShutdownGrace: 200 * time.Millisecond,
		})
		grpcLis := bufconn.Listen(1 << 20)
		srv := grpcbites.New(app, grpcbites.Options{Listener: grpcLis})
		wedged := &wedgedEcho{entered: make(chan struct{}), unblock: make(chan struct{})}
		t.Cleanup(func() { close(wedged.unblock) })
		srv.Public().RegisterService(&echoDesc, wedged)

		httpLis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		serveCtx, cancelServe := context.WithCancel(context.Background())
		serveErr := make(chan error, 1)
		go func() {
			serveErr <- app.Serve(serveCtx, httpLis)
		}()

		conn, err := grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return grpcLis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		go func() {
			_, _ = (echoClient{conn}).Echo(context.Background(), "stick")
		}()

		select {
		case <-wedged.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("wedged handler never started")
		}

		cancelServe()

		select {
		case err := <-serveErr:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Serve returned %v, want error wrapping DeadlineExceeded", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("shutdown deadlocked on wedged handler")
		}
	})

	t.Run("fatal gRPC Serve failure stops the app instead of leaving a zombie", func(t *testing.T) {
		app := bites.New(bites.Options{
			Logger:        slog.New(slog.NewJSONHandler(io.Discard, nil)),
			ShutdownGrace: time.Second,
		})
		fatal := errors.New("fatal accept failure")
		grpcLis := &failingAcceptListener{addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9090}, err: fatal}
		srv := grpcbites.New(app, grpcbites.Options{Listener: grpcLis})
		srv.Public().RegisterService(&echoDesc, &echo{})

		httpLis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		serveErr := make(chan error, 1)
		go func() {
			serveErr <- app.Serve(context.Background(), httpLis)
		}()

		select {
		case err := <-serveErr:
			if err == nil || !strings.Contains(err.Error(), "fatal accept failure") {
				t.Fatalf("Serve returned %v, want fatal accept failure", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("app stayed alive as a zombie after fatal gRPC Serve failure")
		}
	})

	t.Run("Options.Listener is closed when an earlier Component fails to start", func(t *testing.T) {
		app := bites.New(bites.Options{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
		app.Manage(bites.Service{
			Name:  "broken",
			Start: func(context.Context) error { return errors.New("broken start") },
		})
		ln := &closeTrackingListener{Listener: bufconn.Listen(1024)}
		grpcbites.New(app, grpcbites.Options{Listener: ln})

		httpLis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if err := app.Serve(context.Background(), httpLis); err == nil || !strings.Contains(err.Error(), "broken start") {
			t.Fatalf("Serve = %v, want broken start", err)
		}
		if !ln.closed.Load() {
			t.Fatal("Options.Listener was leaked when an earlier Component failed to start")
		}
	})
}

func TestHandlerErrorCodeErrorMapperFieldCapTraceContextClockAndGuardSingleLog(t *testing.T) {
	t.Run("StatusError.WithCode, ErrorMapper, field cap, explicit bites precedence, and Unknown/Internal logging", func(t *testing.T) {
		log := &syncBuffer{}
		app := bites.New(bites.Options{
			Logger: slog.New(slog.NewJSONHandler(log, nil)),
			ErrorMapper: func(err error) *bites.StatusError {
				if errors.Is(err, errForeignNotFound) {
					return bites.NotFound("row not found").WithCode("ROW_MISSING")
				}
				return nil
			},
		})
		lis := bufconn.Listen(1 << 20)
		srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
		srv.Public().RegisterService(&echoDesc, &echo{})
		bitetest.New(t, app)
		conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		c := echoClient{conn}

		reasonOf := func(err error) string {
			for _, d := range status.Convert(err).Details() {
				if ei, ok := d.(*errdetails.ErrorInfo); ok && ei.GetDomain() == "bites" {
					return ei.GetReason()
				}
			}
			return ""
		}

		// StatusError.WithCode reaches ErrorInfo.
		if _, err := c.Echo(context.Background(), "coded"); status.Code(err) != codes.Aborted || reasonOf(err) != "ORDER_EXISTS" {
			t.Fatalf("coded: err=%v reason=%q, want Aborted + ORDER_EXISTS", err, reasonOf(err))
		}
		// Options.ErrorMapper maps foreign errors and preserves WithCode.
		if _, err := c.Echo(context.Background(), "mapped"); status.Code(err) != codes.NotFound || status.Convert(err).Message() != "row not found" || reasonOf(err) != "ROW_MISSING" {
			t.Fatalf("mapped: err=%v reason=%q, want NotFound + ROW_MISSING", err, reasonOf(err))
		}
		// Explicit bites.StatusError wins over joined downstream gRPC status.
		if _, err := c.Echo(context.Background(), "joined-status"); status.Code(err) != codes.NotFound || reasonOf(err) != "MISSING" {
			t.Fatalf("joined-status: err=%v reason=%q, want NotFound + MISSING", err, reasonOf(err))
		}
		// Located field violations are capped at 20.
		if _, err := c.Echo(context.Background(), "manyfields"); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("manyfields: err=%v, want InvalidArgument", err)
		} else {
			var n int
			for _, d := range status.Convert(err).Details() {
				if br, ok := d.(*errdetails.BadRequest); ok {
					n = len(br.GetFieldViolations())
				}
			}
			if n != 20 {
				t.Fatalf("manyfields violations = %d, want 20", n)
			}
		}
		// Direct Internal and Unknown log at ERROR with their cause.
		_, _ = c.Echo(context.Background(), "direct-internal")
		_, _ = c.Echo(context.Background(), "direct-unknown")
		var sawInternal, sawUnknown bool
		for _, r := range log.records(t, "grpc") {
			if r["level"] == "ERROR" && strings.Contains(fmt.Sprint(r["error"]), "secret-internal-detail") {
				sawInternal = true
			}
			if r["level"] == "ERROR" && strings.Contains(fmt.Sprint(r["error"]), "unknown-detail") {
				sawUnknown = true
			}
		}
		if !sawInternal || !sawUnknown {
			t.Fatalf("expected ERROR logs for direct Internal (%v) and Unknown (%v)", sawInternal, sawUnknown)
		}
	})

	t.Run("zero TraceContext ignores traceparent and TraceContext.Begin starts root trace", func(t *testing.T) {
		// Zero TraceContext ignores incoming traceparent.
		sOff := serve(t, grpcbites.Options{}, func(srv *grpcbites.Server, e *echo) {
			srv.Public().RegisterService(&echoDesc, e)
		})
		ctx := metadata.AppendToOutgoingContext(context.Background(), "traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
		got, err := (echoClient{sOff.conn}).Echo(ctx, "trace")
		if err != nil || !strings.HasPrefix(got, "false ") {
			t.Fatalf("zero TraceContext saw %q, %v; want false (no trace)", got, err)
		}
		if recs := sOff.log.records(t, "grpc"); len(recs) != 1 || recs[0]["trace_id"] != nil {
			t.Fatalf("zero TraceContext logged trace_id: %v", recs)
		}

		// TraceContext{Begin: true} starts a root trace when none was sent.
		log := &syncBuffer{}
		app := bites.New(bites.Options{
			Logger:       slog.New(slog.NewJSONHandler(log, nil)),
			TraceContext: bites.TraceContext{Begin: true},
		})
		lis := bufconn.Listen(1 << 20)
		srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
		srv.Public().RegisterService(&echoDesc, &echo{})
		bitetest.New(t, app)
		conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		got2, err := (echoClient{conn}).Echo(context.Background(), "trace")
		if err != nil || !strings.HasPrefix(got2, "true ") {
			t.Fatalf("TraceContext.Begin saw %q, %v; want true + root trace id", got2, err)
		}
		if recs := log.records(t, "grpc"); len(recs) != 1 || recs[0]["trace_id"] == nil || recs[0]["span_id"] == nil {
			t.Fatalf("TraceContext.Begin did not log root trace: %v", recs)
		}
	})

	t.Run("fake Clock measures duration and Guard 5xx logs once", func(t *testing.T) {
		clk := bitetest.NewClock()
		log := &syncBuffer{}
		app := bites.New(bites.Options{
			Clock:  clk,
			Logger: slog.New(slog.NewJSONHandler(log, nil)),
		})
		lis := bufconn.Listen(1 << 20)
		srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
		boomPolicy := bites.Allow(func(_ context.Context, _ struct{}) error {
			return errors.New("idp down")
		})
		srv.Require(boomPolicy).RegisterService(&echoDesc, &echo{})
		bitetest.New(t, app)
		conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := (echoClient{conn}).Echo(context.Background(), "hi"); status.Code(err) != codes.Internal {
			t.Fatalf("got %v, want Internal", err)
		}
		if dup := log.records(t, "bites: guard error"); len(dup) != 0 {
			t.Fatalf("Guard 5xx double-logged 'bites: guard error': %v", dup)
		}
		recs := log.records(t, "grpc")
		if len(recs) != 1 || recs[0]["level"] != "ERROR" || !strings.Contains(fmt.Sprint(recs[0]["error"]), "idp down") || recs[0]["duration"] != float64(0) {
			t.Fatalf("want one ERROR grpc record with fake-clock duration 0: %v", recs)
		}
	})
}

// rawCodec sends the bytes it is given as the message, so a client can send what is not protobuf.
type rawCodec struct{}

func (rawCodec) Marshal(v any) ([]byte, error)   { return v.([]byte), nil }
func (rawCodec) Unmarshal(b []byte, v any) error { *(v.(*[]byte)) = b; return nil }
func (rawCodec) Name() string                    { return "proto" }

// oneRecord is the one "grpc" record of the call just made, which must have code. The record is
// written after the client may have its status, so it is waited for.
func oneRecord(t *testing.T, log *syncBuffer, code codes.Code) map[string]any {
	t.Helper()
	var recs []map[string]any
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if recs = log.records(t, "grpc"); len(recs) > 0 {
			break
		}
	}
	time.Sleep(20 * time.Millisecond) // a second record would follow at once
	recs = log.records(t, "grpc")
	if len(recs) != 1 {
		t.Fatalf("%d records, want 1: %v", len(recs), recs)
	}
	if recs[0]["code"] != code.String() {
		t.Fatalf("the record has code %v, want %v: %v", recs[0]["code"], code, recs[0])
	}
	return recs[0]
}

// bothRegistrars runs f against test.Echo public and behind a policy, whose unary paths differ.
func bothRegistrars(t *testing.T, o grpcbites.Options, f func(t *testing.T, s *served, ctx context.Context)) {
	t.Run("public", func(t *testing.T) {
		f(t, serve(t, o, func(srv *grpcbites.Server, e *echo) { srv.Public().RegisterService(&echoDesc, e) }), context.Background())
	})
	t.Run("required", func(t *testing.T) {
		f(t, serve(t, o, func(srv *grpcbites.Server, e *echo) { srv.Require(adminOnly).RegisterService(&echoDesc, e) }), withToken("ada"))
	})
}

func TestAResponseOverMaxSendMsgSizeIsOneRecordWithCodeResourceExhausted(t *testing.T) {
	bothRegistrars(t, grpcbites.Options{MaxSendMsgSize: 128}, func(t *testing.T, s *served, ctx context.Context) {
		if _, err := (echoClient{s.conn}).Echo(ctx, strings.Repeat("z", 256)); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("got %v, want ResourceExhausted", err)
		}
		oneRecord(t, s.log, codes.ResourceExhausted)
	})
}

func TestARequestOverMaxRecvMsgSizeIsOneRecordWithCodeResourceExhausted(t *testing.T) {
	bothRegistrars(t, grpcbites.Options{MaxRecvMsgSize: 128}, func(t *testing.T, s *served, ctx context.Context) {
		if _, err := (echoClient{s.conn}).Echo(ctx, strings.Repeat("z", 256)); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("got %v, want ResourceExhausted", err)
		}
		if rec := oneRecord(t, s.log, codes.ResourceExhausted); rec["level"] != "INFO" {
			t.Errorf("a message over the limit is the client's: level %v, want INFO", rec["level"])
		}
	})
}

func TestARequestThatDoesNotUnmarshalIsOneRecordWithTheCodeTheClientGot(t *testing.T) {
	bothRegistrars(t, grpcbites.Options{}, func(t *testing.T, s *served, ctx context.Context) {
		var out []byte
		err := s.conn.Invoke(ctx, "/test.Echo/Echo", []byte{0xff, 0xff, 0xff}, &out, grpc.ForceCodec(rawCodec{}))
		if status.Code(err) != codes.Internal {
			t.Fatalf("got %v, want Internal", err)
		}
		if rec := oneRecord(t, s.log, codes.Internal); rec["level"] != "ERROR" || !strings.Contains(fmt.Sprint(rec["error"]), "unmarshal") {
			t.Errorf("an Internal is at ERROR with what failed: %v", rec)
		}
	})
}

func TestAStreamsTransportFailureIsOneRecordWithTheCodeTheClientGot(t *testing.T) {
	for name, o := range map[string]grpcbites.Options{
		"a request over MaxRecvMsgSize":                          {MaxRecvMsgSize: 128},
		"a send over MaxSendMsgSize the handler does not return": {MaxSendMsgSize: 128},
	} {
		t.Run(name, func(t *testing.T) {
			bothRegistrars(t, o, func(t *testing.T, s *served, ctx context.Context) {
				if _, err := (echoClient{s.conn}).Count(ctx, "deaf"+strings.Repeat("z", 256)); status.Code(err) != codes.ResourceExhausted {
					t.Fatalf("got %v, want ResourceExhausted", err)
				}
				oneRecord(t, s.log, codes.ResourceExhausted)
			})
		})
	}
}

func TestACallTheHandlerAnswersIsStillOneRecordNotTwo(t *testing.T) {
	bothRegistrars(t, grpcbites.Options{}, func(t *testing.T, s *served, ctx context.Context) {
		if _, err := (echoClient{s.conn}).Echo(ctx, "hi"); err != nil {
			t.Fatal(err)
		}
		oneRecord(t, s.log, codes.OK)
	})
}

func TestACallAPolicyRefusesIsStillOneRecordNamingThePolicy(t *testing.T) {
	s := serve(t, grpcbites.Options{}, nil)
	if _, err := (echoClient{s.conn}).Echo(withToken("bob"), "hi"); status.Code(err) != codes.PermissionDenied {
		t.Fatal(err)
	}
	if rec := oneRecord(t, s.log, codes.PermissionDenied); rec["policy"] == nil {
		t.Errorf("the record names no policy: %v", rec)
	}
}

func TestAHandlersContextHasNoDeadlineWhenTheClientSentNone(t *testing.T) {
	log := &syncBuffer{}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewJSONHandler(log, nil)), Limits: bites.Limits{HandlerTimeout: 200 * time.Millisecond}})
	lis := bufconn.Listen(1 << 20)
	srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
	e := &deadlineEcho{has: make(chan bool, 1)}
	srv.Public().RegisterService(&echoDesc, e)
	bitetest.New(t, app)
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := (echoClient{conn}).Echo(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if <-e.has {
		t.Error("the handler's context has a deadline: the docs say a client's is the only one")
	}
}

type deadlineEcho struct {
	echo
	has chan bool
}

func (e *deadlineEcho) Echo(ctx context.Context, in *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	_, ok := ctx.Deadline()
	e.has <- ok
	return in, nil
}

// A hand-written desc may describe a method as a stream with neither direction, which grpc-go calls
// with no stream interceptor: it runs the service's policies and is logged as any call is.
func TestAStreamWithNeitherDirectionRunsThePoliciesAndIsLogged(t *testing.T) {
	var ran atomic.Bool
	desc := echoDesc
	desc.Streams = []grpc.StreamDesc{{StreamName: "Plain", Handler: func(_ any, st grpc.ServerStream) error {
		ran.Store(true)
		in := new(wrapperspb.StringValue)
		if err := st.RecvMsg(in); err != nil {
			return err
		}
		return st.SendMsg(in)
	}}}
	s := serve(t, grpcbites.Options{}, func(srv *grpcbites.Server, e *echo) { srv.Require(adminOnly).RegisterService(&desc, e) })
	out := new(wrapperspb.StringValue)
	if err := s.conn.Invoke(withToken("bob"), "/test.Echo/Plain", wrapperspb.String("hi"), out); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("got %v, want PermissionDenied", err)
	}
	if ran.Load() {
		t.Fatal("the handler ran for a caller the policy refuses")
	}
	oneRecord(t, s.log, codes.PermissionDenied)
}

// closeSignal is a listener that says when it was closed: the gRPC server has stopped accepting.
type closeSignal struct {
	*bufconn.Listener
	once   sync.Once
	closed chan struct{}
}

func newCloseSignal() *closeSignal {
	return &closeSignal{Listener: bufconn.Listen(1 << 20), closed: make(chan struct{})}
}

func (l *closeSignal) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

func dial(t *testing.T, lis interface {
	DialContext(context.Context) (net.Conn, error)
}) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func await[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatalf("%s did not happen in 3 seconds", what)
		panic("unreachable")
	}
}

// shutDown drains s on its own goroutine; Shutdown fails the test when the drain ends with an
// error.
func shutDown(c *bitetest.Client) <-chan struct{} {
	done := make(chan struct{})
	go func() { defer close(done); c.Shutdown() }()
	return done
}

func TestANewCallDuringTheShutdownDelayIsAnswered(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, ShutdownDelay: 5 * time.Second, Logger: slog.New(slog.DiscardHandler)})
	lis := newCloseSignal()
	srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
	healthgrpc.RegisterHealthServer(srv.Public(), health.NewServer())
	c := bitetest.New(t, app)
	armed := clk.Pending()
	done := shutDown(c)
	for deadline := time.Now().Add(3 * time.Second); clk.Pending() <= armed; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the shutdown delay never started")
		}
	}
	// A new connection, so the listener is what answers.
	if _, err := healthgrpc.NewHealthClient(dial(t, lis)).Check(context.Background(), &healthgrpc.HealthCheckRequest{}); err != nil {
		t.Fatalf("a call during the shutdown delay: %v", err)
	}
	select {
	case <-lis.closed:
		t.Fatal("the gRPC listener closed during the shutdown delay")
	default:
	}
	clk.Advance(5 * time.Second)
	await(t, "the gRPC listener closing", lis.closed)
	await(t, "the shutdown", done)
}

// heldEcho is test.Echo whose unary call ends when the test says.
type heldEcho struct {
	echo
	entered, release chan struct{}
}

func (e *heldEcho) Echo(ctx context.Context, in *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	close(e.entered)
	select {
	case <-e.release:
		return in, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// The gRPC drain runs beside the HTTP drain: were it to begin once the requests were over, one slow
// request would spend the grace and every gRPC call would then be cut with no GOAWAY. A live
// Registrar changes nothing for a unary call.
func TestTheGRPCDrainRunsWhileAnHTTPRequestHoldsTheDrain(t *testing.T) {
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	entered, release := make(chan struct{}), make(chan struct{})
	app.Public().Get("/slow", func(context.Context, struct{}) (bites.NoContent, error) {
		close(entered)
		<-release
		return bites.NoContent{}, nil
	})
	lis := newCloseSignal()
	srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
	e := &heldEcho{entered: make(chan struct{}), release: make(chan struct{})}
	srv.Public().Live().Live().RegisterService(&echoDesc, e)
	c := bitetest.New(t, app)

	answered := make(chan struct{})
	go func() { defer close(answered); c.Get("/slow").Expect(204) }()
	await(t, "the HTTP request", entered)
	called := make(chan error, 1)
	go func() {
		_, err := echoClient{dial(t, lis)}.Echo(context.Background(), "hi")
		called <- err
	}()
	await(t, "the gRPC call", e.entered)

	done := shutDown(c)
	await(t, "the gRPC server refusing new connections while the HTTP request is in flight", lis.closed)
	close(e.release)
	if err := await(t, "the gRPC call's answer", called); err != nil {
		t.Fatalf("the call in flight: %v", err)
	}
	close(release)
	await(t, "the HTTP request's answer", answered)
	await(t, "the shutdown", done)
}

// wantCut reads st until it ends and requires the status of a live stream the drain cut.
func wantCut(t *testing.T, st grpc.ClientStream) {
	t.Helper()
	ended := make(chan error, 1)
	go func() {
		for {
			if err := st.RecvMsg(new(wrapperspb.StringValue)); err != nil {
				ended <- err
				return
			}
		}
	}()
	if err := await(t, "the end of the stream", ended); status.Code(err) != codes.Unavailable {
		t.Fatalf("a cut live stream: %v, want Unavailable", err)
	}
}

func TestAClientWatchingHealthDoesNotHoldTheShutdown(t *testing.T) {
	s := serve(t, grpcbites.Options{}, nil)
	w, err := healthgrpc.NewHealthClient(s.conn).Watch(context.Background(), &healthgrpc.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Recv(); err != nil {
		t.Fatal(err)
	}
	// The default grace is 25 s and Shutdown waits 5 s: a Watch that held the drain fails here.
	await(t, "the shutdown", shutDown(s.http))
	if _, err := w.Recv(); status.Code(err) != codes.Unavailable {
		t.Fatalf("Watch ended with %v, want Unavailable", err)
	}
	rec := oneRecord(t, s.log, codes.Unavailable)
	if rec["level"] != "INFO" {
		t.Fatalf("the record of a cut live stream is at %v: %v", rec["level"], rec)
	}
}

func TestAClientWithAnOpenReflectionStreamDoesNotHoldTheShutdown(t *testing.T) {
	s := serve(t, grpcbites.Options{}, func(srv *grpcbites.Server, _ *echo) { reflection.Register(srv.Public()) })
	for _, name := range []string{"grpc.reflection.v1.ServerReflection", "grpc.reflection.v1alpha.ServerReflection"} {
		desc := &grpc.StreamDesc{StreamName: "ServerReflectionInfo", ServerStreams: true, ClientStreams: true}
		st, err := s.conn.NewStream(context.Background(), desc, "/"+name+"/ServerReflectionInfo")
		if err != nil {
			t.Fatal(err)
		}
		// The two versions have one wire format.
		if err := st.SendMsg(&reflectionpb.ServerReflectionRequest{MessageRequest: &reflectionpb.ServerReflectionRequest_ListServices{}}); err != nil {
			t.Fatal(err)
		}
		if err := st.RecvMsg(new(reflectionpb.ServerReflectionResponse)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := st.RecvMsg(new(reflectionpb.ServerReflectionResponse)); status.Code(err) != codes.Unavailable {
				t.Errorf("%s ended with %v, want Unavailable", name, err)
			}
		})
	}
	await(t, "the shutdown", shutDown(s.http))
}

// follower is test.Streams. saw receives what a handler saw as its stream ended.
type follower struct {
	saw     chan error
	release chan struct{}
}

func (f *follower) Follow(in *wrapperspb.StringValue, st grpc.ServerStreamingServer[wrapperspb.StringValue]) error {
	if err := st.Send(wrapperspb.String("following")); err != nil {
		return err
	}
	ctx := st.Context()
	select {
	case <-ctx.Done():
	case <-f.release:
		f.saw <- ctx.Err()
		return st.Send(wrapperspb.String("released"))
	}
	f.saw <- context.Cause(ctx)
	switch in.GetValue() {
	case "nil":
		return nil
	case "cause":
		return fmt.Errorf("following: %w", context.Cause(ctx))
	case "canceled":
		return status.Error(codes.Canceled, "the stream has ended")
	case "notfound":
		return bites.NotFound("the order is gone")
	}
	return ctx.Err()
}

func (f *follower) Talk(st grpc.BidiStreamingServer[wrapperspb.StringValue, wrapperspb.StringValue]) error {
	for {
		in, err := st.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			f.saw <- err
			return fmt.Errorf("talking: %w", err)
		}
		if err := st.Send(in); err != nil {
			return err
		}
		if in.GetValue() == "dynamic" {
			// A service built from descriptors, a proxy, receives into a dynamicpb message.
			m := dynamicpb.NewMessage((&wrapperspb.StringValue{}).ProtoReflect().Descriptor())
			if err := st.RecvMsg(m); err != nil {
				return err
			}
			if err := st.Send(wrapperspb.String("got " + m.Get(m.Descriptor().Fields().ByName("value")).String())); err != nil {
				return err
			}
		}
	}
}

func streamsServed(t *testing.T, live bool) (*served, *follower, *closeSignal) {
	t.Helper()
	lis := newCloseSignal()
	log := &syncBuffer{}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewJSONHandler(log, nil))})
	srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
	f := &follower{saw: make(chan error, 1), release: make(chan struct{})}
	r := srv.Public()
	if live {
		r = r.Live()
	}
	r.RegisterService(&streamsDesc, f)
	c := bitetest.New(t, app)
	return &served{conn: dial(t, lis), log: log, http: c}, f, lis
}

func TestALiveStreamIsCancelledWhenTheDrainStartsAndItsClientGetsUnavailable(t *testing.T) {
	for _, returns := range []string{"ctx.Err()", "cause", "nil", "canceled"} {
		t.Run("the handler returns "+returns, func(t *testing.T) {
			s, f, _ := streamsServed(t, true)
			st, err := openStream(context.Background(), s.conn, "Follow", returns)
			if err != nil {
				t.Fatal(err)
			}
			done := shutDown(s.http)
			if cause := await(t, "the cancel of the stream", f.saw); !errors.Is(cause, bites.ErrServerClosed) {
				t.Fatalf("the cause is %v, want ErrServerClosed", cause)
			}
			wantCut(t, st)
			await(t, "the shutdown", done)
			if rec := oneRecord(t, s.log, codes.Unavailable); rec["level"] != "INFO" {
				t.Fatalf("the record of a cut live stream: %v", rec)
			}
		})
	}
	t.Run("a status of the handler's own is kept", func(t *testing.T) {
		s, f, _ := streamsServed(t, true)
		st, err := openStream(context.Background(), s.conn, "Follow", "notfound")
		if err != nil {
			t.Fatal(err)
		}
		done := shutDown(s.http)
		await(t, "the cancel of the stream", f.saw)
		if err := st.RecvMsg(new(wrapperspb.StringValue)); status.Code(err) != codes.NotFound {
			t.Fatalf("got %v, want NotFound", err)
		}
		await(t, "the shutdown", done)
	})
}

// A cancelled context alone does not end a Recv, which grpc-go ends only with the stream.
func TestALiveStreamWaitingForItsClientsNextMessageEndsWhenTheDrainStarts(t *testing.T) {
	s, f, _ := streamsServed(t, true)
	st, err := openStream(context.Background(), s.conn, "Talk", "hi")
	if err != nil {
		t.Fatal(err)
	}
	done := shutDown(s.http)
	if err := await(t, "the end of the handler's Recv", f.saw); !errors.Is(err, bites.ErrServerClosed) || status.Code(err) != codes.Unavailable {
		t.Fatalf("Recv returned %v, want Unavailable wrapping ErrServerClosed", err)
	}
	wantCut(t, st)
	await(t, "the shutdown", done)
}

func TestALiveStreamReceivesEachMessageWholeIntoWhatTheHandlerGave(t *testing.T) {
	s, _, _ := streamsServed(t, true)
	st, err := openStream(context.Background(), s.conn, "Talk", "dynamic")
	if err != nil {
		t.Fatal(err)
	}
	// The third message is shorter than the first, so what a reused message kept would show.
	for _, m := range []struct{ send, want string }{{"a longer one", "got a longer one"}, {"x", "x"}} {
		if err := st.SendMsg(wrapperspb.String(m.send)); err != nil {
			t.Fatal(err)
		}
		out := new(wrapperspb.StringValue)
		if err := st.RecvMsg(out); err != nil || out.GetValue() != m.want {
			t.Fatalf("got %q, %v, want %q", out.GetValue(), err, m.want)
		}
	}
	if err := st.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if err := st.RecvMsg(new(wrapperspb.StringValue)); !errors.Is(err, io.EOF) {
		t.Fatalf("the stream ended with %v, want OK", err)
	}
}

func TestAStreamThatIsNotLiveDrainsWithinTheGrace(t *testing.T) {
	s, f, lis := streamsServed(t, false)
	st, err := openStream(context.Background(), s.conn, "Follow", "")
	if err != nil {
		t.Fatal(err)
	}
	done := shutDown(s.http)
	await(t, "the gRPC drain", lis.closed)
	close(f.release)
	out := new(wrapperspb.StringValue)
	if err := st.RecvMsg(out); err != nil || out.GetValue() != "released" {
		t.Fatalf("a stream in flight: %q, %v", out.GetValue(), err)
	}
	if err := await(t, "the handler", f.saw); err != nil {
		t.Fatalf("its context was cancelled: %v", err)
	}
	if err := st.RecvMsg(out); !errors.Is(err, io.EOF) {
		t.Fatalf("the stream ended with %v, want OK", err)
	}
	await(t, "the shutdown", done)
}
