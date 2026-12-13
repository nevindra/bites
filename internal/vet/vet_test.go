package vet

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var want = regexp.MustCompile(`// want (\S+) "(.*)"$`)

func TestEveryFindingIsOneTheFixtureAsksForAndEveryOneItAsksForIsFound(t *testing.T) {
	got, err := Run(context.Background(), "testdata/bad", []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	type expect struct{ check, part string }
	expected := map[string][]expect{}
	files, _ := filepath.Glob("testdata/bad/*.go")
	for _, f := range files {
		in, err := os.Open(f)
		if err != nil {
			t.Fatal(err)
		}
		s := bufio.NewScanner(in)
		for line := 1; s.Scan(); line++ {
			if m := want.FindStringSubmatch(s.Text()); m != nil {
				key := fmt.Sprintf("%s:%d", filepath.Base(f), line)
				expected[key] = append(expected[key], expect{m[1], strings.ReplaceAll(m[2], `\"`, `"`)})
			}
		}
		in.Close()
	}
	for _, f := range got {
		key := fmt.Sprintf("%s:%d", f.File, f.Line)
		i := slices.IndexFunc(expected[key], func(e expect) bool { return e.check == f.Check && strings.Contains(f.Message, e.part) })
		if i < 0 {
			t.Errorf("a finding nothing asked for: %s", f)
			continue
		}
		expected[key] = slices.Delete(expected[key], i, i+1)
	}
	for key, es := range expected {
		for _, e := range es {
			t.Errorf("%s: no %s finding containing %q", key, e.check, e.part)
		}
	}
}

func TestAnIdiomaticAppHasNoFindings(t *testing.T) {
	got, err := Run(context.Background(), "testdata/clean", []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range got {
		t.Errorf("a finding in a clean app: %s", f)
	}
}

func TestAPackageThatDoesNotCompileIsAnErrorAndNotAPass(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/broken\n\ngo 1.27\n")
	write("x.go", "package broken\n\nfunc f() { undefined() }\n")
	if _, err := Run(context.Background(), dir, nil); err == nil || !strings.Contains(err.Error(), "undefined") {
		t.Errorf("err = %v, want one naming the compile error", err)
	}
}
