# upload: friction log

- Model: sonnet
- Start: Sat Dec  5 22:22:42 WIB 2026 (start of the whole study)
- End: Sat Dec  5 22:28:27 WIB 2026 (this program)

## What I knew about bites before go doc

My session loaded the repository's CLAUDE.md (project instructions) before the brief. From it, outside go doc: bites is a Go HTTP framework where a handler's types are the contract; mistakes are refused at Registration by `app.Check()`; `app.Public()`/`app.Require(policy)` make a Router; `bitetest.New(t, app)`; words Policy, Provider, Component, Upload ("a multipart Form, an Upload" as opt-in features); problem+json everywhere. I knew no signature or tag.

## Lookups (in order)
1. `go doc -all github.com/nevindra/bites.{FormFile,Upload,Signer,File,FileRoot,SignedURL,BearerToken,Compression,Route.URL}`: the form field with a sniffed type (FormFile with `accept=`/`maxsize=`), serving a file with ranges and validators (File, FileRoot), signed links (Signer.SignURL, SignedURL), compression.
2. `go doc bitetest.FileField`, `bites.SniffedTypes`, `bites.AnyOf`, `bites.NewID`: the test's file part, one policy accepting a token or a signed link, a unique key.

## Wrong guesses
None.

## Rounds
Compile errors: 0. Registration refusals: 0. Failed tests: 0. Failing rounds: 0 (go build, vet, test, test -race green the first time).
Test helper: I built the multipart body with `bitetest.Request{Form: bitetest.Form{..., "file": bitetest.File(name, data)}}` (the framework's helper exists, so no hand-made multipart).
