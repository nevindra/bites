package grpcbites_test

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

// The compile-fail programs of the module, held as the core holds its own (compilefail_test.go at
// the root): each folder under testdata/compilefail is a program that must fail go build, every
// line that must not compile ends with // ERROR "regexp", and every error the build reports must
// sit on such a line and match it.

var (
	errorComment = regexp.MustCompile(`//\s*ERROR\s+("(?:[^"\\]|\\.)*")\s*$`)
	buildError   = regexp.MustCompile(`^(.+\.go):(\d+):(?:\d+:)? (.*)$`)
)

func TestEveryProgramUnderCompilefailFailsToBuildWithTheErrorsItsCommentsName(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go binary on PATH, so the programs under testdata/compilefail are not built: " + err.Error())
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
		dir := filepath.Join("testdata", "compilefail", e.Name())
		t.Run(e.Name(), func(t *testing.T) {
			wants := map[string]*regexp.Regexp{}
			files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
			for _, f := range files {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				for i, l := range strings.Split(string(b), "\n") {
					if m := errorComment.FindStringSubmatch(l); m != nil {
						pat, err := strconv.Unquote(m[1])
						if err != nil {
							t.Fatalf("%s:%d: %v", f, i+1, err)
						}
						wants[filepath.Base(f)+":"+strconv.Itoa(i+1)] = regexp.MustCompile(pat)
					}
				}
			}
			if len(wants) == 0 {
				t.Fatalf("%s has no // ERROR comment", dir)
			}
			out, err := exec.Command(gobin, "build", "-gcflags=-e", "-o", os.DevNull, "./"+filepath.ToSlash(dir)).CombinedOutput()
			if err == nil {
				t.Fatalf("%s built, but it must fail to compile where its ERROR comments say", dir)
			}
			matched := map[string]bool{}
			sc := bufio.NewScanner(strings.NewReader(string(out)))
			for sc.Scan() {
				m := buildError.FindStringSubmatch(sc.Text())
				if m == nil {
					continue
				}
				at := filepath.Base(m[1]) + ":" + m[2]
				re, ok := wants[at]
				switch {
				case !ok:
					t.Errorf("an error on a line with no ERROR comment: %s", sc.Text())
				case !re.MatchString(m[3]):
					t.Errorf("the error does not match its ERROR comment %q: %s", re, sc.Text())
				default:
					matched[at] = true
				}
			}
			for at := range wants {
				if !matched[at] {
					t.Errorf("%s: no error on this line, but its ERROR comment wants one; the build said:\n%s", at, out)
				}
			}
		})
	}
}
