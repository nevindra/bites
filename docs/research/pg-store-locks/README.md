# What the lock of Renew and DeleteOwner and the second read of a refused Take cost (2026-12-15, issue 38)

Before is `dbfc352`; after is that commit with the change of issue 38. The two trees were run in turn, three times, `-benchtime 1s`, on the development machine (AMD Ryzen 7 9700X, Postgres 18 in Docker over loopback), unpinned and shared with other work at a load average of 7 to 22. The spread is wide for that reason: read the times as a scale, and the round trips as the number.

| Call | Round trips before | After | Before (µs) | After (µs) |
|---|---|---|---|---|
| `session.Store.Renew` with an owner | 1 | 4 | 42.9, 55.0, 41.6 | 151.9, 172.8, 131.5 |
| `session.Store.DeleteOwner` of an owner with no session | 1 | 4 | 30.2, 33.7, 26.6 | 136.9, 177.0, 113.2 |
| `ratelimit.Store.Take`, refused | 1 | 2 | 50.1, 47.7, 44.7 | 62.9, 179.6, 71.7 |

An earlier set of three on the same day, at a load average of about 8, gave: Renew 33.0, 34.9, 39.5 before and 104.2, 112.6, 117.8 after; DeleteOwner 25.1, 27.3, 26.0 and 85.9, 86.2, 91.5; a refused Take 33.1, 49.9, 33.5 and 52.5, 56.4, 54.6.

An allowed `Take` is the same one statement as before and was not measured. `Load`, `Save`, `Touch`, `Delete` and a `Renew` with no owner are unchanged.

## The programs

Each was copied into its package as `zz_probe_test.go`, run with `BITES_PG_URL` set as `go test -p 1 -run '^$' -bench '^BenchmarkProbe$' -benchtime 1s ./session ./ratelimit` from `modules/pg`, and removed.

```go
package session_test

import (
	"context"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pg/session"
)

func BenchmarkProbe(b *testing.B) {
	ctx, pool := context.Background(), pgtest.Open(b)
	st := session.New(pool)
	pgtest.Migrate(b, pool, st.Migrations())
	until := time.Now().Add(time.Hour)
	if err := st.Save(ctx, "old", "ada", []byte("data"), until); err != nil {
		b.Fatal(err)
	}
	b.Run("Renew", func(b *testing.B) {
		for b.Loop() {
			if kept, err := st.Renew(ctx, "old", "new", "ada", []byte("data"), until); err != nil || !kept {
				b.Fatal(kept, err)
			}
		}
	})
	b.Run("DeleteOwner", func(b *testing.B) {
		for b.Loop() {
			if _, err := st.DeleteOwner(ctx, "nobody", ""); err != nil {
				b.Fatal(err)
			}
		}
	})
}
```

```go
package ratelimit_test

import (
	"context"
	"testing"
	"time"

	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pg/ratelimit"
)

func BenchmarkProbe(b *testing.B) {
	ctx, pool := context.Background(), pgtest.Open(b)
	st := ratelimit.New(pool)
	pgtest.Migrate(b, pool, st.Migrations())
	take := limit.Take{Limiter: "probe", Key: "k", Burst: 1, Interval: time.Hour}
	if d, err := st.Take(ctx, take); err != nil || !d.Allowed {
		b.Fatal(d, err)
	}
	b.Run("RefusedTake", func(b *testing.B) {
		for b.Loop() {
			if d, err := st.Take(ctx, take); err != nil || d.Allowed {
				b.Fatal(d, err)
			}
		}
	})
}
```
