package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// newApp runs bites new with args and answers its exit code and what it printed.
func newApp(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(append([]string{"new"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// goCmd runs the go command in dir, failing the test with its output when it fails.
func goCmd(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), append([]string{"GOWORK=off", "GOFLAGS=-mod=mod"}, env...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return string(out)
}

// TestANewApplicationFormatsVetsBuildsAndPassesItsOwnTests generates both variants against this
// checkout and holds them to what a user runs first: go mod tidy, gofmt, go vet, go build and go
// test, with Postgres when BITES_PG_URL names one (the generated tests skip without it).
func TestANewApplicationFormatsVetsBuildsAndPassesItsOwnTests(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: generating and testing two applications runs the go command for a minute")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command on PATH")
	}
	db := os.Getenv("BITES_PG_URL")
	if db == "" {
		t.Log("BITES_PG_URL is not set: the generated tests that need Postgres skip")
	}
	for _, v := range []struct {
		name string
		args []string
	}{
		{"plain", nil},
		{"with -auth", []string{"-auth"}},
	} {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			module := "example.com/gen" + strings.ReplaceAll(strings.TrimPrefix(v.name, "with -"), " ", "")
			dir := filepath.Join(t.TempDir(), "app")
			args := append([]string{"-local", repoRoot(t), module, dir}, v.args...)
			if code, _, errOut := newApp(t, args...); code != 0 {
				t.Fatalf("bites new exited %d: %s", code, errOut)
			}
			goCmd(t, dir, nil, "mod", "tidy")
			cmd := exec.Command("gofmt", "-l", ".")
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
				t.Fatalf("gofmt -l: %v\n%s", err, out)
			}
			goCmd(t, dir, nil, "vet", "./...")
			var found, failed bytes.Buffer
			if code := run([]string{"vet", "-dir", dir}, &found, &failed); code != 0 {
				t.Fatalf("bites vet exited %d on a new application: %s%s", code, found.String(), failed.String())
			}
			goCmd(t, dir, nil, "build", "./...")
			out := goCmd(t, dir, []string{"BITES_PG_URL=" + db}, "test", "-count=1", "./...")
			t.Logf("go test in the generated %s:\n%s", v.name, out)
			checkTheBinary(t, dir, len(v.args) > 0)
		})
	}
}

// TestAGeneratedApplicationFailsItsOwnTestWhenACommentIsEditedWithoutGoGenerate holds ADR 0072's
// line for the skeleton: bites new writes the descriptions file of its own doc comments, a comment
// edited after that makes the generated application's test fail saying what to run, and go
// generate makes it pass again.
func TestAGeneratedApplicationFailsItsOwnTestWhenACommentIsEditedWithoutGoGenerate(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: it runs the go command in a generated application")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command on PATH")
	}
	dir := filepath.Join(t.TempDir(), "app")
	if code, _, errOut := newApp(t, "-local", repoRoot(t), "example.com/gendocs", dir); code != 0 {
		t.Fatalf("bites new exited %d: %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "bites_descriptions_gen.go")); err != nil {
		t.Fatalf("bites new wrote no descriptions file for the comments of its own types: %v", err)
	}
	goCmd(t, dir, nil, "mod", "tidy")
	const test = "TestTheGeneratedDescriptionsAreUpToDate"
	goCmd(t, dir, nil, "test", "-count=1", "-run", test, ".") // as generated, it is current

	notes := filepath.Join(dir, "notes.go")
	src, err := os.ReadFile(notes)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(src), "// Title is the note's headline, 1 to 200 characters.", "// Title is what the note is called, 1 to 200 characters.", 1)
	if edited == string(src) {
		t.Fatal("the NoteBody type of notes.go.tmpl changed: update this test to edit the comment of one of its fields")
	}
	if err := os.WriteFile(notes, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-count=1", "-run", test, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("a comment edited without go generate passed the test:\n%s", out)
	}
	for _, want := range []string{"is out of date", "NoteBody.Descriptions", "go generate"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the failure does not say %q:\n%s", want, out)
		}
	}
	goCmd(t, dir, nil, "generate", "./...")
	goCmd(t, dir, nil, "test", "-count=1", "-run", test, ".")
}

