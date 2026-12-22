package vet

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

// callsCheck reports calls that compile and then answer wrong at run time:
//   - bites.Invalid in a function no Validate method reaches, where the Input is a value copy so the pointer points into nothing and becomes a 500;
//   - context.Cause inside HTTP handlers, middleware, providers, policies and their callees, which cannot see bites.ErrClientGone and returns context.Canceled instead of bites.Cause.
func (a *analysis) callsCheck() {
	validated := a.validated()
	for _, p := range a.pkgs {
		for _, f := range p.files {
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					c, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					callee, _ := a.callee(p, c)
					if callee == nil || callee.Pkg() == nil {
						return true
					}
					if isBites(callee.Pkg()) && callee.Name() == "Invalid" && !validated[fn] {
						a.report(c.Pos(), CheckInvalidOutsideValidate, "bites.Invalid is for a Validate method and the functions it gives the Input, where the pointer is into the Input; here the Input is a copy and the request is a 500: name the field with bites.InvalidAt(\"body.field\", ...) instead")
					}
					return true
				})
			}
		}
	}
	a.contextCauseCheck()
}

// validated returns the declarations bites.Invalid may be called in: each Validate method, and
// each function one reaches by giving it the Input or a pointer into it. What the source does
// not show is taken to be reached, since a finding must be certain: a call through an interface
// reaches every method of its name, and a call of a func value every function used as a value.
func (a *analysis) validated() map[*ast.FuncDecl]bool {
	reached := map[*ast.FuncDecl]bool{}
	var queue []funcBody
	enqueue := func(f funcBody) {
		if f.decl != nil && !reached[f.decl] {
			reached[f.decl] = true
			queue = append(queue, f)
		}
	}
	enqueueFunc := func(fn *types.Func) { enqueue(a.funcs[fn.Origin().FullName()]) }
	enqueueMethods := func(name string) {
		for _, f := range a.funcs {
			if f.decl.Recv != nil && f.decl.Name.Name == name {
				enqueue(f)
			}
		}
	}
	for _, f := range a.funcs {
		if f.decl.Recv != nil && f.decl.Name.Name == "Validate" {
			enqueue(f)
		}
	}
	dynamic := false
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		p := cur.p
		// held are the variables that are, or point into, the Input.
		held := map[types.Object]bool{}
		for _, fields := range []*ast.FieldList{cur.decl.Recv, cur.decl.Type.Params} {
			if fields == nil {
				continue
			}
			for _, field := range fields.List {
				for _, id := range field.Names {
					held[p.info.Defs[id]] = true
				}
			}
		}
		mentions := func(e ast.Expr) bool {
			found := false
			ast.Inspect(e, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && held[p.info.Uses[id]] {
					found = true
				}
				return !found
			})
			return found
		}
		hold := func(e ast.Expr) {
			if id, ok := e.(*ast.Ident); ok {
				if o := p.info.ObjectOf(id); o != nil {
					held[o] = true
				}
			}
		}
		// into reports whether e can carry a pointer into the Input: a number or a string that
		// came from it is a copy.
		into := func(e ast.Expr) bool {
			t := p.info.TypeOf(e)
			if t == nil || !mentions(e) {
				return false
			}
			_, basic := t.Underlying().(*types.Basic)
			return !basic
		}
		called := map[*ast.Ident]bool{}
		ast.Inspect(cur.decl.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if slices.ContainsFunc(n.Rhs, mentions) {
					for _, l := range n.Lhs {
						hold(l)
					}
				}
			case *ast.ValueSpec:
				if slices.ContainsFunc(n.Values, mentions) {
					for _, id := range n.Names {
						hold(id)
					}
				}
			case *ast.RangeStmt:
				if mentions(n.X) {
					hold(n.Key)
					hold(n.Value)
				}
			case *ast.CallExpr:
				callee, id := a.callee(p, n)
				given := slices.ContainsFunc(n.Args, into)
				if callee != nil {
					called[id] = true
					recv := callee.Signature().Recv()
					if sel, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr); ok && recv != nil {
						_, ptr := recv.Type().(*types.Pointer)
						given = given || into(sel.X) || ptr && mentions(sel.X)
					}
					switch {
					case !given:
					case recv != nil && types.IsInterface(recv.Type()):
						enqueueMethods(callee.Name())
					default:
						enqueueFunc(callee)
					}
				} else if tv := p.info.Types[n.Fun]; given && !tv.IsType() && !tv.IsBuiltin() {
					dynamic = true
					ast.Inspect(n.Fun, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok {
							if fn, ok := p.info.Uses[id].(*types.Func); ok {
								enqueueFunc(fn)
							}
						}
						return true
					})
				}
			case *ast.Ident:
				// A function named but not called may be handed the Input by whoever takes it.
				if fn, ok := p.info.Uses[n].(*types.Func); ok && !called[n] {
					enqueueFunc(fn)
				}
			}
			return true
		})
		if dynamic && len(queue) == 0 {
			for name := range a.asValue {
				enqueue(a.funcs[name])
			}
		}
	}
	return reached
}

