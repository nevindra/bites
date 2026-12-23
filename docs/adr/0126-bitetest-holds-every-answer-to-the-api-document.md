# `bitetest` holds every answer to the API document

The document says what a route answers, and nothing checked that it did. A client generated from it trusts the statuses, the media types, the required members, the `enum` of an output and the format of a field; the encoder writes what the handler returns ([ADR 0042](0042-text-values-are-decoded-by-type.md)). An agent that returns an enum value the type does not list, omits a required header, or sends a wrong media type or member shape got a passing test and a wrong document. Decided 2026-12-13 ([issue 7](https://github.com/nevindra/bites/issues/7)), built the same day in `bitetest` and `internal/schemacheck`.

**Decision.**

- **Every answer a `bitetest.Client` reads from a route the document describes is validated against it**, on by default. A difference fails the test, naming the request, the status, the JSON path, what was expected and what came, and what to change.
- **The document is the app's own**, rendered to JSON lazily on the first request that needs bytes (`GET /openapi.json` or `OpenAPIDocument`, while `App.Check` still validates document-wide naming and shedding rules), with a placeholder `Info` when the app states none. `bitetest` checks each answer directly against the single matched route's resolved in-memory operation and shared finalized component maps without marshaling or parsing the whole OpenAPI JSON, and `bitetest`'s test cleanup drops the server's references to the `App` and contract document once the test ends.
- **Held:** the status, the required headers and each listed header's schema, the media type, a JSON body against its schema, and the `data` of each event of an `Events[T]`. A status of 400 or more that is not listed is held to the `default` response, which is every other problem+json answer.
- **Lenient where the document cannot say.** An unlisted 2xx passes when the listed success body is not JSON, since a `Stream`, `Bytes` or `File` states its status at run time. A `+json` media type is held to the `application/json` entry, `application/problem+json` excepted: at an error status that entry is the body `ErrorBody` states ([ADR 0012](0012-client-errors-are-400-problem-json.md)), which a problem is not. A 304 to a conditional request passes.
- **`c.WithoutContractCheck()`** is the opt-out, for a test that provokes an undescribed answer on purpose. There is no option of `New` and no environment variable: the opt-out is at the request that needs it, where a reader sees it.
- **The validator is `internal/schemacheck`**, standard library only, for the keywords bites writes. A keyword it does not know is not checked.
- **Production pays nothing.** The check is in `bitetest` and the engine path is not changed; the two hooks `bitetest` reaches the document through are set once at start.

**What the check found when it was built**, each fixed with it:

- A 400 the framework wrote with nothing to locate (a body that is not valid gzip, a path that is not normalised, a head the engine refuses) had no `errors` member, which `InvalidInput` requires ([ADR 0012](0012-client-errors-are-400-problem-json.md)). Every 400 now carries it.
- The document said the data of an `Events[string]` is JSON; it is the text as written ([ADR 0030](0030-streaming-is-a-return-type.md)).
- The generated application with `-auth`, `examples/users` and `examples/shop` returned statuses their routes did not state.

**What it costs** ([ADR 0003](0003-the-trade-budget.md)): none of the four axes. A test run pays only for resolving the routes it hits against the finalized component schemas in memory and for decoding each answer, never marshaling or parsing the full OpenAPI document.

**Refusals**: none. A failed check is a test failure that says what to change.

**Spec: none.** One test reads one answer at a time.

**What it fails at.**

- **A test must reach the answer.** A status no test provokes is not found here; `bites vet` ([ADR 0125](0125-bites-vet-reads-the-source-for-the-mistakes-the-compiler-and-app-check-cannot-see.md)) reads the ones written in the source.
- **A middleware that rewrites answers, and a `TextFormat` whose text does not have its format**, fail the tests that reach them. The first is a document that is wrong about the route, which `Describe` states or the test opts out of; the second is a wrong registration.
- **Not checked:** an `Undocumented`, static or mounted route, a `HEAD` body, WebSocket frames, answers read over `Conn`, and a body in a coding other than gzip.
- **An application whose tests upgrade** may fail where they passed. That is the point, and the message says how to fix or opt out.

**What was rejected.**

- **Off by default, turned on by an option.** A check an agent has to know about is a check it does not run.
- **Validating in the engine under a development flag.** It is a second path through every answer, and a flag left on in production.
- **Checking the enum in the encoder**, rejected in [ADR 0042](0042-text-values-are-decoded-by-type.md): an old row would turn a whole response into a 500. A test is where the drift belongs.
- **A JSON Schema library.** A third-party dependency, and the keywords bites writes are few.
