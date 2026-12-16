package vet

import (
	"go/ast"
	"go/types"
	"net/http"
	"slices"
	"strconv"
)

// constructors are the functions of bites that make an error of a status.
var constructors = map[string]int{
	"BadRequest": 400, "Unauthorized": 401, "Forbidden": 403, "NotFound": 404, "MethodNotAllowed": 405,
	"RequestTimeout": 408, "Conflict": 409, "Gone": 410, "PreconditionFailed": 412, "PayloadTooLarge": 413,
	"UnsupportedMediaType": 415, "UnprocessableEntity": 422, "PreconditionRequired": 428,
	"TooManyRequests": 429, "InternalServerError": 500, "NotImplemented": 501, "BadGateway": 502,
	"ServiceUnavailable": 503, "GatewayTimeout": 504, "NewError": 0,
}

// documented are the statuses a route's document lists without the route saying so, as far as the
// source can tell (ADR 0069). The framework answers 400, 401 and 500 itself (a 500 is never
// listed); every typed route has a 503 from Limits.HandlerTimeout; a body brings 413 and 415, a
// policy 403, a File 412 and 416, and a middleware that may declare answers hides 403, 409, 422
// and 429.
func (a *analysis) documented(in *input, r router, out types.Type, mwStatuses []int, unknownMW bool) map[int]bool {
	set := map[int]bool{400: true, 401: true, 500: true, 503: true}
	if in.body != nil || in.form != nil {
		set[413], set[415] = true, true
	}
	if r.policy {
		set[403] = true
	}
	if answersFile(out) {
		set[412], set[416] = true, true
	}
	for st := range a.mwKnown {
		set[st] = true
	}
	for _, st := range mwStatuses {
		set[st] = true
	}
	if unknownMW || a.unknownMW {
		set[403], set[409], set[422], set[429] = true, true, true, true
	}
	return set
}

func answersFile(t types.Type) bool {
	if t == nil {
		return false
	}
	name := bitesNamed(t)
	if name == "File" {
		return true
	}
	if n, ok := types.Unalias(t).(*types.Named); ok && isOneOfName(name) {
		for i := range n.TypeArgs().Len() {
			if answersFile(n.TypeArgs().At(i)) {
				return true
			}
		}
	}
	return types.IsInterface(t)
}

// stated is what the options of a route say about its document.
type stated struct {
	statuses   []int
	mwStatuses []int // statuses known first-party middleware of the route answer
	unknownMW  bool  // an unrecognized middleware of the route may declare answers
	unknown    bool  // an option could not be read, so the statuses are unknown
	hidden     bool  // the route is Undocumented
}

// options reads the RouteOptions e of a route into s.
func (a *analysis) options(p *pkg, e ast.Expr, s *stated, depth int) {
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		fn, _ := a.callee(p, x)
		if fn == nil || !isBites(fn.Pkg()) || fn.Signature().Recv() != nil {
			s.unknown = true
			return
		}
		switch fn.Name() {
		case "ErrorStatuses":
			if x.Ellipsis.IsValid() {
				s.unknown = true
				return
			}
			for _, arg := range x.Args {
				n, ok := constInt(p, arg)
				if !ok {
					s.unknown = true
					return
				}
				s.statuses = append(s.statuses, n)
			}
		case "ErrorStatus":
			if len(x.Args) == 1 {
				if n, ok := constInt(p, x.Args[0]); ok {
					s.statuses = append(s.statuses, n)
					return
				}
			}
			s.unknown = true
		case "Use":
			if x.Ellipsis.IsValid() {
				s.unknownMW = true
			}
			for _, arg := range x.Args {
				sts, unk := a.mwStatuses(p, arg, 0)
				if unk {
					s.unknownMW = true
				}
				s.mwStatuses = append(s.mwStatuses, sts...)
			}
		case "UseEach":
			s.unknownMW = true
		case "Undocumented":
			s.hidden = true
		}
	case *ast.Ident:
		obj, _ := p.info.Uses[x].(*types.Var)
		if in, ok := a.inits[obj]; ok && !a.written[obj] && depth < 8 {
			a.options(in.p, in.expr, s, depth+1)
			return
		}
		s.unknown = true
	case *ast.CompositeLit:
		for _, el := range x.Elts {
			a.options(p, el, s, depth+1)
		}
	default:
		s.unknown = true
	}
}

