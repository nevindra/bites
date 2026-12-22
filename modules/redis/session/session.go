// Package session is a session.SessionStore over Redis or Valkey: an application that runs
// Redis keeps its sessions there, and ends every session of a User with Sessions.RevokeOwner,
// without writing a store of its own (ADR 0093, ADR 0056).
//
// The session id is kept only as its SHA-256, so a dump of the keyspace hands out no id that a
// cookie could be forged from. A session is one hash key holding the data, the SHA-256 of its owner, the
// expiry and the generation it was written under, and each owner has a sorted set of its session hashes,
// so ending an owner's sessions reads one set and does not scan the keyspace. Each change to a session
// and its owner's set is one Lua script, which Redis runs without running anything else, so the two never
// disagree for the length of a request. Several instances share one Redis without coordinating. The
// package depends on github.com/redis/go-redis/v9 and works with Valkey as it does with Redis.
//
// An owner also has a revocation generation, a number that DeleteOwner raises before it deletes
// anything, whether or not the owner's set is there. A session written under an older generation is
// revoked from that step on: Load, Renew and Touch refuse it, so a request cannot read it or carry it
// on into a new session while DeleteOwner is still deleting, on any instance, and it stays refused
// when Redis has evicted the set that would have named it. The generation is kept at least 400 days.
//
// A session's key carries a TTL that Redis enforces, so an expired session is deleted by Redis and
// nothing sweeps and nothing migrates. Whether a session has expired is judged on the
// application's clock, bites.Now(ctx), never on Redis's: the expiry is kept in the session and
// compared with the application's now, and the TTL only frees the space.
//
// Set ContextTimeoutEnabled on the client, or go-redis leaves a context's deadline out of its reads
// and writes and a server that stops answering holds a request for the client's ReadTimeout; Check
// says so at Warn. go-redis also sends a script again when its reply is lost: every script of this
// Store then comes to the same state, and only the count DeleteOwner answers can be short.
//
// A Redis short of memory with an eviction policy drops keys. A session it drops is signed out. An
// owner's set it drops loses no revocation, only DeleteOwner's count of the sessions in it. A
// generation it drops signs back in the sessions revoked under it that no set named, so give
// sessions a Redis that does not evict (noeviction), not the one a cache fills.
//
// Every key of a Store starts with "{prefix}", a Redis Cluster hash tag, so one Store lives on one
// shard and its scripts work on a cluster. Give each Store its own Prefix to spread several over a
// cluster.
//
// A Store is also a Component (ADR 0079) with one facet, Check: give it to app.Manage and an
// unreachable Redis stops the start, naming the Store, instead of failing the first request that
// asks for a session. The application owns the client and closes it after the app has stopped.
//
//	client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
//	store := session.New(client)
//	app.Manage(store)
//	carts := session.NewSessions[Login](app, session.SessionOptions{Keys: keys, Store: store})
package session

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/redis/internal/goredis"
	"github.com/nevindra/bites/session"
	"github.com/redis/go-redis/v9"
)

// DefaultPrefix is the prefix used when Options.Prefix is empty. A session's key is
// "{bites:session}:id:" and the base64url of a SHA-256.
const DefaultPrefix = "bites:session"

// batch is how many sessions of an owner one DeleteOwner script ends, so a user with many sessions
// does not hold Redis for one long script.
const batch = 500

// ownerTries is how many times Renew, Touch and Delete read a session's owner and run their script
// before they give up: the script refuses to run when another call changed the owner in between,
// since the owner's keys are keys a script must be given.
const ownerTries = 3

// revokedFor is how long an owner's generation is kept after a DeleteOwner, at the least: the longest
// a browser keeps a cookie. The sessions it revokes may be in no set, so their own time is not known.
const revokedFor = 400 * 24 * time.Hour

// maxExact is the largest integer a Lua number (a double) holds exactly, 2^53. Expiries are Unix
// times in microseconds, which reach it in the year 2255.
const maxExact = 1 << 53

