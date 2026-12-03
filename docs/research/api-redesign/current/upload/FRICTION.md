# Friction log: the upload app

Build attempts to green: 1 (`go build` passed at the first try, `go vet` and `go test` passed at the first run, `-race` also). No compile error and no Registration refusal was hit, so none is quoted. The cost was all in reading, not in fixing.

## Doc lookups, in order, and why

- `docs/guide/getting-started.md`: to learn the shape of a handler, `App.Run` and the test entry point `bitetest.Start`.
- `docs/guide/forms-and-uploads.md`: to choose between `Upload`, `BodyReader` and `Multipart[T]` for "a title and one file". The "ask one question" paragraph answered it. Also for `Accept`, `MaxSize`, and the rule that `MaxBody` is required.
- `docs/guide/files.md`: to see how a file is returned. It turned out the storage guide has the answer (`storage.File`), so this page was read for nothing except ranges and conditional behaviour, which come free.
- `docs/guide/storage.md`: for `NewLocal`, `Put`, `storage.File`, and the "On the local disk" section for the signed URL.
- `docs/guide/security.md` (Authenticating a caller, Signed links) and `docs/guide/policies.md`: for `BearerAuth`, the `signedIn` policy idiom, `SignedBy` plus `Public()`, and how the two combine.
- `docs/guide/configuration.md`: to decide on the config module. I did not use it (see below).
- `docs/guide/testing.md` and `docs/reference/bitetest.md`: to look for a multipart helper. There is none, so the test builds the body by hand.
- `docs/guide/routing.md#linking-to-a-route`: for `Route.URL` to build the `Location`.
- `go doc` for `Multipart`, `FormFile`, `Dimensions`, `NewID`, `Signer.SignURL`, `Group.Policy`, `Service`, `Local`, `LocalOptions`, `BearerAuth`, `WithGzip`: to confirm signatures and to find that `Dimensions` cannot sit beside WebP.

## Rules the types did not tell me

- A route with `SignedBy` refuses every unsigned request with a 403, so the bearer download and the signed download cannot be one route. They are two routes (`/files/{key}` and `/dl/{key...}`) sharing one handler. This is a real design consequence the brief hides ("the download route accepts that signed URL"). I found it only by reading the `SignedBy` reference: a request with no `signature` is a 403.
- `Public()` inside a scope that states a `Policy` is refused, so the signed route must be registered on the app, not inside the `/files` group that carries the policy. I knew it from policies.md, not from any type.
- `Local` is a `Presigner` only when given both `Signer` and `URL`, and `URL` must match the route I register by hand (`/dl` against `/dl/{key...}`). Nothing checks that the two agree: a wrong `URL` would produce links that 404 at run time. I did not hit it but the types allow it.
- `Local.PresignGet` answers for a key that holds nothing, so `Link` does its own `Stat` to get a 404. The doc says so, the signature does not.
- `Accept` entries are matched by content, but `Dimensions` is refused beside `image/webp`. I dropped `Dimensions`, so there is no pixel bound on the upload (the brief asked for none). Only the doc says it.
- `MaxBody` on the upload route must be larger than `MaxSize` of the file plus the form framing: I wrote `6<<20` for a 5 MiB file. A `MaxSize` over `MaxBody` is refused at Registration, but the right margin for the multipart framing is a guess, not a rule I could read.
- The key's extension is the content type served, so the key is built from `form.File.Sniffed` through a map, never from the client's file name. This is documented in storage.md and forms-and-uploads.md, not in a type.
- The path field name must match the pattern (`{key}` and `{key...}` both fill `Path.Key`), the guide shows it only in a comment.
- The title has nowhere to live: there is no database and `storage.Object` carries no metadata, so the title is echoed in the 201 and lost afterwards. A real service would need a sidecar object or a table. Not a framework fault, but the brief's "file's metadata" is only what the upload answered.
- `bites.Caller`-style empty struct as the `BearerAuth` type worked (`type Caller struct{}`), but I was not sure it would until it compiled and ran. The docs always show a `User` with fields.

## Lines I think are boilerplate

- `signedIn`, the policy function whose body is `return nil`. Its parameter list is the whole check. It is a one-liner but it is a function that exists only to make `Caller` a dependency; a `bites.Policy`-from-Provider shortcut would remove it.
- The `BearerAuth` verifier: the two `sha256` sums and `ConstantTimeCompare` are four lines for "compare to a configured token". The guide says to compare hashes, so I did. A `bites.StaticToken(cfg.Token)` would be one line.
- `Stop: func(context.Context) error { return store.Close() }` in a `Service`: three tokens of ceremony to close a disk the framework could close if `Local` were a `Service`.
- The `Route[Key]` field `show` and the `f.show.URL(func(in *Key){...})` call, only to build `"/files/" + key`. Correct and typed, but long for the one place it is used. It also forces `f.show =` to be assigned at registration, which is an ordering rule (assign before the first request) that a zero `Route` only catches at the first call.
- `loadConfig`: 20 lines of `os.Getenv` and hex decoding. I did not use `modules/config` because its `Env` refuses an empty prefix, so the names would be `FILES_STORAGE_DIR` and not `STORAGE_DIR`, and a hex `SIGN_KEY` still needs a custom type. For four settings the plain version is shorter. `SIGN_KEY` as 64 hex characters is my choice; the docs say only "32 random bytes".
- In the test, 12 lines to build one multipart body with `mime/multipart` and `textproto`, because `bitetest.Request` has no multipart field. This is the largest block of boilerplate in the whole program, and I had to set the part's `Content-Type` by hand to avoid `application/octet-stream` being treated as a claim. A `bitetest.Multipart` helper is the obvious gap.
- `extensions[form.File.Sniffed]` plus `bites.NewID(ctx).String()` to build a key: two lookups the framework could offer as one (`f.File.Key()`), though that would be a second spelling.
- `Created[Meta]` has `Body` and `Location`; the 201 plus `Location` took 6 lines including the `Route.URL` error branch.

## What was easy

- One Input struct gave decoding, the 400 naming `body.file`, and the size limits. The refusal for a non-image needed no code.
- `storage.File` gave ranges, conditional GET and HEAD with nothing written.
- `WithGzip(bites.Gzip{})` is one option.
- `app.Run` with `signal.NotifyContext` is the guide's own snippet and covers graceful shutdown.
