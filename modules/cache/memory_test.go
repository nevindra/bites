package cache_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/cache/cachetest"
)

func TestTheMemoryStoreKeepsTheContractOfEveryStore(t *testing.T) {
	cachetest.TestStore(t, func(t *testing.T) cache.Store { return cache.NewMemory(cache.MemoryOptions{}) })
}

func mustPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if r == nil {
			t.Fatalf("no panic; want one containing %q", want)
		}
		msg := fmt.Sprint(r)
		if !strings.Contains(msg, want) || !strings.Contains(msg, "registered at ") {
			t.Fatalf("panic = %q; want it to contain %q and \"registered at \"", msg, want)
		}
	}()
	f()
}

func TestNewMemoryRefusesALimitThatIsNegative(t *testing.T) {
	mustPanic(t, "cache.NewMemory: MaxEntries is -1: give a positive number, or zero for 10000", func() { cache.NewMemory(cache.MemoryOptions{MaxEntries: -1}) })
	mustPanic(t, "cache.NewMemory: MaxBytes is -5: give a positive number of bytes, or zero for 67108864", func() { cache.NewMemory(cache.MemoryOptions{MaxBytes: -5}) })
}

func TestTheMemoryStoreDropsTheLeastRecentlyUsedPastMaxEntries(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	m := cache.NewMemory(cache.MemoryOptions{MaxEntries: 3})
	for _, k := range []string{"a", "b", "c"} {
		m.Set(ctx, k, []byte(k), time.Hour)
	}
	m.Get(ctx, "a") // a is now the most recently used, b the least
	m.Set(ctx, "d", []byte("d"), time.Hour)
	for k, want := range map[string]bool{"a": true, "b": false, "c": true, "d": true} {
		if _, ok, _ := m.Get(ctx, k); ok != want {
			t.Errorf("Get(%q) found = %v; want %v", k, ok, want)
		}
	}
	if st := m.Stats(); st.Entries != 3 || st.Evictions != 1 {
		t.Errorf("Stats = %+v; want 3 entries and 1 eviction", st)
	}
}

func TestTheMemoryStoreDropsTheLeastRecentlyUsedPastMaxBytes(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	m := cache.NewMemory(cache.MemoryOptions{MaxBytes: 1000})
	val := make([]byte, 300)
	for i := range 10 {
		if err := m.Set(ctx, fmt.Sprintf("k%d", i), val, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	st := m.Stats()
	if st.Bytes > 1000 || st.Entries >= 10 || st.Evictions == 0 {
		t.Fatalf("Stats = %+v; want at most 1000 bytes held and evictions counted", st)
	}
	if _, ok, _ := m.Get(ctx, "k9"); !ok {
		t.Error("the newest entry was evicted; the least recently used goes first")
	}
	if _, ok, _ := m.Get(ctx, "k0"); ok {
		t.Error("the oldest entry survived")
	}
}

func TestAnEntryLargerThanMaxBytesIsAnErrorFromSetAndStoresNothing(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	m := cache.NewMemory(cache.MemoryOptions{MaxBytes: 500})
	m.Set(ctx, "small", []byte("x"), time.Hour)
	err := m.Set(ctx, "big", make([]byte, 600), time.Hour)
	if err == nil || !strings.Contains(err.Error(), "larger than the memory store's MaxBytes of 500: cache a smaller value or raise MaxBytes") {
		t.Fatalf("Set of an entry that could never stay = %v; want an error that says what to change", err)
	}
	if _, ok, _ := m.Get(ctx, "small"); !ok {
		t.Error("a refused Set evicted what was there")
	}
	if st := m.Stats(); st.Evictions != 0 {
		t.Errorf("Evictions = %d after a refused Set; want 0", st.Evictions)
	}
}

func TestTheMemoryStoreDropsAnExpiredEntryWhenItIsTouched(t *testing.T) {
	ctx, clk := cachetest.Context(t)
	m := cache.NewMemory(cache.MemoryOptions{})
	m.Set(ctx, "k", []byte("v"), time.Second)
	clk.Advance(time.Minute)
	if st := m.Stats(); st.Entries != 1 {
		t.Fatalf("Entries = %d before any touch; an expired entry stays until it is reached", st.Entries)
	}
	m.Get(ctx, "k")
	if st := m.Stats(); st.Entries != 0 || st.Bytes != 0 {
		t.Fatalf("Stats = %+v after Get of the expired entry; want it dropped", st)
	}
}

func TestAnEntryTheMemoryStoreHoldsIsBoundedWhateverTheOptionsSay(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	m := cache.NewMemory(cache.MemoryOptions{})
	for i := range cache.DefaultMemoryEntries + 50 {
		m.Set(ctx, fmt.Sprintf("k%d", i), []byte("v"), time.Hour)
	}
	if st := m.Stats(); st.Entries != cache.DefaultMemoryEntries || st.Evictions != 50 {
		t.Fatalf("Stats = %+v; want %d entries and 50 evictions: the zero value is bounded", st, cache.DefaultMemoryEntries)
	}
	var _ context.Context = ctx
}

func TestTheMemoryStoreHoldsTheLockSpec(t *testing.T) {
	cachetest.TestLock(t, func(t *testing.T) cache.Store { return cache.NewMemory(cache.MemoryOptions{}) })
}
