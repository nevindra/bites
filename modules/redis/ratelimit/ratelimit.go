// Package ratelimit is a limit.Store over Redis or Valkey: an application that runs several
// instances behind one balancer keeps the buckets of its limit.Rate limiters in the Redis it
// already has, so a limit holds for the application and not for each instance (ADR 0093, ADR 0055).
//
// A bucket is one key: the SHA-256 of the limiter's name and the limit's key (keys hold emails and
// IP addresses, which a dump of the keyspace then does not hand out) holding one number, the time
// the bucket is next full (GCRA, the algorithm of the in-memory store). Take is one Lua script and
// so one round trip: Redis runs a script without running anything else, so two instances taking at
// once cannot both get the last request, with no lock and no retry. The key carries a TTL that Redis
// enforces, so a bucket that has been full for a while is deleted by Redis and nothing sweeps or
// migrates. The time is bites.Now(ctx), the application's clock, never Redis's, so instances whose clocks differ by a skew differ in their limit by at most that skew.
// The package depends on github.com/redis/go-redis/v9 and works with Valkey as it does with Redis.
//
// Set ContextTimeoutEnabled on the client, or go-redis leaves a context's deadline out of its reads
// and writes and a server that stops answering holds a request for the client's ReadTimeout; Check
// says so at Warn. Take's script is sent one time whatever the client's MaxRetries says, so a
// request is spent once or not at all, and a lost reply is an error that OnStoreError answers.
//
//	client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
//	store := ratelimit.New(client)
//	app.Manage(store) // an unreachable Redis stops the start
//	perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store, OnStoreError: limit.FailClosed})
//
// One Store serves every limiter of the application: each limit.Rate's Name reaches Take in
// Take.Limiter and is hashed in front of the key, so two limiters never share a bucket.
package ratelimit

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/redis/internal/goredis"
	"github.com/redis/go-redis/v9"
)

// DefaultPrefix is the key prefix used when Options.Prefix is empty. A bucket's key is the prefix,
// a colon and the base64url of a SHA-256.
const DefaultPrefix = "bites:ratelimit"

// grace is how long a bucket's key outlives the moment it is full, so that deleting it by TTL loses
// nothing when the clock of the instance that wrote it is behind the clock of the one that reads it
// by less than this (a full bucket is what a new key gets, ADR 0055).
const grace = time.Minute

// maxExact is the largest integer a Lua number (a double) holds exactly, 2^53. Times and lengths
// are microseconds so that a Unix time (about 1.7e15) is exact in it; a nanosecond one (1.7e18) is
// not.
const maxExact = 1 << 53

var _ limit.Store = (*Store)(nil)

// Options are the settings of NewWith. The zero Options is New's: the default prefix.
type Options struct {
	// Prefix is what every key of this Store starts with, before a colon. Empty means
	// "bites:ratelimit". Applications that share a Redis and want separate buckets use different
	// prefixes.
	Prefix string
}

// Store implements limit.Store over Redis or Valkey. Make one with New; the zero value is not
// usable. It is safe for concurrent use, any number of limiters may share it, and any number of
// instances may share a Redis.
type Store struct {
	client redis.UniversalClient
	opt    Options
}

// take spends a cost of requests. KEYS[1] is the bucket; ARGV is now, the spend (the cost times the
// interval) and the bucket's length in microseconds, and the grace in microseconds. It returns {1, tat} when the request was spent and
// {0, tat} when it was refused, tat being the bucket's new (or, refused, unchanged) full time. A
// refused request writes nothing, so a client that keeps trying does not push its own retry time
// away. The numbers are written with %.0f because Lua prints a double with 14 digits otherwise, and
// a Unix time in microseconds has 16.
var take = redis.NewScript(`
local now, spend, limit, grace = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3]), tonumber(ARGV[4])
local tat = tonumber(redis.call('GET', KEYS[1])) or 0
local base = math.max(tat, now)
local new = base + spend
if new - now <= limit then
	redis.call('SET', KEYS[1], string.format('%.0f', new), 'PX', math.ceil((new - now + grace) / 1000))
	return {1, string.format('%.0f', new)}
end
return {0, string.format('%.0f', base)}
`)

// New returns a Store on client with the default prefix; it connects nothing and creates nothing.
// client is the application's: any redis.UniversalClient, a *redis.Client for one server (Redis or
// Valkey), a Sentinel client from redis.NewFailoverClient, a *redis.ClusterClient or a
// *redis.Ring; a bucket is one key, so a cluster spreads buckets over its shards. The Store never
// closes it. New panics, naming the line that called it, when client is nil, a nil pointer of a
// client type included.
func New(client redis.UniversalClient) *Store { return newStore("New", client, Options{}) }

// NewWith is New with the settings of o. It panics, naming the line that called it, when client is
// nil.
func NewWith(client redis.UniversalClient, o Options) *Store { return newStore("NewWith", client, o) }

func newStore(fn string, client redis.UniversalClient, o Options) *Store {
	_, file, line, _ := runtime.Caller(2)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	if client == nil || nilPointer(client) {
		panic(fmt.Sprintf("redis/ratelimit.%s: client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: \"localhost:6379\", ContextTimeoutEnabled: true})\n\tregistered at %s", fn, where))
	}
	if o.Prefix == "" {
		o.Prefix = DefaultPrefix
	}
	return &Store{client: client, opt: o}
}

// nilPointer reports whether v is a nil pointer held in an interface, which is not == nil.
func nilPointer(v any) bool {
	r := reflect.ValueOf(v)
	return r.Kind() == reflect.Pointer && r.IsNil()
}

// ComponentName is what the log and the errors of a failed start call the Store by:
// "redisratelimit/<prefix>" ("redisratelimit/bites:ratelimit" by default).
func (s *Store) ComponentName() string { return "redisratelimit/" + s.opt.Prefix }

