# config

**The module that fills a typed struct from flags, the environment and files, and refuses every wrong setting at start-up with one error that lists them all.**

**Guide:** [configuration](../guide/configuration.md) · **Design:** [principles](../design/principles.md)

`github.com/nevindra/bites/modules/config` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/config && go test ./...`. The decision is [ADR 0080](../adr/0080-configuration-is-a-module-that-fills-a-typed-struct-from-flags-environment-and-files.md). It depends on `go.yaml.in/yaml/v3` for YAML files, in its own `go.mod`, and reads the rule tags of a field with the core's own parser, the one an Input's fields are read with ([ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)).

A setting is read from the first origin that has it: the flag, then the environment, then the files (the last one given first), then the `default` tag. The order is fixed. The module reads no environment variable, no `os.Args` and no path by itself: `Load` takes `Sources`, and `Process` is the one place that reads the process.

## The struct

A field is a setting by its tags, and its name is never derived from the Go name. `env:"DATABASE_URL"` names the variable, `flag:"listen"` names the flag (`-listen`), and a field has one or both. A field with neither is refused. A struct field with no tag groups the fields it holds, at any depth, and adds nothing to their variable or flag names; an embedded struct does the same. In a JSON or YAML file a setting may be written as its flat key, which is its variable name in lower case (`database_url`) or its flag name with `_` for `-` when it has no variable (`read_only`), or using snake-case Go field names: nested under objects matching the Go struct group hierarchy (`database: { url: "..." }`) and at the root when the snake-case field name differs from the flat key and does not collide with another flat key, root group, or root field (`listen: ":7000"` for `Listen` with `env:"APP_LISTEN"`). Setting the same field by both its flat key and its snake-case or nested key in the same file is refused naming both keys, a non-object value for a struct group is refused, and an unknown key inside a nested group is refused with its dotted path (`database.typo`).

A field is a string, a bool (`true`, `false`, `1`, `0`), an integer, a float, a `time.Duration` (`5s`, `1m30s`; `30` has no unit and is refused), a `time.Time` (RFC 3339 with an offset), a `bites.Date`, a type with `UnmarshalText` (so a `bites.Secret` and a `bites.Key` are filled as text), or a slice of these. A slice is an array in a file and one comma-separated value in the environment and in a flag. A map and a slice of structs are read from a JSON or YAML file only; they take an `env` tag that names their key in the file, and the variable of that name is refused. Inside such a value a struct's fields have no tags and are read by their snake-case names (`PoolMax` is `pool_max`), and none takes a rule tag. A pointer, a channel, a function, an interface and a `bites.Null` are refused when `Load` is called.

A plain field is required. A `bites.Opt[T]` may be absent: read it with `Get` and `Or`. The rules are the tags of an Input's field, read by the same code, so the words and the sentences are the same: `default:"5s"` fills what no origin sets, `validate:"min=1,max=100"`, `validate:"oneof=fast slow"`, `validate:"email"`, `validate:"min=1,max=3,unique,dive,min=2"` and `pattern:"^[a-z-]+$"` check it, and `example:"20"` is shown in the usage. A list of plain values takes its default as the comma-separated text the environment takes (`default:"https://a.example, https://b.example"`), and any origin that sets the list replaces it whole. A value that is present but wrong is never replaced by the default. A rule on a `time.Duration` is refused, since its bound would be counted in nanoseconds: check it in `Validate`. A default on an `Opt` (a `bites.Opt[[]netip.Prefix]` is a list that may be absent: unset, it is absent; set to an empty text, it is present and empty), a map or a list of structs is refused.

A type that still carries a rule in a method (`Length`, `Range`, `Values`, `Check`, ...) is refused with the tag that says the same. A `Defaults` or `WireNames` method on the settings struct is refused, since each would be skipped in silence.

The `Descriptions() map[string]string` and `DeprecatedFields() []string` methods that [`bites-doc`](./tools.md) writes from the doc comments are read, on the settings struct and on every group in it: `Load` prints a description under its setting in the usage that `-h` returns (`DB_URL: DB_URL (bites.Secret, default [secret])`, then the description on the next line, indented) and adds `deprecated` to the type of a deprecated one. They change no value and no error of a deployment. A key is the Go name of a field of the struct (a group's own fields are in the group's own methods), and one that names no field is a panic, so a stale generated file is not left saying what the code no longer does; a method of another shape is a panic too.

The root struct may have `Validate() error` on its pointer receiver, run once after every setting decoded, which may return `bites.Invalid(&s.PoolMax, "must not exceed MAX_CONNS")` or `bites.InvalidAt("POOL_MAX", "must not exceed MAX_CONNS")` (several joined with `errors.Join`); each is listed under the variable name of the setting. A `Validate` on a group is refused.

### Registration-class refusals

These are panics when `Load` is called, before any origin is read, and each ends with `called at file:line`.

| Mistake | Message |
|---|---|
| a field with neither tag | `config.Load[Config]: field PoolMax has no env or flag tag, so no origin can fill it; write env:"POOL_MAX"` |
| an `env` tag that is not a variable name | `config.Load[Config]: field A has the tag env:"9A", which is not a variable name (letters, digits and _, not starting with a digit; no options after a comma)` |
| a `flag` tag that is not a flag name | `config.Load[Config]: field A has the tag flag:"-a", which is not a flag name (lower-case words joined by -): write the name without its dash` |
| the flag `h` or `help` | `config.Load[Config]: field A has the tag flag:"help", which -h and -help own; choose another name` |
| two fields with one variable, one flag or one file key | `config.Load[Config]: A and B are both read from the variable X; give one another env tag` |
| a field file key colliding with a struct group, or two nested fields with one snake-case key | `config.Load[Config]: DBName and the group DB are both the key "db" of a JSON or YAML file; give DBName another env tag` |
| a tag on a group | `config.Load[Config]: field DB is a struct, a group of settings, so it takes no tag: put the env, flag, default and validate tags on the fields it holds` |
| a flag on a `Secret` or a `Key` | `config.Load[Config]: field Token is a bites.Secret, which has no flag, because the command line is visible to every user of the machine; remove the flag tag and set it by the variable or a file` |
| a type that contains itself | `config.Load[Config]: field Nodes.Children has type main.Node, which contains itself, and a setting is a tree of a known depth: give each level a type of its own` |
| a type that cannot be a setting | `config.Load[Config]: field Conn has type net.Conn, which cannot be read from text; use a string and open it in main` |
| a pointer | `config.Load[Config]: field Trace is a *string; use bites.Opt[string] for a setting that may be missing` |
| an unexported field | `config.Load[Config]: field cache is unexported, so no origin can fill it; export it or move it out of Config` |
| a rule tag the core refuses | `config.Load[Config]: field N: validate:"mx=3": mx is not a rule: did you mean max? (the rules: ...)` |
| a rule on a `time.Duration` | `config.Load[Config]: field Timeout is a time.Duration, whose bounds would be counted in nanoseconds; remove the validate tag and check it in Validate on Config` |
| a rule tag inside a map or a list of structs | `config.Load[Config]: field Hosts.Name is inside a map or a list of structs, whose members no rule tag checks; remove the tag, or check the value in Validate on Config` |
| a type with a rule method | `config.Load[Config]: field N: Name3 has a Length method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:"min=N,max=M" on each field of type Name3` |
| a default its type or its rules refuse | `config.Load[Config]: the default of Timeout, "5 seconds", is refused: expected a duration such as 5s or 1m30s` |
| a default on an `Opt`, a list included | `config.Load[Config]: field Nets: default:"10.0.0.0/8": a default removes the absence an Opt exists to report; write the list as a plain field, or drop the default` |
| a default for a map or a list of structs | `config.Load[Config]: field Tags has a default tag, but a map or a list of structs is read from a file only, so write its default in a file` |
| a `Defaults` or `WireNames` method | `config.Load[Config]: Config has a Defaults method, which is no longer read: a default is the default tag of the field, and a name is its env or flag tag` |
| a `Descriptions` or `DeprecatedFields` key that names no field | `config.Load[Config]: Config.Descriptions names "Count", which is no field of Config: the generated file is stale; run bites-doc again (or go generate) to rewrite it` |
| a `Descriptions` or `DeprecatedFields` method of another shape | `config.Load[Config]: Config has a Descriptions method that is not func() map[string]string, the shape bites-doc writes; delete it and write each description as the doc comment of its field` |
| a `Validate` on a group | `config.Load[Config]: field DB has a Validate method, which is never called; declare it on Config` |
| a `Validate` on the value receiver | `config.Load[Config]: Config has a Validate method on its value receiver, which Load does not call; declare it on the pointer receiver, func (s *Config) Validate() error` |
| a `Validate` of another shape | `config.Load[Config]: Config has a Validate method, but it must be func() error: rename the method if it means something else` |
| a `File` with a nil `FS` | `config.Load[Config]: Files[0] (".env") has a nil FS; pass os.DirFS(dir) or an fstest.MapFS` |
| a `File` of no known kind | `config.Load[Config]: Files[0] is "app.toml", which is neither a dotenv file (.env, .env.local, prod.env) nor a .json, .yaml or .yml file` |
| a `File` name that is not a path inside its `FS` | `config.Load[Config]: Files[0] is "/etc/app.yaml", which is not a path inside the FS (no leading slash, no ".."); pass os.DirFS(dir) and ".env"` |

### `config.Load`

```go
func Load[T any](src Sources) (T, error)
```

Load returns a `T` filled from `src`, or an error: a `*Error` that lists every wrong setting, or, for `-h` and `-help`, an error for which `errors.Is(err, flag.ErrHelp)` holds and whose text is the usage (one line per setting: its variable and flag, its file key, its type, its default or `required`, and its example). Load prints nothing, reads nothing but `src` and never exits; there is no `MustLoad`, so the exit code and the stream stay `main`'s choice.

`T` must be a struct. A mistake in `T` or in `src` is a panic (above); a mistake in the deployment is the returned error.

### `config.Sources`

```go
type Sources struct {
	Env         []string
	Args        []string
	Files       []File
	SecretFiles fs.FS
}
```

Sources is what `Load` reads, and a zero field reads nothing. `Env` is the environment in the form `os.Environ()` returns it; a variable that no field's `env` tag names is not a setting, as `PATH` is not, and is not read. `Args` is the command line without the program's name, read as `-db-pool-max=20`, `--db-pool-max 20` or, for a bool, `-read-only` or `-read-only=false` (a bool flag takes no separate value: `-read-only false`, with `true`, `false`, `1` or `0` as the next word, is an error that says `write -read-only=false`), and only when some field has a `flag` tag: a struct with none reads no argument, so a subcommand (`app serve`) or the flags of `go test` in `os.Args` are not a mistake. When it is read, a flag no field names, a flag given twice and a flag without its value are errors listed with the others, and a word that is not a flag is the program's own and is skipped. `Files` are read before the environment, a later one winning over an earlier. `SecretFiles` is the opt-in file system from which `<NAME>_FILE` variables in `Env` are read for `bites.Secret` and `bites.Key` fields (for example `os.DirFS("/")` for Docker paths like `/run/secrets/db_url`, `os.DirFS("/run/secrets")` for relative names like `db_url`, or `fstest.MapFS` in tests): at most one leading `/` is stripped before validating with `fs.ValidPath`, reads are bounded to 64 KiB, one trailing `\r\n` or `\n` is trimmed, and setting both `NAME` and `NAME_FILE` is an error. When `SecretFiles` is nil (the zero value), `Load` reads no path from the environment and refuses `<NAME>_FILE` for a `Secret` or `Key` field.

### `config.Process`

```go
func Process() Sources
```

Process is the `Sources` of a running program: `os.Environ()` and `os.Args[1:]`, with no file. It is the one function of the module that reads the process. Add the files of the deployment to the result: `src := config.Process(); src.Files = []config.File{{FS: os.DirFS("."), Name: ".env", Optional: true}}`.

### `config.File`

```go
type File struct {
	FS       fs.FS
	Name     string
	Optional bool
}
```

File is one file of settings, read through `FS`, with `Name` a path inside it with no leading slash. Its name says its kind. A dotenv file has a base name that is `.env`, starts with `.env.` or ends in `.env`, and holds the variables the `env` tags name, read as an environment of its own: a name no field has is not an error, as it is not in the real environment, but a name that is a near miss of one that a field has is (`LISTN: unknown setting (file .env, line 5); did you mean LISTEN?`). A JSON or YAML file has the extension `.json`, `.yaml` or `.yml` and is an object whose keys are the flat file keys above or snake-case Go field names at the root (when distinct and non-colliding) and in nested objects matching the Go struct groups; a key no setting has is an error with its line and, when one is near, `did you mean`, and setting the same field by both flat and nested or snake-case key in one file is an error naming both. A file that is not valid is one error naming the file, the line and the parser's reason, and no setting is read from it. No reason holds a value: a YAML value that starts with `*`, which is read as an alias, is `a value that starts with * is read as an alias, and no anchor has its name: quote the value`. A YAML file holds one document: a second one that is not empty is an error with its line, and none of its settings is read. While a file that exists has settings that were not read (it does not parse, cannot be read, or holds a second document), no setting is reported `missing`, so the file's own problem is not pushed past the 20 lines; every other problem is still listed. A scalar is the text written: `no` is the string `no` and `1e3` stays `1e3`. A duplicate key is an error naming both lines, `null` is refused, and so are a YAML tag, anchor, alias and merge key.

`Optional` makes a file that does not exist skipped, as a developer's `.env` does on a server; a file that exists and is wrong is still an error. The zero value makes a missing file an error that names it.

The syntax of a dotenv file is this subset, and nothing else is read. A line is `NAME=value`, with an optional `export ` before `NAME`; `NAME` is letters, digits and `_`, does not start with a digit, and has nothing between it and the `=`. A blank line, and a line whose first character after space or tab is `#`, is skipped. An unquoted value runs to the end of the line, is trimmed, and ends at a `#` that follows a space or a tab; a quote inside it is literal. A single-quoted value is literal. A double-quoted value takes `\n`, `\r`, `\t`, `\"` and `\\`, and no other backslash. After a closing quote only a `#` comment after a space may follow. A value is one line, and a control character other than a tab is refused. There is no expansion: a `$` followed by a letter, `_` or `{` in an unquoted or double-quoted value is refused, and the way out is single quotes. A name set twice is refused naming both lines. A byte-order mark and `\r\n` line ends are accepted. The file is at most 1 MiB. Every line the subset refuses is listed with the other wrong settings, as `.env: <rule> (file .env, line 5)`, naming its line and never holding any of its text, since the text is a value.

