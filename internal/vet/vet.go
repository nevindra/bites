package vet

import (
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nevindra/bites/internal/wire"
)

// core is the module path of bites.
const core = "github.com/nevindra/bites"

// The checks, as a Finding names them.
const (
	CheckPathParams             = "path-params"              // a {name} and a path:"name" field that do not pair up
	CheckInvalidAt              = "invalid-at"               // a location of InvalidAt the Input does not have
	CheckInvalidOutsideValidate = "invalid-outside-validate" // bites.Invalid called outside a Validate method
	CheckContextCause           = "context-cause"            // context.Cause called instead of bites.Cause
	CheckOneOfZero              = "oneof-zero"               // a OneOf returned with no variant chosen
	CheckErrorStatus            = "error-status"             // an error status the route's API document does not list
	CheckContentType            = "content-type"             // a File or Bytes built without what the answer needs
	CheckRetiredMethod          = "retired-method"           // a retired pre-v0.1.0 constraint or config method
	CheckDroppedTask            = "dropped-task"             // a job.Task made and dropped, which never runs
)

// Finding is one mistake, at the file, line and column of the code to change.
type Finding struct {
	File    string `json:"file"` // relative to the directory vet ran in, when it is below it
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Check   string `json:"check"` // one of the Check constants
	Message string `json:"message"`
}

// String is file:line:col: check: message.
func (f Finding) String() string {
	return fmt.Sprintf("%s:%d:%d: %s: %s", f.File, f.Line, f.Column, f.Check, f.Message)
}

// Run checks the packages matching patterns (./... when none) of the module or workspace in dir,
// and returns the findings in file and line order. Test files are not read: a test provokes these
// mistakes on purpose. An error means the packages could not be read, not that they are clean.
func Run(ctx context.Context, dir string, patterns []string) ([]Finding, error) {
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	fset, pkgs, err := load(ctx, abs, patterns)
	if err != nil {
		return nil, err
	}
	a := newAnalysis(fset, abs, pkgs)
	a.routes()
	a.returns()
	a.callsCheck()
	a.retiredMethods()
	a.droppedTasks()
	slices.SortFunc(a.findings, func(x, y Finding) int {
		return cmp.Or(cmp.Compare(x.File, y.File), cmp.Compare(x.Line, y.Line), cmp.Compare(x.Column, y.Column), cmp.Compare(x.Message, y.Message))
	})
	return slices.Compact(a.findings), nil
}

// funcBody is a function or method declared in one of the packages.
type funcBody struct {
	p    *pkg
	decl *ast.FuncDecl
}

// call is one call of a function declared in the packages.
type call struct {
	p    *pkg
	expr *ast.CallExpr
}

// analysis is what the checks share.
type analysis struct {
	fset        *token.FileSet
	dir         string
	pkgs        []*pkg
	funcs       map[string]funcBody // by types.Func.FullName
	calls       map[string][]call   // the calls of each function, by FullName
	asValue     map[string]bool     // functions used other than by calling them, so their callers are unknown
	inits       map[types.Object]initExpr
	written     map[types.Object]bool // variables assigned after their declaration, or whose address is taken
	mwKnown     map[int]bool          // statuses known first-party middleware given to the app or a Router answer
	unknownMW   bool                  // some unrecognized middleware given to the app or a Router may answer statuses of its own
	custom      bool                  // a Naming of the packages is not readably SnakeCase or CamelCase
	snake       bool                  // an app of the packages is under SnakeCase, given or by default
	camel       bool                  // an app of the packages is under CamelCase
	unseen      bool                  // an app is given Options the source does not show
	namings     []initExpr            // what is given to Options.Naming
	appOptions  []initExpr            // what is given to bites.New
	replaced    map[types.Object]bool // variables assigned as a whole after their declaration, or whose address is taken
	retiredSeen map[visitedKey]bool   // types already walked for retired methods
	findings    []Finding
}

// initExpr is the one expression a variable was declared with.
type initExpr struct {
	p    *pkg
	expr ast.Expr
}

func newAnalysis(fset *token.FileSet, dir string, pkgs []*pkg) *analysis {
	a := &analysis{fset: fset, dir: dir, pkgs: pkgs, funcs: map[string]funcBody{}, calls: map[string][]call{},
		asValue: map[string]bool{}, inits: map[types.Object]initExpr{}, written: map[types.Object]bool{}, mwKnown: map[int]bool{},
		retiredSeen: map[visitedKey]bool{}, replaced: map[types.Object]bool{}}
	for _, p := range pkgs {
		for _, f := range p.files {
			a.index(p, f)
		}
	}
	a.resolveNaming()
	a.resolveMiddleware()
	return a
}

