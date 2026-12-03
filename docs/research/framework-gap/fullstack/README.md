# The full-stack frameworks beside bites

**What was asked:** which features a framework for building applications fast (Rails, Laravel) has that bites does not, read on 2026-12-03 after the comparison of [`../report.md`](../report.md), which read only Go frameworks (Fiber, Gin, Echo, chi, Hertz, Huma, Fuego) and four microservice frameworks. Those are thin HTTP frameworks, so what an application needs beyond routing (a database layer, signing in, policies) never appeared there as a gap.

**What was read**, by agents, each inventory in its own file:

- [`laravel-go.md`](laravel-go.md): Laravel Go (`go.laravel.com`, beta, Go 1.27), 68 pages read from the Markdown sources of `github.com/laravel/go-framework` (branch 0.x), since laravel.com answered every automated request with a 403 challenge. Every heading of every page was read; the bodies in full for routing, handlers, requests, middleware, models, relationships, queues, database drivers, test fakes, validation rules, logging and sessions.
- [`laravel.md`](laravel.md): Laravel 13.x, all 106 pages of `laravel/docs` (branch 13.x), none failed. The cast names, the default middleware list and a few details per section are from the agent's knowledge, not a page; the schedule's pause command and the list of fakeable helpers are marked uncertain.
- [`rails.md`](rails.md): Rails 8.0 and 8.1, the guides index and 46 guides, all fetched. Solid Queue, Solid Cache, Solid Cable, the authentication generator, Kamal and Thruster have no guide of their own and are read from the guides that mention them and the release notes, with gem-level detail marked `(gem)`; the `Sec-Fetch-Site` note on CSRF in section 16 is a guess and is to be ignored.
- [`django-phoenix-adonis.md`](django-phoenix-adonis.md): Django 5 and 6, Phoenix with Ecto and LiveView, AdonisJS 6, for what they have that a Rails or Laravel list misses. Only Django's contrib list and Tasks page, LiveView's guide list and AdonisJS's sidebar were read from fetched pages; the rest is the agent's knowledge, and is the weakest evidence here.

**What came of it** (decided by the maintainer on 2026-12-03): a database layer, password hashing, signing in with a password reset, policies denied by default, signed URLs and `bites new` were placed under Important in [`../../../roadmap.md`](../../../roadmap.md); sending mail and serving HTML pages were placed under Not goals. Constraint types ready to use were weighed and left out: the formats of [ADR 0021](../../../adr/0021-validation-is-a-method-and-a-few-constraint-types.md) already check an email address, a URI, a host name, IP addresses, dates and UUIDs, and a named type for each would be a second way to state the same rule.

**Machine and commit:** none; these are readings of documentation, not runs.
