package vet

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

// returns checks the values handler-shaped functions, those whose first parameter is a
// context.Context and whose results are a value and an error, return with a nil error.
func (a *analysis) returns() {
	for _, p := range a.pkgs {
		for _, f := range p.files {
			ast.Inspect(f, func(n ast.Node) bool {
				var sig *types.Signature
				var body *ast.BlockStmt
				switch n := n.(type) {
				case *ast.FuncDecl:
					if o, ok := p.info.Defs[n.Name].(*types.Func); ok {
						sig, body = o.Signature(), n.Body
					}
				case *ast.FuncLit:
					sig, _ = p.info.TypeOf(n).(*types.Signature)
					body = n.Body
				}
				if body != nil && handlerShaped(sig) {
					a.returnsOf(p, sig.Results().At(0).Type(), body)
				}
				return true
			})
		}
	}
}

func handlerShaped(sig *types.Signature) bool {
	if sig == nil || sig.Params().Len() == 0 || sig.Results().Len() != 2 {
		return false
	}
	return sig.Params().At(0).Type().String() == "context.Context" &&
		types.Identical(sig.Results().At(1).Type(), types.Universe.Lookup("error").Type())
}

func isOneOfName(name string) bool { return strings.HasPrefix(name, "OneOf") }

func (a *analysis) returnsOf(p *pkg, result types.Type, body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false // checked on its own
		case *ast.ReturnStmt:
			if len(n.Results) != 2 {
				return true
			}
			if tv := p.info.Types[n.Results[1]]; !tv.IsNil() {
				return true
			}
			a.value(p, n.Results[0], result, 0)
		}
		return true
	})
}

// value checks one value returned with a nil error: e itself, the variable it names, or the
// variant it is given to a OneOf as.
func (a *analysis) value(p *pkg, e ast.Expr, want types.Type, depth int) {
	e = ast.Unparen(e)
	if depth > 4 {
		return
	}
	switch x := e.(type) {
	case *ast.CompositeLit:
		a.literal(p, x, p.info.TypeOf(x), x.Pos(), nil)
	case *ast.Ident:
		obj, _ := p.info.Uses[x].(*types.Var)
		if obj == nil || a.written[obj] || obj.Parent() == obj.Pkg().Scope() {
			return
		}
		if in, ok := a.inits[obj]; ok {
			if lit, ok := ast.Unparen(in.expr).(*ast.CompositeLit); ok {
				a.literal(in.p, lit, in.p.info.TypeOf(lit), x.Pos(), obj)
			}
			return
		}
		if isOneOfName(bitesNamed(obj.Type())) && a.declaredZero(p, obj) {
			a.oneOfZero(x.Pos(), obj.Type(), "the variable "+obj.Name()+" is never given a variant")
		}
	case *ast.CallExpr:
		// DocAnswer{}.B(bites.Bytes{}): the variant is returned as if it were the answer.
		fn, _ := a.callee(p, x)
		if fn == nil || !isBites(fn.Pkg()) || fn.Signature().Recv() == nil || len(x.Args) != 1 {
			return
		}
		if n, ok := types.Unalias(fn.Signature().Recv().Type()).(*types.Named); ok && isOneOfName(n.Obj().Name()) {
			a.value(p, x.Args[0], p.info.TypeOf(x.Args[0]), depth+1)
		}
	}
}

// declaredZero reports whether obj is a local declared with var and no value.
func (a *analysis) declaredZero(p *pkg, obj *types.Var) bool {
	zero := false
	for _, f := range p.files {
		ast.Inspect(f, func(n ast.Node) bool {
			vs, ok := n.(*ast.ValueSpec)
			if !ok || len(vs.Values) != 0 {
				return true
			}
			for _, id := range vs.Names {
				zero = zero || p.info.Defs[id] == obj
			}
			return true
		})
	}
	return zero
}

func (a *analysis) oneOfZero(pos token.Pos, t types.Type, why string) {
	name := typeName(t)
	a.report(pos, CheckOneOfZero, "a %s is returned with a nil error but %s, which is a 500 at run time: choose one with the method of its letter, as in %s{}.A(v), or return an error", name, why, name)
}

// literal checks a composite literal of a OneOf, File or Bytes returned with a nil error. v is
// the variable it was bound to, when it was.
func (a *analysis) literal(p *pkg, lit *ast.CompositeLit, t types.Type, at token.Pos, v *types.Var) {
	switch name := bitesNamed(t); {
	case isOneOfName(name):
		if len(lit.Elts) == 0 {
			a.oneOfZero(at, t, "no variant is chosen")
		}
	case name == "File":
		a.report(at, CheckContentType, "a bites.File literal is returned with a nil error, but only bites.FileRoot, FileFS, FileOpen and FileBytes say which file: without one it is a 500; make it with a constructor, then set ContentType, Attachment, Header and Cookies")
	case name == "Bytes":
		missing := true
		for _, el := range lit.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				return // unkeyed: ContentType is the first element
			}
			if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "ContentType" {
				s, constant := constString(p, kv.Value)
				missing = constant && s == ""
			}
		}
		if missing {
			a.report(at, CheckContentType, "a bites.Bytes is returned with a nil error and no ContentType, which is a 500 at run time: set ContentType to the media type of Body, such as \"image/png\"")
		}
	}
}