type httpEntry struct {
	p    *pkg
	body ast.Node
}

// contextCauseCheck reports context.Cause calls reachable from HTTP handlers, middleware, providers
// and policies in packages that import bites, skipping non-HTTP packages, background job handlers
// and checks against pg/jobs.ErrStopping or sqlite/jobs.ErrStopping.
func (a *analysis) contextCauseCheck() {
	var queue []httpEntry
	seenFunc := map[string]bool{}
	seenNode := map[ast.Node]bool{}

	enqueueNode := func(p *pkg, body ast.Node) {
		if body == nil || !importsCore(p) || seenNode[body] {
			return
		}
		seenNode[body] = true
		queue = append(queue, httpEntry{p: p, body: body})
	}
	enqueueFunc := func(fn *types.Func) {
		if fn == nil {
			return
		}
		name := fn.Origin().FullName()
		if seenFunc[name] {
			return
		}
		fb, ok := a.funcs[name]
		if !ok || !importsCore(fb.p) {
			return
		}
		seenFunc[name] = true
		enqueueNode(fb.p, fb.decl.Body)
	}
	enqueueExpr := func(p *pkg, e ast.Expr) {
		e = ast.Unparen(e)
		// Unwrap type conversions such as bites.MiddlewareFunc(fn).
		if call, ok := e.(*ast.CallExpr); ok && len(call.Args) == 1 {
			if tv, ok := p.info.Types[call.Fun]; ok && tv.IsType() {
				e = ast.Unparen(call.Args[0])
			}
		}
		if lit, ok := e.(*ast.FuncLit); ok {
			enqueueNode(p, lit.Body)
			return
		}
		if id := funcIdent(e); id != nil {
			if fn, ok := p.info.Uses[id].(*types.Func); ok {
				enqueueFunc(fn)
				return
			}
		}
		// Middleware values implementing bites.Middleware: enqueue their Serve method if declared here.
		if t := p.info.TypeOf(e); t != nil {
			if obj, _, _ := types.LookupFieldOrMethod(t, true, p.types, "Serve"); obj != nil {
				if fn, ok := obj.(*types.Func); ok {
					enqueueFunc(fn)
				}
			}
		}
		// Middleware or policy constructors called inline: e.g. app.Use(myMiddleware()).
		if call, ok := e.(*ast.CallExpr); ok {
			if fn, _ := a.callee(p, call); fn != nil {
				enqueueFunc(fn)
			}
		}
	}

	// Collect HTTP roots from registrations and bites-typed middleware/handler functions.
	for _, p := range a.pkgs {
		if !importsCore(p) {
			continue
		}
		for _, f := range p.files {
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncDecl:
					if n.Body == nil {
						return true
					}
					if fn, ok := p.info.Defs[n.Name].(*types.Func); ok && isBitesHTTPFunc(fn) {
						enqueueFunc(fn)
					}
				case *ast.CallExpr:
					a.collectHTTPRootCall(p, n, enqueueExpr)
				}
				return true
			})
		}
	}

	// Walk reachable HTTP bodies and their callees in packages importing bites.
	reported := map[token.Pos]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		var parents []ast.Node
		ast.Inspect(cur.body, func(n ast.Node) bool {
			if n == nil {
				parents = parents[:len(parents)-1]
				return false
			}
			parents = append(parents, n)
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			callee, _ := a.callee(cur.p, c)
			if callee == nil || callee.Pkg() == nil {
				return true
			}
			if callee.Pkg().Path() == "context" && callee.Name() == "Cause" {
				if !isJobsStoppingCause(cur.p, c, parents) && !reported[c.Pos()] {
					reported[c.Pos()] = true
					a.report(c.Pos(), CheckContextCause, "context.Cause cannot see bites.ErrClientGone and returns context.Canceled for a client that left: call bites.Cause(ctx) instead")
				}
				return true
			}
			// Follow callees declared in checked packages that import bites.
			enqueueFunc(callee)
			return true
		})
	}
}

