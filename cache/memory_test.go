package cache_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/cache/cachetest"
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

func TestActiveLocksAndForgetNotesSurviveValueLRUChurn(t *testing.T) {
	ctx, clk := cachetest.Context(t)
	m := cache.NewMemory(cache.MemoryOptions{MaxEntries: 4})
	c := cache.New(cache.Options{Store: m})

	l, err := c.TryLock(ctx, "job", time.Minute)
	if err != nil {
		t.Fatalf("TryLock = %v", err)
	}
	if _, err := c.Forget(ctx, "user:42"); err != nil {
		t.Fatalf("Forget = %v", err)
	}
	if ok, err := m.Add(ctx, "r:exclusive", []byte("tok"), time.Minute); err != nil || !ok {
		t.Fatalf("Add exclusive lock = (%v, %v)", ok, err)
	}

	// Churn far more value entries than MaxEntries, including a value key containing ":l:".
	for i := range 20 {
		if err := c.Set(ctx, fmt.Sprintf("item:l:%d", i), "payload", time.Hour); err != nil {
			t.Fatalf("Set %d = %v", i, err)
		}
	}

	// The lock must still be held (another TryLock sees ErrLocked) and Extend/Release must succeed.
	if _, err := c.TryLock(ctx, "job", time.Minute); !errors.Is(err, cache.ErrLocked) {
		t.Fatalf("TryLock after LRU churn = %v; want ErrLocked", err)
	}
	if err := l.Extend(ctx, time.Minute); err != nil {
		t.Fatalf("Extend after LRU churn = %v", err)
	}
	if _, ok, err := m.Get(ctx, "bites:cache:t:user:42"); err != nil || !ok {
		t.Fatalf("Forget note after LRU churn = (%v, %v); want present", ok, err)
	}
	if _, ok, err := m.Get(ctx, "r:exclusive"); err != nil || !ok {
		t.Fatalf("exclusive lock after LRU churn = (%v, %v); want present", ok, err)
	}

	// Once expired, control entries are purged without counting as live evictions.
	clk.Advance(2 * time.Hour)
	beforeEvict := m.Stats().Evictions
	for i := range 4 {
		if err := c.Set(ctx, fmt.Sprintf("fresh:%d", i), "v", time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if got := m.Stats().Evictions; got != beforeEvict {
		t.Fatalf("Evictions rose from %d to %d while purging expired entries", beforeEvict, got)
	}
	if err := l.Release(ctx); !errors.Is(err, cache.ErrLockLost) {
		t.Fatalf("Release after expiry = %v; want ErrLockLost", err)
	}
}

func TestExpiredEntriesAtTheTailDoNotInflateEvictions(t *testing.T) {
	ctx, clk := cachetest.Context(t)
	m := cache.NewMemory(cache.MemoryOptions{MaxEntries: 2})
	if err := m.Set(ctx, "a", []byte("1"), time.Second); err != nil {
		t.Fatal(err)
	}
	if err := m.Set(ctx, "b", []byte("2"), time.Hour); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Second) // "a" at the tail is expired
	if err := m.Set(ctx, "c", []byte("3"), time.Hour); err != nil {
		t.Fatal(err)
	}
	st := m.Stats()
	if st.Entries != 2 || st.Evictions != 0 {
		t.Fatalf("Stats = %+v; want 2 entries and 0 evictions after purging expired tail", st)
	}
	if _, ok, _ := m.Get(ctx, "b"); !ok {
		t.Fatal("live entry b was evicted instead of purging expired a")
	}
}

func TestIncrementRespectsMaxBytesAndExtendIfMissingReturnsFalse(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	// entryOverhead is 128; key "cnt" is 3 bytes -> 131 bytes before value.
	// MaxBytes = 132 allows a 1-digit counter ("9"), refuses a 2-digit counter ("10") or initial "10".
	m := cache.NewMemory(cache.MemoryOptions{MaxBytes: 132})

	if _, err := m.Increment(ctx, "cnt", 10, time.Hour); err == nil || !strings.Contains(err.Error(), "MaxBytes") {
		t.Fatalf("Increment creating an entry over MaxBytes = %v; want MaxBytes error", err)
	}
	if n, err := m.Increment(ctx, "cnt", 9, time.Hour); err != nil || n != 9 {
		t.Fatalf("Increment 9 = (%d, %v); want (9, nil)", n, err)
	}
	if _, err := m.Increment(ctx, "cnt", 1, time.Hour); err == nil || !strings.Contains(err.Error(), "MaxBytes") {
		t.Fatalf("Increment growing an entry over MaxBytes = %v; want MaxBytes error", err)
	}
	if e, ok, err := m.Get(ctx, "cnt"); err != nil || !ok || string(e.Value) != "9" {
		t.Fatalf("counter after refused growth = (%q, %v, %v); want \"9\"", e.Value, ok, err)
	}

	// ExtendIf on a missing key longer than MaxBytes returns (false, nil), not a MaxBytes error.
	longKey := strings.Repeat("x", 200)
	if ok, err := m.ExtendIf(ctx, longKey, []byte("tok"), time.Minute); err != nil || ok {
		t.Fatalf("ExtendIf missing long key = (%v, %v); want (false, nil)", ok, err)
	}

	// Updating an existing counter so its byte length grows triggers LRU eviction to stay <= MaxBytes.
	// Each entry with key "a" (1) + "1" (1) + 128 = 130; two entries = 260.
	m2 := cache.NewMemory(cache.MemoryOptions{MaxBytes: 260})
	if err := m2.Set(ctx, "a", []byte("1"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Increment(ctx, "b", 9, time.Hour); err != nil {
		t.Fatal(err)
	}
	// Growing "b" from "9" to "10" pushes total to 261 > 260, so "a" must be evicted.
	if n, err := m2.Increment(ctx, "b", 1, time.Hour); err != nil || n != 10 {
		t.Fatalf("Increment b = (%d, %v); want (10, nil)", n, err)
	}
	if st := m2.Stats(); st.Bytes > 260 || st.Entries != 1 || st.Evictions != 1 {
		t.Fatalf("Stats after counter growth = %+v; want <= 260 bytes, 1 entry, 1 eviction", st)
	}
}

func TestActiveLocksSurviveConcurrentValueChurn(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	m := cache.NewMemory(cache.MemoryOptions{MaxEntries: 8})
	c := cache.New(cache.Options{Store: m})

	l, err := c.TryLock(ctx, "shared", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				_ = c.Set(ctx, fmt.Sprintf("g%d:k%d", g, i), "val", time.Hour)
			}
		}()
	}
	wg.Wait()
	if err := l.Release(ctx); err != nil {
		t.Fatalf("Release after concurrent churn = %v; want nil", err)
	}
}
