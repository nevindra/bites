package specs_test

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nevindra/bites/specs/spectest"
)

// The specs are held by these tests (ADR 0096): every folder says what it follows and how it was
// calibrated, every configuration gives the result its header expects, every plant breaks a
// property when it is FALSE and has a mutation of the code, and a change to a modelled function
// changes its spec too.

var all = flag.Bool("specs.all", false, "also run the configurations of tier full")

func folders(t *testing.T) []spectest.Folder {
	t.Helper()
	dirs, err := spectest.Folders()
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) == 0 {
		t.Fatal("no spec folder under specs/")
	}
	var out []spectest.Folder
	for _, d := range dirs {
		f, err := spectest.Load(d)
		if err != nil {
			t.Error(err)
			continue
		}
		out = append(out, f)
	}
	return out
}

func TestEverySpecFolderSaysWhatItFollowsAndIsCalibrated(t *testing.T) {
	root := spectest.Root()
	for _, f := range folders(t) {
		name := filepath.Base(f.Dir)
		calibrated := false
		plants := map[string]bool{}
		for _, c := range f.Configs {
			if c.Expect == "violation" {
				calibrated = true
			}
			for _, p := range c.Plants {
				plants[p] = true
				calibrated = true
			}
		}
		if !calibrated {
			t.Errorf("%s: no configuration expects a violation and none plants a bug, so a clean result was never seen to fail; add one (ADR 0096, Calibration)", name)
		}
		for p := range plants {
			found := false
			for _, m := range f.Mutations {
				found = found || m.Plant == p
			}
			if !found {
				t.Errorf("%s: the plant %s has no mutation in mutations.json: give the edits that take its guard out of the code, and the test that must then fail", name, p)
			}
		}
		for _, m := range f.Mutations {
			if !plants[m.Plant] {
				t.Errorf("%s: mutations.json has a mutation for %s, which no configuration plants", name, m.Plant)
			}
			if m.Test.Dir == "" || m.Test.Run == "" {
				t.Errorf("%s: the mutation of %s names no test (test.dir and test.run)", name, m.Plant)
			} else if _, err := os.Stat(filepath.Join(root, m.Test.Dir)); err != nil {
				t.Errorf("%s: the mutation of %s runs its test in %s: %v", name, m.Plant, m.Test.Dir, err)
			}
			for _, e := range m.Edits {
				b, err := os.ReadFile(filepath.Join(root, e.File))
				if err != nil {
					t.Errorf("%s: the mutation of %s edits %s: %v", name, m.Plant, e.File, err)
					continue
				}
				if n := bytes.Count(b, []byte(e.Find)); n != 1 {
					t.Errorf("%s: the mutation of %s finds its text %d times in %s, want once; the code moved, so move the mutation with it:\n%s", name, m.Plant, n, e.File, e.Find)
				}
			}
		}
		for _, s := range f.README.Sources {
			missing, err := missingFuncs(filepath.Join(root, s.File), s.Funcs)
			if err != nil {
				t.Errorf("%s: Sources names %s: %v", name, s.File, err)
			}
			for _, fn := range missing {
				t.Errorf("%s: Sources names %s in %s, which has no such function; the code moved, so read the spec against it again", name, fn, s.File)
			}
		}
	}
}

func TestEveryConfigurationGivesTheResultItsHeaderExpects(t *testing.T) {
	for _, f := range folders(t) {
		for _, c := range f.Configs {
			if c.Tier == "manual" || (c.Tier == "full" && !*all) {
				continue
			}
			t.Run(filepath.Base(f.Dir)+"/"+c.Base(), func(t *testing.T) {
				text, err := os.ReadFile(c.Path)
				if err != nil {
					t.Fatal(err)
				}
				matches := func(r spectest.Result) bool {
					if c.Expect == "ok" {
						return !r.Violated()
					}
					return r.Violated() && r.Name == c.Violation
				}
				r := spectest.Check(t, f, c.Path, string(text), matches)
				if !matches(r) {
					t.Fatalf("expected %s %s, the checker found %s %s:\n%s", c.Expect, c.Violation, r.Status, r.Name, r.Output)
				}
				for _, p := range c.Plants {
					spectest.PlantedRun(t, f, c, p)
				}
			})
		}
	}
}

