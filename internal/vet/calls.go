package vet

import "go/ast"

// callsCheck reports calls that compile and then answer wrong at run time:
//   - context.Cause, which cannot see bites.ErrClientGone and returns context.Canceled instead of bites.Cause;
//   - bites.Invalid outside a Validate method, where the Input is a value copy so the pointer points into nothing and becomes a 500.
func (a *analysis) callsCheck() {
	for _, p := range a.pkgs {
		for _, f := range p.files {
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				inValidate := fn.Recv != nil && fn.Name.Name == "Validate"
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					c, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					callee, _ := a.callee(p, c)
					if callee == nil || callee.Pkg() == nil {
						return true
					}
					switch {
					case callee.Pkg().Path() == "context" && callee.Name() == "Cause":
						a.report(c.Pos(), CheckContextCause, "context.Cause cannot see bites.ErrClientGone and returns context.Canceled for a client that left: call bites.Cause(ctx) instead")
					case isBites(callee.Pkg()) && callee.Name() == "Invalid" && !inValidate:
						a.report(c.Pos(), CheckInvalidOutsideValidate, "bites.Invalid is for a Validate method, where the pointer is into the Input; here the Input is a copy and the request is a 500: name the field with bites.InvalidAt(\"body.field\", ...) instead")
					}
					return true
				})
			}
		}
	}
}
