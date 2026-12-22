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
	findsWhatItAsksFor(t, "testdata/bad")
}

// findsWhatItAsksFor holds the findings of the package in dir to its "// want" comments: each one
// found, and nothing else.
func findsWhatItAsksFor(t *testing.T, dir string) {
	t.Helper()
	got, err := Run(context.Background(), dir, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	type expect struct{ check, part string }
	expected := map[string][]expect{}
	files, _ := filepath.Glob(dir + "/*.go")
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

// messages are the messages of one check's findings in the package in dir.
func messages(t *testing.T, dir, check string) []string {
	t.Helper()
	got, err := Run(context.Background(), dir, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range got {
		if f.Check == check {
			out = append(out, f.File+": "+f.Message)
		}
	}
	return out
}

func mentions(ms []string, part string) bool {
	return slices.ContainsFunc(ms, func(m string) bool { return strings.Contains(m, part) })
}

func TestInvalidAtWithFirstNameForAFirstNameMemberIsReportedUnderTheDefaultNaming(t *testing.T) {
	if ms := messages(t, "testdata/bad", CheckInvalidAt); !mentions(ms, `InvalidAt("body.firstName")`) {
		t.Errorf("no finding for body.firstName under snake_case: %q", ms)
	}
}

func TestInvalidAtWithFirstNamePassesUnderTheDefaultNaming(t *testing.T) {
	if ms := messages(t, "testdata/clean", CheckInvalidAt); len(ms) != 0 {
		t.Errorf("body.first_name is the wire name under snake_case: %q", ms)
	}
}

func TestUnderCamelCaseFirstNamePassesAndFirstNameWithAnUnderscoreIsReported(t *testing.T) {
	findsWhatItAsksFor(t, "testdata/camel")
}

func TestWithTwoNamingPoliciesInThePackagesTheLocationIsStillComparedFolded(t *testing.T) {
	findsWhatItAsksFor(t, "testdata/namings")
}

func TestInvalidInAHelperThatValidateCallsIsNotReported(t *testing.T) {
	if ms := messages(t, "testdata/clean", CheckInvalidOutsideValidate); len(ms) != 0 {
		t.Errorf("a helper Validate calls points into the Input: %q", ms)
	}
}

func TestInvalidInAFunctionNoValidateReachesIsReported(t *testing.T) {
	// stray and unrelated of calls.go, and the handler badCalls.
	if ms := messages(t, "testdata/bad", CheckInvalidOutsideValidate); len(ms) != 3 {
		t.Errorf("want 3 findings, got %q", ms)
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

func TestRetiredConfigMethodsInConfigLoadAreFlagged(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, src string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("stubconfig/go.mod", "module github.com/nevindra/bites/modules/config\n\ngo 1.27\n")
	write("stubconfig/config.go", `package config

type Sources struct{ Env []string }

func Load[T any](src Sources) (T, error) {
	var zero T
	return zero, nil
}
`)
	write("go.mod", `module example.com/cfgapp

go 1.27

require github.com/nevindra/bites/modules/config v0.0.0

replace github.com/nevindra/bites/modules/config => ./stubconfig
`)
	write("settings.go", `package cfgapp

import "github.com/nevindra/bites/modules/config"

type AppName string

func (AppName) Length() (int, int) { return 3, 20 }

type DBGroup struct {
	Host AppName `+"`env:\"DB_HOST\"`"+`
}

func (DBGroup) Defaults() map[string]string { return map[string]string{"Host": "localhost"} }

type Settings struct {
	DB DBGroup
}

func (Settings) Defaults() map[string]string  { return nil }
func (Settings) WireNames() map[string]string { return nil }

type CleanSettings struct {
	Listen string `+"`env:\"LISTEN\"`"+`
}

func (CleanSettings) Defaults() CleanSettings { return CleanSettings{Listen: ":8080"} }

func LoadAll() {
	_, _ = config.Load[Settings](config.Sources{})
	_, _ = config.Load[CleanSettings](config.Sources{})
}
`)
	got, err := Run(context.Background(), dir, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	wants := []string{
		`AppName has a Length method`,
		`DBGroup has a Defaults method`,
		`Settings has a Defaults method`,
		`Settings has a WireNames method`,
	}
	if len(got) != len(wants) {
		t.Fatalf("got %d findings, want %d:\n%v", len(got), len(wants), got)
	}
	for _, w := range wants {
		if !slices.ContainsFunc(got, func(f Finding) bool {
			return f.Check == CheckRetiredMethod && strings.Contains(f.Message, w)
		}) {
			t.Errorf("missing retired-method finding containing %q in:\n%v", w, got)
		}
	}
	for _, f := range got {
		if strings.Contains(f.Message, "CleanSettings") {
			t.Errorf("false positive on CleanSettings: %s", f)
		}
		if strings.Contains(f.Message, "WireNames") && !strings.Contains(f.Message, `env:"..."`) {
			t.Errorf("config WireNames finding should mention env/flag tags: %s", f)
		}
	}
}

func TestContextCauseIgnoresNonHTTPPackagesAndJobsErrStopping(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, src string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("stubpgjobs/go.mod", "module github.com/nevindra/bites/modules/pg/jobs\n\ngo 1.27\n")
	write("stubpgjobs/jobs.go", `package jobs

import "errors"

var ErrStopping = errors.New("stopping")
`)
	write("go.mod", `module example.com/causeapp

go 1.27

require github.com/nevindra/bites/modules/pg/jobs v0.0.0

replace github.com/nevindra/bites/modules/pg/jobs => ./stubpgjobs
`)
	write("worker/worker.go", `package worker

import (
	"context"
	"errors"

	pgjobs "github.com/nevindra/bites/modules/pg/jobs"
)

func RunJob(ctx context.Context) error {
	if context.Cause(ctx) == pgjobs.ErrStopping {
		return nil
	}
	if errors.Is(context.Cause(ctx), pgjobs.ErrStopping) {
		return nil
	}
	return context.Cause(ctx)
}
`)
	got, err := Run(context.Background(), dir, []string{"./..."})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range got {
		t.Errorf("unexpected finding in non-HTTP/jobs package: %s", f)
	}
}
