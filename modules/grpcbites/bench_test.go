package grpcbites_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/grpcbites"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The allocations of one unary call, client and server in one process on an in-memory listener,
// for the module's row of ADR 0003 (ADR 0121 has the run): plain grpc-go is the baseline, and the
// module's cost is the difference. The client's allocations are in every row alike.
//
//	cd modules/grpcbites && go test -run '^$' -bench Unary -benchmem -count 5

func benchConn(b *testing.B, lis *bufconn.Listener) echoClient {
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { conn.Close() })
	return echoClient{conn}
}

func runEcho(b *testing.B, c echoClient, ctx context.Context) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := c.Echo(ctx, "hi"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkUnaryPlainGRPC(b *testing.B) {
	lis := bufconn.Listen(1 << 20)
	g := grpc.NewServer()
	g.RegisterService(&echoDesc, &echo{})
	go g.Serve(lis)
	b.Cleanup(g.Stop)
	runEcho(b, benchConn(b, lis), context.Background())
}

func benchServer(b *testing.B, h slog.Handler, register func(srv *grpcbites.Server)) echoClient {
	app := bites.New(bites.Options{Logger: slog.New(h)})
	app.Provide(userOf)
	lis := bufconn.Listen(1 << 20)
	srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
	register(srv)
	bitetest.New(b, app)
	return benchConn(b, lis)
}

func BenchmarkUnaryPublic(b *testing.B) {
	c := benchServer(b, slog.NewJSONHandler(io.Discard, nil), func(srv *grpcbites.Server) { srv.Public().RegisterService(&echoDesc, &echo{}) })
	runEcho(b, c, context.Background())
}

func BenchmarkUnaryPublicLogOff(b *testing.B) {
	c := benchServer(b, slog.DiscardHandler, func(srv *grpcbites.Server) { srv.Public().RegisterService(&echoDesc, &echo{}) })
	runEcho(b, c, context.Background())
}

// nopStats is a stats handler that does nothing, so this benchmark is what grpc-go itself costs a
// call for having one: why the call's record is not written from one (ADR 0121).
type nopStats struct{}

func (nopStats) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context   { return ctx }
func (nopStats) HandleRPC(context.Context, stats.RPCStats)                         {}
func (nopStats) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }
func (nopStats) HandleConn(context.Context, stats.ConnStats)                       {}

func BenchmarkUnaryPublicWithAStatsHandler(b *testing.B) {
	app := bites.New(bites.Options{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	lis := bufconn.Listen(1 << 20)
	srv := grpcbites.New(app, grpcbites.Options{Listener: lis, StatsHandlers: []stats.Handler{nopStats{}}})
	srv.Public().RegisterService(&echoDesc, &echo{})
	bitetest.New(b, app)
	runEcho(b, benchConn(b, lis), context.Background())
}

func BenchmarkUnaryRequire(b *testing.B) {
	c := benchServer(b, slog.NewJSONHandler(io.Discard, nil), func(srv *grpcbites.Server) {
		srv.Require(bites.Authenticated[User]()).RegisterService(&echoDesc, &echo{})
	})
	runEcho(b, c, metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer ada"))
}

// The baseline of BenchmarkUnaryRequire: plain grpc-go with the same metadata sent.
func BenchmarkUnaryPlainGRPCWithToken(b *testing.B) {
	lis := bufconn.Listen(1 << 20)
	g := grpc.NewServer()
	g.RegisterService(&echoDesc, &echo{})
	go g.Serve(lis)
	b.Cleanup(g.Stop)
	runEcho(b, benchConn(b, lis), metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer ada"))
}

var _ = wrapperspb.String
