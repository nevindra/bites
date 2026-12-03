# Batteries of Django 5.x/6, Phoenix (+Ecto, LiveView), AdonisJS v6
[*] = distinctive or done notably better than a typical Rails/Laravel list.
Sources fetched: Django contents + ref/contrib + topics/tasks; Phoenix overview + LiveView welcome; AdonisJS guide sidebar. Failures: hexdocs.pm/phoenix/overview.html and phoenix_live_view/welcome.html needed the *.hexdocs.pm redirect (then OK); phoenix mix_tasks.html 404; adonisjs.com/packages rendered empty (category names only: Authentication, Authorization, Communication, Database, DevTools, Extensions, Messaging, Monitoring, Payment, Rendering, Security, Starter kits, Storage, Testing). Phoenix and Ecto details beyond fetched pages, and Django items marked (k), come from background knowledge, not fetched this run.

## Django
### Admin and content
- [*] admin: model-driven production CRUD UI generated from registrations (list filters, search, inline related editing, actions, history log, per-model permissions).
- [*] contenttypes: registry of every model as a content type; generic foreign keys/relations (comments, tags, audit on any model).
- [*] flatpages: DB-stored static pages served by a catch-all middleware, editable in admin.
- [*] redirects: DB-managed URL redirects (404 fallback middleware), editable in admin.
- [*] sites: one codebase/DB serving multiple domains; Site object per host (multi-tenant-ish).
- [*] sitemaps: XML sitemap generation from querysets/classes, index splitting, lastmod/changefreq/priority.
- [*] syndication: RSS/Atom feed classes from querysets.
- [*] humanize: template filters (intcomma, naturaltime, ordinal, apnumber, naturalday).
- [*] messages: one-time flash messages with levels/tags, cookie or session storage.
- [*] gis (GeoDjango): spatial fields, spatial queries/lookups, GDAL/GEOS, geo admin, distance functions.
- [*] postgres contrib: ArrayField, HStore, Range fields, full-text search, trigram, unaccent, exclusion constraints, bulk upsert helpers.
### Auth
- [*] auth permissions: auto add/change/delete/view perms per model, has_perm checks, per-object hooks via backends.
- [*] groups: named permission bundles assigned to users.
- [*] pluggable auth backends and swappable custom user model; PermissionRequiredMixin/LoginRequiredMixin; login_required/permission_required decorators.
- password validators (similarity, min length, common list, numeric); password hashers with automatic upgrade on login; password reset tokens (signed, expiring); built-in login/logout/password change/reset views.
- RemoteUserMiddleware (SSO header auth); session invalidation on password change.
### Data and ORM
- ORM with migrations autodetected from models (makemigrations/migrate/squashmigrations/sqlmigrate); [*] data migrations (RunPython) and migration graph with dependencies.
- [*] Q objects, F expressions, annotate/aggregate, window functions, Subquery/Exists, constraints (check, unique conditional), generated fields, db_default; select_related/prefetch_related.
- [*] fixtures (dumpdata/loaddata) and serializers framework (JSON, YAML, XML, JSONL).
- multi-database routing (DATABASE_ROUTERS); transactions (atomic, on_commit); model validation (full_clean) plus validators; managers/custom QuerySets; async ORM methods.
- [*] inspectdb: generate models from an existing database.
### HTTP, forms, templates
- [*] Forms framework: declarative forms, ModelForms, formsets, widgets, field-level + cross-field validation, rendering to HTML (one definition = render + validate + clean).
- [*] Generic class-based views (List/Detail/Create/Update/Delete, date-based archive views).
- URL dispatcher with reverse() and namespaces; template language (auto-escape, inheritance, custom tags/filters); middleware; file uploads with handlers; conditional GET decorators (condition, etag, last_modified); GZip, ConditionalGet, Common (APPEND_SLASH) middleware; streaming responses; FileResponse; request/response signing cookies.
- [*] staticfiles: collectstatic, ManifestStaticFilesStorage content-hash filenames.
- [*] Content Security Policy built in (5.x/6: CSP middleware + nonce, report-only).
- [*] Security middleware bundle: HSTS, SSL redirect, referrer policy, COOP, X-Content-Type, clickjacking (X-Frame-Options) middleware, host header validation (ALLOWED_HOSTS), CSRF with double-submit/Origin check.
- [*] cryptographic signing (Signer, TimestampSigner, signed cookies, dumps/loads).
### Operations and tooling
- [*] system check framework: registered checks (models, security, urls, templates, database) run by `check`, on runserver and `check --deploy`; errors/warnings with IDs and hints, extensible by apps.
- [*] management commands: any app adds `manage.py <cmd>`; call_command in tests; built-ins (shell, dbshell, showmigrations, diffsettings, createsuperuser, flush, sendtestemail, test).
- [*] signals: pre/post_save, pre/post_delete, m2m_changed, request_started/finished, setting_changed, custom signals.
- [*] AppConfig / INSTALLED_APPS: apps are the unit of reuse (models, templates, static, commands, checks, migrations all discovered per app); ready() hook.
- [*] Tasks framework (6.0): @task, enqueue(), TaskResult, priority/queue_name, takes_context; pluggable backends (Immediate, Dummy; no worker included); use with on_commit.
- caching framework (locmem, file, db, memcached, redis) with per-view/per-site/template-fragment cache, cache versioning, vary_on_headers; sessions (db, cache, file, signed cookie); email (SMTP, console, file, locmem backends, multi-part, EmailMessage); pagination (Paginator); logging config with AdminEmailHandler; i18n/l10n (gettext, makemessages/compilemessages, timezone support, localized formats); settings with diffsettings; async views/middleware (ASGI).
- [*] testing: TestCase wraps each test in a transaction rollback, test Client (sessions, login, follow redirects), RequestFactory, LiveServerTestCase, fixtures, override_settings, mail.outbox, assertNumQueries, assertTemplateUsed, assertContains, parallel test runner with per-process DBs, test DB auto create/destroy, SimpleTestCase.
- debug: technical 500 page with local vars, debug toolbar (3rd party), django-admin startproject/startapp scaffolding; WSGI/ASGI entry points; deployment checklist.

