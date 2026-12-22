// Package cache is a cache.Store over Redis or Valkey: an application that runs several
// instances keeps its cache, its counters and its locks in the Redis it already has, so they are
// one for the application and not one for each instance (ADR 0105, ADR 0093).
//
// An entry is a hash of two fields: the end of the entry in microseconds and its bytes. Every
// change is one Lua script, so it is one round trip and atomic for the key across every instance
// that shares the server: two instances adding one key cannot both get it, a counter adds up
// exactly, and a lock is extended and released only by the token that took it. By default the end
// is judged on the Redis server's clock (redis.call('TIME')) so instances whose clocks differ agree
// on every lock and TTL; when ctx carries a test clock (bitetest.Clock), bites.Now(ctx) is passed
// so advancing the test clock moves the store. What Get returns as Entry.Expires is on the app's
// clock: bites.Now(ctx) plus the life the entry has left. The key's TTL in Redis frees the space. An entry is
// a key of its own, so a cluster spreads the cache over its shards. The package depends on
// github.com/redis/go-redis/v9 and works with Valkey as it does with Redis.
//
// Set ContextTimeoutEnabled on the client, or go-redis leaves a context's deadline out of its reads
// and writes and a server that stops answering holds a request for the client's ReadTimeout; Check
// says so at Warn. go-redis also sends a script again when its reply is lost (its MaxRetries). Add,
// DeleteIf and ExtendIf answer the second run as they answered the first, so a lock is never lost
// that way. Increment's script is sent one time, so a delta is added once or not at all. Only
// Delete may answer false for the entry it removed itself.
//
//	import rediscache "github.com/nevindra/bites/modules/redis/cache"
//
//	client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
//	store := rediscache.New(client)
//	app.Manage(store) // optional: Check pings the server before the app serves its first request
//	c := cache.New(cache.Options{Store: store})
package cache

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/modules/redis/internal/goredis"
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
	c    redis.UniversalClient
	name string // ComponentName
}

// New returns a Store over client, the application's: any redis.UniversalClient, a *redis.Client
// for one server (Redis or Valkey), a Sentinel client from redis.NewFailoverClient, a
// *redis.ClusterClient or a *redis.Ring. It connects nothing, and the Store never closes the
// client. It panics, naming the line that called it, when client is nil.
func New(client redis.UniversalClient) *Store {
	if client == nil || nilPointer(client) {
		_, file, line, _ := runtime.Caller(1)
		panic(fmt.Sprintf("redis/cache.New: client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: \"localhost:6379\", ContextTimeoutEnabled: true})\n\tregistered at %s:%d", filepath.Base(file), line))
	}
	return &Store{c: client, name: componentName(client)}
}

// ComponentName is how the log and the errors of the app call the Store: "rediscache/<address>", the
// address of its client (the first of a cluster's Addrs, the first by name of a ring's), with "/<db>"
// after it when the client selects a database other than 0, so that two Stores on two servers are told
// apart. It is "rediscache" for a client of the application's own type, whose address cannot be read.
func (s *Store) ComponentName() string { return s.name }

func componentName(client redis.UniversalClient) string {
	switch c := client.(type) {
	case *redis.Client:
		return database("rediscache/"+c.Options().Addr, c.Options().DB)
	case *redis.ClusterClient:
		if a := c.Options().Addrs; len(a) > 0 {
			return "rediscache/" + a[0]
		}
	case *redis.Ring:
		if a := c.Options().Addrs; len(a) > 0 {
			return database("rediscache/"+a[slices.Min(slices.Collect(maps.Keys(a)))], c.Options().DB)
		}
	}
	return "rediscache"
}

func database(name string, db int) string {
	if db == 0 {
		return name
	}
	return name + "/" + strconv.Itoa(db)
}

// Check pings the server and returns its error, naming the Store. The app calls it at start when
// the Store is given to Manage. It logs at Warn when the client has ContextTimeoutEnabled off, since
// a context's deadline then does not end a call.
func (s *Store) Check(ctx context.Context) error {
	if err := s.c.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis/cache: the server does not answer a PING, so the cache cannot work: check the client's address and credentials: %w", err)
	}
	if honoured, known := goredis.Deadlines(s.c); known && !honoured {
		bites.Logger(ctx).Warn("redis/cache: "+goredis.DeadlineWarning, "store", s.ComponentName())
	}
	return nil
}

// nilPointer reports whether v is a nil pointer held in an interface, which is not == nil.
func nilPointer(v any) bool {
	r := reflect.ValueOf(v)
	return r.Kind() == reflect.Pointer && r.IsNil()
}

// nowLua resolves now in microseconds: ARGV[1] when a test clock is active, else Redis TIME.
const nowLuaWrite = `local now
if ARGV[1] == '' then
	if redis.replicate_commands then redis.replicate_commands() end
	local t = redis.call('TIME')
	now = tonumber(t[1]) * 1000000 + tonumber(t[2])
else
	now = tonumber(ARGV[1])
end
`

