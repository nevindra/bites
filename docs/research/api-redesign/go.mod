module github.com/nevindra/bites/docs/research/api-redesign

go 1.27

replace github.com/nevindra/bites/modules/auth => ../../../modules/auth

replace github.com/nevindra/bites/modules/pg => ../../../modules/pg

replace github.com/nevindra/bites/modules/pgsession => ../../../modules/pgsession

replace github.com/nevindra/bites/modules/pgratelimit => ../../../modules/pgratelimit

replace github.com/nevindra/bites/modules/pgmigrate => ../../../modules/pgmigrate

replace github.com/nevindra/bites/modules/password => ../../../modules/password

replace github.com/nevindra/bites/modules/storage => ../../../modules/storage

replace github.com/nevindra/bites/modules/pgnotify => ../../../modules/pgnotify

replace github.com/nevindra/bites/modules/pgjobs => ../../../modules/pgjobs

replace github.com/nevindra/bites/modules/cache => ../../../modules/cache

replace github.com/nevindra/bites/modules/pgcache => ../../../modules/pgcache

replace github.com/nevindra/bites/modules/config => ../../../modules/config

replace github.com/nevindra/bites/modules/httpclient => ../../../modules/httpclient

replace github.com/nevindra/bites => ../../..

require (
	github.com/jackc/pgx/v5 v5.10.0
	github.com/nevindra/bites v0.0.0
	github.com/nevindra/bites/modules/auth v0.0.0
	github.com/nevindra/bites/modules/cache v0.0.0
	github.com/nevindra/bites/modules/config v0.0.0
	github.com/nevindra/bites/modules/httpclient v0.0.0 // indirect
	github.com/nevindra/bites/modules/password v0.0.0
	github.com/nevindra/bites/modules/pg v0.0.0
	github.com/nevindra/bites/modules/pgcache v0.0.0
	github.com/nevindra/bites/modules/pgjobs v0.0.0
	github.com/nevindra/bites/modules/pgmigrate v0.0.0
	github.com/nevindra/bites/modules/pgnotify v0.0.0
	github.com/nevindra/bites/modules/pgratelimit v0.0.0
	github.com/nevindra/bites/modules/pgsession v0.0.0
	github.com/nevindra/bites/modules/storage v0.0.0
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/crypto v0.58.0 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.43.0 // indirect
)
