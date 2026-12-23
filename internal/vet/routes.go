package vet

import (
	"go/ast"
	"go/types"
	"slices"
	"strings"
)

// routeMethods are the Router methods that add a typed route, with the HTTP method of each.
var routeMethods = map[string]string{
	"Get": "GET", "Post": "POST", "Put": "PUT", "Patch": "PATCH", "Delete": "DELETE",
	"Head": "HEAD", "Options": "OPTIONS", "WebSocket": "GET", "Handle": "",
}

// router is what is known of the Router a route is added to.
type router struct {
	prefixes []string // every prefix it may have, when known
	unknown  bool     // the prefix could not be resolved
	policy   bool     // it has, or may have, a policy, so the document lists a 403
}

var unknownRouter = router{unknown: true, policy: true}

// handler is a handler function as it was given to a route.
type handler struct {
	p    *pkg
	body *ast.BlockStmt // nil when the source was not read
	name string
}

// routes checks every route the packages add.
func (a *analysis) routes() {
	for _, p := range a.pkgs {
		for _, f := range p.files {
			ast.Inspect(f, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					a.route(p, c)
				}
				return true
			})
		}
	}
}

func (a *analysis) route(p *pkg, c *ast.CallExpr) {
	sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		if ix, isIx := ast.Unparen(c.Fun).(*ast.IndexListExpr); isIx {
			sel, ok = ix.X.(*ast.SelectorExpr)
		} else if ix, isIx := ast.Unparen(c.Fun).(*ast.IndexExpr); isIx {
			sel, ok = ix.X.(*ast.SelectorExpr)
		}
		if !ok {
			return
		}
	}
	fn, ok := p.info.Uses[sel.Sel].(*types.Func)
	if !ok || !isBites(fn.Pkg()) {
		return
	}
	recv := fn.Signature().Recv()
	if recv == nil || !isNamed(recv.Type(), "Router") {
		return
	}
	method, ok := routeMethods[fn.Name()]
	if !ok {
		return
	}
	args := c.Args
	if fn.Name() == "Handle" {
		if len(args) < 3 {
			return
		}
		if method, ok = constString(p, args[0]); !ok {
			return
		}
		args = args[1:]
	}
	if len(args) < 2 {
		return
	}
	pattern, ok := constString(p, args[0])
	if !ok {
		return
	}
	sig, ok := p.info.TypeOf(args[1]).Underlying().(*types.Signature)
	if !ok || sig.Params().Len() < 2 {
		return
	}
	a.checkRetiredInput(sig.Params().At(1).Type(), c.Pos())
	if fn.Name() == "WebSocket" {
		if sig.Params().Len() >= 3 {
			a.checkRetiredType(sig.Params().At(2).Type(), c.Pos(), false)
		}
		if sig.Results().Len() >= 1 {
			a.checkRetiredType(sig.Results().At(0).Type(), c.Pos(), false)
		}
	} else {
		if sig.Results().Len() >= 1 {
			a.checkRetiredType(sig.Results().At(0).Type(), c.Pos(), false)
		}
		for _, opt := range args[2:] {
			if oc, ok := ast.Unparen(opt).(*ast.CallExpr); ok {
				if ofn, oid := a.callee(p, oc); ofn != nil && isBites(ofn.Pkg()) && (ofn.Name() == "ErrorStatus" || ofn.Name() == "ErrorBody") {
					if oid != nil {
						if inst, ok := p.info.Instances[oid]; ok && inst.TypeArgs != nil && inst.TypeArgs.Len() >= 1 {
							a.checkRetiredType(inst.TypeArgs.At(0), opt.Pos(), false)
						}
					}
				}
			}
		}
	}
	in := a.input(sig.Params().At(1).Type())
	if in == nil {
		return
	}
	r := a.router(p, sel.X, 0)
	a.pathParams(args[0], method, pattern, r, in)
	h := a.handler(p, args[1])
	a.invalidAt(h, in)
	if fn.Name() != "WebSocket" || h.body != nil {
		a.errorStatus(c, p, method, pattern, r, h, in, sig, args[2:])
	}
}

// handler finds the source of the function given to a route.
func (a *analysis) handler(p *pkg, e ast.Expr) handler {
	if lit, ok := ast.Unparen(e).(*ast.FuncLit); ok {
		return handler{p, lit.Body, "the handler"}
	}
	id := funcIdent(e)
	if id == nil {
		return handler{}
	}
	fn, ok := p.info.Uses[id].(*types.Func)
	if !ok {
		return handler{}
	}
	f, ok := a.funcs[fn.Origin().FullName()]
	if !ok {
		return handler{}
	}
	return handler{f.p, f.decl.Body, fn.Name()}
}

