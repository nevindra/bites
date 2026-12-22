# Configuration

**Declare settings as a tagged struct and call `config.Load`, which fills it from flags, the environment and files, or returns one error listing every wrong setting.**

**Reference:** [config](../reference/config.md) · **Design:** [principles](../design/principles.md)

```sh
go get github.com/nevindra/bites/modules/config
```

Configuration is a module, so an application that never imports it never links it or its YAML parser.

## Declaring the settings

<!-- compiles: decls -->
```go
type Settings struct {
	DatabaseURL bites.Secret      `env:"DATABASE_URL"`
	SessionKey  bites.Key         `env:"SESSION_KEY"` // 64 hex characters: openssl rand -hex 32
	Listen      string            `env:"LISTEN" flag:"listen" default:":8080"`
	Timeout     time.Duration     `env:"TIMEOUT" default:"5s"`
	PoolMax     int               `env:"POOL_MAX" flag:"pool-max" default:"10" validate:"min=1,max=100" example:"20"`
	Origins     []string          `env:"ORIGINS" default:"http://localhost:3000"`
	Trace       bites.Opt[string] `env:"TRACE"`
	MaxConns    int               `env:"MAX_CONNS" default:"100"`
}
```

A tag names the variable, the flag, the default and the rules of a field. No `env` or `flag` name is derived from the Go name. A key in a file may be the field's snake-case Go name too.