// ARGV of the scripts: 1 now in microseconds (or "" to use Redis TIME), then each script's own.
//
// go-redis sends a script again when its reply is lost. Get, set and delete come to the same state
// the second time. Add and delif keep the number of the call that changed the key (ARGV 5 and 3), in
// the fields n and x, and answer that call as they did before. Incr cannot be told apart from
// another Increment, so it is sent one time.
var (
	// get: returns {life left in microseconds, value} when live, nil when missing or expired. The end
	// is on this server's clock and not the app's, so the life left is what is answered. A corrupt end
	// is answered as it is, so Go reports it.
	getScript = redis.NewScript(`
local r = redis.call('HMGET', KEYS[1], 'e', 'd')
if not r[1] then return nil end
local e = tonumber(r[1])
if not e then return {r[1], r[2] or ''} end
local now
if ARGV[1] == '' then
	local t = redis.call('TIME')
	now = tonumber(t[1]) * 1000000 + tonumber(t[2])
else
	now = tonumber(ARGV[1])
end
if e <= now then return nil end
return {string.format('%.0f', e - now), r[2] or ''}`)
	// set: 2 ttl in microseconds, 3 value, 4 ttl in milliseconds.
	setScript = redis.NewScript(nowLuaWrite + `
local endt = string.format('%.0f', now + tonumber(ARGV[2]))
redis.call('HSET', KEYS[1], 'e', endt, 'd', ARGV[3])
redis.call('PEXPIRE', KEYS[1], ARGV[4])
return 1`)
	// add: as set, 5 the call; 1 when the key was free. It deletes no field, so the x of the delif
	// that freed the key outlasts the next holder's add.
	addScript = redis.NewScript(nowLuaWrite + `
local r = redis.call('HMGET', KEYS[1], 'e', 'n')
local e = tonumber(r[1])
if e and e > now then
	if r[2] == ARGV[5] then return 1 end
	return 0
end
local endt = string.format('%.0f', now + tonumber(ARGV[2]))
redis.call('HSET', KEYS[1], 'e', endt, 'd', ARGV[3], 'n', ARGV[5])
redis.call('PEXPIRE', KEYS[1], ARGV[4])
return 1`)
	// del: 1 when a live entry was removed. An expired one is removed too, and is 0.
	delScript = redis.NewScript(nowLuaWrite + `
local e = tonumber(redis.call('HGET', KEYS[1], 'e'))
redis.call('DEL', KEYS[1])
if e and e > now then return 1 end
return 0`)
	// delif: 2 value, 3 the call; removes only a live entry holding exactly the value. What is left
	// is an entry that ended (e is 0) with the call's number, for a minute at most and never past the
	// end the entry had.
	delIfScript = redis.NewScript(nowLuaWrite + `
local r = redis.call('HMGET', KEYS[1], 'e', 'd', 'x')
if r[3] == ARGV[3] then return 1 end
local e = tonumber(r[1])
if e and e > now and r[2] == ARGV[2] then
	redis.call('HDEL', KEYS[1], 'd', 'n')
	redis.call('HSET', KEYS[1], 'e', '0', 'x', ARGV[3])
	local left = redis.call('PTTL', KEYS[1])
	if left < 0 or left > 60000 then redis.call('PEXPIRE', KEYS[1], 60000) end
	return 1
end
return 0`)
	// extendif: 2 ttl in microseconds, 3 value, 4 ttl in milliseconds; moves the end of a live
	// entry holding exactly the value, and only that one.
	extendIfScript = redis.NewScript(nowLuaWrite + `
local r = redis.call('HMGET', KEYS[1], 'e', 'd')
local e = tonumber(r[1])
if e and e > now and r[2] == ARGV[3] then
	local endt = string.format('%.0f', now + tonumber(ARGV[2]))
	redis.call('HSET', KEYS[1], 'e', endt)
	redis.call('PEXPIRE', KEYS[1], ARGV[4])
	return 1
end
return 0`)
	// incr: 2 ttl in microseconds for a new counter, 3 ttl in milliseconds, 4 delta. HINCRBY
	// refuses a field that is not an integer and a sum that overflows, and changes nothing then.
	incrScript = redis.NewScript(nowLuaWrite + `
local e = tonumber(redis.call('HGET', KEYS[1], 'e'))
if not e or e <= now then
	local endt = string.format('%.0f', now + tonumber(ARGV[2]))
	redis.call('DEL', KEYS[1])
	redis.call('HSET', KEYS[1], 'e', endt, 'd', '0')
	redis.call('PEXPIRE', KEYS[1], ARGV[3])
end
return redis.call('HINCRBY', KEYS[1], 'd', ARGV[4])`)
)

func micros(t time.Time) int64 { return t.UnixMicro() }

// customNow reports whether ctx carries a non-real clock (such as bitetest.Clock, which has no
// monotonic reading, unlike time.Now()). When true it returns that clock's time; otherwise the
// store lets Redis decide the time with TIME.
func customNow(ctx context.Context) (time.Time, bool) {
	t := bites.Now(ctx)
	if t == t.Round(0) {
		return t, true
	}
	return time.Time{}, false
}