// router resolves what is known of the Router expression e.
func (a *analysis) router(p *pkg, e ast.Expr, depth int) router {
	if depth > 8 {
		return unknownRouter
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		fn, _ := a.callee(p, x)
		if fn == nil || !isBites(fn.Pkg()) || fn.Signature().Recv() == nil {
			return unknownRouter
		}
		onApp := isNamed(fn.Signature().Recv().Type(), "App")
		sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
		if !ok {
			return unknownRouter
		}
		switch fn.Name() {
		case "Public":
			return router{prefixes: []string{""}}
		case "Require":
			if onApp {
				return router{prefixes: []string{""}, policy: true}
			}
			base := a.router(p, sel.X, depth+1)
			base.policy = true
			return base
		case "Group":
			base := a.router(p, sel.X, depth+1)
			if len(x.Args) != 1 {
				return unknownRouter
			}
			prefix, ok := constString(p, x.Args[0])
			if !ok || base.unknown {
				return router{unknown: true, policy: base.policy}
			}
			out := router{policy: base.policy}
			for _, b := range base.prefixes {
				out.prefixes = append(out.prefixes, b+prefix)
			}
			return out
		}
	case *ast.Ident:
		obj, _ := p.info.Uses[x].(*types.Var)
		if obj == nil || a.written[obj] {
			return unknownRouter
		}
		if in, ok := a.inits[obj]; ok {
			return a.router(in.p, in.expr, depth+1)
		}
		return a.routerParam(p, obj, depth)
	}
	return unknownRouter
}

// routerParam is what the callers of the function give for the Router parameter obj: the union of
// their prefixes, when every caller is in the packages and each is known.
func (a *analysis) routerParam(p *pkg, obj *types.Var, depth int) router {
	for name, f := range a.funcs {
		if f.p != p || obj.Pos() < f.decl.Pos() || obj.Pos() > f.decl.End() {
			continue
		}
		fn, _ := p.info.Defs[f.decl.Name].(*types.Func)
		if fn == nil || a.asValue[name] || len(a.calls[name]) == 0 {
			return unknownRouter
		}
		params := fn.Signature().Params()
		for i := range params.Len() {
			if params.At(i) != obj {
				continue
			}
			var out router
			for _, c := range a.calls[name] {
				if i >= len(c.expr.Args) {
					return unknownRouter
				}
				r := a.router(c.p, c.expr.Args[i], depth+1)
				out.policy = out.policy || r.policy
				out.unknown = out.unknown || r.unknown
				for _, pre := range r.prefixes {
					if !slices.Contains(out.prefixes, pre) {
						out.prefixes = append(out.prefixes, pre)
					}
				}
			}
			return out
		}
		return unknownRouter
	}
	return unknownRouter
}

// wildcards are the names of the {name} and {name...} of a pattern.
func wildcards(p string) []string {
	var out []string
	for {
		i := strings.IndexByte(p, '{')
		if i < 0 {
			return out
		}
		j := strings.IndexByte(p[i:], '}')
		if j < 0 {
			return out
		}
		name := p[i+1 : i+j]
		p = p[i+j+1:]
		if name != "$" {
			out = append(out, strings.TrimSuffix(name, "..."))
		}
	}
}

// pathParams holds the pattern to the Input's path fields both ways, as Registration does
// (ADR 0007): a {name} of the route's own pattern needs a field, and a field needs a {name} in the
// pattern or a prefix. A wildcard of a prefix needs no field.
func (a *analysis) pathParams(at ast.Expr, method, pattern string, r router, in *input) {
	own := wildcards(pattern)
	have := map[string]bool{}
	for _, f := range in.fields["path"] {
		have[f.name] = true
	}
	for _, name := range own {
		if !have[name] {
			a.report(at.Pos(), CheckPathParams, "%s %q: the pattern has {%s}, but %s has no field tagged path:%q: add one, as %s string `path:%q`",
				method, pattern, name, in.name, name, goName(name), name)
		}
	}
	if r.unknown {
		return // the prefix may hold the field's name
	}
	for _, prefix := range r.prefixes {
		all := append(wildcards(prefix), own...)
		for _, f := range in.fields["path"] {
			if !slices.Contains(all, f.name) {
				a.report(f.pos, CheckPathParams, "%s.%s is tagged path:%q, but the pattern %q of its route (%s) has no {%s}: add the wildcard to the pattern, or read the value from the query",
					in.name, f.goName, f.name, prefix+pattern, method, f.name)
			}
		}
	}
}

// goName is a Go field name for a wire name: room_id is RoomID.
func goName(wireName string) string {
	var b strings.Builder
	up := true
	for _, r := range wireName {
		if r == '_' || r == '-' || r == '.' {
			up = true
			continue
		}
		if up {
			b.WriteString(strings.ToUpper(string(r)))
			up = false
			continue
		}
		b.WriteRune(r)
	}
	s := b.String()
	if strings.HasSuffix(s, "Id") {
		s = strings.TrimSuffix(s, "Id") + "ID"
	}
	return s
}
