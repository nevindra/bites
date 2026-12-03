# The limited claim on a deep backlog

The probe behind "The claim of a kind limited per key, on a deep backlog" in [../README.md](../README.md): how long a claim of a queue with a kind limited per key (`KindOptions.MaxRunningPerKey`) takes with 200,000 due jobs whose keys are all at their limit, and with one free key's job behind them. Its own module, so the root's `go test ./...` never builds it.

```sh
BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres go run . -jobs 200000 -keys 10 -reps 15
```

To time the code before a change, copy `modules/pgjobs` as it was to a folder outside the repository, point its `replace` lines at this checkout, and build this probe with `go build -modfile=before.mod` where `before.mod` is this `go.mod` with the `modules/pgjobs` replace pointed at the copy.
