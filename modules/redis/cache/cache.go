// Package cache is a cache.Store over Redis or Valkey: an application that runs several
// instances keeps its cache, its counters and its locks in the Redis it already has, so they are
// one for the application and not one for each instance (ADR 0105, ADR 0093).
//
// An entry is a hash of two fields: the end of the entry in microseconds on the app's clock, and its
// bytes. Every change is one Lua script, so it is one round trip and atomic for the key across every
// instance that shares the server: two instances adding one key cannot both get it, a counter
// adds up exactly, and a lock is extended and released only by the token that took it. The end is
// judged on the app's clock (bites.Now(ctx)), the clock the cache computed it with, and the key's
// TTL in Redis only frees the space, so a test on a bitetest.Clock moves it and a server whose
// clock drifts does not disagree with the application. An entry is a key of its own, so a cluster
// spreads the cache over its shards. The package depends on github.com/redis/go-redis/v9 and works
// with Valkey as it does with Redis.
//
//	import rediscache "github.com/nevindra/bites/modules/redis/cache"
//
//	client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
//	store := rediscache.New(client)
//	app.Manage(store) // optional: Check pings the server before the app accepts connections
//	c := cache.New(cache.Options{Store: store})
package cache

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/cache"
	"github.com/redis/go-redis/v9"
)

var _ cache.Store = (*Store)(nil)

// maxExact is the largest integer a Lua number (a double) holds exactly. Times are microseconds so a
// Unix time (about 1.7e15) is exact.
const maxExact = 1 << 53

// Store implements cache.Store over Redis or Valkey. Make one with New; the zero value is not
// usable. It is safe for concurrent use, and any number of instances may share a Redis. Keys are
// written as the Cache gives them (its Prefix starts each), so a Redis shared with other
// applications is kept apart by the Cache's Prefix, and a key can be read and deleted with redis-cli.
// It is a Component with one facet, Check: given to app.Manage it pings the server at start, so a
// wrong address stops the app before it serves instead of failing the first request that caches.
// It has no tables to make and nothing to sweep, since Redis ends a key by itself.
type Store struct {
	c redis.UniversalClient
}

// New returns a Store over client, the application's: any redis.UniversalClient, a *redis.Client
// for one server (Redis or Valkey), a Sentinel client from redis.NewFailoverClient, a
// *redis.ClusterClient or a *redis.Ring. It connects nothing, and the Store never closes the
// client. It panics, naming the line that called it, when client is nil.
func New(client redis.UniversalClient) *Store {
	if client == nil || nilPointer(client) {
		_, file, line, _ := runtime.Caller(1)
		panic(fmt.Sprintf("redis/cache.New: client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: \"localhost:6379\"})\n\tregistered at %s:%d", filepath.Base(file), line))
	}
	return &Store{c: client}
}

// ComponentName is how the log and the errors of the app call the Store: "rediscache".
func (s *Store) ComponentName() string { return "rediscache" }

// Check pings the server and returns its error, naming the Store. The app calls it at start when
// the Store is given to Manage.
func (s *Store) Check(ctx context.Context) error {
	if err := s.c.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis/cache: the server does not answer a PING, so the cache cannot work: check the client's address and credentials: %w", err)
	}
	return nil
}

// nilPointer reports whether v is a nil pointer held in an interface, which is not == nil.
func nilPointer(v any) bool {
	r := reflect.ValueOf(v)
	return r.Kind() == reflect.Pointer && r.IsNil()
}

// ARGV of the scripts: 1 now (microseconds), then each script's own.
var (
	// set: 2 end, 3 value, 4 ttl in milliseconds.
	setScript = redis.NewScript(`
redis.call('HSET', KEYS[1], 'e', ARGV[2], 'd', ARGV[3])
redis.call('PEXPIRE', KEYS[1], ARGV[4])
return 1`)
	// add: as set; 1 when the key was free.
	addScript = redis.NewScript(`
local e = tonumber(redis.call('HGET', KEYS[1], 'e'))
if e and e > tonumber(ARGV[1]) then return 0 end
redis.call('DEL', KEYS[1])
redis.call('HSET', KEYS[1], 'e', ARGV[2], 'd', ARGV[3])
redis.call('PEXPIRE', KEYS[1], ARGV[4])
return 1`)
	// del: 1 when a live entry was removed. An expired one is removed too, and is 0.
	delScript = redis.NewScript(`
local e = tonumber(redis.call('HGET', KEYS[1], 'e'))
redis.call('DEL', KEYS[1])
if e and e > tonumber(ARGV[1]) then return 1 end
return 0`)
	// delif: 2 value; removes only a live entry holding exactly it.
	delIfScript = redis.NewScript(`
local r = redis.call('HMGET', KEYS[1], 'e', 'd')
local e = tonumber(r[1])
if e and e > tonumber(ARGV[1]) and r[2] == ARGV[2] then
	redis.call('DEL', KEYS[1])
	return 1
end
return 0`)
	// extendif: 2 end, 3 value, 4 ttl in milliseconds; moves the end of a live entry holding
	// exactly the value, and only that one.
	extendIfScript = redis.NewScript(`
local r = redis.call('HMGET', KEYS[1], 'e', 'd')
local e = tonumber(r[1])
if e and e > tonumber(ARGV[1]) and r[2] == ARGV[3] then
	redis.call('HSET', KEYS[1], 'e', ARGV[2])
	redis.call('PEXPIRE', KEYS[1], ARGV[4])
	return 1
end
return 0`)
	// incr: 2 end for a new counter, 3 ttl in milliseconds, 4 delta. HINCRBY refuses a field that is
	// not an integer and a sum that overflows, and changes nothing then.
	incrScript = redis.NewScript(`
local e = tonumber(redis.call('HGET', KEYS[1], 'e'))
if not e or e <= tonumber(ARGV[1]) then
	redis.call('DEL', KEYS[1])
	redis.call('HSET', KEYS[1], 'e', ARGV[2], 'd', '0')
	redis.call('PEXPIRE', KEYS[1], ARGV[3])
end
return redis.call('HINCRBY', KEYS[1], 'd', ARGV[4])`)
)