A `NAME_FILE` variable in the environment is refused for a `Secret` or a `Key` named `NAME` unless `Sources.SecretFiles` is set or a field declares `NAME_FILE` itself: with `SecretFiles` nil, `Load` reads no path named by a variable and says to set `Sources.SecretFiles`, put the value in `NAME`, or use a dotenv file given as a `File`. With `SecretFiles` set, `Load` reads the file through that `fs.FS`, trims one trailing `\r\n` or `\n`, caps it at 64 KiB, and refuses when both `NAME` and `NAME_FILE` are set.

### `config.Secret`

```go
type Secret = bites.Secret
```

Secret is an alias for `bites.Secret`, for a program that imports only this module: a setting that prints as `[secret]` under every verb, in `log/slog` and in JSON, and whose text is read with `Reveal`. It is filled through its `UnmarshalText`, like any text setting, and has no flag, because the command line is visible in `ps` and `/proc`. A `bites.Key` is filled the same way, from 64 hexadecimal characters or base64, and a wrong length or all zeros is an error naming the setting and never holding the text:

```text
SESSION_KEY: the key is not 64 hexadecimal characters or base64 (it has 4 characters): generate one with openssl rand -hex 32 (env SESSION_KEY)
```

### `config.Error`

```go
type Error struct{ Problems []Problem }
```

