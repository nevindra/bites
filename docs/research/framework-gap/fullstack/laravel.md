# Laravel feature inventory (docs 13.x, current major)
Source: laravel/docs repo, branch 13.x (the markdown laravel.com/docs renders), every page in documentation.md fetched, 106 files, none failed. Section/heading lists taken from each page; driver/rule lists grepped from the text. Counts are from the page text.
Format: - feature: what; variants/drivers.

## PROLOGUE
- Release notes / upgrade guide / contribution guide: process pages, no runtime feature.

## GETTING STARTED
### Installation
- Installer: `laravel new` CLI, Herd (macOS/Windows) bundles PHP/nginx/DB; starter-kit choice at create time; AI setup (Boost) offered.
- Env-based config: .env per environment; DB defaults SQLite (migrations run automatically on create); MariaDB 10.3+, MySQL 5.7+, PostgreSQL 10+, SQLite 3.26+, SQL Server 2017+.
### Configuration
- config/*.php files + `config()` helper/`Config` facade (dot keys); `env()` only inside config.
- .env types: bool/null/empty casts; multi-word values quoted; `${VAR}` interpolation.
- Current environment: `app()->environment('local','staging')`, `App::isProduction()`.
- Encrypted env files: `env:encrypt` / `env:decrypt` with key, per-environment files.
- Config caching: `config:cache`; Config publishing: `config:publish`.
- Debug mode (APP_DEBUG) and Maintenance mode: `down`/`up`; `--secret` bypass token, `--render` prerendered view, `--redirect`, `--retry`, `--refresh`; file or cache driver (multi-server); Octane aside; pre-rendered maintenance view; PreventRequestsDuringMaintenance middleware.
### Agentic Development (new)
- Laravel Boost: MCP server for the app (tools: app info, DB schema/query, logs, browser logs, tinker, docs search, URL), AI guidelines files, agent skills, versioned documentation search API; integrations with agents (Claude Code, Cursor, Codex, Copilot, Gemini, ...).
### Directory Structure / Frontend / Starter Kits / Deployment
- Structure: app/ (Console, Events, Exceptions, Http, Jobs, Listeners, Mail, Models, Notifications, Policies, Providers, Rules, Broadcasting), bootstrap/app.php (fluent app config: routing, middleware, exceptions), config, database (factories, migrations, seeders), public, resources, routes, storage, tests.
- Frontend choices: Blade + Livewire (PHP) or Inertia with React/Vue/Svelte; Vite bundling.
- Starter kits: React, Svelte, Vue (Inertia), Livewire; auth built on Fortify: login/register/reset/verify, 2FA (TOTP + recovery codes), passkeys, rate limiting, Teams (teams/invitations/roles), WorkOS AuthKit variant (SSO/social/passkeys), Inertia SSR, community kits, `laravel new --using`.
- Deployment: server reqs (PHP ext list), nginx config, FrankenPHP, directory perms, optimize (`optimize`: config/event/route/view caches), `reload`, health route `/up` (+DiagnosingHealth event), Laravel Cloud / Forge.

## ARCHITECTURE CONCEPTS
- Request lifecycle: public/index.php -> bootstrap/app -> HTTP/Console kernel -> providers register+boot -> router -> middleware -> response.
- Service container: bind, singleton, scoped, instance; interface-to-impl; contextual binding (`when()->needs()->give()`); contextual attributes (`#[Config]`, `#[Auth]`, `#[Cache]`, `#[DB]`, `#[Log]`, `#[Storage]`, `#[Tag]`, `#[CurrentUser]`, custom); primitives; typed variadics; tagging; extending; auto-resolution via reflection; `make/makeWith`; method injection `App::call`; resolving/rebinding events; PSR-11.
- Service providers: register()/boot(), `bootstrap/providers.php`, deferred providers, `$bindings`/`$singletons`.
- Facades: static proxy over container; real-time facades (`Facades\` prefix); facade-vs-DI/helpers; facade class reference table; Contracts: interfaces for each service (`Illuminate\Contracts`), contract reference.

## THE BASICS
### Routing
- Verbs: get/post/put/patch/delete/options/any/match; Redirect routes, View routes; `route:list`; routing customization (api routes opt-in `install:api`).
- Params: required/optional, regex constraints (`where`, `whereNumber/Alpha/AlphaNumeric/Uuid/Ulid/In`, global `Route::pattern`), encoded slashes.
- Named routes; groups: middleware, controller, subdomain, prefix, name prefix.
- Route model binding: implicit (by key / custom key / scoped / soft-deleted `withTrashed` / `missing` handler), implicit enum binding, explicit binding (`Route::bind`, `resolveRouteBinding`, child bindings).
- Fallback routes; rate limiters (`RateLimiter::for`, per-user/IP, by-segment, multiple limits, `throttle:` middleware, response callback, Redis-backed throttle); form method spoofing; current route access; CORS (config/cors, preflight handling); route caching.
### Middleware
- Define/register: global, route, groups (web/api defaults), aliases, priority sorting, parameters, terminable middleware; built-ins: TrimStrings, ConvertEmptyStringsToNull, EncryptCookies, AddQueuedCookies, PreventRequestForgery (CSRF + origin check), PreventRequestsDuringMaintenance, HandlePrecognitiveRequests, InvokeDeferredCallbacks, Authorize, auth/guest/verified/signed/throttle/can/password.confirm. `#[Middleware]` attributes on controllers.
### CSRF
- Token per session, `@csrf`, `X-CSRF-TOKEN`, `X-XSRF-TOKEN` cookie (encrypted), origin verification (Sec-Fetch-Site) as primary defense, URI exclusions, test bypass.
### Controllers
- Basic, single-action (`__invoke`), controller middleware (attributes), authorization attributes (`#[Authorize]`), resource controllers (`Route::resource`, `apiResource`, partial `only/except`, nested/shallow, naming, param naming, scoping, localized verbs `create/edit`, supplemental routes, singleton resources, `creatable/destroyable`), constructor/method DI.
### Requests
- Access: path/url/method/is(), headers, bearerToken, ip/ips, content negotiation (`expectsJson`, `accepts`, `prefers`), PSR-7 bridge.
- Input: `input/query/post/string/integer/boolean/date/enum/collect`, dot/array notation, `only/except/all`, presence (`has/hasAny/filled/missing/whenHas/whenFilled`), `merge/mergeIfMissing`, old input flash (`old()`), cookies, input trimming/normalization.
- Files: `file()/hasFile()/isValid()`, `store/storeAs/storePubliclyAs`, path/extension/mime guessing; trusted proxies; trusted hosts.
### Responses
- Strings/arrays/models auto-JSON; response objects, headers, cookies (+ encryption exceptions), redirects (named route, action, external, with flash, `back()`, `withInput`), view/json/jsonp/markdown/download/file responses, streamed responses, streamed JSON, SSE (`eventStream`), streamed downloads, consuming streams client-side (`useStream`), response macros.
### Views / Blade / Vite
- Views: nested dirs, `first`, `exists`, data passing, `View::share`, composers, creators, view caching (`view:cache`).
- Blade: echo escaping `{{ }}` / raw `{!! !!}`, directives (@if/@unless/@isset/@empty/@auth/@guest/@production/@env/@switch/@for/@foreach/@forelse/@while/@continue/@break, `$loop`), `@class/@style`, `@checked/@selected/@disabled/@readonly/@required`, `@include` family, `@once`, `@php`, `@fonts`, comments; components (class and anonymous, slots, attributes bag, merge, `@props`, `@aware`, dynamic `<x-dynamic-component>`, index components, inline view components, package-registered), layouts via components or `@extends/@section/@yield`, `@csrf/@method/@error`, `@stack/@push/@prepend`, `@inject`, inline `Blade::render`, fragments (`@fragment`, htmx-friendly), extending (custom directives, echo handlers, custom if).
- Vite integration: `@vite`, HMR, `laravel-vite-plugin`, aliases, Vue/React/Svelte/Inertia, asset URL processing, fonts (providers + local), refresh-on-save for Blade, asset prefetching, custom base URLs, env vars, disable in tests, SSR, CSP nonce, SRI, arbitrary tag attributes, dev-server CORS.
### URL Generation
- `url()`, `route()`, `action()`, `asset()`, current/previous URL, named route URLs with params/query/model keys, signed URLs (`URL::signedRoute`, `temporarySignedRoute`, `hasValidSignature`, `signed` middleware, `signed:relative`, ignore params), fluent `Uri` objects, default values (`URL::defaults`).
### Session
- Drivers: file (default), cookie, database, memcached/redis, dynamodb, array. Get/put/push/pull/forget/flush/has/exists/missing, flash/reflash/keep/`now`, regenerate/invalidate, session cache (`session()->cache`), blocking (`block()`/`->block` locks), custom drivers.
### Validation
- Quickstart: `$request->validate`, redirect-with-errors / 422 JSON for XHR, `$errors` in Blade, `old()`, bail, nested dot rules, optional/nullable, error bag formats.
- Form Request classes (`rules`, `authorize`, `messages`, `attributes`, `prepareForValidation`, `passedValidation`, `after()` hooks, `stopOnFirstFailure`, redirect targets).
- Manual validators (`Validator::make`, `validate`, `fails`, named bags, `after`), validated input (`validated()`, `safe()->only/except/merge`), error message API (`first/get/all/has`), custom messages/attributes/values in lang files.
- Rule count: ~130 rule strings: accepted(+_if) active_url after(+_or_equal) alpha(+_dash,_num) anyOf array(+keys) ascii bail before(+_or_equal) between boolean confirmed contains current_password date(+_equals,_format) decimal declined(+_if) different digits(+_between) dimensions distinct doesnt_contain/end/start email encoding ends_with enum exclude(+_if/_unless/_with/_without) exists extensions file filled gt/gte/lt/lte hex_color image in in_array in_array_keys integer ip json list lowercase mac max max_digits mimes mimetypes min min_digits missing(+_if/_unless/_with/_with_all) multiple_of not_in not_regex nullable numeric present(+_if/_unless/_with/_with_all) prohibited(+_if/_unless/_if_accepted/_if_declined) prohibits regex required(+_if/_unless/_with/_with_all/_without/_without_all/_array_keys/_if_accepted/_if_declined) same size starts_with string timezone ulid unique uppercase url uuid.
- Rule builders (`Rule::`): in, notIn, unique (ignore, where, soft deletes), exists, enum, dimensions, email(modes), file()/image() fluent, date(), password, requiredIf/prohibitedIf closures, anyOf, contains.
- Conditional rules: `sometimes`, `Rule::when`, `exclude_if`, `Validator::sometimes`; arrays (`*.field`, error index/position placeholders); files (`File::types()->min()->max()`, `Rule::imageFile`); passwords (`Password::min()->letters()->mixedCase()->numbers()->symbols()->uncompromised()`, `Password::defaults`); deriving rules from JSON Schema (new); custom rules: rule objects (`make:rule`, `ValidationRule`, `DataAwareRule`, `ValidatorAwareRule`), closures, implicit rules.
### Error Handling
- Handler config in bootstrap/app (`withExceptions`): `report`, `render`, `dontReport`, `reportable/renderable` exception methods, log levels per exception, `throttle` reported exceptions (Lottery/Limit), `context`, `shouldRenderJsonWhen`, HTTP exceptions (`abort`, `abort_if`), custom error pages `resources/views/errors/{code}.blade.php`, fallback `4xx/5xx`, `report()` helper, `dontFlash`, Ignition/error page in debug.
### Logging
- Monolog-based; channels/drivers: single, daily, monthly(new), slack, syslog, errorlog, monolog (any handler), custom, stack, papertrail via socket, null, emergency; deprecation channel; RFC5424 levels (`emergency..debug`); contextual info (`Log::withContext`, `shareContext`); `Log::channel/stack/build`; Monolog customization via `tap`, handler channels, factory channels; Pail (`pail` tail with filters: `--filter --message --level --user`).

## DIGGING DEEPER
### Artisan Console
- Tinker REPL; `make:command`; signature DSL (args, options, `?`, `*`, defaults, shortcuts, descriptions); closure commands (`Artisan::command`); isolatable commands (`--isolated`, lock); arrays/options; prompt for missing input; I/O (`argument/option/ask/secret/confirm/choice/anticipate`, `info/warn/error/line/table/progress bar/newLine`), Prompts integration; auto-discovery of `app/Console/Commands`; `Artisan::call/queue`, `callSilently`; signal handling (`SIGINT/SIGTERM` trap); `composer dev` / `dev` command (parallel server+queue+logs+vite) customizable/filterable; stub publishing/customization (`stub:publish`); events (ArtisanStarting, CommandStarting/Finished).
### Broadcasting
- Drivers: Reverb (first-party WebSocket), Pusher Channels, Ably, Mercure; log, null. Client: Laravel Echo (+ React/Vue/Svelte hooks `useEcho`).
- Public/private/presence channels, channel auth callbacks and channel classes (`make:channel`), `ShouldBroadcast`/`ShouldBroadcastNow`, `broadcastOn/As/With/Queue/When`, `toOthers` (X-Socket-ID), anonymous events, rescuing broadcasts (`ShouldRescue`), client events (whispers), encrypted private channels, model broadcasting (auto events on create/update/delete, `BroadcastsEvents`, `broadcastOn` conventions), broadcast notifications.
### Cache
- Drivers: array, database, dynamodb, file, memcached, redis, null, failover, octane. Get/put/add/remember/rememberForever/flexible (stale-while-revalidate)/forever/pull/forget/flush/increment/decrement/many ops/`Cache::store`; memoization (`memo` store); tags (redis/memcached); atomic locks (`Cache::lock`, `get/block/release/owner/restoreLock/forceRelease`, closure form); concurrency limiting; failover store; custom drivers; events (CacheHit/Missed/KeyWritten/KeyForgotten).
### Collections
- ~160 fluent methods (map/filter/reduce/groupBy/keyBy/pluck/chunk/sortBy/partition/pipe/tap/when/macro...), higher-order messages, macros/Macroable, Lazy collections (generators, `cursor`, `LazyCollection::make`, `lazy`, `takeUntilTimeout`, `tapEach`, `remember`), Enumerable contract.
### Concurrency
- `Concurrency::run([...])` in forked child processes (process/fork/sync drivers), named results, timeouts, `Concurrency::defer`.
### Context
- Request-scoped context (`Context::add/get/push/pull/forget/hidden`), auto-added to log lines and queued jobs (dehydrating/hydrated hooks), stacks, hidden context, events.
### Events
- Events + listeners (`make:event/listener`), auto-discovery by handle(Event) type hints, closure listeners, `Event::listen`, queued listeners (`ShouldQueue`, `$connection/$queue/$delay`, `release`, failed, middleware, unique listeners, debounced listeners, `ShouldQueueAfterCommit`/`afterCommit`), `dispatch`, `dispatchIf/Unless`, `Event::defer`, subscribers, `ShouldDispatchAfterCommit`; `Event::fake/assertDispatched/assertNotDispatched/assertListening/fakeFor`.
### File Storage
- Flysystem; disks: local, public (+`storage:link`), s3 (and S3-compatible: R2, MinIO, DO Spaces), ftp, sftp, scoped, read-only, read-through; on-demand disks; get/put/putFile/append/prepend/copy/move/delete/exists/missing/download/url/temporaryUrl/temporaryUploadUrl/size/lastModified/mimeType/path; streaming (`writeStream/readStream`), visibility, upload handling, directories (`files/allFiles/directories/makeDirectory/deleteDirectory`), image manipulation hook, `Storage::fake`, custom filesystems.
### Helpers
- Arr, Number, Str, Fluent strings, paths (`app_path`, `base_path`, `storage_path`...), URLs, misc (`abort`, `auth`, `back`, `blank/filled`, `cache`, `collect`, `config`, `cookie`, `csrf_field`, `dd/dump`, `dispatch`, `env`, `event`, `fake`, `info`, `logger`, `now`, `old`, `optional`, `policy`, `rescue`, `retry`, `session`, `tap`, `throw_if`, `tap`, `value`, `view`, `with`...) ~160 helpers; Benchmark, Dates (Carbon helpers), Deferred functions (`defer()`, run after response), Lottery, Pipeline, Sleep (fakeable), Timebox, URI.
- Numbers: `Number::format/currency/percentage/fileSize/forHumans/spell/ordinal/pairs/clamp/abbreviate`.
### HTTP Client
- Guzzle wrapper: verbs, request data (json/form/multipart/body/query/attach), headers, auth (basic/digest/bearer), timeout/connect timeout, retries (backoff, when), error handling (`throw`, `onError`, `failed/ok/...`), Guzzle middleware/options, concurrent `Http::pool` + `Http::batch` (then/catch/finally), macros, base URL/`Http::withOptions`, URI templates; testing: `Http::fake` (patterns, sequences, callbacks), `assertSent/NotSent/Sequence`, `preventStrayRequests`, `recorded`; events (RequestSending/ResponseReceived/ConnectionFailed).
### Images (new)
- Image manipulation (`Image::...`): read from upload/storage/other, resize/scale/cover/crop/rotate/greyscale..., encode (jpg/png/webp/avif...), store, inspect; drivers (GD/Imagick, custom), custom transformations.
### Localization
- `lang/` files (PHP short keys, JSON string keys), `__()` / `trans`, `trans_choice` pluralization, parameter replacement (case-aware), `App::setLocale`, fallback locale, `Number::useLocale`, publish lang files, package overrides.
### Mail
- Drivers: smtp, ses, mailgun, postmark, resend, sendmail, log, array, failover, roundrobin; custom Symfony transports.
- Mailables (`make:mail`): envelope/content/attachments, from/replyTo, views, markdown mailables (components, themes), data, attachments (file/storage/raw/inline CID/Attachable), headers, tags+metadata, Symfony message callback; `Mail::to()->cc()->bcc()->send/queue/later`, `locale()`, rendering/preview in browser, `Mail::fake` + `assertSent/Queued/NotSent/Nothing...`, content assertions (`assertSeeInHtml`...), local dev (log/Mailpit/Mailtrap/`alwaysTo`), events (MessageSending/Sent).
### Notifications
- Channels: mail, database, broadcast, SMS (Vonage), Slack (Block Kit, interactivity), custom channels; third-party (community).
- `Notifiable` trait, `Notification::send`, `via()`, on-demand (`Notification::route`), queued notifications (+ `afterCommit`, `shouldSend`), mail messages (MailMessage fluent, markdown, templates, attachments, tags, mailer override, preview), database notifications (read/unread, `markAsRead`), broadcast, localization, `Notification::fake`, events (Sending/Sent/Failed).
### Package Development
- Package discovery, provider, config/routes/migrations/lang/views/view components/about command, commands, publishing assets/groups, optimize/reload hooks.
### Processes
- `Process::run/start/pipe/pool/concurrently`, options (path, timeout, env, tty, quiet), output (lines/stream), pipelines, async (signals, `wait`, timeouts, PIDs), pools, `Process::fake` (sequences, lifecycle) + assertions, `preventStrayProcesses`.
### Queues
- Drivers: sync, database, redis, beanstalkd, SQS (FIFO + fair queues), null, deferred, background, failover (new). Connections vs queues, priorities.
- Jobs: `ShouldQueue`, `Dispatchable/Queueable/InteractsWithQueue/SerializesModels`, tries/backoff/timeout/maxExceptions/failOnTimeout, unique jobs (`ShouldBeUnique`, `uniqueId`, `uniqueFor`, lock driver), debounced jobs (new), encrypted jobs (`ShouldBeEncrypted`), job middleware (`RateLimited`, `WithoutOverlapping`, `ThrottlesExceptions`, `Skip`, release), `retryUntil`.
- Dispatch: delay, sync, `dispatchAfterResponse`, bulk, `afterCommit`/`beforeCommit` transactions, chains (`Bus::chain`, catch), customize queue/connection, `onQueue/onConnection`, `Queue::before/after`, queued closures, job batching (`Bus::batch`, `then/catch/finally/progress`, `allowFailures`, `cancel`, `add`, `Batchable`, pruning `queue:prune-batches`, DynamoDB storage), chains+batches.
- Workers: `queue:work` (`--tries --timeout --sleep --max-jobs --max-time --stop-when-empty --memory`), `queue:listen`, restart on deploy (`queue:restart`), pause/resume, signal reactions, supervisor config, failed jobs (`failed_jobs` table, `queue:failed/retry/forget/flush/prune-failed`, `failed()` hook, ignore missing models, DynamoDB), clearing queues, monitoring (`queue:monitor` + `QueueBusy`), job events (JobProcessing/Processed/Failed/Exception/...).
- Testing: `Queue::fake`, `Bus::fake`, `assertPushed/Chained/Batched`, `Bus::assertBatched`, job-queue interaction fakes (`withFakeQueueInteractions`).
### Rate Limiting
- `RateLimiter::attempt/tooManyAttempts/hit/remaining/availableIn/clear/increment`, uses cache driver; `for()` named limiters (Limit::perMinute/perSecond/perDay/perHour, `by`, `response`, `after`), `Limit::none`.
### Search (new)
- Full-text DB indexes + `whereFullText`; semantic/vector search (embeddings, vector columns, similarity queries `whereVectorSimilarTo`), reranking, Scout integration (database engine, third-party engines: Algolia, Meilisearch, Typesense), combining techniques.
### Strings
- Str:: (~100) and Fluent `Str::of()` (~120) methods: after/before/between/camel/kebab/snake/studly/title/slug/plural/singular/mask/limit/words/excerpt/markdown/inlineMarkdown/random/uuid/ulid/password/replace*/is*/contains*/trim*/pad/swap/transliterate/wrap/squish/numbers/sanitize...; `Str::macro`, Stringable.
### Task Scheduling
- Single cron entry `schedule:run` (or `schedule:work`), definitions in routes/console.php: command, job, `exec`, closure, callable invokable; frequencies (everySecond..everyThirtySeconds sub-minute, minutes, hourly(At), daily(At), twiceDaily, weekly(On), monthly(On), twiceMonthly, lastDayOfMonth, quarterly, yearly, `cron()`), constraints (weekdays/weekends/days, `between/unlessBetween`, `when/skip`, `environments`), timezones, `withoutOverlapping`, `onOneServer` (cache lock), `runInBackground`, `evenInMaintenanceMode`, pause/resume (`schedule:pause`?), groups, output (`sendOutputTo/appendOutputTo/emailOutputTo/emailOutputOnFailure`), hooks (`before/after/onSuccess/onFailure/pingBefore/thenPing`), `schedule:list/test/interrupt`, events (ScheduledTaskStarting/Finished/Failed/Skipped).

