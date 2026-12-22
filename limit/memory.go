package limit

import (
	"encoding/binary"
	"hash/maphash"
	"slices"
	"sync"
	"time"
)

// memoryBuckets is the in-memory store of one Rate: shards of a map from key to the time the
// key's bucket is next full (its "theoretical arrival time"). A key whose time has passed has a
// full bucket and carries nothing a fresh key would not, which is what lets eviction drop it
// exactly. It belongs to one limiter, so it keeps no Name: no other limiter's keys reach it.
//
// A key is kept as it is up to maxRawKey bytes and as a 16-byte hash past that (held), so a key a
// client chose, an email read from a body say, costs no more than a short one.
type memoryBuckets struct {
	seed, seed2 maphash.Seed // two, so that a long key is kept as 128 bits
	shards      [memShards]memShard
	used        uint64 // the shards keys are spread over: fewer than memShards for a small MaxKeys
	cap         int    // keys a shard holds before it evicts; used times cap is at most MaxKeys
}

const (
	memShards = 64
	// shardKeys is the fewest keys a shard is made for: a smaller MaxKeys takes fewer shards, so
	// that eviction has keys to choose from.
	shardKeys = 8
	maxRawKey = 32
	// hashedKey starts the kept form of a long key. No UTF-8 text starts with it, nor the key of a
	// client's address (0xfd to 0xff); a short key that does is hashed too, so it never meets the
	// kept form of another.
	hashedKey = 0xfc
)

type memShard struct {
	mu sync.Mutex
	m  map[string]*int64
	_  [40]byte // keeps two shards' locks off one cache line
}

func newMemoryBuckets(maxKeys int) *memoryBuckets {
	used := min(memShards, max(1, maxKeys/shardKeys))
	b := &memoryBuckets{seed: maphash.MakeSeed(), seed2: maphash.MakeSeed(), used: uint64(used), cap: max(1, maxKeys/used)}
	for i := range b.shards {
		b.shards[i].m = make(map[string]*int64)
	}
	return b
}

// held is the form key is kept in: key itself, or its hash written in buf.
func (b *memoryBuckets) held(buf *[17]byte, key []byte) []byte {
	if len(key) <= maxRawKey && (len(key) == 0 || key[0] != hashedKey) {
		return key
	}
	buf[0] = hashedKey
	binary.LittleEndian.PutUint64(buf[1:9], maphash.Bytes(b.seed, key))
	binary.LittleEndian.PutUint64(buf[9:], maphash.Bytes(b.seed2, key))
	return buf[:]
}

func (b *memoryBuckets) shard(key []byte) *memShard {
	return &b.shards[maphash.Bytes(b.seed, key)%b.used]
}

// take is GCRA: a request of cost requests is allowed when, after adding cost intervals to the
// later of now and the key's time, the key's time is at most burst intervals ahead of now.
func (b *memoryBuckets) take(key []byte, now time.Time, burst int, interval time.Duration, cost int) Decision {
	var buf [17]byte
	key = b.held(&buf, key)
	sh := b.shard(key)
	t := now.UnixNano()
	limit := int64(burst) * int64(interval)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	cell := sh.m[string(key)] // a lookup by a converted key allocates nothing
	tat := t
	if cell != nil && *cell > t {
		tat = *cell
	}
	next := tat + int64(cost)*int64(interval)
	if next-t > limit {
		return Decision{RetryAfter: time.Duration(next - t - limit), Reset: time.Duration(tat - t)}
	}
	if cell == nil {
		if len(sh.m) >= b.cap {
			sh.evict(t, b.cap)
		}
		cell = new(int64)
		sh.m[string(key)] = cell
	}
	*cell = next
	return Decision{Allowed: true, Remaining: int((limit - (next - t)) / int64(interval)), Reset: time.Duration(next - t)}
}

// reset drops key, which is the same as a full bucket: a key whose time has passed carries nothing.
func (b *memoryBuckets) reset(key []byte) {
	var buf [17]byte
	key = b.held(&buf, key)
	sh := b.shard(key)
	sh.mu.Lock()
	delete(sh.m, string(key))
	sh.mu.Unlock()
}

// evict makes room in a full shard. It drops every key whose bucket is full again, which loses
// nothing; when that frees less than an eighth of the shard (a client rotating keys faster than
// they refill), it also drops the keys whose buckets are closest to full (the lowest times) until
// an eighth is free. A key that is being refused has a time far ahead, so a flood of fresh keys,
// each a few requests into its bucket, is dropped before it: the flood cannot reset the limit of
// the key it wants reset. What it can do is spend as much in each of its own keys as the victim
// spent, which costs it a full burst for every key (a Burst of 1 gives no such margin, since
// every bucket is then the same length). A sweep reads the shard, sorts its times in a slice it
// drops afterwards (a bucket costs no memory for it) and frees at least an eighth, so it runs at
// most once every cap/8 new keys.
func (sh *memShard) evict(now int64, cap int) {
	want := max(1, cap/8)
	freed := 0
	for k, c := range sh.m {
		if *c <= now {
			delete(sh.m, k)
			freed++
		}
	}
	if freed >= want {
		return
	}
	need := want - freed
	times := make([]int64, 0, len(sh.m))
	for _, c := range sh.m {
		times = append(times, *c)
	}
	slices.Sort(times)
	last := times[need-1] // the latest time that is dropped
	for k, c := range sh.m {
		if *c < last {
			delete(sh.m, k)
			freed++
		}
	}
	for k, c := range sh.m { // keys that tie with last, as many as are still wanted
		if freed >= want {
			break
		}
		if *c == last {
			delete(sh.m, k)
			freed++
		}
	}
}