- A plain field is required.
- A [`bites.Opt[T]`](../reference/input.md#opt) may be absent.
- A struct with no tag groups the fields it holds.
- The rules are the words an Input's fields use. See [Validation](./validation.md).

`env:"POOL_MAX"` is the variable. `flag:"pool-max"` is `-pool-max`. A field has one or both. A field with neither is refused when `Load` is called, so a setting nobody can set never exists.

In a JSON or YAML file the key is the variable name in lower case (`pool_max`), or the snake-case Go field name at the root and in nested struct groups (`listen: ":7000"`, `database: { url: "..." }`). Setting the same field both ways in one file is refused.

| Type | Filled from | Printed as |
|---|---|---|
| `bites.Secret` | text, like any setting; no flag | `[secret]` |
| `bites.Key` | 64 hexadecimal characters or base64 | |

A wrong `bites.Key` is refused naming the setting. A bad key stops the start, not the first signed link.

## Loading them

`Load` reads only what it is given. It looks at no environment variable, no `os.Args` and no path. `config.Process()` is the one function that reads the process:

<!-- compiles: body -->
```go
s, err := config.Load[Settings](config.Process())
if err != nil {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(2)
}
```

Add files to the `Sources` it returns, such as a `.env` for development and a file the deployment mounts:

<!-- compiles: body -->
```go
src := config.Process()
src.Files = []config.File{
	{FS: os.DirFS("/etc/app"), Name: "app.yaml", Optional: true},
	{FS: os.DirFS("."), Name: ".env", Optional: true},
}
s, err := config.Load[Settings](src)
```

A setting comes from the first origin that has it:

1. Flag.
2. Environment.
3. Files, the last one first.
4. The `default` tag.

The order is fixed. A setting present in several origins is not an error: that is how a deployment overrides a file. A file that does not exist is an error naming it, unless it is `Optional`.

The command line is read only when some field has a `flag` tag. A program with a subcommand (`app serve -listen=:9`) or run under `go test` passes `config.Process()` as it is. A word that is not a flag is the program's own. A struct with no `flag` tag reads no argument at all.

`-h` and `-help` do not exit. `Load` returns an error for which `errors.Is(err, flag.ErrHelp)` holds, and its text is the usage. `main` decides what to do with it.

There is no `MustLoad`, because a library that exits takes the exit code, the stream and the format from `main`. The value is returned and nothing is registered anywhere. `main` builds the pool, the key and the clients from it and gives them to the handlers' struct and the [Providers](./providers.md) by closure.

## When settings are wrong

Every wrong setting is listed at once, so a deployment is fixed in one pass and not over five restarts. A setting is named by its variable:

```text
config: 3 settings are wrong
  DATABASE_URL: missing; set DATABASE_URL or "database_url" in app.yaml
  TIMEOUT: expected a duration such as 5s or 1m30s (env TIMEOUT)
  POOL_MAX: expected an integer between 1 and 100 (file app.yaml, line 12)
```

No message contains a setting's value, because a password pasted into the wrong variable would otherwise reach the log. The message names the setting, the origin and the rule.

`errors.As(err, &ce)` with a `*config.Error` gives the same list as `Problems`, each with its `Key`, `Origin` and `Message`. A rule that fails reads as it does in an Input: `validate:"min=1,max=100"` on `POOL_MAX` gives the sentence a query parameter with the same tag gives.

### Unknown names

A name that no setting has is refused where it can be told from a variable that is not a setting.

| Origin | An unknown name is |
|---|---|
| A key in a JSON or YAML file | an error, naming the near setting when there is one |
| A flag | an error, the same |
| A variable of the environment | not read, not an error |
| A dotenv file | not read, unless it is a near miss of a setting's variable, which is an error |

The file and flag are the application's own. The environment of a process holds `PATH`, `HOME` and what a platform injects. A near miss in a dotenv file (`LISTN` for `LISTEN`) is the typo that would otherwise leave the default in force.

```text
lisen: unknown setting (file app.yaml, line 2); did you mean listen?
```

### Checks across settings

Add a `Validate` method on the pointer receiver of the struct. It runs once every setting decoded:

<!-- compiles: decls -->
```go
func (s *Settings) Validate() error {
	if s.PoolMax > s.MaxConns {
		return bites.Invalid(&s.PoolMax, "must not exceed MAX_CONNS")
	}
	return nil
}
```

Its error is listed with the other problems, under the variable name of the field. A `time.Duration` takes no `validate` tag, since its bounds would be counted in nanoseconds. Check it in `Validate`.

## Secrets

A `bites.Secret` prints `[secret]` in `Println`, `%+v`, `log/slog` and a JSON encoding of the struct. `Reveal()` is the only way to its text. `config.Secret` is the same type, for a program that imports only the config module.

A secret has no flag, because the command line is visible in `ps` and `/proc`. Put `flag` on one and `Load` panics. Set it in the environment or in a file.

A `NAME_FILE` variable (`DATABASE_URL_FILE=/run/secrets/db_url`) is refused by default, because `Load` reads no path the environment names unless you opt in. To read `*_FILE` variables for `Secret` and `Key` fields, set `Sources.SecretFiles`:

<!-- compiles: body -->
```go
src := config.Process()
src.SecretFiles = os.DirFS("/") // or os.DirFS("/run/secrets") for relative names
s, err := config.Load[Settings](src)
```

Each secret file is capped at **64 KiB**, and one trailing `\r\n` or `\n` is trimmed. Setting both `NAME` and `NAME_FILE` is refused. A field that declares `DATABASE_URL_FILE` itself stays a plain setting.

Alternatively, mount a dotenv file (`DATABASE_URL=...`) and pass it as a `File`:

<!-- compiles-with: var src config.Sources -->
<!-- compiles: body -->
```go
src.Files = append(src.Files, config.File{FS: os.DirFS("/run/secrets"), Name: "app.env"})
```

## Lists, maps and files

A list is an array in a file. In the environment and in a flag it is one comma-separated value (`ORIGINS=a,b`, `-peers a,b`), trimmed around the commas, so an element cannot contain a comma there.

- Its default is written the same way, `default:"a:1,b:2"`.
- An origin that sets the list replaces the whole default.
- A rule applies to the list (`validate:"min=1,max=3,unique"`) and, after `dive`, to each element (`validate:"dive,min=2"`).

A map and a list of structs are read from a file only, and so is their default. They take an `env` tag that names their key in the file, and a variable of that name is refused. The fields of the structs inside carry no tag and are read by their snake-case names.

The file is JSON or YAML by its extension:

- A setting may be written as its flat key (`app_listen`, `database_url`) or by its snake-case Go field name at the root and in nested struct groups (`listen`, `database: { url: "..." }`).
- A scalar is the text written, so `no` is the string `no` and never the false of YAML 1.1.
- A duplicate key, a flat-and-nested conflict in one file, a non-object for a struct group, and a `null` are errors.
- A YAML tag, anchor or merge key is refused, because it is a second way to write a value.

## A `.env` file for development

An optional `File` named `.env` reads the settings a developer keeps next to the code. A real environment variable always beats it.

The file is `NAME=value` lines named as the environment names a setting (`DATABASE_URL=postgres://localhost/dev`). A name that ends in `.env` or starts with `.env.` is read the same way (`.env.local`, `prod.env`). On a server there is no `.env`, an `Optional` file says nothing, and the environment of the process is the whole of it.

```
# .env, kept out of version control
export DATABASE_URL=postgres://u:p@localhost/dev   # a comment after a space
LISTEN=:9000
GREETING="two\nlines"
TOKEN='pa$word'
```

| Syntax | Meaning |
|---|---|
| A value | one line |
| `#` | starts a comment only after a space, so a password that has one keeps it |
| `"..."` | takes `\n`, `\r`, `\t`, `\"` and `\\` |
| `'...'` | literal, which is the way to write a `$` |

**Nothing is expanded.** `DATA=${HOME}/data` is a refused line, not a literal and not a substitution, because a tool that expands and one that does not read the same file two ways.

Every line the file gets wrong is listed with its number and never with its text:

```text
.env: the value has a $ followed by a name or {, which this file does not expand ... (file .env, line 5)
```

A variable in the file that no field names is not read and not an error, since the file may hold what other tools read. It is an error if it is a near miss of one that a field names.

A second file, `.env.local`, may follow the first and wins over it.

The file is not private. A `Secret` in it is on the disk of everyone who has the checkout, so in production a secret comes from the environment the platform sets.

## Testing

A test passes the origins it wants as values. It needs neither `t.Setenv` (global, and refused by `t.Parallel`) nor the disk:

<!-- compiles: body -->
```go
s, err := config.Load[Settings](config.Sources{
	Env:   []string{"TIMEOUT=2s", "DATABASE_URL=postgres://localhost/test"},
	Args:  []string{"-listen=:0"},
	Files: []config.File{{FS: fstest.MapFS{"app.yaml": {Data: []byte("listen: ':9'\n")}}, Name: "app.yaml"}},
})
```

A test of the application builds the `Settings` literal and passes it to the constructors `main` uses. A deploy-time test, `Load` with the production file and a fake environment, catches a missing setting in CI.

## What it does not do

There is no reload. `Load` reads once, at start-up. A setting changed at run time cannot reach a pool already opened, a listener already bound or a limit fixed at Registration, and a reload that applies half a file is a configuration nobody wrote.

A change is a restart. A file mounted from a Kubernetes ConfigMap changes on disk, and the running process keeps its old values until it restarts, as it does for a changed environment variable.

Also absent:

- `${VAR}` interpolation
- a remote configuration centre
- a prefix
- a configurable order of the origins
