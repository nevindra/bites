package bites_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// The exported surface is held by golden files (ADR 0070): one file a package under
// testdata/surface/, listing every exported name of the package, the methods and fields of its
// exported types included, one line each with its signature. A test fails naming each name
// added, removed or changed, so a change to the API is a change to a file in the same diff and
// is read as one. Run with BITES_SURFACE_UPDATE=1 to rewrite the files after an intended change.
// The packages are the core module's (the root, bitetest, stdhttp, migrate) and every package of
// every module under modules/; internal packages, main packages, tests and the examples are not
// surface.

const (
	surfaceUpdateEnv = "BITES_SURFACE_UPDATE"
	surfaceDir       = "testdata/surface"
)

var spaceRun = regexp.MustCompile(`\s+`)

func TestTheExportedSurfaceOfEveryPackageMatchesItsGoldenFile(t *testing.T) {
	update := os.Getenv(surfaceUpdateEnv) == "1" || os.Getenv(surfaceUpdateEnv) == "true"
	pkgs := surfacePackages(t)
	want := map[string]bool{}
	for _, dir := range pkgs {
		name := surfaceFileName(dir)
		want[name] = true
		got := surfaceOf(t, dir)
		path := filepath.Join(surfaceDir, name)
		if update {
			if err := os.MkdirAll(surfaceDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			t.Errorf("%s: no golden file %s: to record the surface, run\n\t%s=1 go test -run TestTheExportedSurface .", dir, path, surfaceUpdateEnv)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range diffSurface(string(b), got) {
			t.Errorf("%s: %s", dir, d)
		}
	}
	entries, _ := os.ReadDir(surfaceDir)
	for _, e := range entries {
		if want[e.Name()] {
			continue
		}
		if update {
			os.Remove(filepath.Join(surfaceDir, e.Name()))
			continue
		}
		t.Errorf("%s/%s belongs to no package: delete it, or run %s=1 go test -run TestTheExportedSurface .", surfaceDir, e.Name(), surfaceUpdateEnv)
	}
	if update {
		t.Logf("wrote %d golden files under %s", len(pkgs), surfaceDir)
	}
}

func TestTheSurfaceDiffNamesEachNameAddedRemovedAndChanged(t *testing.T) {
	old := "func A()\nfunc B(x int)\nfunc C()\n"
	now := "func A()\nfunc B(x string)\nfunc D()\n"
	got := strings.Join(diffSurface(old, now), "\n")
	for _, w := range []string{"removed C: func C()", "added D: func D()", "changed B: was func B(x int), now func B(x string)"} {
		if !strings.Contains(got, w) {
			t.Errorf("diff missing %q in:\n%s", w, got)
		}
	}
	if strings.Contains(got, " A") {
		t.Errorf("an unchanged name was reported:\n%s", got)
	}
}

func TestTheSurfaceListsMethodsFieldsAndInterfaceMethodsOfExportedTypesOnly(t *testing.T) {
	dir := t.TempDir()
	src := `package p

type T struct {
	Pub int
	priv int
	E
}
type E struct{}
type hidden struct{ X int }
type I interface{ M(); n() }
type Alias = T

func (t *T) Do(a int) error { return nil }
func (t T) do() {}
func (h hidden) Exported() {}
func F[K comparable](k K) {}
const C = 1
var V, w int
`
	if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got := surfaceOf(t, dir)
	for _, w := range []string{"type T struct", "field T.Pub int", "field T.E E", "method T.Do func(a int) error", "method I.M func()", "type Alias = T", "func F[K comparable](k K)", "const C", "var V int"} {
		if !strings.Contains(got, w+"\n") {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
	for _, w := range []string{"priv", "do", "hidden", "Exported", " w "} {
		if strings.Contains(got, w) {
			t.Errorf("unexported %q listed in:\n%s", w, got)
		}
	}
}

// surfacePackages lists the directories, relative to the repository root, of the packages whose
// surface is held.
func surfacePackages(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		base := d.Name()
		if path != "." && (base == "internal" || base == "testdata" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_")) {
			return filepath.SkipDir
		}
		slash := filepath.ToSlash(path)
		if slash == "cmd" || slash == "examples" || slash == "bench" || slash == "specs" || slash == "docs" {
			return filepath.SkipDir
		}
		if path != "." {
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil && !strings.HasPrefix(slash, "modules/") {
				return filepath.SkipDir
			}
		}
		p, err := surfaceContext().ImportDir(path, 0)
		if err != nil || p.Name == "main" || len(p.GoFiles) == 0 {
			return nil
		}
		out = append(out, slash)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	if len(out) < 5 {
		t.Fatalf("found only %v: the walk is wrong", out)
	}
	return out
}

// surfaceContext is linux/amd64 without cgo, so the surface does not depend on the machine the
// test runs on.
func surfaceContext() *build.Context {
	c := build.Default
	c.GOOS, c.GOARCH, c.CgoEnabled = "linux", "amd64", false
	return &c
}

func surfaceFileName(dir string) string {
	if dir == "." {
		return "bites.txt"
	}
	return strings.ReplaceAll(dir, "/", "-") + ".txt"
}

func isExported(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)
	return unicode.IsUpper(r)
}

// surfaceOf renders the exported surface of the package in dir, one line a name, sorted.
func surfaceOf(t *testing.T, dir string) string {
	t.Helper()
	p, err := surfaceContext().ImportDir(dir, 0)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	fset := token.NewFileSet()
	var lines []string
	expr := func(e ast.Node) string {
		var b bytes.Buffer
		if err := printer.Fprint(&b, fset, e); err != nil {
			t.Fatal(err)
		}
		return spaceRun.ReplaceAllString(b.String(), " ")
	}
	exportedType := map[string]bool{}
	var files []*ast.File
	for _, name := range p.GoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.TYPE {
				for _, s := range g.Specs {
					if ts := s.(*ast.TypeSpec); isExported(ts.Name.Name) {
						exportedType[ts.Name.Name] = true
					}
				}
			}
		}
	}
	for _, f := range files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if !isExported(d.Name.Name) {
					continue
				}
				sig := expr(d.Type)
				if d.Recv == nil {
					lines = append(lines, "func "+d.Name.Name+strings.TrimPrefix(sig, "func"))
					continue
				}
				recv := receiverName(d.Recv.List[0].Type)
				if !exportedType[recv] {
					continue
				}
				lines = append(lines, "method "+recv+"."+d.Name.Name+" "+sig)
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						if !isExported(s.Name.Name) {
							continue
						}
						lines = append(lines, typeLines(s, expr)...)
					case *ast.ValueSpec:
						kind := "var"
						if d.Tok == token.CONST {
							kind = "const"
						}
						for _, n := range s.Names {
							if !isExported(n.Name) {
								continue
							}
							line := kind + " " + n.Name
							if s.Type != nil {
								line += " " + expr(s.Type)
							}
							lines = append(lines, line)
						}
					}
				}
			}
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n") + "\n"
}

