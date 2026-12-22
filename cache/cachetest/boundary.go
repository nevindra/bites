package cachetest

import (
	"context"
	"crypto/rand"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/cache"
)

// The rows of the boundary table (issue #215) that read cache.Options and reach the Store: each
// holds at the number and one past it on every implementation TestStore runs.
func boundaries(t *testing.T, newStore func(t *testing.T) cache.Store) {
	open := func(t *testing.T, o cache.Options) (context.Context, *cache.Cache) {
		t.Helper()
		ctx, _ := Context(t)
		o.Store, o.Log = newStore(t), slog.New(slog.DiscardHandler)
		return ctx, cache.New(o)
	}
	// text is n bytes of text no store can compress, so an index or a row limit of the store is
	// met at the size the key really has.
	text := func(n int) string {
		var b strings.Builder
		for b.Len() < n {
			b.WriteString(rand.Text())
		}
		return b.String()[:n]
	}
	// Options.MaxKeyBytes: "the longest key a call accepts, not counting the prefix; a longer one
	// is an error, never cut or hashed in silence. Zero means 250." No most is stated; the longest
	// row is 2000, because the index of modules/pg/cache refuses a key of some 2600 bytes.
	for _, m := range []struct {
		name        string
		set, stated int
	}{{"1", 1, 1}, {"the default 250", 0, 250}, {"2000", 2000, 2000}} {
		t.Run("MaxKeyBytes "+m.name+", a key of that length is kept whole and a longer one is an error", func(t *testing.T) {
			ctx, c := open(t, cache.Options{MaxKeyBytes: m.set})
			key := text(m.stated)
			if err := c.Set(ctx, key, "v", time.Hour); err != nil {
				t.Fatalf("Set of a key of %d bytes returned %v", m.stated, err)
			}
			if v, ok, err := c.Get[string](ctx, key); err != nil || !ok || v != "v" {
				t.Fatalf("Get of a key of %d bytes = %q, %v, %v", m.stated, v, ok, err)
			}
			other := key[:len(key)-1] + "!"
			if _, ok, err := c.Get[string](ctx, other); err != nil || ok {
				t.Fatalf("a key that differs in its last byte answered %v, %v, want a miss", ok, err)
			}
			if err := c.Set(ctx, key+"k", "v", time.Hour); err == nil {
				t.Fatalf("Set of a key of %d bytes, one past MaxKeyBytes, returned no error", m.stated+1)
			}
		})
	}
	// Options.MaxValueBytes: "the largest encoded value Set and Remember store; a larger one is an
	// error that says so. Zero means 1 MiB."
	for _, m := range []struct {
		name        string
		set, stated int
	}{{"1 KiB", 1 << 10, 1 << 10}, {"the default 1 MiB", 0, 1 << 20}, {"8 MiB", 8 << 20, 8 << 20}} {
		t.Run("MaxValueBytes "+m.name+", a value of that size is stored and a larger one is an error", func(t *testing.T) {
			ctx, c := open(t, cache.Options{MaxValueBytes: m.set})
			value := strings.Repeat("v", m.stated-2) // two quotes make it encode to stated bytes
			if err := c.Set(ctx, "k", value, time.Hour); err != nil {
				t.Fatalf("Set of a value of %d encoded bytes returned %v", m.stated, err)
			}
			if v, ok, err := c.Get[string](ctx, "k"); err != nil || !ok || v != value {
				t.Fatalf("Get of it returned %d bytes, %v, %v", len(v), ok, err)
			}
			if err := c.Set(ctx, "k", value+"v", time.Hour); err == nil {
				t.Fatalf("Set of a value one byte past MaxValueBytes %d returned no error", m.stated)
			}
		})
	}
	// Options.ComputeTimeout: it bounds the function of a Remember, and a write keeps the note
	// Remember reads "for twice ComputeTimeout plus a second". No most is stated; the longest row
	// is a century, because modules/redis refuses a time past the year 2255.
	for _, m := range []struct {
		name string
		d    time.Duration
	}{{"a second", time.Second}, {"the default", 0}, {"a century", 100 * 365 * 24 * time.Hour}} {
		t.Run("ComputeTimeout of "+m.name+", a write and an exclusive Remember work", func(t *testing.T) {
			ctx, c := open(t, cache.Options{ComputeTimeout: m.d})
			if err := c.Set(ctx, "k", "v", time.Hour); err != nil {
				t.Fatalf("Set returned %v", err)
			}
			v, err := c.Remember(ctx, "r", time.Hour, func(context.Context) (string, error) { return "made", nil }, cache.Exclusive())
			if err != nil || v != "made" {
				t.Fatalf("Remember returned %q, %v", v, err)
			}
			if had, err := c.Forget(ctx, "r"); err != nil || !had {
				t.Fatalf("Forget returned %v, %v", had, err)
			}
		})
	}
}
