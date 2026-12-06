module github.com/nevindra/bites/docs/research/readable-rerun/sonnet

go 1.27

replace github.com/nevindra/bites => ../../../..

replace github.com/nevindra/bites/modules/auth => ../../../../modules/auth

replace github.com/nevindra/bites/modules/brotli => ../../../../modules/brotli

replace github.com/nevindra/bites/modules/cache => ../../../../modules/cache

replace github.com/nevindra/bites/modules/config => ../../../../modules/config

replace github.com/nevindra/bites/modules/docsui => ../../../../modules/docsui

replace github.com/nevindra/bites/modules/grpcbites => ../../../../modules/grpcbites

replace github.com/nevindra/bites/modules/httpclient => ../../../../modules/httpclient

replace github.com/nevindra/bites/modules/jwt => ../../../../modules/jwt

replace github.com/nevindra/bites/modules/natsbroker => ../../../../modules/natsbroker

replace github.com/nevindra/bites/modules/otel => ../../../../modules/otel

replace github.com/nevindra/bites/modules/otelpg => ../../../../modules/otelpg

replace github.com/nevindra/bites/modules/password => ../../../../modules/password

replace github.com/nevindra/bites/modules/pg => ../../../../modules/pg

replace github.com/nevindra/bites/modules/pgcache => ../../../../modules/pgcache

replace github.com/nevindra/bites/modules/pgidempotency => ../../../../modules/pgidempotency

replace github.com/nevindra/bites/modules/pgjobs => ../../../../modules/pgjobs

replace github.com/nevindra/bites/modules/pgmigrate => ../../../../modules/pgmigrate

replace github.com/nevindra/bites/modules/pgnotify => ../../../../modules/pgnotify

replace github.com/nevindra/bites/modules/pgratelimit => ../../../../modules/pgratelimit

replace github.com/nevindra/bites/modules/pgsession => ../../../../modules/pgsession

replace github.com/nevindra/bites/modules/redisbroker => ../../../../modules/redisbroker

replace github.com/nevindra/bites/modules/rediscache => ../../../../modules/rediscache

replace github.com/nevindra/bites/modules/redisidempotency => ../../../../modules/redisidempotency

replace github.com/nevindra/bites/modules/redisratelimit => ../../../../modules/redisratelimit

replace github.com/nevindra/bites/modules/redissession => ../../../../modules/redissession

replace github.com/nevindra/bites/modules/storage => ../../../../modules/storage

replace github.com/nevindra/bites/modules/zstd => ../../../../modules/zstd

require (
	github.com/nevindra/bites v0.0.0-20261205110726-b75c1592e735
	github.com/nevindra/bites/modules/auth v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/brotli v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/cache v0.0.0-20261203113421-b7f574aaf6e6
	github.com/nevindra/bites/modules/config v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/docsui v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/grpcbites v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/httpclient v0.0.0-20261203113421-b7f574aaf6e6
	github.com/nevindra/bites/modules/jwt v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/natsbroker v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/otel v0.0.0-20261203113421-b7f574aaf6e6
	github.com/nevindra/bites/modules/otelpg v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/password v0.0.0-20261203113421-b7f574aaf6e6
	github.com/nevindra/bites/modules/pg v0.0.0-20261203113421-b7f574aaf6e6
	github.com/nevindra/bites/modules/pgcache v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/pgidempotency v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/pgjobs v0.0.0-20261203113421-b7f574aaf6e6
	github.com/nevindra/bites/modules/pgmigrate v0.0.0-20261203113421-b7f574aaf6e6
	github.com/nevindra/bites/modules/pgnotify v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/pgratelimit v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/pgsession v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/redisbroker v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/rediscache v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/redisidempotency v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/redisratelimit v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/redissession v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/storage v0.0.0-00010101000000-000000000000
	github.com/nevindra/bites/modules/zstd v0.0.0-00010101000000-000000000000
)

require (
	github.com/andybalholm/brotli v1.2.7 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/pgx/v5 v5.10.0 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	github.com/klauspost/compress v1.20.3 // indirect
	github.com/nats-io/nats.go v1.53.1 // indirect
	github.com/nats-io/nkeys v0.4.15 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	github.com/redis/go-redis/v9 v9.23.0 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/otel v1.47.0 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	go.opentelemetry.io/otel/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/trace v1.47.0 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/crypto v0.58.0 // indirect
	golang.org/x/net v0.60.0 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.43.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260817212433-ac3dfec99bb1 // indirect
	google.golang.org/grpc v1.85.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)
