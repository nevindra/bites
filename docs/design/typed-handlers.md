# Typed handlers

**What a handler is, how its types become the contract, why a mistake in them is refused at Registration, and why it answers only by returning.**

**Guide:** [handlers](../guide/handlers.md) · **Reference:** [app](../reference/app.md)

## Overview

A typed handler is a function that takes a context and one Input and returns an output value and an error. It never sees the connection or a response writer. Its Input is one flat struct, and each field says where its value comes from with its own tag (`path:"id"`, `query:"page"`, `header:"X-Token"`, `cookie:"session"`), the tag being the exact wire name; the fields named `Body` and `Form` are the request body.

```text
api.Get("/users/{id}", users.Get)          api is a Router from app.Public() or app.Require(policy);
         |                                  users is a struct the application owns
         v   app.Check (Registration) reads the handler's types once, by reflection
   route pattern  ---- checked against ---->  Input fields and their tags
         |                                     (a mismatch is a RegistrationError, with route, field, file and line)
         v
   plans: decoder, encoder, error locations, API description
         |
   per request: walk the plans with offsets, call the handler, write the return value once
```

Get, Post and the other route methods are generic methods of `Router` (Go 1.27), so the compiler knows the Input and output types at the call. The call records the route and its line; `app.Check`, which `ListenAndServe`, `Serve` and `bitetest.New` call, compiles every route and returns everything that does not fit as `RegistrationErrors`, every mistake of the app at once, each naming the line of the call that added it. One test that checks the application turns every such mistake into a failing test. What the check does not give is a compile-time guarantee, except for the mistakes the types already forbid (a route with no policy, a handler without an error result): an application with no test that checks it finds out when it starts.

## Rules

1. **A mistake in a handler's types is refused when the route is registered.** Registration reads the Input and output types once, checks them against the route pattern and builds the decoder and encoder; a `{id}` with no field for it, a field the pattern lacks, or a type that cannot be decoded from text or encoded to JSON is refused by `Check` with the route, the field and the file and line of the call that added the route (`RegistrationError`); a mistake that depends only on the call itself (a nil handler, a pattern that is not one) panics at the call. Every mistake has a row in the refusal table, and the checks live in one place so a code generator could call them later. [ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)

2. **A typed handler answers only by returning.** It is `func(ctx context.Context, in In) (Out, error)` with no writer: status, headers and body come from the returned value or error and the framework writes the response once, so a second write, a header after the body and a double body cannot be written. A handler that wants to write as it goes returns a `Stream`. [ADR 0009](../adr/0009-the-response-comes-only-from-the-return-value.md)
3. **A route's input is exactly one flat struct, each of whose fields says where it comes from with a `path`, `query`, `header` or `cookie` tag, or is named `Body` or `Form`; a route with no input takes `struct{}`.** An untagged field of any other name is filled by a Provider or refused at Registration. A `Body` on a GET, HEAD or DELETE route is refused, `Opt` and lists are refused in a `path` field, and an Input has at most 64 tagged fields and 8 lists. A single struct was chosen over one argument a part because Go has no variadic generics; a struct of tagged fields may be embedded in an Input to share fields. [ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md)

4. **In the `path`, `query`, `header` and `cookie` fields an unknown query parameter is a 400 unless a route, a group or the app accepts it (`AcceptUnknownQueryKeys`), and a non-list field sent twice is a 400.** A misspelled filter that is ignored returns every row and looks like a filter that worked, and bites serves no page that a tracking tag would decorate, so an ambiguous or unknown request is refused. [ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md)
5. **A handler reaches Postgres and other services through the struct it is a method of.** The application builds and owns the struct and registers its method value; the framework has no container, no injection, no registry of services and no global state for them. Values that depend on the request, such as the authenticated user, are Providers (`app.Provide(fn)` with `fn(ctx, d D) (T, error)`), a separate decision, and who may call a route is the Router it is added to, never a field of the Input. [ADR 0014](../adr/0014-services-are-plain-go-values.md)
6. **What only a function body shows is found by `bites vet`.** A location written for `InvalidAt`, a `OneOf` with no variant, a status the route does not state and a `Bytes` with no `ContentType` are read from the source, and a finding is made only when it is certain. [ADR 0125](../adr/0125-bites-vet-reads-the-source-for-the-mistakes-the-compiler-and-app-check-cannot-see.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0007](../adr/0007-mistakes-are-refused-at-registration.md) | a mismatch between a handler's types and its route is refused at Registration, which is `App.Check`, with route, field and the line of the call; every mistake is returned at once |
| [0009](../adr/0009-the-response-comes-only-from-the-return-value.md) | a typed handler holds no writer; the response is the return value, written once |
| [0010](../adr/0010-one-input-struct-with-sections-by-field-name.md) | one flat Input struct whose fields say where they come from |
| [0014](../adr/0014-services-are-plain-go-values.md) | what a handler uses (a pool, a client, a store) is a field of the struct the handler is a method of; the framework owns no container |
| [0125](../adr/0125-bites-vet-reads-the-source-for-the-mistakes-the-compiler-and-app-check-cannot-see.md) | `bites vet` reads the source for the mistakes the compiler and `app.Check` cannot see |

## Open questions

- **Compile-time refusal.** The check runs when the program starts, so an application with no test that builds its router learns on deploy; code generation would refuse at compile time and waits for proof that start-up is not enough ([ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md), [roadmap](../roadmap.md#the-definition-of-finished)).
- **A handler that wants to write as it goes** must use the streaming return type, which costs more than a plain answer ([ADR 0009](../adr/0009-the-response-comes-only-from-the-return-value.md), [responses](responses.md)).
- **Bounds on the tagged fields** (64 fields and 8 lists a section) are a judgement about what a real API reaches ([ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md)).
- **How an Input gets a field that is not a request part** is the Providers design ([middleware and Providers](middleware-and-providers.md)).