// What renew, touch and remove answer besides 0 (nothing to do) and 1 (done).
const (
	ownerChanged = -1
	badExpiry    = -2
)

var (
	_ session.SessionStore = (*Store)(nil)
)

// Options are the settings of NewWith. The zero Options is New's: the default prefix.
type Options struct {
	// Prefix is what every key of this Store starts with, inside braces so a cluster keeps them on
	// one shard. Empty means "bites:session". It must not contain '{' or '}'. Applications that
	// share a Redis and want separate sessions use different prefixes; two Sessions types over one
	// prefix share owners (ADR 0056).
	Prefix string
}

// Store implements session.SessionStore over Redis or Valkey. Make one with New; the zero value
// is not usable. It is safe for concurrent use, and any number of instances may share a Redis.
type Store struct {
	client redis.UniversalClient
	opt    Options
	tag    string // "{prefix}:"
}

// save writes a session. KEYS: the session, the owner's set and the owner's generation (both the
// session again when the owner is empty). ARGV: the owner's hash (empty for none), expiry in
// microseconds, TTL in milliseconds, data, now in microseconds, the session's hash. A TTL that is not
// positive deletes the session, which is what a Save with an expiry in the past means. The session is
// stamped with the owner's generation now (0 before the owner's first DeleteOwner). The owner's set is
// a sorted set of session hashes scored by their expiry, and it is trimmed of the sessions that have
// expired on every save of that owner. The set and the generation live at least as long as the session,
// so a generation never starts over while a session stamped with an older one is alive. A session that
// changed owner stays in the old owner's set until DeleteOwner or the trim finds it there: DeleteOwner
// ends only the sessions whose own owner is the one it was given.
var save = redis.NewScript(saveScript)

// saveScript is the text of save, which renew runs after its check of the old id.
const saveScript = `
local ttl = tonumber(ARGV[3])
if ttl <= 0 then
	redis.call('DEL', KEYS[1])
	if ARGV[1] ~= '' then
		redis.call('ZREM', KEYS[2], ARGV[6])
	end
	return 0
end
local g = 0
if ARGV[1] ~= '' then
	g = tonumber(redis.call('GET', KEYS[3])) or 0
end
redis.call('HSET', KEYS[1], 'e', ARGV[2], 'o', ARGV[1], 'd', ARGV[4], 'g', g)
redis.call('PEXPIRE', KEYS[1], ttl)
if ARGV[1] ~= '' then
	redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', ARGV[5])
	redis.call('ZADD', KEYS[2], ARGV[2], ARGV[6])
	if redis.call('PTTL', KEYS[2]) < ttl then
		redis.call('PEXPIRE', KEYS[2], ttl)
	end
	local left = redis.call('PTTL', KEYS[3])
	if left ~= -2 and left < ttl then
		redis.call('PEXPIRE', KEYS[3], ttl)
	end
end
return 1
`

// renew is save, run only when the old id still holds a live session that no DeleteOwner has
// revoked. KEYS: as save's, then the old id's session and the generation of the old session's owner
// (the same prefix, so the same shard). ARGV: as save's, then the hash of the owner the caller takes
// the old session to have. It answers 0 and writes nothing when the old session has nothing, has
// expired on ARGV[5] or is of an older generation than its owner's; ownerChanged when the old
// session's owner is not the one given, badExpiry when its expiry is not a number, and save's answer
// otherwise.
var renew = redis.NewScript(`
local old = redis.call('HMGET', KEYS[4], 'e', 'o', 'g')
if not old[1] then
	return 0
end
local oe = tonumber(old[1])
if not oe then
	return -2
end
if oe <= tonumber(ARGV[5]) then
	return 0
end
local oo = old[2] or ''
if oo ~= ARGV[7] then
	return -1
end
if oo ~= '' and (tonumber(old[3]) or 0) < (tonumber(redis.call('GET', KEYS[5])) or 0) then
	return 0
end
` + saveScript)

