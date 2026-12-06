package bites_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/nevindra/bites"
)

// The rows of the refusal table of ADR 0007 for the app's Options given to New (limits, text
// formats and JSON schemas, health, proxies, shutdown) and the serving calls (ListenAndServe,
// Serve, TLS, ListenUnix). The harness (here, at, the runner and the shared fixtures) is
// refusal_test.go.

func TestEveryMistakeInTheAppsSettingsOrItsServingIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_app_test.go", []refusal{
		{"two Options given to New", func(*bites.App) { here(); bites.New(bites.Options{}, bites.Options{}) },
			"New: 2 Options are given: give one bites.Options holding every setting", false},
		{"Health.Off with a path", func(*bites.App) { here(); bites.New(bites.Options{Health: bites.Health{Off: true, Live: "/livez"}}) },
			"Options.Health: Off is true and a path is given: Off serves neither path, so a path would mean nothing; give one or the other", false},
		{"a negative ShutdownGrace", func(*bites.App) { here(); bites.New(bites.Options{ShutdownGrace: -time.Second}) },
			"Options.ShutdownGrace: -1s is not a time to shut down in: give a positive duration shorter than the orchestrator's kill timeout, such as 25*time.Second under Kubernetes' 30 s, or zero for that default", false},
		{"a ShutdownGrace under twice the ShutdownDelay", func(*bites.App) {
			here()
			bites.New(bites.Options{ShutdownGrace: 15 * time.Second, ShutdownDelay: 10 * time.Second})
		},
			"Options.ShutdownGrace: 15s is less than twice ShutdownDelay (10s): the delay is bounded by half of the grace, so it would be cut short; give a grace of at least 20s plus the time a request needs to finish", false},
		{"a ShutdownDelay over half of the default ShutdownGrace", func(*bites.App) { here(); bites.New(bites.Options{ShutdownDelay: 20 * time.Second}) },
			"Options.ShutdownDelay: 20s is more than half of the default ShutdownGrace (25s): the delay is bounded by half of the grace, so it would be cut short; set ShutdownGrace to at least 40s plus the time a request needs to finish", false},
		{"a negative ComponentTimeout", func(*bites.App) { here(); bites.New(bites.Options{ComponentTimeout: -time.Second}) },
			"Options.ComponentTimeout: -1s is not a time to wait: give a positive duration, or zero for 30s", false},
		{"a zero TypeInfo in Types", func(*bites.App) { here(); bites.New(bites.Options{Types: []bites.TypeInfo{{}}}) },
			"Options.Types: Types[0] is the zero TypeInfo: make each with bites.TextFormat or bites.JSONSchemaOf", false},
		{"AnyOrigin with a list of origins", func(*bites.App) {
			here()
			bites.New(bites.Options{AnyOrigin: true, Origins: []string{"https://a.example"}})
		},
			"Options.AnyOrigin: it is true and Origins lists origins: AnyOrigin lets every site in, so the list would mean nothing; keep one", false},
		{"an empty entry in Hosts", hostsRefused(""),
			"Options.Hosts: Hosts[0] \"\" is empty: list host names such as \"api.example.com\"; leave Hosts nil to serve every host", false},
		{"a URL in Hosts", hostsRefused("https://api.example.com"),
			"Options.Hosts: Hosts[0] \"https://api.example.com\" is a URL: list the host alone, such as \"api.example.com\", without a scheme or a path", false},
		{"a host with a path in Hosts", hostsRefused("api.example.com/v1"),
			"Options.Hosts: Hosts[0] \"api.example.com/v1\" has a path: list the host alone, such as \"api.example.com\"", false},
		{"a userinfo in Hosts", hostsRefused("user@api.example.com"),
			"Options.Hosts: Hosts[0] \"user@api.example.com\" has a userinfo: list the host alone, without user@", false},
		{"a percent sign in Hosts", hostsRefused("[fe80::1%25eth0]"),
			"Options.Hosts: Hosts[0] \"[fe80::1%25eth0]\" has a % sign: a Host never carries one (a percent-encoded name or an IPv6 zone); write the name or address as it is", false},
		{"a name that is not ASCII in Hosts", hostsRefused("bücher.example"),
			"Options.Hosts: Hosts[0] \"bücher.example\" is not ASCII: write an internationalised name in its xn-- form, as a client sends it in Host", false},
		{"a character a host never carries in Hosts", hostsRefused("api example.com"),
			"Options.Hosts: Hosts[0] \"api example.com\" has the character \" \", which a host name never carries: write letters, digits, '-', '_' and dots", false},
		{"an empty label in Hosts", hostsRefused("api..example.com"),
			"Options.Hosts: Hosts[0] \"api..example.com\" has an empty label: write a host such as \"api.example.com\", without two dots in a row or a dot in front", false},
		{"a star alone in Hosts", hostsRefused("*"),
			"Options.Hosts: Hosts[0] \"*\" matches every host, which is what leaving Hosts nil does: list the hosts the app serves, or leave Hosts nil", false},
		{"a wildcard that is not the whole first label in Hosts", hostsRefused("api*.example.com"),
			"Options.Hosts: Hosts[0] \"api*.example.com\" has a * that is not the whole first label: a wildcard is written \"*.example.com\" and matches one or more labels in front of example.com", false},
		{"a wildcard over an address in Hosts", hostsRefused("*.10.0.0.1"),
			"Options.Hosts: Hosts[0] \"*.10.0.0.1\" puts a wildcard over an address: list the address alone, or a prefix such as \"10.0.0.0/8\" for a range", false},
		{"a name ending in digits that is no address in Hosts", hostsRefused("10.0.1"),
			"Options.Hosts: Hosts[0] \"10.0.1\" ends in a label of digits but is not an IPv4 address: write the address whole, such as \"10.0.0.7\", or a prefix such as \"10.0.0.0/8\"", false},
		{"an IPv6 address without brackets in Hosts", hostsRefused("::1"),
			"Options.Hosts: Hosts[0] \"::1\" is an IPv6 address without brackets: write it as \"[::1]\", as a client sends it in Host", false},
		{"brackets around a name in Hosts", hostsRefused("[localhost]"),
			"Options.Hosts: Hosts[0] \"[localhost]\" has brackets around something that is not an IPv6 address: brackets are for an IPv6 address alone, such as \"[::1]\"", false},
		{"a port that is not one in Hosts", hostsRefused("api.example.com:99999"),
			"Options.Hosts: Hosts[0] \"api.example.com:99999\" has a port that is not one: write a port from 1 to 65535 after the colon, or none to match any port", false},
		{"a default port in Hosts", hostsRefused("api.example.com:443"),
			"Options.Hosts: Hosts[0] \"api.example.com:443\" names the port 443, which a client leaves out of Host for its scheme's default, so it would refuse every browser: drop :443, since an entry without a port matches any port", false},
		{"a prefix with a port in Hosts", hostsRefused("10.0.0.0/8:9090"),
			"Options.Hosts: Hosts[0] \"10.0.0.0/8:9090\" is not a prefix: write an address prefix in CIDR notation without brackets or a port, such as \"10.0.0.0/8\" or \"fd00::/8\"; a prefix matches every port", false},
		{"a prefix of length 0 in Hosts", hostsRefused("0.0.0.0/0"),
			"Options.Hosts: Hosts[0] \"0.0.0.0/0\" matches every address, so it would refuse no IP-literal host: list the networks the callers that use an address reach the app on, such as the pod network \"10.0.0.0/8\"", false},
		{"an IPv4-mapped address beside its IPv4 form in Hosts", hostsRefused("10.0.0.5", "[::ffff:10.0.0.5]"),
			"Options.Hosts: Hosts[1] \"[::ffff:10.0.0.5]\" is Hosts[0] \"10.0.0.5\" again once normalised (10.0.0.5): list each host once", false},
		{"a host listed twice in Hosts", hostsRefused("api.example.com", "API.example.com."),
			"Options.Hosts: Hosts[1] \"API.example.com.\" is Hosts[0] \"api.example.com\" again once normalised (api.example.com): list each host once", false},
		{"TLS with a nil config", func(*bites.App) { here(); bites.TLS(nil) },
			"TLS: the TLS config is nil; give a *tls.Config with a certificate", false},
		{"TLS with a config that has no certificate", func(*bites.App) { here(); bites.TLS(&tls.Config{}) },
			"TLS: the TLS config has no certificate: set Certificates, GetCertificate or GetConfigForClient", false},
		{"TLS with a config that offers h2", func(*bites.App) { here(); bites.TLS(tlsWith("h2", "http/1.1")) },
			`TLS: the TLS config offers "h2" in NextProtos, but bites speaks HTTP/1.1 only until its HTTP/2 engine exists (ADR 0017); a client that negotiated h2 would be sent HTTP/1.1 it cannot read. Remove "h2", or leave NextProtos empty`, false},
		{"TLS with a config that offers another protocol", func(*bites.App) { here(); bites.TLS(tlsWith("http/1.1", "spdy/3")) },
			`TLS: the TLS config offers "spdy/3" in NextProtos, but bites negotiates only "http/1.1", and "acme-tls/1" for a certificate challenge (ADR 0017); remove it, or leave NextProtos empty`, false},
		{"TLS with acme-tls/1 and only static certificates", func(*bites.App) { here(); bites.TLS(tlsWith("http/1.1", "acme-tls/1")) },
			`TLS: the TLS config offers "acme-tls/1" in NextProtos but has only static Certificates, which cannot answer a tls-alpn-01 challenge: set GetCertificate to the ACME client's (autocert's Manager.GetCertificate), or remove "acme-tls/1" (ADR 0017)`, false},
		{"TLS that verifies client certificates with no ClientCAs", func(*bites.App) { here(); bites.TLS(tlsVerifying(tls.RequireAndVerifyClientCert)) },
			"TLS: the TLS config verifies client certificates (ClientAuth RequireAndVerifyClientCert) but has no ClientCAs, so crypto/tls would accept any certificate the system's roots trust, which is any public CA's: set ClientCAs to the CAs that issue your clients' certificates (ADR 0066)", false},
		{"TLS that verifies a client certificate if given with no ClientCAs", func(*bites.App) { here(); bites.TLS(tlsVerifying(tls.VerifyClientCertIfGiven)) },
			"TLS: the TLS config verifies client certificates (ClientAuth VerifyClientCertIfGiven) but has no ClientCAs, so crypto/tls would accept any certificate the system's roots trust, which is any public CA's: set ClientCAs to the CAs that issue your clients' certificates (ADR 0066)", false},
		{"TLS given twice to one listener", func(a *bites.App) {
			cfg := tlsWith("http/1.1")
			here()
			a.Serve(context.Background(), nil, bites.TLS(cfg), bites.TLS(cfg))
		},
			"Serve: TLS is given twice: give one *tls.Config", false},
		{"a nil ListenOption", func(a *bites.App) { here(); a.Serve(context.Background(), nil, bites.ProxyProtocol(), nil) },
			"Serve: listen option 2 is nil", false},
		{"ListenUnix with no permission bits", func(*bites.App) { here(); bites.ListenUnix("/nonexistent/x.sock", 0) },
			"ListenUnix: the permission ---------- is not a set of permission bits: give the bits of the socket file, such as 0o660 for the owner and its group, which is who may connect", false},
		{"ListenUnix with bits beyond the permission bits", func(*bites.App) { here(); bites.ListenUnix("/nonexistent/x.sock", os.ModeSocket|0o660) },
			"ListenUnix: the permission Srw-rw---- is not a set of permission bits: give the bits of the socket file, such as 0o660 for the owner and its group, which is who may connect", false},
		{"Serve with a nil context", func(a *bites.App) { var ctx context.Context; here(); a.Serve(ctx, nil) },
			"Serve: the context is nil: give the context whose end stops the app, the one signal.NotifyContext returns for os.Interrupt and syscall.SIGTERM", false},
		{"ListenAndServe with a nil context", func(a *bites.App) { var ctx context.Context; here(); a.ListenAndServe(ctx, ":0") },
			"ListenAndServe: the context is nil: give the context whose end stops the app, the one signal.NotifyContext returns for os.Interrupt and syscall.SIGTERM", false},
		{"ProxyProtocol on an app that trusts no proxy is refused at the serving call", func(a *bites.App) {
			ln := closedListener()
			here()
			a.Serve(context.Background(), ln, bites.ProxyProtocol())
		},
			"Serve: ProxyProtocol is given but the app trusts no proxy, so no peer could send the header: name the balancers in Options.TrustedProxies (ADR 0058)", false},
		{"ProxyProtocol on a TCP listener when only Unix peers are trusted is refused", func(*bites.App) {
			b := bites.New(bites.Options{TrustedProxies: bites.TrustedProxies{UnixSockets: true}})
			ln := closedListener()
			here()
			b.Serve(context.Background(), ln, bites.ProxyProtocol())
		},
			"Serve: ProxyProtocol on a TCP listener, but TrustedProxies has no Prefixes, so no peer on it could send the header: list the networks the balancer connects from (ADR 0058)", false},
		{"a negative UploadMemory in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{UploadMemory: -1}}) },
			"Options.Limits: Limits.UploadMemory is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 32 MiB", false},
		{"a negative MaxFieldBytes in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxFieldBytes: -1}}) },
			"Options.Limits: Limits.MaxFieldBytes is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 64 KiB", false},
		{"a negative MaxFormBytes in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxFormBytes: -1}}) },
			"Options.Limits: Limits.MaxFormBytes is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 1 MiB", false},
		{"an UploadDir that does not exist", func(*bites.App) {
			here()
			bites.New(bites.Options{Limits: bites.Limits{UploadDir: "/nonexistent/bites-upload-dir"}})
		},
			`Options.Limits: Limits.UploadDir is "/nonexistent/bites-upload-dir", which cannot hold an upload: it does not exist; it is where a file too large for memory waits while a handler runs, so give a directory that exists and the process can write, or leave it empty for os.TempDir()`, false},
		{"a negative MaxHead in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxHead: -1}}) },
			"Options.Limits: Limits.MaxHead is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 8 KiB", false},
		{"a negative MaxFields in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxFields: -1}}) },
			"Options.Limits: Limits.MaxFields is -1, which is not a limit: a limit cannot be switched off, so give a positive number of fields, or zero for the default of 100", false},
		{"a negative MaxBody in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxBody: -1}}) },
			"Options.Limits: Limits.MaxBody is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 1 MiB", false},
		{"a negative HeadTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{HeadTimeout: -time.Second}}) },
			"Options.Limits: Limits.HeadTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 10 s", false},
		{"a negative BodyTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{BodyTimeout: -time.Second}}) },
			"Options.Limits: Limits.BodyTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 30 s", false},
		{"a negative IdleTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{IdleTimeout: -time.Second}}) },
			"Options.Limits: Limits.IdleTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 60 s", false},
		{"a negative WriteTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{WriteTimeout: -time.Second}}) },
			"Options.Limits: Limits.WriteTimeout is -1s, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 30 s", false},
		{"a negative MaxConns in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxConns: -1}}) },
			"Options.Limits: Limits.MaxConns is -1, which is not a limit: a limit cannot be switched off, so give a positive number of connections, or zero for the default of 90% of the file descriptor limit", false},
		{"a negative MaxDepth in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxDepth: -1}}) },
			"Options.Limits: Limits.MaxDepth is -1, which is not a limit: a limit cannot be switched off, so give a positive number of levels, or zero for the default of 64", false},
		{"a negative HandlerTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{HandlerTimeout: -1}}) },
			"Options.Limits: Limits.HandlerTimeout is -1ns, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 30 s", false},
		{"a negative HandshakeTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{HandshakeTimeout: -1}}) },
			"Options.Limits: Limits.HandshakeTimeout is -1ns, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 10 s", false},
		{"TextFormat for bites.ULID", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[bites.ULID]("ulid")}})
		},
			`TextFormat[ULID]: bites.ULID is read, written and described by the core as format "ulid" (ADR 0109): use it as it is, and register only a ULID type of another package`, false},
		{"TextFormat with no format", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[foreignText]("")}})
		},
			`TextFormat[foreignText]: the format is empty, which names no format: give the OpenAPI format, such as "uuid"`, false},
		{"TextFormat for a type with no UnmarshalText", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[writeOnlyText]("uuid")}})
		},
			"TextFormat[writeOnlyText]: *writeOnlyText has no UnmarshalText method, so a request could not be decoded into it", false},
		{"TextFormat for a type with no MarshalText", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[readOnlyText]("uuid")}})
		},
			"TextFormat[readOnlyText]: readOnlyText has no MarshalText method, so a response would write it as the encoding of its fields and not as a string with this format", false},
		{"TextFormat for a pointer type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[*foreignText]("uuid")}})
		},
			"TextFormat[*bites_test.foreignText]: it is a ptr, and the format belongs to the type a value has: register the concrete, non-pointer type", false},
		{"TextFormat for a type the core already knows", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[time.Time]("date-time")}})
		},
			"TextFormat[Time]: the core already reads and describes it with a format of its own", false},
		{"TextFormat twice with two formats", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[foreignText]("uuid"), bites.TextFormat[foreignText]("ulid")}})
		},
			`TextFormat[foreignText]: it is already registered with the format "uuid"`, false},
		{"JSONSchemaOf for a type with no JSON method", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[foreignText](bites.JSONSchema{Type: "string"})}})
		},
			"JSONSchemaOf[foreignText]: foreignText has no JSON method, so it is described by its fields and a registration would hide them: if it has a text form, use TextFormat", false},
		{"JSONSchemaOf with a type that is not a JSON type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "timestamp"})}})
		},
			`JSONSchemaOf[stamp]: the type is "timestamp", which is not a JSON type: give one of string, number, integer, boolean, object, array, any`, false},
		{"JSONSchemaOf with no type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Format: "date-time"})}})
		},
			`JSONSchemaOf[stamp]: the type is "", which is not a JSON type: give one of string, number, integer, boolean, object, array, any`, false},
		{"JSONSchemaOf with a format on an object", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "object", Format: "date-time"})}})
		},
			`JSONSchemaOf[stamp]: a format belongs to a string, number or integer, and the type is "object"`, false},
		{"JSONSchemaOf nullable and free-form", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "any", Nullable: true})}})
		},
			"JSONSchemaOf[stamp]: a free-form value already admits null: drop Nullable", false},
		{"JSONSchemaOf for a pointer type", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[*stamp](bites.JSONSchema{Type: "string"})}})
		},
			"JSONSchemaOf[*bites_test.stamp]: it is a ptr, and the schema belongs to the type a value has: register the concrete, non-pointer type", false},
		{"JSONSchemaOf for a type the core already knows", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[time.Time](bites.JSONSchema{Type: "string"})}})
		},
			"JSONSchemaOf[Time]: the core already reads and describes it with a format of its own", false},
		{"JSONSchemaOf for json.RawMessage", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[json.RawMessage](bites.JSONSchema{Type: "any"})}})
		},
			"JSONSchemaOf[Value]: the core already describes it as free-form JSON, which needs no registration", false},
		{"JSONSchemaOf twice with two schemas", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string"}), bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "object"})}})
		},
			"JSONSchemaOf[stamp]: it is already registered with a different schema", false},
		{"JSONSchemaOf for a type registered with WithTextFormat", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[stampText]("date-time"), bites.JSONSchemaOf[stampText](bites.JSONSchema{Type: "string"})}})
		},
			"JSONSchemaOf[stampText]: it is already registered with TextFormat, and a type is described one way", false},
		{"TextFormat for a type registered with WithJSONSchema", func(*bites.App) {
			here()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stampText](bites.JSONSchema{Type: "string"}), bites.TextFormat[stampText]("date-time")}})
		},
			"TextFormat[stampText]: it is already registered with JSONSchemaOf, and a type is described one way", false},
		{"Options.Health with a Live path that does not begin with a slash is refused", func(*bites.App) { here(); bites.New(bites.Options{Health: bites.Health{Live: "livez"}}) },
			`Options.Health: Health.Live is "livez", which is not a path: it must start with a slash and have no wildcard, query or fragment`, false},
		{"Options.Health with a Ready path that has a wildcard is refused", func(*bites.App) { here(); bites.New(bites.Options{Health: bites.Health{Ready: "/ready/{x}"}}) },
			`Options.Health: Health.Ready is "/ready/{x}", which is not a path: it must start with a slash and have no wildcard, query or fragment`, false},
		{"Options.Health with the same path for Live and Ready is refused", func(*bites.App) {
			bites.New(bites.Options{Health: at(bites.Health{Live: "/health", Ready: "/health"})})
		},
			`Options.Health: Health.Live and Health.Ready are both "/health": a probe could not tell liveness from readiness; give each its own path`, false},
		{"a route at the Live path of Options.Health is refused naming both", func(*bites.App) {
			a := bites.New(bites.Options{Health: atFirst(bites.Health{Live: "/livez", Ready: "/readyz"})})

			a.Public().Get(at("/livez"), ok[Empty])
			checked(a)
		},
			"GET /livez: /livez is the Live path of Options.Health (given at refusal_app_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Live another path, or set Health.Off\n\tregistered at refusal_app_test.go:%[1]d", true},
		{"a WebSocket route at the Ready path of Options.Health is refused naming both", func(*bites.App) {
			a := bites.New(bites.Options{Health: atFirst(bites.Health{Live: "/livez", Ready: "/readyz"})})

			a.Public().WebSocket(at("/readyz"), wsOK)
			checked(a)
		},
			"WebSocket /readyz: /readyz is the Ready path of Options.Health (given at refusal_app_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Ready another path, or set Health.Off\n\tregistered at refusal_app_test.go:%[1]d", true},
		{"a group route at the Live path of Options.Health is refused naming both", func(*bites.App) {
			a := bites.New(bites.Options{Health: atFirst(bites.Health{Live: "/ops/livez"})})

			a.Public().Group("/ops").Get(at("/livez"), ok[Empty])
			checked(a)
		},
			"GET /ops/livez: /ops/livez is the Live path of Options.Health (given at refusal_app_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Live another path, or set Health.Off\n\tregistered at refusal_app_test.go:%[1]d", true},
		{"the API document at the Ready path of Options.Health is refused naming both", func(*bites.App) {
			a := bites.New(bites.Options{Health: atFirst(bites.Health{Ready: "/readyz"})})

			a.Public().OpenAPI(at("/readyz"), bites.Info{Title: "t", Version: "1"})
			checked(a)
		},
			"OpenAPI /readyz: /readyz is the Ready path of Options.Health (given at refusal_app_test.go:%[2]d), which is answered before any route, so this route would never run: give the route or Health.Ready another path, or set Health.Off\n\tregistered at refusal_app_test.go:%[1]d", true},
		{"a negative ShutdownDelay is refused", func(*bites.App) { here(); bites.New(bites.Options{ShutdownDelay: -time.Second}) },
			"Options.ShutdownDelay: the delay is -1s, which is not a delay: give zero for none, or a positive duration such as 5*time.Second", false},
		{"Options.TrustedProxies with a zero prefix is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), {}}})})
		},
			"Options.TrustedProxies: Prefixes[1] is not a valid prefix (the zero netip.Prefix, or a length past the address): build it with netip.ParsePrefix", false},
		{"Options.TrustedProxies with an IPv4 prefix of length 0 is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}})})
		},
			"Options.TrustedProxies: Prefixes[0] 0.0.0.0/0 trusts every peer, so any client could name any address in X-Forwarded-For: list the networks of your proxies", false},
		{"Options.TrustedProxies with an IPv6 prefix of length 0 is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("::/0")}, Header: "X-Real-IP"})})
		},
			"Options.TrustedProxies: Prefixes[0] ::/0 trusts every peer, so any client could name any address in X-Real-IP: list the networks of your proxies", false},
		{"Options.TrustedProxies with a header that is not a token is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Header: "X Real IP"})})
		},
			`Options.TrustedProxies: Header "X Real IP" is not an HTTP header name`, false},
		{"Options.TrustedProxies with the Forwarded header is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Header: "Forwarded"})})
		},
			`Options.TrustedProxies: Header "Forwarded" is not read: its elements are "for=...;proto=...;host=..." pairs, not one address, and only the X-Forwarded-* headers are read (ADR 0025); name X-Forwarded-For (the default), or the single-address header your proxy writes`, false},
		{"Options.TrustedProxies with X-Forwarded-Host as the address header is refused in New", func(*bites.App) {
			bites.New(bites.Options{TrustedProxies: at(bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Header: "X-Forwarded-Host"})})
		},
			`Options.TrustedProxies: Header "X-Forwarded-Host" does not carry the client's address: name X-Forwarded-For (the default), or the single-address header your proxy writes (CF-Connecting-IP, X-Real-IP); the forwarded host and prefix are ForwardedHost and ForwardedPrefix`, false},
		{"a negative WebSocketCloseSpread is refused", func(*bites.App) { here(); bites.New(bites.Options{WebSocketCloseSpread: -time.Second}) },
			"Options.WebSocketCloseSpread: the window is -1s, which is not a window: give a positive duration such as 10*time.Second, or zero for the default of 3s", false},
	})
}

// closedListener is a TCP listener already closed: a row refused before it is served on.
func closedListener() net.Listener {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	ln.Close()
	return ln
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

// hostsRefused is a row that gives New the Hosts list hosts; here() and New share its line.
func hostsRefused(hosts ...string) func(*bites.App) {
	return func(*bites.App) { here(); bites.New(bites.Options{Hosts: hosts}) }
}