// index records what the file declares, calls, initialises and writes.
func (a *analysis) index(p *pkg, f *ast.File) {
	called := map[*ast.Ident]bool{}
	define := func(id *ast.Ident, value ast.Expr) {
		if o := p.info.Defs[id]; o != nil && value != nil {
			a.inits[o] = initExpr{p, value}
		}
	}
	mark := func(e ast.Expr) {
		if id := rootIdent(e); id != nil {
			if o := p.info.Uses[id]; o != nil {
				a.written[o] = true
			}
		}
	}
	replace := func(e ast.Expr) {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			if o := p.info.Uses[id]; o != nil {
				a.replaced[o] = true
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if o, ok := p.info.Defs[n.Name].(*types.Func); ok && n.Body != nil {
				a.funcs[o.FullName()] = funcBody{p, n}
			}
		case *ast.CallExpr:
			if fn, id := a.callee(p, n); fn != nil {
				called[id] = true
				a.calls[fn.FullName()] = append(a.calls[fn.FullName()], call{p, n})
				if isBites(fn.Pkg()) && fn.Name() == "New" && fn.Signature().Recv() == nil {
					if len(n.Args) == 0 {
						a.snake = true
					} else {
						a.appOptions = append(a.appOptions, initExpr{p, n.Args[0]})
					}
				}
			}
		case *ast.AssignStmt:
			for i, l := range n.Lhs {
				if id, ok := l.(*ast.Ident); ok && n.Tok == token.DEFINE && p.info.Defs[id] != nil {
					if len(n.Lhs) == len(n.Rhs) {
						define(id, n.Rhs[i])
					}
					continue
				}
				mark(l)
				replace(l)
				if sel, ok := l.(*ast.SelectorExpr); ok && isNamed(p.info.TypeOf(sel.X), "Options") && sel.Sel.Name == "Naming" && len(n.Lhs) == len(n.Rhs) {
					a.namings = append(a.namings, initExpr{p, n.Rhs[i]})
				}
			}
		case *ast.ValueSpec:
			if len(n.Names) == len(n.Values) {
				for i, id := range n.Names {
					define(id, n.Values[i])
				}
			}
		case *ast.IncDecStmt:
			mark(n.X)
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				mark(n.X)
				replace(n.X)
			}
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				mark(n.Key)
				mark(n.Value)
			}
		case *ast.SelectorExpr:
			// A method with a pointer receiver called on an addressable value takes its address.
			if s := p.info.Selections[n]; s != nil && s.Kind() == types.MethodVal {
				if fn, ok := s.Obj().(*types.Func); ok {
					if recv := fn.Signature().Recv(); recv != nil {
						if _, ptr := recv.Type().(*types.Pointer); ptr {
							if _, already := s.Recv().(*types.Pointer); !already {
								mark(n.X)
							}
						}
					}
				}
			}
		case *ast.CompositeLit:
			if isNamed(p.info.TypeOf(n), "Options") {
				named := false
				for _, el := range n.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Naming" {
							named = true
							a.namings = append(a.namings, initExpr{p, kv.Value})
						}
					}
				}
				a.snake = a.snake || !named
			}
		case *ast.Ident:
			if fn, ok := p.info.Uses[n].(*types.Func); ok && !called[n] {
				a.asValue[fn.Origin().FullName()] = true
			}
		}
		return true
	})
}

// resolveNaming reads which naming policies the packages' apps are under, once every variable's
// first value is known.
func (a *analysis) resolveNaming() {
	for _, n := range a.namings {
		a.naming(n.p, n.expr, 0)
	}
	for _, o := range a.appOptions {
		if !a.showsOptions(o.p, o.expr) {
			a.unseen = true
		}
	}
}

// naming notes the policy e, given to Options.Naming, stands for.
func (a *analysis) naming(p *pkg, e ast.Expr, depth int) {
	if id := funcIdent(e); id != nil {
		switch o := p.info.Uses[id].(type) {
		case *types.Nil:
			a.snake = true
			return
		case *types.Func:
			if isBites(o.Pkg()) && o.Name() == "SnakeCase" {
				a.snake = true
				return
			}
			if isBites(o.Pkg()) && o.Name() == "CamelCase" {
				a.camel = true
				return
			}
		case *types.Var:
			if in, ok := a.inits[o]; ok && !a.written[o] && depth < 8 {
				a.naming(in.p, in.expr, depth+1)
				return
			}
		}
	}
	a.custom = true
}

// showsOptions reports whether the Options given to bites.New are a literal of the packages, so
// its Naming, or the lack of one, has been read.
func (a *analysis) showsOptions(p *pkg, e ast.Expr) bool {
	e = ast.Unparen(e)
	if id, ok := e.(*ast.Ident); ok {
		o := p.info.Uses[id]
		in, ok := a.inits[o]
		if !ok || a.replaced[o] {
			return false
		}
		e = ast.Unparen(in.expr)
	}
	_, lit := e.(*ast.CompositeLit)
	return lit
}

// policy is the naming policy every app of the packages is under, or nil when the source does
// not say which one a route is under.
func (a *analysis) policy() func(string) string {
	switch {
	case a.unseen || a.snake == a.camel:
		return nil
	case a.camel:
		return wire.CamelCase
	}
	return wire.SnakeCase
}