// touch moves a live session's expiry and keeps its owner, data and generation. KEYS as in save.
// ARGV: the owner's hash the caller read, expiry in microseconds, TTL in milliseconds, now in
// microseconds, the session's hash. It answers 0 when the session has nothing, has expired or is of an
// older generation than its owner's (it writes nothing, so it never creates or revives one),
// ownerChanged when the session's owner is no longer the one the caller read, badExpiry when the
// expiry is not a number, and 1 when it moved the expiry. A TTL that is not positive deletes the
// session and answers 0: nothing is left to slide. It trims the owner's set of the sessions that have
// expired, as save does, so an owner whose sessions only slide does not grow without bound.
var touch = redis.NewScript(`
local cur = redis.call('HMGET', KEYS[1], 'e', 'o', 'g')
if not cur[1] then
	return 0
end
local e = tonumber(cur[1])
if not e then
	return -2
end
if e <= tonumber(ARGV[4]) then
	return 0
end
if (cur[2] or '') ~= ARGV[1] then
	return -1
end
if ARGV[1] ~= '' and (tonumber(cur[3]) or 0) < (tonumber(redis.call('GET', KEYS[3])) or 0) then
	return 0
end
local ttl = tonumber(ARGV[3])
if ttl <= 0 then
	redis.call('DEL', KEYS[1])
	if ARGV[1] ~= '' then
		redis.call('ZREM', KEYS[2], ARGV[5])
	end
	return 0
end
redis.call('HSET', KEYS[1], 'e', ARGV[2])
redis.call('PEXPIRE', KEYS[1], ttl)
if ARGV[1] ~= '' then
	redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', ARGV[4])
	redis.call('ZADD', KEYS[2], ARGV[2], ARGV[5])
	if redis.call('PTTL', KEYS[2]) < ttl then
		redis.call('PEXPIRE', KEYS[2], ttl)
	end
	local left = redis.call('PTTL', KEYS[3])
	if left ~= -2 and left < ttl then
		redis.call('PEXPIRE', KEYS[3], ttl)
	end
end
return 1
`)

// remove deletes a session and takes it out of its owner's set. KEYS: the session, the owner's set
// (the session again when the owner is empty). ARGV: the owner's hash the caller read, the session's
// hash. It answers ownerChanged, deleting nothing, when the session is there with another owner.
var remove = redis.NewScript(`
local o = redis.call('HGET', KEYS[1], 'o')
if o and o ~= ARGV[1] then
	return -1
end
redis.call('DEL', KEYS[1])
if ARGV[1] ~= '' then
	redis.call('ZREM', KEYS[2], ARGV[2])
end
return 1
`)

// revoke is DeleteOwner's first step, the one that revokes: it raises the owner's generation, so from
// here on every session written before it is refused by load, renew and touch. KEYS: the owner's set,
// the owner's generation, the session to keep (the set again when none is kept). ARGV: the owner's
// hash, "1" when a session is kept, the time in microseconds, the milliseconds to keep the generation
// at the least. The generation is raised whether or not the set is there, since Redis may have evicted
// it, and to no less than the time, so one that was itself lost does not start over below a session
// stamped with it. The kept session is stamped with the new generation, unless an earlier revoke that
// did not keep it has not yet deleted it. The generation lives at least as long as the set, and so as
// every session in it. It answers the new generation, and 0 when there is no set to read.
var revoke = redis.NewScript(`
local old = tonumber(redis.call('GET', KEYS[2])) or 0
local gen = math.max(old + 1, tonumber(ARGV[3]))
local ttl = math.max(redis.call('PTTL', KEYS[1]), redis.call('PTTL', KEYS[2]), tonumber(ARGV[4]))
redis.call('SET', KEYS[2], gen, 'PX', ttl)
if ARGV[2] == '1' then
	local kept = redis.call('HMGET', KEYS[3], 'o', 'g')
	if kept[1] == ARGV[1] and (tonumber(kept[2]) or 0) >= old then
		redis.call('HSET', KEYS[3], 'g', gen)
	end
end
if redis.call('EXISTS', KEYS[1]) == 0 then
	return 0
end
return gen
`)