// Check pings Redis. It is the Store's check at start, run by app.Manage before the app serves its
// first request: an unreachable server, or a wrong password, stops the start naming the Store, and
// the error says what Redis answered. It logs at Warn when the client has ContextTimeoutEnabled
// off, since a context's deadline then does not end a Take.
func (s *Store) Check(ctx context.Context) error {
	if err := s.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis/ratelimit: Redis does not answer PING: %w: check the address and the credentials of the client given to redis/ratelimit.New", err)
	}
	if honoured, known := goredis.Deadlines(s.client); known && !honoured {
		bites.Logger(ctx).Warn("redis/ratelimit: "+goredis.DeadlineWarning, "store", s.ComponentName())
	}
	return nil
}

// key is the Redis key a bucket is stored under: the limit's key is never written to Redis. The
// limiter's Name is hashed in front of it with its length, so a Name and a key cannot be shifted
// into one another. It is the key the Store wrote when the Name was an option of the Store, so the
// buckets written then are kept.
func (s *Store) key(limiter, key string) string {
	h := sha256.New()
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(limiter))))
	h.Write([]byte(limiter))
	h.Write([]byte(key))
	return s.opt.Prefix + ":" + base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// Take spends t.Cost requests (one when 0) of the bucket of t.Key for the limiter t.Limiter at
// bites.Now(ctx), for a bucket of t.Burst requests that earns one back every t.Interval, with one
// script and so one round trip (two the first time after Redis started or flushed its scripts,
// when the script is sent whole), and says what is left (see limit.Store). The script is sent one
// time whatever the client's MaxRetries says, so a request is spent once or not at all: when the
// reply is lost, the Take is an error and the request may or may not have been spent. It is atomic for a
// limiter and a key across every instance that shares the Redis. A request that is refused changes
// nothing. The time is the application's clock, never Redis's: see ADR 0093 for what a skew between
// instances does. Time is kept in whole microseconds: an interval with a fraction of one is rounded
// up, so a limit is never looser than asked, and an interval under one microsecond is an
// error, as are a burst under one, an interval that is not positive, a cost that is negative or
// above the burst and a bucket whose length does not fit (about 71 years of microseconds); so is
// any failure of Redis, which a limit.Rate answers as a 500.
func (s *Store) Take(ctx context.Context, tk limit.Take) (limit.Decision, error) {
	burst, interval, cost := tk.Burst, tk.Interval, max(tk.Cost, 1)
	iv := interval.Microseconds()
	if interval%time.Microsecond > 0 {
		iv++ // rounded up: truncating 1.5µs to 1µs would let half as many requests again through
	}
	switch {
	case burst < 1:
		return limit.Decision{}, fmt.Errorf("redis/ratelimit: burst is %d: a bucket holds at least one request", burst)
	case interval <= 0:
		return limit.Decision{}, fmt.Errorf("redis/ratelimit: interval is %v: a request must take a positive time to earn back", interval)
	case interval < time.Microsecond:
		return limit.Decision{}, fmt.Errorf("redis/ratelimit: interval is %v: time is kept in microseconds, so give an interval of at least 1µs", interval)
	case tk.Cost < 0 || cost > burst:
		return limit.Decision{}, fmt.Errorf("redis/ratelimit: a cost of %d from a bucket of %d can never be allowed: give a cost from 1 to the burst", tk.Cost, burst)
	case int64(burst) > maxExact/4/iv:
		return limit.Decision{}, fmt.Errorf("redis/ratelimit: a burst of %d at one request every %v does not fit in the 2^53 microseconds a Lua number holds exactly: give a shorter interval or a smaller burst", burst, interval)
	}
	now := bites.Now(ctx)
	t, length, spend := now.UnixMicro(), int64(burst)*iv, int64(cost)*iv
	if t < 0 || t > maxExact/2 {
		return limit.Decision{}, fmt.Errorf("redis/ratelimit: now is %v, which is outside the years 1970 to 2112 that a Lua number holds exactly in microseconds", now)
	}
	res, err := take.Run(ctx, goredis.Once{UniversalClient: s.client}, []string{s.key(tk.Limiter, tk.Key)}, t, spend, length, grace.Microseconds()).Slice()
	if err != nil {
		return limit.Decision{}, fmt.Errorf("redis/ratelimit: take: %w", err)
	}
	if len(res) != 2 {
		return limit.Decision{}, fmt.Errorf("redis/ratelimit: take: the script answered %d values, want 2: is this Redis or Valkey running the script?", len(res))
	}
	allowed, _ := res[0].(int64)
	text, _ := res[1].(string)
	tat, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return limit.Decision{}, fmt.Errorf("redis/ratelimit: take: the script answered %v for the bucket's time, want a number", res[1])
	}
	us := time.Microsecond
	if allowed == 1 {
		return limit.Decision{
			Allowed:   true,
			Remaining: int((length - (tat - t)) / iv),
			Reset:     time.Duration(tat-t) * us,
		}, nil
	}
	return limit.Decision{
		RetryAfter: time.Duration(max(tat+spend-t-length, 1)) * us,
		Reset:      time.Duration(tat-t) * us,
	}, nil
}

// Reset deletes the bucket of key for limiter, so the key's next Take finds a full one (see
// limit.Store). A key with no bucket is not an error. Any failure of Redis is an error, which a
// limit.Rate handles as OnStoreError says.
func (s *Store) Reset(ctx context.Context, limiter, key string) error {
	if err := s.client.Del(ctx, s.key(limiter, key)).Err(); err != nil {
		return fmt.Errorf("redis/ratelimit: reset: %w", err)
	}
	return nil
}
