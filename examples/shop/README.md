# shop: two services that talk to each other

A catalog service and an orders service, each its own program, sharing nothing but HTTP. It shows what a split into services asks of bites: a token verified by the [`jwt` module](../../docs/reference/jwt.md), a call to another service with the [`httpclient` module](../../docs/reference/httpclient.md) and a located 400 a handler returns for what that service said, a WebSocket that only sends, a stream of events, an upload and its download through the [`storage` module](../../docs/reference/storage.md), settings read by [`config.Load`](../../docs/guide/configuration.md), and a test for each. It is its own Go module (its `go.mod` replaces the framework and the modules with the folders beside it, [ADR 0070](../../docs/adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)).

It began as the application an agent built in the usability test of [ADR 0077](../../docs/adr/0077-four-principles-in-the-order-they-win.md)'s first principle ([`docs/research/agent-usability/` at 4d6702c](https://github.com/nevindra/bites/blob/4d6702cc13c9a65b88cdf6e4248bd63f68cbb756/docs/research/agent-usability/report.md)), and was changed to use what that test found missing. The stores are in memory, so it runs with nothing else installed.

## What it does

**catalog** (`:8081`):

- `GET /products?page=&per_page=&name=` lists products (`page` 1 to 100000 and `per_page` 1 to 100, 20 when absent, are `default` and `validate` tags of the Input), `GET /products/{id}` reads one.
- `POST /products`, `PUT /products/{id}` and `DELETE /products/{id}` need `Authorization: Bearer <token>`, an HS256 token signed with `JWT_SECRET` whose `scope` holds `write`: the Router that holds them is `app.Require(bites.Allow(canWrite))`, and the reads are a Router of the same prefix made from `app.Public()` ([policies](../../docs/guide/policies.md)). A token without the scope is a 403. A name is 2 to 80 characters, a SKU is `ABC-1234`, a price is 0.01 to 100000; a second product with one SKU is a 409.
- Request ID, CORS for `http://localhost:5173`, a rate limit, the access log, `/livez` and `/readyz`, `/openapi.json` and the API documentation at `/docs`.

**orders** (`:8082`):

- `POST /orders` takes a customer and 1 to 50 items, and asks catalog for each product's price; a product catalog does not have is a 400 naming `body.items[i].product_id`, and a catalog that does not answer is a 502.
- `GET /orders/{id}`, and `PUT /orders/{id}/status` with one of `pending`, `paid`, `shipped`, `cancelled`.
- `GET /orders/{id}/ws` is a WebSocket that receives each status change of the order and takes no messages (`bites.SendOnly`).
- `GET /events` is a Server-Sent Events stream of every status change, from a `realtime.Topics` that the same change is published to once for its order and once for the stream.
- `POST /orders/{id}/invoice` takes a multipart upload with a file named `invoice`, a PDF by its bytes of 5 MiB at most (`validate:"accept=application/pdf,maxsize=5MiB"` on a `bites.FormFile`, from which the route's `MaxBody` is derived), kept by a `storage.Local`; `GET /orders/{id}/invoice` downloads it with `storage.Serve`.

## Run it

```sh
cd examples/shop
JWT_SECRET=a-secret-of-at-least-32-bytes-long go run ./catalog &
CATALOG_URL=http://localhost:8081 go run ./orders
```

Each service reads its settings from the environment: catalog `JWT_SECRET` (required), `ORIGINS` (default `http://localhost:5173`) and `LISTEN` (`:8081`); orders `CATALOG_URL` (`http://localhost:8081`), `INVOICE_DIR` (`invoices`, created if it is missing) and `LISTEN` (`:8082`). A setting that is missing or wrong stops the program at start and names the variable.

## Test it

```sh
cd examples/shop
go test -race ./...
```

The tests run each service over `bitetest`'s in-memory connections. The orders tests put a fake catalog behind `httptest`; the catalog tests sign their tokens with `jwttest.Token`, and the stream is read with `Client.Events`. An event of the stream has no `event:` name, so a browser dispatches it as `message`.
