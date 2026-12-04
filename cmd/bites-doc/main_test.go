package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// run is bites-doc built from this checkout and run with args, answering its exit code and output.
func run(t *testing.T, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command("go", append([]string{"run", "."}, args...)...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), string(out)
	}
	t.Fatal(err)
	return 0, ""
}

func TestCheckExitsOneSayingWhatToRunWhenTheGeneratedFileIsStaleAndZeroWhenItIsCurrent(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command on PATH")
	}
	dir := t.TempDir()
	src := "package a\n\ntype T struct {\n\t// A is a.\n\tA int\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := run(t, "-dir", dir, "-check"); code != 1 || !strings.Contains(out, "is missing") || !strings.Contains(out, "go generate") {
		t.Fatalf("a missing file: exit %d\n%s", code, out)
	}
	if code, out := run(t, "-dir", dir); code != 0 {
		t.Fatalf("writing: exit %d\n%s", code, out)
	}
	if code, out := run(t, "-dir", dir, "-check"); code != 0 {
		t.Fatalf("a current file: exit %d\n%s", code, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(strings.Replace(src, "A is a.", "A is something else.", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := run(t, "-dir", dir, "-check"); code != 1 || !strings.Contains(out, "T.Descriptions has other text") {
		t.Fatalf("a stale file: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "bites_descriptions_gen.go")); err != nil {
		t.Fatal("-check wrote or removed the file")
	}
}
