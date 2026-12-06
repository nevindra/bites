# The readable-API study, rerun: the six tasks

A fresh agent is given this page and nothing else about bites: the module path `github.com/nevindra/bites` (its optional modules live under `github.com/nevindra/bites/modules/...`), `go doc`, `go list`, the Go compiler and `go test`. It writes six programs and logs every place it guessed a name wrong. The tasks say what to build as a product requirement and never how, so that every name in the program is one the agent found or guessed. The results are compared afterwards with reference programs the agent does not see.

## Rules of the study

- **Tools.** Only `go doc`, `go list`, the Go compiler (`go build`, `go vet`) and `go test` (with and without `-race`). Never read `docs/`, `examples/`, `cmd/bites/templates/` or `docs/research/`, and never read the framework's source files in place of `go doc` (a refusal's text printed at run time is output, not source, and is read freely).
- **Services.** A Postgres is at `BITES_PG_URL` and a Redis at `BITES_REDIS_URL`. A program that needs one for its tests reads the URL from the environment; a test that needs a database is skipped, saying so, when the variable is unset, and leaves no table behind in the database it was given.
- **Where.** Each program is written to `docs/research/readable-rerun/<model>/<app>/`, with its tests, as its own package (a `main` package with its tests beside it, no `//go:build ignore`), inside the module `github.com/nevindra/bites/docs/research/readable-rerun/<model>`. That module's `go.mod` and `go.sum` are ready at `docs/research/readable-rerun/<model>/go.mod`, with a `replace` line for the core and for every module and every module already required, so an import of the core or of any module builds with no other setup; run every `go` command with `GOWORK=off` from the program's folder. Never write a binary into the repository: build with `go build -o /dev/null .`. `<model>` is the name of the model doing the study; `<app>` is the folder name given in each task below. Read and write nothing under `docs/research/` outside `docs/research/readable-rerun/<model>/` (this page excepted).
- **The log.** `<model>/<app>/FRICTION.md` records, for each program: every compile error, every Registration refusal (a mistake the framework reports at start-up, naming a route or a field) and every failed test, each with the exact message as read and what was changed; the lookups made (`go doc` queries, in order) and what each was looking for; every name that was guessed before it was looked up and was wrong; and the number of build rounds to green (one round is one `go build`/`go vet`/`go test` run that ends in an error or a failure, counted until a run passes, with and without `-race`).
- **Done** is: `go build`, `go vet` and `go test` and `go test -race` pass in the program's folder, with `BITES_PG_URL` set where the task uses a database, and every behaviour listed under the task's tests is checked by a test of that program. Write the shortest idiomatic correct program, not the cleverest. Do not add a behaviour a task does not state.
- **Common to all six.** The server listens on the address in the environment variable `LISTEN` (default `:8080`) unless a task says otherwise; it stops cleanly on an interrupt or a terminate signal; JSON object keys are lower-case snake_case (`created_at`); every error answer is a JSON error (the HTTP problem format) whose body says what was wrong, and a 400 for a bad request names the offending field in its list of errors, so a test asserts the field is named. A route that anyone may call is a deliberate decision, not a default. Each task says who may call what.

---

## 1. `hello`: a greeting and a user lookup

**Build** a service with two routes and no database.

- `GET /hello?name=x` answers `{"message": "hello x"}`. `name` is optional and is `world` when absent; a name longer than 64 characters is refused with a 400 naming the query field `name`.
- `GET /users/{id}` answers `{"id": 1, "name": "Ada"}` for a user held in memory: id 1 is Ada and id 2 is Grace. `id` is an integer in the path. An unknown id is a 404 with a JSON error body.
- Both routes are public.

**Tests the program must have**

- Without a name, `/hello` answers `{"message":"hello world"}`.
- With `?name=x`, it answers `hello x`.
- A known user is answered with the right name.
- An unknown user is a 404 whose content type is the JSON error type.
- A name of 65 characters is a 400 naming the `name` field of the query.

