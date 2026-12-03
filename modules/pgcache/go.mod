module github.com/nevindra/bites/modules/pgcache

go 1.27

require (
	github.com/jackc/pgx/v5 v5.10.0
	github.com/nevindra/bites v0.0.0-20261203034617-9074bcddeec2
	github.com/nevindra/bites/modules/cache v0.0.0-00010101000000-000000000000
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	golang.org/x/sync v0.17.0 // indirect
	golang.org/x/text v0.29.0 // indirect
)

// While the modules live beside the core, they build against the core and the cache module beside
// them. A release tags the core first, then the cache module, and replaces these lines with their
// versions (ADR 0070).
replace github.com/nevindra/bites => ../..

replace github.com/nevindra/bites/modules/cache => ../cache