## SECURITY
### Authentication
- Guards (session, token via packages) + providers (eloquent, database, custom); `Auth::attempt/login/loginUsingId/once/viaRemember/logout`, remember me, `Auth::check/user/id`, `auth` middleware + redirect config, login throttling (`ThrottlesLogins`/RateLimiter), HTTP Basic (+ stateless), logout other devices (`logoutOtherDevices`), password confirmation (`password.confirm`), custom guards (closure request guards) and user providers, automatic password rehashing, auth events (Attempting, Authenticated, Login, Failed, Logout, Lockout, Registered, Verified, PasswordReset, CurrentDeviceLogout, OtherDeviceLogout, Validated).
- Ecosystem: starter kits, Fortify, Sanctum, Passport, Socialite, Folio.
### Authorization
- Gates (`Gate::define/allows/denies/check/any/none/authorize/inspect/before/after`, responses `Response::allow/deny/denyWithStatus/denyAsNotFound`, inline `allowIf/denyIf`), policies (`make:policy`, auto-discovery, `#[UsePolicy]`, methods viewAny/view/create/update/delete/restore/forceDelete, guest users, `before` filters, methods without models), checks via `$user->can/cannot`, `Gate`, `can` middleware, `@can/@cannot/@canany` Blade, `authorizeResource`, extra context; Inertia authorization.
### Email Verification
- `MustVerifyEmail`, `verified` middleware, notice/handler/resend routes, signed verification URLs, customizable notification, Verified event.
### Encryption
- AES-256-CBC/GCM via `Crypt::encrypt/decrypt/encryptString`, `APP_KEY`, graceful key rotation (`APP_PREVIOUS_KEYS`), MAC-signed payloads.
### Hashing
- Bcrypt, Argon2i, Argon2id; `Hash::make/check/needsRehash`, cost tuning, hash algorithm verification (`hashing.verify`).
### Password Reset
- Token broker (database / cache), `Password::sendResetLink`, `Password::reset`, throttle, expired token cleanup (`auth:clear-resets`), customization, trusted hosts.

