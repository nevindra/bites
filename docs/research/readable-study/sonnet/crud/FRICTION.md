# crud: friction log (model: sonnet)

Started about 03:23 (WIB), green with and without `-race` at about 03:25 (about 2 to 3 minutes of wall clock).

## Build rounds to green: 1 failing run (then green; `-race` passed first time)

Convention (TASKS.md): a round is a run that ended in an error or a failure; the count is the failing runs before the first run that passed, and the run that passed is not counted.

1. `go build ./...` passed; `go test` failed (Registration refusal below). That is the one round.
2. After moving the body fields into a `Body` struct: `go vet`, `go test` (with `BITES_PG_URL`), `go test -race` all passed.

## Compile errors

None. (`gofmt -l` listed `main.go`; formatted with `gofmt -w`.)

## Registration refusals

One refusal message with two rows, read in a failing test of the first run:

- `POST /notes: CreateNote.Title has a json tag, but json names a member of a JSON Body: a field of the Input says where it comes from with path, query, header or cookie, as `query:"limit"``
- `PATCH /notes/{id}: PatchNote.Title has a json tag, but json names a member of a JSON Body: ...` (same text)

Did the message alone tell the fix? **No.** It says what is wrong (a json tag on an Input field) and that a field says where it comes from with path/query/header/cookie, but not what a *body* field is. The sentence "json names a member of a JSON Body" hints that there is a "JSON Body" but not that it is a struct field named `Body`. I found the shape from the package doc text for `BodyReader`/`IfMatch` (`Body bites.BodyReader`, `Body Doc`) and wrote `Body struct{ Title string `validate:"..."`; Body string }`, which worked. The package doc's other examples at that same place use `Path struct{...}`/`Header struct{...}`, which the refusal in `hello` says are gone, so that page was only half true.

## Failed tests

Both tests failed in round 1 for the one refusal above (the app did not start). No other failure.

## Lookups (go doc / go list, in order)

1. `go get github.com/nevindra/bites/modules/pg` and `.../pgmigrate` (the `go doc` of a module that is "replaced but not required" tells you to `go get`; worked).
2. `go doc -all github.com/nevindra/bites/modules/pg`: how to read and write rows, paging, the Pool. Very good page: NewQuery, NewTable, NewFeed, FeedQuery (embed it and the limit 1..100 default 50 and the `after` cursor come for free), ExecOne, pg.ErrNotFound answering 404.
3. `go list github.com/nevindra/bites/modules/...` : found `pg/pgtest`.
4. `go doc -all github.com/nevindra/bites/migrate`: `migrate.FS(name, fsys, dir)` over an `embed.FS`.
5. `go doc -all github.com/nevindra/bites/modules/pg/pgtest`: `pgtest.Open`, `Migrate`, `Check` (a fresh schema, dropped at the end, skipped saying so when `BITES_PG_URL` is unset).
6. `go doc bites.Created`, `NoContent`, `Secret`, `APIKey`: the 201 with a required Location, the 204, the key kept out of logs, `app.Require(bites.APIKey("X-API-Key", key))`.
7. `go doc -all bites.Route`: `Route.URL(in)` for the Location.
8. `go doc bites.Header`, `bites.Null`: not needed in the end.
9. (after green) `go doc -all bites.Sealer`, `bites.StatusError`, `bites.ErrSealInvalid`: to seal the cursor, see the note on the altered cursor below.

## Names guessed before looking up, and wrong

- `json:"title"` tags on the Input fields for a JSON body (refused; a body is a `Body` struct field).
- `Body` struct with one field also called `Body` (the note's body): worked, but reads confusingly, `in.Body.Body`.

## Names guessed and right without a lookup

- `validate:"min=1,max=200"` on a string (taken from the `hello` guess and the Form example).
- `path:"id"`, `query` tags (from the refusal in `hello`).
- `bitetest.JSON[T]`, `c.WithHeader`, `Expect`, `ExpectInvalid("body.title")`; the location is `body.title` as the task's example in the bitetest doc showed.

## Notes

- Registering with no database: `pg.Open(...)` opens no connection and the Pool is only Managed in `newApp`; the routes are added by `routes(app, db, key)`, which the tests call without `Manage`. `bitetest.New` runs the Components of `Manage`, so a test that must not touch a database never calls `Manage`.
- Refusing to start when the database is unreachable (checked by running the binary with a bad URL): the app exits with `bites: service "*pg.Pool": Migrate: pg: cannot reach the database: ...`. A table that does not match the statements is refused by `Pool.Check` at start (not exercised here beyond `pgtest.Check` passing).
- An altered cursor (a finding, found after the first green): `pg.Feed`'s cursor is unsigned base64url of a JSON array (`["d128e3d2","2026-12-05T03:37:50.415007+07:00",2]`, i.e. the sort values show). A character outside the alphabet is a 400 naming `query.after` (the `FeedQuery` pattern tag), but a cursor altered *inside* the alphabet reaches `Feed.Fetch`, which answers a 400 whose detail is "the cursor is not one this list gave: ..." with **no `errors` list and so no `query.after`**, which the task's rule ("a 400 for a bad request names the offending field") wants. And a cursor edited to another well-formed one is not refused at all. So the first version of my test (append `!`) passed while the program was wrong. Final version: the cursor leaves the service sealed with `bites.Sealer[pg.Cursor]` (key derived from `API_KEY` with SHA-256, no new setting) and a cursor that does not open is `bites.InvalidAt("query.after", ...)`; the test alters a sealed cursor three ways (appended `!`, a character in the middle, one near the end) and expects `query.after` each time. I did not find a pg option that does this; it is 12 lines of mine.
- The PATCH is one `UPDATE ... SET title = COALESCE($2, title) ... RETURNING`, taking the `bites.Opt` values straight as arguments (an absent Opt is NULL). I did not need a transaction.

## Hardest to guess

- The shape of a JSON body in an Input (`Body struct{...}`, field names snake_case on the wire by default); the refusal does not name it.
- That `pg.Cursor` is unsigned, so "a cursor that was altered" is only caught for malformed text.

## Added after green

- Wire names: the test now checks the raw note has `"id":`, `"title":`, `"body":`, `"created_at":` and a page has `"items":` and `"next":`.
- The Postgres test now builds the app with `newApp(pgtest.Open(t), key)` (the whole service: start-up migration and the check of every declaration, as `Manage` does), not the routes alone.