func micros(t time.Time) int64 { return t.UnixMicro() }

// when checks the clock and the ttl and returns now and the end in microseconds and the TTL in
// whole milliseconds, rounded up.
func when(ctx context.Context, ttl time.Duration) (now, end, ms int64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, 0, err
	}
	if ttl <= 0 {
		return 0, 0, 0, fmt.Errorf("redis/cache: ttl is %v: an entry must live a positive time", ttl)
	}
	t := bites.Now(ctx)
	now, end = micros(t), micros(t.Add(ttl))
	if now < 0 || end > maxExact {
		return 0, 0, 0, fmt.Errorf("redis/cache: the time %v is outside the years 1970 to 2255 that a Lua number holds exactly in microseconds", t.Add(ttl))
	}
	return now, end, (ttl + time.Millisecond - 1).Milliseconds(), nil
}

// Get returns the live entry under key.
func (s *Store) Get(ctx context.Context, key string) (cache.Entry, bool, error) {
	if err := ctx.Err(); err != nil {
		return cache.Entry{}, false, err
	}
	r, err := s.c.HMGet(ctx, key, "e", "d").Result()
	if err != nil {
		return cache.Entry{}, false, fmt.Errorf("redis/cache: get: %w", err)
	}
	es, _ := r[0].(string)
	d, _ := r[1].(string)
	if es == "" {
		return cache.Entry{}, false, nil
	}
	e, err := strconv.ParseInt(es, 10, 64)
	if err != nil {
		return cache.Entry{}, false, fmt.Errorf("redis/cache: get: the key %q holds %q for its end, which is not a number: it was not written by this store", key, es)
	}
	if e <= micros(bites.Now(ctx)) {
		return cache.Entry{}, false, nil
	}
	return cache.Entry{Value: []byte(d), Expires: time.UnixMicro(e)}, true, nil
}

// Set replaces key with value, ending ttl from now.
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	now, end, ms, err := when(ctx, ttl)
	if err != nil {
		return err
	}
	_ = now
	if err := setScript.Run(ctx, s.c, []string{key}, now, end, value, ms).Err(); err != nil {
		return fmt.Errorf("redis/cache: set: %w", err)
	}
	return nil
}

// Add sets key only when no live entry holds it, atomically across every instance.
func (s *Store) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	now, end, ms, err := when(ctx, ttl)
	if err != nil {
		return false, err
	}
	n, err := addScript.Run(ctx, s.c, []string{key}, now, end, value, ms).Int()
	if err != nil {
		return false, fmt.Errorf("redis/cache: add: %w", err)
	}
	return n == 1, nil
}

// Delete removes key and says whether a live entry was removed.
func (s *Store) Delete(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	n, err := delScript.Run(ctx, s.c, []string{key}, micros(bites.Now(ctx))).Int()
	if err != nil {
		return false, fmt.Errorf("redis/cache: delete: %w", err)
	}
	return n == 1, nil
}

// DeleteIf removes key only when its live entry holds exactly value.
func (s *Store) DeleteIf(ctx context.Context, key string, value []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	n, err := delIfScript.Run(ctx, s.c, []string{key}, micros(bites.Now(ctx)), value).Int()
	if err != nil {
		return false, fmt.Errorf("redis/cache: delete if: %w", err)
	}
	return n == 1, nil
}

// ExtendIf makes key's live entry end ttl from now only when it holds exactly value, atomically
// across every instance.
func (s *Store) ExtendIf(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	now, end, ms, err := when(ctx, ttl)
	if err != nil {
		return false, err
	}
	n, err := extendIfScript.Run(ctx, s.c, []string{key}, now, end, value, ms).Int()
	if err != nil {
		return false, fmt.Errorf("redis/cache: extend if: %w", err)
	}
	return n == 1, nil
}

// Increment adds delta to the integer under key; see cache.Store.Increment.
func (s *Store) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	now, end, ms, err := when(ctx, ttl)
	if err != nil {
		return 0, err
	}
	n, err := incrScript.Run(ctx, s.c, []string{key}, now, end, ms, delta).Int64()
	if err != nil {
		if strings.Contains(err.Error(), "not an integer") || strings.Contains(err.Error(), "overflow") {
			return 0, fmt.Errorf("redis/cache: increment: the entry is not an integer, or the sum overflows an int64, so nothing changed: increment only keys that Increment made (%w)", err)
		}
		return 0, fmt.Errorf("redis/cache: increment: %w", err)
	}
	return n, nil
}