// binary runs the built application with its environment cleared of every APP_ variable and then
// given env, and answers the exit code and what it wrote. (go run reports every failure as exit 1,
// so the contract of the exit codes is held on the binary.)
func binary(t *testing.T, bin string, env []string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "APP_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if err == nil {
		return 0, out.String(), errOut.String()
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("%s %s: %v", bin, strings.Join(args, " "), err)
	}
	return exit.ExitCode(), out.String(), errOut.String()
}

// checkTheBinary holds the built-in commands of the generated application (ADR 0113) to their
// contract, with no database and no settings in the environment: openapi prints the document,
// check exits 1 with a finding per line for the development defaults, an unknown command exits 2
// listing the commands.
func checkTheBinary(t *testing.T, dir string, auth bool) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "app")
	goCmd(t, dir, nil, "build", "-o", bin, ".")

	code, out, errOut := binary(t, bin, nil, "openapi")
	var doc struct {
		OpenAPI string
		Paths   map[string]json.RawMessage
	}
	if code != 0 || json.Unmarshal([]byte(out), &doc) != nil || doc.OpenAPI == "" || doc.Paths["/notes"] == nil {
		t.Errorf("openapi with no settings: exit %d, stderr %q, stdout %.200q", code, errOut, out)
	}

	env := []string{"APP_DATABASE_URL=postgres://postgres:postgres@127.0.0.1:1/dev"}
	want := []string{"database: ", "APP_TRUSTED_PROXIES (-trusted-proxies): is not set"}
	if auth {
		env = append(env, "APP_SESSION_KEY="+strings.Repeat("ab", 32), "APP_SIGN_KEY="+strings.Repeat("cd", 32))
		want = append(want, "APP_ORIGINS (-origins)", "APP_HOSTS (-hosts)", "APP_RESET_PAGE (-reset-page)", "APP_VERIFY_PAGE (-verify-page)", "deliverReset (jobs.go)", "deliverVerification (jobs.go)")
	}
	code, out, _ = binary(t, bin, env, "check")
	if code != 1 {
		t.Errorf("check with the development defaults: exit %d, want 1\n%s", code, out)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("check does not report %q:\n%s", w, out)
		}
	}

	code, out, errOut = binary(t, bin, nil, "nope")
	if code != 2 || out != "" {
		t.Errorf("an unknown command: exit %d, stdout %q; want 2 and nothing on stdout", code, out)
	}
	for _, name := range []string{"serve", "web", "work", "openapi", "schema", "check", "notes-count"} {
		if !strings.Contains(errOut, "  "+name+" ") {
			t.Errorf("the list of commands does not name %s:\n%s", name, errOut)
		}
	}
}

func TestBitesNewWritesTheFilesOfEachVariantAndPrintsTheNextCommands(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "notes")
	code, out, errOut := newApp(t, "-local", repoRoot(t), "example.com/notes", dir)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, f := range []string{"go.mod", "main.go", "cli.go", "check.go", "commands.go", "jobs.go", "cli_test.go", "AGENTS.md", "CLAUDE.md", ".agents/skills/add-a-resource/SKILL.md", ".agents/skills/add-a-job/SKILL.md", ".github/workflows/ci.yml", "migrations/0001_create_notes.sql"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s was not written: %v", f, err)
		}
	}
	for _, f := range []string{"auth.go", "tokens.go", "migrations/0003_create_api_tokens.sql"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s was written without -auth", f)
		}
	}
	if !strings.Contains(out, "go mod tidy") || !strings.Contains(out, "AGENTS.md") {
		t.Errorf("the next commands are not printed:\n%s", out)
	}

	authDir := filepath.Join(t.TempDir(), "notes")
	// The flag after the arguments means what it means before them.
	if code, _, errOut := newApp(t, "example.com/notes", authDir, "-local", repoRoot(t), "--auth"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, f := range []string{"auth.go", "auth_test.go", "tokens.go", "tokens_test.go", "jobs_test.go", "migrations/0001_create_users.sql", "migrations/0002_create_notes.sql", "migrations/0003_create_api_tokens.sql"} {
		if _, err := os.Stat(filepath.Join(authDir, f)); err != nil {
			t.Errorf("-auth: %s was not written: %v", f, err)
		}
	}
}

