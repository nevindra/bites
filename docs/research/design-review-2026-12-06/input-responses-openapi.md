# Request input, typed handlers, responses, errors, OpenAPI

Agent report, at `485e7ec`, checked against the code. These are claims to verify before fixing, not decisions.

1. **[MUST-FIX] [high] `validate:"required"` is refused with "drop required", and dropping it loses the non-empty check.**
   - **Evidence:** `internal/wire/fieldrules.go:385`, `tags.go:71`.
   - **Why it misleads:** in go-playground, `required` also rejects `""`, `0` and an empty list. In bites a plain field only has to be present, so an agent that obeys the message now accepts `{"name":""}`.
   - **Fix:** name the equivalent rule: "a plain field is already required; to refuse an empty string or list write `min=1`", ideally with the replacement for the field's kind.

2. **[MUST-FIX] [high] `time.Duration` is read silently as an integer of nanoseconds, from every source.**
   - **Evidence:** `internal/wire/text.go:159` decodes it as a plain `int64`. `jsoncodec` and `internal/openapi` have no case for `Duration`.
   - **What happens:** `?timeout=30` means 30ns, `?timeout=5s` is a 400 "expected an integer", and the document says `integer int64`.
   - **Also wrong:** decisions.md D1 assumes `default:"5s"` works on a `time.Duration`. It does not.
   - **Fix:** decode Go duration text (`5s`) in text and JSON and describe it as a string with a pattern, or refuse `time.Duration` at Registration and say what to use.

3. **[MUST-FIX] [high] The `code` member from `WithCode` is not in the API document.**
   - **Evidence:** `problemProps` (`openapi.go:1830`) has no `code`, and `"code"` appears 0 times in the three goldens. ADR 0088 line 9 and the `WithCode` comment (`problem.go:48`) both say every route's problem schema states it.
   - **Why it matters:** a `bites ts` client cannot branch on the code its server sends.
   - **Fix:** add `code: {type: string}` to `Error` and `InvalidInput`, with a golden assertion.

4. **[MUST-FIX] [high] Some document mistakes surface only at start, not in `app.Check()`.**
   - **Evidence:** `buildDocument` runs in `start()` (`app.go:979`) and panics there (`openapi.go:1735`). `Check()` (`router.go:394`) never builds the document.
   - **What slips through:** two types given one `SchemaName`, a forbidden character, or a name that is another type's default. Each passes `app.Check()` and the `check` command, then panics on deploy. That contradicts ADR 0007.
   - **Fix:** build or validate the document inside `Check`, returning `RegistrationError`s.

5. **[MUST-FIX] [med] The documented 400 schema no longer matches what the server writes.**
   - **`rule`:** its description (`openapi.go:1861`) lists `nonempty`, `positive` and `check`, and `check` is not a rule code. It omits `pattern`, `format`, `multiple`, `members`, `unique` and `readonly` (`internal/wire/constraint.go:28-41`).
   - **Bounds:** `min` and `max` are typed `integer`, while the writer (`problem.go:335-380`) sends float bounds, `exclusive_min`, `exclusive_max` and `multiple`.
   - **Fix:** generate the schema from the rule constants, with `rule` as an `enum`. Type the bounds as `number` and add the missing members. Fix errors.md rule 1 too.

6. **[MUST-FIX] [med] A handler's own 400 does not fit the documented 400.**
   - **One way:** every route with input references `InvalidInput`, which requires `errors` (`openapi.go:1044`, `1856`). `bites.BadRequest(...)` writes no `errors` (`problem.go:408`), so a client validating against the schema rejects it.
   - **The other way:** the multipart 413 lists located errors (`multipart.go:633`) but is documented as plain `Error`.
   - **Fix, one of:** have `statusAnswer` write `"errors":[]` for a 400; make `errors` optional; or drop `BadRequest` in favour of `InvalidAt`, so a 400 has one spelling.

7. **[MUST-FIX] [med] A `Validate` method on a type nested inside `Body` is skipped silently.**
   - **Evidence:** `hasValidate` is called only on the `Body`/`Form` field's own type (`compile.go:269`). A `Validate` on `LineItem` in `Body.Items []LineItem` is never run and never refused. Only the WebSocket path checks message types (`websocket.go:824`).
   - **Fix:** walk the body's type graph at Registration and refuse any nested `Validate`, naming `(*Input).Validate`. Or run nested `Validate`s with their location prefix, as pydantic does.

