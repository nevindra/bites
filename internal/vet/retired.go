package vet

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strings"
)

const (
	realtimePkg = core + "/realtime"
	configPkg   = core + "/modules/config"
)

type visitedKey struct {
	t      types.Type
	config bool
}

var errorType = types.Universe.Lookup("error").Type()

// retiredMethods inspects WebSocket/realtime message types (Socket[T], Inbox[T],
// realtime.NewTopics[T], realtime.Topics[T], realtime.Topic[T]), Provider Inputs, and
// config.Load[T] settings structs for retired pre-v0.1.0 constraint and config methods.
// Route Inputs, Outputs, ErrorStatus and ErrorBody types are walked from routes.go.
func (a *analysis) retiredMethods() {
	for _, p := range a.pkgs {
		for _, f := range p.files {
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					a.retiredCall(p, n)
				case *ast.Ident:
					if obj := p.info.Defs[n]; obj != nil {
						a.checkRealtimeContainer(obj.Type(), n.Pos())
					}
				}
				if e, ok := n.(ast.Expr); ok {
					if tv, ok := p.info.Types[e]; ok && tv.Type != nil {
						a.checkRealtimeContainer(tv.Type, e.Pos())
					}
				}
				return true
			})
		}
	}
}

func (a *analysis) retiredCall(p *pkg, c *ast.CallExpr) {
	fn, id := a.callee(p, c)
	if fn == nil || fn.Pkg() == nil {
		return
	}
	switch {
	case fn.Pkg().Path() == configPkg && fn.Name() == "Load":
		if t := firstTypeArgOrResult(p, c, id); t != nil {
			a.checkRetiredType(t, c.Pos(), true)
		}
	case fn.Pkg().Path() == realtimePkg && (fn.Name() == "NewTopics" || fn.Name() == "NewTopic"):
		if t := firstTypeArgOrResult(p, c, id); t != nil {
			a.checkRetiredType(t, c.Pos(), false)
		}
	case isBites(fn.Pkg()) && fn.Name() == "Provide" && len(c.Args) >= 1:
		if sig, ok := p.info.TypeOf(c.Args[0]).Underlying().(*types.Signature); ok && sig.Params().Len() >= 2 {
			a.checkRetiredInput(sig.Params().At(1).Type(), c.Pos())
		}
	}
}

func firstTypeArgOrResult(p *pkg, c *ast.CallExpr, id *ast.Ident) types.Type {
	if id != nil {
		if inst, ok := p.info.Instances[id]; ok && inst.TypeArgs != nil && inst.TypeArgs.Len() >= 1 {
			return inst.TypeArgs.At(0)
		}
	}
	res := p.info.TypeOf(c)
	if tup, ok := res.(*types.Tuple); ok && tup.Len() >= 1 {
		res = tup.At(0).Type()
	}
	if res == nil {
		return nil
	}
	if named, ok := types.Unalias(deref(res)).(*types.Named); ok && named.TypeArgs() != nil && named.TypeArgs().Len() >= 1 {
		return named.TypeArgs().At(0)
	}
	return res
}

func (a *analysis) checkRealtimeContainer(t types.Type, pos token.Pos) {
	if t == nil {
		return
	}
	named, ok := types.Unalias(deref(t)).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.TypeArgs() == nil || named.TypeArgs().Len() < 1 {
		return
	}
	pkgPath, name := named.Obj().Pkg().Path(), named.Obj().Name()
	if (pkgPath == core && (name == "Socket" || name == "Inbox")) ||
		(pkgPath == realtimePkg && (name == "Topics" || name == "Topic")) {
		a.checkRetiredType(named.TypeArgs().At(0), pos, false)
	}
}

// checkRetiredInput checks a bites Input struct and its source-tagged, Body and Form fields for
// retired pre-v0.1.0 methods, skipping bites.Request and Provided service fields.
func (a *analysis) checkRetiredInput(t types.Type, usePos token.Pos) {
	if t == nil {
		return
	}
	t = types.Unalias(t)
	if bitesNamed(t) == "Request" {
		return
	}
	if named, ok := t.(*types.Named); ok {
		if isFrameworkOrStd(named) {
			return
		}
		a.checkNamedRetired(named, usePos, false)
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}
	seen := map[*types.Struct]bool{}
	var walk func(st *types.Struct)
	walk = func(st *types.Struct) {
		if seen[st] {
			return
		}
		seen[st] = true
		for i := range st.NumFields() {
			f := st.Field(i)
			tag := reflect.StructTag(st.Tag(i))
			if f.Anonymous() {
				ft := types.Unalias(f.Type())
				if inner, ok := ft.Underlying().(*types.Struct); ok && holdsSources(inner) {
					if named, ok := ft.(*types.Named); ok && !isFrameworkOrStd(named) {
						a.checkNamedRetired(named, usePos, false)
					}
					walk(inner)
					continue
				}
			}
			if !f.Exported() || bitesNamed(f.Type()) == "Request" {
				continue
			}
			hasSource := false
			for _, k := range sources {
				if _, ok := tag.Lookup(k); ok {
					hasSource = true
					break
				}
			}
			if hasSource || f.Name() == "Body" || f.Name() == "Form" {
				a.checkRetiredType(f.Type(), usePos, false)
			}
		}
	}
	walk(st)
}

