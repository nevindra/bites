package bites_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/realtime"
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
			"GET /x: Input.Tok has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type BearerCredential with app.Provide", false},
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
		{"AnyOf with the zero Policy is refused at construction", func(*bites.App) { here(); bites.AnyOf(bites.BearerToken(bites.NewSecret("t")), bites.Policy{}) },
			"AnyOf: policy 2 is the zero Policy, which checks nothing: make one with bites.Allow, bites.Authenticated, bites.APIKey, bites.BearerToken or seal.SignedURL", false},
		{"AnyOf of two policies that read one credential is refused at construction", func(*bites.App) {
			here()
			bites.AnyOf(bites.BearerToken(bites.NewSecret("a")), bites.BearerToken(bites.NewSecret("b")))
		}, "AnyOf: policy 2 reads the bearer scheme of Authorization, as an earlier one does, so it would never run: keep one of the two", false},
		{"AnyOf of an alternative that reads a required header and another after it is refused", func(a *bites.App) {
			a.Provide(func(context.Context, struct {
				K string `header:"X-Key"`
			}) (PA, error) {
				return PA{}, nil
			})
			here()
			a.Require(bites.AnyOf(bites.Authenticated[PA](), bites.BearerToken(bites.NewSecret("t")))).Get("/x", ok[Empty])
		}, "GET /x: AnyOf (at refusal_policy_test.go:%[1]d): alternative 1 reads header X-Key (in Provide[PA]), which is required, so a request without it is a 400 and alternative 2 is never tried: use bites.APIKeyCredential or make the field Opt\n\tregistered at refusal_policy_test.go:%[1]d", true},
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
			"NewSealer: chan int does not read back what it writes: chan int is a chan, which has no JSON form: drop it, or tag it json:\"-\"", false},
		{"NewSealer of a type with an unexported field is refused at construction", func(*bites.App) { here(); seal.NewSealer[sessionUnexported]("token", keyOf(1)) },
			"NewSealer: sessionUnexported does not read back what it writes: sessionUnexported.role is unexported, so it is not written and reads back empty: export it, or tag it json:\"-\" to leave it out on purpose", false},
		{"NewSealer of a type with an interface field is refused at construction", func(*bites.App) { here(); seal.NewSealer[sessionStringer]("token", keyOf(1)) },
			"NewSealer: sessionStringer does not read back what it writes: sessionStringer.Who is an interface (fmt.Stringer), which JSON cannot read back as the type it was: use a concrete type, or json.RawMessage for a value you decode yourself", false},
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
		{"RouteInfo.Requires given the zero Policy", func(*bites.App) { here(); bites.RouteInfo{}.Requires(bites.Policy{}) },
			"RouteInfo.Requires: the policy is the zero Policy, which no route requires: keep the Policy that bites.Allow or another constructor made in a variable, and give that one to Require and to Requires", false},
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

// The rows of the refusal table of ADR 0007 for middleware and where it is placed, UseEach, the
// first-party middleware, compression and decompression, observers, traces and metrics. The harness
// (here, at, the runner and the shared fixtures) is refusal_test.go.

// declared is a middleware of the application's that states a MiddlewareInfo (ADR 0022).
type declared struct{ d bites.MiddlewareInfo }

func (m declared) Serve(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
	return next.Call(ctx), nil
}

func (m declared) Describe() bites.MiddlewareInfo { return m.d }

// corsMW is a CORS middleware for the rows that give it where a preflight never reaches it.
var corsMW = middleware.CORS(middleware.CORSOptions{Origins: []string{"https://a.io"}})

func TestEveryMistakeInMiddlewareIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_policy_test.go", []refusal{
		{"a nil app middleware", func(a *bites.App) { here(); a.Use(passthru, nil) },
			"app: Use: middleware 2 is nil", false},
		{"a nil group middleware", func(a *bites.App) { here(); a.Public().Group("/g").Use(nil) },
			`group "/g": Use: middleware 1 is nil`, false},
		{"a nil middleware among several given to a group's Use", func(a *bites.App) { here(); a.Public().Group("/g").Use(passthru, nil) },
			`group "/g": Use: middleware 2 is nil`, false},
		{"a nil middleware in a route's Use option", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Use(nil)) },
			"GET /x: Use: middleware 1 is nil", false},
		{"a nil middleware given to the Use of a nested group", func(a *bites.App) { here(); a.Public().Group("/g").Group("/n").Use(nil) },
			`group "/g/n": Use: middleware 1 is nil`, false},
		{"a UseEach function that refuses an app route", func(a *bites.App) {
			a.UseEach(at(refuseAll))
			a.Public().Get("/x", atFirst(ok[Empty]))
		}, "GET /x: the function given to UseEach (at refusal_policy_test.go:%d) refused the route: no permission for getX\n\tregistered at refusal_policy_test.go:%d", true},
		{"a UseEach function that refuses a route of a group", func(a *bites.App) {
			g := a.Public().Group("/g")
			g.UseEach(at(refuseAll))
			g.Post("/y", atFirst(ok[Empty]))
		}, "POST /g/y: the function given to UseEach (at refusal_policy_test.go:%d) refused the route: no permission for postGY\n\tregistered at refusal_policy_test.go:%d", true},
		{"a UseEach function given as an option that refuses a route", func(a *bites.App) {
			a.Public().Get("/z", ok[Empty], bites.OperationID("z.get"), bites.UseEach(at(refuseAll)))
		}, "GET /z: the function given to UseEach (at refusal_policy_test.go:%[1]d) refused the route: no permission for z.get\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a UseEach function that refuses a WebSocket route", func(a *bites.App) {
			a.UseEach(at(refuseAll))
			a.Public().WebSocket("/ws", atFirst(wsOK))
		}, "WebSocket /ws: the function given to UseEach (at refusal_policy_test.go:%d) refused the route: no permission for getWs\n\tregistered at refusal_policy_test.go:%d", true},
		{"a nil UseEach function on the app", func(a *bites.App) { here(); a.UseEach(nil) },
			"app: UseEach: the function is nil", false},
		{"a nil UseEach function on a group", func(a *bites.App) { here(); a.Public().Group("/g").UseEach(nil) },
			`group "/g": UseEach: the function is nil`, false},
		{"a nil UseEach function as a route option", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.UseEach(nil)) },
			"GET /x: UseEach: the function is nil", false},
		{"a UseEach function that refuses the API document", func(a *bites.App) {
			here()
			a.UseEach(refuseAll)
			hereFirst()
			a.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		}, "OpenAPI /openapi.json: the function given to UseEach (at refusal_policy_test.go:%d) refused the route: no permission for \n\tregistered at refusal_policy_test.go:%d", true},
		{"a UseEach function that refuses the metrics page", func(a *bites.App) {
			here()
			a.UseEach(refuseAll)
			hereFirst()
			observe.ServeMetrics(a.Public(), "/metrics", observe.NewMetrics())
		}, "ServeMetrics /metrics: the function given to UseEach (at refusal_policy_test.go:%d) refused the route: no permission for \n\tregistered at refusal_policy_test.go:%d", true},
		{"a negative MinSize in Options.Compression is refused naming the floor", func(*bites.App) { here(); bites.New(bites.Options{Compression: &bites.Compression{MinSize: -1}}) },
			"Options.Compression: Compression.MinSize is -1, which is below the floor of 1024 bytes: under about 1.2 KiB an answer fits one TCP segment, so compressing it saves bytes and no packets; give 1024 or more, or zero for the default of 1 KiB", false},
		{"a MinSize below 1 KiB in Options.Compression is refused naming the floor", func(*bites.App) { here(); bites.New(bites.Options{Compression: &bites.Compression{MinSize: 100}}) },
			"Options.Compression: Compression.MinSize is 100, which is below the floor of 1024 bytes: under about 1.2 KiB an answer fits one TCP segment, so compressing it saves bytes and no packets; give 1024 or more, or zero for the default of 1 KiB", false},
		{"a nil Encoder is refused naming its place", func(*bites.App) {
			bites.New(bites.Options{Compression: &[]bites.Compression{at(bites.Compression{Encoders: []bites.Encoder{bites.GzipEncoder(), nil}})}[0]})
		},
			"Options.Compression: Encoders[1] is nil", false},
		{"an Encoder whose coding is not a lowercase token is refused", func(*bites.App) {
			bites.New(bites.Options{Compression: &[]bites.Compression{at(bites.Compression{Encoders: []bites.Encoder{coding("Br")}})}[0]})
		},
			`Options.Compression: Encoders[0] has the coding "Br", which is not a lowercase content coding token such as "br", "zstd" or "gzip"`, false},
		{"an Encoder that calls itself identity is refused", func(*bites.App) {
			bites.New(bites.Options{Compression: &[]bites.Compression{at(bites.Compression{Encoders: []bites.Encoder{coding("identity")}})}[0]})
		},
			`Options.Compression: Encoders[0] has the coding "identity", which is not a lowercase content coding token such as "br", "zstd" or "gzip"`, false},
		{"an Encoder that calls itself * is refused", func(*bites.App) {
			bites.New(bites.Options{Compression: &[]bites.Compression{at(bites.Compression{Encoders: []bites.Encoder{coding("*")}})}[0]})
		},
			`Options.Compression: Encoders[0] has the coding "*", which is not a lowercase content coding token such as "br", "zstd" or "gzip"`, false},
		{"a coding listed twice is refused naming both places in the list", func(*bites.App) {
			bites.New(bites.Options{Compression: &[]bites.Compression{at(bites.Compression{Encoders: []bites.Encoder{coding("br"), bites.GzipEncoder(), coding("gzip")}})}[0]})
		},
			`Options.Compression: Encoders[2] has the coding "gzip", as Encoders[1] has: list each coding once, in the order the server prefers`, false},
		{"a nil Observer is refused naming its place in the list", func(*bites.App) {
			bites.New(bites.Options{Observers: []bites.Observer{at(observe.AccessLog()), nil}})
		},
			"Options.Observers: Observers[1] is nil", false},
		{"NewMetrics with two options values is refused at construction", func(*bites.App) {
			observe.NewMetrics(at(observe.MetricsOptions{}), observe.MetricsOptions{})
		},
			"NewMetrics: 2 options values were given; give one MetricsOptions", false},
		{"NewMetrics with an empty bucket list is refused at construction", func(*bites.App) {
			observe.NewMetrics(at(observe.MetricsOptions{Buckets: []time.Duration{}}))
		},
			"NewMetrics: Buckets is empty: give at least one upper bound, or nil for the default", false},
		{"NewMetrics with a bucket that is not positive is refused at construction", func(*bites.App) {
			observe.NewMetrics(at(observe.MetricsOptions{Buckets: []time.Duration{0}}))
		},
			"NewMetrics: Buckets[0] is 0s, which is not an upper bound: give positive durations in increasing order", false},
		{"NewMetrics with buckets out of order is refused at construction", func(*bites.App) {
			observe.NewMetrics(at(observe.MetricsOptions{Buckets: []time.Duration{time.Second, time.Second}}))
		},
			"NewMetrics: Buckets[1] is 1s, which is not above Buckets[0] (1s): give the bounds in increasing order, each once", false},
		{"NewMetrics with a negative MaxSeries is refused at construction", func(*bites.App) {
			observe.NewMetrics(at(observe.MetricsOptions{MaxSeries: -1}))
		},
			"NewMetrics: MaxSeries is -1, which is not a limit: give a positive number of series, or zero for the default of 10,000", false},
		{"CORS given to a route", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Use(passthru, corsMW)) },
			`GET /x: Use: middleware 2 is CORS, declared AppOnly (it answers a preflight, an OPTIONS request no route has, so on a group or a route it is never reached and every preflight is a 405): give it to App.Use, with CORSOptions.Paths to limit it to a path such as /api`, false},
		{"CORS given to a group's Use", func(a *bites.App) {
			g := a.Public().Group("/api")
			here()
			g.Use(corsMW)
		}, `group "/api": Use: middleware 1 is CORS, declared AppOnly (it answers a preflight, an OPTIONS request no route has, so on a group or a route it is never reached and every preflight is a 405): give it to App.Use, with CORSOptions.Paths to limit it to a path such as /api`, false},
		{"CORS returned by a UseEach function", func(a *bites.App) {
			here()
			a.UseEach(func(bites.RouteInfo) (bites.Middleware, error) { return corsMW, nil })
			hereFirst()
			a.Public().Get("/x", ok[Empty])
		}, "GET /x: the function given to UseEach (at refusal_policy_test.go:%d) returned CORS, declared AppOnly (it answers a preflight, an OPTIONS request no route has, so on a group or a route it is never reached and every preflight is a 405): give it to App.Use, with CORSOptions.Paths to limit it to a path such as /api\n\tregistered at refusal_policy_test.go:%d", true},
		{"CORS wrapped by Wrap and given to a group", func(a *bites.App) { here(); a.Public().Group("/api").Use(bites.Wrap(corsMW, passthru)) },
			`group "/api": Use: middleware 1 is CORS, declared AppOnly (it answers a preflight, an OPTIONS request no route has, so on a group or a route it is never reached and every preflight is a 405): give it to App.Use, with CORSOptions.Paths to limit it to a path such as /api`, false},
		{"a middleware declared AppOnly given to a route", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.Use(declared{bites.MiddlewareInfo{Name: "edge", Place: bites.AppOnly}}))
		}, "GET /x: Use: middleware 1 is edge, declared AppOnly: give it to App.Use", false},
		{"a middleware declared NotOnApp given to the app", func(a *bites.App) {
			here()
			a.Use(passthru, declared{bites.MiddlewareInfo{Name: "audit", Place: bites.NotOnApp}})
		}, "app: Use: middleware 2 is audit, declared NotOnApp: give it to a group or a route with Use", false},
		{"a MiddlewareInfo with answers and no Name", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.Use(declared{bites.MiddlewareInfo{Answers: []int{402}}}))
		}, `GET /x: Use: middleware 1 (bites_test.declared) declares something but has no MiddlewareInfo.Name: give the name a refusal calls it by, such as "audit"`, false},
		{"a MiddlewareInfo that answers a status that is not one", func(a *bites.App) {
			here()
			a.Public().Group("/x").Use(declared{bites.MiddlewareInfo{Name: "pay", Answers: []int{402, 103}}})
		}, `group "/x": Use: middleware 1 is pay, whose MiddlewareInfo.Answers[1] is 103, which is not a status: give statuses from 200 to 599`, false},
		{"a MiddlewareInfo with a Place that is not one", func(a *bites.App) {
			here()
			a.Use(declared{bites.MiddlewareInfo{Name: "edge", Place: bites.Placement(9)}})
		}, "app: Use: middleware 1 is edge, whose MiddlewareInfo.Place is Placement(9): give AnyScope, AppOnly, NotOnApp or First", false},
		{"a nil MiddlewareFunc given to a route", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Use(bites.MiddlewareFunc(nil))) },
			"GET /x: Use: middleware 1 is nil", false},
		{"a middleware declared NotOnApp returned by a UseEach function is accepted, and one with no Name is refused", func(a *bites.App) {
			a.UseEach(func(bites.RouteInfo) (bites.Middleware, error) {
				return declared{bites.MiddlewareInfo{Name: "audit", Place: bites.NotOnApp}}, nil
			})
			here()
			a.UseEach(func(bites.RouteInfo) (bites.Middleware, error) {
				return declared{bites.MiddlewareInfo{Place: bites.AppOnly}}, nil
			})
			hereFirst()
			a.Public().Get("/x", ok[Empty])
		}, "GET /x: the function given to UseEach (at refusal_policy_test.go:%d) returned a middleware that is refused: middleware 1 (bites_test.declared) declares something but has no MiddlewareInfo.Name: give the name a refusal calls it by, such as \"audit\"\n\tregistered at refusal_policy_test.go:%d", true},
		{"Wrap of a nil middleware is refused at construction", func(*bites.App) { bites.Wrap(at[bites.Middleware](nil), passthru) },
			"Wrap: the inner middleware is nil: give the Middleware whose MiddlewareInfo the wrapper keeps", false},
		{"Wrap with a nil function is refused at construction", func(*bites.App) { bites.Wrap(at[bites.Middleware](passthru), nil) },
			"Wrap: the function is nil: give the function that runs in place of inner and calls inner.Serve", false},
		{"CORS Paths of /", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Paths: []string{"/"}}))
		},
			`CORS: Paths[0] is "/", which is every path: leave Paths empty for that`, false},
		{"CORS Paths that are not a prefix", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Paths: []string{"/api", "api/"}}))
		},
			`CORS: Paths[1] "api/" is not a path prefix: it starts with a slash, does not end with one and has no wildcard, query or fragment ("/api")`, false},
		{"CORS Paths given twice", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Paths: []string{"/api", "/api"}}))
		},
			`CORS: Paths[1] "/api" is given twice`, false},
		{"CORS with no origin is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{}))
		},
			`CORS: Origins is empty and AllowOrigin is nil: list the full origins that may call this API ("https://app.example.com") or a wildcard subdomain ("https://*.example.com"), set AllowOrigin to decide at run time, or use "*" for any origin`, false},
		{"CORS with * and another origin is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"*", "https://a.io"}}))
		},
			`CORS: Origins has "*" together with 1 other origins: "*" already allows every origin, so list it alone`, false},
		{"CORS with * and credentials is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"*"}, Credentials: true}))
		},
			`CORS: Origins is "*" with Credentials: a browser refuses a wildcard answer to a request with credentials, so list the full origins (https://app.example.com) or drop Credentials`, false},
		{"CORS with an origin that has no scheme is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"app.example.com"}}))
		},
			`CORS: Origins[0] "app.example.com" is not a full origin: it must start with http:// or https://`, false},
		{"CORS with an origin that has a trailing slash is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://ok.example", "https://app.example.com/"}}))
		},
			`CORS: Origins[1] "https://app.example.com/" is not a full origin: it must be scheme://host[:port], with no path, no trailing slash, no query and no user`, false},
		{"CORS with * and a wildcard subdomain is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://*.example.com", "*"}}))
		},
			`CORS: Origins has "*" together with the wildcard subdomain "https://*.example.com": "*" already allows every origin, so list it alone`, false},
		{"CORS with * and AllowOrigin is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"*"}, AllowOrigin: func(string) bool { return true }}))
		},
			`CORS: Origins is "*" with AllowOrigin: "*" already allows every origin, so AllowOrigin would never be asked; drop one of them`, false},
		{"CORS with a * inside a label is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://app-*.example.com"}}))
		},
			`CORS: Origins[0] "https://app-*.example.com" has a * that is not the whole leftmost label: write a wildcard subdomain as https://*.example.com, and list any other host in full`, false},
		{"CORS with a * that is not the leftmost label is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://app.*.com"}}))
		},
			`CORS: Origins[0] "https://app.*.com" has a * that is not the whole leftmost label: write a wildcard subdomain as https://*.example.com, and list any other host in full`, false},
		{"CORS with a wildcard over a top-level domain is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://*.com"}}))
		},
			`CORS: Origins[0] "https://*.com" is a wildcard over fewer than two labels: a wildcard such as https://*.com would allow a whole top-level domain, so name a domain you control (https://*.example.com)`, false},
		{"CORS with a wildcard over localhost is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"http://*.localhost:5173"}}))
		},
			`CORS: Origins[0] "http://*.localhost:5173" is a wildcard over fewer than two labels: a wildcard such as https://*.com would allow a whole top-level domain, so name a domain you control (https://*.example.com)`, false},
		{"CORS with a wildcard that has no scheme is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"*.example.com"}}))
		},
			`CORS: Origins[0] "*.example.com" is not a full origin: it must start with http:// or https://`, false},
		{"CORS with a wildcard that has a path is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://*.example.com/"}}))
		},
			`CORS: Origins[0] "https://*.example.com/" is not a full origin: it must be scheme://host[:port], with no path, no trailing slash, no query and no user`, false},
		{"CORS with the origin null is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"null"}}))
		},
			`CORS: Origins[0] "null" is not a full origin: "null" is what any sandboxed page sends, so it cannot be listed`, false},
		{"CORS with an origin whose port is not a number is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"http://localhost:http"}}))
		},
			`CORS: Origins[0] "http://localhost:http" is not a full origin: the port is not a number from 1 to 65535`, false},
		{"CORS with an origin that has its scheme's default port is refused with the port to drop", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://app.example.com:443"}}))
		},
			`CORS: Origins[0] "https://app.example.com:443" is not a full origin: drop :443, which a browser leaves out of the Origin`, false},
		{"CORS with a wildcard subdomain that has its scheme's default port is refused with the port to drop", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"http://*.example.com:80"}}))
		},
			`CORS: Origins[0] "http://*.example.com:80" is not a full origin: drop :80, which a browser leaves out of the Origin`, false},
		{"CORS with a method that is not a token is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Methods: []string{"GET", "PU T"}}))
		},
			`CORS: Methods[1] "PU T" is not an HTTP method`, false},
		{"CORS with * and another method is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Methods: []string{"*", "PUT"}}))
		},
			`CORS: Methods has "*" together with 1 other methods: "*" already allows every method, so list it alone`, false},
		{"CORS with a method in lower case is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Methods: []string{"GET", "delete"}}))
		},
			`CORS: Methods[1] "delete" has lower-case letters, and a browser matches methods exactly: write "DELETE"`, false},
		{"CORS with * as a method and credentials is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Methods: []string{"*"}, Credentials: true}))
		},
			`CORS: Methods[0] is "*" with Credentials: a browser reads "*" literally when credentials are sent, so name the methods`, false},
		{"CORS with * as a header and credentials is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Headers: []string{"*"}, Credentials: true}))
		},
			`CORS: Headers[0] is "*" with Credentials: a browser reads "*" literally when credentials are sent, so name the headers`, false},
		{"CORS with * and another header is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Headers: []string{"*", "X-A"}}))
		},
			`CORS: Headers has "*" together with 1 other headers: "*" allows every header, Authorization included, so list it alone`, false},
		{"CORS with a header that is not a token is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, Headers: []string{"Content Type"}}))
		},
			`CORS: Headers[0] "Content Type" is not an HTTP header name`, false},
		{"CORS with an exposed header that is not a token is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, ExposeHeaders: []string{"X:A"}}))
		},
			`CORS: ExposeHeaders[0] "X:A" is not an HTTP header name`, false},
		{"CORS with a negative max age is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, MaxAge: -time.Second}))
		},
			"CORS: MaxAge is -1s, which is not a whole number of seconds: give zero for the browser's default, or at least a second", false},
		{"CORS with a max age under a second is refused at construction", func(*bites.App) {
			middleware.CORS(at(middleware.CORSOptions{Origins: []string{"https://a.io"}, MaxAge: 500 * time.Millisecond}))
		},
			"CORS: MaxAge is 500ms, which is not a whole number of seconds: give zero for the browser's default, or at least a second", false},
		{"RequestID with a header that is not a token is refused at construction", func(*bites.App) {
			middleware.RequestID(at(middleware.RequestIDOptions{Header: "X Request"}))
		},
			`RequestID: Header "X Request" is not an HTTP header name: use letters, digits and the symbols of RFC 9110 token, without spaces or colons`, false},
		{"RequestID with two options values is refused at construction", func(*bites.App) {
			middleware.RequestID(at(middleware.RequestIDOptions{}), middleware.RequestIDOptions{})
		},
			"RequestID: 2 options values were given; give one RequestIDOptions", false},
		{"RequestID with a Generate that returns a malformed id is refused at construction", func(*bites.App) {
			middleware.RequestID(at(middleware.RequestIDOptions{Generate: func() string { return "a b" }}))
		},
			`RequestID: Generate returned "a b", which is not a well-formed id: return 1 to 64 bytes, each a letter, a digit or one of "-_.:"`, false},
		{"AccessLog with two options values is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{}), observe.AccessLogOptions{})
		},
			"AccessLog: 2 options values were given; give one AccessLogOptions", false},
		{"AccessLog with an empty Skip entry is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Skip: []string{"/metrics", ""}}))
		},
			`AccessLog: Skip[1] is empty: give the pattern of a route, such as "/metrics"`, false},
		{"AccessLog with a Skip entry without a leading slash is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Skip: []string{"metrics"}}))
		},
			`AccessLog: Skip[0] "metrics" does not start with a slash: give the route's pattern with its Router's prefix, such as "/metrics"`, false},
		{"AccessLog with a Skip entry given twice is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Skip: []string{"/metrics", "/livez2", "/metrics"}}))
		},
			`AccessLog: Skip[2] "/metrics" is given twice (also Skip[0]): give each route once`, false},
		{"AccessLog with a Skip entry that is no route's pattern is refused by Check, naming the nearest", func(*bites.App) {
			app := bites.New(bites.Options{Observers: []bites.Observer{at(observe.AccessLog(observe.AccessLogOptions{Skip: []string{"/metric"}}))}})
			observe.ServeMetrics(app.Public(), "/metrics", observe.NewMetrics())
			app.Public().Get("/users/{id}", ok[GetUser])
			checked(app)
		},
			`AccessLog: Skip "/metric" is not the pattern of any route, so it would skip nothing: did you mean "/metrics"? An entry is the route's pattern with its Router's prefix and no method, as Outcome.Route has it`, false},
		{"AccessLog with a Skip entry that is a path rather than a pattern is refused by Check, naming the pattern", func(*bites.App) {
			app := bites.New(bites.Options{Observers: []bites.Observer{at(observe.AccessLog(observe.AccessLogOptions{Skip: []string{"/v1/users/7"}}))}})
			app.Public().Group("/v1").Get("/users/{id}", ok[GetUser])
			checked(app)
		},
			`AccessLog: Skip "/v1/users/7" is not the pattern of any route, so it would skip nothing: did you mean "/v1/users/{id}"? An entry is the route's pattern with its Router's prefix and no method, as Outcome.Route has it`, false},
		{"AccessLog with a Skip entry in an app with no route is refused by Check", func(*bites.App) {
			app := bites.New(bites.Options{Observers: []bites.Observer{at(observe.AccessLog(observe.AccessLogOptions{Skip: []string{"/metrics"}}))}})
			checked(app)
		},
			`AccessLog: Skip "/metrics" is not the pattern of a route, and the app has no route: remove the entry`, false},
		{"AccessLog with a Skip entry that is a health path is refused by Check", func(*bites.App) {
			app := bites.New(bites.Options{Observers: []bites.Observer{at(observe.AccessLog(observe.AccessLogOptions{Skip: []string{"/readyz"}}))}})
			app.Public().Get("/x", ok[Empty])
			checked(app)
		},
			`AccessLog: Skip "/readyz" is the Ready path of Options.Health, whose probes are never observed or logged: remove the entry`, false},
		{"AccessLog with a header name that is not a token is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Headers: []string{"User Agent"}}))
		},
			`AccessLog: Headers[0] "User Agent" is not an HTTP header name: use letters, digits and the symbols of RFC 9110 token, without spaces or colons`, false},
		{"AccessLog with a header given twice in another case is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Headers: []string{"User-Agent", "user-agent"}}))
		},
			`AccessLog: Headers[1] "user-agent" is given twice (also Headers[0], as names are case-insensitive): give each header once`, false},
		{"AccessLog with more than eight headers is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Headers: []string{"A", "B", "C", "D", "E", "F", "G", "H", "I"}}))
		},
			"AccessLog: 9 Headers were given, more than 8: each is an attribute of every record, so keep the few that say how a request came (User-Agent, a tenant or client header)", false},
		{"AccessLog with the Authorization header is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Headers: []string{"User-Agent", "Authorization"}}))
		},
			`AccessLog: Headers[1] "Authorization" carries a credential, which a log must never hold: log who is calling with Request.AddLogAttrs in the Provider that knows it (a user's or a key's id), never the credential`, false},
		{"AccessLog with a header whose name holds a credential word is refused at construction", func(*bites.App) {
			observe.AccessLog(at(observe.AccessLogOptions{Headers: []string{"X-API-Key"}}))
		},
			`AccessLog: Headers[0] "X-API-Key" carries a credential, which a log must never hold: log who is calling with Request.AddLogAttrs in the Provider that knows it (a user's or a key's id), never the credential`, false},
		{"Timeout of zero given to a route is refused", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Timeout(0)) },
			"GET /x: Timeout(0s) is not a deadline: give a positive duration such as 2*time.Second", false},
		{"Timeout of a negative duration given to a route is refused", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Timeout(-time.Second)) },
			"GET /x: Timeout(-1s) is not a deadline: give a positive duration such as 2*time.Second", false},
		{"Timeout given twice to a route is refused", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.Timeout(time.Second), bites.Timeout(2*time.Second))
		},
			"GET /x: Timeout is given twice: a route has one deadline, so keep the one you want", false},
		{"Timeout given to a route that returns a Stream is refused", func(a *bites.App) {
			here()
			a.Public().Get("/x", streamOK, bites.Timeout(time.Second))
		},
			"GET /x: Timeout bounds how long the handler takes to return, and a Stream or Events runs after the handler has returned, outside the deadline, so the option would bound only the time to start the stream: end the stream on its context or a timer of its own, and set Limits.HandlerTimeout to bound producing it; a Timeout given to a Group goes on each route that is not a stream", false},
		{"RequestID given after another middleware in the same Use call", func(a *bites.App) { here(); a.Use(passthru, middleware.RequestID()) },
			"app: Use: middleware 2 is RequestID, declared First (so that every answer, a 404 and a preflight included, carries the id): it was given after a middleware of type bites.MiddlewareFunc: give RequestID as the first argument of the app's first Use call, before every other middleware", false},
		{"RequestID given in a later Use call than another middleware", func(a *bites.App) {
			a.Use(passthru)
			here()
			a.Use(middleware.RequestID())
		},
			"app: Use: middleware 1 is RequestID, declared First (so that every answer, a 404 and a preflight included, carries the id): it was given after a middleware of type bites.MiddlewareFunc: give RequestID as the first argument of the app's first Use call, before every other middleware", false},
		{"RequestID given to a Router's Use", func(a *bites.App) { here(); a.Public().Group("/g").Use(middleware.RequestID()) },
			`group "/g": Use: middleware 1 is RequestID, declared First (so that every answer, a 404 and a preflight included, carries the id): give it to App.Use, as the first middleware the app is given`, false},
		{"RequestID given to a route", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.Use(middleware.RequestID())) },
			"GET /x: Use: middleware 1 is RequestID, declared First (so that every answer, a 404 and a preflight included, carries the id): give it to App.Use, as the first middleware the app is given", false},
		{"SecurityHeaders with two options values is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{}), middleware.SecurityHeadersOptions{})
		},
			"SecurityHeaders: 2 options values were given; give one SecurityHeadersOptions", false},
		{"SecurityHeaders with a CSP that has no frame-ancestors is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{CSP: "default-src 'self'"}))
		},
			`SecurityHeaders: CSP "default-src 'self'" has no frame-ancestors directive, so any site could frame these answers: add frame-ancestors 'none', 'self', or the origins that may frame them`, false},
		{"SecurityHeaders with a CSP that would split the header is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{CSP: "default-src 'self';\r\nframe-ancestors 'none'"}))
		},
			"SecurityHeaders: CSP has the byte 0xd at 19, which a header value cannot carry", false},
		{"SecurityHeaders with a referrer policy that is not one is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{ReferrerPolicy: "none"}))
		},
			`SecurityHeaders: ReferrerPolicy "none" is not a referrer policy: use one of no-referrer, no-referrer-when-downgrade, origin, origin-when-cross-origin, same-origin, strict-origin, strict-origin-when-cross-origin, unsafe-url`, false},
		{"SecurityHeaders with a negative HSTS max-age is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{HSTSMaxAge: -time.Second}))
		},
			"SecurityHeaders: HSTSMaxAge is -1s, which is not a whole number of seconds: give zero for a year, or whole seconds", false},
		{"SecurityHeaders with an HSTS max-age that is not whole seconds is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{HSTSMaxAge: 1500 * time.Millisecond}))
		},
			"SecurityHeaders: HSTSMaxAge is 1.5s, which is not a whole number of seconds: give zero for a year, or whole seconds", false},
		{"SecurityHeaders with preload but not includeSubDomains is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{HSTSPreload: true}))
		},
			"SecurityHeaders: HSTSPreload needs HSTSIncludeSubdomains and an HSTSMaxAge of at least a year, or the preload list refuses the host", false},
		{"SecurityHeaders with preload and a max-age under a year is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{HSTSPreload: true, HSTSIncludeSubdomains: true, HSTSMaxAge: time.Hour}))
		},
			"SecurityHeaders: HSTSPreload needs HSTSIncludeSubdomains and an HSTSMaxAge of at least a year, or the preload list refuses the host", false},
		{"SecurityHeaders with NoHSTS and an HSTS field is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{NoHSTS: true, HSTSMaxAge: time.Hour}))
		},
			"SecurityHeaders: NoHSTS is given together with an HSTS field: keep one of the two", false},
		{"SecurityHeaders with a Permissions-Policy that is not name=value members is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{PermissionsPolicy: "geolocation"}))
		},
			`SecurityHeaders: PermissionsPolicy "geolocation" has a member that is not name=value: write feature=(allowlist) members separated by commas, as in "geolocation=(), camera=(), microphone=()"`, false},
		{"SecurityHeaders with a Permissions-Policy that leaves a parenthesis open is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{PermissionsPolicy: "camera=(self"}))
		},
			`SecurityHeaders: PermissionsPolicy "camera=(self" leaves a quote or parenthesis open: write feature=(allowlist) members separated by commas, as in "geolocation=(), camera=(), microphone=()"`, false},
		{"SecurityHeaders with NoPermissionsPolicy and a PermissionsPolicy is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{NoPermissionsPolicy: true, PermissionsPolicy: "camera=()"}))
		},
			"SecurityHeaders: NoPermissionsPolicy is given together with PermissionsPolicy: keep one of the two", false},
		{"SecurityHeaders with an opener policy that is not one is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{CrossOriginOpenerPolicy: "same-site"}))
		},
			`SecurityHeaders: CrossOriginOpenerPolicy "same-site" is not one of same-origin, same-origin-allow-popups, unsafe-none`, false},
		{"SecurityHeaders with an embedder policy that is not one is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{CrossOriginEmbedderPolicy: "require-cors"}))
		},
			`SecurityHeaders: CrossOriginEmbedderPolicy "require-cors" is not one of require-corp, credentialless, unsafe-none`, false},
		{"SecurityHeaders with a resource policy that is not one is refused at construction", func(*bites.App) {
			middleware.SecurityHeaders(at(middleware.SecurityHeadersOptions{CrossOriginResourcePolicy: "none"}))
		},
			`SecurityHeaders: CrossOriginResourcePolicy "none" is not one of same-site, same-origin, cross-origin`, false},
		{"Options.Decompression with a nil Decoder", func(*bites.App) { here(); bites.New(bites.Options{Decompression: []bites.Decoder{nil}}) },
			"Options.Decompression: Decoders[0] is nil", false},
		{"Options.Decompression with a coding twice", func(*bites.App) {
			here()
			bites.New(bites.Options{Decompression: []bites.Decoder{bites.GzipDecoder(), bites.GzipDecoder()}})
		},
			`Options.Decompression: Decoders[1] has the coding "gzip", as Decoders[0] has: list each coding once`, false},
		{"Decompress with a nil Decoder", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyPtrFree], bites.Decompress(nil)) },
			"POST /x: Decompress: Decoders[0] is nil", false},
		{"Decompress on an Upload route", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[UploadBody], bites.Decompress(), bites.MaxBody(1<<20))
		},
			"POST /x: UploadBody.Body is read as a stream, which the framework does not decode, but the route is given Decompress: a compressed multipart Form, Upload or BodyReader body is not supported, so drop Decompress from this route (an app-wide Options.Decompression leaves such a route alone)", false},
		{"CSRF with no origin on an app with no list is refused when the app gets it", func(a *bites.App) { here(); a.Use(middleware.CSRF(middleware.CSRFOptions{})) },
			`app: Use: CSRF: Origins is empty and the app has no list to take them from: list the full origins of the pages that send forms and scripts to this app ("https://app.example.com"), its own included, in CSRFOptions.Origins, or once for the app, WebSocket routes too, with Options.Origins`, false},
		{"CSRF with no origin on a route of an app with no list is refused at the route", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[Empty], bites.Use(middleware.CSRF(middleware.CSRFOptions{})))
		},
			`POST /x: CSRF: Origins is empty and the app has no list to take them from: list the full origins of the pages that send forms and scripts to this app ("https://app.example.com"), its own included, in CSRFOptions.Origins, or once for the app, WebSocket routes too, with Options.Origins`, false},
		{"CSRF with no origin on an app that allows any origin is refused when the app gets it", func(*bites.App) {
			a := bites.New(bites.Options{AnyOrigin: true})

			a.Use(at(middleware.CSRF(middleware.CSRFOptions{})))
		},
			"app: Use: CSRF: Origins is empty and the app's list is Options.AnyOrigin, which would let every site send requests with the user's cookies: list the origins in CSRFOptions.Origins, or give the app Options.Origins instead", false},
		{"CSRF with the origin * is refused at construction", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"*"}}))
		},
			`CSRF: Origins[0] is "*", which would let every site send requests with the user's cookies: list the origins`, false},
		{"CSRF with an origin that is not a full origin is refused at construction", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"https://a.io", "app.example.com"}}))
		},
			`CSRF: Origins[1] "app.example.com" is not a full origin: it must start with http:// or https://`, false},
		{"CSRF with an origin that has its scheme's default port is refused with the port to drop", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"http://app.example.com:80"}}))
		},
			`CSRF: Origins[0] "http://app.example.com:80" is not a full origin: drop :80, which a browser leaves out of the Origin`, false},
		{"CSRF with a cookie name that is not a token is refused at construction", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"https://a.io"}, Cookie: "my csrf"}))
		},
			`CSRF: Cookie "my csrf" is not a cookie name: use an HTTP token`, false},
		{"CSRF with a prefixed cookie and NotSecure is refused at construction", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"https://a.io"}, Cookie: "__Host-x", NotSecure: true}))
		},
			`CSRF: Cookie "__Host-x" has a prefix browsers accept only with Secure: drop the prefix or NotSecure`, false},
		{"CSRF with a header that is not a token is refused at construction", func(*bites.App) {
			middleware.CSRF(at(middleware.CSRFOptions{Origins: []string{"https://a.io"}, Header: "X CSRF"}))
		},
			`CSRF: Header "X CSRF" is not an HTTP header name`, false},
	})
}

