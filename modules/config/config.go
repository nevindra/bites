// Package config fills a typed struct from the command line, the environment and files, and
// refuses every wrong setting at start-up (ADR 0080).
//
// The application declares its settings as a struct whose fields are tagged with what reads them,
// and calls Load with the origins it wants read:
//
//	type Settings struct {
//		DatabaseURL bites.Secret  `env:"DATABASE_URL"`
//		Listen      string        `env:"LISTEN" flag:"listen" default:":8080"`
//		PoolMax     int           `env:"POOL_MAX" default:"10" validate:"min=1,max=100"`
//		Origins     []string      `env:"ORIGINS" default:"http://localhost:3000"`
//		Trace       bites.Opt[string] `env:"TRACE"`
//	}
//
//	s, err := config.Load[Settings](config.Process())
//
// Load reads no environment variable, no os.Args and no path by itself: the application passes
// Sources, and Process is the one place that reads the process, so a test passes the values it
// wants and needs neither t.Setenv nor the disk. A setting is read from the first origin that has
// it, in a fixed order: the flag, then the environment, then the files (the last File given
// first), then the default tag.
//
// A plain field is required, a bites.Opt[T] may be absent, and a struct field without a tag
// groups the fields it holds. The rules of a field are the tags of an Input's field, read by the
// same code: default, validate, pattern and example. Load returns a *Error that lists every
// setting that is wrong at once, by its variable name; no message of this module contains a
// setting's value.
//
// The module depends on go.yaml.in/yaml/v3 for YAML files; an application that never imports it
// links none of it.
package config

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path"
	"reflect"
	"runtime"
	"strings"
)

// Sources is what Load reads. A zero field reads nothing: Load never reaches for the process
// by itself (ADR 0080).
type Sources struct {
	// Env is the environment in the form os.Environ() returns it ("NAME=value"). A variable that no
	// field's env tag names is not a setting, as PATH is not, and is not read.
	Env []string

	// Args is the command line without the program's name, os.Args[1:]: -listen=:9090,
	// --listen :9090 or, for a bool, -read-only or -read-only=false. A bool flag takes no separate
	// value: -read-only false (or true, 1, 0) is an error that says to write -read-only=false. They
	// are read only when some field has a flag tag; then a flag no field names and a flag given
	// twice are errors, and a word that is not a flag (a subcommand: app serve -listen=:9090) is
	// the program's own and is skipped.
	Args []string

	// Files are read before the environment: a file is overridden by the environment and by the
	// flags, and a later file overrides an earlier one, so a base file comes first and a local one
	// after it.
	Files []File

	// SecretFiles is the file system from which <NAME>_FILE variables in Env are read for
	// bites.Secret and bites.Key fields, as Docker and Kubernetes mount secrets (for example,
	// os.DirFS("/") when DATABASE_URL_FILE=/run/secrets/db_url, or os.DirFS("/run/secrets") when
	// DATABASE_URL_FILE=db_url; an fstest.MapFS in a test). A single leading slash is removed
	// before validating the path with fs.ValidPath, a single trailing \r\n or \n is trimmed from
	// the file's contents, and each file is bounded to 64 KiB. Setting both NAME and NAME_FILE is
	// an error.
	//
	// The zero value (nil) reads no path named by the environment and refuses <NAME>_FILE for a
	// Secret or Key field.
	SecretFiles fs.FS
}

// File is one file of settings: a dotenv file (".env", ".env.local", "prod.env"), a JSON file or a
// YAML file (one document), told apart by its name. A dotenv file holds the variables the env tags name; a JSON
// or YAML file is an object whose keys are the env names in lower case (database_url), or the flag
// name with _ for - when a field has no env tag, and may also nest objects matching the Go struct
// hierarchy using snake_case field names (database: {url: "..."}). A map or a list of structs is
// written in a JSON or YAML file only.
type File struct {
	// FS is the file system the file is read from: os.DirFS(dir) for the disk, an fstest.MapFS in
	// a test. Load panics for a nil FS, naming the line of the call.
	FS fs.FS

	// Name is the path inside FS, without a leading slash: ".env", "app.yaml". Its name must say
	// the kind: a base name that is ".env", starts with ".env." or ends in ".env", or an extension
	// of .json, .yaml or .yml; Load panics for another, naming the line of the call.
	Name string

	// Optional makes a file that does not exist skipped, as a developer's .env does not exist on a
	// server. A file that exists and is wrong is still an error. The zero value makes a missing
	// file an error that names it.
	Optional bool
}