// checkRetiredType recursively walks t (structs, pointers, slices, arrays, maps and generic type
// arguments) and reports any retired pre-v0.1.0 constraint or config method declared on a user type.
func (a *analysis) checkRetiredType(t types.Type, usePos token.Pos, inConfig bool) {
	if t == nil {
		return
	}
	t = types.Unalias(t)
	key := visitedKey{t: t, config: inConfig}
	if a.retiredSeen[key] {
		return
	}
	a.retiredSeen[key] = true

	if named, ok := t.(*types.Named); ok {
		if isFrameworkOrStd(named) {
			if args := named.TypeArgs(); args != nil {
				for i := range args.Len() {
					a.checkRetiredType(args.At(i), usePos, inConfig)
				}
			}
			return
		}
		a.checkNamedRetired(named, usePos, inConfig)
		if args := named.TypeArgs(); args != nil {
			for i := range args.Len() {
				a.checkRetiredType(args.At(i), usePos, inConfig)
			}
		}
	}

	switch u := t.Underlying().(type) {
	case *types.Pointer:
		a.checkRetiredType(u.Elem(), usePos, inConfig)
	case *types.Slice:
		a.checkRetiredType(u.Elem(), usePos, inConfig)
	case *types.Array:
		a.checkRetiredType(u.Elem(), usePos, inConfig)
	case *types.Map:
		a.checkRetiredType(u.Key(), usePos, inConfig)
		a.checkRetiredType(u.Elem(), usePos, inConfig)
	case *types.Struct:
		for i := range u.NumFields() {
			f := u.Field(i)
			if !f.Exported() && !f.Anonymous() {
				continue
			}
			a.checkRetiredType(f.Type(), usePos, inConfig)
		}
	}
}

// isFrameworkOrStd reports whether named belongs to the standard library or bites' own framework
// packages (excluding examples and vet testdata).
func isFrameworkOrStd(named *types.Named) bool {
	pkg := named.Obj().Pkg()
	if pkg == nil {
		return true
	}
	p := pkg.Path()
	first, _, _ := strings.Cut(p, "/")
	if !strings.Contains(first, ".") {
		return true
	}
	if p == core {
		return true
	}
	if rest, ok := strings.CutPrefix(p, core+"/"); ok {
		if strings.HasPrefix(rest, "examples/") || strings.HasPrefix(rest, "internal/vet/testdata/") {
			return false
		}
		return true
	}
	return false
}

func (a *analysis) checkNamedRetired(named *types.Named, usePos token.Pos, inConfig bool) {
	orig := named.Origin()
	u := orig.Underlying()
	_, isStruct := u.(*types.Struct)
	basic, isBasic := u.(*types.Basic)
	isString := isBasic && basic.Kind() == types.String
	isNum := isBasic && (basic.Info()&(types.IsInteger|types.IsFloat) != 0)
	tName := typeName(orig)

	for i := range orig.NumMethods() {
		m := orig.Method(i)
		sig, ok := m.Type().(*types.Signature)
		if !ok || sig.Params().Len() != 0 {
			continue
		}
		msg := retiredMethodMessage(m.Name(), sig.Results(), orig, tName, isStruct, isString, isNum, inConfig)
		if msg == "" {
			continue
		}
		pos := m.Pos()
		if !pos.IsValid() || a.fset.Position(pos).Filename == "" {
			pos = usePos
		}
		a.report(pos, CheckRetiredMethod, "%s", msg)
	}
}