// coding is an Encoder that only names a coding, for the refusals of WithCompression.
type coding string

func (c coding) Coding() string                { return string(c) }
func (c coding) Encode(dst, src []byte) []byte { return append(dst, src...) }

// Types whose JSONSchema method is wrong in each way a refusal names (ADR 0076).
type (
	BodyPtrFree struct{ Body struct{ A int } }
	UploadBody  struct{ Body bites.Upload }
)

// The rows of the refusal table of ADR 0007 for NewSessions. The harness (here, at, the runner and
// the shared fixtures) is refusal_test.go.

// sessionChan is a named type JSON cannot encode.
type sessionChan chan int

type sessionUnexported struct {
	UserID string
	role   string
}

type sessionStringer struct {
	UserID string
	Who    fmt.Stringer
}

type sessionTimes struct {
	UserID string
	Lapse  []time.Duration
}

type sessionSecret struct{ Token bites.Secret }

type sessionOpt struct{ Nick bites.Opt[any] }

// sessionIface is a named interface, which no cookie can be decoded into.
type sessionIface interface{ Name() string }

// migratingStore is a session store that, like pg/session's, brings the migrations of its table.
type migratingStore struct{ *memStore }

func (migratingStore) ComponentName() string { return "fake/sessions" }
func (migratingStore) Migrations() migrate.Set {
	return migrate.Set{Name: "fake/sessions", Migrations: []migrate.Migration{{Version: 1, SQL: "CREATE TABLE fake_sessions ()"}}}
}

func TestEveryMistakeInSessionsIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_policy_test.go", []refusal{
		{"NewSessions with a nil app is refused at construction", func(*bites.App) {
			session.NewSessions[Cart](at((*bites.App)(nil)), session.SessionOptions{Keys: []bites.Key{key(1)}})
		},
			"NewSessions[Cart]: the app is nil: give the *App the sessions are for, as session.NewSessions[Cart](app, session.SessionOptions{...})", false},
		{"NewSessions after Check is refused at construction", func(a *bites.App) {
			checked(a)
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[Cart]: called after Check, which has compiled every route already, so the routes that ask for Session[Cart] would not have it: call NewSessions before Check, ListenAndServe, Serve or bitetest.New", false},
		{"a session store that brings migrations and was never given to Manage is refused at Check", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, Store: migratingStore{newMemStore()}}))
		},
			"app: NewSessions[Cart]: Store: fake/sessions was never given to app.Manage: its table is not created (the set \"fake/sessions\"), and the first request that uses it fails with relation does not exist. Give it to Manage beside the database pool, as app.Manage(db, store)\n\tregistered at refusal_policy_test.go:%d", true},
		{"a session store with a Check and no migrations that was never given to Manage is refused at Check", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, Store: checkedSessions{newMemStore()}}))
		},
			"app: NewSessions[Cart]: Store: fake/checked-sessions was never given to app.Manage: its Check is not made at start, and a wrong address or a missing table shows at the first request. Give it to Manage as app.Manage(store)\n\tregistered at refusal_policy_test.go:%d", true},
		{"the store of a Rate that was never given to Manage is refused at Check", func(a *bites.App) {
			a.Use(at(limit.NewRate(limit.RateOptions{Name: "api", Limit: 1, Period: time.Minute, Store: checkedBuckets{"a"}, OnStoreError: limit.FailClosed})))
		},
			"app: limit.NewRate \"api\": Store: fake/buckets was never given to app.Manage: its Check is not made at start, and a wrong address or a missing table shows at the first request. Give it to Manage as app.Manage(store)\n\tregistered at refusal_policy_test.go:%d", true},
		{"the store of idempotency.New that was never given to Manage is refused at Check", func(a *bites.App) {
			a.Public().Post("/x", takeNothing, bites.Use(at(idempotency.New(idempotency.Options{Store: checkedKeys{"a"}}))))
		},
			"app: idempotency.New: Store: fake/keys was never given to app.Manage: its Check is not made at start, and a wrong address or a missing table shows at the first request. Give it to Manage as app.Manage(store)\n\tregistered at refusal_policy_test.go:%d", true},
		{"the broker of the SocketOwners of the sessions that was never given to Manage is refused at Check", func(a *bites.App) {
			session.NewSessions[Login](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, Store: newMemStore(), Sockets: realtime.NewSocketOwners("signout", runningBroker{realtime.NewLocalBroker()}, realtime.SocketOwnersOptions{})}))
		},
			"app: NewSessions[Login]: Sockets: Broker: fake/broker was never given to app.Manage: it never runs, and nothing published by another instance arrives; /readyz does not ask its Ready. Give it to Manage as app.Manage(broker)\n\tregistered at refusal_policy_test.go:%d", true},
		{"a second NewSessions with the same default cookie name is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, atFirst(session.SessionOptions{Keys: []bites.Key{key(1)}}))
			session.NewSessions[Login](a, at(session.SessionOptions{Keys: []bites.Key{key(2)}, Store: newMemStore()}))
		},
			"NewSessions[Login]: Cookie \"__Host-session\" is already used by NewSessions[Cart] (at refusal_policy_test.go:%[2]d), so the two sessions would overwrite each other's cookie: set a distinct SessionOptions.Cookie on each NewSessions\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a second NewSessions with the same explicit cookie name is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, atFirst(session.SessionOptions{Keys: []bites.Key{key(1)}, Cookie: "sid"}))
			session.NewSessions[Login](a, at(session.SessionOptions{Keys: []bites.Key{key(2)}, Cookie: "sid", Store: newMemStore()}))
		},
			"NewSessions[Login]: Cookie \"sid\" is already used by NewSessions[Cart] (at refusal_policy_test.go:%[2]d), so the two sessions would overwrite each other's cookie: set a distinct SessionOptions.Cookie on each NewSessions\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"a second NewSessions with the same session type is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, atFirst(session.SessionOptions{Keys: []bites.Key{key(1)}, Cookie: "cart_a"}))
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(2)}, Cookie: "cart_b"}))
		},
			"NewSessions[Cart]: the app already has sessions of Cart, registered at refusal_policy_test.go:%[2]d: use a distinct session type and SessionOptions.Cookie for each NewSessions\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"NewSessions of a type already provided by app.Provide is refused at construction", func(a *bites.App) {
			a.Provide(atFirst(func(context.Context, struct{}) (Cart, error) { return Cart{}, nil }))
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[Cart]: the app already has a Provider of Cart (at refusal_policy_test.go:%[2]d); NewSessions provides both Session[Cart] and Cart, so remove that Provide or use a distinct session type\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"NewSessions of a type that is not named is refused at construction", func(a *bites.App) {
			session.NewSessions[string](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[string]: the session's type string is not a type of your own, and every untagged field of that type in an Input would ask for the session: give it a name, as type Login struct{ UserID string }", false},
		{"NewSessions of an unnamed struct is refused at construction", func(a *bites.App) {
			session.NewSessions[struct{ ID string }](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[struct { ID string }]: the session's type struct { ID string } is not a type of your own, and every untagged field of that type in an Input would ask for the session: give it a name, as type Login struct{ UserID string }", false},
		{"NewSessions of an interface is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionIface](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[sessionIface]: the session's type sessionIface is an interface, which cannot be decoded from a cookie: give a struct of plain fields", false},
		{"NewSessions with no key is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{}))
		},
			"NewSessions[Cart]: Keys is empty: give at least one Key of 32 random bytes (crypto/rand), kept outside the source", false},
		{"NewSessions with a key of zeros is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{{}}}))
		},
			"NewSessions[Cart]: Keys[0] is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand, or read one from your settings with bites.ParseKey", false},
		{"NewSessions with a key given twice is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1), key(1)}}))
		},
			"NewSessions[Cart]: Keys[1] is the same key as Keys[0]", false},
		{"NewSessions with a cookie name that is not a token is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, Cookie: "my session"}))
		},
			`NewSessions[Cart]: Cookie "my session" is not a cookie name: use an HTTP token`, false},
		{"NewSessions with the __Host- prefix and a Domain is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, Cookie: "__Host-s", Domain: "example.com"}))
		},
			`NewSessions[Cart]: Cookie "__Host-s" has the __Host- prefix, which browsers accept only with Secure, Path=/ and no Domain: drop the prefix or those options`, false},
		{"NewSessions with the __Secure- prefix and NotSecure is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, Cookie: "__Secure-s", NotSecure: true}))
		},
			`NewSessions[Cart]: Cookie "__Secure-s" has the __Secure- prefix, which browsers accept only with Secure: drop the prefix or NotSecure`, false},
		{"NewSessions with SameSite None and NotSecure is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, SameSite: bites.NoSameSite, NotSecure: true}))
		},
			"NewSessions[Cart]: SameSite is None without Secure, which browsers reject: drop NotSecure", false},
		{"a state-changing route that reads a SameSite None session with no CSRF is refused at the route", func(a *bites.App) {
			session.NewSessions[Cart](a, session.SessionOptions{Keys: []bites.Key{key(1)}, SameSite: bites.NoSameSite})
			here()
			a.Public().Post("/cart", addToCart)
		},
			"POST /cart: the route reads a session whose cookie is SameSite=None, which a browser sends on a request another site makes, and no CSRF middleware is on the app or the route: give app.Use(middleware.CSRF(middleware.CSRFOptions{Origins: ...})) with the origins of your front end, or use the zero SameSite (Lax), which that request does not carry", false},
		{"NewSessions with a Path that holds a semicolon is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, Path: "/a;b"}))
		},
			"NewSessions[Cart]: Path or Domain has a character a cookie attribute cannot carry", false},
		{"NewSessions on an app with a Provider of Session[T] is refused at construction", func(a *bites.App) {
			a.Provide(atFirst(func(context.Context, struct{}) (session.Session[Cart], error) { return session.Session[Cart]{}, nil }))
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[Cart]: the app already has a Provider of Session[Cart] (at refusal_policy_test.go:%[2]d); NewSessions provides Session[Cart] itself, so remove that Provide\n\tregistered at refusal_policy_test.go:%[1]d", true},
		{"NewSessions with Sockets for a type that states no owner is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, Sockets: noSockets{}}))
		},
			"NewSessions[Cart]: SessionOptions.Sockets is set but Cart states no owner (a SessionOwner method), so RevokeOwner, the only call that closes them, cannot be used: add func (Cart) SessionOwner() string and give a Store, or drop Sockets", false},
		{"NewSessions with a negative MaxAge is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: -time.Second}))
		},
			"NewSessions[Cart]: MaxAge is -1s, which is not a whole number of seconds: give zero for 24 hours, or whole seconds", false},
		{"NewSessions with a RefreshAfter that is not under MaxAge is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: time.Hour, RefreshAfter: time.Hour}))
		},
			"NewSessions[Cart]: RefreshAfter is 1h0m0s, but it must be under MaxAge (1h0m0s) and not negative, or a session would expire before it is refreshed: give MaxAge/2, or zero for a session that does not slide", false},
		{"NewSessions with a negative MaxLifetime is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, RefreshAfter: time.Hour, MaxLifetime: -time.Second}))
		},
			"NewSessions[Cart]: MaxLifetime is -1s, which is not a whole number of seconds: give zero for the default, or whole seconds", false},
		{"NewSessions with a MaxLifetime and no RefreshAfter is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, MaxLifetime: 48 * time.Hour}))
		},
			"NewSessions[Cart]: MaxLifetime is set but RefreshAfter is not, and a session that does not slide already ends MaxAge (24h0m0s) after its Set: give RefreshAfter, or drop MaxLifetime", false},
		{"NewSessions with a MaxLifetime under MaxAge is refused at construction", func(a *bites.App) {
			session.NewSessions[Cart](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour, MaxLifetime: time.Hour}))
		},
			"NewSessions[Cart]: MaxLifetime is 1h0m0s, under MaxAge (2h0m0s), so the absolute end would come before the sliding one: give at least MaxAge, or zero for the default", false},
		{"NewSessions of a type whose omitempty would change a value is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionOmitPointer](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			`NewSessions[sessionOmitPointer]: the session's type does not read back what it writes: sessionOmitPointer.Org is tagged ,omitempty on a *string, so a value written as "", [], {} or null is not written and reads back as nil: write json:",omitzero", which leaves out only a nil`, false},
		{"NewSessions of a type with omitempty on an Opt is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionOmitOpt](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			`NewSessions[sessionOmitOpt]: the session's type does not read back what it writes: sessionOmitOpt.Org is tagged ,omitempty on a bites.Opt[string], so one set to a value written as "", [], {} or null is not written and reads back unset: write json:",omitzero", which leaves out only an unset one`, false},
		{"NewSessions of a type with omitempty on a Null is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionOmitNull](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			`NewSessions[sessionOmitNull]: the session's type does not read back what it writes: sessionOmitNull.Org is tagged ,omitempty on a bites.Null[string], so a value written as "", [], {} or null is not written and reads back as null: write json:",omitzero", which leaves out only a null`, false},
		{"NewSessions of a type with omitempty on a pointer whose pointee has IsZero is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionOmitTime](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			`NewSessions[sessionOmitTime]: the session's type does not read back what it writes: sessionOmitTime.At is tagged ,omitempty on a *time.Time, so a value written as "", [], {} or null is not written and reads back as nil: drop ,omitempty, so every value is written`, false},
		{"NewSessions of a type JSON cannot encode is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionChan](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[sessionChan]: the session's type does not read back what it writes: sessionChan is a chan, which has no JSON form: drop it, or tag it json:\"-\"", false},
		{"NewSessions of a type with an unexported field is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionUnexported](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[sessionUnexported]: the session's type does not read back what it writes: sessionUnexported.role is unexported, so it is not written and reads back empty: export it, or tag it json:\"-\" to leave it out on purpose", false},
		{"NewSessions of a type with an interface field is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionStringer](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[sessionStringer]: the session's type does not read back what it writes: sessionStringer.Who is an interface (fmt.Stringer), which JSON cannot read back as the type it was: use a concrete type, or json.RawMessage for a value you decode yourself", false},
		{"NewSessions of a type with a field that has no JSON form is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionTimes](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[sessionTimes]: the session's type does not read back what it writes: sessionTimes.Lapse[] is a time.Duration, which has no JSON form: keep an int64 of seconds and convert it", false},
		{"NewSessions of a type that holds a bites.Secret is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionSecret](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[sessionSecret]: the session's type does not read back what it writes: sessionSecret.Token is a bites.Secret, which writes itself as a mask and not as its value, so the value is lost: keep the text in a string", false},
		{"NewSessions of a type that holds a bites.Opt of an interface is refused at construction", func(a *bites.App) {
			session.NewSessions[sessionOpt](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[sessionOpt]: the session's type does not read back what it writes: sessionOpt.Nick is an interface (interface {}), which JSON cannot read back as the type it was: use a concrete type, or json.RawMessage for a value you decode yourself", false},
		{"NewSessions of a type that states an owner with no Store is refused at construction", func(a *bites.App) {
			session.NewSessions[Login](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[Login]: Login states an owner (a SessionOwner method) but SessionOptions has no Store, and a session sealed in a cookie cannot be revoked: give a Store, or drop the SessionOwner method", false},
		{"NewSessions of a type whose SessionOwner is on the pointer receiver is refused at construction", func(a *bites.App) {
			session.NewSessions[ptrOwner](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, Store: newMemStore()}))
		},
			"NewSessions[ptrOwner]: SessionOwner is declared on *ptrOwner but a Session holds a ptrOwner, so it would never be found: declare it on the value receiver, func (ptrOwner) SessionOwner() string", false},
		{"NewSessions of a type whose SessionOwner does not return a string is refused at construction", func(a *bites.App) {
			session.NewSessions[intOwner](a, at(session.SessionOptions{Keys: []bites.Key{key(1)}, Store: newMemStore()}))
		},
			"NewSessions[intOwner]: intOwner has a SessionOwner method of type func(bites_test.intOwner) int; it must be func() string, returning the owner of the session", false},
		{"a Provide of the session's own type next to NewSessions is refused at Check naming the line of the NewSessions call", func(a *bites.App) {
			session.NewSessions[Cart](a, atFirst(session.SessionOptions{Keys: []bites.Key{key(1)}}))
			a.Provide(at(func(context.Context, struct{}) (Cart, error) { return Cart{}, nil }))
		},
			"app: Provide[Cart]: this scope already has a Provider of Cart (at refusal_policy_test.go:%[2]d); a scope has one Provider for a type\n\tregistered at refusal_policy_test.go:%[1]d", true},
	})
}

// fakeMigrator is the Component that runs the sets of the app, as a database pool does.
type fakeMigrator struct{ sets []migrate.Set }

func (m *fakeMigrator) ComponentName() string { return "fake-migrator" }

func (m *fakeMigrator) Migrate(_ context.Context, sets ...migrate.Set) error {
	m.sets = append(m.sets, sets...)
	return nil
}

func TestASessionStoreWithMigrationsGivenToManageStartsAndItsSetIsMigrated(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	store := migratingStore{newMemStore()}
	db := &fakeMigrator{}
	session.NewSessions[Cart](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: store})
	app.Manage(db, store)
	bitetest.New(t, app)
	if len(db.sets) != 1 || db.sets[0].Name != "fake/sessions" {
		t.Fatalf("the store's set was not migrated: %+v", db.sets)
	}
}

func TestAStoreWhoseTablesATestMadeByHandStartsUnderBitetestNewButNotUnderCheck(t *testing.T) {
	store := migratingStore{newMemStore()}
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	session.NewSessions[Cart](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: store})
	bitetest.New(t, app) // the idiom of pgtest.Migrate(t, db, store.Migrations()) and no Manage
	if err := app.Check(); err != nil {
		t.Fatalf("a second Check of the started app: %v", err)
	}

	other := bites.New(bites.Options{Clock: bitetest.NewClock()})
	session.NewSessions[Cart](other, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: store})
	err := other.Check()
	if err == nil || !strings.Contains(err.Error(), "was never given to app.Manage") {
		t.Fatalf("Check of an app a deployment would start: %v", err)
	}
}

// noSockets is a SocketCloser that closes nothing, for a row that only needs one.
type noSockets struct{}

func (noSockets) Close(string, uint16, string) (int, error) { return 0, nil }

// memStore is a SessionStore in a map, the one the tests of package session use.
type memStore struct {
	mu      sync.Mutex
	data    map[string][]byte
	expires map[string]time.Time
	deleted []string
	touched []string          // ids Touch extended
	owners  map[string]string // id to owner
	calls   []string          // the methods called, in order
}

func newMemStore() *memStore {
	return &memStore{data: map[string][]byte{}, expires: map[string]time.Time{}}
}

func (m *memStore) Load(_ context.Context, id string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "Load")
	d, ok := m.data[id]
	return d, ok, nil
}

func (m *memStore) Touch(ctx context.Context, id string, exp time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "Touch")
	if _, ok := m.data[id]; !ok || (!m.expires[id].IsZero() && !m.expires[id].After(bites.Now(ctx))) {
		return false, nil
	}
	m.expires[id] = exp
	m.touched = append(m.touched, id)
	return true, nil
}

