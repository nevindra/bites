# File storage

**How an application keeps files: one interface over a directory, an S3-compatible store and memory, keys that cannot leave the store, a limit on every object, a handler that serves an object with ranges, and temporary URLs so a client can download or upload without the bytes passing through the application.**

**Guide:** [Storing files](../guide/storage.md) · **Reference:** [`storage`](../reference/storage.md)

## Overview

A file has to live outside the process, and where depends on the machine: a directory in development, S3 or R2 in production, memory in a test. `bites/storage` is the interface the handlers hold and three disks that keep the same promises, so what a test shows is what production does. It is a module because the S3 disk needs `net/http` and the core never imports it ([ADR 0019](../adr/0019-plain-http-handlers-are-a-slow-path.md)); it depends on the core only for `bites.File`, the signed URL and the clock.

```text
upload   route(MaxBody) -> BodyReader -> Store.Put(ctx, key, body, PutOptions{Size, ContentType, ...})
         a Form's FormFile -> Store.PutFile(ctx, key, file): opens, copies, closes, stores the sniffed type and the size
           key rules -> size vs MaxSize -> disk
           Local  .put-<random> in the key's folder -> Sync -> rename          the old object or the new one
           S3     size known: one PUT, streamed     Size 0: 8 MiB parts, aborted on failure
           the body is held to its size: one byte too many stops the write before its end
download route(Policy) -> storage.Serve(ctx, store, key) -> Stat -> bites.FileOpen(key, size, modTime, open) + ETag
           the core answers ranges, If-None-Match, HEAD; Open runs only when a body is sent
direct   Presigner.PresignGet / PresignPut -> Signed{URL, Header, Expires}
           S3     SigV4 query string; the PUT signs Content-Length and Content-Type
           Local  LocalOptions.GetLink / PutLink: functions of the application that call signer.SignURL(route, in, expires)
                  for the two routes it registers (behind seal.SignedURL(signer))
           Memory memory://key?method=...&expires=...
```

## Rules

1. **One interface of six methods, growth by optional interfaces, and every disk held to it by a suite.** `Put`, `PutFile`, `Open`, `Stat`, `Delete`, `List`; `PutFile(ctx, key, f bites.FormFile)` is the one way a form's file is stored on every disk, taking its size and its sniffed type from the file and none of `PutOptions`; `Presigner` and `Copier` are asserted where needed, and a new capability is never another `Store` method; `Copy` is a function; `storagetest.TestStore` has a subtest for each promise of each doc comment. [ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md), [ADR 0086](../adr/0086-a-store-is-held-to-its-interface-by-a-conformance-suite-in-bitetest.md)
2. **A key is checked by one rule before any disk is touched, and never changed.** No leading, trailing or doubled `/`, no segment starting with a dot, no control character or backslash, 1024 bytes of UTF-8, and on Local no part over what a file system holds (249 bytes for the last, 255 for the others); a refusal is a 400 whose message is the rule and never the key. Local also opens its directory as an `os.Root`. [ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md)
3. **Limits are on by default.** `MaxSize` 1 GiB (64 MiB in memory), a body is held to its size, a list page to 1000, a temporary URL to 15 minutes and at most 7 days, a direct upload to an exact size. [ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md), [ADR 0077](../adr/0077-four-principles-in-the-order-they-win.md)
4. **A write is whole or absent, and a body is never held.** Local renames a synced temporary file; S3 streams one request or aborts a multipart upload; a heap growth of under 1 MiB for 128 MiB on S3 with a known size and 8.8 MiB with an unknown one, 84 KiB on Local for 256 MiB. [ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md), [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md)
5. **Everything is private, and the content type is stored with the object.** No public disk; `Put` sniffs nothing, so with no type given it is the key's extension and the application still makes the key, while `PutFile` stores the type the framework sniffed from the form's file, never the one the client declared. Local keeps the type in a sidecar that records the ETag it describes. [ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md), [ADR 0065](../adr/0065-static-files-are-a-route-with-twins-cache-rules-and-a-fallback-that-never-hides-a-404.md)
6. **One way to serve and one way to hand out a URL.** `storage.Serve` for a handler (an object that is not an image other than SVG, a PDF, a video or an audio is a sandboxed download, never a page of the application's origin), `Presigner` for a temporary URL; Local's is a bites signed URL made by the `GetLink` and `PutLink` functions the application gives `NewLocalWith` (each one line that calls `signer.SignURL(route, in, expires)`), and the two routes are the application's, each added to a Router that states its policy and the download one behind `seal.SignedURL(signer)`; the module registers no route. [ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md), [ADR 0101](../adr/0101-a-signed-url-carries-an-expiry-and-a-signature-and-is-checked-before-the-input-is-decoded.md), [ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)
7. **An error says what failed, on which key, and whether repeating is safe.** Only a call that passed its checks is said to be safe to repeat, and a create-only write whose answer was lost is never retried, since the retry would find the caller's own object. A client's mistake carries its status, an S3 failure carries the store's code and the option to check, and a disk is a Component whose `Check` finds a wrong credential, or a missing or unwritable directory, at start: `storage.NewLocal(dir)` touches nothing and is given to `app.Manage`, so a mistyped path is a refused start and never a new empty disk that loses files on the next deploy. [ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md), [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md) | `bites/storage`: the interface, the key rules, the three disks, `PutFile`, Local as a Component, the S3 signer and why not an SDK, the size and the limits, the temporary URLs, the errors, and what was left out |
| [0064](../adr/0064-a-file-answers-its-own-conditional-and-range-requests.md) | the `bites.File` the module returns, whose ranges and validators the core answers |
| [0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md) | the `BodyReader` a handler passes to `Put` |
| [0101](../adr/0101-a-signed-url-carries-an-expiry-and-a-signature-and-is-checked-before-the-input-is-decoded.md) | the signed URL Local's `GetLink` and `PutLink` are made of |
| [0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md) | why it is a package of the core module |

## Open questions

- **A built-in provider for an instance role, IRSA or a web identity.** The disk calls a `CredentialsFunc` for every request, so an application on a role writes one that caches the temporary keys; the module ships `StaticCredentials` only. A provider is added to the module when two applications write the same one.
- **`storage.Routes(app, store)`** would make the two routes of Local's temporary URLs in one call; it waits for an application that writes the same two twice.
- **Retries of a streamed `Put` on S3.** The disk has none of its own. Given an `httpclient.Client` with `Retry`, it declares its calls idempotent and gives a part held in memory a `GetBody`, so a read, a delete and a part are repeated; a body streamed from the caller cannot be replayed from a reader and is sent once, until an application asks for a spool.
- **Resumable uploads from a browser** (tus, client-side multipart) are not built; a signed `PUT` is one request of one size.
- **A measurement of throughput against the S3 SDK**, which was not made: the decision rests on dependency size and on the memory bound, and no application has asked for a number.