## DATABASE
### Getting Started
- Drivers: MariaDB, MySQL, PostgreSQL, SQLite, SQL Server; URL config, read/write split, sticky; pooled PostgreSQL (new); `DB::select/insert/update/delete/statement/unprepared/scalar`, named bindings, multiple connections, Vitess analytical, query events (`DB::listen`), cumulative query-time monitoring (`whenQueryingForLongerThan`), transactions (`DB::transaction` w/ retries, manual, `afterCommit` hooks, deadlock retry), `db` CLI, `db:show/db:table/db:monitor`.
### Query Builder
- select/distinct/addSelect, raw expressions (selectRaw/whereRaw/havingRaw/orderByRaw/groupByRaw), joins (inner/left/right/cross/advanced/subquery/lateral), unions, where family (where/orWhere/whereNot/whereAny/All/None/whereBetween/In/Null/Date/Month/Day/Year/Time/Column/JsonContains/JsonLength/Exists/Fulltext/VectorSimilarTo), logical grouping, subquery wheres, ordering/grouping/having/limit/offset/`inRandomOrder/reorder/latest/oldest`, conditional clauses (`when`), insert/insertOrIgnore/upsert/`insertGetId`, update/`updateOrInsert`/JSON column updates/increment/decrement, delete/truncate, pessimistic locking (`sharedLock/lockForUpdate`), chunking (`chunk/chunkById/lazy/lazyById/cursor`), aggregates (count/max/min/avg/sum/exists/doesntExist), `Builder::macro`/reusable components (`tap`/`pipe`), debugging (`dd/dump/ddRawSql/toRawSql`).
### Pagination
- `paginate` (length-aware, count query), `simplePaginate`, `cursorPaginate` (opaque cursor), manual paginators, custom URLs (`withPath/appends/fragment`), window size (`onEachSide`), JSON conversion (data/links/meta), Tailwind/Bootstrap views, custom views, instance methods (`total/currentPage/nextPageUrl/hasMorePages/items...`), `Paginator::useBootstrapFive`.
### Migrations
- `make:migration`, squashing (`schema:dump`), run/rollback/reset/refresh/fresh/status, tables create/update/rename/drop, ~61 column types (id, uuid, ulid, string, text, integer variants, decimal, float, boolean, date/time/timestamp(s), json/jsonb, enum, set, binary, geometry/geography, ipAddress, macAddress, vector, morphs, rememberToken, softDeletes, foreignId...), modifiers (nullable, default, unsigned, after, comment, useCurrent, virtualAs/storedAs, invisible, charset, collation, generatedAs, always), modify/rename/drop columns, indexes (primary/unique/index/fullText/spatial/vector index, composite, rename, drop), foreign keys (constrained, cascade, restrict, nullOnDelete, `Schema::disableForeignKeyConstraints`), `Schema::hasTable/hasColumn`, migration events.
### Seeding
- Seeder classes, `db:seed`, `--class`, `migrate:fresh --seed`, `call()`, `WithoutModelEvents`, factories inside seeders, production confirmation.
### Redis
- phpredis / predis; clusters; `Redis::` commands, pipelining, transactions, pub/sub (`subscribe/psubscribe/publish`), multiple connections; used by cache/session/queue/broadcast/limiter.
### MongoDB
- First-party `mongodb/laravel-mongodb` package: Eloquent + query builder over MongoDB.

