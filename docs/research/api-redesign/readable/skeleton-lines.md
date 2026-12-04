# The size of the skeleton, before and after wave 5A

What was counted: the `.go` files `bites new example.com/plain` and `bites new -auth example.com/auth` write, as the **non-blank lines that are not whole-line `//` comments**, `bites_descriptions_gen.go` excluded (it is generated). "Code" is the files that are not `_test.go`, "tests" the files that are.

How: `bites new -local <checkout>` into an empty directory, then

```sh
for f in $(ls dir/*.go | grep -v _gen.go); do grep -v '^\s*$' $f | grep -v '^\s*//' | wc -l; done
```

"Before" is the tree at commit `57858e9` (wave 4: the templates ported mechanically in wave 3), built from that commit's `cmd/bites`; "after" is this change. One run each: the count is deterministic.

| | code before | code after | tests before | tests after |
|---|---|---|---|---|
| `bites new` | 582 | 373 | 383 | 310 |
| `bites new -auth` | 1,027 | 763 | 909 | 820 |

By file, plain, before then after: `cli.go` 225 to 112, `check.go` 166 to 74, `app.go` 43 to 61 (it now holds `newDeps`, `roleApp` and the options that `appOptions` held, and the stores), `commands.go` 25 to 16, `jobs.go` 15 to 10, `main.go` 41 to 41, `notes.go` 67 to 59. With `-auth`: `auth.go` 297 to 292, `check.go` 216 to 94, `cli.go` 244 to 112.

What did not shrink: `auth.go`. The sign-in handler is 7 lines where it was 30 (`Accounts.Attempt`), but the reset, the verification and "sign out everywhere" stay (ADR 0104 keeps them as the application's code), and their own limits and signed links are most of the file.