func nowArg(ctx context.Context) any {
	if t, ok := customNow(ctx); ok {
		return micros(t)
	}
	return ""
}

// when checks the clock and the ttl and returns the now script argument (microseconds for a test
// clock, "" for Redis TIME), the ttl in microseconds (clamped to at least 1 microsecond so end > now
// always holds), and the TTL in whole milliseconds, rounded up.
func when(ctx context.Context, ttl time.Duration) (now any, ttlUs, ms int64, err error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, 0, err
	}
	if ttl <= 0 {
		return nil, 0, 0, fmt.Errorf("redis/cache: ttl is %v: an entry must live a positive time", ttl)
	}
	ttl = max(ttl, time.Microsecond)
	ms = (ttl + time.Millisecond - 1).Milliseconds()
	if t, ok := customNow(ctx); ok {
		n, end := micros(t), micros(t.Add(ttl))
		if n < 0 || end > maxExact {
			return nil, 0, 0, fmt.Errorf("redis/cache: the time %v is outside the years 1970 to 2255 that a Lua number holds exactly in microseconds", t.Add(ttl))
		}
		return n, end - n, ms, nil
	}
	ttlUs = ttl.Microseconds()
	if t := time.Now(); micros(t)+ttlUs > maxExact {
		return nil, 0, 0, fmt.Errorf("redis/cache: the time %v is outside the years 1970 to 2255 that a Lua number holds exactly in microseconds", t.Add(ttl))
	}
	return "", ttlUs, ms, nil
}

// Get returns the live entry under key.
func (s *Store) Get(ctx context.Context, key string) (cache.Entry, bool, error) {
	if err := ctx.Err(); err != nil {
		return cache.Entry{}, false, err
	}
	// Read before the script, so Expires is never later than the end the server holds.
	now := bites.Now(ctx)
	r, err := getScript.Run(ctx, s.c, []string{key}, nowArg(ctx)).StringSlice()
	if errors.Is(err, redis.Nil) {
		return cache.Entry{}, false, nil
	}
	if err != nil {
		return cache.Entry{}, false, fmt.Errorf("redis/cache: get: %w", err)
	}
	if len(r) < 2 || r[0] == "" {
		return cache.Entry{}, false, nil
	}
	left, err := strconv.ParseInt(r[0], 10, 64)
	if err != nil {
		return cache.Entry{}, false, fmt.Errorf("redis/cache: get: the key %q holds %q for its end, which is not a number: it was not written by this store", key, r[0])
	}
	return cache.Entry{Value: []byte(r[1]), Expires: now.Add(time.Duration(left) * time.Microsecond)}, true, nil
}

// Set replaces key with value, ending ttl from now.
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	now, ttlUs, ms, err := when(ctx, ttl)
	if err != nil {
		return err
	}
	if err := setScript.Run(ctx, s.c, []string{key}, now, ttlUs, value, ms).Err(); err != nil {
		return fmt.Errorf("redis/cache: set: %w", err)
	}
	return nil
}

// Add sets key only when no live entry holds it, atomically across every instance.
func (s *Store) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	now, ttlUs, ms, err := when(ctx, ttl)
	if err != nil {
		return false, err
	}
	n, err := addScript.Run(ctx, s.c, []string{key}, now, ttlUs, value, ms, rand.Uint64()).Int()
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
	n, err := delScript.Run(ctx, s.c, []string{key}, nowArg(ctx)).Int()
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
	n, err := delIfScript.Run(ctx, s.c, []string{key}, nowArg(ctx), value, rand.Uint64()).Int()
	if err != nil {
		return false, fmt.Errorf("redis/cache: delete if: %w", err)
	}
	return n == 1, nil
}

// ExtendIf makes key's live entry end ttl from now only when it holds exactly value, atomically
// across every instance.
func (s *Store) ExtendIf(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	now, ttlUs, ms, err := when(ctx, ttl)
	if err != nil {
		return false, err
	}
	n, err := extendIfScript.Run(ctx, s.c, []string{key}, now, ttlUs, value, ms).Int()
	if err != nil {
		return false, fmt.Errorf("redis/cache: extend if: %w", err)
	}
	return n == 1, nil
}

// Increment adds delta to the integer under key; see cache.Store.Increment. Its script is sent one
// time whatever the client's MaxRetries says, so a delta is added once or not at all: when the reply
// is lost, the Increment is an error and may or may not have counted.
func (s *Store) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	now, ttlUs, ms, err := when(ctx, ttl)
	if err != nil {
		return 0, err
	}
	n, err := incrScript.Run(ctx, goredis.Once{UniversalClient: s.c}, []string{key}, now, ttlUs, ms, delta).Int64()
	if err != nil {
		if strings.Contains(err.Error(), "not an integer") || strings.Contains(err.Error(), "overflow") {
			return 0, fmt.Errorf("redis/cache: increment: the entry is not an integer, or the sum overflows an int64, so nothing changed: increment only keys that Increment made (%w)", err)
		}
		return 0, fmt.Errorf("redis/cache: increment: %w", err)
	}
	return n, nil
}
