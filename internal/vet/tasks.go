package vet

import (
	"go/ast"
)

// droppedTasks reports a job.Task made and dropped, as a statement or into _: a Task runs only
// once app.Manage is given it (ADR 0079), and nothing at run time knows it was made.
func (a *analysis) droppedTasks() {
	for _, p := range a.pkgs {
		for _, f := range p.files {
			check := func(e ast.Expr) {
				call, ok := ast.Unparen(e).(*ast.CallExpr)
				if !ok {
					return
				}
				fn, _ := a.callee(p, call)
				if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != core+"/job" || fn.Signature().Recv() != nil {
					return
				}
				switch fn.Name() {
				case "Every", "Cron", "Worker":
					a.report(call.Pos(), CheckDroppedTask, "job.%s makes a Task and drops it, so it never runs: give it to app.Manage, as app.Manage(job.%[1]s(...))", fn.Name())
				}
			}
			blank := func(e ast.Expr) bool {
				id, ok := e.(*ast.Ident)
				return ok && id.Name == "_"
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.ExprStmt:
					check(n.X)
				case *ast.AssignStmt:
					if len(n.Lhs) == len(n.Rhs) {
						for i, l := range n.Lhs {
							if blank(l) {
								check(n.Rhs[i])
							}
						}
					}
				case *ast.ValueSpec:
					if len(n.Names) == len(n.Values) {
						for i, name := range n.Names {
							if blank(name) {
								check(n.Values[i])
							}
						}
					}
				}
				return true
			})
		}
	}
}