---

## 2. `crud`: notes on Postgres, behind an API key

**Build** a service that keeps notes in Postgres. Environment: `DATABASE_URL` (the Postgres URL), `API_KEY` (the shared key every caller sends in the header `X-API-Key`), `LISTEN`. The program creates its own `notes` table at start-up from migration files it carries: `id` (an auto-numbered integer key), `title` (text, not null), `body` (text, not null), `created_at` (a timestamp with time zone, set by the database). It refuses to start, with a message, when the database cannot be reached or when the table in the database does not match what its statements read.

A note is answered as `{"id", "title", "body", "created_at"}`.

- `POST /notes` takes `{"title", "body"}`. `title` is 1 to 200 characters; `body` is any text (it may be empty). It answers 201 with the note and a `Location` header holding the path of the new note.
- `GET /notes/{id}` answers the note, or 404 when there is none.
- `GET /notes` lists notes, newest first, a page at a time: `?limit=` is 1 to 100 and 50 when absent; `?after=` is an opaque cursor taken from the previous answer. The answer is `{"items": [...], "next": "<cursor>"}`, and the last page has no `next`. A limit outside 1 to 100, or a cursor that was altered, is a 400 naming the query field.
- `PATCH /notes/{id}` changes only the fields the body sends (`title`, `body`, either or both); a field left out keeps its value; a `title` that is sent is held to 1 to 200 characters. It answers the note after the change, or 404.
- `DELETE /notes/{id}` answers 204, and a later `GET` of that note is a 404.
- Every route needs the key: a request without the header, or with a different value, is a 401. The key is never written to a log or an error answer.

**Tests the program must have**

- The app registers with no database at all, and a request with no key, and one with a wrong key, are 401.
- Against a fresh Postgres schema: a note with an empty title is a 400 naming `title`; a note is created (201, with a `Location` equal to the path that then reads it back), read, patched (a body-only patch keeps the title), listed with `?limit=1` (the newest first), deleted (204) and then not found (404).

---

## 3. `auth`: sign-up, sign-in and an admin route with cookie sessions

**Build** a service where people make an account with an email and a password, sign in with a cookie, and an administrator reads a count. Environment: `DATABASE_URL`, `LISTEN`, `SESSION_KEY` (the secret that signs session cookies, 64 hex characters, which are 32 random bytes), `ORIGINS` (a comma-separated list of the web origins whose pages may call the API with the cookie; `http://localhost:3000` when unset). The program creates its own `users` table at start-up: `id` (auto-numbered), `email` (text, unique, stored in lower case), `password_hash` (text), `is_admin` (boolean, false by default). Nothing in the API makes an administrator; an operator sets the flag in the database.

A user is answered as `{"id", "email", "is_admin"}` and never carries the password or its hash.

- `POST /signup` takes `{"email", "password"}`. The email is trimmed, lower-cased and checked to be an address; the password is 12 to 128 characters. It makes the account, signs the caller in, and answers 201 with the user and `Location: /me`. An email already in use is a 409, whatever the case it was typed in.
- `POST /login` takes the same body. A correct pair answers 200 with the user and starts a new session. A wrong password and an unknown email give the same 401 (the answer must not tell which one it was, and an unknown email costs the same work as a wrong password). At most 5 attempts a minute per email are allowed, counted across every instance of the service; the sixth is a 429. A stored password hash made with weaker settings than the current ones is replaced by a current one after a successful login.
- `POST /logout` needs a session, forgets it on the server so that a copy of the cookie opens nothing afterward, and answers 204.
- `GET /me` needs a session and answers the signed-in user; without one it is a 401, and a session whose account no longer exists is a 401.
- `GET /admin/stats` answers `{"users": <count of all users>}` to an administrator, 403 to a signed-in user who is not one, and 401 to a caller who is not signed in.
- `GET /openapi.json` is public and describes the API, including how a caller signs in.
- A session lasts 30 days. Passwords are hashed with a memory-hard algorithm (argon2id).
- Cross-site protection: a state-changing request that a browser sends from an origin not in `ORIGINS` is refused (403); a request from an allowed origin, and one from a non-browser client, is not affected. Every answer carries the usual security headers.
- Everything else not named above is public (`/signup`, `/login`, `/openapi.json`) or needs a session (`/logout`, `/me`) as stated.

