module github.com/nevindra/bites/modules/pgjobs

go 1.27

require (
	github.com/jackc/pgx/v5 v5.10.0
	github.com/nevindra/bites v0.0.0-20261203034617-9074bcddeec2
	github.com/nevindra/bites/modules/pgnotify v0.0.0-20261203031531-96fcb3859c44
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	golang.org/x/sync v0.17.0 // indirect
	golang.org/x/text v0.29.0 // indirect
)

// While the modules live beside the core, they build against the core beside them, and pgjobs
// against the pgnotify beside it. A release tags the core first, then pgnotify, and replaces these
// lines with their versions (ADR 0070). pgnotify is required at a commit whose own go.mod requires
// the core by its pseudo-version, so an application outside this repository resolves it without a
// replace of its own.
replace github.com/nevindra/bites => ../..

replace github.com/nevindra/bites/modules/pgnotify => ../pgnotify
