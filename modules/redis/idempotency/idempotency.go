// Package idempotency is an idempotency.Store over Redis or Valkey: an application that runs
// several instances behind one balancer keeps the claims and the answers of bites/idempotency in the
// Redis it already has, so a request sent again to another instance is answered with the first
// answer and the handler's work is done once for the application, not once for each instance (ADR
// 0118, ADR 0090, ADR 0093).
//
// A key is one Redis hash under the prefix and the base64url of the SHA-256 of the store's key: its
// state (a claim or an answer), the end of the entry in microseconds on the app's clock, the
// fingerprint of the request, the claim's token while a request runs and the answer once one is
// kept. Claim, Complete and Release are each one Lua script, so each is one round trip and atomic
// for the key across every instance that shares the server: of several instances claiming one key
// at once exactly one is told Claimed, and a claim is released only by the token that took it.
// Whether an entry has ended is judged on the app's clock (bites.Now(ctx)), and the key's TTL in
// Redis, a minute longer, only frees the space, so a test on a bitetest.Clock moves it and a server
// whose clock drifts does not disagree with the application. An entry is a key of its own, so a
// cluster spreads the keys over its shards. The package depends on github.com/redis/go-redis/v9
// and works with Valkey as it does with Redis.
//
// Redis must not evict a claim: a claim dropped while its request runs lets a request sent again
// run beside it. Every key here has a TTL, so a server with a maxmemory and any policy but
// noeviction may drop one under memory pressure; Check says so at Warn. With noeviction, a server
// out of memory refuses a new claim, which is idempotency.ErrStoreFull and a 503.
//
// Set ContextTimeoutEnabled on the client, or go-redis leaves a context's deadline out of its reads
// and writes and a server that stops answering holds a request for the client's ReadTimeout; Check
// says so at Warn. go-redis also sends a script again when its reply is lost (its MaxRetries), and
// each of the three answers the second run as the first: a claim that holds the same token is
// Claimed again, so the request is not told that it is running.
//
//	import redisidempotency "github.com/nevindra/bites/modules/redis/idempotency"
//
//	client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
//	store := redisidempotency.New(client)
//	app.Manage(store) // Check pings the server and reads its eviction policy before the app serves
//	pay := idempotency.New(idempotency.Options{Required: true, Store: store})
package idempotency

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/modules/redis/internal/goredis"
	"github.com/redis/go-redis/v9"
)

// DefaultPrefix is the key prefix used when Options.Prefix is empty. An entry's key is the prefix, a
// colon and the base64url of a SHA-256.
const DefaultPrefix = "bites:idempotency"

// grace is how much longer than the entry a key's TTL in Redis is, so that Redis never frees a live
// entry when the clock of the instance that wrote it is behind the server's by less than this.
const grace = time.Minute

// maxExact is the largest integer a Lua number (a double) holds exactly. Times are microseconds so
// a Unix time (about 1.7e15) is exact in it.
const maxExact = 1 << 53

var _ idempotency.Store = (*Store)(nil)

// Options are the settings of NewWith. The zero Options is New's: the default prefix and logger.
type Options struct {
	// Prefix is what every key of this Store starts with, before a colon. Empty means
	// "bites:idempotency". Applications that share a Redis and must not share keys use different
	// prefixes.
	Prefix string
	// Log receives what Check finds about the server's eviction policy. Nil means slog.Default().
	Log *slog.Logger
}

// Store implements idempotency.Store over Redis or Valkey. Make one with New; the zero value is not
// usable. It is safe for concurrent use, and any number of instances may share a Redis. It is a
// Component with one facet, Check: given to app.Manage it pings the server at start, so a wrong
// address stops the app before it serves instead of failing the first request that carries a key.
// It has no table to make and nothing to sweep, since Redis ends a key by itself.
type Store struct {
	client redis.UniversalClient
	opt    Options
}

