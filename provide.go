package bites

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"unsafe"

	"github.com/nevindra/bites/internal/contract"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/wire"
)

// Providers (ADR 0023). A Provider is a function func(ctx context.Context, d D) (T, error)
// registered for a type T on the app or on a Router. An Input field of type T that has no source
// tag is filled by it, and a Policy or another Provider may need T through its own D. Everything
// about the graph is decided at Registration: which Provider each type resolves to on a route
// (the Router's own over the app's), which run, and in which order. A request runs each Provider
// its route needs exactly once, in that order, after the app's and the Router's middleware and
// before the Input is decoded (ADR 0048).
//
// D says what a Provider needs, in one of three forms:
//
//   - a named type is one dependency: a provided type (User), the request view (Request), or a
//     credential the framework reads (BearerCredential, BasicCredential);
//   - an unnamed struct is a bundle of dependencies, one per exported field: each field is a
//     provided type, Request, a credential, or a value read from the request with a header,
//     cookie or query tag (the same tags and rules as an Input field), and a field Opt[T] is
//     absent, and not an error, when T's Provider answers with ErrNoCredential;
//   - struct{} needs nothing.
//
// The values live on the stack. Each Provider's run is a frame that keeps its value while the next
// Provider and finally the handler run below it, and the frame passes the value on by pointer, so
// a route with Providers allocates nothing more than one without (ADR 0003). The pointers are to
// stack frames that are still running and are never stored anywhere else.

// maxProviders is the most steps (Providers and policies) one route runs; their values are
// reached through a fixed array on the stack.
const maxProviders = 16

var (
	requestType = reflect.TypeFor[Request]()
	bearerType  = reflect.TypeFor[BearerCredential]()
	basicType   = reflect.TypeFor[BasicCredential]()
	apiKeyType  = reflect.TypeFor[APIKeyCredential]()
)

// Provide registers fn as the Provider of T for every route of the app, whether the route is
// added before or after the call (ADR 0023). A Router's Provide of the same type replaces it for
// that Router's routes, and Check logs the replacement with both lines.
//
// fn receives what it needs as D (see Providers in the package documentation): a provided type,
// Request, or an unnamed struct of several:
//
//	app.Provide(func(ctx context.Context, tok bites.BearerCredential) (User, error) { ... })
//	app.Provide(func(ctx context.Context, d struct{ DB DB; Key bites.APIKeyCredential `header:"X-API-Key"` }) (Client, error) { ... })
//
// An error from fn is the answer (a 401 or a 403, ADR 0049), and the handler does not run: for a
// caller with no credential of the kind fn reads, return an error that wraps ErrNoCredential,
// which a credential type does for you. T is a named type; an unnamed struct, Request, a
// credential type and an Opt are refused, as is a second Provider of T in the app.
func (a *App) Provide[T, D any](fn func(ctx context.Context, d D) (T, error)) {
	where := callerWhere()
	a.mustBeMade("Provide", where)
	def, err := newProvider(fn, where, nil)
	a.addProvider(def, err, where)
}