## ELOQUENT ORM
### Getting Started
- Conventions: table names, primary keys, UUID/ULID keys (`HasUuids/HasUlids`), timestamps, connections, default attributes, refresh after writes, strictness (`Model::shouldBeStrict`, lazy loading prevention, silently discarded attributes, missing attributes).
- Retrieval: `all/find/first/firstOrFail/findOrFail/sole/firstWhere/firstOr`, chunking/lazy/cursor, advanced subqueries (`addSelect` subquery, `orderBy` subquery), `firstOrCreate/firstOrNew/updateOrCreate`, aggregates.
- Insert/update: `save/create/update/fill/forceFill/push`, mass assignment (`$fillable/$guarded`, `unguard`), upserts, dirty tracking (`isDirty/wasChanged/getOriginal`), `increment/decrement`, `touch`.
- Delete: `delete/destroy`, soft deletes (`SoftDeletes`, `withTrashed/onlyTrashed/restore/forceDelete`, `trashed()`), pruning (`Prunable/MassPrunable`, `model:prune`), replicating, comparing (`is/isNot`).
- Query scopes: global scopes (`#[ScopedBy]`, `Scope` classes, anonymous), local scopes (`#[Scope]` attribute / `scope` prefix), pending attributes, after-query callbacks.
- Events: retrieved, creating/created, updating/updated, saving/saved, deleting/deleted, trashed, restoring/restored, replicating, forceDeleting; dispatches via `$dispatchesEvents`, closures, observers (`#[ObservedBy]`, `make:observer`), `afterCommit`, muting (`withoutEvents`, `saveQuietly`).
### Relationships
- hasOne, hasMany, belongsTo (`withDefault`), hasOneOfMany (`latestOfMany/oldestOfMany`), hasOneThrough, hasManyThrough, scoped relationships, belongsToMany (pivot columns `withPivot`, `withTimestamps`, `as`, filter `wherePivot`, order, custom pivot models, `sync/attach/detach/toggle/syncWithoutDetaching/updateExistingPivot`), polymorphic (one-to-one, one-to-many, one-of-many, many-to-many, `morphMap`, custom types), dynamic relationships (`resolveRelationUsing`).
- Querying: dynamic properties, `has/orHas/whereHas/withWhereHas/doesntHave/whereDoesntHave/whereMorphedTo/whereRelation`, aggregates (`withCount/withSum/withMin/withMax/withAvg/withExists/loadCount`), eager loading (`with`, nested, specific columns, constraints, default `$with`, `without`, lazy eager `load/loadMissing/loadMorph`), automatic eager loading (new, `Model::automaticallyEagerLoadRelationships`), preventing lazy loading, save/create related, `associate/dissociate`, touching parent timestamps (`$touches`).
### Collections
- Eloquent Collection (extends Support Collection): `contains/diff/except/find/fresh/intersect/load/loadMissing/modelKeys/makeVisible/makeHidden/only/setVisible/append/unique/toQuery/partition`; custom collection classes (`#[CollectedBy]`).
### Mutators / Casts
- Accessors/mutators (`Attribute::make(get:, set:)`, caching, value objects); casts: array, json, object, collection, `AsCollection/AsArrayObject/AsStringable/AsUri/AsEnumArrayObject/AsEnumCollection`, boolean/integer/float/decimal:N/string, date/datetime/immutable_date(time)/timestamp, enum, `encrypted(+:array/:collection/:object)`, `hashed`, vector, binary, query-time casts (`withCasts`); custom casts (`CastsAttributes`, value objects, serialization, inbound-only, parameters, comparison, `Castable`).
### API Resources
- `JsonResource` + `ResourceCollection` (`make:resource`), `toArray`, data wrapping (`withoutWrapping`), pagination in resources (links/meta), conditional attributes (`when/mergeWhen`), conditional relationships (`whenLoaded/whenCounted/whenPivotLoaded`), meta/additional, `withResponse`; JSON:API resources (new): type/id, attributes, relationships, sparse fieldsets, includes, links/meta.
### Serialization
- `toArray/toJson`, `$hidden/$visible`, `makeVisible/makeHidden`, `$appends` accessors, date serialization (`serializeDate`, per-attribute formats).
### Factories
- `HasFactory`, definitions (Faker), states, callbacks (`afterMaking/afterCreating`), `make/create/count/state/sequence`, relationships (`has/for/hasAttached/recycle/magic has*`), polymorphic relations, `Factory::new`.

