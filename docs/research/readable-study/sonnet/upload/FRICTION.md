# upload: friction log (model: sonnet)

Started about 03:28 (WIB), green with and without `-race` at about 03:29.

## Build rounds to green: 0 failing runs (the first `go build`/`go vet`/`go test` run passed; `-race` passed first time)

Convention (TASKS.md): a round is a run that ended in an error or a failure; the count is the failing runs before the first run that passed, and the run that passed is not counted.

## Compile errors

None.

## Registration refusals

None.

## Failed tests

None. (A sixth test, a file over 5 MiB is a 413, was added after green and passed first time; it is not in the task's list, it checks the "oversized request is refused" sentence.)

## Lookups (go doc / go list, in order)

1. `go get github.com/nevindra/bites/modules/storage`, then `go doc -all .../modules/storage`: the `Local` disk, `NewLocal(dir)` as a Component whose Check refuses a missing directory, `Store.PutFile`, `storage.Serve` (a `bites.File` with ranges and conditional requests), `ErrNotFound` as a 404.
2. `go doc ...storage.NewLocal`, `.Local`, `.Object`, `.Store`: the fields of `Object` (ContentType, Size) and the method list.
3. `go doc -all bites.Signer`, `bites.SignedURL`, `bites.FormFile`, `bites.AnyOf`, `bites.BearerToken`: `NewSigner(key)`, `Signer.SignURL(route, in, expires)`, `AnyOf(SignedURL(s), BearerToken(t))`, and the `FormFile` page with its `validate:"accept=..., maxsize=5MiB"` tag and the derived `MaxBody`.
4. `go doc -all bites.Compression`, `bites.NewULID`, `bites.ULID`, `bites.Now`, `bites.File`: `Options{Compression: &bites.Compression{}}`, a new unique key, the clock for the expiry.
5. `go doc -all .../bitetest` (from `hello`): `PostForm`, `bitetest.Form`, `bitetest.File`, `bitetest.Key`. The tests build the multipart body with the framework's helpers (`bitetest.Form` with `bitetest.File`), not by hand.

## Names guessed before looking up, and wrong

None. The one I was unsure of, the rule on a file field, was in the `FormFile` page: `validate:"accept=image/png image/jpeg image/webp,maxsize=5MiB"` (a space-separated list inside accept). `image/webp` is accepted by the tag, so WebP is among the sniffed types.

## Notes

- The `Form` section is still a field `Form struct{...}` (like `Body`), unlike `Path`/`Query`. The text field is `form:"title"` and the file `form:"file"`; the 400 for the text file is located `body.file` (the FormFile page says "a file as body.cover"), not `form.file`.
- `AnyOf(SignedURL, BearerToken)`: no token and no signature is a 401; a bad signature is a 403 and never falls back to the token (checked: link + "x" is a 403). Signature check happens before an unknown key is looked for, so unknown keys with a good token are a 404 and the link of an unknown key is a 404 from `Stat`.
- The signed URL is a path with `expires` and `signature` query parameters (not an absolute URL).
- Key = ULID + the extension of the sniffed type (`FormFile.Ext()`), never the client's file name.
- `STORAGE_DIR` unset or `TOKEN` unset is a `log.Fatal` in `main` with a message; an unusable directory is refused by `Local.Check` through `app.Manage(store)`.

## Hardest to guess

- Nothing hard this time. The page for `FormFile` carried the exact tag syntax, the route's derived `MaxBody` and the location name of an error; that is the one page I would have gotten wrong from memory.

## Added after green

- Wire names: the test now checks the raw upload answer has `"key":`, `"title":"dot"`, `"content_type":"image/png"`, `"size":` and the link answer has `"url":` and `"expires":`.