## Phoenix (+ Ecto, LiveView)
### Real-time
- [*] Channels: topic-based bidirectional sockets, join/handle_in/push/broadcast, transports (WebSocket, longpoll), authenticated socket connect, per-topic authorization.
- [*] PubSub: node-local and distributed (PG2/pg, Redis adapter) publish/subscribe; used by channels, LiveView and your own code, clustering-aware.
- [*] Presence: CRDT-backed who-is-online per topic across a cluster, with metas and diffs (join/leave), no central store.
- [*] LiveView: server-rendered stateful UI over WebSocket, diff updates, no hand-written JS; phx-click/phx-change/phx-submit bindings, JS commands, live navigation (patch/navigate), live layouts.
- [*] LiveView streams: server-side collection updates without keeping the list in memory (insert/delete/limit).
- [*] LiveView uploads: direct, chunked, with progress, previews, validation (types/size/count), and external uploads to S3/Cloud storage.
- [*] LiveComponents, function components, nested LiveViews (process isolation), async assigns (assign_async, start_async).
- [*] LiveView testing: render/click/submit against a live process in plain ExUnit, no browser (Phoenix.LiveViewTest); form validation tests, upload tests.
- [*] LiveDashboard: built-in ops UI: system/OS info, processes, ETS, request logger, metrics charts from telemetry, Ecto stats, applications, ports, sockets.
- [*] Optimistic UI / JS interop hooks, form recovery on reconnect, error boundaries, deployments and recovery guide.
### Generators and scaffolding
- [*] mix phx.new (flags: --no-ecto, --no-html, --binary-id, --database), project name checks.
- [*] phx.gen.auth: generates a complete, readable auth system (registration, login, magic link/password, confirmation, reset, sessions, settings, tests) into your code, not a library.
- [*] phx.gen.live / gen.html / gen.json / gen.context / gen.schema / gen.channel / gen.presence / gen.socket / gen.embedded / gen.secret / gen.cert / phx.routes / phx.digest.
- [*] Contexts: bounded modules as the unit of domain API; generators encourage them (design convention backed by tooling).
### Ecto (data)
- [*] Changesets: explicit cast/validate/constraint pipeline; separates external params from schema; tracks changes, errors, action; dedicated changeset per use case.
- [*] Ecto.Multi: named composable transaction steps with rollback and per-step results (multi-step atomic operations as data).
- [*] Schemaless queries and embedded schemas (embeds_one/many), virtual fields, Ecto.Type custom types, parameterized types, polymorphic via custom types.
- [*] Composable query DSL (queries are values, composed with pipes; compile-time checked fragments); preload strategies (separate query or join), Repo.stream, dynamic queries, subqueries, windows, CTEs.
- [*] Ecto.Adapters.SQL.Sandbox: each test checks out a connection inside a transaction, allowing concurrent (async) DB tests that roll back automatically; allowance for spawned processes.
- migrations (mix ecto.gen.migration/migrate/rollback), reversible change/up/down, constraints in DB, upsert (on_conflict), optimistic locking (optimistic_lock), multi-tenancy via prefixes and dynamic repos, read replicas.
- [*] Constraint-to-changeset-error mapping (unique/foreign key violations become field errors, not exceptions).
### Observability
- [*] Telemetry: built-in event emission across endpoint, router, channels, LiveView, Ecto; handlers + Telemetry.Metrics + reporters (StatsD, Prometheus, LiveDashboard).
- Logger metadata; request id plug; Plug.Telemetry; error pages with Phoenix.Endpoint.RenderErrors per format.
### HTTP, security, ops
- [*] Plug composition model: endpoint -> router pipelines (:browser, :api) -> controller; function plugs and module plugs; router scopes, forward, verified routes (~p sigils checked at compile time).
- [*] Verified routes: compile-time warnings for links to nonexistent routes.
- CSRF protection (Plug.CSRFProtection), session (cookie signed/encrypted, ETS), flash messages, secure browser headers (put_secure_browser_headers), CSP via plug, Plug.Parsers, Plug.Static with digest/cache manifest, Plug.SSL, check_origin for sockets, Phoenix.Token (signed/verified, max_age), Phoenix.Param, content negotiation (accepts), JSON/HTML views (formats), components with attrs/slots declared and compile-time validated, HEEx templates (HTML-aware, validated).
- Gettext i18n (PO files, plural forms, domains); Swoosh/Bamboo mail (separate lib); Mix releases + runtime config (config/runtime.exs); code reloader; asset pipeline (esbuild, tailwind, no node); Phoenix.ChannelTest, ConnCase, DataCase test case templates; mix phx.server, IEx REPL with remote shell into running node.
- [*] Clustering: distributed Erlang, libcluster, DNSCluster; hot code not required but supported; supervision trees give auto restart of per-connection processes.