// addProvider records def for every route of the app.
func (a *App) addProvider(def *providerDef, err error, where string) {
	if err != nil {
		panic(registrationFailure("app", err, where))
	}
	if err := def.checkPathDeps(nil, "the app"); err != nil {
		panic(registrationFailure("app", err, where))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked.Load() {
		panic(&RegistrationError{msg: "app: Provide is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at " + where})
	}
	opt := provideOption(def, nil)
	var scratch routeConfig
	if err := applyOptions(&scratch, append(a.provOpts[:len(a.provOpts):len(a.provOpts)], opt)); err != nil {
		panic(registrationFailure("app", err, where))
	}
	a.provOpts = append(a.provOpts, opt)
	a.provDefs = append(a.provDefs, def)
}

// providerDef is one Provide call: the type it provides, what it needs, and the generic step that
// runs it.
type providerDef struct {
	t            reflect.Type
	dt           reflect.Type // D, the type the bundle's text sections are read into
	deps         []depField
	text         []textDep // the header, cookie and query fields of a bundle
	node         provNode
	copyT        func(dst, src unsafe.Pointer) // *(*T)(dst) = *(*T)(src)
	copyOpt      func(dst, src unsafe.Pointer) // *(*Opt[T])(dst) = Some(*(*T)(src))
	where        string
	replace      bool  // Router.Provide: replaces the Provider of an enclosing scope for its routes, or adds one
	seq          int64 // the order of the Router.Provide call among the app's Registration calls
	extras       *contract.ProviderExtras
	auth         *authDoc // the credentials a route asks for, set only on the entry the API document reads (see planProviders)
	scheme       *credential
	policyScheme *credential
}

// readsCredential reports whether the Provider asks for a credential the framework reads.
func (d *providerDef) readsCredential() bool {
	for _, dep := range d.deps {
		if dep.cred != nil {
			return true
		}
	}
	return false
}

// depField is one dependency of a Provider or a policy: a provided type, the request view, or a
// credential read from the request.
type depField struct {
	name string
	t    reflect.Type // the type asked for; for an Opt, its element
	off  uintptr
	opt  bool // the field is an Opt[t]: absent when t's Provider answers ErrNoCredential
	req  bool // the request view
	cred *credSpec
}

// textDep is a field of a bundle read from the request with a header, cookie or query tag.
type textDep struct {
	f     reflect.StructField
	src   sourceTag
	off   uintptr
	where string
}

// checkPathDeps refuses a path field of the Provider's bundle that names a wildcard its scope's
// prefix does not hold (params, the wildcards of the Router's prefix; none for the app), so every
// route the Provider runs for has the value it reads (ADR 0023). scope names the scope in the
// refusal.
func (d *providerDef) checkPathDeps(params []string, scope string) error {
	for _, td := range d.text {
		if td.src.kind != secPath || slices.Contains(params, td.src.name) {
			continue
		}
		if len(params) == 0 {
			return refusalf("%s: the dependency %s reads path:%q, but %s has no wildcard in its prefix: add it to the Router's prefix, as Group(\"/orgs/{%s}\"), and provide with that Router's Provide", d.verb(), td.f.Name, td.src.name, scope, td.src.name)
		}
		return refusalf("%s: the dependency %s reads path:%q, which the prefix of %s does not hold (it has %s): a Provider reads only the wildcards of its Router's prefix, because every route under the Router has them and no other does", d.verb(), td.f.Name, td.src.name, scope, "{"+strings.Join(params, "}, {")+"}")
	}
	return nil
}

func (d *providerDef) verb() string {
	if d.extras != nil && d.extras.Owner != "" {
		return d.extras.Owner
	}
	return "Provide[" + typeLabel(d.t) + "]"
}

// newProvider checks what can be checked about fn without a route: that it exists, that T may be
// provided and that D is one of the forms a dependency takes.
func newProvider[T, D any](fn func(context.Context, D) (T, error), where string, x *contract.ProviderExtras) (*providerDef, error) {
	def := &providerDef{t: reflect.TypeFor[T](), dt: reflect.TypeFor[D](), where: where, extras: x}
	if fn == nil {
		return nil, refusalf("%s: the Provider is nil", def.verb())
	}
	if err := checkProvided(def.verb(), def.t); err != nil {
		return nil, err
	}
	deps, text, err := readDeps(def.verb(), "Provider", def.dt, def.t, true)
	if err != nil {
		return nil, err
	}
	def.deps, def.text = deps, text
	def.node = &provider[T, D]{fn: fn}
	def.copyT = copyValue[T]
	def.copyOpt = copyOptValue[T]
	if x != nil && x.Scheme != nil {
		def.scheme = schemeCredential(x.Scheme)
	}
	return def, nil
}

// checkProvided refuses a type that cannot be provided: the types the framework gives, and the
// shapes an Input or a dependency would read differently.
func checkProvided(verb string, t reflect.Type) error {
	switch {
	case t == requestType || (t.Kind() == reflect.Pointer && t.Elem() == requestType):
		return refusalf("%s: Request is the request view, which the framework gives to an Input field, a Provider or a policy that asks for it; provide a type of your own", verb)
	case t == bearerType || t == basicType || t == apiKeyType:
		return refusalf("%s: %s is a credential the framework reads from the request: ask for it in the dependencies of a Provider of the value it stands for, as func(ctx, tok bites.BearerCredential) (User, error)", verb, typeLabel(t))
	case t.Kind() == reflect.Struct && t.Name() == "":
		return refusalf("%s: the type %s is an unnamed struct, which a dependency reads as a bundle of several; give the provided type a name", verb, t)
	}
	if k, _, _, _ := wire.PresenceOf(t); k != wire.None {
		return refusalf("%s: provide the value itself, not %s: a field Opt[T] is absent when T's Provider answers an error that wraps ErrNoCredential", verb, typeLabel(t))
	}
	return nil
}

// readDeps reads the dependencies D of a Provider or a policy (ADR 0023, ADR 0102) into the
// fields that are provided or read by the framework and the fields read from the request by a
// tag. verb names the registration in a refusal ("Provide[User]", "Allow"), noun is "Provider" or
// "policy", and self is the type a Provider provides (nil for a policy).
func readDeps(verb, noun string, dt, self reflect.Type, provider bool) ([]depField, []textDep, error) {
	if dt == requestType {
		return []depField{{t: dt, req: true}}, nil, nil
	}
	if dt.Kind() != reflect.Struct || dt.Name() != "" {
		if dt.PkgPath() == "" && dt.Kind() != reflect.Struct {
			return nil, nil, refusalf("%s: the %s's dependencies are %s, which no Provider provides: ask for a provided type (a named type), Request, a credential type, or an unnamed struct of them, or struct{} when it needs none", verb, noun, dt)
		}
		d, err := oneDep(verb, noun, "", dt, 0, self)
		if err != nil {
			return nil, nil, err
		}
		if d.cred != nil && d.cred.kind == credAPIKey {
			return nil, nil, refusalf("%s: the %s asks for APIKeyCredential as its whole dependency, which does not say where the key is sent: ask for it in a struct whose field names the header or the cookie, as struct{ Key bites.APIKeyCredential `header:\"X-API-Key\"` }", verb, noun)
		}
		return []depField{d}, nil, nil
	}
	var (
		deps []depField
		text []textDep
	)
	for i := range dt.NumField() {
		f := dt.Field(i)
		where := verb + " dependency " + f.Name
		if !f.IsExported() {
			return nil, nil, refusalf("%s: the dependency %s is unexported, so nothing can fill it", verb, f.Name)
		}
		keys, err := tagKeys(f.Tag)
		if err != nil {
			return nil, nil, refusalf("%s: %v", where, err)
		}
		var sources, rules []string
		for _, k := range keys {
			switch {
			case k == "path" && !provider:
				return nil, nil, refusalf("%s: the dependency %s has a path tag, which a policy cannot read: it decides from a type a Provider made (an Org read with path:\"org\" on a Router whose prefix has {org}), so ask for that type; the body is the Input's, decoded after the policy has run", verb, f.Name)
			case k == "path" || k == "header" || k == "cookie" || k == "query":
				sources = append(sources, k)
			case isRuleTag(k):
				rules = append(rules, k)
			default:
				return nil, nil, refusalf("%s: the dependency %s has a %s tag, which a %s does not read: a dependency takes header, cookie or query (where the value is sent) and the rule tags validate, pattern, default and example", verb, f.Name, k, noun)
			}
		}
		switch f.Name {
		case "Header", "Cookie", "Query":
			if f.Type.Kind() == reflect.Struct && len(sources) == 0 {
				return nil, nil, refusalf("%s: the dependency %s is a section, which a %s no longer takes: give each value its own field with a %s tag, as `%s:\"X-Token\"`", verb, f.Name, noun, strings.ToLower(f.Name), strings.ToLower(f.Name))
			}
		case "Path", "Form", "Body":
			if len(sources) == 0 && f.Type.Kind() == reflect.Struct {
				return nil, nil, refusalf("%s: the dependency %s is a section a %s cannot read: the path and the body are the Input's, so ask for the value in the Input; a %s reads values from the headers, the cookies or (on a route a browser opens without headers) the query by their own tags", verb, f.Name, noun, noun)
			}
		}
		elem, isOpt := f.Type, false
		if k, e, _, _ := wire.PresenceOf(f.Type); k == wire.Optional {
			elem, isOpt = e, true
		}
		if len(sources) > 0 && elem == apiKeyType {
			if len(sources) != 1 || (sources[0] != "header" && sources[0] != "cookie") {
				return nil, nil, refusalf("%s: the dependency %s is an APIKeyCredential read from a header or a cookie, `header:\"X-API-Key\"` or `cookie:\"sid\"`; a path or a query is kept in logs and histories, so a key is not read from one", verb, f.Name)
			}
			if len(rules) > 0 {
				return nil, nil, refusalf("%s: the dependency %s is a credential, which the framework checks as it reads it: drop its %s tag", verb, f.Name, rules[0])
			}
			src, err := inputTag(where, f)
			if err != nil {
				return nil, nil, err
			}
			spec, err := apiKeySpec(verb, f.Name, src)
			if err != nil {
				return nil, nil, err
			}
			spec.opt = isOpt
			deps = append(deps, depField{name: f.Name, t: elem, off: f.Offset, opt: isOpt, cred: spec})
			continue
		}
		if len(sources) > 0 {
			src, err := inputTag(where, f)
			if err != nil {
				return nil, nil, err
			}
			text = append(text, textDep{f: f, src: src, off: f.Offset, where: verb + " " + f.Name})
			continue
		}
		if len(rules) > 0 {
			return nil, nil, refusalf("%s: the dependency %s has a %s tag but no source: give it a header, cookie or query tag, as `header:\"X-Token\" %s`", verb, f.Name, rules[0], string(f.Tag))
		}
		d, err := oneDep(verb, noun, f.Name, f.Type, f.Offset, self)
		if err != nil {
			return nil, nil, err
		}
		if d.cred != nil && d.cred.kind == credAPIKey {
			return nil, nil, refusalf("%s: the dependency %s is an APIKeyCredential with no tag to say where the key is sent: write `header:\"X-API-Key\"` or `cookie:\"sid\"` on it", verb, f.Name)
		}
		deps = append(deps, d)
	}
	return deps, text, nil
}

// oneDep is the dependency of type t at off: the request view, a credential, or a provided type,
// which may be an Opt.
func oneDep(verb, noun, name string, t reflect.Type, off uintptr, self reflect.Type) (depField, error) {
	d := depField{name: name, t: t, off: off}
	if k, elem, _, _ := wire.PresenceOf(t); k == wire.Optional {
		d.t, d.opt = elem, true
	}
	switch d.t {
	case requestType:
		if d.opt {
			return d, refusalf("%s: the dependency %s is Opt[Request], but the request view is always there", verb, orSelf(name))
		}
		d.req = true
	case bearerType:
		d.cred = &credSpec{kind: credBearer}
	case basicType:
		d.cred = &credSpec{kind: credBasic}
	case apiKeyType:
		d.cred = &credSpec{kind: credAPIKey}
	}
	if d.cred != nil {
		d.cred.fillIn(d.opt)
	}
	if self != nil && d.t == self {
		return d, refusalf("%s: the Provider of %s needs %s, which is a cycle; a Provider that refines a value provides a distinct type, such as Admin from User", verb, typeLabel(self), typeLabel(self))
	}
	return d, nil
}

func orSelf(name string) string {
	if name == "" {
		return "of the Provider"
	}
	return name
}

func isRuleTag(k string) bool {
	for _, r := range wire.RuleTags {
		if r == k {
			return true
		}
	}
	return false
}

// providerOf is the Provider of t on the route: the one in force for t, or nil.
func (c *compiler) providerOf(t reflect.Type) *providerDef {
	if i := c.cfg.provIndex(t); i >= 0 {
		return c.cfg.provs[i].def
	}
	return nil
}

// noProvider is the refusal for a type no Provider covers on the route, from what needs it.
func (c *compiler) noProvider(lead string, t reflect.Type) error {
	switch {
	case t == bearerType || t == basicType || t == apiKeyType:
		return refusalf("%s, which is a credential the framework reads from the request: ask for %s in the dependencies of a Provider or a policy, not in an Input", lead, typeLabel(t))
	case t.Kind() == reflect.Struct && t.Name() != "" && t.PkgPath() != "" && t != requestType:
		return refusalf("%s, and no Provider of %s covers this route; provide it with app.Provide, or, if it is a bundle of dependencies, write it as an unnamed struct in the parameter of the function (an unnamed struct is a bundle, a named type is one dependency)", lead, typeLabel(t))
	}
	return refusalf("%s, and no Provider of %s covers this route; provide it with app.Provide", lead, typeLabel(t))
}

func copyValue[T any](dst, src unsafe.Pointer)    { *(*T)(dst) = *(*T)(src) }
func copyOptValue[T any](dst, src unsafe.Pointer) { *(*Opt[T])(dst) = Some(*(*T)(src)) }

// provEntry is a Provider in force in a scope, and the depth of the scope that registered it.
type provEntry struct {
	def      *providerDef
	depth    int
	replaced bool // a Router's Provider that took the place of one of an enclosing scope
}

// provideOption is the RouteOption of a Provide: applied in order from the outermost scope
// inward, it adds the entry for its type, or, for a Router's, replaces the one of an enclosing
// scope; a second Provider of a type in one scope is refused.
func provideOption(def *providerDef, err error) RouteOption {
	return func(c *routeConfig) {
		if err != nil {
			c.refuse("%s", err.Error())
			return
		}
		i := c.provIndex(def.t)
		switch {
		case def.replace && i >= 0 && c.provs[i].depth != c.depth:
			ps := append([]provEntry(nil), c.provs...)
			ps[i] = provEntry{def: def, depth: c.depth, replaced: true}
			c.provs = ps
		case i >= 0 && c.provs[i].depth == c.depth:
			c.refuse("%s: this scope already has a Provider of %s (at %s); a scope has one Provider for a type", def.verb(), typeLabel(def.t), c.provs[i].def.where)
		case i >= 0:
			c.refuse("%s: an enclosing scope already has a Provider of %s (at %s); a Router's Provider replaces it for its routes with Router.Provide", def.verb(), typeLabel(def.t), c.provs[i].def.where)
		default:
			c.provs = append(c.provs[:len(c.provs):len(c.provs)], provEntry{def: def, depth: c.depth})
		}
	}
}

func (c *routeConfig) provIndex(t reflect.Type) int {
	for i, e := range c.provs {
		if e.def.t == t {
			return i
		}
	}
	return -1
}

// enterScope marks where one scope's options end and the next one's begin: the app's Providers,
// then each Router's from the outermost, then the route's own. A second Provider of a type is
// refused differently in the same scope and in an enclosing one.
func enterScope(c *routeConfig) { c.depth, c.ownFrom = c.depth+1, len(c.mw) }

// provStep is one step a route runs, a Provider or a policy: which one, where its dependencies'
// values are (the earlier steps' slots) and where in its D they go, and the Input fields its
// value fills.
type provStep struct {
	node   provNode
	path   *textSection // the path fields of a Router's Provider, or nil
	header *textSection // the header fields of the bundle, or nil
	cookie *textSection // its cookie fields, or nil
	query  *textSection // its query fields, or nil; only on a WebSocket or event stream route
	deps   []depCopy
	into   []intoField
	alts   []provStep // the alternatives of an AnyOf policy, each with its own dependencies
	need   []int      // lazy provider step indices needed by this alternative (or post-policy Opt Input), in topological order
	soft   bool       // no hard consumer needs this Provider: its failure is recorded, not answered
	lazy   bool       // only AnyOf alternatives (and possibly Opt Input fields) need this Provider: evaluate on demand
	label  string     // policy label for flat dispatch, empty for Providers
	after  contract.AfterHandler
	owner  string
	cred   *credSpec // the first credential the step reads, whose challenge a 401 it answers gets
}

type depCopy struct {
	slot int
	off  uintptr
	copy func(dst, src unsafe.Pointer)
	opt  bool
	req  bool
	cred *credSpec
}

// intoField is an Input field a Provider fills, and how: the value, or an Opt of it.
type intoField struct {
	off uintptr
	set func(dst, src unsafe.Pointer)
}

// providedField is an Input field a Provider fills.
type providedField struct {
	goPath string
	t      reflect.Type
	off    uintptr
}

// leaves are the policies that have dependencies of their own: the policy itself, or the
// alternatives of an AnyOf.
func (p *policyDef) leaves() []*policyDef {
	if p.alts != nil {
		return p.alts
	}
	return []*policyDef{p}
}

// planProviders resolves the Input's provided fields and the route's policies (ADR 0102) into the
// steps that run, in an order where the Providers the policies need come first, then the
// policies, outermost scope first, then the rest of the Input's Providers, every Provider after
// those it needs. A type no Provider covers, and a cycle, are refused naming the chain that led
// to them.
//
// A Provider that only an Opt dependency or an AnyOf alternative needs is soft: when it fails, the
// failure is kept for those consumers to read, which treat an error wrapping ErrNoCredential as
// "absent" and pass to the next alternative, and answer any other error. Every other Provider is
// hard: its failure is the answer at once.
func (c *compiler) planProviders(fields []providedField) ([]provStep, error) {
	pols := c.cfg.policies
	if len(fields) == 0 && len(pols) == 0 {
		return nil, nil
	}
	var (
		order []*providerDef
		state = map[reflect.Type]int{} // 1 while its dependencies are being visited, 2 once ordered
		slot  = map[reflect.Type]int{}
	)
	var visit func(def *providerDef, chain []string) error
	visit = func(def *providerDef, chain []string) error {
		switch state[def.t] {
		case 2:
			return nil
		case 1:
			return refusalf("the Providers form a cycle: %s", strings.Join(append(chain, typeLabel(def.t)), " needs "))
		}
		state[def.t] = 1
		chain = append(chain, typeLabel(def.t)+" (at "+def.where+")")
		if err := c.visitDeps(def.deps, chain, visit); err != nil {
			return err
		}
		state[def.t] = 2
		slot[def.t] = len(order)
		order = append(order, def)
		return nil
	}
	// The policies, with the Providers they need, first, so a request the route does not allow
	// runs nothing else of it. The rest follow the fields' order, each after the Providers it needs.
	for _, p := range pols {
		for _, leaf := range p.def.leaves() {
			if err := c.visitDeps(leaf.deps, []string{p.def.verb()}, visit); err != nil {
				return nil, err
			}
		}
	}
	if err := c.checkProvideOrder(); err != nil {
		return nil, err
	}
	polAt := len(order)
	elemOf := optElem
	// The credential is checked first: a Provider that reads one goes before the others, so a
	// request with no credential is the 401 whatever the order of the Input's fields.
	for _, readsCred := range []bool{true, false} {
		for _, f := range fields {
			t, _ := elemOf(f.t)
			def := c.providerOf(t)
			if def == nil {
				return nil, c.noProvider(f.goPath+" is not a section (Path, Query, Header, Cookie, Form or Body)", t)
			}
			if def.readsCredential() != readsCred {
				continue
			}
			if err := visit(def, []string{f.goPath}); err != nil {
				return nil, err
			}
		}
	}
	// A Provider is hard when an Input field, a policy that is not an alternative of an AnyOf, or
	// another hard Provider asks for it without an Opt.
	hard := map[*providerDef]bool{}
	var mark func(def *providerDef)
	mark = func(def *providerDef) {
		if hard[def] {
			return
		}
		hard[def] = true
		for _, d := range def.deps {
			if p := c.providerOf(d.t); p != nil && !d.opt && !d.req && d.cred == nil {
				mark(p)
			}
		}
	}
	for _, f := range fields {
		if t, isOpt := elemOf(f.t); !isOpt {
			mark(c.providerOf(t))
		}
	}
	for _, p := range pols {
		if p.def.alts != nil {
			continue
		}
		for _, d := range p.def.deps {
			if pr := c.providerOf(d.t); pr != nil && !d.opt && !d.req && d.cred == nil {
				mark(pr)
			}
		}
	}
	// Providers reached by any non-AnyOf policy run eagerly before policies; Providers reached
	// only by AnyOf alternatives (and not hard) run lazily when their alternative is tried.
	eagerPol := map[*providerDef]bool{}
	var markEagerPol func(def *providerDef)
	markEagerPol = func(def *providerDef) {
		if eagerPol[def] {
			return
		}
		eagerPol[def] = true
		for _, d := range def.deps {
			if p := c.providerOf(d.t); p != nil && !d.req && d.cred == nil {
				markEagerPol(p)
			}
		}
	}
	for _, p := range pols {
		if p.def.alts != nil {
			continue
		}
		for _, d := range p.def.deps {
			if pr := c.providerOf(d.t); pr != nil && !d.req && d.cred == nil {
				markEagerPol(pr)
			}
		}
	}
	// Refuse an AnyOf whose alternatives read the same required credential through their Providers.
	for _, p := range pols {
		if p.def.alts == nil {
			continue
		}
		seenCred := map[string]int{}
		for i, leaf := range p.def.alts {
			places := map[string]bool{}
			if leaf.cred != nil {
				places[leaf.cred.place()] = true
			}
			var collectCreds func(deps []depField, seen map[reflect.Type]bool)
			collectCreds = func(deps []depField, seen map[reflect.Type]bool) {
				for _, d := range deps {
					if d.cred != nil {
						if !d.opt {
							places[d.cred.credential().place()] = true
						}
						continue
					}
					if d.req || d.t == nil || seen[d.t] {
						continue
					}
					seen[d.t] = true
					if pr := c.providerOf(d.t); pr != nil {
						collectCreds(pr.deps, seen)
					}
				}
			}
			collectCreds(leaf.deps, map[reflect.Type]bool{})
			for place := range places {
				if prev, dup := seenCred[place]; dup {
					return nil, refusalf("%s: policy %d reads %s, as policy %d does, so it would never run: keep one of the two", p.def.verb(), i+1, place, prev+1)
				}
				seenCred[place] = i
			}
		}
	}
	c.provDefs = order
	switch n := len(order) + len(pols); {
	case n > maxProviders && len(pols) == 0:
		return nil, refusalf("%s needs %d Providers; a route runs at most %d", c.inName, len(order), maxProviders)
	case n > maxProviders:
		return nil, refusalf("%s needs %d Providers and has %d policies, %d steps in all; a route runs at most %d Providers and policies together: join policies that always go together into one function", c.inName, len(order), len(pols), n, maxProviders)
	}
	// A Provider at index i of order is step i before the policies and step i+len(pols) after them.
	stepOf := func(i int) int {
		if i >= polAt {
			return i + len(pols)
		}
		return i
	}
	depCopies := func(deps []depField) []depCopy {
		var out []depCopy
		for _, d := range deps {
			dc := depCopy{off: d.off, opt: d.opt, req: d.req, cred: d.cred}
			if d.req || d.cred != nil {
				out = append(out, dc)
				continue
			}
			dc.slot = stepOf(slot[d.t])
			if d.opt {
				dc.copy = c.providerOf(d.t).copyOpt
			} else {
				dc.copy = c.providerOf(d.t).copyT
			}
			out = append(out, dc)
		}
		return out
	}
	steps := make([]provStep, len(order)+len(pols))
	for k, def := range order {
		isLazy := k < polAt && !hard[def] && !eagerPol[def]
		st := provStep{node: def.node, soft: !hard[def], lazy: isLazy}
		if err := c.depSections(def.verb(), "Provider", def.dt, def.text, &st); err != nil {
			return nil, err
		}
		st.deps = depCopies(def.deps)
		for _, d := range def.deps {
			if d.cred != nil && st.cred == nil && !(d.cred.kind == credAPIKey && d.cred.in == "cookie") {
				st.cred = d.cred
			}
		}
		if x := def.extras; x != nil {
			st.after, st.owner = x.After, x.Owner
		}
		steps[stepOf(k)] = st
	}
	lazyDepsOf := func(deps []depField) []int {
		var need []int
		seen := map[int]bool{}
		var walk func(ds []depField)
		walk = func(ds []depField) {
			for _, d := range ds {
				if d.req || d.cred != nil {
					continue
				}
				idx := stepOf(slot[d.t])
				if seen[idx] || !steps[idx].lazy {
					continue
				}
				seen[idx] = true
				walk(c.providerOf(d.t).deps)
				need = append(need, idx)
			}
		}
		walk(deps)
		return need
	}
	for k, def := range order {
		idx := stepOf(k)
		if !steps[idx].lazy {
			steps[idx].need = lazyDepsOf(def.deps)
		}
	}
	for j, p := range pols {
		st := provStep{node: p.def.node, label: p.def.label}
		if p.def.alts == nil {
			if err := c.depSections(p.def.verb(), "policy", p.def.dt, p.def.text, &st); err != nil {
				return nil, err
			}
			st.deps = depCopies(p.def.deps)
			for _, d := range p.def.deps {
				if d.cred != nil && st.cred == nil && !(d.cred.kind == credAPIKey && d.cred.in == "cookie") {
					st.cred = d.cred
				}
			}
		} else {
			for _, leaf := range p.def.alts {
				alt := provStep{need: lazyDepsOf(leaf.deps)}
				if err := c.depSections(leaf.verb(), "policy", leaf.dt, leaf.text, &alt); err != nil {
					return nil, err
				}
				alt.deps = depCopies(leaf.deps)
				for _, d := range leaf.deps {
					if d.cred != nil && alt.cred == nil && !(d.cred.kind == credAPIKey && d.cred.in == "cookie") {
						alt.cred = d.cred
					}
				}
				st.alts = append(st.alts, alt)
			}
			if err := p.def.checkRequired(steps, st.alts); err != nil {
				return nil, err
			}
		}
		steps[polAt+j] = st
	}
	for _, f := range fields {
		t, isOpt := elemOf(f.t)
		def := c.providerOf(t)
		in := intoField{off: f.off, set: def.copyT}
		if isOpt {
			in.set = def.copyOpt
		}
		k := stepOf(slot[t])
		steps[k].into = append(steps[k].into, in)
		if steps[k].lazy && len(steps[k].need) == 0 {
			steps[k].need = append(lazyDepsOf(def.deps), k)
		}
	}
	c.addAuthDoc(fields, order, slot)
	return steps, nil
}

// checkRequired refuses an AnyOf whose alternative reads a required header, cookie or query field,
// in its own bundle or in that of a Provider only an AnyOf needs, when a later alternative does
// not: a request without the field is the 400 that names it, so that later one is never tried for
// it, and "absent" was to pass to the next (ADR 0102). A field every later alternative requires
// too is what the route asks of every request.
func (d *policyDef) checkRequired(steps, alts []provStep) error {
	required := func(alt *provStep, visit func(s *textSection, tf *textField) error) error {
		of := func(st *provStep) error {
			for _, s := range []*textSection{st.header, st.cookie, st.query} {
				if s == nil {
					continue
				}
				for i := range s.fields {
					if s.fields[i].required {
						if err := visit(s, &s.fields[i]); err != nil {
							return err
						}
					}
				}
			}
			return nil
		}
		for _, k := range alt.need {
			if err := of(&steps[k]); err != nil {
				return err
			}
		}
		return of(alt)
	}
	requires := func(alt *provStep, loc string) bool {
		found := false
		_ = required(alt, func(_ *textSection, tf *textField) error {
			found = found || strings.EqualFold(tf.loc, loc)
			return nil
		})
		return found
	}
	for i := range alts {
		err := required(&alts[i], func(s *textSection, tf *textField) error {
			for j := i + 1; j < len(alts); j++ {
				if requires(&alts[j], tf.loc) {
					continue
				}
				kind, _, _ := strings.Cut(tf.loc, ".")
				fix := "use bites.APIKeyCredential or make the field Opt"
				if s.kind == secQuery {
					fix = "make the field Opt"
				}
				return refusalf("AnyOf (at %s): alternative %d reads %s %s (in %s), which is required, so a request without it is a 400 and alternative %d is never tried: %s", d.where, i+1, kind, tf.wire, s.goPath, j+1, fix)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// visitDeps visits the Provider of each dependency, refusing one no Provider covers with the
// chain that needs it. The request view and the credentials are the framework's own.
func (c *compiler) visitDeps(deps []depField, chain []string, visit func(*providerDef, []string) error) error {
	for _, d := range deps {
		if d.req || d.cred != nil {
			continue
		}
		dep := c.providerOf(d.t)
		if dep == nil {
			return c.noProvider(strings.Join(append(chain, typeLabel(d.t)), " needs "), d.t)
		}
		if err := visit(dep, chain); err != nil {
			return err
		}
	}
	return nil
}

// depSections compiles the header, cookie and query fields of a Provider's or a policy's bundle
// into st, refusing a query field where a browser sends headers of its own.
func (c *compiler) depSections(verb, noun string, dt reflect.Type, text []textDep, st *provStep) error {
	for _, td := range text {
		kind := td.src.kind
		if kind == secQuery && !c.browserOpened {
			return refusalf("%s: %s reads %s from the query, which a %s may do only on a route a browser opens without headers of its own, a WebSocket route or one that answers Events: elsewhere send the value in a header, or ask for it in the Input", c.inName, verb, td.f.Name, noun)
		}
		var at **textSection
		switch kind {
		case secPath:
			at = &st.path
		case secHeader:
			at = &st.header
		case secQuery:
			at = &st.query
		default:
			at = &st.cookie
		}
		if *at == nil {
			*at = &textSection{kind: kind, byName: map[string]int{}, typ: dt, goPath: verb}
		}
		tf, err := c.taggedField(td.src, td.where, td.f, td.off)
		if err != nil {
			return err
		}
		if err := (*at).add(tf, td.where); err != nil {
			return err
		}
	}
	if s := st.path; s != nil {
		s.pathMap = make([]int, len(c.params))
		for pi, name := range c.params {
			s.pathMap[pi] = -1
			if idx, ok := s.byName[name]; ok {
				s.pathMap[pi] = idx
			}
		}
		for _, key := range s.keys {
			if !slices.Contains(c.params, key) {
				return refusalf("%s: %s reads path:%q, which this route's pattern does not have", c.inName, verb, key)
			}
		}
	}
	for _, s := range []*textSection{st.path, st.header, st.cookie, st.query} {
		if s == nil {
			continue
		}
		if s.kind == secQuery {
			c.provQueryKeys = append(c.provQueryKeys, s.keys...)
		}
		c.provSecs = append(c.provSecs, s)
	}
	return nil
}

// provFrame is what the steps of one request share. It lives on the stack of the route's serve and
// is reached through a pointer hidden from escape analysis, as the Input is (unsafe.go).
type provFrame struct {
	a     *App
	ex    *engine.Exchange
	ps    *router.Params
	ctx   context.Context
	req   *Request
	in    unsafe.Pointer
	key   []byte // a WebSocket route's Sec-WebSocket-Key, for the upgrade after the Providers
	steps []provStep
	tail  provTail
	done  uint64 // bitmask of provider steps already evaluated
	slots [maxProviders]unsafe.Pointer
	fail  [maxProviders]error // why a soft step failed, for its consumers
	guard *guardOutcome       // a Guard's check (ADR 0121): ex is nil, and a refusal is kept here, not answered
}

// errAnswered is what a policy's check returns when it has already answered the request, with the
// 400 that lists what is wrong in the bundle's header, cookie or query fields.
var errAnswered = errors.New("bites: answered")

// decodeProviderSections decodes the header, cookie and query fields of a bundle into d, and
// answers the 400 that lists what is wrong when something is, as the Input's fields do. It
// reports whether the step may run.
func decodeProviderSections(f *provFrame, st *provStep, d unsafe.Pointer) bool {
	var rs *reqState
	head, slab := f.ex.Head(), f.ex.Slab()
	if st.path != nil {
		rs = decodePath(st.path, f.ps, d, slab, rs)
	}
	if st.header != nil {
		rs = decodeHeaders(st.header, head, d, slab, rs)
	}
	if st.cookie != nil {
		f.ex.MarkPrivate() // a cookie a Provider reads names a browser: the answer is personal
		rs = decodeCookies(st.cookie, head, d, slab, rs)
	}
	if st.query != nil {
		rs = decodeQuery(st.query, head.RawQuery, d, slab, rs)
	}
	if rs != nil {
		hasErr := len(rs.errs.List) > 0
		if hasErr {
			invalidInput(f.ex, &rs.errs)
		}
		putState(rs)
		return !hasErr
	}
	return true
}

// fillDeps fills the dependencies of st into d from the earlier steps' values, the request view
// and the credentials the request carries. A dependency that failed or whose credential is absent
// is an error, except for an Opt, which is then left absent when the error wraps ErrNoCredential.
func (f *provFrame) fillDeps(st *provStep, d unsafe.Pointer) error {
	for i := range st.deps {
		dc := &st.deps[i]
		dst := unsafe.Add(d, dc.off)
		switch {
		case dc.req:
			*(*Request)(dst) = *f.req
		case dc.cred != nil:
			if f.ex != nil {
				f.ex.MarkPrivate() // the answer is made for a credential: no cache keeps it
			}
			if err := dc.cred.fill(f.a, *f.req, dst); err != nil {
				if dc.opt && errors.Is(err, ErrNoCredential) {
					continue
				}
				return err
			}
		default:
			if err := f.fail[dc.slot]; err != nil {
				if dc.opt && errors.Is(err, ErrNoCredential) {
					continue
				}
				return err
			}
			dc.copy(dst, f.slots[dc.slot])
		}
	}
	return nil
}

// answer answers err, which policy (or a Provider, when "") returned: as the route's answer, or
// kept for Guard.Check, which has no exchange to answer on.
func (f *provFrame) answer(err error, policy string) {
	if f.guard != nil {
		f.guard.err, f.guard.policy = err, policy
		return
	}
	f.a.answerError(f.ex, err)
}

// lazyCont drives on-demand evaluation of lazy Providers for the alternatives of an AnyOf (or for
// a post-policy Opt Input field) without allocating closures: it lives on the caller's stack.
type lazyCont struct {
	need []int
	idx  int
	next int       // step index to resume once the request is let through
	won  bool      // the route's next step ran
	any  *anyOfRun // nil when materializing a post-policy Opt Input field
}

// evalLazy evaluates the remaining lazy Providers in lc.need, holding each succeeded value on its
// Provider's stack frame while it checks the AnyOf alternative being tried and goes on to lc.next
// when that allows. An alternative whose credential is absent passes to the next from here, inside
// the frames of the Providers it made, so one that a later alternative also needs, or the handler,
// is there already: a request runs each Provider at most once (ADR 0023).
func (f *provFrame) evalLazy(lc *lazyCont) {
	for {
		for lc.idx < len(lc.need) {
			s := lc.need[lc.idx]
			lc.idx++
			if f.done&(1<<s) != 0 {
				continue
			}
			f.steps[s].node.(lazyProvider).evalLazy(f, s, lc)
			return
		}
		if lc.any == nil {
			break
		}
		err := lc.any.check(f)
		if err == nil {
			break
		}
		if !lc.any.pass(f, err) {
			return
		}
		lc.need, lc.idx = lc.any.st.alts[lc.any.i].need, 0
	}
	lc.won = true
	f.runFrom(lc.next)
}

// runFrom runs the route's steps from k iteratively for value-less policies, recursing only when
// a Provider or a winning AnyOf alternative must hold a typed value on its stack frame.
func (f *provFrame) runFrom(k int) {
	for ; k < len(f.steps); k++ {
		st := &f.steps[k]
		if st.lazy {
			continue
		}
		if len(st.need) > 0 {
			for _, s := range st.need {
				if f.done&(1<<s) == 0 {
					lc := lazyCont{need: st.need, next: k}
					f.evalLazy(noescape(&lc))
					return
				}
			}
		}
		if r, ok := st.node.(policyRunner); ok {
			if err := r.check(f, st); err != nil {
				if err != errAnswered {
					f.req.AddLogAttrs(slog.String("policy", st.label))
					f.answer(err, st.label)
				}
				return
			}
			continue
		}
		st.node.run(f, k)
		return
	}
	// Materialize any lazy Provider that an Opt Input field also consumes if no AnyOf evaluated it.
	for i := range f.steps {
		if f.steps[i].lazy && len(f.steps[i].into) > 0 && f.done&(1<<i) == 0 {
			lc := lazyCont{need: f.steps[i].need, next: len(f.steps)}
			f.evalLazy(noescape(&lc))
			return
		}
	}
	if f.in != nil {
		for i := range f.steps {
			if slot := f.slots[i]; slot != nil {
				for _, in := range f.steps[i].into {
					in.set(unsafe.Add(f.in, in.off), slot)
				}
			}
		}
	}
	f.tail.afterProviders(f)
}

// provTail is the rest of the route after its Providers: decode the Input, call the handler.
type provTail interface{ afterProviders(f *provFrame) }

// provNode runs step k of f, then everything after it.
type provNode interface{ run(f *provFrame, k int) }

// lazyProvider is implemented by *provider[T, D] to evaluate a lazy step on demand.
type lazyProvider interface {
	evalLazy(f *provFrame, k int, lc *lazyCont)
}

type provider[T, D any] struct {
	fn func(context.Context, D) (T, error)
}

func (p *provider[T, D]) run(f *provFrame, k int) {
	st := &f.steps[k]
	// The dependencies are filled through dp and read back through it: the compiler cannot tell
	// that d changed behind that pointer, and the race detector's build then passed the zero value.
	var d D
	dp := noescapeP(unsafe.Pointer(&d))
	if (st.path != nil || st.header != nil || st.cookie != nil || st.query != nil) && !decodeProviderSections(f, st, dp) {
		return
	}
	var v T
	err := f.fillDeps(st, dp)
	if err == nil {
		v, err = p.fn(f.ctx, *(*D)(dp))
		if err != nil && st.cred != nil {
			err = st.cred.invalidated(f.a, err)
		}
	}
	f.done |= 1 << k
	if err != nil {
		// A step nothing hard needs keeps its failure for its consumers, unless an Input field
		// Opt of it is there to read it and the error says more than "absent".
		if !st.soft || (len(st.into) > 0 && !errors.Is(err, ErrNoCredential)) {
			f.answer(err, "")
			return
		}
		f.fail[k] = err
		f.runFrom(k + 1)
		f.fail[k] = nil
		return
	}
	slot := noescapeP(unsafe.Pointer(&v))
	f.slots[k] = slot
	f.runFrom(k + 1)
	if st.after != nil {
		f.runAfter(st, slot)
	}
	f.slots[k] = nil
}

func (p *provider[T, D]) evalLazy(f *provFrame, k int, lc *lazyCont) {
	st := &f.steps[k]
	var d D
	dp := noescapeP(unsafe.Pointer(&d))
	if (st.path != nil || st.header != nil || st.cookie != nil || st.query != nil) && !decodeProviderSections(f, st, dp) {
		return
	}
	var v T
	err := f.fillDeps(st, dp)
	if err == nil {
		v, err = p.fn(f.ctx, *(*D)(dp))
		if err != nil && st.cred != nil {
			err = st.cred.invalidated(f.a, err)
		}
	}
	f.done |= 1 << k
	if err != nil {
		if lc.any == nil && !errors.Is(err, ErrNoCredential) {
			f.answer(err, "")
			return
		}
		f.fail[k] = err
		f.evalLazy(lc)
		return
	}
	slot := noescapeP(unsafe.Pointer(&v))
	f.slots[k] = slot
	f.evalLazy(lc)
	if lc.won && st.after != nil {
		f.runAfter(st, slot)
	}
	f.slots[k] = nil
}

// runAfter runs the After of a Provider whose value the handler may have changed (a session that
// was Set or Cleared), once the handler has returned and before the answer leaves: it asks for the
// Set-Cookie value to be added to the answer, and turns a failure (the session store is down) into
// a 500 that names the Provider's owner. An answer that is an error is left as it is, and the
// value is not kept.
func (f *provFrame) runAfter(st *provStep, slot unsafe.Pointer) {
	if _, probed := f.tail.(probeTail); probed || f.ex.Pending().Status() >= 400 {
		return
	}
	ctx := f.ctx
	if f.ex.Pending().Status() == 101 {
		ctx = contract.WithCookieLost(ctx) // a WebSocket's handshake cannot carry a cookie
	}
	cookie, sent, err := st.after(ctx, slot)
	if se, ok := err.(*StatusError); ok && se.Status < 500 {
		f.a.answerError(f.ex, se) // a change refused for what the client did: the session ended in flight
		return
	}
	if err != nil {
		f.a.log.Error("bites: "+st.owner+" failed after the handler", "err", err, "owner", st.owner, "method", string(f.ex.Head().Method), "path", string(f.ex.Head().Path))
		problem(f.ex, 500, st.owner+" failed after the handler, so the answer was not sent; the cause is in the server log")
		return
	}
	if cookie != "" {
		name, _, _ := strings.Cut(cookie, "=")
		f.ex.SetLateCookie(name, cookie, sent)
	}
}

// checkProvideOrder refuses a route whose policy reads a type that a Router's Provide replaced
// after the policy's Router was made (ADR 0102): the replacement would change who the policy lets
// in, and a Router "can be closed further, never opened". The types a policy reads are its
// dependencies and, through the Providers the route resolves, theirs. A Provide called before the
// Require that gave the policy is the one way to give a policy a different value of a type.
func (c *compiler) checkProvideOrder() error {
	for _, p := range c.cfg.policies {
		if p.seq == 0 {
			continue
		}
		reach := map[reflect.Type]bool{}
		var walk func(deps []depField)
		walk = func(deps []depField) {
			for _, d := range deps {
				if d.req || d.cred != nil || d.t == nil || reach[d.t] {
					continue
				}
				reach[d.t] = true
				if pr := c.providerOf(d.t); pr != nil {
					walk(pr.deps)
				}
			}
		}
		for _, leaf := range p.def.leaves() {
			walk(leaf.deps)
		}
		for _, e := range c.cfg.provs {
			if e.replaced && e.def.seq > p.seq && reach[e.def.t] {
				return refusalf("%s reads %s, and a Provide at %s replaces it for this route after the policy's Router was made: that would change who the policy lets in, and a Router can be closed further, never opened; to give a policy a different %s, call Provide on the Router before Require", p.def.verb(), typeLabel(e.def.t), e.def.where, typeLabel(e.def.t))
			}
		}
	}
	return nil
}