// load answers a session's expiry and data, and nothing when there is none or it is of an older
// generation than its owner's. KEYS: the session. ARGV: what an owner's generation key starts with.
// The generation's key is made from the owner the session names, so it cannot be declared in KEYS; it
// carries the Store's hash tag, as the session does, so it is in the same slot of a cluster.
var load = redis.NewScript(`
local s = redis.call('HMGET', KEYS[1], 'e', 'd', 'o', 'g')
if not s[1] then
	return false
end
if s[3] and s[3] ~= '' and (tonumber(s[4]) or 0) < (tonumber(redis.call('GET', ARGV[1] .. s[3])) or 0) then
	return false
end
return {s[1], s[2]}
`)

// deleteOwner ends the revoked sessions of an owner among a batch of its set's members. KEYS: the
// owner's set, the owner's generation, then the session keys of the members. ARGV: the owner's hash,
// the key to keep (empty keeps none), the generation revoke answered, then the members' hashes in the
// order of the keys. A session written since that revoke is left, and stays in the set. One stamped
// with a generation above the owner's present one (the counter was lost, to an eviction) is ended with
// the older ones. A member whose own owner is another, or that is gone, is stale: it is removed from
// the set and not counted. It answers how many sessions it deleted.
var deleteOwner = redis.NewScript(`
local gen = tonumber(ARGV[3])
local now = tonumber(redis.call('GET', KEYS[2])) or 0
local n = 0
for i = 3, #KEYS do
	if KEYS[i] ~= ARGV[2] then
		local s = redis.call('HMGET', KEYS[i], 'o', 'g')
		if s[1] ~= ARGV[1] then
			redis.call('ZREM', KEYS[1], ARGV[i + 1])
		else
			local g = tonumber(s[2]) or 0
			if g < gen or g > now then
				redis.call('DEL', KEYS[i])
				redis.call('ZREM', KEYS[1], ARGV[i + 1])
				n = n + 1
			end
		end
	end
end
return n
`)

// New returns a Store on client with the default prefix; it connects nothing and creates nothing.
// client is the application's: any redis.UniversalClient, a *redis.Client for one server (Redis or
// Valkey), a Sentinel client from redis.NewFailoverClient, a *redis.ClusterClient or a
// *redis.Ring. The Store never closes it. New panics, naming the line that called it, when client
// is nil, a nil pointer of a client type included.
func New(client redis.UniversalClient) *Store { return newStore("New", client, Options{}) }

// NewWith is New with the settings of o. It panics, naming the line that called it, when client is
// nil or Prefix contains a brace.
func NewWith(client redis.UniversalClient, o Options) *Store { return newStore("NewWith", client, o) }

func newStore(fn string, client redis.UniversalClient, o Options) *Store {
	_, file, line, _ := runtime.Caller(2)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("redis/session.%s: %s\n\tregistered at %s", fn, fmt.Sprintf(format, args...), where))
	}
	if client == nil || nilPointer(client) {
		fail("client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: \"localhost:6379\", ContextTimeoutEnabled: true})")
	}
	if o.Prefix == "" {
		o.Prefix = DefaultPrefix
	}
	if strings.ContainsAny(o.Prefix, "{}") {
		fail("Prefix %q contains a brace: the Store puts the prefix inside braces, a Redis Cluster hash tag, so give a prefix such as %q without '{' or '}', or leave it empty for %q", o.Prefix, strings.NewReplacer("{", "", "}", "").Replace(o.Prefix), DefaultPrefix)
	}
	return &Store{client: client, opt: o, tag: "{" + o.Prefix + "}:"}
}

// ComponentName is what the log and the errors of a failed start call the Store by:
// "redissession/<prefix>" ("redissession/bites:session" by default).
func (s *Store) ComponentName() string { return "redissession/" + s.opt.Prefix }