Error is what `Load` returns when settings are wrong; find it with `errors.As`. `Problems` holds every wrong setting, in field order, then the unknown ones in the order the files and the flags were given. Its text shows at most 20 lines, then `and N more`:

```text
config: 5 settings are wrong
  DATABASE_URL: missing; set DATABASE_URL or "database_url" in app.yaml
  TIMEOUT: expected a duration such as 5s or 1m30s (env TIMEOUT)
  POOL_MAX: expected an integer between 1 and 100 (file app.yaml, line 12)
  PEERS[1]: expected an integer (flag -peers)
  -lisen: unknown setting (flag); did you mean -listen?
```

No message of the module contains a setting's value, secret or not: a password pasted into `POOL_MAX` is `expected an integer`, with the key and the origin to look at.

### `config.Problem`

```go
type Problem struct{ Key, Origin, Message string }
```

Problem is one wrong setting. `Key` is the variable name of the field (`DATABASE_URL`), with an index for an element of a list (`PEERS[1]`), its flag (`-listen`) when it has no variable, the variable, key or flag of an unknown setting, or the file name for a file that could not be read. `Origin` says where the wrong value came from (`env TIMEOUT`, `file app.yaml, line 12`, `flag -peers`) and is empty for a missing setting. `Message` says what is wrong and never holds the value.

### `config.Error.Error`

```go
func (e *Error) Error() string
```

Error lists the problems of an [`Error`](#configerror), one a line, after `config: N settings are wrong`.
