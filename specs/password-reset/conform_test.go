// Package passwordreset checks a password reset beside a sign-in and the making of an API token
// against PasswordReset.tla (ADR 0096). The code is the application bites new -auth writes, so the
// test writes one, puts the driver of testdata in it and runs it there, and checks that what the
// rows hold after each step is a behaviour of the spec.
package passwordreset

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nevindra/bites/specs/spectest"
)

type step struct {
	Action string         `json:"action"`
	State  map[string]any `json:"state"`
}

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// application writes the application with sign-in and the driver into a folder of the test's.
func application(t *testing.T, f spectest.Folder) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "app")
	goCmd(t, spectest.Root(), nil, "run", "./cmd/bites", "new", "-local", spectest.Root(), "-auth", "example.com/spec", dir)
	driver, err := os.ReadFile(filepath.Join(f.Dir, "testdata", "drive_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "drive_test.go"), driver, 0o644); err != nil {
		t.Fatal(err)
	}
	goCmd(t, dir, nil, "mod", "tidy")
	return dir
}

func goCmd(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
}

// drive runs the driver in a new application: once for each order of runs, or, with no order, the
// seeded random ones. It checks every recorded run against the spec.
func drive(t *testing.T, f spectest.Folder, runs [][]string, random int) {
	t.Helper()
	dir := application(t, f)
	orders, err := json.Marshal(runs)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "runs.json")
	goCmd(t, dir, []string{"SPEC_ORDERS=" + string(orders), "SPEC_RANDOM=" + strings.Repeat("x", random), "SPEC_OUT=" + out},
		"test", "-count=1", "-run", "^TestDrive$", ".")
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var recorded [][]step
	if err := json.Unmarshal(b, &recorded); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != len(runs)+random {
		t.Fatalf("%d runs were recorded, want %d", len(recorded), len(runs)+random)
	}
	cfg := f.ConfigNamed(t, "PasswordReset.cfg")
	for _, r := range recorded {
		rec := &spectest.Recorder{}
		for _, s := range r {
			rec.Observe(s.Action, s.State)
		}
		spectest.Conform(t, f, cfg, rec)
	}
}

func needs(t *testing.T) spectest.Folder {
	t.Helper()
	spectest.Checker(t)
	if os.Getenv("BITES_PG_URL") == "" {
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped")
	}
	return folder(t)
}

// planted drives the code through the model's shortest run to the bug of plant.
func planted(t *testing.T, plant string) {
	f := needs(t)
	var order []string
	for _, s := range spectest.PlantedRun(t, f, f.ConfigNamed(t, "PasswordReset.cfg"), plant)[1:] {
		name, _, _ := strings.Cut(strings.Trim(s.Action, "<>"), " ")
		order = append(order, name)
	}
	drive(t, f, [][]string{order}, 0)
}

func TestASignInThatAResetOvertookLetsNoRequestIn(t *testing.T) { planted(t, "SessionChecksEpoch") }

func TestAResetAddsOneToTheEpoch(t *testing.T) { planted(t, "ResetBumpsEpoch") }

func TestATokenMadeWhileTheResetHoldsTheRowWaitsForIt(t *testing.T) { planted(t, "TokenLocksUser") }

func TestATokenAskedForBeforeTheResetIsNotMadeAfterIt(t *testing.T) {
	planted(t, "TokenChecksEpoch")
}

func TestRandomOrdersOfTheThreeRequestsAreBehavioursOfTheSpec(t *testing.T) {
	drive(t, needs(t), nil, 30)
}
