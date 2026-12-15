# The sqlite pool split into one writer and query_only readers (issue 49)

Measured 2026-12-15 on a Ryzen 7 9700X, pinned with `taskset -c 2,3,10,11`, `-test.cpu 4`, Go 1.27.5. **The machine was not quiet**: load average 12 to 19 from other work, so the maxima are far from the medians.

Before is `dbfc352`, after is the change on it. Both test binaries held the same four benchmarks over one pool on a file in `t.TempDir()`: a `SELECT` of one row by id, and an `UPDATE` of one row, each serial and with `b.SetParallelism(4)`. 10 rounds of 500 ms each, before and after interleaved.

```text
BenchmarkSplitRead-4               before  median    5382 ns/op  min   5163  max  10554  n=10
BenchmarkSplitRead-4               after   median    5532 ns/op  min   5131  max  12846  n=10
BenchmarkSplitReadParallel-4       before  median    2388 ns/op  min   2337  max   7443  n=10
BenchmarkSplitReadParallel-4       after   median    2468 ns/op  min   2365  max   4352  n=10
BenchmarkSplitWrite-4              before  median    6934 ns/op  min   6470  max  13815  n=10
BenchmarkSplitWrite-4              after   median    6788 ns/op  min   6500  max  13799  n=10
BenchmarkSplitWriteParallel-4      before  median    9160 ns/op  min   7993  max  20871  n=10
BenchmarkSplitWriteParallel-4      after   median    8450 ns/op  min   8075  max  13648  n=10
```

Every gap between the medians is inside the spread: unchanged by the rule of this repository. Allocations per call are unchanged, held by `modules/sqlite/allocs_test.go`.

The benchmarks, added to `modules/sqlite` as `zz_split_bench_test.go` for the run:

```go
package sqlite

import "testing"

const benchSelect = `SELECT id, email, name, coalesce(age, 0), created_at, updated_at FROM users WHERE id = $1`

func benchRead(b *testing.B, p *Pool) {
	var id, age int64
	var e, n, c, u string
	if err := p.QueryRowContext(ctx, benchSelect, 1).Scan(&id, &e, &n, &age, &c, &u); err != nil {
		b.Error(err)
	}
}

func benchWrite(b *testing.B, p *Pool) {
	if _, err := p.ExecContext(ctx, `UPDATE users SET name = name WHERE id = $1`, 1); err != nil {
		b.Error(err)
	}
}

func benchPool(b *testing.B, parallel bool, op func(*testing.B, *Pool)) {
	p := open(b)
	mustInsertUser(b, p, "a@x", "A")
	b.ResetTimer()
	if !parallel {
		for b.Loop() {
			op(b, p)
		}
		return
	}
	b.SetParallelism(4)
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			op(b, p)
		}
	})
}

func BenchmarkSplitRead(b *testing.B)          { benchPool(b, false, benchRead) }
func BenchmarkSplitReadParallel(b *testing.B)  { benchPool(b, true, benchRead) }
func BenchmarkSplitWrite(b *testing.B)         { benchPool(b, false, benchWrite) }
func BenchmarkSplitWriteParallel(b *testing.B) { benchPool(b, true, benchWrite) }
```