// Process is the Sources of a running program: os.Environ() and os.Args[1:], with no file. Add
// the files of the deployment to the result:
//
//	src := config.Process()
//	src.Files = []config.File{{FS: os.DirFS("."), Name: ".env", Optional: true}}
func Process() Sources {
	return Sources{Env: os.Environ(), Args: os.Args[1:]}
}

type fileKind uint8

const (
	kindNone fileKind = iota
	kindDotenv
	kindStructured
)

// kindOf says what a file name reads as.
func kindOf(name string) fileKind {
	base := path.Base(name)
	switch {
	case base == ".env", strings.HasPrefix(base, ".env."), strings.HasSuffix(base, ".env"):
		return kindDotenv
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".json", ".yaml", ".yml":
		return kindStructured
	}
	return kindNone
}

func caller(skip int) string {
	_, file, line, _ := runtime.Caller(skip + 1)
	return fmt.Sprintf("%s:%d", file, line)
}

// Problem is one wrong setting. Key is the variable name of the field (DATABASE_URL), its flag
// (-listen) when it has no variable, the flag or variable of an unknown setting, or the file
// name for a file that could not be read. Origin says where the wrong value came from ("env
// POOL_MAX", "file app.yaml, line 12", "flag -peers"), and is empty for a missing setting.
// Message says what is wrong and never holds the value.
type Problem struct {
	Key     string
	Origin  string
	Message string

	unknown bool
}

func (p Problem) line() string {
	var b strings.Builder
	b.WriteString("  ")
	if p.Key != "" {
		b.WriteString(p.Key)
		b.WriteString(": ")
	}
	msg, tail := p.Message, ""
	if p.unknown {
		if head, rest, ok := strings.Cut(msg, "; "); ok {
			msg, tail = head, "; "+rest
		}
	}
	b.WriteString(msg)
	if p.Origin != "" {
		b.WriteString(" (" + p.Origin + ")")
	}
	b.WriteString(tail)
	return b.String()
}

// Error is what Load returns when settings are wrong: every wrong setting, in field order, then
// the unknown ones in the order the files and the flags were given. Find it with errors.As.
type Error struct {
	// Problems holds every wrong setting. Its text shows at most 20 and ends with "and N more".
	Problems []Problem
}

const maxShown = 20

// Error lists the problems, one a line, after "config: N settings are wrong".
func (e *Error) Error() string {
	n := len(e.Problems)
	var b strings.Builder
	if n == 1 {
		b.WriteString("config: 1 setting is wrong")
	} else {
		fmt.Fprintf(&b, "config: %d settings are wrong", n)
	}
	for i, p := range e.Problems {
		if i == maxShown {
			fmt.Fprintf(&b, "\n  and %d more", n-maxShown)
			break
		}
		b.WriteString("\n" + p.line())
	}
	return b.String()
}

// helpError is what -h returns: the usage, which errors.Is finds as flag.ErrHelp.
type helpError struct{ usage string }

func (e *helpError) Error() string        { return e.usage }
func (e *helpError) Is(target error) bool { return target == flag.ErrHelp }