// Check pings Redis. It is the Store's check at start, run by app.Manage before the app serves its
// first request: an unreachable server, or a wrong password, stops the start naming the Store, and
// the error says what Redis answered. It logs at Warn when the client has ContextTimeoutEnabled
// off, since a context's deadline then does not end a call.
func (s *Store) Check(ctx context.Context) error {
	if err := s.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis/session: Redis does not answer PING: %w: check the address and the credentials of the client given to redis/session.New", err)
	}
	if honoured, known := goredis.Deadlines(s.client); known && !honoured {
		bites.Logger(ctx).Warn("redis/session: "+goredis.DeadlineWarning, "store", s.ComponentName())
	}
	return nil
}

// hash is what an id or an owner is stored as: the id is never written to Redis.
func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// nilPointer reports whether v is a nil pointer held in an interface, which is not == nil.
func nilPointer(v any) bool {
	r := reflect.ValueOf(v)
	return r.Kind() == reflect.Pointer && r.IsNil()
}

// idKey takes the hash of an id; ownerKey and revKey that of an owner.
func (s *Store) idKey(h string) string    { return s.tag + "id:" + h }
func (s *Store) ownerKey(h string) string { return s.tag + "owner:" + h }
func (s *Store) revKey(h string) string   { return s.tag + "rev:" + h }

// ownerKeys are the keys of an owner's set and generation, given the hash of the owner; a script is
// given the session's own key for each when there is no owner, and touches neither.
func (s *Store) ownerKeys(oh, session string) (set, gen string) {
	if oh == "" {
		return session, session
	}
	return s.ownerKey(oh), s.revKey(oh)
}

// checkExpiry refuses an expiry Lua cannot hold exactly.
func checkExpiry(op string, expires time.Time) error {
	if expires.After(time.UnixMicro(maxExact)) {
		return fmt.Errorf("redis/session: %s: the expiry %v is past the year 2255, which is as far as a Lua number holds microseconds exactly: give an earlier one", op, expires)
	}
	return nil
}

// errBadExpiry is what a script's badExpiry says.
func errBadExpiry(op string) error {
	return fmt.Errorf("redis/session: %s: the expiry of the session is not a number: was the key written by another program?", op)
}

// errOwnerMoving is what a call says when the owner of a session changed under every try.
func errOwnerMoving(op string) error {
	return fmt.Errorf("redis/session: %s: the owner of the session changed %d times during the call: is the same id saved by several requests at once?", op, ownerTries)
}

// ownerOf is the hash of the owner of the session under key, "" for none, and whether the key has
// one to read.
func (s *Store) ownerOf(ctx context.Context, key string) (string, bool, error) {
	oh, err := s.client.HGet(ctx, key, "o").Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	return oh, err == nil, err
}

// ttl is the milliseconds from now to expires, rounded up, and 0 when expires is not after now.
func ttl(expires, now time.Time) int64 {
	d := expires.Sub(now)
	if d <= 0 {
		return 0
	}
	return int64((d + time.Millisecond - 1) / time.Millisecond)
}

// Load returns the data saved for id, and false when there is none, it has expired or a DeleteOwner
// of its owner has revoked it. It is one script, so one round trip. Whether a
// session has expired is judged on the application's clock, bites.Now(ctx), which is the same clock
// that computed the expiry and that checks the one sealed in the cookie, and never on Redis's: a
// server whose clock drifts from the application's, or an application on a test clock, does not
// disagree with the cookie. A ctx that carries no app (a test's context.Background) reads time.Now().
func (s *Store) Load(ctx context.Context, id string) ([]byte, bool, error) {
	v, err := load.Run(ctx, s.client, []string{s.idKey(hash(id))}, s.revKey("")).StringSlice()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("redis/session: load: %w", err)
	}
	e, d := v[0], ""
	if len(v) > 1 { // a Lua table ends at the first value that is not there
		d = v[1]
	}
	exp, err := strconv.ParseInt(e, 10, 64)
	if err != nil {
		return nil, false, fmt.Errorf("redis/session: load: the expiry of the session is %q, not a number: was the key written by another program?", e)
	}
	if exp <= bites.Now(ctx).UnixMicro() {
		return nil, false, nil
	}
	return []byte(d), true, nil
}

