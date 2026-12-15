package bites_test

import (
	"context"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/limit"
)

// The rows of the refusal table of ADR 0007 for bites/limit and bites/idempotency. The harness
// (here, at, the runner and the shared fixtures) is refusal_test.go.

// refusalIdempotencyStore is an idempotency.Store for the rows that are refused before it is used.
type refusalIdempotencyStore struct{ idempotency.Store }

func TestEveryMistakeInALimitOrIdempotencyIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_limit_test.go", []refusal{
		{"limit.NewConcurrency with no Limit is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports"}))
		},
			"limit.NewConcurrency: Limit is 0: give the most requests that may run at once, at least 1", false},
		{"limit.NewConcurrency with a negative Limit is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: -3}))
		},
			"limit.NewConcurrency: Limit is -3: give the most requests that may run at once, at least 1", false},
		{"limit.NewConcurrency with a Backlog and no Limit is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Backlog: 10}))
		},
			"limit.NewConcurrency: Backlog or MaxWait is given with no Limit: they only bound the requests waiting for a slot, so give Limit, the most requests that run at once, at least 1", false},
		{"limit.NewConcurrency with a MaxWait and no Limit is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", MaxWait: time.Second}))
		},
			"limit.NewConcurrency: Backlog or MaxWait is given with no Limit: they only bound the requests waiting for a slot, so give Limit, the most requests that run at once, at least 1", false},
		{"limit.NewConcurrency with a Limit too large to count is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: 1 << 31}))
		},
			"limit.NewConcurrency: Limit is 2147483648 and Backlog is 0: the limiter counts requests in 32 bits, so give each at most 1073741824", false},
		{"limit.NewConcurrency with a negative Backlog is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: 4, Backlog: -1}))
		},
			"limit.NewConcurrency: Backlog is -1, which is not a bound: give zero for Limit, or the most requests that may wait, or NoBacklog to refuse at once", false},
		{"limit.NewConcurrency with a negative MaxWait is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: 4, MaxWait: -time.Second}))
		},
			"limit.NewConcurrency: MaxWait is -1s, which is not a wait: give zero for one second, or how long a request may wait for a slot", false},
		{"limit.NewConcurrency with NoBacklog and a Backlog is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: 4, NoBacklog: true, Backlog: 2}))
		},
			"limit.NewConcurrency: NoBacklog is given with Backlog or MaxWait: NoBacklog refuses a request at once when Limit are running, so nothing waits, and drop one of the two", false},
		{"limit.NewConcurrency with NoBacklog and a MaxWait is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "reports", Limit: 4, NoBacklog: true, MaxWait: time.Second}))
		},
			"limit.NewConcurrency: NoBacklog is given with Backlog or MaxWait: NoBacklog refuses a request at once when Limit are running, so nothing waits, and drop one of the two", false},
		{"limit.NewConcurrency with no Name is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Limit: 4}))
		},
			`limit.NewConcurrency: Name "" is not a name: give the limiter a short name such as "reports", at most 32 letters, digits, '-' or '_', for the 503, the log and Stats to name it by`, false},
		{"limit.NewConcurrency with a Name that is not a token is refused at construction", func(*bites.App) {
			limit.NewConcurrency(at(limit.ConcurrencyOptions{Name: "big reports", Limit: 4}))
		},
			`limit.NewConcurrency: Name "big reports" is not a name: give the limiter a short name such as "reports", at most 32 letters, digits, '-' or '_', for the 503, the log and Stats to name it by`, false},
		{"limit.NewRate with no limit is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Period: time.Minute}))
		},
			"limit.NewRate: Limit is 0: give the number of requests a key may make in a Period, at least 1", false},
		{"limit.NewRate with a period that is not whole seconds is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: 1500 * time.Millisecond}))
		},
			"limit.NewRate: Period is 1.5s, which is not a whole number of seconds: the RateLimit headers count in seconds, so give time.Second or more in whole seconds", false},
		{"limit.NewRate with no period is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10}))
		},
			"limit.NewRate: Period is 0s, which is not a whole number of seconds: the RateLimit headers count in seconds, so give time.Second or more in whole seconds", false},
		{"limit.NewRate with a negative burst is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: time.Minute, Burst: -1}))
		},
			"limit.NewRate: Burst is -1: give zero for Limit, or the most requests a key may make at once", false},
		{"limit.NewRate with a negative MaxKeys is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: time.Minute, MaxKeys: -1}))
		},
			"limit.NewRate: MaxKeys is -1, which is not a bound: give zero for 100,000, or a positive number", false},
		{"limit.NewRate with MaxKeys and a Store is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: time.Minute, MaxKeys: 10, Store: nopRateStore{}}))
		},
			"limit.NewRate: MaxKeys is given with a Store: MaxKeys bounds the in-memory store, which a Store replaces, so bound the Store's own memory instead", false},
		{"limit.NewRate with a Store and no OnStoreError is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: time.Minute, Store: nopRateStore{}}))
		},
			"limit.NewRate: Store is given with no OnStoreError: say what the limit does while the store is down, limit.FailClosed to answer every request it covers with a 500, or limit.FailOpen to let them through with a Warn in the log", false},
		{"limit.NewRate with an OnStoreError and no Store is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 10, Period: time.Minute, OnStoreError: limit.FailOpen}))
		},
			"limit.NewRate: OnStoreError is given with no Store: it says what a failing Store does, and the in-memory store cannot fail, so remove it or give the Store", false},
		{"limit.NewRate with a name that is not a token is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: `per "user"`, Limit: 10, Period: time.Minute}))
		},
			`limit.NewRate: Name "per \"user\"" is not a name: give the limit a short name such as "login", at most 16 letters, digits, '-' or '_', for its RateLimit headers and the Store to name it by`, false},
		{"limit.NewRate with no Name is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Limit: 10, Period: time.Minute}))
		},
			`limit.NewRate: Name "" is not a name: give the limit a short name such as "login", at most 16 letters, digits, '-' or '_', for its RateLimit headers and the Store to name it by`, false},
		{"two limit.Rates of one Name, one on the app and one on a route, are refused naming both places", func(a *bites.App) {
			a.Use(atFirst(limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute})))
			a.Public().Post("/sign-in", ok[Empty], bites.Use(at(limit.NewRate(limit.RateOptions{Name: "login", Limit: 1, Period: time.Minute}))))
		}, `POST /sign-in: limit.Rate "login" is given here and another limit.Rate named "login" at refusal_limit_test.go:%[2]d: a Store keeps a limit's buckets under its Name and the RateLimit headers name it, so the two would share buckets and headers; give each its own Name, or give the one limiter to both scopes to share one limit` + "\n\tregistered at refusal_limit_test.go:%[1]d", true},
		{"two limit.Concurrency of one Name on two routes are refused naming both places", func(a *bites.App) {
			a.Public().Get("/a", ok[Empty], bites.Use(atFirst(limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 1}))))
			a.Public().Get("/b", ok[Empty], bites.Use(at(limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 1}))))
		}, `GET /b: limit.Concurrency "reports" is given here and another limit.Concurrency named "reports" at refusal_limit_test.go:%[2]d: the 503, the log and Stats name a limit by its Name, so the two could not be told apart; give each its own Name, or give the one limiter to both scopes to share one limit` + "\n\tregistered at refusal_limit_test.go:%[1]d", true},
		{"limit.NewRate with more than a request a nanosecond is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 2_000_000_000, Period: time.Second}))
		},
			"limit.NewRate: Limit 2000000000 in a Period of 1s is more than one request a nanosecond", false},
		{"idempotency.New with a header that is not a token is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{Header: "Idem key"}))
		},
			`idempotency.New: Header "Idem key" is not an HTTP header name: give a token such as "Idempotency-Key"`, false},
		{"idempotency.New with a negative MaxKeyLength is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxKeyLength: -1}))
		},
			"idempotency.New: MaxKeyLength is -1: give zero for 255, or a length from 1 to 1024", false},
		{"idempotency.New with a MaxKeyLength over 1024 is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxKeyLength: 2000}))
		},
			"idempotency.New: MaxKeyLength is 2000: give zero for 255, or a length from 1 to 1024", false},
		{"idempotency.New with a TTL under a second is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{TTL: 500 * time.Millisecond}))
		},
			"idempotency.New: TTL is 500ms: give zero for 24 hours, or how long an answer is kept, at least a second", false},
		{"idempotency.New with an InFlight over the TTL is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{TTL: time.Hour, InFlight: 2 * time.Hour}))
		},
			"idempotency.New: InFlight is 2h0m0s: give zero for a minute, or how long a claim holds while the handler runs, from a second to the TTL of 1h0m0s", false},
		{"idempotency.New with a negative MaxAnswer is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxAnswer: -1}))
		},
			"idempotency.New: MaxAnswer is -1, which is not a size: give zero for 64 KiB, or the largest answer kept in bytes, headers and body", false},
		{"idempotency.New with a negative MaxKeys is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxKeys: -1}))
		},
			"idempotency.New: MaxKeys is -1, which is not a bound: give zero for 10,000, or a positive number", false},
		{"idempotency.New with a negative MaxBytes is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxBytes: -1}))
		},
			"idempotency.New: MaxBytes is -1, which is not a bound: give zero for 16 MiB, or a positive number of bytes", false},
		{"idempotency.New with MaxKeys and a Store is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxKeys: 10, Store: refusalIdempotencyStore{}}))
		},
			"idempotency.New: MaxKeys or MaxBytes is given with a Store: they bound the in-memory store, which a Store replaces, so bound the Store's own memory instead", false},
		{"idempotency.New with a MaxBytes under twice MaxAnswer is refused at construction", func(*bites.App) {
			idempotency.New(at(idempotency.Options{MaxAnswer: 100, MaxBytes: 150}))
		},
			"idempotency.New: MaxBytes is 150, under twice MaxAnswer of 100: the store must hold at least two of the largest answers, so give a larger MaxBytes or a smaller MaxAnswer", false},
		{"idempotency given to the app is refused", func(a *bites.App) { here(); a.Use(idempotency.New(idempotency.Options{})) },
			"app: Use: middleware 1 is idempotency, declared NotOnApp (it keeps an answer for each route and reads the body with the route's limits, so on the app it has no route to do either): give it to a group or a route with Use", false},
		{"idempotency on a route that returns a stream is refused", func(a *bites.App) {
			here()
			a.Public().Post("/x", streamOut, bites.Use(idempotency.New(idempotency.Options{})))
		},
			"POST /x: idempotency is on a route that returns a File or a stream, whose body is written after the middleware has returned, so there is no answer to keep: take idempotency off this route, or return the answer whole", false},
		{"idempotency on a route that reads an Upload is refused", func(a *bites.App) {
			here()
			a.Public().Post("/x", ok[struct{ Body bites.Upload }], bites.MaxBody(1<<20), bites.Use(idempotency.New(idempotency.Options{})))
		},
			"POST /x: idempotency is on a route whose body is an Upload, a multipart form or a BodyReader, which is read part by part and cannot be compared whole: take idempotency off this route, or have the client create the resource with a JSON request and send the file to it", false},
		{"idempotency with no Scope on a POST behind an API key policy is refused", func(a *bites.App) {
			here()
			a.Require(bites.APIKey("X-API-Key", bites.NewSecret("k"))).Post("/x", ok[struct{}], bites.Use(idempotency.New(idempotency.Options{})))
		},
			"POST /x: idempotency is on a route that reads a credential from the header X-API-Key, which the default scope (the Authorization and Cookie headers) does not cover, so callers with different credentials would share their Idempotency-Key keys and one could be answered with another's answer: give this route an idempotency.New whose Options.Scope returns what names the caller, such as func(req bites.Request) string { return req.Header(\"X-API-Key\") }, which is hashed and never stored", false},
		{"idempotency with no Scope on a PATCH where an API key is one alternative of AnyOf is refused", func(a *bites.App) {
			here()
			a.Require(bites.AnyOf(bites.BearerToken(bites.NewSecret("t")), bites.APIKey("X-Partner", bites.NewSecret("k")))).Patch("/x", ok[struct{}], bites.Use(idempotency.New(idempotency.Options{})))
		},
			"PATCH /x: idempotency is on a route that reads a credential from the header X-Partner, which the default scope (the Authorization and Cookie headers) does not cover, so callers with different credentials would share their Idempotency-Key keys and one could be answered with another's answer: give this route an idempotency.New whose Options.Scope returns what names the caller, such as func(req bites.Request) string { return req.Header(\"X-Partner\") }, which is hashed and never stored", false},
		{"limit.NewRate with a bucket that takes more than ten years to refill is refused at construction", func(*bites.App) {
			limit.NewRate(at(limit.RateOptions{Name: "api", Limit: 1, Period: 365 * 24 * time.Hour, Burst: 11}))
		},
			"limit.NewRate: a Burst of 11 at one request every 8760h0m0s takes more than ten years to refill: give a shorter Period or a smaller Burst", false},
	})
}

// nopRateStore is a limit.Store for the rows that only need one to be given.
type nopRateStore struct{}

func (nopRateStore) Take(context.Context, limit.Take) (limit.Decision, error) {
	return limit.Decision{Allowed: true}, nil
}

func (nopRateStore) Reset(context.Context, string, string) error { return nil }