func (a *analysis) collectHTTPRootCall(p *pkg, c *ast.CallExpr, enqueue func(*pkg, ast.Expr)) {
	fn, _ := a.callee(p, c)
	if fn == nil || !isBites(fn.Pkg()) {
		return
	}
	recv := fn.Signature().Recv()
	if recv == nil {
		switch fn.Name() {
		case "Allow":
			if len(c.Args) >= 1 {
				enqueue(p, c.Args[0])
			}
		case "Use":
			for _, arg := range c.Args {
				enqueue(p, arg)
			}
		case "UseEach":
			if len(c.Args) >= 1 {
				enqueue(p, c.Args[0])
			}
		}
		return
	}
	switch {
	case isNamed(recv.Type(), "Router"):
		if _, isRoute := routeMethods[fn.Name()]; isRoute {
			argIdx := 1
			if fn.Name() == "Handle" {
				argIdx = 2
			}
			if len(c.Args) > argIdx {
				enqueue(p, c.Args[argIdx])
			}
			return
		}
		switch fn.Name() {
		case "Provide", "UseEach":
			if len(c.Args) >= 1 {
				enqueue(p, c.Args[0])
			}
		case "Use":
			for _, arg := range c.Args {
				enqueue(p, arg)
			}
		}
	case isNamed(recv.Type(), "App"):
		switch fn.Name() {
		case "Provide", "UseEach":
			if len(c.Args) >= 1 {
				enqueue(p, c.Args[0])
			}
		case "Use":
			for _, arg := range c.Args {
				enqueue(p, arg)
			}
		}
	}
}

// importsCore reports whether p is or imports root github.com/nevindra/bites.
func importsCore(p *pkg) bool {
	if p == nil || p.types == nil {
		return false
	}
	if p.types.Path() == core {
		return true
	}
	for _, imp := range p.types.Imports() {
		if imp.Path() == core {
			return true
		}
	}
	return false
}

// isBitesHTTPFunc reports whether fn's signature directly participates in bites HTTP middleware
// (takes or returns bites.Next, *bites.Request, bites.Middleware, or bites.MiddlewareFunc).
func isBitesHTTPFunc(fn *types.Func) bool {
	sig := fn.Signature()
	checkTuple := func(t *types.Tuple) bool {
		for i := range t.Len() {
			if isBitesMiddlewareType(t.At(i).Type()) {
				return true
			}
		}
		return false
	}
	return checkTuple(sig.Params()) || checkTuple(sig.Results())
}

func isBitesMiddlewareType(t types.Type) bool {
	return isNamed(t, "Next") || isNamed(t, "Request") || isNamed(t, "Middleware") || isNamed(t, "MiddlewareFunc")
}

// isJobsStoppingCause reports whether the context.Cause call c is compared against
// pg/jobs.ErrStopping or sqlite/jobs.ErrStopping (directly or via errors.Is).
func isJobsStoppingCause(p *pkg, c *ast.CallExpr, parents []ast.Node) bool {
	for i := len(parents) - 2; i >= 0; i-- {
		switch par := parents[i].(type) {
		case *ast.ParenExpr:
			continue
		case *ast.BinaryExpr:
			if par.Op == token.EQL || par.Op == token.NEQ {
				other := par.Y
				if containsNode(par.Y, c) {
					other = par.X
				}
				return isJobsErrStopping(p, other)
			}
			return false
		case *ast.CallExpr:
			if sel, ok := ast.Unparen(par.Fun).(*ast.SelectorExpr); ok {
				if fn, ok := p.info.Uses[sel.Sel].(*types.Func); ok && fn.Pkg() != nil && fn.Pkg().Path() == "errors" && fn.Name() == "Is" && len(par.Args) == 2 {
					return isJobsErrStopping(p, par.Args[1])
				}
			}
			return false
		default:
			return false
		}
	}
	return false
}

func containsNode(root, target ast.Node) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if n == target {
			found = true
			return false
		}
		return !found
	})
	return found
}

func isJobsErrStopping(p *pkg, e ast.Expr) bool {
	e = ast.Unparen(e)
	var id *ast.Ident
	switch x := e.(type) {
	case *ast.SelectorExpr:
		id = x.Sel
	case *ast.Ident:
		id = x
	default:
		return false
	}
	obj := p.info.Uses[id]
	if obj == nil || obj.Pkg() == nil || obj.Name() != "ErrStopping" {
		return false
	}
	path := obj.Pkg().Path()
	return path == core+"/modules/pg/jobs" || path == core+"/modules/sqlite/jobs"
}