// errorStatus reports each error status the handler returns that the route's API document does
// not list (ADR 0069), which the app would otherwise only warn of when it is first returned.
func (a *analysis) errorStatus(c *ast.CallExpr, p *pkg, method, pattern string, r router, h handler, in *input, sig *types.Signature, opts []ast.Expr) {
	if h.body == nil || !documentedMethods[method] {
		return
	}
	var s stated
	for _, o := range opts {
		a.options(p, o, &s, 0)
	}
	if s.unknown || s.hidden {
		return
	}
	var out types.Type
	if sig.Results().Len() == 2 {
		out = sig.Results().At(0).Type()
	}
	known := a.documented(in, r, out, s.mwStatuses, s.unknownMW)
	reported := map[int]bool{}
	ast.Inspect(h.body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false // a closure's returns are not the handler's
		case *ast.ReturnStmt:
			if len(n.Results) == 0 {
				return true
			}
			err := n.Results[len(n.Results)-1]
			for _, st := range a.statusOf(h.p, err, nil, 0) {
				if known[st.status] || slices.Contains(s.statuses, st.status) || reported[st.status] {
					continue
				}
				reported[st.status] = true
				a.report(err.Pos(), CheckErrorStatus, "%s returns %s (%d %s), but the route %s %q does not state that status, so the API document and the clients generated from it lack it: add bites.ErrorStatuses(%s) to the route, or bites.ErrorStatus[T](%s) when the error has members",
					h.name, st.what, st.status, http.StatusText(st.status), method, pattern, strconv.Itoa(st.status), strconv.Itoa(st.status))
			}
		}
		return true
	})
}

var documentedMethods = map[string]bool{"GET": true, "PUT": true, "POST": true, "DELETE": true, "OPTIONS": true, "HEAD": true, "PATCH": true, "TRACE": true}

var errorInterface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

type returned struct {
	status int
	what   string
}

// intVal is the constant integer e evaluates to, reading constant arguments bound in env.
func (a *analysis) intVal(p *pkg, e ast.Expr, env map[*types.Var]int) (int, bool) {
	if n, ok := constInt(p, e); ok {
		return n, true
	}
	if id, ok := ast.Unparen(e).(*ast.Ident); ok {
		if obj, ok := p.info.Uses[id].(*types.Var); ok {
			if n, ok := env[obj]; ok {
				return n, true
			}
		}
	}
	return 0, false
}