func TestBitesNewRefusesWhatItCannotWriteSayingWhatToChange(t *testing.T) {
	full := t.TempDir()
	if err := os.WriteFile(filepath.Join(full, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no module path", nil, 2, "the module path is missing"},
		{"a module path with a space", []string{"example.com/my app"}, 2, "is not a module path"},
		{"three arguments", []string{"example.com/a", "a", "b"}, 2, "3 arguments"},
		{"an unknown flag", []string{"-html", "example.com/a"}, 2, "flag provided but not defined: -html"},
		{"a -local that is not bites", []string{"-local", full, "example.com/a"}, 2, "no go.mod of github.com/nevindra/bites there"},
		{"a directory that is not empty", []string{"-local", repoRoot(t), "example.com/a", full}, 1, "exists and is not empty"},
		{"a build from a checkout without -local", []string{"example.com/a", filepath.Join(t.TempDir(), "a")}, 2, "pass -local <path of the checkout>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, _, errOut := newApp(t, c.args...)
			if code != c.code || !strings.Contains(errOut, c.want) {
				t.Fatalf("exit %d, want %d; stderr:\n%s\nwant it to say %q", code, c.code, errOut, c.want)
			}
		})
	}
	if entries, _ := os.ReadDir(full); len(entries) != 1 {
		t.Errorf("the directory that was not empty was written to: %d entries", len(entries))
	}
}