## AI (new in 13)
- AI SDK (`laravel/ai`): provider-agnostic agents (tools, structured output, streaming, human tool approval), images, audio (TTS), transcription, summarization, embeddings, reranking, classification, files, vector stores, usage tracking, provider failover, testing fakes, events; OpenAI-compatible providers and custom base URLs.
- MCP (`laravel/mcp`): build MCP servers in app (tools, prompts, resources, apps, skills, metadata, icons, client capabilities, OAuth/Sanctum auth, authorization), MCP client, testing.
- Converse: chat-bot framework across platforms (Slack/etc.): bots, AI agents, handlers, threads, cards, attachments, web chat, custom drivers, pruning, tests.
- Boost, Agent Kit (starter app for building agents), Getting Started pages.

## TESTING
- Pest (default) / PHPUnit; Feature vs Unit; `make:test`, `artisan test` (parallel `--parallel`, coverage `--coverage --min`, profiling `--profile`, per-process test DBs), `.env.testing`, config caching caveat.
- HTTP tests: `get/post/put/patch/delete/json/getJson...`, headers/cookies, `actingAs` with guard, `withSession`, `withoutExceptionHandling`, `withoutMiddleware`, `dump/dd` debugging responses, fluent JSON (`AssertableJson`: `where/has/missing/each/whereType/etc.`), file uploads (`UploadedFile::fake()->image/create`), view testing (`view()`, `blade()`, `component()`), route cache test, 86 response assertions (status codes ok/created/accepted/noContent/redirect/unauthorized/forbidden/notFound/unprocessable/tooManyRequests..., JSON structure/path/count/exact/fragment/missing, headers, cookies, session, view, redirect, see/dontSee/InOrder, download, streamed, assertValid/assertInvalid), auth assertions (`assertAuthenticated/Guest/AuthenticatedAs`).
- Console tests: `artisan()->expectsQuestion/expectsOutput/expectsTable/expectsChoice/assertExitCode/assertSuccessful/assertFailed`, prompts fake, console events.
- Dusk (browser tests, ChromeDriver): selectors, forms, keyboard/mouse, JS dialogs, iframes, waits, pages, components, CI recipes; Pest browser testing as alternative.
- Database testing: `RefreshDatabase`, `DatabaseMigrations`, `DatabaseTransactions`, `LazilyRefreshDatabase`, factories in tests, `$seed`/`seed()`, `assertDatabaseHas/Missing/Count/Empty`, `assertSoftDeleted/NotSoftDeleted`, `assertModelExists/Missing`.
- Mocking: Mockery `mock/partialMock/spy/instance`, facade mocking (`shouldReceive`, `spy`), fakes (Bus, Event, Exceptions, Http, Mail, Notification, Process, Queue, Storage, Sleep, Concurrency?, Cache via `spy`), time (`travel(5)->days()`, `travelTo`, `travelBack`, `freezeTime`, `freezeSecond`), `Sleep::fake`, `Str::createRandomStringsUsing`, `Lottery::alwaysWin`, `Exceptions::fake`.

