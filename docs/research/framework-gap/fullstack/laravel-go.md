SOURCE NOTE: laravel.com/go/docs (and /go/docs/, /go, /go/docs/installation, /go/docs/master/installation, /docs) all fail with HTTP 403 (Cloudflare "Just a moment" challenge, WebFetch and curl). Fallback: the same docs are the Markdown sources in github.com/laravel/go-framework (branch 0.x, docs/*.md, with docs/documentation.md as the sidebar). Fetched 68 of 68 pages (git clone) plus the sidebar. Depth: all headings of every page read, plus targeted reads (routing, handlers, requests, middleware, models, relationships, queues, database drivers, testing fakes, validation rules, logging, session). Page bodies not all read in full, so per-feature detail is heading-level. Failed URLs: all laravel.com/go/docs* URLs (403).
Framework is beta; module path go.laravel.com; Go 1.27+; built on net/http + goroutines; Node needed for Inertia/Vite frontend.

## Getting Started
- Installer CLI `laravel new` (picks Go; `--go`): downloads app skeleton, creates .env, installs frontend deps, compiles; default starter = Inertia + React + TypeScript + Tailwind + Vite Plus; auto-update prompt; PATH conflict resolution with Herd/Composer installer
- Local dev server (`laravel dev`-style run, hot reload via internal reload pkg), Reverb started alongside, verification commands, health checks
- AI-agent development: AGENTS.md/CLAUDE.md project instructions, .agents/skills (writing-laravel-go-apps, validation-and-input, database-and-models, auth-and-authorization, queues-and-workflows, inertia-frontend, testing), version-matched docs embedded (internal/docs, docs-path script), cloud agents
- Configuration: .env + environment detection (APP_ENV), built-in settings, typed `*config.Config`/`*config.Env`, own settings struct, debug mode (APP_DEBUG), base path, config in tests
- Directory structure: bootstrap/app.go (laravel.Options), routes/{web,api}.go, handlers/<pkg>, models, services, jobs (jobs.All), commands, events/listeners, resources (views, js), storage, tests; "packages" as app units
- Deployment: single compiled binary, graceful stop, behind LB, health route (/up), connection limits, run migrations, queue workers + scheduler as processes; Laravel Cloud deploy
- `key:generate` (APP_KEY)

## Architecture
- Request lifecycle: create app -> kernel -> global middleware -> routing -> handler -> response -> shutdown; startup code placement
- Services: explicit `Services` struct constructed in services.New (no reflection/container autowiring); interfaces vs concrete types; reusable HTTP clients; import-cycle guidance; shared-state/concurrency rules; swap in tests
- Context: request-scoped context.Context carrying app, user, session, logger; hidden values; own values; memoizing with Once (keyed); work after response; background work; cancellation when request ends

## The Basics
- Routing: Get/Post/Put/Patch/Delete/Options, Match, Any, Handle(http.Handler); HEAD via Get; Redirect routes; View and Inertia routes; route:list; params `{id}`, optional params, constraints, model binding in params (`model.FromRoute`); named routes; groups (prefix, middleware, name prefix, domain routing, head metadata); resource routes (+nested, singleton, per-action middleware); fallback; form method spoofing; current route; request limits (body size); timeouts; CORS; health route; Web/API/Bare route sets with APIPrefix
- Handlers: `func(r *web.Request) *web.Response`; errors via `web.Fail(err)`; handlers with dependencies (closures/services); standard http.Handler adapters
- Middleware: define, global, per route, groups (web, api), exclude, ordering, parameterized (struct with settings); defaults: trusted proxies, SecurityHeaders, TrustHosts, HandleCORS, SpoofMethods, TrimStrings, ConvertEmptyStrings, EncryptCookies, StartSession, ValidateCSRFToken, auth.Session, inertia.Middleware; m.Replace/m.Remove; rate limit mw; cache headers mw; standard net/http middleware adapter
- Requests: path/host/method, headers, content negotiation, cookies, input (query, form, JSON, raw body), old input, files (upload, name/type/ext, store), typed validated input `r.Validate[T]()`, IP (proxy-aware), input transformation in middleware
- Validation: struct + `Rules()` method using `validation.For(f, rule.Field(&f.X, rules...))` (no tags); optional fields, stop on first failure, transforms; responses (browser: redirect back with errors+old input; API: 422 JSON); Inertia/template error display; multiple forms per page, error bags; authorize request; rules added from request context; in-handler validation (`validation` w/o request), add errors after; conditional rules; nested objects; lists (Each, contains, distinct); custom messages and labels; custom rules (incl. DB-querying)
  rules: Accepted Declined After AfterOrEqual Before BeforeOrEqual AfterToday BeforeToday TodayOrAfter TodayOrBefore Alpha AlphaDash AlphaNum ASCII Letters Numbers Symbols MixedCase Base(64) Between Min Max Size Confirmed Date DateEquals DateFormat DateTime Decimal DecimalBetween Different Same Digits DigitsBetween MinDigits MaxDigits Email Exists Unique(ignore row, filter rows) Extensions Mimes File Image Filled Present Missing Prohibited Required GT GTE LT LTE HexColor In NotIn IP IPv4/6 MACAddress JSON Lowercase Uppercase MultipleOf Numeric Regex NotRegex StartsWith EndsWith DoesntStartWith DoesntEndWith String Timezone ULID UUID UUIDVersion URL URLSchemes Password (+ current password, hash.Password for bcrypt 72-byte cap) Each Field
- Responses: web.Text, JSON, HTML, Inertia, Created/NoContent, status+headers, cookies; redirects (to route, with flash, intended, status codes, RedirectRoute); files (downloads, inline file responses, generated-content downloads); streamed responses, streamed JSON, event streams (SSE); custom response types
- URL generation: route URLs, params, domain params, models as params, path URLs, package assets, current URL, signed URLs (+validation middleware, invalid handling)
- Session: drivers database, redis, file, cookie, memory (SESSION_DRIVER; SESSION_LIFETIME); get/put/flash/forget/regenerate; custom session stores
- Cookies: read/send, attributes, delete, encryption (+exclusions)
- CSRF: token protection, forms + JS/Inertia token, URI exclusions, subdomain acceptance
- Error handling: debug mode, returning errors, custom error types with own status/response/context, HTTP errors with headers, invalid-input errors, expected failures vs panics, error pages, custom handler (report/ignore/render/adjust all responses/keep input out of old input), inspecting errors, testing errors
- Logging: LOG_LEVEL, LOG_FORMAT (text/json); channels stderr, stdout, daily (comma-combined, per-channel level/format); structured fields; request context + request IDs; command/job/schedule context; errors/panics; framework log lines; Sentry sink
- Tracing: OpenTelemetry OTLP export (OTEL_* env), Sentry exporter, sampling, auto spans (requests, DB, jobs...), own spans, cross-service propagation, alternate exporters

## Frontend
- Inertia (React/Vue/Svelte): middleware, root view, render pages with props, deferred props, load-when-visible, lazy/optional props, shared data, links+prefetch, forms (validation errors, flash, redirects), polling, live props (broadcast-driven refresh with throttling), error pages, expired pages, history encryption, asset versioning, SSR, testing (scoped assertions, partial reloads)
- Views: render by name, nested dirs, exists, render to string, data passing, shared data, passing markup, fragments, hot reload/deploy, package views, view tests
- Templates (own engine; Blade-like): escaped output, missing data, JS data embedding, literal braces, comments, expressions/operators, if/else/checks, loops + loop index, set variables, layouts, includes, components + attributes, helpers (Vite assets, URLs, head, forms+CSRF, errors/old input, users/abilities, feature flags, session), value formatting, list helpers, user functions, whitespace control, debugging
- Head metadata: titles, defaults, error pages, per-route and per-page metadata with layering, Open Graph/Twitter, icons/hints/tags, JSON-LD structured data (head/jsonld), head testing
- Vite: dev server, script/style tags, static asset processing, env vars, CSP nonces, SRI, test mode

## Digging Deeper
- Broadcasting: drivers reverb, log, discard (BROADCAST_CONNECTION); events -> channels (public/private/presence), payload, custom broadcasts, subscription authorization, Echo client, client events, connection status, dispatch options, one-off broadcasts, queue/transaction aware, broadcasttest fake
- Cache: stores memory (default), database, redis, failover, discard; multiple stores; get/put/remember/stale-while-revalidate, counters, forget, memoized reads; atomic locks (cross-process, refresh); logging; custom stores; test
- Concurrency/Tasks: concurrent run, first-result, concurrency limit, time limits/pauses, background tasks, tasks in transaction, ticks (periodic, where they run, testable)
- Console: commands (args/options, exit status), registration, styled output, quiet/verbose, prompts (validate, menus, suggestions, multiline, unattended), progress bars (collections), spinner, signals, long-running, background work, command tests; make:command make:job make:migration; built-ins: route:list, key:generate, migrate*, db:seed, schema:dump, queue:* (work retry failed forget flush clear restart pause continue retry-batch), schedule:* (work list clear-cache), cache:clear/prune, search:* (index import flush delete-index), feature:purge, workflow:cancel, reverb:start, vendor:publish, help
- Events: define events/listeners, register, multi-event listeners, package listeners, dispatch (failure handling, background), queued listeners (queue opts, job methods, debounce), after-commit semantics, eventtest fake
- Feature flags: features table, defined features (stored names), rich values, check per user/team/scope/guest/global, middleware, share with Inertia pages, eager loading, before hooks, update/purge, custom stores, feature.Fake
- File storage: disks local (default), public, s3 (S3-compatible, AWS creds), Laravel Cloud Object Storage, read-through disks; on-demand disks; get/download/URL/temporary URL/metadata; put, streaming large files, copy/move, uploads, delete, directories; FakeDisk
- HTTP client: methods, JSON/form/attachments, headers, auth (token/basic), base URLs, URL params, timeouts, retries, error handling (EnsureSuccessful), concurrent requests, streaming/SSE, transport options, dedicated clients, logging, httpclienttest (fake responses, sequences, callbacks, streamed, assertions, stray request prevention)
- Package development: Register method adding services, routes, middleware, views, assets (Vite), migrations+seeders, commands+schedules, feature flags, errors, logging, startup checks; vendor:publish; package tests
- Processes: run external processes, failed handling, shell, options (cwd, timeout, env, input), streaming output, start/wait/signals, concurrent, processtest fake (results/failures/stray prevention)
- Queues: drivers database, redis (blocking), sqs (FIFO, large payloads), cloud, sync, discard; custom connections/drivers; jobs = struct with Handle(ctx) error, registered in jobs.All; models/services in jobs; dispatch (connection/queue/delay, after-commit, sync, bulk, debounced); tries/timeouts/backoff, error limiting; release/delete/fail; failure handlers; job middleware; chains; batches (callbacks, cancel, inspect, prune); worker (options, concurrency, restart, pause/continue); failed jobs (retry, forget, flush); events; queuetest fake
- Rate limiting: throttle middleware (per-client/IP/user, several limits, dynamic limit, responses), rate.Attempt/Hit/Check/Clear/Limit/PerSecond/PerMinute/PerDay, TooManyAttemptsError, uses cache store
- Task scheduling: in-code schedule (commands, programs, queued jobs), schedule:work/list, frequencies (EveryTenSeconds, EveryMinute, Hourly, Daily, DailyAt, Weekdays, Weekly, WeeklyOn, Cron...), constraints (When, Skip, Between, Environments), timezones, WithoutOverlapping, run-on-one-runner, naming, ordered tasks, sub-minute tasks, output, hooks, events, schedule from packages, tests
- WebSockets: Reverb local server, Pusher protocol, app credentials, address, TLS, allowed origins, timeouts/limits, client events, rate limiting, multiple apps, debugging; production = managed Reverb (Laravel Cloud)
- Workflows: durable workflow engine: store tables, define, start runs (once, attributes, delete data), steps (retries, timeouts, permanent failure, parallel steps), deterministic Handle rules, versioning runs in flight, sleeping, wait/resume (early resumes, typed tokens, resume/webhook URLs, inboxes), inspect/cancel (commands), events, custom stores, tests (fake starts, run in test)

## Database
- Database: drivers postgres, mysql (MySQL/MariaDB), sqlite (each its own package, compiled in via Options.Drivers); multiple connections, time precision, driver options; select/exec, binding, bulk insert, struct mapping, returning IDs, JSON/enum/UUID/IP/date/decimal types, streaming, errors; transactions (deadlock retry, after-commit callbacks, manual, concurrent work in tx); multi-DB, runtime-opened DBs; read/write split + sticky reads; query logging + listeners; raw database/sql access
- Query builder: Get/First/Find/Sole/Value/Pluck/Exists/Count/Sum/Avg/Min/Max, chunk/stream; select, where family (Eq/Gt/Ge/Lt/Le/Ne, In, NotIn, Null, Like, Between, Column, Date/Month/Year/Today/Past, JSON contains/length, full-text, vector similarity, subqueries, exists, distinct-from), Or, conditional When, order/group/having/limit/offset, joins, unions, raw expressions, insert/upsert/update/delete, locks (pessimistic), debugging
- Pagination: length-aware, cursor, per-page, URL customization, multiple paginators, manual, JSON, view links, Inertia links, infinite scroll
- Schema builder: create/alter/rename/drop tables, column types (ID, String, Text, Integer, Boolean, Decimal, Date, Timestamp(s), JSON, Vector...), modifiers, defaults, generated columns, change/rename/drop columns, indexes (unique, vector), foreign keys (ForeignID/UUID, constraint toggles), check constraints, large-table changes, schema inspection
- Migrations: make:migration, Go migration structs, framework tables, no-transaction migrations, multi-DB support, migrate/status/fresh, create missing DB, production confirm, registration + package migrations, squash (schema:dump)
- Seeding: seeders, factories, call other seeders, muted events, idempotent, db:seed, auto after migrate, production force, test seeding
- Redis: connections, clusters, commands, pipelines/transactions, Lua scripts, Pub/Sub, blocking commands, reconnect, runtime connections

## Models (generic ORM, not Active Record)
- Models: plain structs + json/db tags (`db:",default"`), package-level generic funcs `model.Query[T]()`, `model.Find[T]`, `model.Create(ctx,&m)`, FromRoute[T]; table/column naming, PKs (int64, UUID), timestamps, enum columns, JSON columns, multi-column values; retrieve/filter/aggregate/subqueries/paginate/scopes/chunk/stream/order/compare; route binding (custom key, nested); create (from form, many, firstOrCreate-style, upsert, replicate); update (only sent fields, all columns, increment, mass, reload); delete; in transactions; serialization; hooks; events (muting; which writes fire them); testing
- Relationships via struct tags `model:"has_one|has_many|belongs_to|belongs_to_many|has_one_through|has_many_through|morph_to|morph_one|morph_many|morph_to_many|morphed_by_many"`; has-one-of-many; filtered relationships; query/filter by related, by count; eager loading (nested, constrained, counts, sum/min/max/avg/exists, load into existing); create/update through relations; attach/sync/join-row columns; join-row models; polymorphic loading/filtering/writing; serialization of relations/aggregates; misspelled relation panics listing valid names
- Factories: definitions, parents, states, create/make, sequences, relationship factories, recycling, after-create callbacks, bulk insert, fake data (unique, passwords, repeatable seeds)
- Search (Scout-like): engines database, meilisearch, typesense, turbopuffer, discard; searchable struct tags (text/filterable/sortable, prefix/fulltext); filter/order/load relations/paginate; semantic + hybrid search with embeddings (own embedder, store in DB, or engine-embedded); index sync (queued, pause, import/flush); custom engines; tests

## Security
- Authentication: user type, auth.Session middleware, login Attempt (throttled, remember-me, login existing user, custom failure), current user, protect routes (guest redirect, guest-only), logout (+other devices), change password, stateless auth, tests
- Authorization: policies/abilities (responses, no-record abilities, guests, super-admin before hook, DB-querying abilities), checks (extra args, form authorize, non-user types), share abilities to views/Inertia, tests
- Email verification: setup, send links, verify, require verified middleware, change email, custom email
- Encryption: encrypter (AES via APP_KEY), key rotation, encrypt other types, encrypted model columns (lists/structs, queries, re-encrypt command)
- Hashing: bcrypt (BCRYPT_ROUNDS=12), Make/Check/NeedsRehash, 72-byte limit
- Password reset: reset links, reset form, login-after-reset, link check, custom email
- Social login: Google, GitHub, Microsoft; users table prep, routing, link existing accounts, cancel handling, scopes/params, user details, org restriction, custom providers

## Communication
- Mail: mailers resend (templates/topics), ses, log, failover, custom; mailables, mail views + components, plain text, layouts, preview; recipients, queued, background; attachments, inline images; tracing/logging; custom transports; mailtest
- Notifications: channels mail, SMS, Slack, package channels, custom channels; notifiables; queued, on-demand; per-notifiable channel choice; notificationtest
- Slack: Slack app setup, route to own/customer workspaces (OAuth distribution), blocks, message options, buttons/menus + interaction handling, replies, slacktest
- SMS: Telnyx driver, log sender (default), senders, phone numbers, queued, smstest

## Utilities
- Dates/time: current time, timezones, format, arithmetic, compare, diffs, calendar dates (date.Date), durations, parsing, storing, time travel in tests
- Lottery: odds-based probabilistic callbacks (used for session cleanup), testable
- Strings and Numbers: `str` pkg (case, plurals, substrings, replace, shorten/wrap, pad/mask/clean, match, random strings, ids/ULID/UUID), `number` pkg (money formatting), numeric.Decimal

## Testing
- laraveltest client `tests.New(t)`: requests by path/named route, headers, input, file uploads, cookies/sessions, ActingAs, follow redirects; assertions (status, redirect, headers/downloads, content, validation errors); JSON + fluent JSON assertions; Inertia, view, head, error assertions; database (refresh DB, seed, assertions); fakes (broadcasttest, eventtest, httpclienttest, mailtest, notificationtest, processtest, queuetest, slacktest, smstest, FakeDisk, feature.Fake); replace dependencies; time travel; call code directly; console command tests; plain `go test`

## Notable design choices
- No reflection DI container: explicit `Services` struct built in services.New; handlers are plain funcs `func(*web.Request) *web.Response`; app composed in bootstrap/app.go `laravel.Options` (Routes, Middleware, Drivers, ...)
- Errors as values: handlers return `web.Fail(err)`; framework maps errors to 404/422/redirect-back by type and by client (browser vs API/Inertia)
- Validation is code, not tags: `Rules()` method with `validation.For` + `rule.Field(&f.X, ...)` pointer-to-field (type-safe, renamed-field safe); `r.Validate[T]()` generic
- Generic ORM: package-level generics (`model.Query[T]`, `Find[T]`, `FromRoute[T]`, `mailtest.AssertSent[T]`), relationships declared via struct tags, no codegen; runtime panic on bad relation names with valid list
- Everything optional is a driver/package: DB drivers compiled in per package, queue/cache/session/mail/search/broadcast drivers chosen via env vars, `discard`/`log`/`sync`/`memory` safe defaults
- Code generation limited to `make:command|job|migration` scaffolding; jobs/events registered in lists (jobs.All); migrations are Go
- Context-centric: request context carries app/user/session/logger, used by model/db/cache/queue calls (`model.Create(r, ...)`)
- Batteries included: full-stack (Inertia React/Vue/Svelte, own template engine, Vite, Reverb websockets, queues, workflows, scheduler, search incl. vector/semantic, social login, notifications) built on net/http
- Fakes per subsystem as `*test` packages installed on a test client; one fake per kind per client
- AI-agent affordances shipped in-repo: AGENTS.md, .agents/skills, version-matched embedded docs