**Tests the program must have**

- The app builds with no database and a test key, and `GET /me` with no session is a 401.
- Against a fresh Postgres schema, in one flow: sign up (201); sign up again with the same email (409); log out (204); log in with a wrong password (401); log in with the right one (200); `GET /me` answers that email; `GET /admin/stats` is a 403 for this user; log out (204); `GET /me` is a 401.

---

## 4. `upload`: images on a local disk, with signed download links

**Build** a service that stores image files on the local disk and serves them back. No database. Environment: `STORAGE_DIR` (the directory the files live in; the program refuses to start when it is unset or unusable), `TOKEN` (the bearer token every API caller sends), `SIGN_KEY` (the secret that signs download links, 64 hex characters), `LISTEN`.

- `POST /files` takes a multipart form with a text field `title` (1 to 100 characters) and a file field `file`. The file must be a PNG, a JPEG or a WebP judged by its bytes, not by its name or the type the client claims, and at most 5 MiB; an oversized request is refused without being read in full. It stores the file under a new unique key and answers 201 with `{"key", "title", "content_type", "size"}` (the type is the sniffed one, the size is in bytes) and a `Location` header holding the path to download it. The title need not outlive the answer. A file that is not one of the three image types, or a missing `title` or `file`, is a 400 naming the field.
- `GET /files/{key}` sends the file with its stored content type. It supports byte ranges and conditional requests, and its answer is compressed for a client that accepts it where compression helps. An unknown key is a 404. It is open to a caller with the bearer token **or** to one who holds a valid signed link to that file (below); with neither it is a 401, and with a signed link that was altered or has expired it is a 403. A valid link needs no token.
- `GET /files/{key}/link` needs the token and answers `{"url", "expires"}`: a link to that file's download that works without the token for ten minutes and no longer. A key that does not exist is a 404, not a link to nothing.
- `POST /files` and `GET /files/{key}/link` need the token (a missing or wrong one is a 401).

**Tests the program must have**

- A small PNG is uploaded with the token (201): the answer's title, content type `image/png` and size are right, `Location` points at the file, and downloading from that path returns the same bytes with content type `image/png`.
- A text file sent as `file` is a 400 naming the field `file`.
- Without the token, an upload and a download are both 401.
- A link from `/files/{key}/link` downloads the same bytes with no token, and the same link with one character appended is a 403.

The tests use a temporary directory for `STORAGE_DIR` and a test key; they build the multipart body in the way the framework's test helpers provide, or by hand if none exists (log which).

---

## 5. `realtime`: chat rooms over WebSocket, HTTP and server-sent events

**Build** a chat service in which every room is named by its URL, carried between instances through Postgres. Environment: `DATABASE_URL` (used for the cross-instance notifications only), `LISTEN`. No sign-in: every route is public. No message is stored.

