package bites_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/nevindra/bites"
)

// The rows of the refusal table of ADR 0007 for the app's settings given to New (limits, text
// formats and JSON schemas, health, proxies, shutdown) and the serving calls (Run, ListenTLS,
// ServeTLS, ListenUnix). The harness (here, at, the runner and the shared fixtures) is
// refusal_test.go.

// serveNothing is a serve function for the rows of Run that are refused before it is called.
func serveNothing() error { return nil }

func TestEveryMistakeInTheAppsSettingsOrItsServingIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_app_test.go", []refusal{
		{"a negative UploadMemory in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{UploadMemory: -1})) },
			"WithLimits: Limits.UploadMemory is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 32 MiB", false},
		{"a negative MaxFieldBytes in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{MaxFieldBytes: -1})) },
			"WithLimits: Limits.MaxFieldBytes is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 64 KiB", false},
		{"a negative MaxFormBytes in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{MaxFormBytes: -1})) },
			"WithLimits: Limits.MaxFormBytes is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 1 MiB", false},
		{"an UploadDir that does not exist", func(*bites.App) {
			here()
			bites.New(bites.WithLimits(bites.Limits{UploadDir: "/nonexistent/bites-upload-dir"}))
		},
			`WithLimits: Limits.UploadDir is "/nonexistent/bites-upload-dir", which cannot hold an upload: it does not exist; it is where a file too large for memory waits while a handler runs, so give a directory that exists and the process can write, or leave it empty for os.TempDir()`, false},
		{"ServeTLS with a nil config", func(a *bites.App) { here(); a.ServeTLS(nil, nil) },
			"ServeTLS: the TLS config is nil; give a *tls.Config with a certificate", false},
		{"ListenTLS with a nil config", func(a *bites.App) { here(); a.ListenTLS("127.0.0.1:0", nil) },
			"ListenTLS: the TLS config is nil; give a *tls.Config with a certificate", false},
		{"ListenTLS with a config that has no certificate", func(a *bites.App) { here(); a.ListenTLS("127.0.0.1:0", &tls.Config{}) },
			"ListenTLS: the TLS config has no certificate: set Certificates, GetCertificate or GetConfigForClient", false},
		{"ServeTLS with a config that offers h2", func(a *bites.App) { here(); a.ServeTLS(nil, tlsWith("h2", "http/1.1")) },
			`ServeTLS: the TLS config offers "h2" in NextProtos, but bites speaks HTTP/1.1 only until its HTTP/2 engine exists (ADR 0017); a client that negotiated h2 would be sent HTTP/1.1 it cannot read. Remove "h2", or leave NextProtos empty`, false},
		{"ListenTLS with a config that offers another protocol", func(a *bites.App) { here(); a.ListenTLS("127.0.0.1:0", tlsWith("http/1.1", "spdy/3")) },
			`ListenTLS: the TLS config offers "spdy/3" in NextProtos, but bites negotiates only "http/1.1", and "acme-tls/1" for a certificate challenge (ADR 0017); remove it, or leave NextProtos empty`, false},
		{"ServeTLS with acme-tls/1 and only static certificates", func(a *bites.App) { here(); a.ServeTLS(nil, tlsWith("http/1.1", "acme-tls/1")) },
			`ServeTLS: the TLS config offers "acme-tls/1" in NextProtos but has only static Certificates, which cannot answer a tls-alpn-01 challenge: set GetCertificate to the ACME client's (autocert's Manager.GetCertificate), or remove "acme-tls/1" (ADR 0017)`, false},
		{"ServeTLS that verifies client certificates with no ClientCAs", func(a *bites.App) { here(); a.ServeTLS(nil, tlsVerifying(tls.RequireAndVerifyClientCert)) },
			"ServeTLS: the TLS config verifies client certificates (ClientAuth RequireAndVerifyClientCert) but has no ClientCAs, so crypto/tls would accept any certificate the system's roots trust, which is any public CA's: set ClientCAs to the CAs that issue your clients' certificates (ADR 0066)", false},
		{"ListenTLS that verifies a client certificate if given with no ClientCAs", func(a *bites.App) { here(); a.ListenTLS("127.0.0.1:0", tlsVerifying(tls.VerifyClientCertIfGiven)) },
			"ListenTLS: the TLS config verifies client certificates (ClientAuth VerifyClientCertIfGiven) but has no ClientCAs, so crypto/tls would accept any certificate the system's roots trust, which is any public CA's: set ClientCAs to the CAs that issue your clients' certificates (ADR 0066)", false},
		{"ListenUnix with no permission bits", func(a *bites.App) { here(); a.ListenUnix("/nonexistent/x.sock", 0) },
			"ListenUnix: the permission ---------- is not a set of permission bits: give the bits of the socket file, such as 0o660 for the owner and its group, which is who may connect", false},
		{"ListenUnix with bits beyond the permission bits", func(a *bites.App) { here(); a.ListenUnix("/nonexistent/x.sock", os.ModeSocket|0o660) },
			"ListenUnix: the permission Srw-rw---- is not a set of permission bits: give the bits of the socket file, such as 0o660 for the owner and its group, which is who may connect", false},
		{"Run with a nil context", func(a *bites.App) { var ctx context.Context; here(); a.Run(ctx, time.Second, serveNothing) },
			"Run: the context is nil: give the context whose end stops the app, the one signal.NotifyContext returns for os.Interrupt and syscall.SIGTERM", false},
		{"Run with a grace period of zero", func(a *bites.App) { here(); a.Run(context.Background(), 0, serveNothing) },
			"Run: the grace period 0s is not a time to shut down in: give a positive duration shorter than the orchestrator's kill timeout, such as 25*time.Second under Kubernetes' 30 s", false},
		{"Run with a grace period under twice the shutdown delay", func(*bites.App) {
			bites.New(bites.WithShutdownDelay(10*time.Second)).Run(context.Background(), at(15*time.Second), serveNothing)
		},
			"Run: the grace period 15s is less than twice WithShutdownDelay(10s): the delay is bounded by half of Shutdown's context, so it would be cut short; give a grace of at least 20s plus the time a request needs to finish", false},
		{"Run with no serve function", func(a *bites.App) { here(); a.Run(context.Background(), time.Second) },
			`Run: no serve function: give one for each listener, such as func() error { return app.Listen(":8080") }`, false},
		{"Run with a nil serve function", func(a *bites.App) { here(); a.Run(context.Background(), time.Second, serveNothing, nil) },
			"Run: serve function 2 is nil: give a function that returns what app.Listen, ListenTLS, ListenUnix, Serve or ServeTLS returns", false},
		{"Run on an app that is already serving", func(a *bites.App) {
			bites.StartForTest(a)
			a.Run(context.Background(), at(time.Second), serveNothing)
		},
			"Run: the app is already serving (a Listen, ListenTLS, ListenUnix, Serve, ServeTLS, bitetest.Start or another Run came first): give every listener to one Run as a serve function, and call nothing else that serves", false},
		{"a negative MaxHead in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{MaxHead: -1})) },
			"WithLimits: Limits.MaxHead is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 8 KiB", false},
		{"a negative MaxFields in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{MaxFields: -1})) },
			"WithLimits: Limits.MaxFields is -1, which is not a limit: a limit cannot be switched off, so give a positive number of fields, or zero for the default of 100", false},
		{"a negative MaxBody in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{MaxBody: -1})) },
			"WithLimits: Limits.MaxBody is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 1 MiB", false},
		{"a negative HeadTimeout in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{HeadTimeout: -time.Second})) },
			"WithLimits: Limits.HeadTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 10 s", false},
		{"a negative BodyTimeout in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{BodyTimeout: -time.Second})) },
			"WithLimits: Limits.BodyTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 30 s", false},
		{"a negative IdleTimeout in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{IdleTimeout: -time.Second})) },
			"WithLimits: Limits.IdleTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 60 s", false},
		{"a negative WriteTimeout in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{WriteTimeout: -time.Second})) },
			"WithLimits: Limits.WriteTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 30 s", false},
		{"a negative MaxConns in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{MaxConns: -1})) },
			"WithLimits: Limits.MaxConns is -1, which is not a limit: a limit cannot be switched off, so give a positive number of connections, or zero for the default of 90% of the file descriptor limit", false},
		{"a negative MaxDepth in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{MaxDepth: -1})) },
			"WithLimits: Limits.MaxDepth is -1, which is not a limit: a limit cannot be switched off, so give a positive number of levels, or zero for the default of 64", false},
		{"a negative HandshakeTimeout in WithLimits is refused naming the field", func(*bites.App) { here(); bites.New(bites.WithLimits(bites.Limits{HandshakeTimeout: -1})) },
			"WithLimits: Limits.HandshakeTimeout is -1ns, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 10 s", false},
		{"WithTextFormat for bites.ULID", func(*bites.App) { here(); bites.New(bites.WithTextFormat[bites.ULID]("ulid")) },
			`WithTextFormat[ULID]: bites.ULID is read, written and described by the core as format "ulid" (ADR 0109): use it as it is, and register only a ULID type of another package`, false},
		{"WithTextFormat with no format", func(*bites.App) { here(); bites.New(bites.WithTextFormat[foreignText]("")) },
			`WithTextFormat[foreignText]: the format is empty, which names no format: give the OpenAPI format, such as "uuid"`, false},
		{"WithTextFormat for a type with no UnmarshalText", func(*bites.App) { here(); bites.New(bites.WithTextFormat[writeOnlyText]("uuid")) },
			"WithTextFormat[writeOnlyText]: *writeOnlyText has no UnmarshalText method, so a request could not be decoded into it", false},
		{"WithTextFormat for a type with no MarshalText", func(*bites.App) { here(); bites.New(bites.WithTextFormat[readOnlyText]("uuid")) },
			"WithTextFormat[readOnlyText]: readOnlyText has no MarshalText method, so a response would write it as the encoding of its fields and not as a string with this format", false},
		{"WithTextFormat for a pointer type", func(*bites.App) { here(); bites.New(bites.WithTextFormat[*foreignText]("uuid")) },
			"WithTextFormat[*bites_test.foreignText]: it is a ptr, and the format belongs to the type a value has: register the concrete, non-pointer type", false},
		{"WithTextFormat for a type the core already knows", func(*bites.App) { here(); bites.New(bites.WithTextFormat[time.Time]("date-time")) },
			"WithTextFormat[Time]: the core already reads and describes it with a format of its own", false},
		{"WithTextFormat twice with two formats", func(*bites.App) {
			here()
			bites.New(bites.WithTextFormat[foreignText]("uuid"), bites.WithTextFormat[foreignText]("ulid"))
		},
			`WithTextFormat[foreignText]: it is already registered with the format "uuid"`, false},
		{"WithJSONSchema for a type with no JSON method", func(*bites.App) {
			here()
			bites.New(bites.WithJSONSchema[foreignText](bites.JSONSchema{Type: "string"}))
		},
			"WithJSONSchema[foreignText]: foreignText has no JSON method, so it is described by its fields and a registration would hide them: if it has a text form, use WithTextFormat", false},
		{"WithJSONSchema with a type that is not a JSON type", func(*bites.App) { here(); bites.New(bites.WithJSONSchema[stamp](bites.JSONSchema{Type: "timestamp"})) },
			`WithJSONSchema[stamp]: the type is "timestamp", which is not a JSON type: give one of string, number, integer, boolean, object, array, any`, false},
		{"WithJSONSchema with no type", func(*bites.App) {
			here()
			bites.New(bites.WithJSONSchema[stamp](bites.JSONSchema{Format: "date-time"}))
		},
			`WithJSONSchema[stamp]: the type is "", which is not a JSON type: give one of string, number, integer, boolean, object, array, any`, false},
		{"WithJSONSchema with a format on an object", func(*bites.App) {
			here()
			bites.New(bites.WithJSONSchema[stamp](bites.JSONSchema{Type: "object", Format: "date-time"}))
		},
			`WithJSONSchema[stamp]: a format belongs to a string, number or integer, and the type is "object"`, false},
		{"WithJSONSchema nullable and free-form", func(*bites.App) {
			here()
			bites.New(bites.WithJSONSchema[stamp](bites.JSONSchema{Type: "any", Nullable: true}))
		},
			"WithJSONSchema[stamp]: a free-form value already admits null: drop Nullable", false},
		{"WithJSONSchema for a pointer type", func(*bites.App) { here(); bites.New(bites.WithJSONSchema[*stamp](bites.JSONSchema{Type: "string"})) },
			"WithJSONSchema[*bites_test.stamp]: it is a ptr, and the schema belongs to the type a value has: register the concrete, non-pointer type", false},
		{"WithJSONSchema for a type the core already knows", func(*bites.App) { here(); bites.New(bites.WithJSONSchema[time.Time](bites.JSONSchema{Type: "string"})) },
			"WithJSONSchema[Time]: the core already reads and describes it with a format of its own", false},
		{"WithJSONSchema for json.RawMessage", func(*bites.App) {
			here()
			bites.New(bites.WithJSONSchema[json.RawMessage](bites.JSONSchema{Type: "any"}))
		},
			"WithJSONSchema[Value]: the core already describes it as free-form JSON, which needs no registration", false},
		{"WithJSONSchema twice with two schemas", func(*bites.App) {
			here()
			bites.New(bites.WithJSONSchema[stamp](bites.JSONSchema{Type: "string"}), bites.WithJSONSchema[stamp](bites.JSONSchema{Type: "object"}))
		},
			"WithJSONSchema[stamp]: it is already registered with a different schema", false},
		{"WithJSONSchema for a type registered with WithTextFormat", func(*bites.App) {
			here()
			bites.New(bites.WithTextFormat[stampText]("date-time"), bites.WithJSONSchema[stampText](bites.JSONSchema{Type: "string"}))
		},
			"WithJSONSchema[stampText]: it is already registered with WithTextFormat, and a type is described one way", false},
		{"WithTextFormat for a type registered with WithJSONSchema", func(*bites.App) {
			here()
			bites.New(bites.WithJSONSchema[stampText](bites.JSONSchema{Type: "string"}), bites.WithTextFormat[stampText]("date-time"))
		},
			"WithTextFormat[stampText]: it is already registered with WithJSONSchema, and a type is described one way", false},
		{"WithErrorMapper with a nil function is refused", func(*bites.App) { here(); bites.New(bites.WithErrorMapper(nil)) },
			"WithErrorMapper: the function is nil: give the function that turns an error into a *StatusError, or leave the option out", false},
		{"WithHealth with neither path is refused", func(*bites.App) { here(); bites.New(bites.WithHealth(bites.Health{})) },
			`WithHealth: Health has neither a Live nor a Ready path: give at least one, such as Health{Live: "/livez", Ready: "/readyz"}`, false},
		{"WithHealth with a Live path that does not begin with a slash is refused", func(*bites.App) { here(); bites.New(bites.WithHealth(bites.Health{Live: "livez"})) },
			`WithHealth: Health.Live is "livez", which is not a path: it must start with a slash and have no wildcard, query or fragment`, false},
		{"WithHealth with a Ready path that has a wildcard is refused", func(*bites.App) { here(); bites.New(bites.WithHealth(bites.Health{Ready: "/ready/{x}"})) },
			`WithHealth: Health.Ready is "/ready/{x}", which is not a path: it must start with a slash and have no wildcard, query or fragment`, false},
		{"WithHealth with the same path for Live and Ready is refused", func(*bites.App) {
			bites.New(bites.WithHealth(at(bites.Health{Live: "/health", Ready: "/health"})))
		},
			`WithHealth: Health.Live and Health.Ready are both "/health": a probe could not tell liveness from readiness; give each its own path`, false},
		{"WithHealth given twice is refused naming both places", func(*bites.App) {
			bites.New(bites.WithHealth(atBoth(bites.Health{Live: "/livez"})), bites.WithHealth(bites.Health{Ready: "/readyz"}))
		},
			"WithHealth: given twice (first at refusal_app_test.go:%d, again at refusal_app_test.go:%d): give one Health", true},
		{"a route at the Live path of WithHealth is refused naming both", func(*bites.App) {
			a := bites.New(bites.WithHealth(atFirst(bites.Health{Live: "/livez", Ready: "/readyz"})))
			a.Public()
			a.Get(at("/livez"), ok[Empty])
		},
			"GET /livez: /livez is the Live path of WithHealth (given at refusal_app_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Live another path\n\tregistered at refusal_app_test.go:%[1]d", true},
		{"a WebSocket route at the Ready path of WithHealth is refused naming both", func(*bites.App) {
			a := bites.New(bites.WithHealth(atFirst(bites.Health{Live: "/livez", Ready: "/readyz"})))
			a.Public()
			a.WebSocket(at("/readyz"), wsOK)
		},
			"WebSocket /readyz: /readyz is the Ready path of WithHealth (given at refusal_app_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Ready another path\n\tregistered at refusal_app_test.go:%[1]d", true},
		{"a group route at the Live path of WithHealth is refused naming both", func(*bites.App) {
			a := bites.New(bites.WithHealth(atFirst(bites.Health{Live: "/ops/livez"})))
			a.Public()
			a.Group("/ops").Get(at("/livez"), ok[Empty])
		},
			"GET /ops/livez: /ops/livez is the Live path of WithHealth (given at refusal_app_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Live another path\n\tregistered at refusal_app_test.go:%[1]d", true},
		{"the API document at the Ready path of WithHealth is refused naming both", func(*bites.App) {
			a := bites.New(bites.WithHealth(atFirst(bites.Health{Ready: "/readyz"})))
			a.Public()
			a.OpenAPI(at("/readyz"), bites.Info{Title: "t", Version: "1"})
		},
			"OpenAPI /readyz: /readyz is the Ready path of WithHealth (given at refusal_app_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Ready another path\n\tregistered at refusal_app_test.go:%[1]d", true},
		{"a negative WithShutdownDelay is refused", func(*bites.App) { here(); bites.New(bites.WithShutdownDelay(-time.Second)) },
			"WithShutdownDelay: the delay is -1s, which is not a delay: give zero for none, or a positive duration such as 5*time.Second", false},
		{"WithShutdownDelay given twice is refused naming both places", func(*bites.App) {
			bites.New(bites.WithShutdownDelay(atBoth(time.Second)), bites.WithShutdownDelay(2*time.Second))
		},
			"WithShutdownDelay: given twice (first at refusal_app_test.go:%d, again at refusal_app_test.go:%d): give one delay", true},
		{"WithTrustedProxies with no prefix is refused in New", func(*bites.App) { here(); bites.New(bites.WithTrustedProxies(bites.TrustedProxies{})) },
			`WithTrustedProxies: Prefixes is empty and UnixSockets is false: list the networks your load balancers connect from (netip.MustParsePrefix("10.0.0.0/8")), set UnixSockets for a proxy on the app's Unix socket, or leave the option out when no proxy is in front`, false},
		{"ProxyProtocol on an app that trusts no proxy is refused at the serving call", func(a *bites.App) { here(); a.Listen("127.0.0.1:0", bites.ProxyProtocol()) },
			"Listen: ProxyProtocol is given but the app trusts no proxy, so no peer could send the header: name the balancers with WithTrustedProxies (ADR 0058)", false},
		{"ProxyProtocol on a Unix socket whose peers are not trusted is refused", func(*bites.App) {
			b := bites.New(bites.WithTrustedProxies(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}))
			b.Public()
			b.ListenUnix("/nonexistent/x.sock", 0o660, at(bites.ProxyProtocol()))
		},
			"ListenUnix: ProxyProtocol on a Unix socket, but TrustedProxies.UnixSockets is false, so no peer on it could send the header: set UnixSockets, which trusts whoever the socket's permission bits let connect (ADR 0058)", false},
		{"ProxyProtocol on a TCP listener when only Unix peers are trusted is refused", func(*bites.App) {
			b := bites.New(bites.WithTrustedProxies(bites.TrustedProxies{UnixSockets: true}))
			b.Public()
			b.Listen("127.0.0.1:0", at(bites.ProxyProtocol()))
		},
			"Listen: ProxyProtocol on a TCP listener, but TrustedProxies has no Prefixes, so no peer on it could send the header: list the networks the balancer connects from (ADR 0058)", false},
		{"a nil ListenOption is refused naming its place", func(a *bites.App) { here(); a.Listen("127.0.0.1:0", bites.ProxyProtocol(), nil) },
			"Listen: ListenOption 2 is nil", false},
		{"WithTrustedProxies with a zero prefix is refused in New", func(*bites.App) {
			bites.New(bites.WithTrustedProxies(at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), {}}})))
		},
			"WithTrustedProxies: Prefixes[1] is not a valid prefix (the zero netip.Prefix, or a length past the address): build it with netip.ParsePrefix", false},
		{"WithTrustedProxies with an IPv4 prefix of length 0 is refused in New", func(*bites.App) {
			bites.New(bites.WithTrustedProxies(at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}})))
		},
			"WithTrustedProxies: Prefixes[0] 0.0.0.0/0 trusts every peer, so any client could name any address in X-Forwarded-For: list the networks of your proxies", false},
		{"WithTrustedProxies with an IPv6 prefix of length 0 is refused in New", func(*bites.App) {
			bites.New(bites.WithTrustedProxies(at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("::/0")}, Header: "X-Real-IP"})))
		},
			"WithTrustedProxies: Prefixes[0] ::/0 trusts every peer, so any client could name any address in X-Real-IP: list the networks of your proxies", false},
		{"WithTrustedProxies with a header that is not a token is refused in New", func(*bites.App) {
			bites.New(bites.WithTrustedProxies(at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Header: "X Real IP"})))
		},
			`WithTrustedProxies: Header "X Real IP" is not an HTTP header name`, false},
		{"WithTrustedProxies with the Forwarded header is refused in New", func(*bites.App) {
			bites.New(bites.WithTrustedProxies(at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Header: "Forwarded"})))
		},
			`WithTrustedProxies: Header "Forwarded" is not read: its elements are "for=...;proto=...;host=..." pairs, not one address, and only the X-Forwarded-* headers are read (ADR 0025); name X-Forwarded-For (the default), or the single-address header your proxy writes`, false},
		{"WithTrustedProxies with X-Forwarded-Host as the address header is refused in New", func(*bites.App) {
			bites.New(bites.WithTrustedProxies(at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Header: "X-Forwarded-Host"})))
		},
			`WithTrustedProxies: Header "X-Forwarded-Host" does not carry the client's address: name X-Forwarded-For (the default), or the single-address header your proxy writes (CF-Connecting-IP, X-Real-IP); the forwarded host and prefix are ForwardedHost and ForwardedPrefix`, false},
		{"WithTrustedProxies given twice is refused naming both places", func(*bites.App) {
			p := bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}
			bites.New(bites.WithTrustedProxies(atBoth(p)), bites.WithTrustedProxies(p))
		},
			"WithTrustedProxies: given twice (first at refusal_app_test.go:%d, again at refusal_app_test.go:%d): give one TrustedProxies, because two could say different things", true},
		{"WithGoAwaySpread of zero is refused", func(*bites.App) { here(); bites.New(bites.WithGoAwaySpread(0)) },
			"WithGoAwaySpread: the window is 0s, which is not a window: give a positive duration such as 10*time.Second, or leave the option out for the default of 3s", false},
		{"a negative WithGoAwaySpread is refused", func(*bites.App) { here(); bites.New(bites.WithGoAwaySpread(-time.Second)) },
			"WithGoAwaySpread: the window is -1s, which is not a window: give a positive duration such as 10*time.Second, or leave the option out for the default of 3s", false},
		{"WithGoAwaySpread given twice is refused naming both places", func(*bites.App) {
			bites.New(bites.WithGoAwaySpread(atBoth(time.Second)), bites.WithGoAwaySpread(2*time.Second))
		},
			"WithGoAwaySpread: given twice (first at refusal_app_test.go:%d, again at refusal_app_test.go:%d): give one window", true},
	})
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