## AdonisJS v6
### Core / DX
- [*] Ace CLI: built-in command framework; `node ace` generators (make:controller/model/migration/middleware/validator/command/provider/event/listener/mail/test/etc.); custom commands with typed args/flags, prompts, terminal UI (tasks, tables, spinners, colored logs), REPL.
- [*] Codemods/scaffolding: `ace configure <pkg>` edits adonisrc, env, middleware and config files automatically (idempotent AST edits); `ace add` installs+configures.
- [*] Assembler hooks, codegen, barrel files: generated route/typed manifests; type-safe route helpers and URL builder from routes.
- [*] Typed API client (Tuyau) + Transformers + TanStack query integration: end-to-end typed client generated from server routes/validators.
- [*] Env validation: `start/env.ts` schema (types, required, enums, URLs, secrets) fails boot with a clear message; env loaded per environment; `.env.test`.
- IoC container + DI via decorators (@inject), service providers with boot/register/ready/shutdown lifecycle; container bindings and swaps (fakes in tests); application lifecycle hooks; adonisrc.ts manifest (providers, preloads, commands, tests).
### HTTP
- Routing with groups, resources, route params matchers, domains, signed URLs, route brisk, named routes; HttpContext (ctx) passed to handlers; middleware (server, router, named) with type-checked names; body parser; request/response API; static file server; exception handler with reporters; debugging with `--inspect`.
- [*] VineJS validation: compile-once, type-inferred validator schema with custom rules, unique/exists DB rules (Lucid), conditional schemas, error messages i18n; also validates before controller runs.
- File uploads with validated size/ext; session (cookie, file, redis, memory, DB) with flash messages and session tagging.
- [*] Session tagging: sessions keyed to user, allow "log out other devices".
- [*] Edge templates: JS-based template engine with components, slots, partial layouts, props, @each/@if, i18n helpers; Edge VSCode extension.
- [*] Inertia adapter (React/Vue/Svelte SSR), Vite integration, hot reload via HMR; Hypermedia starter kit.
### Data
- [*] Lucid ORM: active record, query builder, migrations, seeders, model factories, relationships (hasOne/hasMany/belongsTo/manyToMany/hasManyThrough), preload, scopes, hooks, serialization, pagination, transactions, global transaction wrapper in tests, read/write replicas, multiple connections; schema-class generation.
- Redis integration (multi-connection, pub/sub, cluster); Atomic locks (@adonisjs/lock: Redis/DB/memory stores); Cache (@adonisjs/cache via bentocache: multi-tier L1/L2, tags, stale-while-revalidate, grace period); Queues (@adonisjs/queue / BullMQ based); Emitter (typed events); Health checks (/health endpoints, disk, memory, DB, Redis, custom checks, protected by secret).
### Auth and security
- [*] Auth guards: session, access tokens (opaque, DB-backed, abilities), basic auth, custom guard; typed user providers (Lucid, DB); remember-me tokens; `ctx.auth.use('guard')`.
- [*] OAuth server (v6 package): grants, tokens, OpenID Connect, MCP client registration, authorization server in-framework.
- [*] Ally: social auth (GitHub, Google, Twitter, Discord, LinkedIn, Facebook, Spotify, custom) with a driver-based API.
- [*] Bouncer: authorization abilities (functions) and policy classes, `bouncer.allows`, guest user support, policy discovery, usable in Edge (`@can`), response helpers.
- [*] Limiter (@adonisjs/limiter): rate limiting with stores (Redis, DB, memory), throttle middleware, blocking after exceeding, per-key; uses rate-limiter-flexible.
- Shield: CSRF, CSP, HSTS, X-Frame, content-type-sniffing, DNS prefetch headers bundle (@adonisjs/shield); CORS config; hashing (scrypt, argon2, bcrypt; legacy hash upgrade); encryption (AES-256-CBC + HMAC), message verifier; securing SSR apps guide.
### Digging deeper
- [*] Drive (FlyDrive): filesystem abstraction (local, S3, GCS, R2, memory fake) with signed URLs and visibility.
- [*] Transmit (SSE): server-sent events with channels, authorization per channel, Redis transport, a typed client.
- Mail (@adonisjs/mail): SMTP/SES/Mailgun/Postmark/Resend/Sparkpost, message builder, Edge email templates, queue, preview/fake.
- I18n (ICU message format, formatters, per-request locale, translation file checks); Logger (pino, child loggers, redaction); OpenTelemetry integration (traces/metrics instrumentation); 
- [*] Test doubles: container swap, fake emitter/mailer/drive/hash/limiter; time travel; `ace` console tests.
- [*] Japa test runner: tests suites (unit/functional/browser), API client plugin (apiClient + assertions on response), Playwright browser plugin, console tests for ace commands, DB assertions (assertRowExists), `testUtils.db().truncate/migrate/withGlobalTransaction`, route/cookie/session plugins, test file mapper.
- Terminal UI, REPL (`ace repl` loads container and models), Edge VSCode/Japa/Adonis extensions, starter kits (API, web, Inertia, slim).
- Scheduler/commands: no built-in scheduler in core (community adonisjs-scheduler); queue package official in v6.

## Synthesis: items a Rails/Laravel list often misses
- Django: system check framework with deploy checks; contenttypes/generic relations; per-model permissions + groups auto-created; sites framework (multi-domain); sitemaps; syndication feeds; flatpages/redirects in DB; messages levels; humanize; conditional GET decorators; fixtures/serializers; inspectdb; signing module; CSP middleware; test client + transactional test case + assertNumQueries; app registry/AppConfig reuse; Tasks framework; GIS; postgres-specific field/search kit.
- Phoenix: Presence; PubSub as a first-class distributed primitive; Channels; LiveView (+streams, uploads, test without browser); LiveDashboard; Telemetry events everywhere; Ecto.Multi; changesets with constraint->error mapping; SQL Sandbox concurrent DB tests; verified routes; phx.gen.auth as generated code; compile-time-checked components with attrs/slots.
- AdonisJS: env schema validation at boot; ace configure/codemods; Edge; VineJS compile-once typed validation; Bouncer; Limiter; Ally; Drive with signed URLs; Transmit SSE; health checks; typed API client generated from routes; session tagging (log out other devices); OAuth server + OIDC; atomic locks; multi-tier cache with SWR; OpenTelemetry; Japa API/browser/console tests with container fakes.