8. **[MUST-FIX] [med] A cookie name sent twice is a 400.**
   - **Evidence:** `cookieLine` feeds the same repeat check as the query (`decode.go:230-236`, `msgRepeated`).
   - **Why it matters:** browsers send same-name cookies when one is set on both `/` and `/app`, or on a domain and its subdomain (RFC 6265 §5.4). The user is locked out with a 400 until the cookies are cleared. ADR 0010 and ADR 0042 do not discuss it.
   - **Fix:** take the first value, as net/http does, and log the duplicate.

9. **[MUST-FIX] [med] A header list does not follow RFC 9110 §5.3.**
   - **Plain `[]string`:** filled per header line and never split, so `X-Tags: a, b` is one element.
   - **`,comma` header:** goes down the scalar path (`compile.go:1062-1064`), so two lines are a 400 "sent more than once".
   - **Why it matters:** proxies may legally merge or split such lines, so the result depends on the infrastructure.
   - **Fix:** for a header slice, always join repeated lines and split on commas. Keep `,comma` for the query.

10. **[MUST-FIX] [med] Several mistakes become a 500 after the handler has already committed its write.**
    - **Which:** an empty `Created.Location` (ADR 0013), a `Route.URL` panic, a OneOf with no variant chosen, and a `Bytes` with a bad content type (`outplan.go:347`).
    - **Why it matters:** a client retrying the failed POST creates a duplicate. The log line already makes the mistake visible.
    - **Fix:** for `Created`, send the 201 without `Location` and log at Error. For the others, have `bitetest` fail any test that logs these lines.

11. **[WEAK] [med] A `Timeout` throws away a successful result with no trace.**
    - **Evidence:** ADR 0049 answers 503 "whatever the handler returned", and logs only past twice the deadline.
    - **Fix:** when the dropped result was a success, log at Warn every time and say in the 503's detail that the operation may have completed. State the 503 in the document for a route with `Timeout`.

12. **[WEAK] [med] `InvalidAt` locations are unchecked, though D7 says they are.**
    - **What D7 says:** "an `InvalidAt` location the route lacks is logged and fails a `bitetest` test".
    - **What exists:** `answerLocated` has no lookup, and `bitetest` has only `ExpectInvalid`.
    - **Fix:** the compiled plan knows every location (`WriteWireTable`). Check on the error path, log a Warn, and have `bitetest` fail on it.

13. **[WEAK] [med] The natural way to flag a field from a handler is a 500.**
    - **What happens:** the handler receives its Input by value, so `bites.Invalid(&in.Body.SKU, ...)` points into a copy and is a 500 (`validate.go:65`). An agent who learned `Invalid` from `Validate` writes exactly this.
    - **Fix:** a vet analyzer or `bites check` that flags `Invalid(&in…)` outside `Validate`, or have `bitetest` fail on the log line.

14. **[WEAK] [med] A 5xx message reaches the client, and `InternalServerError` is a second way to write a 500.**
    - **What happens:** `InternalServerError("save failed: %v", err)` sends the error text as written (`problem.go:266`), which can leak SQL or host names.
    - **Fix:** remove it, or log the message of any 5xx `StatusError` and send only the status title.

15. **[WEAK] [med] A 5xx found in the error chain is not logged.**
    - **Evidence:** `answerError` (`decode.go:726-745`) logs only the mapper's 5xx and plain errors.
    - **What is lost:** `fmt.Errorf("db: %w", bites.ServiceUnavailable(...))` loses "db: …" unless `AccessLog` is on.
    - **Fix:** log every 5xx with the whole chain.

16. **[WEAK] [med] An `any` or `map[string]any` output becomes `{}` silently.**
    - **Evidence:** `describe.go:138` gives `KindAny`, and `bites ts` turns it into `unknown`. ADR 0076 refuses a `MarshalJSON` type for the same reason.
    - **Fix:** refuse `any` in an output with "declare a struct, or use `RawJSON[T]`", or require an explicit free-form opt-in.

