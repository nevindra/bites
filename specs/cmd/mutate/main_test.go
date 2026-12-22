package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nevindra/bites/specs/spectest"
)

// stream is what `go test -json` prints, one event a line, so these tests read an outcome without
// running go test.
func stream(events ...event) []byte {
	var b []byte
	for _, e := range events {
		line, err := json.Marshal(e)
		if err != nil {
			panic(err)
		}
		b = append(append(b, line...), '\n')
	}
	return b
}

// failed is a test that ran, printed msg as an assertion and failed.
func failed(test, msg string) []event {
	return []event{
		{Action: "run", Test: test},
		{Action: "output", Test: test, OutputType: "error", Output: "    x_test.go:9: " + msg + "\n"},
		{Action: "output", Test: test, OutputType: "frame", Output: "--- FAIL: " + test + "\n"},
		{Action: "fail", Test: test},
	}
}

func passed(test string) []event {
	return []event{{Action: "run", Test: test}, {Action: "pass", Test: test}}
}

var packageFails = event{Action: "fail"}

func join(groups ...[]event) (out []event) {
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

func TestAMutationWhoseTestFailsBecauseTheDatabaseIsUnreachableIsNotCaught(t *testing.T) {
	for _, msg := range []string{
		"pgtest.Open: pg: cannot reach the database: dial tcp 127.0.0.1:1: connect: connection refused",
		"CI is set, so a missing service is a failure and not a skip: BITES_PG_URL names no Postgres",
		"Check = redis/cache: the server does not answer a PING, so the cache cannot work",
		"redis/session: Redis does not answer PING: EOF",
		"failed to connect to `user=postgres database=lane`: 127.0.0.1:1: dial error",
		"natsbroker: nats: no servers available for connection",
	} {
		out := stream(append(failed("TestX", msg), packageFails)...)
		if why := killed("TestX", out); !strings.Contains(why, "service could not be reached") {
			t.Errorf("killed() = %q for a test that failed with %q, want a refusal that says a service could not be reached", why, msg)
		}
	}
}

func TestAFailureInAnotherTestThanTheNamedOneIsNotAKill(t *testing.T) {
	for name, out := range map[string][]byte{
		"another test fails":                                   stream(join(passed("TestX"), failed("TestY", "broken"), []event{packageFails})...),
		"TestMain or setup fails":                              stream(event{Action: "output", Output: "panic: setup\n"}, packageFails),
		"a test with a longer name fails":                      stream(append(failed("TestXAndMore", "broken"), packageFails)...),
		"the parent of the named subtest fails before it runs": stream(append(failed("TestP", "setup"), packageFails)...),
	} {
		run := "TestX"
		if strings.Contains(name, "subtest") {
			run = "TestP/sub"
		}
		if why := killed(run, out); why == "" {
			t.Errorf("%s: killed(%q) says the mutation is caught", name, run)
		}
	}
}

func TestAPanicOrATimeoutInTheNamedTestIsNotAKill(t *testing.T) {
	for name, out := range map[string][]byte{
		"a panic": stream(
			event{Action: "run", Test: "TestX"},
			event{Action: "output", Test: "TestX", OutputType: "frame", Output: "--- FAIL: TestX (0.00s)\n"},
			event{Action: "output", Test: "TestX", Output: "panic: boom [recovered, repanicked]\n"},
			event{Action: "fail", Test: "TestX"}, packageFails),
		"a timeout": stream(
			event{Action: "run", Test: "TestX"},
			event{Action: "output", Test: "TestX", Output: "panic: test timed out after 10m0s\n"},
			packageFails),
		"an exit": stream(event{Action: "run", Test: "TestX"}, packageFails),
	} {
		if why := killed("TestX", out); why == "" {
			t.Errorf("%s: killed() says the mutation is caught", name)
		}
	}
}

func TestAnAssertionOfTheNamedTestOrOfItsSubtestIsAKill(t *testing.T) {
	sub := stream(join(
		[]event{{Action: "run", Test: "TestP"}},
		failed("TestP/sub/deeper", "want 1, got 2"),
		[]event{{Action: "fail", Test: "TestP/sub"}, {Action: "fail", Test: "TestP"}, packageFails})...)
	for run, out := range map[string][]byte{
		"TestX":     stream(append(failed("TestX", "want 1, got 2"), packageFails)...),
		"TestP":     sub,
		"TestP/sub": sub,
	} {
		if why := killed(run, out); why != "" {
			t.Errorf("killed(%q) = %q, want a kill", run, why)
		}
	}
}

func TestAPassingOrSkippedTestOrABrokenBuildIsNotAKill(t *testing.T) {
	for want, out := range map[string][]byte{
		"passed with the bug back": stream(append(passed("TestX"), event{Action: "pass"})...),
		"skipped":                  stream(event{Action: "run", Test: "TestX"}, event{Action: "skip", Test: "TestX"}, event{Action: "pass"}),
		"did not build":            stream(event{Action: "build-output", Output: "x.go:1: undefined: y\n"}, event{Action: "build-fail"}, event{Action: "fail", FailedBuild: "p"}),
		"no test of that name":     stream(event{Action: "output", Output: "testing: warning: no tests to run\n"}, event{Action: "pass"}),
	} {
		if why := killed("TestX", out); !strings.Contains(why, want) {
			t.Errorf("killed() = %q, want it to say %q", why, want)
		}
	}
}

func TestAMutationIsRefusedWhenTheUnmutatedTestIsNotGreen(t *testing.T) {
	exit := errors.New("exit status 1")
	for name, run := range map[string]struct {
		out []byte
		err error
	}{
		"it fails":        {stream(append(failed("TestX", "flake"), packageFails)...), exit},
		"it skips":        {stream(event{Action: "run", Test: "TestX"}, event{Action: "skip", Test: "TestX"}), nil},
		"a subtest fails": {stream(append(failed("TestX/redis", "flake"), packageFails)...), exit},
		"it is gone":      {stream(event{Action: "pass"}), nil},
		"go fails":        {stream(passed("TestX")...), exit},
	} {
		root := t.TempDir()
		file := filepath.Join(root, "code.go")
		if err := os.WriteFile(file, []byte("guard\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runs := 0
		c := newChecker(root, func(dir, test string) ([]byte, error) { runs++; return run.out, run.err })
		why, _ := c.check(mutation(t, "TestX"))
		if !strings.Contains(why, "unmutated test is not green") || runs != 1 {
			t.Errorf("%s: check() = %q after %d runs, want the mutation refused after the unmutated run alone", name, why, runs)
		}
	}
}

// A conformance test skips the planted runs its code cannot play, and a test may name the subtests
// of one store by the start of their names.
func TestATestThatSkipsAPartOfItselfOrIsOnlyTheStartOfItsSubtestsNamesIsGreen(t *testing.T) {
	for run, out := range map[string][]byte{
		"TestX": stream(
			event{Action: "run", Test: "TestX"}, event{Action: "run", Test: "TestX/heartbeat"},
			event{Action: "skip", Test: "TestX/heartbeat"}, event{Action: "pass", Test: "TestX"}),
		"TestP/redis": stream(join(
			[]event{{Action: "run", Test: "TestP"}}, passed("TestP/redis/seed=1"), passed("TestP/redis/seed=2"),
			[]event{{Action: "pass", Test: "TestP"}})...),
	} {
		if why := green(run, out, nil); why != "" {
			t.Errorf("green(%q) = %q", run, why)
		}
	}
	bug := stream(join([]event{{Action: "run", Test: "TestP"}}, failed("TestP/redis/seed=2", "want 1"), []event{{Action: "fail", Test: "TestP"}, packageFails})...)
	if why := killed("TestP/redis", bug); why != "" {
		t.Errorf("killed(TestP/redis) = %q, want a kill", why)
	}
}

func TestAMutationIsRunWithTheGuardOutAndTheCodeIsRestored(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "code.go")
	if err := os.WriteFile(file, []byte("guard\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var saw []string
	c := newChecker(root, func(dir, test string) ([]byte, error) {
		b, _ := os.ReadFile(file)
		saw = append(saw, string(b))
		if string(b) == "guard\n" {
			return stream(passed("TestX")...), nil
		}
		return stream(append(failed("TestX", "the guard is gone"), packageFails)...), errors.New("exit status 1")
	})
	for range 2 {
		if why, out := c.check(mutation(t, "TestX")); why != "" {
			t.Fatalf("check() = %q:\n%s", why, out)
		}
	}
	if got := strings.Join(saw, ""); got != "guard\nnone\nnone\n" {
		t.Errorf("go test saw %q, want the unmutated code once and then each mutation", saw)
	}
	if b, _ := os.ReadFile(file); string(b) != "guard\n" {
		t.Errorf("the code is left as %q", b)
	}
}

func mutation(t *testing.T, run string) spectest.Mutation {
	var m spectest.Mutation
	m.Plant, m.Test.Dir, m.Test.Run = "Guard", ".", run
	m.Edits = []spectest.Edit{{File: "code.go", Find: "guard", Replace: "none"}}
	return m
}

func TestTheRunPatternMatchesTheNamedTestAlone(t *testing.T) {
	for run, want := range map[string]string{
		"TestX":                        `^TestX$`,
		"TestP/SqliteMigrateRun.cfg/G": `^TestP$/^SqliteMigrateRun\.cfg$/^G$`,
	} {
		if got := pattern(run); got != want {
			t.Errorf("pattern(%q) = %q, want %q", run, got, want)
		}
	}
}