// New returns a Store on client with the default prefix; it connects nothing and creates nothing.
// client is the application's: any redis.UniversalClient, a *redis.Client for one server (Redis or
// Valkey), a Sentinel client from redis.NewFailoverClient, a *redis.ClusterClient or a *redis.Ring.
// The Store never closes it. New panics, naming the line that called it, when client is nil.
func New(client redis.UniversalClient) *Store { return newStore("New", client, Options{}) }

// NewWith is New with the settings of o. It panics, naming the line that called it, when client is
// nil.
func NewWith(client redis.UniversalClient, o Options) *Store { return newStore("NewWith", client, o) }

func newStore(fn string, client redis.UniversalClient, o Options) *Store {
	_, file, line, _ := runtime.Caller(2)
	if client == nil || nilPointer(client) {
		panic(fmt.Sprintf("redis/idempotency.%s: client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: \"localhost:6379\", ContextTimeoutEnabled: true})\n\tregistered at %s:%d", fn, filepath.Base(file), line))
	}
	if o.Prefix == "" {
		o.Prefix = DefaultPrefix
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Store{client: client, opt: o}
}

// ComponentName is what the log and the errors of a failed start call the Store by:
// "redisidempotency/<prefix>" ("redisidempotency/bites:idempotency" by default).
func (s *Store) ComponentName() string { return "redisidempotency/" + s.opt.Prefix }

// Check pings the server and returns its error, naming the Store; the app calls it at start when the
// Store is given to Manage. It loads the Store's three scripts, and a server that refuses them (one
// older than Redis 7.0 or Valkey 7.2, which cannot read their shebang) is an error naming that. It
// then reads the server's maxmemory and maxmemory_policy from INFO
// memory and logs at Warn when the server may evict a key (a maxmemory and a policy other than
// noeviction), since an evicted claim lets a duplicate run beside the request it repeats, or when
// INFO cannot be read and the policy is unknown. It also logs at Warn when the client has
// ContextTimeoutEnabled off, since a context's deadline then does not end a call. No Warn stops the
// start. On a *redis.ClusterClient it loads the scripts and reads the policy on every master, each
// with a memory and a policy of its own, and a Warn names the master.
func (s *Store) Check(ctx context.Context) error {
	if err := s.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis/idempotency: Redis does not answer PING: %w: check the address and the credentials of the client given to redis/idempotency.New", err)
	}
	if honoured, known := goredis.Deadlines(s.client); known && !honoured {
		s.opt.Log.Warn("redis/idempotency: "+goredis.DeadlineWarning, "store", s.ComponentName())
	}
	cluster, ok := s.client.(*redis.ClusterClient)
	if !ok {
		return s.checkServer(ctx, s.client)
	}
	// Each master has keys, scripts and a memory policy of its own. ForEachMaster asks them at once.
	var mu sync.Mutex
	var failed error
	err := cluster.ForEachMaster(ctx, func(ctx context.Context, c *redis.Client) error {
		if err := s.checkServer(ctx, c, "server", c.Options().Addr); err != nil {
			mu.Lock()
			failed = err
			mu.Unlock()
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("redis/idempotency: could not list the masters of the cluster: %w: check the addresses and the credentials of the client given to redis/idempotency.New", err)
	}
	return failed
}

// checkServer loads the three scripts on the server c asks and warns, with attrs beside the
// Store's name, when that server may evict a key.
func (s *Store) checkServer(ctx context.Context, c redis.UniversalClient, attrs ...any) error {
	for _, sc := range []*redis.Script{claimScript, completeScript, releaseScript} {
		if err := sc.Load(ctx, c).Err(); err != nil {
			return fmt.Errorf("redis/idempotency: the server refused to load the store's Lua scripts: %w: they declare flags with a shebang, which needs Redis 7.0 or Valkey 7.2 or later, so upgrade the server or use pgidempotency", err)
		}
	}
	attrs = append([]any{"store", s.ComponentName()}, attrs...)
	info, err := c.Info(ctx, "memory").Result()
	if err != nil {
		s.opt.Log.Warn("redis/idempotency: could not read the server's eviction policy from INFO memory; if the server has a maxmemory and a policy other than noeviction it may drop a claim while its request runs, and a request sent again then runs beside it: set maxmemory-policy noeviction", append(attrs, "error", err)...)
		return nil
	}
	if limit, policy, evicts := memoryPolicy(info); evicts {
		s.opt.Log.Warn("redis/idempotency: the server may evict keys under memory pressure, and every key of this store has a TTL, so a claim may be dropped while its request runs and a request sent again then runs beside it: set maxmemory-policy noeviction, or give this store a Redis of its own that has it", append(attrs, "maxmemory", limit, "maxmemory_policy", policy)...)
	}
	return nil
}

// memoryPolicy reads maxmemory and maxmemory_policy from the text of INFO memory, and evicts is
// whether the server may drop a key under memory pressure: it has a maxmemory and a policy other
// than noeviction (every key of this store has a TTL, so a volatile policy drops them too).
func memoryPolicy(info string) (limit, policy string, evicts bool) {
	sc := bufio.NewScanner(strings.NewReader(info))
	for sc.Scan() {
		name, value, ok := strings.Cut(strings.TrimSpace(sc.Text()), ":")
		switch {
		case !ok:
		case name == "maxmemory":
			limit = value
		case name == "maxmemory_policy":
			policy = value
		}
	}
	return limit, policy, limit != "" && limit != "0" && policy != "noeviction"
}

// nilPointer reports whether v is a nil pointer held in an interface, which is not == nil.
func nilPointer(v any) bool {
	r := reflect.ValueOf(v)
	return r.Kind() == reflect.Pointer && r.IsNil()
}

// The fields of an entry's hash: s is "c" for a claim and "d" for an answer, e its end in
// microseconds on the app's clock, f the fingerprint, t the claim's token and a the answer.
//
// Each script starts with a shebang (Redis 7.0 and Valkey 7.2 or later), so the server applies its
// memory rule per script: claim has no flag and is refused when the server is over its maxmemory,
// which is ErrStoreFull, a 503 that runs nothing; complete and release have allow-oom, so the answer
// of work that was done is kept and a claim is freed even then. A script with no shebang would be
// let write past maxmemory, which a probe of Redis 7 with noeviction showed (ADR 0118).
var (
	// claim: ARGV 1 now, 2 the claim's end, 3 fingerprint, 4 token, 5 the key's TTL in
	// milliseconds. It answers {"claimed"}, {"running", fingerprint} or {"done", fingerprint,
	// answer}, every element a string, so a missing field never cuts the reply short. A live claim
	// that holds the caller's token is "claimed" again: go-redis sends a script a second time when
	// the reply of the first is lost.
	claimScript = redis.NewScript(`#!lua
local r = redis.call('HMGET', KEYS[1], 'e', 's', 'f', 'a', 't')
local e = tonumber(r[1])
if e and e > tonumber(ARGV[1]) then
	if r[2] == 'c' then
		if r[5] == ARGV[4] then return {'claimed'} end
		return {'running', r[3] or ''}
	end
	return {'done', r[3] or '', r[4] or ''}
end
redis.call('DEL', KEYS[1])
redis.call('HSET', KEYS[1], 's', 'c', 'e', ARGV[2], 'f', ARGV[3], 't', ARGV[4])
redis.call('PEXPIRE', KEYS[1], ARGV[5])
return {'claimed'}`)
	// complete: ARGV 1 the answer's end, 2 fingerprint, 3 answer, 4 the key's TTL in
	// milliseconds. Whatever the key held, a claim of another token included, is replaced.
	completeScript = redis.NewScript(`#!lua flags=allow-oom
redis.call('DEL', KEYS[1])
redis.call('HSET', KEYS[1], 's', 'd', 'e', ARGV[1], 'f', ARGV[2], 'a', ARGV[3])
redis.call('PEXPIRE', KEYS[1], ARGV[4])
return 1`)
	// release: ARGV 1 token. Only a claim holding the token is removed; an answer has none.
	releaseScript = redis.NewScript(`#!lua flags=allow-oom
local r = redis.call('HMGET', KEYS[1], 's', 't')
if r[1] == 'c' and r[2] == ARGV[1] then
	redis.call('DEL', KEYS[1])
	return 1
end
return 0`)
)

// key is the Redis key of an entry: the store's key is hashed, so a key has a fixed length whatever
// it is.
func (s *Store) key(k string) string {
	h := sha256.Sum256([]byte(k))
	return s.opt.Prefix + ":" + base64.RawURLEncoding.EncodeToString(h[:])
}

// when returns bites.Now(ctx) and d after it in microseconds, and the key's TTL in whole
// milliseconds, d and the grace rounded up; it refuses a d that is not positive.
func when(ctx context.Context, d time.Duration, what string) (now, end, ms int64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, 0, err
	}
	if d <= 0 {
		return 0, 0, 0, fmt.Errorf("redis/idempotency: %s is %v: an entry must live a positive time", what, d)
	}
	t := bites.Now(ctx)
	now, end = t.UnixMicro(), t.Add(d).UnixMicro()
	if now < 0 || end > maxExact {
		return 0, 0, 0, fmt.Errorf("redis/idempotency: the time %v is outside the years 1970 to 2255 that a Lua number holds exactly in microseconds", t.Add(d))
	}
	return now, end, (d + grace + time.Millisecond - 1).Milliseconds(), nil
}

// full makes the refusal of a server out of memory under noeviction ("OOM command not allowed")
// match idempotency.ErrStoreFull, which the middleware answers 503 with Retry-After. A server that
// refuses a command inside a script wraps the text ("ERR Error running script ...: OOM command not
// allowed ..."), so it is looked for anywhere in the message.
func full(err error) error {
	if strings.Contains(err.Error(), "OOM ") {
		return fmt.Errorf("%w: %w", idempotency.ErrStoreFull, err)
	}
	return err
}

// Claim records a claim of c.Key for c.Token until c.InFlight from bites.Now(ctx), when the key holds
// no live entry, and otherwise returns what holds it (see idempotency.Store.Claim): one script. A
// server out of memory is an error that matches idempotency.ErrStoreFull.
func (s *Store) Claim(ctx context.Context, c idempotency.Claim) (idempotency.Entry, error) {
	now, end, ms, err := when(ctx, c.InFlight, "InFlight")
	if err != nil {
		return idempotency.Entry{}, err
	}
	r, err := claimScript.Run(ctx, s.client, []string{s.key(c.Key)}, now, end, c.Fingerprint, c.Token[:], ms).StringSlice()
	if err != nil {
		return idempotency.Entry{}, fmt.Errorf("redis/idempotency: claim: %w", full(err))
	}
	switch {
	case len(r) == 1 && r[0] == "claimed":
		return idempotency.Entry{State: idempotency.Claimed}, nil
	case len(r) == 2 && r[0] == "running":
		return idempotency.Entry{State: idempotency.Running, Fingerprint: r[1]}, nil
	case len(r) == 3 && r[0] == "done":
		a, err := decode([]byte(r[2]))
		if err != nil {
			return idempotency.Entry{}, fmt.Errorf("redis/idempotency: claim: the answer kept under %s %v: it was not written by this store", s.key(c.Key), err)
		}
		return idempotency.Entry{State: idempotency.Done, Fingerprint: r[1], Answer: a}, nil
	}
	return idempotency.Entry{}, fmt.Errorf("redis/idempotency: claim: the script answered %q, which is none of claimed, running or done", r)
}

// Complete keeps c.Answer for c.Key until c.TTL from bites.Now(ctx), replacing whatever the key
// holds, a claim of another request included: one script.
func (s *Store) Complete(ctx context.Context, c idempotency.Completion) error {
	_, end, ms, err := when(ctx, c.TTL, "TTL")
	if err != nil {
		return err
	}
	if err := completeScript.Run(ctx, s.client, []string{s.key(c.Key)}, end, c.Fingerprint, encode(c.Answer), ms).Err(); err != nil {
		return fmt.Errorf("redis/idempotency: complete: %w", err)
	}
	return nil
}

// Release removes the claim of key when it holds token, and nothing else: one script.
func (s *Store) Release(ctx context.Context, key string, token idempotency.Token) error {
	if err := releaseScript.Run(ctx, s.client, []string{s.key(key)}, token[:]).Err(); err != nil {
		return fmt.Errorf("redis/idempotency: release: %w", err)
	}
	return nil
}

// The answer is kept as one string: a version byte (1), a flags byte (1 when TooLarge, 2 when
// Headers is not nil, 4 when Body is not nil), the status as a uvarint, the Content-Type, the
// number of headers as a uvarint, each header's name and value, and the body, each string a uvarint
// length and its bytes. Nil and empty slices are told apart, so an answer comes back field for field.
const (
	version      = 1
	flagTooLarge = 1
	flagHeaders  = 2
	flagBody     = 4
)

func encode(a idempotency.Answer) []byte {
	n := 2 + 3*binary.MaxVarintLen64 + len(a.ContentType) + len(a.Body)
	for _, h := range a.Headers {
		n += 2*binary.MaxVarintLen64 + len(h.Name) + len(h.Value)
	}
	b := make([]byte, 0, n)
	var flags byte
	if a.TooLarge {
		flags |= flagTooLarge
	}
	if a.Headers != nil {
		flags |= flagHeaders
	}
	if a.Body != nil {
		flags |= flagBody
	}
	b = append(b, version, flags)
	b = binary.AppendUvarint(b, uint64(a.Status))
	b = appendString(b, a.ContentType)
	b = binary.AppendUvarint(b, uint64(len(a.Headers)))
	for _, h := range a.Headers {
		b = appendString(b, h.Name)
		b = appendString(b, h.Value)
	}
	b = binary.AppendUvarint(b, uint64(len(a.Body)))
	return append(b, a.Body...)
}

func appendString(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

var errShort = errors.New("ends before its last field")

func decode(b []byte) (idempotency.Answer, error) {
	var a idempotency.Answer
	if len(b) < 2 || b[0] != version {
		return a, errors.New("does not start with the version byte 1")
	}
	flags := b[1]
	b = b[2:]
	uv := func() (uint64, error) {
		v, n := binary.Uvarint(b)
		if n <= 0 {
			return 0, errShort
		}
		b = b[n:]
		return v, nil
	}
	bytesOf := func() ([]byte, error) {
		n, err := uv()
		if err != nil || n > uint64(len(b)) {
			return nil, errShort
		}
		v := b[:n:n]
		b = b[n:]
		return v, nil
	}
	status, err := uv()
	if err != nil || status > 999 {
		return a, errors.New("has no status from 0 to 999")
	}
	a.Status = int(status)
	ct, err := bytesOf()
	if err != nil {
		return a, err
	}
	a.ContentType = string(ct)
	count, err := uv()
	if err != nil || count > uint64(len(b)) {
		return a, errShort
	}
	if flags&flagHeaders != 0 {
		a.Headers = make([]idempotency.Header, count)
		for i := range a.Headers {
			name, err := bytesOf()
			if err != nil {
				return a, err
			}
			value, err := bytesOf()
			if err != nil {
				return a, err
			}
			a.Headers[i] = idempotency.Header{Name: string(name), Value: string(value)}
		}
	}
	body, err := bytesOf()
	if err != nil {
		return a, err
	}
	if len(b) != 0 {
		return a, errors.New("has " + strconv.Itoa(len(b)) + " bytes after its body")
	}
	if flags&flagBody != 0 {
		a.Body = body
	}
	a.TooLarge = flags&flagTooLarge != 0
	return a, nil
}
