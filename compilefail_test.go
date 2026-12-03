package bites_test

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The compile-fail programs: a mistake the types make impossible to write is held like a refusal
// (ADR 0007), by a program that must fail `go build` with the error an agent will read. Each
// folder under testdata/compilefail is one program of package main that imports bites. The line
// that must not compile ends with a comment
//
//	app.Get("/", hello) // ERROR "does not match inferred type"
//
// whose quoted string is a regular expression the compiler's message on that line must match.
// Every ERROR comment must be matched by an error on its line, and every error the build reports
// must sit on a line with an ERROR comment that matches it, so a program that fails for another
// reason (a typo, a missing import) fails the test instead of passing it. The build runs with
// -gcflags=-e, so every error is reported, not the first ten.

// errorComment is the ERROR comment of a line: its quoted regular expression.
var errorComment = regexp.MustCompile(`//\s*ERROR\s+("(?:[^"\\]|\\.)*")\s*$`)

// buildError is one line of the go command's output that reports a compile error.
var buildError = regexp.MustCompile(`^(.+\.go):(\d+):(?:\d+:)? (.*)$`)

func TestEveryProgramUnderCompilefailFailsToBuildWithTheErrorsItsCommentsName(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go binary on PATH, so the programs under testdata/compilefail, which must fail go build, are not built: " + err.Error())
	}
	if testing.Short() {
		t.Skip("building the programs under testdata/compilefail runs the go command")
	}
	entries, err := os.ReadDir(filepath.Join("testdata", "compilefail"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join("testdata", "compilefail", name)
			wants := errorComments(t, dir)
			if len(wants) == 0 {
				t.Fatalf("%s has no // ERROR comment: end the line that must fail to compile with // ERROR \"the message, as a regular expression\"", dir)
			}
			cmd := exec.Command(gobin, "build", "-gcflags=-e", "-o", os.DevNull, "./"+filepath.ToSlash(dir))
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("%s built, but it must fail to compile where its ERROR comments say", dir)
			}
			matched := map[string]bool{}
			reported := 0
			sc := bufio.NewScanner(strings.NewReader(string(out)))
			for sc.Scan() {
				m := buildError.FindStringSubmatch(sc.Text())
				if m == nil {
					continue
				}
				reported++
				at := filepath.Base(m[1]) + ":" + m[2]
				re, ok := wants[at]
				switch {
				case !ok:
					t.Errorf("%s: an error on a line with no ERROR comment: %s", dir, sc.Text())
				case !re.MatchString(m[3]):
					t.Errorf("%s: the error does not match its ERROR comment %q: %s", dir, re, sc.Text())
				default:
					matched[at] = true
				}
			}
			if reported == 0 {
				t.Fatalf("%s failed to build without a compile error the test can read:\n%s", dir, out)
			}
			for at, re := range wants {
				if !matched[at] {
					t.Errorf("%s: %s has an ERROR comment %q, and the build reported no error there; it said:\n%s", dir, at, re, out)
				}
			}
		})
	}
}

// errorComments reads the ERROR comments of the Go files of dir, by "file.go:line".
func errorComments(t *testing.T, dir string) map[string]*regexp.Regexp {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	wants := map[string]*regexp.Regexp{}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, l := range strings.Split(string(src), "\n") {
			m := errorComment.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			expr, err := strconv.Unquote(m[1])
			if err != nil {
				t.Fatalf("%s:%d: the ERROR comment's message is not a Go string: %v", f, i+1, err)
			}
			re, err := regexp.Compile(expr)
			if err != nil {
				t.Fatalf("%s:%d: the ERROR comment's message is not a regular expression: %v", f, i+1, err)
			}
			wants[filepath.Base(f)+":"+strconv.Itoa(i+1)] = re
		}
	}
	return wants
}
