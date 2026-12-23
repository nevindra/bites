# Serving gRPC

**Serve gRPC services beside the HTTP routes with the `grpcbites` module: each service is registered under the app's Policies or stated public, with limits on by default.**

**Reference:** [`grpcbites`](../reference/grpcbites.md), [`App.Guard`](../reference/policies.md#appguard) · **Design:** [Security](../design/security.md)

```sh
go get github.com/nevindra/bites/modules/grpcbites
```

The `.proto` stays the source of a gRPC method's types. Generate Go code from it with `protoc-gen-go` and `protoc-gen-go-grpc` as usual, and implement the generated server interface. Your HTTP routes keep Go types as their contract. The two do not mix.

A handler's error is answered as the status an HTTP route would give.

## A server beside the app

```go
app := bites.New()
app.Provide(userFromToken) // func(ctx context.Context, tok bites.BearerCredential) (User, error)

srv := grpcbites.New(app, grpcbites.Options{Addr: ":9090"})
healthgrpc.RegisterHealthServer(srv.Public(), health.NewServer())
orderpb.RegisterOrdersServer(srv.Require(bites.Authenticated[User]()), &orders{db: db})

app.ListenAndServe(ctx, ":8080") // HTTP on 8080, gRPC on 9090
```

`grpcbites.New` makes the server and hands it to the app as a Component. You do not give it to `app.Manage` yourself.

- It starts listening after `app.Check` and after the HTTP listener is bound.
- It [drains with the app](#deploying), letting the calls in flight finish within the shutdown grace.
- `reflection.Register(srv.Public())` (or `srv.Require(...)`) works as usual because [`Registrar.GetServiceInfo`](../reference/grpcbites.md#grpcbitesregistrargetserviceinfo) implements `reflection.GRPCServer`.

## Who may call a service

Every gRPC service is registered on a Registrar from `srv.Public()` or `srv.Require(policy)`, as every route is on a Router. The server itself has no `RegisterService`, so this does not compile:

```go
orderpb.RegisterOrdersServer(srv, orders)
```

```text
cannot use srv (variable of type *grpcbites.Server) as grpc.ServiceRegistrar value in argument to orderpb.RegisterOrdersServer: *grpcbites.Server does not implement grpc.ServiceRegistrar (missing method RegisterService)
```

`Require` takes the same `bites.Policy` values a Router takes. They run with the Providers you gave `app.Provide`.

A service behind `bites.Authenticated[User]()` is decided by the same Provider that decides `app.Require(bites.Authenticated[User]())` on an HTTP route. A JWT verified in that Provider (with `bites/jwt`) protects both.

### Reading the call in a policy

A policy reads the call through the `bites.Request` it asks for:

| Of the call | Read with |
|---|---|
| the metadata | `r.Header("authorization")` |
| the peer | `r.RemoteAddr()` |
| the client's certificate over mTLS | `r.VerifiedChains()` |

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

With `grpcbites.Options{Addr: ":9090", TLS: &tls.Config{Certificates: certs, ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven}}`. `New` refuses a `TLS` with no server certificate, client-certificate verification without `ClientCAs` (or `GetConfigForClient`), or a `MinVersion` below TLS 1.2.

### A refusal

A refusal is the policy's answer as a status.

| Policy answers | Client gets |
|---|---|
| 401 | `Unauthenticated`, with the policy's message |
| 403 | `PermissionDenied`, with the policy's message |

The call's log record names the policy. The handler is not called, for a unary call or a stream. For a unary call, policies run before the request message is decoded.

A policy applies to every method of the service. A method open to more callers belongs in a service of its own in the `.proto`.

### What Check refuses

`app.Check` refuses what a policy cannot do for a call that is not HTTP, naming the line the policy was made on:

- a `SignedURL`, because a call has no query
- a bundle field tagged `header` or `cookie`: ask for `bites.Request` and read `r.Header`, or ask for a credential type
- a `Session`

The policy's Providers decide allow or deny only. The `User` a policy read is not handed to your gRPC method, so a method that needs the caller reads it from its own context's metadata.

## Errors

Return the errors you return from an HTTP handler. The client gets the status an HTTP client would, as a gRPC code:

| The handler returns | The client gets |
|---|---|
| `bites.NotFound("no order %d", id)` | `NotFound`, `no order 7` |
| `bites.Forbidden(...)`, `bites.Unauthorized(...)` | `PermissionDenied`, `Unauthenticated` |
| `bites.Conflict(...)` | `Aborted` |
| `bites.TooManyRequests(...)` | `ResourceExhausted` |
| `bites.InvalidAt("sku", "must name a product")`, joined | `InvalidArgument`, with an `errdetails.BadRequest` naming each field |
| `status.Error(codes.X, ...)` (direct, unwrapped) | as it is (`Internal` redacted to `internal error`) |
| anything else, a wrapped gRPC status, a panic | `Internal`, `internal error`, the cause logged with the method |

The app's `Options.ErrorMapper` is consulted when a handler returns an unmapped error, so one mapper covers HTTP and gRPC alike. A `StatusError` code (`WithCode`) reaches the client as an `errdetails.ErrorInfo` detail (domain `bites`).

A wrapped downstream gRPC status (`fmt.Errorf("billing: %w", err)`) does not pass through as its code, so internal details never leak.

## Limits, logs and traces

The limits are on by default. `New` refuses a negative one.

| Limit | Default |
|---|---|
| Calls in flight on a connection (`MaxConcurrentStreams`) | **100** |
| Metadata (`MaxHeaderListSize`) | **8 KiB** |
| A message received (`MaxRecvMsgSize`) | **4 MiB** |
| A message sent (`MaxSendMsgSize`) | **4 MiB** |
| Simultaneous connections (`MaxConns`) | **90%** of the open-file limit |
| A connection's handshake (`ConnectionTimeout`) | **10 seconds** |
| Keepalive pings (`KeepaliveMinTime`) | no more often than every **5 minutes** |
| Idle connection (`MaxConnectionIdle`) | **5 minutes** |
| A call's duration | **none**: a client's deadline is the only one |

A handler that must be bounded sets its own with `context.WithTimeout`. An HTTP route's `Limits.HandlerTimeout` does not reach a gRPC method.

Each call is one record, `grpc`, through the app's logger. It has `method`, `code`, `duration` and `peer`. `code` is what the client got, also for a message that could not be received or sent. It has `request_id` when the caller sent `x-request-id`, and `trace_id` and `span_id` when the app's `Options.TraceContext` is enabled.

In the method, `bites.Logger(ctx)`, `bites.Now(ctx)`, `bites.AddLogAttrs(ctx, ...)`, `middleware.RequestIDFrom(ctx)` and `observe.TraceFrom(ctx)` work as in an HTTP handler. An outgoing call with `bites/httpclient` carries the trace on.

For metrics and spans, give otelgrpc's handler:

```go
grpcbites.Options{StatsHandlers: []stats.Handler{otelgrpc.NewServerHandler()}}
```

## Deploying

gRPC drains with the app's HTTP side, on the same context.

- During `Options.ShutdownDelay`, new calls are still answered.
- Then both stop accepting at once. gRPC sends GOAWAY.
- Calls in flight have the rest of `Options.ShutdownGrace`. What is left is cut, and `ListenAndServe` returns an error.

See [shutting down](./deploying.md#shutting-down-without-dropping-requests).

### Live streams

Register a service whose streams end only when the client leaves on [`Live`](../reference/grpcbites.md#grpcbitesregistrarlive):

```go
feedpb.RegisterFeedServer(srv.Require(bites.Authenticated[User]()).Live(), feed)
```

```go
func (f *feed) Follow(in *feedpb.FollowRequest, st grpc.ServerStreamingServer[feedpb.Event]) error {
	for {
		select {
		case <-st.Context().Done():
			return st.Context().Err() // the client gets Unavailable when a deploy cut it
		case e := <-f.events:
			if err := st.Send(e); err != nil {
				return err
			}
		}
	}
}
```

Without it, such a stream holds every deploy for the whole grace.

- When the drain starts, the stream's context is cancelled with the cause `bites.ErrServerClosed`.
- A `Recv` that is waiting returns an error that `errors.Is` reports as `bites.ErrServerClosed`.
- The client gets `Unavailable`, so it calls another instance. A status of another code is kept.
- The health `Watch` and the reflection services are live without `Live`.
- A stream of any other service finishes within the grace. Unary calls are never live.

The health service says `SERVING` until then. To tell its clients during the delay:

```go
app.Manage(bites.Service{Name: "grpc-health", BeforeShutdown: func(context.Context) error {
	healthServer.Shutdown() // NOT_SERVING for every service
	return nil
}})
```

## Testing

Give the server an in-memory listener from `google.golang.org/grpc/test/bufconn` in `Options.Listener`. `bitetest.New(t, app)` runs `app.Check` and starts the server with the app's other Components:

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