// Load returns a T filled from src, or an error: a *Error that lists every wrong setting, or, for
// -h, an error for which errors.Is(err, flag.ErrHelp) holds and whose text is the usage. Load
// prints nothing, reads nothing but src and never exits.
//
// T must be a struct. A mistake in T or in src (a field with no env or flag tag, a rule tag that
// is wrong, a File with a nil FS) is a panic before any origin is read, naming the field and the
// line of the call; a mistake in the deployment (a missing file, a variable that does not parse, a
// value a validate tag refuses) is the returned error. T may declare Validate() error on its
// pointer receiver, which runs once when every setting decoded and may return
// bites.InvalidAt("POOL_MAX", "must not exceed MAX_CONNS") or bites.Invalid(&s.PoolMax, "..."),
// listed with the others.
func Load[T any](src Sources) (T, error) {
	var out T
	t := reflect.TypeFor[T]()
	site := caller(1)
	c := &compiler{root: t.Name(), site: site}
	if t.Kind() != reflect.Struct {
		c.fail("the type is a %s; settings are a struct", t.Kind())
	}
	for i, f := range src.Files {
		if f.FS == nil {
			c.fail("Files[%d] (%q) has a nil FS; pass os.DirFS(dir) or an fstest.MapFS", i, f.Name)
		}
		if kindOf(f.Name) == kindNone {
			c.fail("Files[%d] is %q, which is neither a dotenv file (.env, .env.local, prod.env) nor a .json, .yaml or .yml file", i, f.Name)
		}
		if !fs.ValidPath(f.Name) || f.Name == "." {
			c.fail("Files[%d] is %q, which is not a path inside the FS (no leading slash, no \"..\"); pass os.DirFS(dir) and \".env\"", i, f.Name)
		}
	}
	rootGroup := newGroupNode("")
	sc := c.compileStruct(t, "", "", nil, false, rootGroup)
	sc.root = rootGroup
	leaves := sc.fields
	c.checkNames(leaves, sc.root)
	if _, ok := t.MethodByName("Validate"); ok {
		c.fail("%s has a Validate method on its value receiver, which Load does not call; declare it on the pointer receiver, func (s *%s) Validate() error", t.Name(), t.Name())
	}
	if m, ok := reflect.PointerTo(t).MethodByName("Validate"); ok {
		if m.Type.NumIn() != 1 || m.Type.NumOut() != 1 || m.Type.Out(0) != reflect.TypeFor[error]() {
			c.fail("%s has a Validate method, but it must be func() error: rename the method if it means something else", t.Name())
		}
	}

	ld := &loader{c: c, src: src, sc: sc, leaves: leaves, root: reflect.ValueOf(&out).Elem()}
	if err := ld.run(); err != nil {
		var zero T
		return zero, err
	}
	if _, ok := reflect.PointerTo(t).MethodByName("Validate"); ok {
		ld.validate(&out)
		if len(ld.probs) > 0 {
			var zero T
			return zero, &Error{Problems: ld.probs}
		}
	}
	return out, nil
}

// checkNames refuses two fields that no origin could tell apart: the same variable, the same
// flag, the same key in a JSON or YAML file, or a flat key that collides with a struct group.
func (c *compiler) checkNames(leaves []*field, root *groupNode) {
	envs, flags, keys := map[string]*field{}, map[string]*field{}, map[string]*field{}
	for _, f := range leaves {
		if f.env != "" {
			if prev, ok := envs[f.env]; ok {
				c.fail("%s and %s are both read from the variable %s; give one another env tag", prev.goPath, f.goPath, f.env)
			}
			envs[f.env] = f
		}
		if f.flag != "" {
			if prev, ok := flags[f.flag]; ok {
				c.fail("%s and %s are both read from the flag -%s; give one another flag tag", prev.goPath, f.goPath, f.flag)
			}
			flags[f.flag] = f
		}
		if prev, ok := keys[f.fkey]; ok {
			c.fail("%s and %s are both the key %q of a JSON or YAML file; give one another env tag", prev.goPath, f.goPath, f.fkey)
		}
		keys[f.fkey] = f
		if root != nil {
			if g, ok := root.groups[f.fkey]; ok {
				tagKind := "env"
				if f.env == "" {
					tagKind = "flag"
				}
				c.fail("%s and the group %s are both the key %q of a JSON or YAML file; give %s another %s tag", f.goPath, g.goPath, f.fkey, f.goPath, tagKind)
			}
		}
	}
	// Register the snake-case Go field name on the root group when it differs from the flat key
	// and does not collide with another flat key, root group, or another root field's snake-case
	// name, so prefixed env tags (env:"APP_LISTEN") accept listen: ":7000" beside nested groups.
	if root != nil {
		rootCounts := map[string]int{}
		for _, f := range leaves {
			if f.rootName != "" && f.rootName != f.fkey {
				rootCounts[f.rootName]++
			}
		}
		for _, f := range leaves {
			if f.rootName == "" || f.rootName == f.fkey || rootCounts[f.rootName] != 1 {
				continue
			}
			if _, used := keys[f.rootName]; used {
				continue
			}
			if _, used := root.groups[f.rootName]; used {
				continue
			}
			f.nestedKey = f.rootName
			root.fields[f.rootName] = f
			root.keyOrder = append(root.keyOrder, f.rootName)
		}
	}
}