func (m *memStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "Delete")
	delete(m.data, id)
	delete(m.owners, id)
	m.deleted = append(m.deleted, id)
	return nil
}

func (m *memStore) Save(_ context.Context, id, owner string, data []byte, exp time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "Save")
	m.data[id], m.expires[id] = data, exp
	if m.owners == nil {
		m.owners = map[string]string{}
	}
	m.owners[id] = owner
	return nil
}

func (m *memStore) Renew(ctx context.Context, old, id, owner string, data []byte, exp time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "Renew")
	if _, ok := m.data[old]; !ok || (!m.expires[old].IsZero() && !m.expires[old].After(bites.Now(ctx))) {
		return false, nil
	}
	m.data[id], m.expires[id] = data, exp
	if m.owners == nil {
		m.owners = map[string]string{}
	}
	m.owners[id] = owner
	return true, nil
}

func (m *memStore) DeleteOwner(_ context.Context, owner, keep string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "DeleteOwner")
	n := 0
	for id, o := range m.owners {
		if o == owner && id != keep {
			delete(m.data, id)
			delete(m.owners, id)
			n++
		}
	}
	return n, nil
}

func (m *memStore) ids() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for id := range m.data {
		out = append(out, id)
	}
	return out
}

func (m *memStore) callsSince(n int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls[n:]...)
}

