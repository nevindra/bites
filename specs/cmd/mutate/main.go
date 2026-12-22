// Command mutate brings back, one at a time, each bug a spec folder plants, and runs the test that
// must then fail (ADR 0096, "Each plant has a mutation of the code"): it runs the test of
// mutations.json on the code as it is, applies the mutation's edits, runs the test again, and
// restores the code. A mutation is caught only when the test passed before the edits and fails
// with them by an assertion of its own (t.Error, t.Fatal) in the test the mutation names or in
// one of its subtests. A skip, a build failure, a panic, a timeout, a failure elsewhere and a
// service that cannot be reached are not a catch. A mutation that is not caught is an error, and
// so is one whose text is no longer found exactly once.
//
//	cd specs && BITES_PG_URL=postgres://... go run ./cmd/mutate pgjobs-lease [more folders]
//
// It exits 1 when a mutation is not caught or cannot be applied, and restores every file it
// edited, on an interrupt too.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/nevindra/bites/specs/spectest"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./cmd/mutate <spec folder> ... (such as pgjobs-lease)")
		os.Exit(2)
	}
	root := spectest.Root()
	c := newChecker(root, goTest(root))
	failed := false
	for _, name := range os.Args[1:] {
		f, err := spectest.Load(filepath.Join(root, "specs", name))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			failed = true
			continue
		}
		if len(f.Mutations) == 0 {
			fmt.Fprintf(os.Stderr, "%s: no mutation in mutations.json\n", name)
			failed = true
		}
		for _, m := range f.Mutations {
			if why, out := c.check(m); why != "" {
				fmt.Printf("FAIL  %s %s (%s in %s): %s\n%s", name, m.Plant, m.Test.Run, m.Test.Dir, why, out)
				failed = true
			} else {
				fmt.Printf("ok    %s %s: the test fails with the bug back\n", name, m.Plant)
			}
		}
	}
	if failed {
		os.Exit(1)
	}
}

// A runner runs the test named run of the package in dir and returns what `go test -json`
// printed; its error is go test's exit status.
type runner func(dir, run string) ([]byte, error)

func goTest(root string) runner {
	return func(dir, run string) ([]byte, error) {
		cmd := exec.Command("go", "test", "-json", "-count=1", "-run", pattern(run), ".")
		cmd.Dir = filepath.Join(root, dir)
		return cmd.CombinedOutput()
	}
}

// pattern is the -run argument that matches the test named run and no other: go test splits it
// at each "/" and matches one level of subtests with each part.
func pattern(run string) string {
	parts := strings.Split(run, "/")
	for i, p := range parts {
		parts[i] = "^" + regexp.QuoteMeta(p) + "$"
	}
	return strings.Join(parts, "/")
}

// checker checks mutations. It runs each test once on the code as it is, however many mutations
// name it.
type checker struct {
	root     string
	test     runner
	baseline map[[2]string]result
}

// result is why a run is not what it had to be, "" when it is, and what go test printed.
type result struct{ why, out string }

func newChecker(root string, test runner) *checker {
	return &checker{root: root, test: test, baseline: map[[2]string]result{}}
}

