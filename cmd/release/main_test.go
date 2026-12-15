package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fixture is a repository of a core and two modules, b requiring a, all committed, with the
// requires at the version pinned.
func fixture(t *testing.T, pinned string) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/r\n\ngo 1.27\n")
	write("modules/a/go.mod", "module example.com/r/modules/a\n\ngo 1.27\n\nrequire example.com/r "+pinned+"\n")
	write("modules/b/go.mod", "module example.com/r/modules/b\n\ngo 1.27\n\nrequire (\n\texample.com/r "+pinned+"\n\texample.com/r/modules/a "+pinned+"\n)\n")
	commitAll(t, root, "x", true)
	return root
}

func commitAll(t *testing.T, root, msg string, init bool) {
	t.Helper()
	var steps [][]string
	if init {
		steps = append(steps, []string{"init", "-q"})
	}
	steps = append(steps, []string{"add", "."}, []string{"-c", "commit.gpgsign=false", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", msg})
	for _, args := range steps {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
	}
}

func tags(t *testing.T, root string) string {
	t.Helper()
	b, err := git(root, "tag", "-l", "--sort=refname")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(b)
}

func TestTheDryRunPrintsTheTagsInDependencyOrderAndCreatesNone(t *testing.T) {
	root := fixture(t, "v1.0.0")
	var out bytes.Buffer
	if err := run(root, "v1.0.0", false, false, &out); err != nil {
		t.Fatal(err)
	}
	want := "git tag v1.0.0\n  git tag modules/a/v1.0.0\n  git tag modules/b/v1.0.0\n"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("plan:\n%s", out.String())
	}
	if got := tags(t, root); got != "" {
		t.Fatalf("a dry run created tags: %s", got)
	}
}

func TestCreateTagsTheCoreFirstThenEachModuleAfterTheModulesItRequires(t *testing.T) {
	root := fixture(t, "v1.0.0")
	var out bytes.Buffer
	if err := run(root, "v1.0.0", false, true, &out); err != nil {
		t.Fatal(err)
	}
	if got := tags(t, root); got != "modules/a/v1.0.0\nmodules/b/v1.0.0\nv1.0.0" {
		t.Fatalf("tags: %q", got)
	}
	o := out.String()
	if !strings.HasPrefix(o, "tagging version v1.0.0 at commit ") {
		t.Fatalf("the version is not stated before the tags: %s", o)
	}
	if strings.Index(o, "created v1.0.0") > strings.Index(o, "created modules/a/v1.0.0") || strings.Index(o, "created modules/a/") > strings.Index(o, "created modules/b/") {
		t.Fatalf("order: %s", o)
	}
}

func TestAVersionThatAlreadyExistsIsRefusedAndNothingIsTagged(t *testing.T) {
	root := fixture(t, "v1.0.0")
	if _, err := git(root, "tag", "modules/b/v1.0.0"); err != nil {
		t.Fatal(err)
	}
	err := run(root, "v1.0.0", false, true, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "already exists (modules/b/v1.0.0)") {
		t.Fatalf("err = %v", err)
	}
	if got := tags(t, root); got != "modules/b/v1.0.0" {
		t.Fatalf("tags: %q", got)
	}
}

func TestADirtyTreeIsRefusedAndNothingIsTagged(t *testing.T) {
	root := fixture(t, "v1.0.0")
	if err := os.WriteFile(filepath.Join(root, "new.go"), []byte("package r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := run(root, "v1.0.0", false, true, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "uncommitted changes") || !strings.Contains(err.Error(), "new.go") {
		t.Fatalf("err = %v", err)
	}
	if got := tags(t, root); got != "" {
		t.Fatalf("tags: %q", got)
	}
}

func TestAModuleThatRequiresAnotherVersionIsRefusedUntilPinWritesTheLines(t *testing.T) {
	root := fixture(t, "v0.0.0-20260101000000-abcdefabcdef")
	err := run(root, "v1.0.0", false, true, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "modules/b requires example.com/r/modules/a at v0.0.0-20260101000000-abcdefabcdef, not v1.0.0") {
		t.Fatalf("err = %v", err)
	}
	if err := run(root, "v1.0.0", true, false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := tags(t, root); got != "" {
		t.Fatalf("-pin created tags: %q", got)
	}
	b, _ := os.ReadFile(filepath.Join(root, "modules", "b", "go.mod"))
	if !strings.Contains(string(b), "example.com/r/modules/a v1.0.0") || !strings.Contains(string(b), "example.com/r v1.0.0") {
		t.Fatalf("go.mod:\n%s", b)
	}
	// the pinned files are uncommitted, so the tags are refused until they are committed
	if err := run(root, "v1.0.0", false, true, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("err = %v", err)
	}
	commitAll(t, root, "pin", false)
	if err := run(root, "v1.0.0", false, true, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
}

func TestAReplaceOfAModuleOfTheRepositoryIsRefused(t *testing.T) {
	root := fixture(t, "v1.0.0")
	p := filepath.Join(root, "modules", "a", "go.mod")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, append(b, []byte("\nreplace example.com/r => ../..\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, root, "y", false)
	err := run(root, "v1.0.0", false, true, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "modules/a still replaces example.com/r") {
		t.Fatalf("err = %v", err)
	}
}

func TestAVersionThatIsNotMajorMinorPatchIsRefused(t *testing.T) {
	for _, v := range []string{"1.0.0", "v1.0", "latest", "v1.0.0+x", ""} {
		if err := run(".", v, false, false, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "is not a version") {
			t.Errorf("%q: err = %v", v, err)
		}
	}
}

func TestPinWritesTheVersionIntoAnExampleAndKeepsItsReplacesAndAnExampleIsNeverTagged(t *testing.T) {
	root := fixture(t, "v1.0.0")
	gm := filepath.Join(root, "examples", "shop", "go.mod")
	if err := os.MkdirAll(filepath.Dir(gm), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "module example.com/r/examples/shop\n\ngo 1.27\n\nrequire (\n\texample.com/other v1.2.3\n\texample.com/r v0.0.0\n\texample.com/r/modules/a v0.0.0\n)\n\nreplace (\n\texample.com/r => ../..\n\texample.com/r/modules/a => ../../modules/a\n)\n"
	if err := os.WriteFile(gm, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, root, "example", false)

	err := run(root, "v1.0.0", false, true, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "examples/shop requires example.com/r at v0.0.0, not v1.0.0") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "replaces") {
		t.Fatalf("an example's replace lines are refused: %v", err)
	}
	if err := run(root, "v1.0.0", true, false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(gm)
	for _, want := range []string{"example.com/other v1.2.3", "example.com/r v1.0.0", "example.com/r/modules/a v1.0.0", "example.com/r => ../..", "example.com/r/modules/a => ../../modules/a"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("go.mod has no %q:\n%s", want, b)
		}
	}
	commitAll(t, root, "pin", false)
	if err := run(root, "v1.0.0", false, true, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := tags(t, root); got != "modules/a/v1.0.0\nmodules/b/v1.0.0\nv1.0.0" {
		t.Fatalf("tags: %q", got)
	}
}
