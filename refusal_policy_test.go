package bites_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/seal"
	"github.com/nevindra/bites/session"
)

// The rows of the refusal table of ADR 0007 for policies and Providers, the credentials, signed
// URLs, secrets and keys, and the Signer and Sealer. The harness (here, at, the runner and the
// shared fixtures) is refusal_test.go.

// The dependencies of the policy rows are unnamed structs, as a bundle must be.
func formPolicy(context.Context, struct{ Form struct{ A int } }) error { return nil }

type signedClash struct {
	Signature string `query:"signature"`
}

// BothWho asks for the caller and for the caller as optional.
type BothWho struct {
	P Principal
	Q bites.Opt[Principal]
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

func needsB(context.Context, struct{ B PB }) (PA, error) { return PA{}, nil }
func needsA(context.Context, struct{ A PA }) (PB, error) { return PB{}, nil }
func selfA(context.Context, struct{ A PA }) (PA, error)  { return PA{}, nil }
func intDeps(context.Context, int) (PA, error)           { return PA{}, nil }
func pathKeyDep(context.Context, struct {
	Key bites.APIKeyCredential `path:"key"`
}) (PA, error) {
	return PA{}, nil
}

func queryDep(context.Context, struct {
	Tenant string `query:"tenant"`
}) (PA, error) {
	return PA{}, nil
}

func pathDep(context.Context, struct {
	ID int64 `path:"id"`
}) (PA, error) {
	return PA{}, nil
}

func sectionDep(context.Context, struct{ Header struct{ Tenant string } }) (PA, error) {
	return PA{}, nil
}

func hiddenDep(context.Context, struct{ b PB }) (PA, error) { return PA{}, nil }

func jsonTagDep(context.Context, struct {
	T string `json:"t"`
}) (PA, error) {
	return PA{}, nil
}

func ruleOnlyDep(context.Context, struct {
	T string `validate:"min=2"`
}) (PA, error) {
	return PA{}, nil
}

func untaggedKeyDep(context.Context, struct{ Key bites.APIKeyCredential }) (PA, error) {
	return PA{}, nil
}

func queryKeyDep(context.Context, struct {
	Key bites.APIKeyCredential `query:"key"`
}) (PA, error) {
	return PA{}, nil
}

func authKeyDep(context.Context, struct {
	Key bites.APIKeyCredential `header:"Authorization"`
}) (PA, error) {
	return PA{}, nil
}

func wholeKeyDep(context.Context, bites.APIKeyCredential) (PA, error) { return PA{}, nil }

func optRequestDep(context.Context, struct{ R bites.Opt[bites.Request] }) (PA, error) {
	return PA{}, nil
}

func providePn[T any](a *bites.App) {
	a.Provide(func(context.Context, struct{}) (Pn[T], error) { return Pn[T]{}, nil })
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
		{"a provided type whose Provider needs a type no Provider covers", func(a *bites.App) { here(); a.Provide(needsB); a.Public().Get("/x", ok[WithA]) },
			"GET /x: WithA.A needs PA (at refusal_policy_test.go:%[1]d) needs PB, and no Provider of PB covers this route; provide it with app.Provide, or, if it is a bundle of dependencies, write it as an unnamed struct in the parameter of the function (an unnamed struct is a bundle, a named type is one dependency)\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"Providers that need each other", func(a *bites.App) { here(); a.Provide(needsB); a.Provide(needsA); a.Public().Get("/x", ok[WithA]) },
			"GET /x: the Providers form a cycle: WithA.A needs PA (at refusal_policy_test.go:%[1]d) needs PB (at refusal_policy_test.go:%[1]d) needs PA\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a Provider that needs its own type", func(a *bites.App) { here(); a.Provide(selfA) },
			"app: Provide[PA]: the Provider of PA needs PA, which is a cycle; a Provider that refines a value provides a distinct type, such as Admin from User", false},
		{"a Provider whose dependencies are a type no Provider provides", func(a *bites.App) { here(); a.Provide(intDeps) },
			"app: Provide[PA]: the Provider's dependencies are int, which no Provider provides: ask for a provided type (a named type), Request, a credential type, or an unnamed struct of them, or struct{} when it needs none", false},
		{"a Provider with an unexported dependency", func(a *bites.App) { here(); a.Provide(hiddenDep) },
			"app: Provide[PA]: the dependency b is unexported, so nothing can fill it", false},
		{"a Provider that asks for a path value", func(a *bites.App) { here(); a.Provide(pathDep) },
			"app: Provide[PA]: the dependency ID reads path:\"id\", but the app has no wildcard in its prefix: add it to the Router's prefix, as Group(\"/orgs/{id}\"), and provide with that Router's Provide", false},
		{"a Router's Provider that reads a path value its prefix does not hold", func(a *bites.App) { here(); a.Public().Group("/orgs/{org}").Provide(pathDep) },
			"group \"/orgs/{org}\": Provide[PA]: the dependency ID reads path:\"id\", which the prefix of group \"/orgs/{org}\" does not hold (it has {org}): a Provider reads only the wildcards of its Router's prefix, because every route under the Router has them and no other does", false},
		{"a Router with no wildcard in its prefix whose Provider reads a path value", func(a *bites.App) { here(); a.Public().Group("/g").Provide(pathDep) },
			"group \"/g\": Provide[PA]: the dependency ID reads path:\"id\", but group \"/g\" has no wildcard in its prefix: add it to the Router's prefix, as Group(\"/orgs/{id}\"), and provide with that Router's Provide", false},
		{"a Provider that asks for a section of an earlier version", func(a *bites.App) { here(); a.Provide(sectionDep) },
			"app: Provide[PA]: the dependency Header is a section, which a Provider no longer takes: give each value its own field with a header tag, as `header:\"X-Token\"`", false},
		{"a Provider that asks for a value with a tag it does not read", func(a *bites.App) { here(); a.Provide(jsonTagDep) },
			"app: Provide[PA]: the dependency T has a json tag, which a Provider does not read: a dependency takes header, cookie or query (where the value is sent) and the rule tags validate, pattern, default and example", false},
		{"a Provider that asks for a value with a rule tag and no source", func(a *bites.App) { here(); a.Provide(ruleOnlyDep) },
			"app: Provide[PA]: the dependency T has a validate tag but no source: give it a header, cookie or query tag, as `header:\"X-Token\" validate:\"min=2\"`", false},
		{"a Provider's query field on a route that is not a WebSocket or an event stream", func(a *bites.App) {
			a.Provide(queryDep)
			here()
			a.Public().Get("/x", ok[WithA])
		}, "GET /x: WithA: Provide[PA] reads Tenant from the query, which a Provider may do only on a route a browser opens without headers of its own, a WebSocket route or one that answers Events: elsewhere send the value in a header, or ask for it in the Input", false},
		{"a Provider that asks for an API key with no tag", func(a *bites.App) { here(); a.Provide(untaggedKeyDep) },
			"app: Provide[PA]: the dependency Key is an APIKeyCredential with no tag to say where the key is sent: write `header:\"X-API-Key\"` or `cookie:\"sid\"` on it", false},
		{"a Provider that asks for an API key from the query", func(a *bites.App) { here(); a.Provide(queryKeyDep) },
			"app: Provide[PA]: the dependency Key is an APIKeyCredential read from a header or a cookie, `header:\"X-API-Key\"` or `cookie:\"sid\"`; a path or a query is kept in logs and histories, so a key is not read from one", false},
		{"a Provider that asks for an API key from the path", func(a *bites.App) { here(); a.Provide(pathKeyDep) },
			"app: Provide[PA]: the dependency Key is an APIKeyCredential read from a header or a cookie, `header:\"X-API-Key\"` or `cookie:\"sid\"`; a path or a query is kept in logs and histories, so a key is not read from one", false},
		{"a Provider that asks for an API key in Authorization", func(a *bites.App) { here(); a.Provide(authKeyDep) },
			"app: Provide[PA]: the dependency Key reads the header Authorization, whose value is not a bare key: ask for BearerCredential for a token in Authorization, or name a header of the key's own (X-API-Key)", false},
		{"a Provider whose whole dependency is an API key", func(a *bites.App) { here(); a.Provide(wholeKeyDep) },
			"app: Provide[PA]: the Provider asks for APIKeyCredential as its whole dependency, which does not say where the key is sent: ask for it in a struct whose field names the header or the cookie, as struct{ Key bites.APIKeyCredential `header:\"X-API-Key\"` }", false},
		{"a Provider that asks for the request view as optional", func(a *bites.App) { here(); a.Provide(optRequestDep) },
			"app: Provide[PA]: the dependency R is Opt[Request], but the request view is always there", false},
		{"a Provider of an unnamed struct", func(a *bites.App) {
			here()
			a.Provide(func(context.Context, struct{}) (struct{ A int }, error) { return struct{ A int }{}, nil })
		}, "app: Provide[struct { A int }]: the type struct { A int } is an unnamed struct, which a dependency reads as a bundle of several; give the provided type a name", false},
		{"a Provider of the request view", func(a *bites.App) {
			here()
			a.Provide(func(context.Context, struct{}) (bites.Request, error) { return bites.Request{}, nil })
		}, "app: Provide[Request]: Request is the request view, which the framework gives to an Input field, a Provider or a policy that asks for it; provide a type of your own", false},
		{"a Provider of a credential type", func(a *bites.App) {
			here()
			a.Provide(func(context.Context, struct{}) (bites.BearerCredential, error) { return "", nil })
		}, "app: Provide[BearerCredential]: BearerCredential is a credential the framework reads from the request: ask for it in the dependencies of a Provider of the value it stands for, as func(ctx, tok bites.BearerCredential) (User, error)", false},
		{"a Provider of an Opt", func(a *bites.App) {
			here()
			a.Provide(func(context.Context, struct{}) (bites.Opt[PA], error) { return bites.Opt[PA]{}, nil })
		}, "app: Provide[Opt[github.com/nevindra/bites_test.PA]]: provide the value itself, not Opt[github.com/nevindra/bites_test.PA]: a field Opt[T] is absent when T's Provider answers an error that wraps ErrNoCredential", false},
		{"a nil Provider", func(a *bites.App) { here(); a.Provide[PA, struct{}](nil) },
			"app: Provide[PA]: the Provider is nil", false},
		{"a second Provider of a type in the app", func(a *bites.App) { here(); a.Provide(provA); a.Provide(provA) },
			"app: Provide[PA]: this scope already has a Provider of PA (at refusal_policy_test.go:%[1]d); a scope has one Provider for a type\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a second Provider of a type on one Router", func(a *bites.App) { here(); g := a.Public().Group("/g"); here(); g.Provide(provA); g.Provide(provA) },
			`group "/g": Provide[PA]: this scope already has a Provider of PA (at refusal_policy_test.go:%[1]d); a scope has one Provider for a type` + "\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a route that needs more Providers than a route runs", func(a *bites.App) { provideMany(a); here(); a.Public().Get("/x", ok[Many]) },
			"GET /x: Many needs 17 Providers; a route runs at most 16", false},
		{"a credential type asked for by an Input", func(a *bites.App) { here(); a.Public().Get("/x", ok[struct{ Tok bites.BearerCredential }]) },
			"GET /x: struct { Tok bites.BearerCredential }.Tok has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type BearerCredential with app.Provide", false},
		{"Allow with a nil function is refused at construction", func(*bites.App) { here(); bites.Allow[struct{}](nil) },
			"Allow: the policy is nil: give the function that decides who may call the route, or use app.Public() if anyone may", false},
		{"APIKey with an empty key is refused at construction", func(*bites.App) { here(); bites.APIKey("X-API-Key", bites.Secret{}) },
			"APIKey: the key is empty, which would be a key anyone can send (an unset setting): give the Secret the application keeps outside its source", false},
		{"APIKey with a header that is not a token is refused at construction", func(*bites.App) { here(); bites.APIKey("X Key", bites.NewSecret("k")) },
			`APIKey: the header "X Key" is not an HTTP header name: write a name such as X-API-Key`, false},
		{"APIKey reading Authorization is refused at construction", func(*bites.App) { here(); bites.APIKey("authorization", bites.NewSecret("k")) },
			"APIKey: the header is authorization, whose value is not a bare key: use bites.BearerToken for a token in Authorization, or a header of the key's own (X-API-Key)", false},
		{"APIKey with an empty second key is refused at construction", func(*bites.App) {
			here()
			bites.APIKey("X-API-Key", bites.NewSecret("k"), bites.Secret{})
		},
			"APIKey: the key (the 2 of those given) is empty, which would be a key anyone can send (an unset setting): give the Secret the application keeps outside its source", false},
		{"APIKey with a key that ends in a newline is refused at construction", func(*bites.App) { here(); bites.APIKey("X-API-Key", bites.NewSecret("s3cret\n")) },
			"APIKey: the key has a character no header value can carry, so no request could match it: a control character, or a space or tab at its start or end; look for a trailing newline in the environment variable or secret file it is read from", false},
		{"APIKey with a key that ends in a space is refused at construction", func(*bites.App) { here(); bites.APIKey("X-API-Key", bites.NewSecret("s3cret ")) },
			"APIKey: the key has a character no header value can carry, so no request could match it: a control character, or a space or tab at its start or end; look for a trailing newline in the environment variable or secret file it is read from", false},
		{"APIKey with such a second key is refused at construction", func(*bites.App) {
			here()
			bites.APIKey("X-API-Key", bites.NewSecret("new"), bites.NewSecret("o\x00ld"))
		},
			"APIKey: the key (the 2 of those given) has a character no header value can carry, so no request could match it: a control character, or a space or tab at its start or end; look for a trailing newline in the environment variable or secret file it is read from", false},
		{"BearerToken with an empty token is refused at construction", func(*bites.App) { here(); bites.BearerToken(bites.Secret{}) },
			"BearerToken: the token is empty, which would be a token anyone can send (an unset setting): give the Secret the application keeps outside its source", false},
		{"BearerToken with a token no header can carry is refused at construction", func(*bites.App) { here(); bites.BearerToken(bites.NewSecret("s3cret\n")) },
			"BearerToken: the token has a character a Bearer token cannot carry, so no request could match it: a token is letters, digits and -._~+/ with = at the end; look for a space, a quote or a trailing newline in the setting, or encode the secret with base64", false},
		{"BearerToken with such a second token is refused at construction", func(*bites.App) {
			here()
			bites.BearerToken(bites.NewSecret("new"), bites.NewSecret("the old one"))
		},
			"BearerToken: the token (the 2 of those given) has a character a Bearer token cannot carry, so no request could match it: a token is letters, digits and -._~+/ with = at the end; look for a space, a quote or a trailing newline in the setting, or encode the secret with base64", false},
		{"Authenticated of an Opt is refused at construction", func(*bites.App) { here(); bites.Authenticated[bites.Opt[PA]]() },
			"Authenticated: T is Opt[PA], which is absent, not refused, without a credential, so every request would pass: write bites.Authenticated[PA]()", false},
		{"Authenticated of Request is refused at construction", func(*bites.App) { here(); bites.Authenticated[bites.Request]() },
			"Authenticated: T is Request, the request view, which is always there, so every request would pass: name the type a Provider makes of the caller, as bites.Authenticated[User](), or check the request in bites.Allow", false},
		{"Authenticated of a pointer to Request is refused at construction", func(*bites.App) { here(); bites.Authenticated[*bites.Request]() },
			"Authenticated: T is Request, the request view, which is always there, so every request would pass: name the type a Provider makes of the caller, as bites.Authenticated[User](), or check the request in bites.Allow", false},
		{"Authenticated of struct{} is refused at construction", func(*bites.App) { here(); bites.Authenticated[struct{}]() },
			"Authenticated: T is struct {}, which needs nothing, so every request would pass: name the type a Provider makes of the caller, as bites.Authenticated[User](), or use app.Public() if anyone may call the routes", false},
		{"Authenticated of a credential is refused at construction", func(*bites.App) { here(); bites.Authenticated[bites.BearerCredential]() },
			"Authenticated: T is BearerCredential, which is read from the request and verified by nobody, so any value would pass: name the type a Provider makes of the caller, as bites.Authenticated[User](), or compare a shared secret with bites.BearerToken or bites.APIKey", false},
		{"Authenticated of an Opt of a credential is refused as the credential is", func(*bites.App) { here(); bites.Authenticated[bites.Opt[bites.BasicCredential]]() },
			"Authenticated: T is BasicCredential, which is read from the request and verified by nobody, so any value would pass: name the type a Provider makes of the caller, as bites.Authenticated[User](), or compare a shared secret with bites.BearerToken or bites.APIKey", false},
		{"Authenticated of a bundle is refused at construction", func(*bites.App) {
			here()
			bites.Authenticated[struct{ U bites.Opt[PA] }]()
		},
			"Authenticated: T is an unnamed struct, which is a bundle and not a provided type: give Require one policy for each type, as app.Require(bites.Authenticated[User](), bites.Authenticated[Tenant]()), or write the check with bites.Allow", false},
		{"SignedURL with a nil Signer is refused at construction", func(*bites.App) { here(); seal.SignedURL(nil) },
			"SignedURL: the Signer has no key: make one with seal.NewSigner(key) and give it here", false},
		{"SignedURL with a Signer that has no key is refused at construction", func(*bites.App) { here(); seal.SignedURL(&seal.Signer{}) },
			"SignedURL: the Signer has no key: make one with seal.NewSigner(key) and give it here", false},
		{"AnyOf of one policy is refused at construction", func(*bites.App) { here(); bites.AnyOf(bites.BearerToken(bites.NewSecret("t"))) },
			"AnyOf: it chooses among two policies or more, and one is given: give a single policy to Require directly", false},
		{"AnyOf with the zero Policy is refused at construction", func(*bites.App) { here(); bites.AnyOf(bites.BearerToken(bites.NewSecret("t")), bites.Policy{}) },
			"AnyOf: policy 2 is the zero Policy, which checks nothing: make one with bites.Allow, bites.Authenticated, bites.APIKey, bites.BearerToken or seal.SignedURL", false},
		{"AnyOf of two policies that read one credential is refused at construction", func(*bites.App) {
			here()
			bites.AnyOf(bites.BearerToken(bites.NewSecret("a")), bites.BearerToken(bites.NewSecret("b")))
		}, "AnyOf: policy 2 reads the bearer scheme of Authorization, as an earlier one does, so it would never run: keep one of the two", false},
		{"AnyOf of two SignedURL policies with different Signers is refused at construction", func(*bites.App) {
			here()
			bites.AnyOf(seal.SignedURL(seal.NewSigner(keyOf(1))), seal.SignedURL(seal.NewSigner(keyOf(2))))
		}, "AnyOf: policy 2 is a SignedURL of another Signer than an earlier one: a route is checked by one Signer, so give it the old key as a second key to rotate", false},
		{"NewSigner with no key is refused at construction", func(*bites.App) { here(); seal.NewSigner() },
			"NewSigner: no key is given: give at least one Key (32 random bytes, kept outside the source), from bites.ParseKey or a bites.Key field of the settings", false},
		{"NewSigner with a key of zeros is refused at construction", func(*bites.App) { here(); seal.NewSigner(keyOf(1), bites.Key{}) },
			"NewSigner: key 2 is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand (openssl rand -hex 32)", false},
		{"NewSigner with the same key twice is refused at construction", func(*bites.App) { here(); seal.NewSigner(keyOf(1), keyOf(1)) },
			"NewSigner: key 2 is the same key as key 1", false},
		{"NewSealer with an empty purpose is refused at construction", func(*bites.App) { here(); seal.NewSealer[string]("", keyOf(1)) },
			"NewSealer: purpose is empty: say what the value is for, as \"oauth-refresh-token\", so a value sealed for one use never opens as another", false},
		{"NewSealer with a purpose that is not visible ASCII is refused at construction", func(*bites.App) { here(); seal.NewSealer[string]("oauth refresh", keyOf(1)) },
			"NewSealer: purpose \"oauth refresh\" holds a space, a control or a non-ASCII byte: use visible ASCII characters, as \"oauth-refresh-token\"", false},
		{"NewSealer with a purpose over 64 bytes is refused at construction", func(*bites.App) { here(); seal.NewSealer[string](strings.Repeat("p", 65), keyOf(1)) },
			"NewSealer: purpose is 65 bytes; at most 64: it names a use, not the value", false},
		{"NewSealer with no key is refused at construction", func(*bites.App) { here(); seal.NewSealer[string]("token") },
			"NewSealer: no key is given: give at least one Key (32 random bytes, kept outside the source), from bites.ParseKey or a bites.Key field of the settings", false},
		{"NewSealer with a key of zeros is refused at construction", func(*bites.App) { here(); seal.NewSealer[string]("token", keyOf(1), bites.Key{}) },
			"NewSealer: key 2 is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand (openssl rand -hex 32)", false},
		{"NewSealer with the same key twice is refused at construction", func(*bites.App) { here(); seal.NewSealer[string]("token", keyOf(1), keyOf(1)) },
			"NewSealer: key 2 is the same key as key 1", false},
		{"NewSealer of a type that cannot be encoded as JSON is refused at construction", func(*bites.App) { here(); seal.NewSealer[chan int]("token", keyOf(1)) },
			"NewSealer: chan int cannot be encoded as JSON: a sealed value is the JSON of its type, so give a type of exported fields, as a Session's", false},
		{"a Router's Provide that replaces what its own policy reads is refused", func(a *bites.App) {
			a.Provide(provA)
			r := a.Require(atFirst(bites.Authenticated[PA]()))
			at(r).Provide(provA)
			atThird(r).Get("/x", ok[Empty])
		}, "GET /x: Policy (at refusal_policy_test.go:%[2]d) reads PA, and a Provide at refusal_policy_test.go:%[1]d replaces it for this route after the policy's Router was made: that would change who the policy lets in, and a Router can be closed further, never opened; to give a policy a different PA, call Provide on the Router before Require\n\tregistered at refusal_policy_test.go:%[3]d", true},
		{"a Provide on a Router under a policy that replaces what the policy reads is refused", func(a *bites.App) {
			a.Provide(provA)
			g := a.Require(atFirst(bites.Authenticated[PA]())).Group("/g")
			at(g).Provide(provA)
			atThird(g).Get("/x", ok[Empty])
		}, "GET /g/x: Policy (at refusal_policy_test.go:%[2]d) reads PA, and a Provide at refusal_policy_test.go:%[1]d replaces it for this route after the policy's Router was made: that would change who the policy lets in, and a Router can be closed further, never opened; to give a policy a different PA, call Provide on the Router before Require\n\tregistered at refusal_policy_test.go:%[3]d", true},
		{"a query field that reads the signature parameter of a route behind SignedURL is refused", func(a *bites.App) {
			here()
			a.Require(seal.SignedURL(seal.NewSigner(keyOf(1)))).Get("/x", ok[signedClash])
		}, `GET /x: signedClash: the route is behind SignedURL, whose URL carries a query parameter "signature" of its own, and a query field or a Provider also reads "signature": rename that parameter, since the two would be one`, false},
		{"a route behind SignedURL on an app with no Options.Hosts is refused", func(a *bites.App) {
			here()
			a.Require(seal.SignedURL(seal.NewSigner(keyOf(1)))).Get("/x", ok[Empty])
		}, `GET /x: the route is behind SignedURL, whose links are given to people as absolute URLs, and Options.Hosts is nil, so Request.PublicHost and PublicURL answer the Host the client sent, which an attacker can choose: set Options.Hosts to the hosts the app answers on`, false},
		{"two SignedURL policies of different Signers on one route are refused", func(a *bites.App) {
			r := a.Require(seal.SignedURL(seal.NewSigner(keyOf(1))), seal.SignedURL(seal.NewSigner(keyOf(2))))
			here()
			r.Get("/x", ok[Empty])
		}, "GET /x: SignedURL: a route is checked by one Signer, and another SignedURL (a Router above may have given one) names a different one: keep one, and give its Signer the old key as a second key to rotate", false},
		{"a policy's dependency that no Provider covers is refused, naming the policy", func(a *bites.App) { here(); a.Require(bites.Allow(needsUser)).Get("/x", ok[Empty]) },
			"GET /x: Policy (at refusal_policy_test.go:%[1]d) needs User, and no Provider of User covers this route; provide it with app.Provide, or, if it is a bundle of dependencies, write it as an unnamed struct in the parameter of the function (an unnamed struct is a bundle, a named type is one dependency)\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"Authenticated of a type no Provider covers is refused, naming the policy", func(a *bites.App) { here(); a.Require(bites.Authenticated[PA]()).Get("/x", ok[Empty]) },
			"GET /x: Policy (at refusal_policy_test.go:%[1]d) needs PA, and no Provider of PA covers this route; provide it with app.Provide, or, if it is a bundle of dependencies, write it as an unnamed struct in the parameter of the function (an unnamed struct is a bundle, a named type is one dependency)\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a path value in a policy's dependencies is refused", func(a *bites.App) { here(); a.Require(bites.Allow(pathPolicy)).Get("/x/{id}", ok[Empty]) },
			"Allow: the dependency ID has a path tag, which a policy cannot read: it decides from a type a Provider made (an Org read with path:\"org\" on a Router whose prefix has {org}), so ask for that type; the body is the Input's, decoded after the policy has run", false},
		{"a Body section in a policy's dependencies is refused", func(a *bites.App) { here(); a.Require(bites.Allow(bodyPolicy)).Post("/x", ok[Empty]) },
			"Allow: the dependency Body is a section a policy cannot read: the path and the body are the Input's, so ask for the value in the Input; a policy reads values from the headers, the cookies or (on a route a browser opens without headers) the query by their own tags", false},
		{"a Form section in a policy's dependencies is refused", func(a *bites.App) { here(); a.Require(bites.Allow(formPolicy)).Post("/x", ok[Empty]) },
			"Allow: the dependency Form is a section a policy cannot read: the path and the body are the Input's, so ask for the value in the Input; a policy reads values from the headers, the cookies or (on a route a browser opens without headers) the query by their own tags", false},
		{"a query field in a policy's dependencies on a route a browser sends headers to is refused", func(a *bites.App) { here(); a.Require(bites.Allow(queryPolicy)).Get("/x", ok[Empty]) },
			"GET /x: Empty: Policy (at refusal_policy_test.go:%[1]d) reads T from the query, which a policy may do only on a route a browser opens without headers of its own, a WebSocket route or one that answers Events: elsewhere send the value in a header, or ask for it in the Input\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a policy whose dependencies are a type no Provider provides is refused", func(a *bites.App) { here(); a.Require(bites.Allow(intPolicy)).Get("/x", ok[Empty]) },
			"Allow: the policy's dependencies are int, which no Provider provides: ask for a provided type (a named type), Request, a credential type, or an unnamed struct of them, or struct{} when it needs none", false},
		{"an unexported dependency of a policy is refused", func(a *bites.App) { here(); a.Require(bites.Allow(hiddenPolicy)).Get("/x", ok[Empty]) },
			"Allow: the dependency user is unexported, so nothing can fill it", false},
		{"a route with more than 16 Providers and policies together is refused", func(a *bites.App) {
			ps := seventeen()
			here()
			a.Require(ps[0], ps[1:]...).Get("/x", ok[Empty])
		},
			"GET /x: Empty needs 0 Providers and has 17 policies, 17 steps in all; a route runs at most 16 Providers and policies together: join policies that always go together into one function", false},
	})
}