// Save keeps data for id until expires under owner, replacing what id had, owner included. An
// empty owner is kept as an empty owner: the session is kept and DeleteOwner never finds it. It is
// one script, and the key is given a TTL of expires minus bites.Now(ctx) so Redis deletes the
// session when it ends; an expires that is not after now keeps nothing and deletes what id had. An
// expires past the year 2255 is an error.
func (s *Store) Save(ctx context.Context, id, owner string, data []byte, expires time.Time) error {
	if err := checkExpiry("save", expires); err != nil {
		return err
	}
	now := bites.Now(ctx)
	h, oh := hash(id), ""
	if owner != "" {
		oh = hash(owner)
	}
	key := s.idKey(h)
	set, gen := s.ownerKeys(oh, key)
	err := save.Run(ctx, s.client, []string{key, set, gen},
		oh, expires.UnixMicro(), ttl(expires, now), data, now.UnixMicro(), h).Err()
	if err != nil {
		return fmt.Errorf("redis/session: save: %w", err)
	}
	return nil
}

// Renew keeps data for id until expires under owner, as Save does, only when old holds a
// session that has not expired on bites.Now(ctx) and that no DeleteOwner of its owner has
// revoked, and says whether it did; it leaves old as it was. The check and the write are one script,
// which Redis runs without running another, so the framework's Set from a loaded session needs no
// Load of the old id after the save: a DeleteOwner or Delete of old before it is seen and nothing is
// written, and one after it finds id in the owner's set. It is the one atomic step
// session.SessionStore asks for. It is one round trip when old has the owner given, and two more
// when it has another (a sign-in as someone else), since that owner's generation is a key the script
// must be given.
func (s *Store) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error) {
	if err := checkExpiry("renew", expires); err != nil {
		return false, err
	}
	now := bites.Now(ctx)
	h, oh := hash(id), ""
	if owner != "" {
		oh = hash(owner)
	}
	key, oldKey := s.idKey(h), s.idKey(hash(old))
	set, gen := s.ownerKeys(oh, key)
	was := oh
	for range ownerTries {
		_, oldGen := s.ownerKeys(was, oldKey)
		r, err := renew.Run(ctx, s.client, []string{key, set, gen, oldKey, oldGen},
			oh, expires.UnixMicro(), ttl(expires, now), data, now.UnixMicro(), h, was).Int()
		switch {
		case err != nil:
			return false, fmt.Errorf("redis/session: renew: %w", err)
		case r == badExpiry:
			return false, errBadExpiry("renew")
		case r != ownerChanged:
			return r == 1, nil
		}
		found := false
		if was, found, err = s.ownerOf(ctx, oldKey); err != nil {
			return false, fmt.Errorf("redis/session: renew: %w", err)
		}
		if !found {
			return false, nil
		}
	}
	return false, errOwnerMoving("renew")
}

// Touch moves the expiry of id to expires and changes nothing else, owner and data included, and
// the key's TTL with it. It writes only to a session that is live on bites.Now(ctx) and not revoked
// by DeleteOwner, and never creates one, so a session that was deleted, revoked or has expired stays
// gone and Touch returns false; the framework calls it to slide a session, so a slide that races
// Sessions.RevokeOwner cannot bring the session back. An expires that is not after now deletes the
// session and returns false. It is two round trips, one to read the session's owner and one script
// that moves the expiry only if the owner is still that (and reads again when it is not), since the
// owner's set is a key the script must be given.
func (s *Store) Touch(ctx context.Context, id string, expires time.Time) (bool, error) {
	if err := checkExpiry("touch", expires); err != nil {
		return false, err
	}
	now := bites.Now(ctx)
	h := hash(id)
	key := s.idKey(h)
	for range ownerTries {
		oh, found, err := s.ownerOf(ctx, key)
		if err != nil {
			return false, fmt.Errorf("redis/session: touch: %w", err)
		}
		if !found {
			return false, nil
		}
		set, gen := s.ownerKeys(oh, key)
		r, err := touch.Run(ctx, s.client, []string{key, set, gen}, oh, expires.UnixMicro(), ttl(expires, now), now.UnixMicro(), h).Int()
		switch {
		case err != nil:
			return false, fmt.Errorf("redis/session: touch: %w", err)
		case r == badExpiry:
			return false, errBadExpiry("touch")
		case r != ownerChanged:
			return r == 1, nil
		}
	}
	return false, errOwnerMoving("touch")
}

