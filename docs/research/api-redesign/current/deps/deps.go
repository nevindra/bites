// Package deps pins every module the six programs may import, so they build without go mod tidy.
package deps

import (
	_ "github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/nevindra/bites"
	_ "github.com/nevindra/bites/bitetest"
	_ "github.com/nevindra/bites/modules/cache"
	_ "github.com/nevindra/bites/modules/config"
	_ "github.com/nevindra/bites/modules/password"
	_ "github.com/nevindra/bites/modules/pg"
	_ "github.com/nevindra/bites/modules/pg/pgtest"
	_ "github.com/nevindra/bites/modules/pgcache"
	_ "github.com/nevindra/bites/modules/pgjobs"
	_ "github.com/nevindra/bites/modules/pgmigrate"
	_ "github.com/nevindra/bites/modules/pgnotify"
	_ "github.com/nevindra/bites/modules/pgratelimit"
	_ "github.com/nevindra/bites/modules/pgsession"
	_ "github.com/nevindra/bites/modules/storage"
)