17. **[WEAK] [med] `bites ts` types `int64` and `uint64` as `number`, which loses digits above 2^53.**
    - **Evidence:** `cmd/bites/ts.go:409`. ADR 0114 rejected `bigint`, but large ids and amounts are corrupted in silence.
    - **Fix:** refuse, or loudly flag, a 64-bit integer whose `maximum` is not within 2^53. Or offer a string-encoded int64 type.

18. **[WEAK] [med] Unknown query keys are ignored by default, although ADR 0042 names the trap.**
    - **The trap:** a misspelled filter "returns every row and looks exactly like a filter that worked".
    - **Why the default can change:** bites serves no pages (ADR 0078), and API clients rarely carry `utm_*`.
    - **Fix:** refuse by default, with `AcceptUnknownQueryKeys()` as the opt-out.

19. **[WEAK] [low] An undeclared error status drifts from the document without warning.**
    - **What happens:** a handler returning a 404 or 409 not listed in `ErrorStatuses` is answered with no log. Undeclared `WithMembers` gets a Warn (`problem.go:496`).
    - **Fix:** warn once per (route, status).

20. **[WEAK] [low] `return nil, nil` from a handler returning `*T` is a 200 `null`.**
    - **Evidence:** `jsoncodec/encode.go:369`. A forgotten not-found looks like success.
    - **Fix:** make a top-level nil pointer with a nil error a logged 500, or refuse `*T` as the whole return type.

21. **[WEAK] [med] Doc comments still name retired rule methods.**
    - **Where:**
      - `SendsHeader` (`openapi.go:285`): "a named type with Length, Range, Pattern, Format or an Example method".
      - `date.go:22`: "a Check method may return it".
      - `mapFieldOf` (`compile.go:1089`): "a key type with Values".
      - ADR 0021: "Path, Query, Header, Cookie and Form section", and "a decimal bounds its value with Check".
    - **Fix:** grep every exported comment and ADR Decision for the 14 retired names and for "section".

22. **[WEAK] [low] The design pages disagree with each other and with ADR 0042.**
    - **Unknown query keys:** typed-handlers.md rule 4 says one is ignored; request-input.md rule 4 and ADR 0042 say a route, group or app can refuse it.
    - **Quoting the client's value:** request-input.md rule 9 says a message "never quotes the client's value"; errors.md rule 1 says up to 64 bytes.
    - **Unknown JSON members:** request-input.md never states that one is a 400 (ADR 0015) or names `AcceptUnknownMembers`.
    - **Numbering:** openapi.md numbers its rules 1b, 4a, 4b, 4d, 4c.

23. **[WEAK] [low] ADR 0049's `ErrorMapper` example uses 422, which ADR 0012 rejected.**
    - **Evidence:** it maps SQLSTATE 23503 and 23514 to 422. The `StatusError` fields are also exported, so the `&StatusError{...}` literal the page forbids compiles.
    - **Fix:** use 400 or 409 in the example, and either unexport the fields or drop the "never a literal" rule.

24. **[DEEPEN] [med] An enum lives on each field, not on its type.**
    - **What happens:** D1 makes `oneof` a per-field tag, so a `Status` type used in five places repeats its list five times, and the document has five inline enums. D1 itself says "what stays on a type is the type's meaning".
    - **Fix:** let a named type declare its values once, become one `enum` component, and be checked wherever it decodes, as Huma and ogen do.

25. **[DEEPEN] [med] Money has no good shape.**
    - **What happens:** a decimal type must be registered with `JSONSchemaOf` and then "takes no rule tag" (ADR 0076). `multipleof` on a float is only a tolerance (ADR 0021).
    - **Fix:** ship a core decimal-as-string type that takes `min`, `max` and `multipleof` exactly. At least teach the int64-cents pattern in the requests guide.

26. **[DEEPEN] [low] DELETE with a body is refused, and `MaxFields` is app-wide.**
    - **Evidence:** a body on DELETE is refused (`compile.go:200`), which blocks bulk-delete by ids.
    - **Fix:** allow `Body` on DELETE behind a route option, and make `MaxFields` a route option like `MaxBody`.