// Delete forgets id and takes it out of its owner's set. Deleting an id that has nothing is not an
// error. It is two round trips, as Touch is.
func (s *Store) Delete(ctx context.Context, id string) error {
	h := hash(id)
	key := s.idKey(h)
	for range ownerTries {
		oh, _, err := s.ownerOf(ctx, key)
		if err != nil {
			return fmt.Errorf("redis/session: delete: %w", err)
		}
		set, _ := s.ownerKeys(oh, key)
		r, err := remove.Run(ctx, s.client, []string{key, set}, oh, h).Int()
		if err != nil {
			return fmt.Errorf("redis/session: delete: %w", err)
		}
		if r != ownerChanged {
			return nil
		}
	}
	return errOwnerMoving("delete")
}

// DeleteOwner forgets every session of owner but the one whose id is keep, expired sessions that
// Redis has not yet deleted included, and returns how many it deleted. An empty keep keeps none. An
// owner with no session, and the empty owner, which names no one, are (0, nil), the empty owner
// without a call to Redis. Its first script raises the owner's generation, which revokes every
// session saved for the owner before it, on every instance: from then on Load, Renew and Touch refuse
// them. Then it reads the owner's set and deletes them in scripts of 500, so an owner with many
// sessions does not hold Redis for one long script; a session saved for the owner after the first
// script is kept, as ADR 0056 says. An error after that first script leaves revoked sessions in
// Redis until a second call or their expiry deletes them; none of them is loaded.
//
// The count is of the sessions the owner's set names. When Redis has evicted the set it is 0, and
// the sessions are revoked all the same.
func (s *Store) DeleteOwner(ctx context.Context, owner, keep string) (int, error) {
	if owner == "" {
		return 0, nil
	}
	oh := hash(owner)
	set, gen := s.ownerKey(oh), s.revKey(oh)
	keepKey, keepArg, hasKeep := set, "", ""
	if keep != "" {
		keepKey = s.idKey(hash(keep))
		keepArg, hasKeep = keepKey, "1"
	}
	g, err := revoke.Run(ctx, s.client, []string{set, gen, keepKey}, oh, hasKeep, time.Now().UnixMicro(), revokedFor.Milliseconds()).Int64()
	if err != nil {
		return 0, fmt.Errorf("redis/session: delete owner: %w", err)
	}
	if g == 0 {
		return 0, nil
	}
	members, err := s.client.ZRange(ctx, set, 0, -1).Result()
	if err != nil {
		return 0, fmt.Errorf("redis/session: delete owner: %w", err)
	}
	total := 0
	for len(members) > 0 {
		n := min(batch, len(members))
		keys := make([]string, 2, n+2)
		args := make([]any, 3, n+3)
		keys[0], keys[1] = set, gen
		args[0], args[1], args[2] = oh, keepArg, g
		for _, m := range members[:n] {
			keys = append(keys, s.idKey(m))
			args = append(args, m)
		}
		members = members[n:]
		c, err := deleteOwner.Run(ctx, s.client, keys, args...).Int()
		if err != nil {
			return total, fmt.Errorf("redis/session: delete owner: %w", err)
		}
		total += c
	}
	return total, nil
}
