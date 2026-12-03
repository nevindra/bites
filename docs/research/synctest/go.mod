module github.com/nevindra/bites/docs/research/synctest

go 1.27

require github.com/nevindra/bites v0.0.0

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/pgx/v5 v5.10.0 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	github.com/nevindra/bites/modules/cache v0.0.0 // indirect
	github.com/nevindra/bites/modules/pgjobs v0.0.0 // indirect
	github.com/nevindra/bites/modules/pgmigrate v0.0.0 // indirect
	golang.org/x/sync v0.17.0 // indirect
	golang.org/x/text v0.29.0 // indirect
)

replace (
	github.com/nevindra/bites => ../../..
	github.com/nevindra/bites/modules/cache => ../../../modules/cache
	github.com/nevindra/bites/modules/pgjobs => ../../../modules/pgjobs
	github.com/nevindra/bites/modules/pgmigrate => ../../../modules/pgmigrate
)