// check says why m is not caught, "" when it is, with what go test printed.
func (c *checker) check(m spectest.Mutation) (why, out string) {
	key := [2]string{m.Test.Dir, m.Test.Run}
	before, ran := c.baseline[key]
	if !ran {
		b, err := c.test(m.Test.Dir, m.Test.Run)
		before = result{green(m.Test.Run, b, err), read(m.Test.Run, b).text}
		c.baseline[key] = before
	}
	if before.why != "" {
		return "the unmutated test is not green, so a failure with the bug back would say nothing: " + before.why, before.out
	}

	saved := map[string][]byte{}
	restore := func() {
		for p, b := range saved {
			os.WriteFile(p, b, 0o644)
		}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	go func() {
		if _, ok := <-sig; ok {
			restore()
			os.Exit(130)
		}
	}()
	defer restore()
	for _, e := range m.Edits {
		p := filepath.Join(c.root, e.File)
		cur, err := os.ReadFile(p)
		if err != nil {
			return err.Error(), ""
		}
		if _, ok := saved[p]; !ok {
			saved[p] = cur
		}
		if n := bytes.Count(cur, []byte(e.Find)); n != 1 {
			return fmt.Sprintf("its text is found %d times in %s, want once: move the mutation with the code", n, e.File), ""
		}
		if err := os.WriteFile(p, bytes.Replace(cur, []byte(e.Find), []byte(e.Replace), 1), 0o644); err != nil {
			return err.Error(), ""
		}
	}
	b, _ := c.test(m.Test.Dir, m.Test.Run)
	if why := killed(m.Test.Run, b); why != "" {
		return why, read(m.Test.Run, b).text
	}
	return "", ""
}

// event is one line of `go test -json`.
type event struct {
	Action      string
	Test        string `json:",omitempty"`
	Output      string `json:",omitempty"`
	OutputType  string `json:",omitempty"` // "error" and "error-continue" for the lines of t.Error and t.Fatal
	FailedBuild string `json:",omitempty"`
}

// report is what the output of one run says about the test named to it.
type report struct {
	noBuild  bool
	passed   bool     // the named test
	failed   bool     // the named test or a subtest of it
	skipped  bool     // the named test itself; a part of it may skip on purpose
	asserted string   // what t.Error and t.Fatal printed in the named test and its subtests
	others   []string // the failed tests that are neither it, a part of it, nor hold it
	text     string   // everything printed, as go test without -json shows it
}

func read(name string, out []byte) (r report) {
	var asserted, text strings.Builder
	ran, partPassed := false, false
	for _, line := range bytes.SplitAfter(out, []byte("\n")) {
		var e event
		if json.Unmarshal(line, &e) != nil || e.Action == "" {
			text.Write(line)
			continue
		}
		text.WriteString(e.Output)
		under := e.Test == name || strings.HasPrefix(e.Test, name+"/")
		switch {
		case e.Action == "build-fail" || e.FailedBuild != "":
			r.noBuild = true
		case e.Action == "output" && under && strings.HasPrefix(e.OutputType, "error"):
			asserted.WriteString(e.Output)
		case e.Action == "run" && e.Test == name:
			ran = true
		case e.Action == "skip" && e.Test == name:
			r.skipped = true
		case e.Action == "pass" && e.Test == name:
			r.passed = true
		case e.Action == "pass" && under:
			partPassed = true
		case e.Action == "fail" && under:
			r.failed = true
		case e.Action == "fail" && e.Test != "" && !strings.HasPrefix(name, e.Test+"/"):
			r.others = append(r.others, e.Test)
		}
	}
	// A name such as "TestP/redis" may be no test of its own, only the start of the names of the
	// subtests "redis/seed=1", "redis/seed=2" that P runs: it passed when they did.
	r.passed = !r.failed && (r.passed || !ran && partPassed)
	r.asserted, r.text = asserted.String(), text.String()
	return r
}

// green says why the run of the unmutated code is not one that ran the test and passed, "" when
// it is.
func green(name string, out []byte, exit error) string {
	switch r := read(name, out); {
	case r.noBuild:
		return "it did not build"
	case r.failed:
		return "it fails"
	case r.skipped:
		return "it skipped: set the URL of the service it needs"
	case !r.passed:
		return "no test of that name ran and passed"
	case exit != nil:
		return "go test: " + exit.Error()
	}
	return ""
}

// unreached are what a test prints when a service it needs is not there, which says nothing about
// the bug that was brought back.
var unreached = []string{
	"cannot reach the database",
	"failed to connect to", // pgx
	"a missing service is a failure",
	"does not answer PING",
	"does not answer a PING",
	"no servers available", // NATS
}

// killed says why the run with the bug back does not show that the test guards it, "" when it
// does: the named test failed, by an assertion of its own.
func killed(name string, out []byte) string {
	r := read(name, out)
	switch {
	case r.noBuild:
		return "the mutated code did not build, so no test ran against it"
	case r.skipped:
		return "the test did not run against the mutation: it skipped"
	case r.passed:
		return "the test passed with the bug back, so it does not guard it"
	case !r.failed && len(r.others) > 0:
		return "the failure is not in the named test but in " + strings.Join(r.others, ", ")
	case !r.failed && !strings.Contains(r.text, "=== RUN") && !strings.Contains(r.text, "panic:"):
		return "no test of that name ran"
	case !r.failed:
		return "the run failed and the named test did not: TestMain, a setup outside it, a timeout or an exit"
	case r.asserted == "":
		return "the test failed without an assertion of its own (a panic), which does not show that it checks the guard"
	case slices.ContainsFunc(unreached, func(s string) bool { return strings.Contains(r.asserted, s) }):
		return "the test failed because a service could not be reached, not because of the bug"
	}
	return ""
}
