# grpcbites

**The module that serves gRPC services from a bites app on a listener of its own, each service registered under the app's policies or stated public, with limits on by default and a handler's error answered as the status an HTTP route would give.**

**Guide:** [gRPC](../guide/grpc.md) · **Design:** [security](../design/security.md)

`github.com/nevindra/bites/modules/grpcbites` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), and its package is named `grpcbites`, so an application imports `google.golang.org/grpc` as `grpc` and this one with no alias. It depends on `google.golang.org/grpc` v1.85.0 and `google.golang.org/genproto/googleapis/rpc` for `errdetails`. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/grpcbites && go test ./...`. The decision is [ADR 0121](../adr/0121-a-grpc-service-is-served-by-a-module-on-its-own-listener-and-its-policies-are-the-apps-through-a-guard.md); the policies run through [`App.Guard`](./policies.md#appguard).

```go
app := bites.New()
app.Provide(userFromToken) // func(ctx, bites.BearerCredential) (User, error)
srv := grpcbites.New(app, grpcbites.Options{Addr: ":9090"})
healthgrpc.RegisterHealthServer(srv.Public(), health.NewServer())
orderpb.RegisterOrdersServer(srv.Require(bites.Authenticated[User]()), orders)
app.ListenAndServe(ctx, ":8080")
```

### `grpcbites.New`

```go
func New(app *bites.App, o Options) *Server
```

New returns the gRPC server of `app` with the options `o` and gives it to `app.Manage` as a [`bites.Runner`](./app.md#runner) named `grpc` followed by `Addr` (`grpc:9090`, or a unique `grpc-N` when `Listener` is set so multiple listener-backed servers can coexist on one app) together with a drain [`bites.Service`](./app.md#service) (`<name>:drain`): do not give it to `Manage` again. It binds `Addr` (or uses `Listener`) when the app starts serving; a listen that fails stops the start, and an unexpected fatal `Serve` error returned from `Run` is logged and surfaced to trigger app shutdown. At shutdown it goes on answering through `Options.ShutdownDelay`; then the Service's [`Drain`](./app.md#service) starts `GracefulStop`, which stops accepting and sends GOAWAY, and cancels the [live streams](#grpcbitesregistrarlive), beside the drain of the HTTP requests. The calls in flight have the rest of `Options.ShutdownGrace`; shortly before it ends, grpc-go's `Stop` cuts any remaining or wedged calls without deadlocking, and the drain returns an error. It panics, naming the line, for a nil app, when neither or both of `Addr` and `Listener` are set, for an `Addr` that is not a valid `host:port` (or holds spaces, quotes or control characters), for a negative limit or one past what HTTP/2 or 32-bit sizes can state (`grpcbites: New: Options.MaxConcurrentStreams is -1: a limit cannot be turned off; leave it 0 for its default (100) or give a positive number`), for an invalid `TLS` config, for a nil entry of `StatsHandlers`, and after `app.Check`.

### `grpcbites.Options`

```go
type Options struct {
	Addr                 string
	Listener             net.Listener
	TLS                  *tls.Config
	MaxConcurrentStreams int
	MaxHeaderListSize    int
	MaxRecvMsgSize       int
	MaxSendMsgSize       int
	MaxConns             int
	ConnectionTimeout    time.Duration
	KeepaliveMinTime     time.Duration
	MaxConnectionIdle    time.Duration
	StatsHandlers        []stats.Handler
}
```

`Addr` is the TCP address to listen on (`":9090"`); `Listener` is a listener to accept on instead (a test's `bufconn`), closed when the server stops; exactly one is set. `TLS`, when not nil, serves TLS with a clone of it (defaulting `MinVersion` to TLS 1.2 when zero), and an mTLS client's verified chains reach the policies as `Request.VerifiedChains`; nil serves plain HTTP/2 (h2c), for a network that encrypts for you. `New` refuses a `TLS` with no server certificate (`Certificates`, `GetCertificate` or `GetConfigForClient`), with `ClientAuth` verifying client certificates without `ClientCAs` or `GetConfigForClient`, or with an explicit `MinVersion` below TLS 1.2. The limits, each 0 for its default and refused when negative: `MaxConcurrentStreams`, the calls one connection may have in flight, 100 (grpc-go's default is no limit); `MaxHeaderListSize`, the bytes of a call's metadata, 8 KiB, the default of bites' `Limits.MaxHead`, which a module cannot read from the app (grpc-go's is 16 MiB); `MaxRecvMsgSize`, the bytes of one message received, 4 MiB, over which a call is `ResourceExhausted`; `MaxSendMsgSize`, the bytes of one message sent, 4 MiB, over which a call is `ResourceExhausted`; `MaxConns`, the most simultaneous connections accepted, 90% of the process file descriptor limit (10000 when unknown); `ConnectionTimeout`, the time a new connection has to finish its handshake, 10 s (grpc-go's is 120 s); `KeepaliveMinTime`, the shortest interval between a client's keepalive pings, 5 minutes, a client that pings more often being sent GOAWAY; `MaxConnectionIdle`, how long an idle connection stays open before GOAWAY, 5 minutes. `StatsHandlers` are given to grpc-go as `grpc.StatsHandler`, in order: otelgrpc's server handler records the metrics and spans this module does not.

There is no limit on a call's duration, and the app's `Limits.HandlerTimeout` does not reach a gRPC method: a client's deadline is the only one, so set `context.WithTimeout` in a handler that must be bounded.

### `grpcbites.DefaultMaxConcurrentStreams`

```go
const DefaultMaxConcurrentStreams = 100
```

The calls one connection may have in flight when `Options.MaxConcurrentStreams` is 0.

### `grpcbites.DefaultMaxHeaderListSize`

```go
const DefaultMaxHeaderListSize = 8 << 10
```

The bytes of a call's metadata when `Options.MaxHeaderListSize` is 0: 8 KiB, bites' default `Limits.MaxHead`.

### `grpcbites.DefaultMaxRecvMsgSize`

```go
const DefaultMaxRecvMsgSize = 4 << 20
```

The bytes of one message a call receives when `Options.MaxRecvMsgSize` is 0: 4 MiB, grpc-go's own.

### `grpcbites.DefaultMaxSendMsgSize`

```go
const DefaultMaxSendMsgSize = 4 << 20
```

The bytes of one message a call sends when `Options.MaxSendMsgSize` is 0: 4 MiB, matching `DefaultMaxRecvMsgSize`.

### `grpcbites.DefaultConnectionTimeout`

```go
const DefaultConnectionTimeout = 10 * time.Second
```

The time a new connection has to finish its handshake when `Options.ConnectionTimeout` is 0: bites' `HeadTimeout`.

### `grpcbites.DefaultKeepaliveMinTime`

```go
const DefaultKeepaliveMinTime = 5 * time.Minute
```

The shortest interval between a client's keepalive pings when `Options.KeepaliveMinTime` is 0: grpc-go's own enforcement policy, stated.

### `grpcbites.DefaultMaxConnectionIdle`

```go
const DefaultMaxConnectionIdle = 5 * time.Minute
```

How long an idle connection stays open before the server sends GOAWAY when `Options.MaxConnectionIdle` is 0: 5 minutes.

### `grpcbites.Server`

```go
type Server struct{ /* unexported */ }
```

Server is the gRPC server of an app, made by `New`. It has no `RegisterService`, so it is not a `grpc.ServiceRegistrar`: a service is registered on the `Registrar` of `Public` or `Require`, and `orderpb.RegisterOrdersServer(srv, orders)` does not compile (`*grpcbites.Server does not implement grpc.ServiceRegistrar (missing method RegisterService)`), as a route on the app does not ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)).

Every call, unary or streaming, goes through the module, which recovers a panic (`Internal`, logged with its stack), run the service's policies (before unmarshaling for unary calls), call the handler, translate its error, and write one record, `grpc`, through the app's logger, with `method`, `code` (the status the client got, also when a message could not be received, unmarshaled or sent: over `MaxRecvMsgSize` or `MaxSendMsgSize` it is `ResourceExhausted`), `duration` (measured on `bites.Now`), `peer`, `request_id` (from the `x-request-id` metadata), `trace_id` and `span_id` (when `Options.TraceContext` is enabled), `policy` (the policy that refused it), `error` (the cause of an `Internal`, `Unknown` or context error, at level ERROR), and any attributes added with `bites.AddLogAttrs`. A record whose level the logger does not enable (Info, or ERROR for a cause) is not built, so a call with the logger off allocates nothing for it. Built through [`App.CallContext`](./app.md#appcallcontext), the handler's context answers `bites.Logger` (with `method` and `request_id`), `bites.Now`, `bites.AddLogAttrs`, `middleware.RequestIDFrom` and `observe.TraceFrom` as an HTTP request's does. A handler's error is answered as an HTTP route answers it: located field errors (`bites.InvalidAt`, joined or wrapped, capped at 20; an unlocated `bites.Invalid` is `Internal`) as `InvalidArgument`, `the request is not valid`, with an `errdetails.BadRequest` whose field violations are each location and message; a `bites.StatusError` or `bites.HasStatus` in the chain as the code of its status with its message and `WithCode` (`errdetails.ErrorInfo`, domain `bites`) (400 and 422 `InvalidArgument`, 401 `Unauthenticated`, 403 `PermissionDenied`, 404 and 410 `NotFound`, 408 and 504 `DeadlineExceeded`, 409 `Aborted`, 412 and 428 `FailedPrecondition`, 413 and 429 `ResourceExhausted`, 499 `Canceled`, 501 `Unimplemented`, 503 `Unavailable`, any other 4xx `FailedPrecondition`, any other 5xx `Internal` with `internal error`); an unwrapped direct gRPC status error (`GRPCStatus()`) as it is (redacting `Internal` to `internal error` and logging `Internal` and `Unknown`); `Options.ErrorMapper` via `App.MapError`; `context.DeadlineExceeded` and `context.Canceled`, wrapped or not, as their codes with the messages `the deadline was exceeded` and `the call was canceled`, their text in the record (at ERROR, or at INFO when the call itself is over); anything else (including wrapped downstream gRPC errors) as `Internal`, `internal error`, its text in the record. A call of a service nobody registered is `Unimplemented`, and is logged. A call grpc-go itself refuses before any method (a `grpc-encoding` it has no compressor for, a method name with no service) makes no record.

### `grpcbites.Server.Public`

```go
func (s *Server) Public() *Registrar
```

Public returns a Registrar whose services anyone may call: no policy runs before their methods. The health service, a reflection service on an internal port: what is meant to be open goes there, and nothing else. It panics for a nil Server.

### `grpcbites.Server.Require`

```go
func (s *Server) Require(p bites.Policy, more ...bites.Policy) *Registrar
```

Require returns a Registrar whose services run `p` and every policy in `more`, in order, before each call of each of their methods; each must allow. They are checked by an [`App.Guard`](./policies.md#appguard) with the Providers given to `app.Provide` (a Router's own Providers and the app's middleware do not reach a gRPC call), against the call's metadata as headers (`:authority` as `Host`, binary `-bin` metadata and pseudo-headers left out), its peer, and its TLS state. A refusal is the policy's answer as a status: 401 `Unauthenticated`, 403 `PermissionDenied`, a 5xx `Internal` with its cause in the record, each with the policy named in the record. `app.Check` refuses a policy a Guard cannot evaluate (a `SignedURL`, a bundle field tagged `header`, `cookie` or `query`, a `Session`), naming the line the policy was made on. A zero Policy panics, naming its position and the line of `Require`, and so does a call after `app.Check`. `Require()` with no policy does not compile.

### `grpcbites.Registrar`

```go
type Registrar struct{ /* unexported */ }
```

Registrar is where gRPC services are registered: `Server.Public` and `Server.Require` return one, and nothing else does, so a service states who may call it or that anyone may. It implements `grpc.ServiceRegistrar` and `reflection.GRPCServer`, so both the generated `RegisterXServer` functions and `reflection.Register` take it.

### `grpcbites.Registrar.Live`

```go
func (r *Registrar) Live() *Registrar
```

Live returns a Registrar with `r`'s policies whose streaming methods are live, for a stream that ends only when its client leaves. When the drain starts, the context of each is cancelled with the cause [`bites.ErrServerClosed`](./app.md#errserverclosed), and a `RecvMsg` waiting on it returns an error that is `codes.Unavailable` to the client and `bites.ErrServerClosed` to `errors.Is`. The client of a cut stream gets `Unavailable`, `the server is shutting down`, when the handler returns nil, a `Canceled` or `Unknown` status, its context's error or the cause; a status of another code is answered as it is. The record is at INFO with no `error`. A stream of a Registrar that is not live drains within the grace, as a plain `Stream` does. The health service's `Watch` and the reflection services (`v1` and `v1alpha`) are live on any Registrar. A unary method is never live, and `Live` twice is once. A live stream receives each message on a goroutine of its own, about 6 allocations a message more than a stream that is not live. A handler blocked in `SendMsg` because its client reads nothing is cut when the grace ends. It panics for a nil Registrar.

### `grpcbites.Registrar.GetServiceInfo`

```go
func (r *Registrar) GetServiceInfo() map[string]grpc.ServiceInfo
```

GetServiceInfo returns the metadata of every service registered on the Server, implementing `reflection.GRPCServer` so `reflection.Register(srv.Public())` and `reflection.Register(srv.Require(...))` compile and work. It panics for a nil Registrar.

### `grpcbites.Registrar.RegisterService`

```go
func (r *Registrar) RegisterService(desc *grpc.ServiceDesc, impl any)
```

RegisterService registers the service `desc` describes, served by `impl`, under the Registrar's policies or as public; the generated `orderpb.RegisterOrdersServer(registrar, orders)` calls it. It panics, naming the line of the call, for a nil Registrar, a nil `desc` or a nil `impl`, a `desc.HandlerType` that is not a pointer to an interface, an `impl` that does not implement `desc.HandlerType` (`grpcbites: RegisterService(orders.v1.Orders): *main.orders does not implement orderpb.OrdersServer: it has no method Cancel; embed the generated UnimplementedOrdersServer to serve only some methods`), a service whose name is already registered on the server (naming the first line), and a call after `app.Check` or once the server has started. grpc-go itself ends the process for the first three.
