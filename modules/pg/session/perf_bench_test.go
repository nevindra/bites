package session_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/session"
)

func BenchmarkRenewPool(b *testing.B) {
	st, _ := newStore(b, session.Options{})
	exp := time.Now().Add(time.Hour)
	oldID := "bench-old-0"
	if err := st.Save(ctx, oldID, "ana", []byte("payload"), exp); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		i++
		nextID := fmt.Sprintf("bench-new-%d", i)
		ok, err := st.Renew(ctx, oldID, nextID, "ana", []byte("payload"), exp)
		if err != nil || !ok {
			b.Fatalf("Renew = %v, %v", ok, err)
		}
		oldID = nextID
	}
}

func BenchmarkDeleteOwnerPool(b *testing.B) {
	st, _ := newStore(b, session.Options{})
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := st.DeleteOwner(ctx, "ana", ""); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDeleteOwnerTx(b *testing.B) {
	st, pool := newStore(b, session.Options{})
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := pg.WithTx(ctx, pool, pg.TxOptions{}, func(tx pg.Tx) error {
			_, err := st.On(tx).DeleteOwner(ctx, "ana", "")
			return err
		}); err != nil {
			b.Fatal(err)
		}
	}
}