// ADR 0096, "Keeping a spec true": a change that touches a modelled function and nothing in its
// spec's folder fails, since the spec was not read against the new code.
func TestAChangeToAModelledFunctionChangesItsSpecToo(t *testing.T) {
	root := spectest.Root()
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if _, err := git("rev-parse", "HEAD"); err != nil {
		t.Skip("not a git checkout, so drift cannot be read:", err)
	}
	base := os.Getenv("BITES_SPECS_BASE")
	if base == "" {
		var err error
		if base, err = git("merge-base", "HEAD", "origin/master"); err != nil {
			base = "HEAD"
		}
	}
	for _, f := range folders(t) {
		name := filepath.Base(f.Dir)
		if _, err := git("merge-base", "--is-ancestor", f.README.Verified, "HEAD"); err != nil {
			t.Errorf("%s: Last verified names %s, which is not in HEAD's history; name a commit of this branch", name, f.README.Verified)
		}
		specRel, _ := filepath.Rel(root, f.Dir)
		diff, _ := git("diff", "--name-only", base, "--", specRel)
		untracked, _ := git("ls-files", "--others", "--exclude-standard", "--", specRel)
		specChanged := diff != "" || untracked != ""
		var moved []string
		for _, s := range f.README.Sources {
			old, err := git("show", base+":"+s.File)
			if err != nil {
				continue // the file is new since the base
			}
			now, err := os.ReadFile(filepath.Join(root, s.File))
			if err != nil {
				continue // reported by the folder test
			}
			for _, fn := range changedFuncs([]byte(old), now, s.Funcs) {
				moved = append(moved, s.File+" "+fn)
			}
		}
		if len(moved) > 0 && !specChanged {
			t.Errorf("%s: this change touches what the spec models (%s) and nothing in %s: read the spec against the code, update it where the code moved, run it, and move \"Last verified against the code\"", name, strings.Join(moved, ", "), specRel)
		}
		if f.README.Behind != "" {
			t.Logf("%s is behind its code: %s", name, f.README.Behind)
		}
		for _, s := range f.README.Sources {
			if log, _ := git("log", "--oneline", f.README.Verified+"..HEAD", "--", s.File); log != "" {
				t.Logf("%s: %s changed since the spec was last verified (%s):\n%s", name, s.File, f.README.Verified, log)
			}
		}
	}
}

// funcs maps each function of a Go file to its source, as "Func" and "Type.Method".
func funcs(src []byte) (map[string]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, d := range file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		name := fd.Name.Name
		if fd.Recv != nil {
			typ := fd.Recv.List[0].Type
			for {
				switch x := typ.(type) {
				case *ast.StarExpr:
					typ = x.X
					continue
				case *ast.IndexExpr:
					typ = x.X
					continue
				case *ast.IndexListExpr:
					typ = x.X
					continue
				}
				break
			}
			if id, ok := typ.(*ast.Ident); ok {
				name = id.Name + "." + name
			}
		}
		out[name] = string(src[fset.Position(fd.Pos()).Offset:fset.Position(fd.End()).Offset])
	}
	return out, nil
}

func missingFuncs(path string, want []string) ([]string, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(path, ".go") {
		return nil, nil
	}
	have, err := funcs(src)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, fn := range want {
		if _, ok := have[fn]; !ok {
			missing = append(missing, fn)
		}
	}
	return missing, nil
}

// changedFuncs lists the functions of want whose source differs between old and now; with want
// empty, the whole file is compared, around its leading and trailing space, since git's output
// reaches here trimmed and the file on disk ends in a newline.
func changedFuncs(old, now []byte, want []string) []string {
	if len(want) == 0 {
		if !bytes.Equal(bytes.TrimSpace(old), bytes.TrimSpace(now)) {
			return []string{"(the whole file)"}
		}
		return nil
	}
	a, err1 := funcs(old)
	b, err2 := funcs(now)
	if err1 != nil || err2 != nil {
		return []string{fmt.Sprint("(unreadable: ", err1, err2, ")")}
	}
	var out []string
	for _, fn := range want {
		if a[fn] != b[fn] {
			out = append(out, fn)
		}
	}
	return out
}
