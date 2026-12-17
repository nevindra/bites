package sqlite

import (
	"database/sql"
	"reflect"
	"testing"
	"time"
	"unsafe"

	"github.com/nevindra/bites"
)

type benchRow struct {
	ID        int64
	Email     string
	Name      string
	Age       bites.Opt[int]
	Updated   bites.Opt[time.Time]
	CreatedAt time.Time
}

type fakeSQLRows struct{}

func (fakeSQLRows) Scan(dest ...any) error {
	*(dest[0].(*int64)) = 42
	*(dest[1].(*string)) = "ada@example.com"
	*(dest[2].(*string)) = "Ada Lovelace"
	ap := dest[3].(**int)
	if *ap == nil {
		v := 36
		*ap = &v
	} else {
		**ap = 36
	}
	if err := dest[4].(sql.Scanner).Scan("2026-12-16T10:20:30.123Z"); err != nil {
		return err
	}
	if err := dest[5].(sql.Scanner).Scan("2026-12-16T10:20:30.456Z"); err != nil {
		return err
	}
	return nil
}

func BenchmarkScanRow(b *testing.B) {
	rt, err := rowTypeOf(reflect.TypeFor[benchRow]())
	if err != nil {
		b.Fatal(err)
	}
	cols := []string{"id", "email", "name", "age", "updated", "created_at"}
	p, err := buildPlan(rt, cols, 0, "bench")
	if err != nil {
		b.Fatal(err)
	}
	var rows fakeSQLRows
	var dst benchRow
	b.ReportAllocs()
	for b.Loop() {
		s := getScanner(rt, p, "bench")
		if err := s.scan(rows, unsafe.Pointer(&dst), nil); err != nil {
			putScanner(s)
			b.Fatal(err)
		}
		putScanner(s)
	}
}

func BenchmarkScan100Rows(b *testing.B) {
	rt, err := rowTypeOf(reflect.TypeFor[benchRow]())
	if err != nil {
		b.Fatal(err)
	}
	cols := []string{"id", "email", "name", "age", "updated", "created_at"}
	p, err := buildPlan(rt, cols, 0, "bench")
	if err != nil {
		b.Fatal(err)
	}
	var rows fakeSQLRows
	out := make([]benchRow, 100)
	b.ReportAllocs()
	for b.Loop() {
		s := getScanner(rt, p, "bench")
		for i := range out {
			if err := s.scan(rows, unsafe.Pointer(&out[i]), nil); err != nil {
				putScanner(s)
				b.Fatal(err)
			}
		}
		putScanner(s)
	}
}

func BenchmarkReadTime(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := readTime("2026-12-16T10:20:30.123Z"); err != nil {
			b.Fatal(err)
		}
	}
}
