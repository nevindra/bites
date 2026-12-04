module github.com/nevindra/bites/specs

go 1.27

// The specs build against the code beside them, and are never fetched from outside the repository
// (ADR 0096).
replace github.com/nevindra/bites => ..

replace github.com/nevindra/bites/modules/pg => ../modules/pg

replace github.com/nevindra/bites/modules/pgjobs => ../modules/pgjobs

replace github.com/nevindra/bites/modules/pgnotify => ../modules/pgnotify

require (
	github.com/jackc/pgx/v5 v5.10.0
	github.com/nevindra/bites v0.0.0-20261203113421-b7f574aaf6e6
	github.com/nevindra/bites/modules/pg v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/pgjobs v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/pgmigrate v0.0.0-00010101000000-000000000000
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/text v0.41.0 // indirect
)

replace github.com/nevindra/bites/modules/pgmigrate => ../modules/pgmigrate