// statusOf is the statuses the error expression e is known to carry.
func (a *analysis) statusOf(p *pkg, e ast.Expr, env map[*types.Var]int, depth int) []returned {
	if depth > 8 {
		return nil
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		fn, _ := a.callee(p, x)
		if fn == nil {
			return nil
		}
		if isBites(fn.Pkg()) && fn.Signature().Recv() == nil {
			status, ok := constructors[fn.Name()]
			if !ok {
				return nil
			}
			if fn.Name() == "NewError" {
				if len(x.Args) == 0 {
					return nil
				}
				if status, ok = a.intVal(p, x.Args[0], env); !ok || status < 400 || status > 599 {
					return nil
				}
			}
			return []returned{{status, "bites." + fn.Name()}}
		}
		if isBites(fn.Pkg()) && fn.Signature().Recv() != nil && isNamed(fn.Signature().Recv().Type(), "StatusError") {
			if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
				return a.statusOf(p, sel.X, env, depth+1)
			}
			if ix, ok := ast.Unparen(x.Fun).(*ast.IndexExpr); ok {
				if sel, ok := ix.X.(*ast.SelectorExpr); ok {
					return a.statusOf(p, sel.X, env, depth+1)
				}
			}
			return nil
		}
		// fmt.Errorf("...: %w", bites.NotFound(...)) carries the status through.
		if fn.Pkg() != nil && fn.Pkg().Path() == "fmt" && fn.Name() == "Errorf" {
			var out []returned
			for _, arg := range x.Args {
				out = append(out, a.statusOf(p, arg, env, depth+1)...)
			}
			return out
		}
		// A helper declared in the analyzed packages whose error returns all yield one constant
		// status for this call's constant arguments (e.g. problem(409, ...) or gone()).
		if f, ok := a.funcs[fn.FullName()]; ok {
			return a.helperStatus(p, x, fn, f, env, depth)
		}
	case *ast.Ident, *ast.SelectorExpr:
		// A package-level error such as var errGone = bites.Gone("...").
		id := funcIdent(x)
		if id == nil {
			return nil
		}
		obj, _ := p.info.Uses[id].(*types.Var)
		if obj == nil || obj.Parent() != obj.Pkg().Scope() || a.written[obj] {
			return nil
		}
		if in, ok := a.inits[obj]; ok {
			return a.statusOf(in.p, in.expr, nil, depth+1)
		}
	}
	return nil
}

// helperStatus follows a call to f when every non-nil error return in f produces the same single
// constant status under the call's constant integer arguments. A helper that branches across
// different statuses or returns an unknown error is skipped so a route never gets a false finding.
func (a *analysis) helperStatus(p *pkg, x *ast.CallExpr, fn *types.Func, f funcBody, env map[*types.Var]int, depth int) []returned {
	sig := fn.Signature()
	if sig.Results().Len() == 0 || !types.Implements(sig.Results().At(sig.Results().Len()-1).Type(), errorInterface) {
		return nil
	}
	subEnv := a.bindInts(p, x, sig, f, env)
	var found returned
	var hasFound, ambiguous bool
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if ambiguous {
			return false
		}
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(n.Results) == 0 {
				ambiguous = true
				return false
			}
			ret := n.Results[len(n.Results)-1]
			if f.p.info.Types[ret].IsNil() {
				return true
			}
			sts := a.statusOf(f.p, ret, subEnv, depth+1)
			if len(sts) != 1 {
				ambiguous = true
				return false
			}
			if !hasFound {
				found, hasFound = sts[0], true
			} else if sts[0].status != found.status {
				ambiguous = true
				return false
			}
		}
		return true
	})
	if !hasFound || ambiguous {
		return nil
	}
	return []returned{found}
}

// bindInts binds each non-variadic integer parameter of f that is never reassigned to the constant
// integer passed at the call site x.
func (a *analysis) bindInts(p *pkg, x *ast.CallExpr, sig *types.Signature, f funcBody, env map[*types.Var]int) map[*types.Var]int {
	if f.decl.Type.Params == nil || len(x.Args) == 0 {
		return nil
	}
	if len(x.Args) == 1 {
		if _, tuple := p.info.TypeOf(x.Args[0]).(*types.Tuple); tuple {
			return nil
		}
	}
	var params []*types.Var
	for _, field := range f.decl.Type.Params.List {
		if len(field.Names) == 0 {
			params = append(params, nil)
			continue
		}
		for _, name := range field.Names {
			v, _ := f.p.info.Defs[name].(*types.Var)
			params = append(params, v)
		}
	}
	limit := len(params)
	if sig.Variadic() && limit > 0 {
		limit--
	}
	if limit > len(x.Args) {
		limit = len(x.Args)
	}
	var out map[*types.Var]int
	for i := range limit {
		v := params[i]
		if v == nil || a.written[v] {
			continue
		}
		if n, ok := a.intVal(p, x.Args[i], env); ok {
			if out == nil {
				out = map[*types.Var]int{}
			}
			out[v] = n
		}
	}
	return out
}
