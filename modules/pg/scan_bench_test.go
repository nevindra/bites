package pg

import (
	"reflect"
	"testing"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
)

type benchRow struct {
	ID        int64
	Email     string
	Name      string
	Age       bites.Opt[int]
	Bio       bites.Opt[string]
	Active    bool
	CreatedAt time.Time
}

type fakePGRows struct {
	pgx.Rows
	fds []pgconn.FieldDescription
}

func (f *fakePGRows) FieldDescriptions() []pgconn.FieldDescription { return f.fds }

func (f *fakePGRows) Scan(dest ...any) error {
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
	bp := dest[4].(**string)
	*bp = nil
	*(dest[5].(*bool)) = true
	*(dest[6].(*time.Time)) = time.Date(2026, 12, 16, 10, 20, 30, 0, time.UTC)
	return nil
}

func BenchmarkScanRow(b *testing.B) {
	rt, err := rowTypeOf(reflect.TypeFor[benchRow]())
	if err != nil {
		b.Fatal(err)
	}
	fds := []pgconn.FieldDescription{
		{Name: "id"}, {Name: "email"}, {Name: "name"}, {Name: "age"},
		{Name: "bio"}, {Name: "active"}, {Name: "created_at"},
	}
	p, err := buildPlan(rt, fds, 0, "bench")
	if err != nil {
		b.Fatal(err)
	}
	rows := &fakePGRows{fds: fds}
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
	fds := []pgconn.FieldDescription{
		{Name: "id"}, {Name: "email"}, {Name: "name"}, {Name: "age"},
		{Name: "bio"}, {Name: "active"}, {Name: "created_at"},
	}
	p, err := buildPlan(rt, fds, 0, "bench")
	if err != nil {
		b.Fatal(err)
	}
	rows := &fakePGRows{fds: fds}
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