// The Guard's rows (ADR 0121): a policy a Guard cannot evaluate is refused by Check, naming the
// line the policy was made on.

func headerPolicy(context.Context, struct {
	Tenant string `header:"X-Tenant"`
}) error {
	return nil
}

func headerDep(context.Context, struct {
	Tenant string `header:"X-Tenant"`
}) (PA, error) {
	return PA{}, nil
}

func cartPolicy(context.Context, session.Session[Cart]) error { return nil }

func TestEveryMistakeInAGuardIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_policy_test.go", []refusal{
		{"a Guard given the zero Policy", func(a *bites.App) { here(); a.Guard(bites.Policy{}) },
			"Guard: policy 1 is the zero Policy, which checks nothing: make one with bites.Allow, bites.Authenticated, bites.APIKey or bites.BearerToken", false},
		{"a Guard made after Check", func(a *bites.App) { checked(a); here(); a.Guard(bites.BearerToken(bites.NewSecret("t"))) },
			"app: Guard is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New", false},
		{"a Guard whose policy needs a type no app Provider covers", func(a *bites.App) { here(); a.Guard(bites.Authenticated[PA]()) },
			"Guard: Policy (at refusal_policy_test.go:%[1]d) needs PA, and no Provider of PA covers this route; provide it with app.Provide, or, if it is a bundle of dependencies, write it as an unnamed struct in the parameter of the function (an unnamed struct is a bundle, a named type is one dependency)\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a Guard with a SignedURL", func(a *bites.App) { here(); a.Guard(seal.SignedURL(seal.NewSigner(key(1)))) },
			"Guard: seal.SignedURL (at refusal_policy_test.go:%[1]d) is a SignedURL, which reads the query a Guard's request does not have, so it could never allow one: check the caller with BearerToken, APIKey or a Provider of a credential\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a Guard whose policy reads a header field of its bundle", func(a *bites.App) { here(); a.Guard(bites.Allow(headerPolicy)) },
			"Guard: bites_test.headerPolicy (at refusal_policy_test.go:%[1]d) reads the header field Tenant of its bundle, which a Guard cannot decode: ask for Request and read it with req.Header, or ask for a credential type (BearerCredential, APIKeyCredential)\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a Guard whose Provider reads a header field of its bundle", func(a *bites.App) { here(); a.Provide(headerDep); a.Guard(bites.Authenticated[PA]()) },
			"Guard: Provide[PA] (at refusal_policy_test.go:%[1]d) reads the header field Tenant of its bundle, which a Guard cannot decode: ask for Request and read it with req.Header, or ask for a credential type (BearerCredential, APIKeyCredential)\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a Guard whose policy needs a Session", func(a *bites.App) {
			hereFirst()
			session.NewSessions[Cart](a, session.SessionOptions{Keys: []bites.Key{key(1)}})
			here()
			a.Guard(bites.Allow(cartPolicy))
		}, "Guard: NewSessions[Cart] (at refusal_policy_test.go:%[2]d) is needed by the Guard and changes the answer after the handler (a cookie), which a request that did not come through an HTTP route cannot carry: check the caller with a credential (BearerToken, APIKey, a Provider of a BearerCredential)\n\tregistered at refusal_policy_test.go:%[1]d", true},
	})
}
func key(b byte) bites.Key { return bites.Key(bytes.Repeat([]byte{b}, 32)) }