// resolveMiddleware records statuses declared by middleware given to App.Use, Router.Use and UseEach.
// Known first-party middleware add only the statuses they actually answer instead of blinding
// error-status for all of 403, 409, 422 and 429 across the entire app.
func (a *analysis) resolveMiddleware() {
	for _, p := range a.pkgs {
		for _, f := range p.files {
			ast.Inspect(f, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				fn, _ := a.callee(p, c)
				if fn == nil || !isBites(fn.Pkg()) || (fn.Name() != "Use" && fn.Name() != "UseEach") || fn.Signature().Recv() == nil {
					return true
				}
				if fn.Name() == "UseEach" {
					a.unknownMW = true
					return true
				}
				if c.Ellipsis.IsValid() {
					a.unknownMW = true
					return true
				}
				for _, arg := range c.Args {
					sts, unk := a.mwStatuses(p, arg, 0)
					if unk {
						a.unknownMW = true
					}
					for _, st := range sts {
						a.mwKnown[st] = true
					}
				}
				return true
			})
		}
	}
}

// mwStatuses returns the statuses a middleware expression e is known to declare, and whether e may
// declare other unknown statuses.
func (a *analysis) mwStatuses(p *pkg, e ast.Expr, depth int) ([]int, bool) {
	if depth > 8 {
		return nil, true
	}
	if t := p.info.TypeOf(e); t != nil {
		if named, ok := types.Unalias(deref(t)).(*types.Named); ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == core+"/limit" {
			switch named.Obj().Name() {
			case "Rate":
				return []int{429}, false
			case "Concurrency":
				return []int{503}, false
			}
		}
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		fn, _ := a.callee(p, x)
		if fn != nil && fn.Pkg() != nil {
			switch fn.Pkg().Path() {
			case core + "/middleware":
				switch fn.Name() {
				case "CORS", "SecurityHeaders", "RequestID":
					return nil, false
				case "CSRF":
					return []int{403}, false
				}
			case core + "/idempotency":
				if fn.Name() == "New" {
					return []int{400, 409, 422, 503}, false
				}
			}
		}
	case *ast.Ident:
		if obj, ok := p.info.Uses[x].(*types.Var); ok && !a.written[obj] {
			if in, ok := a.inits[obj]; ok {
				return a.mwStatuses(in.p, in.expr, depth+1)
			}
		}
	}
	return nil, mayAnswer(p.info.TypeOf(e))
}

func deref(t types.Type) types.Type {
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
		return ptr.Elem()
	}
	return t
}

// mayAnswer reports whether a middleware of static type t may declare statuses it answers: an
// interface, whose value is unknown, or a type with a Describe method.
func mayAnswer(t types.Type) bool {
	if t == nil || types.IsInterface(t) {
		return true
	}
	o, _, _ := types.LookupFieldOrMethod(t, true, nil, "Describe")
	_, ok := o.(*types.Func)
	return ok
}

// callee is the function a call calls and the identifier that names it, or nil for a call of a
// value, a conversion or a builtin.
func (a *analysis) callee(p *pkg, n *ast.CallExpr) (*types.Func, *ast.Ident) {
	id := funcIdent(n.Fun)
	if id == nil {
		return nil, nil
	}
	fn, ok := p.info.Uses[id].(*types.Func)
	if !ok {
		return nil, nil
	}
	return fn.Origin(), id
}

// funcIdent is the identifier that names the function e denotes, through parentheses and type
// arguments.
func funcIdent(e ast.Expr) *ast.Ident {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return x
	case *ast.SelectorExpr:
		return x.Sel
	case *ast.IndexExpr:
		return funcIdent(x.X)
	case *ast.IndexListExpr:
		return funcIdent(x.X)
	}
	return nil
}

// rootIdent is the variable an assignment to e writes: x in x, x.f, x[i] and *x.
func rootIdent(e ast.Expr) *ast.Ident {
	for {
		switch x := e.(type) {
		case *ast.Ident:
			return x
		case *ast.SelectorExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		default:
			return nil
		}
	}
}

func isBites(p *types.Package) bool { return p != nil && p.Path() == core }

// bitesNamed is the name of the bites type t is (through aliases, not pointers), or "".
func bitesNamed(t types.Type) string {
	if t == nil {
		return ""
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || !isBites(n.Obj().Pkg()) {
		return ""
	}
	return n.Obj().Name()
}

// isNamed reports whether t, or what it points to, is the bites type name.
func isNamed(t types.Type, name string) bool {
	if t == nil {
		return false
	}
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
		t = ptr.Elem()
	}
	return bitesNamed(t) == name
}

func constString(p *pkg, e ast.Expr) (string, bool) {
	tv := p.info.Types[e]
	if tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

func constInt(p *pkg, e ast.Expr) (int, bool) {
	tv := p.info.Types[e]
	if tv.Value == nil || tv.Value.Kind() != constant.Int {
		return 0, false
	}
	v, ok := constant.Int64Val(tv.Value)
	return int(v), ok
}

// report adds a finding at pos.
func (a *analysis) report(pos token.Pos, check, format string, args ...any) {
	at := a.fset.Position(pos)
	file := at.Filename
	if rel, err := filepath.Rel(a.dir, file); err == nil && !strings.HasPrefix(rel, "..") {
		file = filepath.ToSlash(rel)
	}
	a.findings = append(a.findings, Finding{File: file, Line: at.Line, Column: at.Column, Check: check, Message: fmt.Sprintf(format, args...)})
}
