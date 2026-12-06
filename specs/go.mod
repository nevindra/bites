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
	github.com/nevindra/bites/modules/pg v0.0.0-20261203113421-b7f574aaf6e6
	github.com/nevindra/bites/modules/pgidempotency v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/pgjobs v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/redisidempotency v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/sqlite v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/sqlitejobs v0.0.0-00010101000000-000000000000
	github.com/redis/go-redis/v9 v9.23.0
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	github.com/nevindra/bites/modules/pgmigrate v0.0.0-20261203113421-b7f574aaf6e6 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	go.uber.org/atomic v1.12.0 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.41.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
	modernc.org/sqlite v1.63.0 // indirect
)

replace github.com/nevindra/bites/modules/pgmigrate => ../modules/pgmigrate

replace github.com/nevindra/bites/modules/pgidempotency => ../modules/pgidempotency

replace github.com/nevindra/bites/modules/redisidempotency => ../modules/redisidempotency

replace github.com/nevindra/bites/modules/sqlite => ../modules/sqlite

replace github.com/nevindra/bites/modules/sqlitejobs => ../modules/sqlitejobs