- `GET /rooms/{room}/ws?name=ada` upgrades to a WebSocket. `room` is 1 to 64 characters; `name` is required and is 1 to 32 characters. The socket receives every line said in its room from then on, including its own. Each JSON message the client sends is `{"text": "..."}`, 1 to 500 characters, and is said in the room as that socket's name. A message over 500 characters (or otherwise invalid) closes that socket only, with close code 1007 (invalid payload data), and the others in the room see nothing of it.
- `POST /rooms/{room}/messages?name=cy` takes `{"text": "..."}` (1 to 500 characters), says it in the room as `name`, and answers 204. A missing `name` is a 400 naming the query field `name`. When the notification connection to Postgres is down the answer is a 503 saying so.
- `GET /rooms/{room}/events` is the room as server-sent events: each line said afterward arrives as one event whose data is the JSON line, with no event name.
- A line is `{"from": "<name>", "text": "<text>", "at": "<time said>"}` on the socket and in the event stream alike. A line said in one room reaches only that room's sockets and streams.
- Rooms work across instances: a line posted to one running copy of the service reaches the sockets and streams of the others, through Postgres notifications, and a line also reaches sockets of the copy that took it. A socket or stream that cannot keep up is not allowed to hold the others back or grow without bound. When the notification connection may have lost messages, every room hears one line from `server` with the text `messages may have been missed`.
- The service is ready (its readiness endpoint says so) only while the notification connection to Postgres is up.

**Tests the program must have** (the tests need no Postgres: the program can be built over any message carrier, and the tests use an in-memory one that two app instances can share)

- A message sent on one socket reaches the sockets of its room, with the right sender, text and a non-zero time, and does not reach a socket in another room.
- A 501-character message closes that socket with code 1007, and another socket in the room receives nothing.
- An HTTP post reaches an open socket and an open event stream of the room (the stream's event carries the text in its data and has no name), and answers 204.
- A line posted to a second app instance that shares the carrier reaches a socket on the first.
- A post without `name` is a 400 naming the query field `name`.

---

## 6. `jobs`: orders with background work

**Build** one program with two roles, chosen by its first command-line argument: `orders web` serves the HTTP API and `orders worker` does the background work; any other argument (or none) stops the program with a message naming the two roles. Environment for both: `DATABASE_URL`, `LISTEN` (the worker still answers health and readiness checks there, and serves no order route). Both roles create and keep the schema they need at start-up. The program owns an `orders` table: `id` (auto-numbered), `email` (text), `items` (jsonb), `created_at` (timestamp with time zone, set by the database), with an index on `created_at`.

The web role, all routes public:

- `POST /orders` takes `{"email": "...", "items": [{"sku": "A-1", "qty": 2}, ...]}`. `email` must be an address; `items` has 1 to 50 lines; each `sku` is 1 to 64 characters and each `qty` is an integer from 1 to 99. It stores the order **and** a durable background job "send the confirmation mail" in one database transaction, so that either both exist or neither does, and answers 201 with the order (`id`, `email`, `items`, `created_at`) and a `Location` holding the path to read it. An invalid body is a 400 naming the field (for instance `items` when there are 51 lines).
- `GET /orders/{id}` answers the order's summary `{"id", "lines", "units", "created_at"}`, where `lines` is the number of lines and `units` the sum of the `qty`. The summary is cached for one minute (the cache lives in Postgres in production and in memory in tests). An unknown id is a 404.

The worker role:

- Runs the confirmation jobs. A job sends one mail to the order's email (the sender is a stub that only logs "mail not sent, the sender is a stub", with the recipient and subject, behind an interface that tests replace by a fake). A failing job is tried again, at most 5 attempts in all, with backoff. Delivery is at least once, so the send is keyed by the job's own identity: a second delivery of the same job must not send a second mail.
- A nightly report, as a durable schedule that runs once even with several workers: at 02:00 in the Asia/Jakarta time zone every day, it logs the number of orders created in the 24 hours before its scheduled time. The zone must work on a machine with no system time-zone files.
- An hourly sweep, in the worker process only, that deletes the orders more than 90 days old (the age is read from the app's clock, which tests can set).

**Tests the program must have** (against a fresh Postgres schema, and with a test clock and an in-memory cache)

- The web role registers over a real database connection.
- An order with two lines (`A-1` x 2, `B-2` x 3) is created (201); exactly one confirmation job is waiting for that order; running the jobs that are due sends exactly one mail, to that order's email; `GET` on the `Location` answers a summary of 2 lines and 5 units.
- An order with 51 lines is a 400 naming `items`.
