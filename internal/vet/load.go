// Package vet is the static analyzer behind `bites vet` and the vet tool of `bites mcp`: the
// mistakes of a bites application that neither the compiler nor app.Check finds before the first
// request, or that are cheaper to find without building the app. It uses the standard library
// only: packages are listed and compiled by `go list -export`, their sources are type-checked
// with go/types, and dependencies are read from the compiler's export data.
package vet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// listed is what go list says about one package.
type listed struct {
	ImportPath      string
	Dir             string
	Export          string
	DepOnly         bool
	Standard        bool
	CompiledGoFiles []string
	ImportMap       map[string]string
	Module          *struct{ GoVersion string }
	Error           *struct{ Err string }
	DepsErrors      []*struct{ Err string }
}

// pkg is one package of the application, type-checked from source.
type pkg struct {
	path  string
	files []*ast.File
	types *types.Package
	info  *types.Info
}

// load lists the packages matching patterns under dir and type-checks the ones named, not their
// dependencies. A package that does not compile is an error, since a finding about code the
// compiler refuses would be a guess.
func load(ctx context.Context, dir string, patterns []string) (*token.FileSet, []*pkg, error) {
	args := append([]string{"list", "-e", "-export", "-compiled", "-deps",
		"-json=ImportPath,Dir,Export,DepOnly,Standard,CompiledGoFiles,ImportMap,Module,Error,DepsErrors", "--"}, patterns...)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, nil, fmt.Errorf("go list failed: %v\n%s", err, strings.TrimSpace(stderr.String()))
	}
	exports := map[string]string{}
	var targets []*listed
	dec := json.NewDecoder(&stdout)
	for {
		var l listed
		if err := dec.Decode(&l); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, nil, fmt.Errorf("go list printed no JSON: %v", err)
		}
		if l.Export != "" {
			exports[l.ImportPath] = l.Export
		}
		if l.DepOnly || l.Standard {
			continue
		}
		if l.Error != nil {
			return nil, nil, fmt.Errorf("package %s does not load: %s\n(bites vet reads code that compiles; fix it with go build first)", l.ImportPath, l.Error.Err)
		}
		targets = append(targets, &l)
	}
	if len(targets) == 0 {
		return nil, nil, fmt.Errorf("no packages match %s under %s", strings.Join(patterns, " "), dir)
	}
	fset := token.NewFileSet()
	// One importer for every target, so a type of a dependency is one object in all of them.
	imports := map[string]string{} // the ImportMap of the package being checked
	gc := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		file, ok := exports[path]
		if !ok {
			return nil, fmt.Errorf("no compiled export data for %q: run go build ./... and read its errors", path)
		}
		return os.Open(file)
	})
	var out []*pkg
	for _, l := range targets {
		p := &pkg{path: l.ImportPath, info: &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
			Instances:  map[*ast.Ident]types.Instance{},
		}}
		for _, f := range l.CompiledGoFiles {
			if !filepath.IsAbs(f) {
				f = filepath.Join(l.Dir, f)
			}
			// A file cgo generated has no .go name and no line the author wrote.
			if !strings.HasSuffix(f, ".go") {
				continue
			}
			file, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, nil, fmt.Errorf("parsing %s: %v", f, err)
			}
			p.files = append(p.files, file)
		}
		imports = l.ImportMap
		var first error
		conf := types.Config{
			Importer: importerFunc(func(path string) (*types.Package, error) {
				if m, ok := imports[path]; ok {
					path = m
				}
				if path == "unsafe" {
					return types.Unsafe, nil
				}
				return gc.Import(path)
			}),
			Sizes: types.SizesFor("gc", runtime.GOARCH),
			Error: func(err error) {
				if first == nil {
					first = err
				}
			},
		}
		if l.Module != nil && l.Module.GoVersion != "" {
			conf.GoVersion = "go" + l.Module.GoVersion
		}
		tp, _ := conf.Check(l.ImportPath, fset, p.files, p.info)
		if first != nil {
			return nil, nil, fmt.Errorf("package %s does not type-check: %v\n(bites vet reads code that compiles; a bites built with an older Go than the module's cannot read it, so go install it again)", l.ImportPath, first)
		}
		p.types = tp
		out = append(out, p)
	}
	return fset, out, nil
}

type importerFunc func(string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }
