package bites_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nevindra/bites"
)

// The rows of the refusal table of ADR 0007 for policies and Providers, the auth providers, signed
// URLs, and the Signer and Sealer. The harness (here, at, the runner and the shared fixtures) is
// refusal_test.go.

// formPolicy asks for a Form section, which a policy cannot read.
func formPolicy(context.Context, bites.Request, struct{ Form struct{ A int } }) error { return nil }

type signedClash struct {
	Query struct{ Signature string }
}

func customWho(context.Context, bites.Request, struct{}) (Principal, error) {
	return Principal{}, nil
}

// BothWho asks for the caller and for the caller as optional.
type BothWho struct {
	P Principal
	Q bites.Opt[Principal]
}

func basicNobody(context.Context, string, string) (Principal, error) {
	return Principal{}, bites.ErrInvalidCredentials
}

// The types of the Provider rows: PA needs PB in needsB, and PB needs PA in needsA.
type (
	PB        struct{}
	WithA     struct{ A PA }
	Pn[T any] struct{}
	Many      struct {
		F0  Pn[[0]int]
		F1  Pn[[1]int]
		F2  Pn[[2]int]
		F3  Pn[[3]int]
		F4  Pn[[4]int]
		F5  Pn[[5]int]
		F6  Pn[[6]int]
		F7  Pn[[7]int]
		F8  Pn[[8]int]
		F9  Pn[[9]int]
		F10 Pn[[10]int]
		F11 Pn[[11]int]
		F12 Pn[[12]int]
		F13 Pn[[13]int]
		F14 Pn[[14]int]
		F15 Pn[[15]int]
		F16 Pn[[16]int]
	}
)

func needsB(context.Context, bites.Request, struct{ B PB }) (PA, error) { return PA{}, nil }
func needsA(context.Context, bites.Request, struct{ A PA }) (PB, error) { return PB{}, nil }
func selfA(context.Context, bites.Request, struct{ A PA }) (PA, error)  { return PA{}, nil }
func intDeps(context.Context, bites.Request, int) (PA, error)           { return PA{}, nil }
func queryDep(context.Context, bites.Request, struct{ Query struct{ Tenant string } }) (PA, error) {
	return PA{}, nil
}

func pathDep(context.Context, bites.Request, struct{ Path struct{ ID int64 } }) (PA, error) {
	return PA{}, nil
}

func stringHeaderDep(context.Context, bites.Request, struct{ Header string }) (PA, error) {
	return PA{}, nil
}

func hiddenDep(context.Context, bites.Request, struct{ b PB }) (PA, error) {
	return PA{}, nil
}

func providePn[T any](a *bites.App) {
	a.Provide(func(context.Context, bites.Request, struct{}) (Pn[T], error) { return Pn[T]{}, nil })
}

func provideMany(a *bites.App) {
	providePn[[0]int](a)
	providePn[[1]int](a)
	providePn[[2]int](a)
	providePn[[3]int](a)
	providePn[[4]int](a)
	providePn[[5]int](a)
	providePn[[6]int](a)
	providePn[[7]int](a)
	providePn[[8]int](a)
	providePn[[9]int](a)
	providePn[[10]int](a)
	providePn[[11]int](a)
	providePn[[12]int](a)
	providePn[[13]int](a)
	providePn[[14]int](a)
	providePn[[15]int](a)
	providePn[[16]int](a)
}