func receiverName(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.StarExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		case *ast.Ident:
			return x.Name
		default:
			return ""
		}
	}
}

func typeLines(s *ast.TypeSpec, expr func(ast.Node) string) []string {
	name := s.Name.Name
	if s.TypeParams != nil {
		name += typeParams(s.TypeParams, expr)
	}
	if s.Assign.IsValid() {
		return []string{"type " + name + " = " + expr(s.Type)}
	}
	switch tt := s.Type.(type) {
	case *ast.StructType:
		out := []string{"type " + name + " struct"}
		for _, f := range tt.Fields.List {
			typ := expr(f.Type)
			if len(f.Names) == 0 {
				if base := strings.TrimLeft(typ, "*"); isExported(lastSegment(base)) {
					out = append(out, "field "+s.Name.Name+"."+lastSegment(base)+" "+typ)
				}
				continue
			}
			for _, n := range f.Names {
				if isExported(n.Name) {
					out = append(out, "field "+s.Name.Name+"."+n.Name+" "+typ)
				}
			}
		}
		return out
	case *ast.InterfaceType:
		out := []string{"type " + name + " interface"}
		for _, f := range tt.Methods.List {
			if len(f.Names) == 0 {
				out = append(out, "embeds "+s.Name.Name+" "+expr(f.Type))
				continue
			}
			for _, n := range f.Names {
				if isExported(n.Name) {
					out = append(out, "method "+s.Name.Name+"."+n.Name+" "+expr(f.Type))
				}
			}
		}
		return out
	}
	return []string{"type " + name + " " + expr(s.Type)}
}

// lastSegment is the name an embedded field takes: "pkg.Name" is Name, "Name[T]" is Name.
func lastSegment(s string) string {
	if i := strings.IndexByte(s, '['); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndexByte(s, '.'); i >= 0 {
		s = s[i+1:]
	}
	return s
}

// surfaceKey is the name a line is about: its kind and its first word after, which is
// "T.Method" for a method and "T.Field" for a field.
func surfaceKey(line string) string {
	f := strings.Fields(line)
	if len(f) < 2 {
		return line
	}
	name := f[1]
	if i := strings.IndexAny(name, "[("); i >= 0 {
		name = name[:i]
	}
	return f[0] + " " + name
}

// diffSurface returns one sentence for each name in got that is not in want, in want and not in
// got, or on both with another signature.
func diffSurface(want, got string) []string {
	byKey := func(s string) map[string]string {
		m := map[string]string{}
		for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
			if l != "" {
				m[surfaceKey(l)] = l
			}
		}
		return m
	}
	w, g := byKey(want), byKey(got)
	var out []string
	for k, l := range w {
		if gl, ok := g[k]; !ok {
			out = append(out, fmt.Sprintf("removed %s: %s", short(k), l))
		} else if gl != l {
			out = append(out, fmt.Sprintf("changed %s: was %s, now %s", short(k), l, gl))
		}
	}
	for k, l := range g {
		if _, ok := w[k]; !ok {
			out = append(out, fmt.Sprintf("added %s: %s", short(k), l))
		}
	}
	sort.Strings(out)
	if len(out) > 0 {
		out = append(out, fmt.Sprintf("if the change is intended, run %s=1 go test -run TestTheExportedSurface . and commit the golden file", surfaceUpdateEnv))
	}
	return out
}

func short(key string) string { return key[strings.IndexByte(key, ' ')+1:] }

// typeParams renders a type parameter list as "[K comparable, V any]".
func typeParams(l *ast.FieldList, expr func(ast.Node) string) string {
	var parts []string
	for _, f := range l.List {
		var names []string
		for _, n := range f.Names {
			names = append(names, n.Name)
		}
		parts = append(parts, strings.Join(names, ", ")+" "+expr(f.Type))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