func (m *memStore) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

func (m *memStore) expiry(id string) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.expires[id]
}

type Cart struct {
	Items []string `json:"items"`
}

// Login is a session type that states its owner.
type Login struct {
	UserID string `json:"user_id"`
}

func (l Login) SessionOwner() string { return l.UserID }
func addToCart(_ context.Context, in CartIn) (CartView, error) {
	cart, _ := in.S.Get()
	cart.Items = append(cart.Items, in.Body.Add)
	in.S.Set(cart)
	return CartView{New: in.S.IsNew(), Items: cart.Items}, nil
}

type CartIn struct {
	S    session.Session[Cart]
	Body struct{ Add string }
}
type CartView struct {
	New   bool     `json:"new"`
	Items []string `json:"items"`
}

type ptrOwner struct{ ID string }

func (*ptrOwner) SessionOwner() string { return "x" }

type intOwner struct{ ID int }

func (intOwner) SessionOwner() int { return 1 }

type (
	sessionOmitPointer struct {
		Org *string `json:",omitempty"`
	}
	sessionOmitOpt struct {
		Org bites.Opt[string] `json:",omitempty"`
	}
	sessionOmitNull struct {
		Org bites.Null[string] `json:",omitempty"`
	}
	sessionOmitTime struct {
		At *time.Time `json:",omitempty"`
	}
)
