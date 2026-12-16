// Command bites writes a new application built on bites (ADR 0103):
//
//	go install github.com/nevindra/bites/cmd/bites@latest
//	bites new [-auth] [-local path] <module-path> [dir]
//	bites mcp [-dir path]
//
// It writes the skeleton every application starts from (settings, the database, migrations, one
// example resource with its tests, a job queue, a binary whose first argument names what it runs
// and its built-in commands, a Dockerfile, a CI workflow, and the AGENTS.md and skills an agent
// reads first) into dir, the last element of the module path when dir is not given. With
// -auth it also writes sign-up, sign-in, sign-out here and everywhere, a password reset, email
// verification and personal API tokens, as code the application owns (ADR 0104). Flags:
//
//	-auth        also write the sign-in code, its migrations and its tests
//	-local path  require bites from the checkout at path, through replace lines
//
// The generated go.mod requires the core at the version this binary was built from. A binary
// built from a checkout has no such version, so it needs -local, which is also how its own tests
// run. It writes files only: the next commands, starting with go mod tidy, are printed.
//
//	bites ts [-o path] [document.json]
//
// writes a typed TypeScript client from the application's OpenAPI document (ADR 0114).
//
//	bites vet [-json] [-dir path] [packages...]
//
// reports the mistakes of an application the compiler and app.Check do not find (ADR 0125).
package main

import (
	"bytes"
	"embed"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"text/template"

	"github.com/nevindra/bites/internal/docgen"
)

const core = "github.com/nevindra/bites"

//go:embed all:templates
var templates embed.FS

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `usage: bites new [-auth] [-local path] <module-path> [dir]
       bites ts [-o path] [document.json]
       bites mcp [-dir path]
       bites vet [-json] [-dir path] [packages...]
       bites doc [-dir path] [-types a,b] [-check]

  -auth        also write sign-up, sign-in, sign-out, a password reset, email verification
               and personal API tokens
  -local path  require bites from the checkout at path (replace lines)

The application is written into dir, the last element of the module path when dir is not given.
bites mcp serves an application's routes, schema, readiness and docs to an agent (ADR 0115).
bites vet reports mistakes app.Check cannot see, such as a location InvalidAt names wrongly.
bites doc generates Descriptions and DeprecatedFields methods from struct field doc comments (ADR 0072).
`

