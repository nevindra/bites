module github.com/nevindra/bites/modules/rediscache

go 1.27

require (
	github.com/nevindra/bites v0.0.0-20261203113421-b7f574aaf6e6
	github.com/nevindra/bites/modules/cache v0.0.0-20261203113421-b7f574aaf6e6
	github.com/redis/go-redis/v9 v9.23.0
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
)

// While the modules live beside the core, they build against the core and the cache module beside
// them. A release tags the core first, then the cache module, and replaces these lines with their
// versions (ADR 0070).
replace github.com/nevindra/bites => ../..

replace github.com/nevindra/bites/modules/cache => ../cache