func TestEveryMistakeInAPolicyOrAProviderIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_policy_test.go", []refusal{
		{"a provided type whose Provider needs a type no Provider covers", func(a *bites.App) { here(); a.Provide(needsB); a.Get("/x", ok[WithA]) },
			"GET /x: WithA.A needs PA (at refusal_policy_test.go:%[1]d) needs PB, and no Provider of PB covers this route\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"Providers that need each other", func(a *bites.App) { here(); a.Provide(needsB); a.Provide(needsA); a.Get("/x", ok[WithA]) },
			"GET /x: the Providers form a cycle: WithA.A needs PA (at refusal_policy_test.go:%[1]d) needs PB (at refusal_policy_test.go:%[1]d) needs PA\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a Provider that needs its own type", func(a *bites.App) { here(); a.Provide(selfA) },
			"app: Provide[PA]: the Provider of PA needs PA, which is a cycle; a Provider that refines a value provides a distinct type, such as Admin from User", false},
		{"a Provider whose dependencies are not a struct", func(a *bites.App) { here(); a.Provide(intDeps) },
			"app: Provide[PA]: the Provider's dependencies are int; they must be a struct whose fields are the provided types it needs, or struct{} when it needs none", false},
		{"a Provider with an unexported dependency", func(a *bites.App) { here(); a.Provide(hiddenDep) },
			"app: Provide[PA]: the dependency b is unexported, so nothing can fill it", false},
		{"a Provider that asks for a Path section", func(a *bites.App) { here(); a.Provide(pathDep) },
			"app: Provide[PA]: the dependency Path is a section a Provider cannot read; a Provider reads a Header, a Cookie or (on a route a browser opens without headers) a Query section, and the path and the body are the Input's: ask for the value in the Input, or give the Provider a Header", false},
		{"a Provider's Query section on a route that is not a WebSocket or an event stream", func(a *bites.App) {
			a.Provide(queryDep)
			here()
			a.Get("/x", ok[WithA])
		}, "GET /x: WithA: Provide[PA] reads a Query section, which a Provider may read only on a route a browser opens without headers of its own, a WebSocket route or one that answers Events: elsewhere send the value in a header, or ask for it in the Input", false},
		{"a Provider whose Header section is not a struct", func(a *bites.App) { here(); a.Provide(stringHeaderDep) },
			"app: Provide[PA]: the dependency Header is a section and must be a struct, not string", false},
		{"a nil Provider", func(a *bites.App) { here(); a.Provide[PA, struct{}](nil) },
			"app: Provide[PA]: the Provider is nil", false},
		{"a nil Provider as an option", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Provide[PA, struct{}](nil)) },
			"GET /x: Provide[PA]: the Provider is nil", false},
		{"a second Provider of a type in the app", func(a *bites.App) { here(); a.Provide(provA); a.Provide(provA) },
			"app: Provide[PA]: this scope already has a Provider of PA (at refusal_policy_test.go:%[1]d); a scope has one Provider for a type\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a second Provider of a type in a group's options", func(a *bites.App) { here(); a.Group("/g", bites.Provide(provA), bites.Provide(provA)) },
			`group "/g": Provide[PA]: this scope already has a Provider of PA (at refusal_policy_test.go:%[1]d); a scope has one Provider for a type` + "\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a group Provider of a type the app provides", func(a *bites.App) { here(); a.Provide(provA); a.Group("/g").Provide(provA) },
			`group "/g": Provide[PA]: an enclosing scope already has a Provider of PA (at refusal_policy_test.go:%[1]d); use Override[PA] to replace it for this scope and those inside it` + "\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a route Provider of a type a group provides", func(a *bites.App) {
			var g *bites.Group
			func() { here(); g = a.Group("/g", bites.Provide(provA)) }()
			func() { hereFirst(); g.Get("/x", ok[Empty], bites.Provide(provA)) }()
		}, "GET /g/x: Provide[PA]: an enclosing scope already has a Provider of PA (at refusal_policy_test.go:%d); use Override[PA] to replace it for this scope and those inside it\n\tregistered at refusal_policy_test.go:%d", true},
		{"an Override with nothing to replace", func(a *bites.App) { here(); a.Group("/g").Override(provA) },
			`group "/g": Override[PA]: no enclosing scope has a Provider of PA to replace; use Provide[PA]`, false},
		{"an Override of the same scope's own Provider", func(a *bites.App) { here(); a.Group("/g", bites.Provide(provA), bites.Override(provA)) },
			`group "/g": Override[PA]: the Provider of PA it would replace is this scope's own (at refusal_policy_test.go:%[1]d); an Override replaces one from an enclosing scope, so keep one of the two` + "\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"an Override option with nothing to replace", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Override(provA)) },
			"GET /x: Override[PA]: no enclosing scope has a Provider of PA to replace; use Provide[PA]", false},
		{"a route that needs more Providers than a route runs", func(a *bites.App) { provideMany(a); here(); a.Get("/x", ok[Many]) },
			"GET /x: Many needs 17 Providers; a route runs at most 16", false},
		{"BearerAuth with a nil verification function is refused at construction", func(*bites.App) {
			bites.BearerAuth[Principal](at[func(context.Context, string) (Principal, error)](nil))
		},
			"BearerAuth: the verification function is nil: give the function that decides whether a credential is good", false},
		{"BasicAuth with two options values is refused at construction", func(*bites.App) {
			bites.BasicAuth(at(basicNobody), bites.AuthOptions{}, bites.AuthOptions{})
		},
			"BasicAuth: 2 options values were given; give one AuthOptions", false},
		{"BearerAuth with a realm a quoted string cannot carry is refused at construction", func(*bites.App) {
			bites.BearerAuth(at(verifyToken), bites.AuthOptions{Realm: `my "api"`})
		},
			`BearerAuth: Realm "my \"api\"" has a character a quoted realm cannot carry: use printable ASCII without a double quote or a backslash`, false},
		{"BearerAuth with a Header is refused at construction", func(*bites.App) {
			bites.BearerAuth(at(verifyToken), bites.AuthOptions{Header: "X-Token"})
		},
			`BearerAuth: Header is "X-Token", but BearerAuth reads Authorization, as its RFC says; Header is for APIKeyAuth`, false},
		{"BasicAuth with a Recognise is refused at construction", func(*bites.App) {
			bites.BasicAuth(at(basicNobody), bites.AuthOptions{Recognise: func(string) bool { return true }})
		},
			"BasicAuth: Recognise is set, but BasicAuth has no Bearer token to recognise; Recognise is for BearerAuth", false},
		{"APIKeyAuth with a Recognise is refused at construction", func(*bites.App) {
			bites.APIKeyAuth(at(verifyToken), bites.AuthOptions{Recognise: func(string) bool { return true }})
		},
			"APIKeyAuth: Recognise is set, but APIKeyAuth has no Bearer token to recognise; Recognise is for BearerAuth", false},
		{"APIKeyAuth with a header that is not a token is refused at construction", func(*bites.App) {
			bites.APIKeyAuth(at(verifyToken), bites.AuthOptions{Header: "X Key"})
		},
			`APIKeyAuth: Header "X Key" is not an HTTP header name`, false},
		{"APIKeyAuth reading Authorization is refused at construction", func(*bites.App) {
			bites.APIKeyAuth(at(verifyToken), bites.AuthOptions{Header: "authorization"})
		},
			"APIKeyAuth: Header is authorization, whose value is not a bare key: use BearerAuth for a token in Authorization, or a header of the key's own (X-API-Key)", false},
		{"CustomAuth with a nil Provider is refused at construction", func(*bites.App) {
			bites.CustomAuth[Principal](bites.SecurityScheme{Type: "mutualTLS"}, at[func(context.Context, bites.Request, struct{}) (Principal, error)](nil))
		},
			"CustomAuth: the Provider is nil", false},
		{"CustomAuth with a Type it cannot state is refused at construction", func(*bites.App) {
			bites.CustomAuth(at(bites.SecurityScheme{Type: "oauth2"}), customWho)
		},
			`CustomAuth: Type "oauth2" is not a scheme CustomAuth states: give "http", "apiKey", "mutualTLS" or "openIdConnect" (an OAuth 2 access token is Type "http" with Scheme "bearer")`, false},
		{"CustomAuth of Type http with no Scheme is refused at construction", func(*bites.App) {
			bites.CustomAuth(at(bites.SecurityScheme{Type: "http"}), customWho)
		},
			`CustomAuth: Scheme "" is not an HTTP auth scheme: give a token, such as "bearer" or "digest"`, false},
		{"CustomAuth with a BearerFormat for a scheme that is not bearer is refused at construction", func(*bites.App) {
			bites.CustomAuth(at(bites.SecurityScheme{Type: "http", Scheme: "basic", BearerFormat: "JWT"}), customWho)
		},
			`CustomAuth: BearerFormat is given, but Scheme is "basic": a bearer format describes a Bearer token`, false},
		{"CustomAuth of an API key in the query is refused at construction", func(*bites.App) {
			bites.CustomAuth(at(bites.SecurityScheme{Type: "apiKey", In: "body", Name: "key"}), customWho)
		},
			`CustomAuth: In "body" is not where an API key is described: give "header", "cookie" or, for a Provider that reads a Query section on a WebSocket or event stream route, "query"`, false},
		{"CustomAuth of an API key in Authorization is refused at construction", func(*bites.App) {
			bites.CustomAuth(at(bites.SecurityScheme{Type: "apiKey", In: "header", Name: "Authorization"}), customWho)
		},
			`CustomAuth: Name "Authorization" is not the header of a key: give a header name of its own, such as X-API-Key (Authorization is Type "http", a cookie is In "cookie")`, false},
		{"CustomAuth of an API key in a cookie whose name is not a token is refused at construction", func(*bites.App) {
			bites.CustomAuth(at(bites.SecurityScheme{Type: "apiKey", In: "cookie", Name: "my sid"}), customWho)
		},
			`CustomAuth: Name "my sid" is not a cookie name: use an HTTP token`, false},
		{"CustomAuth of OpenID Connect with a URL that is not absolute is refused at construction", func(*bites.App) {
			bites.CustomAuth(at(bites.SecurityScheme{Type: "openIdConnect", OpenIDConnectURL: "/.well-known/openid-configuration"}), customWho)
		},
			`CustomAuth: OpenIDConnectURL "/.well-known/openid-configuration" is not an absolute URL: give the provider's discovery document, such as https://id.example.com/.well-known/openid-configuration`, false},
		{"CustomAuth with a field its Type does not have is refused at construction", func(*bites.App) {
			bites.CustomAuth(at(bites.SecurityScheme{Type: "mutualTLS", Name: "X-Client-Cert"}), customWho)
		},
			`CustomAuth: Name is given, but a scheme of Type "mutualTLS" has no Name`, false},
		{"AnyAuth of one Provider is refused at construction", func(*bites.App) {
			bites.AnyAuth(at(bites.BearerAuth(verifyToken)))
		},
			"AnyAuth: it chooses among two Providers or more, and 1 is given: give a single one to Provide directly", false},
		{"AnyAuth with a nil Provider is refused at construction", func(*bites.App) {
			bites.AnyAuth(at(bites.BearerAuth(verifyToken)), nil)
		},
			"AnyAuth: Provider 2 is nil", false},
		{"AnyAuth of two Providers of one credential is refused at construction", func(*bites.App) {
			bites.AnyAuth(at(bites.BearerAuth(verifyToken)), bites.CustomAuth(bites.SecurityScheme{Type: "http", Scheme: "Bearer"}, customWho))
		},
			"AnyAuth: Provider 2 reads the bearer scheme of Authorization, as Provider 1 does, so it would never run: keep one of the two", false},
		{"NewSigner with no key is refused at construction", func(*bites.App) { here(); bites.NewSigner() },
			"NewSigner: no key is given: give at least one key of 32 random bytes (crypto/rand), kept outside the source", false},
		{"NewSigner with a key that is not 32 bytes is refused at construction", func(*bites.App) { bites.NewSigner(at(key(1)[:16])) },
			"NewSigner: key 1 is 16 bytes; a signing key is 32 random bytes", false},
		{"NewSigner with a key of zeros is refused at construction", func(*bites.App) { bites.NewSigner(key(1), at(make([]byte, 32))) },
			"NewSigner: key 2 is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand", false},
		{"NewSigner with the same key twice is refused at construction", func(*bites.App) { bites.NewSigner(key(1), at(key(1))) },
			"NewSigner: key 2 is the same key as key 1", false},
		{"NewSealer with an empty purpose is refused at construction", func(*bites.App) { here(); bites.NewSealer[string]("", key(1)) },
			"NewSealer: purpose is empty: say what the value is for, as \"oauth-refresh-token\", so a value sealed for one use never opens as another", false},
		{"NewSealer with a purpose that is not visible ASCII is refused at construction", func(*bites.App) { here(); bites.NewSealer[string]("oauth refresh", key(1)) },
			"NewSealer: purpose \"oauth refresh\" holds a space, a control or a non-ASCII byte: use visible ASCII characters, as \"oauth-refresh-token\"", false},
		{"NewSealer with a purpose over 64 bytes is refused at construction", func(*bites.App) { here(); bites.NewSealer[string](strings.Repeat("p", 65), key(1)) },
			"NewSealer: purpose is 65 bytes; at most 64: it names a use, not the value", false},
		{"NewSealer with no key is refused at construction", func(*bites.App) { here(); bites.NewSealer[string]("token") },
			"NewSealer: no key is given: give at least one key of 32 random bytes (crypto/rand), kept outside the source", false},
		{"NewSealer with a key that is not 32 bytes is refused at construction", func(*bites.App) { bites.NewSealer[string]("token", at(key(1)[:16])) },
			"NewSealer: key 1 is 16 bytes; a sealing key is 32 random bytes, for AES-256-GCM", false},
		{"NewSealer with a key of zeros is refused at construction", func(*bites.App) { bites.NewSealer[string]("token", key(1), at(make([]byte, 32))) },
			"NewSealer: key 2 is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand", false},
		{"NewSealer with the same key twice is refused at construction", func(*bites.App) { bites.NewSealer[string]("token", key(1), at(key(1))) },
			"NewSealer: key 2 is the same key as key 1", false},
		{"NewSealer of a type that cannot be encoded as JSON is refused at construction", func(*bites.App) { here(); bites.NewSealer[chan int]("token", key(1)) },
			"NewSealer: chan int cannot be encoded as JSON: a sealed value is the JSON of its type, so give a type of exported fields, as a Session's", false},
		{"SignedBy with a nil Signer is refused", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.SignedBy(nil)) },
			"GET /x: SignedBy is given no Signer: make one with NewSigner(key) and give it here", false},
		{"SignedBy with a Signer that has no key is refused", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.SignedBy(&bites.Signer{})) },
			"GET /x: SignedBy is given no Signer: make one with NewSigner(key) and give it here", false},
		{"SignedBy twice on a route is refused", func(a *bites.App) {
			s := bites.NewSigner(key(1))
			here()
			a.Get("/x", ok[Empty], bites.SignedBy(s), bites.SignedBy(s))
		},
			"GET /x: SignedBy is given twice (a group may have given one): a route is checked by one Signer, so keep one SignedBy, and give its Signer the old key as a second key to rotate", false},
		{"SignedBy on a route of a group that has it is refused", func(a *bites.App) {
			s := bites.NewSigner(key(1))
			g := a.Group("/g", bites.SignedBy(s))
			here()
			g.Get("/x", ok[Empty], bites.SignedBy(s))
		},
			"GET /g/x: SignedBy is given twice (a group may have given one): a route is checked by one Signer, so keep one SignedBy, and give its Signer the old key as a second key to rotate", false},
		{"a Query section that reads the signature parameter of a signed route is refused", func(a *bites.App) {
			here()
			a.Get("/x", ok[signedClash], bites.SignedBy(bites.NewSigner(key(1))))
		},
			`GET /x: signedClash: the route is given SignedBy, whose URL carries a query parameter "signature" of its own, and the Query section or a Provider also reads "signature": rename that parameter, since the two would be one`, false},
		{"a policy's dependency that no Provider covers is refused, naming the policy", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Policy(needsUser)) },
			"GET /x: Policy (at refusal_policy_test.go:%[1]d) needs User, and no Provider of User covers this route\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a Path section in a policy's dependencies is refused", func(a *bites.App) { here(); a.Get("/x/{id}", ok[Empty], bites.Policy(pathPolicy)) },
			"GET /x/{id}: Policy: the dependency Path is a section a policy cannot read; a policy reads a Header, a Cookie or (on a route a browser opens without headers) a Query section, and the path and the body are the Input's, decoded after the policy has allowed the request: a check that needs the resource the route loads (its owner) belongs in the handler, which returns Forbidden", false},
		{"a Body section in a policy's dependencies is refused", func(a *bites.App) { here(); a.Post("/x", ok[Empty], bites.Policy(bodyPolicy)) },
			"POST /x: Policy: the dependency Body is a section a policy cannot read; a policy reads a Header, a Cookie or (on a route a browser opens without headers) a Query section, and the path and the body are the Input's, decoded after the policy has allowed the request: a check that needs the resource the route loads (its owner) belongs in the handler, which returns Forbidden", false},
		{"a Form section in a policy's dependencies is refused", func(a *bites.App) { here(); a.Post("/x", ok[Empty], bites.Policy(formPolicy)) },
			"POST /x: Policy: the dependency Form is a section a policy cannot read; a policy reads a Header, a Cookie or (on a route a browser opens without headers) a Query section, and the path and the body are the Input's, decoded after the policy has allowed the request: a check that needs the resource the route loads (its owner) belongs in the handler, which returns Forbidden", false},
		{"a Query section in a policy's dependencies on a route a browser sends headers to is refused", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Policy(queryPolicy)) },
			"GET /x: Empty: Policy (at refusal_policy_test.go:%[1]d) reads a Query section, which a policy may read only on a route a browser opens without headers of its own, a WebSocket route or one that answers Events: elsewhere send the value in a header, or ask for it in the Input\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a policy whose dependencies are not a struct is refused", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Policy(intPolicy)) },
			"GET /x: Policy: the policy's dependencies are int; they must be a struct whose fields are the provided types it needs, or struct{} when it needs none", false},
		{"an unexported dependency of a policy is refused", func(a *bites.App) { here(); a.Get("/x", ok[Empty], bites.Policy(hiddenPolicy)) },
			"GET /x: Policy: the dependency user is unexported, so nothing can fill it", false},
		{"a route with more than 16 Providers and policies together is refused", func(a *bites.App) { here(); a.Get("/x", ok[Empty], seventeen()...) },
			"GET /x: Empty needs 0 Providers and has 17 policies, 17 steps in all; a route runs at most 16 Providers and policies together: join policies that always go together into one function", false},
		{"an Opt field whose type's Provider reads no credential", func(a *bites.App) {
			a.Provide(atFirst(customWho))
			a.Get(at("/x"), maybeWho)
		},
			"GET /x: MaybeWho.P is not a section (Path, Query, Header, Cookie, Form or Body), and no Provider of Opt[Principal] covers this route; the Provider of Principal (at refusal_policy_test.go:%[2]d) does not read a credential the framework knows, so it has no optional form: make it with BearerAuth, BasicAuth, APIKeyAuth, CustomAuth or AnyAuth, or provide Opt[Principal] itself\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a route that needs a credential and the same one as optional", func(a *bites.App) {
			a.Provide(bites.BearerAuth(verifyToken))
			a.Get(at("/x"), ok[BothWho])
		},
			"GET /x: BothWho needs both Principal and Opt[Principal], so the credential is required on this route: ask for Principal", false},
	})
}
