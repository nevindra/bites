# Serving gRPC

**Serve gRPC services beside the HTTP routes with the `grpcbites` module, each service registered under the app's own policies or stated public, with limits on by default and a handler's error answered as the status an HTTP route would give.**

**Reference:** [`grpcbites`](../reference/grpcbites.md), [`App.Guard`](../reference/policies.md#appguard) · **Design:** [Security](../design/security.md)

Other services call yours over gRPC when the contract between them is a `.proto`. The `.proto` stays the source of a gRPC method's types: you generate Go code from it with `protoc-gen-go` and `protoc-gen-go-grpc` as usual, and implement the generated server interface. Your HTTP routes keep Go types as their contract; the two do not mix ([ADR 0121](../adr/0121-a-grpc-service-is-served-by-a-module-on-its-own-listener-and-its-policies-are-the-apps-through-a-guard.md)).

```sh
go get github.com/nevindra/bites/modules/grpcbites
```

## A server beside the app

`grpcbites.New` makes the server and hands it to the app as a Component: it starts listening after `app.Check` and after the HTTP listener is bound, and stops after the app's drain, letting the calls in flight finish within the shutdown grace. You do not give it to `app.Manage` yourself.

```go
app := bites.New()
app.Provide(userFromToken) // func(ctx context.Context, tok bites.BearerCredential) (User, error)

srv := grpcbites.New(app, grpcbites.Options{Addr: ":9090"})
healthgrpc.RegisterHealthServer(srv.Public(), health.NewServer())
orderpb.RegisterOrdersServer(srv.Require(bites.Authenticated[User]()), &orders{db: db})

app.ListenAndServe(ctx, ":8080") // HTTP on 8080, gRPC on 9090
```

## Every service states who may call it

As every route is on a Router from `app.Public()` or `app.Require(policy)`, every gRPC service is registered on a Registrar from `srv.Public()` or `srv.Require(policy)`. The server itself has no `RegisterService`, so `orderpb.RegisterOrdersServer(srv, orders)` does not compile:

```text
cannot use srv (variable of type *grpcbites.Server) as grpc.ServiceRegistrar value in argument to orderpb.RegisterOrdersServer: *grpcbites.Server does not implement grpc.ServiceRegistrar (missing method RegisterService)
```

`Require` takes the same `bites.Policy` values a Router takes, and they run with the Providers you gave `app.Provide`. A service behind `bites.Authenticated[User]()` is decided by the same Provider that decides `app.Require(bites.Authenticated[User]())` on an HTTP route, so a JWT verified in that Provider (with `modules/jwt`) protects both. A policy reads the call through the `bites.Request` it asks for: the metadata are its headers (`r.Header("authorization")`), the peer is `r.RemoteAddr()`, and over mTLS the client's certificate is `r.VerifiedChains()`:

```go
onlyOrders := bites.Allow(func(_ context.Context, r bites.Request) error {
	chains := r.VerifiedChains()
	if len(chains) == 0 {
		return bites.Unauthorized("a client certificate is required")
	}
	if cn := chains[0][0].Subject.CommonName; cn != "orders-svc" {
		return bites.Forbidden("%s may not call this", cn)
	}
	return nil
})
billingpb.RegisterBillingServer(srv.Require(onlyOrders), billing)
```

with `grpcbites.Options{Addr: ":9090", TLS: &tls.Config{Certificates: certs, ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven}}`.

A refusal is the policy's answer as a status: 401 is `Unauthenticated` and 403 is `PermissionDenied`, with the policy's message, and the call's log record names the policy. The handler is not called, for a unary call or a stream. A policy applies to every method of the service; a method open to more callers belongs in a service of its own in the `.proto`.

`app.Check` refuses what a policy cannot do for a call that is not HTTP, naming the line the policy was made on: a `SignedURL` (a call has no query), a bundle field tagged `header` or `cookie` (ask for `bites.Request` and read `r.Header`, or ask for a credential type), and a `Session`. The policy's Providers decide allow or deny only: the `User` a policy read is not handed to your gRPC method, so a method that needs the caller reads it from its own context's metadata.

## Errors

Return the errors you return from an HTTP handler; the client gets the status an HTTP client would, as a gRPC code:

| The handler returns | The client gets |
|---|---|
| `bites.NotFound("no order %d", id)` | `NotFound`, `no order 7` |
| `bites.Forbidden(...)`, `bites.Unauthorized(...)` | `PermissionDenied`, `Unauthenticated` |
| `bites.Conflict(...)` | `Aborted` |
| `bites.TooManyRequests(...)` | `ResourceExhausted` |
| `bites.InvalidAt("sku", "must name a product")`, joined | `InvalidArgument`, with an `errdetails.BadRequest` naming each field |
| `status.Error(codes.X, ...)` | as it is |
| anything else, a panic | `Internal`, `internal error`, the cause logged with the method |

`Options.ErrorMapper` is not asked for a gRPC method's error, so map a driver's error to a `bites.StatusError` in the method (`pgx.ErrNoRows` to `bites.NotFound`).

## Limits, logs and traces

The limits are on by default and a negative one is refused by `New`: 100 calls in flight on a connection, 8 KiB of metadata, 4 MiB a message received, 10 seconds for a connection's handshake, and keepalive pings no more often than every 5 minutes. Each call is one record, `grpc`, through the app's logger, with `method`, `code`, `duration`, `peer`, and `request_id`, `trace_id` and `span_id` when the caller sent `x-request-id` and `traceparent`. In the method, `bites.Logger(ctx)`, `bites.Now(ctx)` and `bites.TraceFrom(ctx)` work as in an HTTP handler, so an outgoing call with `modules/httpclient` carries the trace on. For metrics and spans give otelgrpc's handler: `grpcbites.Options{StatsHandlers: []stats.Handler{otelgrpc.NewServerHandler()}}`.

## Testing

Give the server an in-memory listener from `google.golang.org/grpc/test/bufconn` in `Options.Listener`; `bitetest.New(t, app)` runs `app.Check` and starts the server with the app's other Components:

```go
lis := bufconn.Listen(1 << 20)
srv := grpcbites.New(app, grpcbites.Options{Listener: lis})
orderpb.RegisterOrdersServer(srv.Require(bites.Authenticated[User]()), orders)
bitetest.New(t, app)
conn, _ := grpc.NewClient("passthrough:///bufnet",
	grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
	grpc.WithTransportCredentials(insecure.NewCredentials()))
ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer ada")
_, err := orderpb.NewOrdersClient(conn).Get(ctx, &orderpb.GetRequest{Id: 7})
```
