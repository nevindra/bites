package jobs_test

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// otherJobs is the twin of this package, as seen from here. It is there in a checkout of the
// repository and not in a copy of this module alone.
const otherJobs = "../../sqlite/jobs"

// testNames are the Test functions of the test files in dir.
func testNames(t *testing.T, dir string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, file := range files {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") && fn.Name.Name != "TestMain" {
				names[fn.Name.Name] = true
			}
		}
	}
	return names
}

// testdata/twin_tests.golden has a line for each Test function of modules/sqlite/jobs:
//
//	Name            this package has a test of that name
//	Name = Ours     the test Ours of this package holds the same promise
//	Name - reason   no test here holds it, and why ("gap:" when one should)
//
// A test added to either package fails here until it has a counterpart or its line says why.
func TestThePgAndSqliteJobsPackagesHaveTheSameTestsOrSayWhyNot(t *testing.T) {
	file, err := os.Open("testdata/twin_tests.golden")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	here, listed := testNames(t, "."), map[string]bool{}
	for s := bufio.NewScanner(file); s.Scan(); {
		line := s.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, rest, _ := strings.Cut(line, " ")
		if listed[name] {
			t.Errorf("%s is listed twice", name)
		}
		listed[name] = true
		switch {
		case rest == "":
			if !here[name] {
				t.Errorf("%s of sqlite/jobs has no test of that name here: write it, or say \"= Ours\" or \"- why not\" after it in testdata/twin_tests.golden", name)
			}
		case strings.HasPrefix(rest, "= "):
			if ours := rest[2:]; !here[ours] {
				t.Errorf("%s is listed as held by %s, which is not a test of this package", name, ours)
			}
		case strings.HasPrefix(rest, "- ") && len(rest) > 2:
			if here[name] {
				t.Errorf("%s has a reason for having no counterpart, and this package has a test of that name: drop the reason", name)
			}
		default:
			t.Errorf("testdata/twin_tests.golden: %q is not a name, \"Name = Ours\" or \"Name - reason\"", line)
		}
	}
	if _, err := os.Stat(otherJobs); err != nil {
		t.Logf("%s is not here, so the list is not compared with it", otherJobs)
		return
	}
	there := testNames(t, otherJobs)
	for _, name := range slices.Sorted(maps.Keys(there)) {
		if !listed[name] {
			t.Errorf("sqlite/jobs has %s, which testdata/twin_tests.golden does not list: add a line for it", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		if !there[name] {
			t.Errorf("testdata/twin_tests.golden lists %s, which sqlite/jobs no longer has: drop the line", name)
		}
	}
}

// twin_test.go is one suite that both packages run, each with its own constructor. The place for
// it that needs no copy (an exported suite, or a module both import) is not decided, so it is two
// files held to be one.
func TestTheTwinTestsOfPgAndSqliteJobsAreTheSame(t *testing.T) {
	ours, err := os.ReadFile("twin_test.go")
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := os.ReadFile(filepath.Join(otherJobs, "twin_test.go"))
	if os.IsNotExist(err) {
		t.Skipf("%s is not here, so the two files cannot be compared", otherJobs)
	}
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.ReplaceAll(string(theirs), "modules/sqlite/jobs\"", "modules/pg/jobs\""); got != string(ours) {
		t.Fatalf("twin_test.go differs from the one of sqlite/jobs beyond the import path: change both the same way")
	}
}
