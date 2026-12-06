# FRICTION: upload

- Model: opus
- Start: Sat Dec  5 22:27:27 WIB 2026
- End: Sat Dec  5 22:28:32 WIB 2026

## What I knew about bites before go doc

Not nothing: the same as in `jobs/FRICTION.md`. My session was loaded with the repository's CLAUDE.md, which names `app.Public()`, `app.Require(policy, ...)`, `app.Check()`, `bitetest.New(t, app)`, `Session[T]`, "a multipart `Form`, an `Upload`", `Options.ShutdownGrace`, the module list, and from commit messages `App.Guard`, `Options.Hosts` and others. Nothing it named was specific to this task beyond "a multipart `Form`" and "an `Upload`". By this program I had also read, in jobs and realtime, the core overview and much of the core and bitetest `go doc -all`.

## Lookups, in order

1. Core `-all`: File and its constructors (ranges, conditional requests), FormFile (accept/maxsize rules sniffed from the bytes, MaxBody derived, a 400 at form.<field>), Policy, BearerToken, SignedURL, AnyOf (a present wrong signature is a 403, not a fall-through), Signer, NewSigner, SignURL.
2. `go doc -all .../modules/storage` (from the scratch dump): NewLocal (a Component whose Check refuses a missing directory), PutFile, Stat, Serve (a bites.File with ranges, ETag, 404 on ErrNotFound).
3. Core `-all`: ParseKey (64 hex characters), Key, Secret/NewSecret, SniffMediaType/SniffedTypes, and grep of "compress" for Options.Compression and the note that images are not compressed.
4. `bitetest` `-all` (already read): PostForm, Form, File, Key(), Fresh, WithHeader, ExpectHeader.

## Guessed names that were wrong

None.

## Compile errors

None.

## Registration refusals

None. (I had wondered whether `accept=image/webp` would be refused as a type the sniffer cannot tell; it was accepted.)

## Failed tests

None.

## Build rounds to green

0 failing rounds: `go build`, `go vet`, `go test` and `go test -race` passed on their first run.

## Notes

- The multipart bodies are built with the framework's test helper: `bitetest.Form{...}` with `bitetest.File(name, bytes)`, sent by `Client.PostForm`.
- The tests use `storage.NewLocal(t.TempDir())` for STORAGE_DIR and `bitetest.Key()` for the signing key.
- The start-up log states the derived limit: `upload POST /files: max body bytes, derived from the Form's MaxSize, MaxFormBytes and MaxParts value=6422528`.
- Ran the binary from the scratch directory: with no STORAGE_DIR it stops with my own message; with a directory that does not exist it stops with the storage module's: `storage: the directory ".../nope" does not exist: create it (mkdir -p ...), or give NewLocal the directory that holds the files`.
- The file key is `bites.NewID(ctx)` plus `FormFile.Ext()`; the title is only echoed.