## FIRST-PARTY PACKAGES (one line each)
- Sanctum: API token auth (abilities, expiry) + cookie-based SPA auth (CSRF cookie) + mobile tokens.
- Passport: full OAuth2 server: auth code (+PKCE), device, password, implicit, client credentials, personal access tokens, scopes, SPA.
- Fortify: headless auth backend: login, registration, password reset, email verify, password confirm, 2FA, passkeys; rate limiting; customizable actions.
- Starter kits (Breeze successor): React/Vue/Svelte/Livewire with Fortify, teams, WorkOS option.
- Socialite: OAuth login (GitHub, Google, Facebook, X, LinkedIn, GitLab, Bitbucket, Slack, Slack OpenID; community Adapters), stateless, scopes, user details, `Socialite::fake`.
- Cashier (Stripe): subscriptions, trials, coupons, metered billing, invoices, checkout, payment methods, webhooks, SCA, single charges. Cashier Paddle: same for Paddle (checkout sessions, price previews, transactions).
- Horizon: Redis queue dashboard + code-driven supervisors, balancing (simple/auto/false), tags, metrics, notifications, job retries.
- Pulse: app performance dashboard (slow queries/jobs/requests, usage, servers, cache, exceptions), custom cards, Redis ingest.
- Telescope: local debug assistant; 18 watchers (batch, cache, command, dump, event, exception, gate, http client, job, log, mail, model, notification, query, redis, request, schedule, view); filtering/tagging/pruning.
- Reverb: first-party WebSocket server (Pusher protocol, horizontal scaling via Redis, monitoring, production tuning).
- Scout: model search indexing; engines: database, collection, Algolia, Meilisearch, Typesense (+ community); queueing, soft deletes, custom engines.
- Pennant: feature flags: drivers array/database/custom, class-based features, scoped to user/team, rich values, eager loading, events, testing.
- Octane: long-lived workers on FrankenPHP, Swoole/OpenSwoole, RoadRunner; concurrent tasks, ticks/intervals, Octane cache, tables (shared memory), DI pitfalls.
- Precognition: live (pre-submit) validation by re-running form-request rules for Vue/React/Alpine; arrays, file uploads, side-effect control.
- Prompts: CLI UI: text, textarea, password, confirm, select, multiselect, suggest, search, multisearch, pause, number, autocomplete, forms, info/warn/error/alert, tables, spin, progress, task, stream, title, clear, fallbacks, test fakes.
- Pint: opinionated PHP-CS-Fixer wrapper (presets laravel/psr12/symfony, pint.json, CI).
- Sail: Docker dev environment CLI (php/mysql/pgsql/redis/mailpit/meilisearch/minio/selenium).
- Folio: file-based routing (resources/views/pages), params, model binding, render hooks, middleware, named routes.
- Volt (Livewire single-file components; not in the 13.x doc index, so no page was fetched for it).
- Envoy: Blade-like SSH task runner (deploys, stories, parallel, Slack/Discord notifications).
- Head: SEO/meta tags manager (Open Graph, theme colors, PWA, schemas/JSON-LD) (new).
- Valet / Homestead / Mix: local dev envs; Mix = legacy webpack bundler (superseded by Vite).
- Dusk (see Testing); Laravel Cloud/Forge (deployment); Nightwatch/Nova/Spark/Livewire/Inertia are separate (only referenced).