func TestAnUnknownCommandIsRefusedWithTheUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"generate"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), `unknown command "generate"`) || !strings.Contains(errOut.String(), "usage: bites new") {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

func TestTheDatabaseNameIsAPostgresIdentifier(t *testing.T) {
	for in, want := range map[string]string{"notes": "notes", "my-app": "my_app", "2fa": "app_2fa", "Shop.API": "shop_api"} {
		if got := identifier(in); got != want {
			t.Errorf("identifier(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderedTemplatesPinModulesUseClientCAndRunBitesVetInCI(t *testing.T) {
	gomod, err := render("go.mod.tmpl", options{Module: "example.com/notes", Auth: true, Version: "v0.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		core + " v0.2.0",
		core + "/modules/config v0.2.0",
		core + "/modules/pg v0.2.0",
		core + "/modules/auth v0.2.0",
	} {
		if !strings.Contains(string(gomod), want) {
			t.Errorf("go.mod.tmpl does not pin %q:\n%s", want, gomod)
		}
	}

	skill, err := render("skills/write-a-test.md.tmpl", options{Module: "example.com/notes"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(skill), "srv.Post") || strings.Contains(string(skill), "srv.Get") {
		t.Errorf("write-a-test.md.tmpl still references srv instead of c:\n%s", skill)
	}
	if !strings.Contains(string(skill), "c.Post") || !strings.Contains(string(skill), "c.Get") {
		t.Errorf("write-a-test.md.tmpl does not show c.Post and c.Get:\n%s", skill)
	}

	ci, err := render("ci.yml.tmpl", options{Module: "example.com/notes"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ci), "cmd/bites vet") {
		t.Errorf("ci.yml.tmpl does not run bites vet:\n%s", ci)
	}
}

// The workflow is copied into every application's repository, where a moving version would change
// what runs with no change there.
func TestTheGeneratedWorkflowRunsNothingAtAMovingVersion(t *testing.T) {
	ci, err := render("ci.yml.tmpl", options{Module: "example.com/notes"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ci), "@latest") {
		t.Errorf("ci.yml.tmpl names @latest:\n%s", ci)
	}
	pinned := map[string]*regexp.Regexp{
		"uses:":  regexp.MustCompile(`uses: [\w./-]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$`),
		"image:": regexp.MustCompile(`image: [\w./-]+:\d+\.\d+(\.\d+)?$`),
		"go run": regexp.MustCompile(`go run (\S+@v\d+\.\d+\.\d+|github\.com/nevindra/bites/cmd/bites) `),
	}
	for _, line := range strings.Split(string(ci), "\n") {
		for what, re := range pinned {
			if strings.Contains(line, what) && !re.MatchString(line) {
				t.Errorf("ci.yml.tmpl does not pin what this line runs: %s", strings.TrimSpace(line))
			}
		}
	}
}

func TestBitesTSOWithNoValuePrintsItsUsageOnce(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"ts", "-o"}, &out, &errOut); code != 2 {
		t.Fatalf("code %d: %s", code, errOut.String())
	}
	if n := strings.Count(errOut.String(), "usage: bites ts"); n != 1 {
		t.Errorf("the usage is printed %d times:\n%s", n, errOut.String())
	}
}

// generatedApp is a new plain application with its module tidied, for a test that adds files to
// it and runs its go test.
func generatedApp(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("-short: it runs the go command in a generated application")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command on PATH")
	}
	dir := filepath.Join(t.TempDir(), "app")
	if code, _, errOut := newApp(t, "-local", repoRoot(t), "example.com/genprobe", dir); code != 0 {
		t.Fatalf("bites new exited %d: %s", code, errOut)
	}
	goCmd(t, dir, nil, "mod", "tidy")
	return dir
}

// add writes a file of the application.
func add(t *testing.T, dir, name, source string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAHelperThatValidateCallsPassesTheNewApplicationsSourceRules(t *testing.T) {
	dir := generatedApp(t)
	add(t, dir, "probe.go", `package main

import "github.com/nevindra/bites"

type probeInput struct{ Body struct{ Hi int } }

func (p *probeInput) Validate() error { return p.check() }

func (p *probeInput) check() error { return atLeastOne(&p.Body.Hi) }

func atLeastOne(n *int) error {
	if *n < 1 {
		return bites.Invalid(n, "must be at least 1")
	}
	return nil
}
`)
	const rules = "TestNoSourceCallsWhatTheFrameworkAnswersWrong"
	goCmd(t, dir, nil, "test", "-count=1", "-run", rules, ".")

	// A function no Validate reaches still fails the test.
	add(t, dir, "stray.go", `package main

import "github.com/nevindra/bites"

func stray(n *int) error { return bites.Invalid(n, "x") }
`)
	cmd := exec.Command("go", "test", "-count=1", "-run", rules, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "stray.go") || strings.Contains(string(out), "probe.go") {
		t.Errorf("want a failure naming stray.go alone, got %v:\n%s", err, out)
	}
}

func TestASecondSIGINTEndsANewApplicationWhileTheFirstWaitsOutTheShutdownDelay(t *testing.T) {
	dir := generatedApp(t)
	// The test binary runs itself as the program: it sets its signals up as main does and then
	// waits, as a stop does for ShutdownDelay.
	add(t, dir, "signal_probe_test.go", `package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestSignalProbe(t *testing.T) {
	if os.Getenv("SIGNAL_PROBE") != "" {
		ctx, stop := signalContext()
		defer stop()
		fmt.Println("ready")
		<-ctx.Done()
		fmt.Println("stopping")
		time.Sleep(time.Minute)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSignalProbe$")
	cmd.Env = append(os.Environ(), "SIGNAL_PROBE=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	lines := bufio.NewScanner(out)
	for _, want := range []string{"ready", "stopping"} {
		if !lines.Scan() || lines.Text() != want {
			t.Fatalf("the program said %q, want %q", lines.Text(), want)
		}
		if want == "ready" {
			cmd.Process.Signal(syscall.SIGINT)
		}
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	// Sent again and again: the program stops catching the signal a moment after the first.
	for deadline := time.After(5 * time.Second); ; {
		cmd.Process.Signal(syscall.SIGINT)
		select {
		case err := <-ended:
			if err == nil {
				t.Fatal("the program ran to its end")
			}
			return
		case <-deadline:
			t.Fatal("a second SIGINT did not end the process")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
`)
	goCmd(t, dir, nil, "test", "-count=1", "-run", "^TestSignalProbe$", ".")
}