func retiredMethodMessage(name string, res *types.Tuple, orig *types.Named, tName string, isStruct, isString, isNum, inConfig bool) string {
	if !isStruct {
		switch name {
		case "Length":
			if isBoundPair(res) {
				return fmt.Sprintf(`%s has a Length method, which is no longer read: remove Length and write validate:"min=N,max=M" (or validate:"len=N") on each field of type %s`, tName, tName)
			}
		case "Range":
			if isBoundPair(res) {
				return fmt.Sprintf(`%s has a Range method, which is no longer read: remove Range and write validate:"min=N,max=M" on each field of type %s`, tName, tName)
			}
		case "Items":
			if isBoundPair(res) {
				return fmt.Sprintf(`%s has an Items method, which is no longer read: remove Items and write validate:"min=N,max=M" on each field of type %s`, tName, tName)
			}
		case "Members":
			if isBoundPair(res) {
				return fmt.Sprintf(`%s has a Members method, which is no longer read: remove Members and write validate:"min=N,max=M" on each field of type %s`, tName, tName)
			}
		case "MultipleOf":
			if isBoundSingle(res) {
				return fmt.Sprintf(`%s has a MultipleOf method, which is no longer read: remove MultipleOf and write validate:"multipleof=N" on each field of type %s`, tName, tName)
			}
		case "ExclusiveMin":
			if isBoundSingle(res) {
				return fmt.Sprintf(`%s has an ExclusiveMin method, which is no longer read: remove ExclusiveMin and write validate:"gt=N" on each field of type %s`, tName, tName)
			}
		case "ExclusiveMax":
			if isBoundSingle(res) {
				return fmt.Sprintf(`%s has an ExclusiveMax method, which is no longer read: remove ExclusiveMax and write validate:"lt=N" on each field of type %s`, tName, tName)
			}
		case "Unique":
			if isSingleBasic(res, types.Bool) {
				return fmt.Sprintf(`%s has a Unique method, which is no longer read: remove Unique and write validate:"unique" on each field of type %s`, tName, tName)
			}
		case "Pattern":
			if isSingleBasic(res, types.String) {
				return fmt.Sprintf(`%s has a Pattern method, which is no longer read: remove Pattern and write pattern:"..." on each field of type %s`, tName, tName)
			}
		case "Format":
			if (isString || isNum) && isSingleBasic(res, types.String) {
				return fmt.Sprintf(`%s has a Format method, which is no longer read: remove Format and write a validate format tag (such as validate:"email", validate:"uuid" or validate:"datetime") on each field of type %s`, tName, tName)
			}
		case "Values":
			if isString && isStringSlice(res) {
				return fmt.Sprintf(`%s has a Values method, which is no longer read: remove Values and write validate:"oneof=..." on each field of type %s`, tName, tName)
			}
		}
	}

	switch name {
	case "Check":
		if res.Len() == 1 && types.Identical(res.At(0).Type(), errorType) {
			return fmt.Sprintf(`%s has a Check method, which is no longer read: remove Check and state the rule with a validate or pattern struct tag, check it in UnmarshalText, or check it in Validate() error on the Input or settings struct`, tName)
		}
	case "Example":
		if res.Len() == 1 && types.Identical(types.Unalias(res.At(0).Type()), orig) {
			if isStruct {
				return fmt.Sprintf(`%s has an Example method, which is no longer read: remove Example and write example:"..." on each field of %s`, tName, tName)
			}
			return fmt.Sprintf(`%s has an Example method, which is no longer read: remove Example and write example:"..." on each field of type %s`, tName, tName)
		}
	case "ServerOnly":
		if isStruct && isStringSlice(res) {
			return fmt.Sprintf(`%s has a ServerOnly method, which is no longer read: remove ServerOnly and write validate:"readonly" on each server-only variant field`, tName)
		}
	case "Defaults":
		if isStruct && isStringMap(res) {
			return fmt.Sprintf(`%s has a Defaults method, which is no longer read: remove Defaults and write default:"..." struct tags on its fields`, tName)
		}
	case "WireNames":
		if isStruct && isStringMap(res) {
			if inConfig {
				return fmt.Sprintf(`%s has a WireNames method, which is no longer read: remove WireNames and write env:"..." or flag:"..." struct tags on its fields`, tName)
			}
			return fmt.Sprintf(`%s has a WireNames method, which is no longer read: remove WireNames and write json:"...", query:"...", header:"...", path:"..." or cookie:"..." struct tags on its fields`, tName)
		}
	}
	return ""
}

func isBoundKind(t types.Type) (types.BasicKind, bool) {
	b, ok := t.Underlying().(*types.Basic)
	if !ok {
		return 0, false
	}
	switch b.Kind() {
	case types.Int, types.Int64, types.Float64:
		return b.Kind(), true
	}
	return 0, false
}

func isBoundPair(res *types.Tuple) bool {
	if res.Len() != 2 {
		return false
	}
	k0, ok0 := isBoundKind(res.At(0).Type())
	k1, ok1 := isBoundKind(res.At(1).Type())
	return ok0 && ok1 && k0 == k1
}

func isBoundSingle(res *types.Tuple) bool {
	if res.Len() != 1 {
		return false
	}
	_, ok := isBoundKind(res.At(0).Type())
	return ok
}

func isSingleBasic(res *types.Tuple, kind types.BasicKind) bool {
	if res.Len() != 1 {
		return false
	}
	b, ok := res.At(0).Type().Underlying().(*types.Basic)
	return ok && b.Kind() == kind
}

func isStringSlice(res *types.Tuple) bool {
	if res.Len() != 1 {
		return false
	}
	sl, ok := res.At(0).Type().Underlying().(*types.Slice)
	if !ok {
		return false
	}
	b, ok := sl.Elem().Underlying().(*types.Basic)
	return ok && b.Kind() == types.String
}

func isStringMap(res *types.Tuple) bool {
	if res.Len() != 1 {
		return false
	}
	m, ok := res.At(0).Type().Underlying().(*types.Map)
	if !ok {
		return false
	}
	kb, okK := m.Key().Underlying().(*types.Basic)
	eb, okE := m.Elem().Underlying().(*types.Basic)
	return okK && okE && kb.Kind() == types.String && eb.Kind() == types.String
}