// run is the command, apart from the process, so a test calls it.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "ts" {
		return runTS(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "mcp" {
		return runMCP(args[1:], os.Stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "vet" {
		return runVet(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "doc" {
		return runDoc(args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "new" {
		if len(args) > 0 && args[0] != "-h" && args[0] != "-help" && args[0] != "--help" && args[0] != "help" {
			fmt.Fprintf(stderr, "bites: unknown command %q; the commands are new, ts, mcp, vet and doc\n", args[0])
		}
		fmt.Fprint(stderr, usage)
		return 2
	}
	o, err := parseNew(args[1:], stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "bites new:", err)
		fmt.Fprint(stderr, usage)
		return 2
	}
	written, err := write(o)
	if err != nil {
		fmt.Fprintln(stderr, "bites new:", err)
		return 1
	}
	report(stdout, o, written)
	return 0
}

// options are what one bites new writes.
type options struct {
	Module  string // the module path, example.com/notes
	Name    string // the last element of the module path, notes
	DBName  string // the name as a Postgres identifier, notes
	Dir     string // where the files go
	Auth    bool   // write the sign-in code too
	Local   string // the absolute path of a bites checkout, or empty
	Version string // the core's version, when Local is empty
}

// Modules are the modules of the repository a generated application imports.
func (o options) Modules() []string {
	m := []string{"config", "pg"}
	if o.Auth {
		m = append(m, "auth")
	}
	return m
}

// Core is the core's module path, for the templates.
func (options) Core() string { return core }

// modulePath is what a module path may be here: elements of letters, digits and ._~- joined by
// slashes, the first with a dot (a domain) unless it is the only one.
var modulePath = regexp.MustCompile(`^[A-Za-z0-9._~-]+(/[A-Za-z0-9._~-]+)*$`)

func parseNew(args []string, stderr io.Writer) (options, error) {
	fs := flag.NewFlagSet("bites new", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	auth := fs.Bool("auth", false, "also write the sign-in code")
	local := fs.String("local", "", "require bites from the checkout at this path")
	// Flags may come before or after the arguments, so the line an agent writes from the usage, or
	// with the flag last, means the same.
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return options{}, err
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	var o options
	switch len(pos) {
	case 0:
		return o, errors.New("the module path is missing: bites new example.com/notes")
	case 1, 2:
	default:
		return o, fmt.Errorf("%d arguments; give the module path and, if it is not the last element of the path, the directory", len(pos))
	}
	o.Module, o.Auth = pos[0], *auth
	if !modulePath.MatchString(o.Module) || strings.Contains(o.Module, "..") || strings.HasPrefix(o.Module, ".") {
		return o, fmt.Errorf("%q is not a module path: write it as go mod init takes it, such as example.com/notes or github.com/you/notes", o.Module)
	}
	o.Name = path.Base(o.Module)
	o.DBName = identifier(o.Name)
	o.Dir = o.Name
	if len(pos) == 2 {
		o.Dir = pos[1]
	}
	if *local != "" {
		abs, err := filepath.Abs(*local)
		if err != nil {
			return o, err
		}
		if b, err := os.ReadFile(filepath.Join(abs, "go.mod")); err != nil || !bytes.HasPrefix(b, []byte("module "+core+"\n")) {
			return o, fmt.Errorf("-local %s: no go.mod of %s there; give the root of a bites checkout", *local, core)
		}
		o.Local = filepath.ToSlash(abs)
		return o, nil
	}
	o.Version = builtVersion()
	if o.Version == "" {
		return o, errors.New("this bites was built from a checkout, so it does not know which version of bites to require: " +
			"pass -local <path of the checkout>, or install a released one with go install github.com/nevindra/bites/cmd/bites@latest")
	}
	return o, nil
}

// builtVersion is the version of the core this binary was built from, or "" when it was built
// from a checkout (a development build, or one with changes that were not committed).
func builtVersion() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	v := ""
	if bi.Main.Path == core {
		v = bi.Main.Version
	}
	for _, d := range bi.Deps {
		if d.Path == core && d.Replace == nil {
			v = d.Version
		}
	}
	if v == "" || v == "(devel)" || strings.Contains(v, "+dirty") {
		return ""
	}
	return v
}

// identifier turns the application's name into a Postgres identifier: lower case, anything but a
// letter or a digit an underscore, and a leading letter.
func identifier(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	s := b.String()
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		s = "app_" + s
	}
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

// file is one file of the skeleton: the template it comes from and where it goes.
type file struct {
	from, to string
	auth     bool // written only with -auth
}

func files(o options) []file {
	fs := []file{
		{from: "go.mod.tmpl", to: "go.mod"},
		{from: "main.go.tmpl", to: "main.go"},
		{from: "app.go.tmpl", to: "app.go"},
		{from: "cli.go.tmpl", to: "cli.go"},
		{from: "check.go.tmpl", to: "check.go"},
		{from: "commands.go.tmpl", to: "commands.go"},
		{from: "jobs.go.tmpl", to: "jobs.go"},
		{from: "main_test.go.tmpl", to: "main_test.go"},
		{from: "cli_test.go.tmpl", to: "cli_test.go"},
		{from: "commands_test.go.tmpl", to: "commands_test.go"},
		{from: "jobs_test.go.tmpl", to: "jobs_test.go", auth: true},
		{from: "notes.go.tmpl", to: "notes.go"},
		{from: "notes_test.go.tmpl", to: "notes_test.go"},
		{from: "descriptions_test.go.tmpl", to: "descriptions_test.go"},
		{from: "source_rules_test.go.tmpl", to: "source_rules_test.go"},
		{from: "auth.go.tmpl", to: "auth.go", auth: true},
		{from: "auth_test.go.tmpl", to: "auth_test.go", auth: true},
		{from: "tokens.go.tmpl", to: "tokens.go", auth: true},
		{from: "tokens_test.go.tmpl", to: "tokens_test.go", auth: true},
		{from: "users.sql.tmpl", to: "migrations/0001_create_users.sql", auth: true},
		{from: "api_tokens.sql.tmpl", to: "migrations/0003_create_api_tokens.sql", auth: true},
		{from: "AGENTS.md.tmpl", to: "AGENTS.md"},
		{from: "CLAUDE.md.tmpl", to: "CLAUDE.md"},
		{from: "mcp.json.tmpl", to: ".mcp.json"},
		{from: "README.md.tmpl", to: "README.md"},
		{from: "Dockerfile.tmpl", to: "Dockerfile"},
		{from: "dockerignore.tmpl", to: ".dockerignore"},
		{from: "gitignore.tmpl", to: ".gitignore"},
		{from: "compose.yaml.tmpl", to: "compose.yaml"},
		{from: "ci.yml.tmpl", to: ".github/workflows/ci.yml"},
		{from: "skills/add-a-resource.md.tmpl", to: ".agents/skills/add-a-resource/SKILL.md"},
		{from: "skills/add-a-migration.md.tmpl", to: ".agents/skills/add-a-migration/SKILL.md"},
		{from: "skills/add-a-job.md.tmpl", to: ".agents/skills/add-a-job/SKILL.md"},
		{from: "skills/write-a-test.md.tmpl", to: ".agents/skills/write-a-test/SKILL.md"},
	}
	notes := file{from: "notes.sql.tmpl", to: "migrations/0001_create_notes.sql"}
	if o.Auth {
		notes.to = "migrations/0002_create_notes.sql"
	}
	fs = append(fs, notes)
	return slices.DeleteFunc(fs, func(f file) bool { return f.auth && !o.Auth })
}

// write renders every file into o.Dir and returns the paths written, relative to it. It refuses a
// directory that exists and is not empty, so nothing of the user's is overwritten.
func write(o options) ([]string, error) {
	if entries, err := os.ReadDir(o.Dir); err == nil && len(entries) > 0 {
		return nil, fmt.Errorf("%s exists and is not empty; give a new directory, or empty this one", o.Dir)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var written []string
	for _, f := range files(o) {
		out, err := render(f.from, o)
		if err != nil {
			return written, err
		}
		dst := filepath.Join(o.Dir, filepath.FromSlash(f.to))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return written, err
		}
		if err := os.WriteFile(dst, out, 0o644); err != nil {
			return written, err
		}
		written = append(written, f.to)
	}
	// The descriptions of the doc comments the files carry, so the first test run finds the
	// generated file current; go generate rewrites it when a comment changes (ADR 0072).
	if _, changed, err := docgen.Write(o.Dir, docgen.Options{}); err != nil {
		return written, err
	} else if changed {
		written = append(written, docgen.FileName)
	}
	return written, nil
}

// render executes one template with o and formats it when it is Go. The delimiters are [[ and ]],
// because the files hold {{ }} of their own (GitHub Actions, go list -f).
func render(name string, o options) ([]byte, error) {
	src, err := templates.ReadFile("templates/" + name)
	if err != nil {
		return nil, err
	}
	t, err := template.New(name).Delims("[[", "]]").Option("missingkey=error").Parse(string(src))
	if err != nil {
		return nil, fmt.Errorf("template %s: %w", name, err)
	}
	var b bytes.Buffer
	if err := t.Execute(&b, o); err != nil {
		return nil, fmt.Errorf("template %s: %w", name, err)
	}
	if strings.HasSuffix(name, ".go.tmpl") {
		out, err := format.Source(b.Bytes())
		if err != nil {
			return nil, fmt.Errorf("template %s does not format: %w", name, err)
		}
		return out, nil
	}
	return b.Bytes(), nil
}

func report(w io.Writer, o options, written []string) {
	what := "an application"
	if o.Auth {
		what = "an application with sign-in"
	}
	fmt.Fprintf(w, "bites new: wrote %s, module %s, in %s:\n", what, o.Module, o.Dir)
	for _, f := range written {
		fmt.Fprintln(w, "  "+f)
	}
	from := "bites " + o.Version
	if o.Local != "" {
		from = "the bites checkout at " + o.Local
	}
	fmt.Fprintf(w, "\nIt requires %s. Next:\n\n", from)
	fmt.Fprintf(w, "  cd %s\n", o.Dir)
	fmt.Fprintln(w, "  go mod tidy                 # resolves the modules and writes go.sum")
	fmt.Fprintln(w, "  docker compose up -d        # a Postgres on localhost:5432")
	fmt.Fprintln(w, "  BITES_PG_URL=postgres://postgres:postgres@localhost:5432/postgres go test ./...")
	if o.Auth {
		fmt.Fprintln(w, "  export APP_SESSION_KEY=$(openssl rand -hex 32) APP_SIGN_KEY=$(openssl rand -hex 32)")
	}
	fmt.Fprintf(w, "  APP_DATABASE_URL=postgres://postgres:postgres@localhost:5432/%s go run .\n", o.DBName)
	fmt.Fprintln(w, "\nAGENTS.md says how the application is laid out and the rules a change keeps.")
}
