package jwt

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/httpclient"
)

// JWKSOptions configures JWKS. The zero value is usable.
type JWKSOptions struct {
	// Client fetches the document: an *http.Client, or the httpclient module's *Client, which adds
	// retries of what is safe, a response cap and the trace of the request. Nil is an *http.Client
	// with a 10 second timeout that follows at most 5 redirects, to https only; an http url (the
	// loopback, for tests) may also be redirected to http on the loopback. A client given has the
	// same responsibility: one that follows a redirect to http would fetch keys in the clear.
	// Whatever the client, each fetch's request carries a deadline of 10 seconds.
	Client httpclient.Doer
	// MinRefresh is the shortest time between two fetches. 1 minute when zero. A kid the set does
	// not hold causes a fetch only when the last fetch is older than this.
	MinRefresh time.Duration
	// MaxAge is how long a fetched set is used before the next lookup fetches it again. 1 hour when
	// zero.
	MaxAge time.Duration
	// MaxSize is the largest document read, in bytes. 1 MiB when zero.
	MaxSize int64
	// Clock is the app's clock. The real clock when nil.
	Clock bites.Clock
}

type jwks struct {
	url        string
	client     httpclient.Doer
	minRefresh time.Duration
	maxAge     time.Duration
	maxSize    int64
	now        func() time.Time

	// fetching holds one value while a fetch runs, a background refresh's too: one fetch at a time,
	// and a lookup can stop waiting for it when its context ends.
	fetching chan struct{}

	mu        sync.RWMutex
	haveSet   bool
	keys      []Key
	byID      map[string]Key
	fetchedAt time.Time
	attempt   time.Time
	attempted bool
	lastErr   error
	warned    [sha256.Size]byte // of the skipped keys last logged; zero when none were skipped
}

// JWKS returns a KeySource that fetches a JSON Web Key Set (RFC 7517) from url. The first lookup
// fetches; lookups are safe for concurrent use and one fetch serves all that wait for it. A set
// older than MaxAge that holds the kid is used at once and refreshed once in the background, but
// not within MinRefresh of the last attempt (a failure is logged at Warn and the old set stays),
// so no lookup waits for the endpoint. A kid the cached set does not hold causes a fetch only
// when the last attempt ended more than MinRefresh ago, so a client sending random kids causes at most one fetch per MinRefresh. A
// lookup waiting for another's fetch gives up when its context ends, with an error that wraps
// ctx.Err(); a fetch itself does not take the request's cancellation and is given 10 seconds.
// A failed fetch keeps the old set. A lookup whose own fetch failed, or that follows a failed first
// fetch within MinRefresh, returns that fetch's error, which is not an invalid credential.
//
// RSA keys of 2048 bits or more and EC P-256 keys are read; a key with use other than "sig", an
// alg that does not fit its type, a symmetric key or another type is skipped. The keys skipped of a
// set that has others are logged at Warn, once for each set of skipped keys. A document with no
// usable key, an empty one included, is a failed fetch: its error names what was skipped, the old
// set stays and, with none cached, the lookup is a 500. A key without kid is kept under "" and is
// used for a token without kid only when it is the set's only key. Of two keys with one kid the
// first is kept.
//
// JWKS panics, naming the file and line of the call, for a url that is not https (http is allowed
// for localhost, 127.0.0.1 and ::1, for tests) and for a negative option.
func JWKS(rawURL string, o JWKSOptions) KeySource {
	where := caller()
	u, err := url.Parse(rawURL)
	switch {
	case err != nil || u.Host == "":
		fail("JWKS", where, "the url %q is not a URL", rawURL)
	case secureURL(u):
	default:
		fail("JWKS", where, "the url %q must be https (http only for localhost)", rawURL)
	}
	if o.MinRefresh < 0 || o.MaxAge < 0 || o.MaxSize < 0 {
		fail("JWKS", where, "an option is negative")
	}
	j := &jwks{fetching: make(chan struct{}, 1), url: rawURL, client: o.Client, minRefresh: o.MinRefresh, maxAge: o.MaxAge, maxSize: o.MaxSize, now: time.Now}
	if j.client == nil {
		j.client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 5 { // via holds the first request too
				return fmt.Errorf("jwt: the key set endpoint redirected more than 5 times")
			}
			wasHTTPS := slices.ContainsFunc(via, func(p *http.Request) bool { return p.URL.Scheme == "https" })
			if !secureURL(r.URL) || wasHTTPS && r.URL.Scheme != "https" {
				return fmt.Errorf("jwt: the key set endpoint redirected to %s, which is not https", r.URL.Redacted())
			}
			return nil
		}}
	}
	if j.minRefresh == 0 {
		j.minRefresh = time.Minute
	}
	if j.maxAge == 0 {
		j.maxAge = time.Hour
	}
	if j.maxSize == 0 {
		j.maxSize = 1 << 20
	}
	if o.Clock != nil {
		j.now = o.Clock.Now
	}
	return j
}

// secureURL reports whether u may serve a key set: https, or http on the loopback for a test.
func secureURL(u *url.URL) bool {
	h := u.Hostname()
	return u.Scheme == "https" || u.Scheme == "http" && (h == "localhost" || h == "127.0.0.1" || h == "::1")
}

func pick(keys []Key, byID map[string]Key, kid string) (Key, bool) {
	if kid == "" {
		if len(keys) == 1 && keys[0].id == "" {
			return keys[0], true
		}
		return Key{}, false
	}
	k, ok := byID[kid]
	return k, ok
}

func (j *jwks) Key(ctx context.Context, kid string) (Key, error) {
	now := j.now()
	j.mu.RLock()
	k, ok := pick(j.keys, j.byID, kid)
	fresh := j.haveSet && now.Sub(j.fetchedAt) < j.maxAge
	canFetch := !j.attempted || now.Sub(j.attempt) >= j.minRefresh
	j.mu.RUnlock()
	if ok && fresh {
		return k, nil
	}
	if ok {
		// The set is stale but holds the kid: answer with it now and refresh once in the
		// background, so no lookup waits for the endpoint.
		if canFetch {
			j.refreshInBackground(ctx)
		}
		return k, nil
	}

	select {
	case j.fetching <- struct{}{}: // free: a context already ended still fetches, for the others
	default:
		select {
		case j.fetching <- struct{}{}:
		case <-ctx.Done():
			return Key{}, fmt.Errorf("jwt: gave up waiting for the key set another lookup is fetching: %w", ctx.Err())
		}
	}
	defer func() { <-j.fetching }()
	now = j.now()
	j.mu.RLock()
	k, ok = pick(j.keys, j.byID, kid)
	haveSet := j.haveSet
	fresh = haveSet && now.Sub(j.fetchedAt) < j.maxAge
	canFetch = !j.attempted || now.Sub(j.attempt) >= j.minRefresh
	lastErr := j.lastErr
	j.mu.RUnlock()
	if ok && fresh {
		return k, nil
	}
	if !canFetch {
		switch {
		case ok:
			return k, nil
		case haveSet:
			return Key{}, ErrUnknownKey
		default:
			return Key{}, lastErr
		}
	}

	if err := j.fetchAndStore(ctx, now, bites.Logger(ctx)); err != nil {
		if ok {
			return k, nil
		}
		return Key{}, err
	}
	j.mu.RLock()
	k, ok = pick(j.keys, j.byID, kid)
	j.mu.RUnlock()
	if !ok {
		return Key{}, ErrUnknownKey
	}
	return k, nil
}

// refreshTimeout bounds every fetch, whatever the client's own timeout is.
const refreshTimeout = 10 * time.Second

// refreshInBackground fetches the set once, on a goroutine of its own, unless a fetch is already
// running or one has ended since the caller read the state. A failure keeps the old set, is
// remembered as the last error and is logged at Warn with the logger of the request that started
// it.
func (j *jwks) refreshInBackground(ctx context.Context) {
	select {
	case j.fetching <- struct{}{}:
	default:
		return
	}
	// The caller read the state before it had fetching, so a fetch may have ended in between:
	// another one now would be inside MinRefresh of it.
	now := j.now()
	j.mu.RLock()
	due := now.Sub(j.fetchedAt) >= j.maxAge && (!j.attempted || now.Sub(j.attempt) >= j.minRefresh)
	j.mu.RUnlock()
	if !due {
		<-j.fetching
		return
	}
	log := bites.Logger(ctx)
	bg := context.WithoutCancel(ctx)
	go func() {
		defer func() { <-j.fetching }()
		if err := j.fetchAndStore(bg, now, log); err != nil {
			log.Warn("jwt: refreshing the key set failed, the cached set is still used", "url", j.url, "error", err)
		}
	}()
}

// fetchAndStore fetches the set and replaces the cached one; the caller holds fetching. A failed
// fetch keeps the old set and is remembered in lastErr. The set's age is counted from now, when the
// fetch began, and MinRefresh from its end, so a slow endpoint does not use up the wait. The keys a
// set skips are logged with log when they differ from the last set's.
func (j *jwks) fetchAndStore(ctx context.Context, now time.Time, log *slog.Logger) error {
	keys, skipped, err := j.fetch(ctx)
	var sum [sha256.Size]byte
	if err == nil && len(skipped) > 0 {
		sum = sha256.Sum256([]byte(strings.Join(skipped, "\n")))
	}
	j.mu.Lock()
	tell := err == nil && sum != j.warned && len(skipped) > 0
	if err == nil {
		j.warned = sum
	}
	defer func() {
		j.mu.Unlock()
		if tell {
			log.Warn("jwt: some keys of the key set are skipped, so a token naming one is a 401; this package reads RS256 and ES256", "url", j.url, "skipped", listKeys(skipped))
		}
	}()
	j.attempted, j.attempt = true, j.now()
	if err != nil {
		j.lastErr = err
		return err
	}
	j.lastErr = nil
	j.haveSet, j.fetchedAt = true, now
	j.keys = keys
	j.byID = make(map[string]Key, len(keys))
	for _, nk := range keys {
		if _, dup := j.byID[nk.id]; !dup {
			j.byID[nk.id] = nk
		}
	}
	return nil
}

// fetch returns the keys of the document it could use and, for each it could not, what it is. A
// document with no usable key is an error.
func (j *jwks) fetch(ctx context.Context) (keys []Key, skipped []string, err error) {
	// The fetch serves every request waiting for the set, so the one that started it leaving must
	// not cancel it: a client that disconnects at once would otherwise fail the fetch and leave
	// every lookup without keys until MinRefresh has passed. refreshTimeout bounds it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, j.url, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("jwt: fetching the key set failed: %w", err)
	}
	req.Header.Set("Accept", "application/jwk-set+json, application/json")
	resp, err := j.client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("jwt: fetching the key set failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("jwt: the key set endpoint answered %d", resp.StatusCode)
	}
	// One byte more than maxSize tells a document that is exactly maxSize from one over it. A
	// maxSize of math.MaxInt64 has no byte more: the sum would be negative and read nothing.
	allow := j.maxSize
	if allow < math.MaxInt64 {
		allow++
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, allow))
	if err != nil {
		return nil, nil, fmt.Errorf("jwt: reading the key set failed: %w", err)
	}
	if int64(len(body)) > j.maxSize {
		return nil, nil, fmt.Errorf("jwt: the key set is larger than %d bytes", j.maxSize)
	}
	var doc struct {
		Keys *[]jwk `json:"keys"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || doc.Keys == nil {
		return nil, nil, fmt.Errorf("jwt: the key set is not a JSON object with a keys array")
	}
	for _, jk := range *doc.Keys {
		if k, ok := jk.key(); ok {
			keys = append(keys, k)
		} else {
			skipped = append(skipped, jk.describe())
		}
	}
	if len(keys) == 0 {
		if len(skipped) == 0 {
			return nil, nil, fmt.Errorf("jwt: the key set has no usable key, 0 keys, none usable: this package reads RS256 and ES256")
		}
		return nil, nil, fmt.Errorf("jwt: the key set has no usable key, %d keys, none usable: %s; this package reads RS256 and ES256", len(skipped), listKeys(skipped))
	}
	return keys, skipped, nil
}

// listKeys is the first keys of skipped as one string, and how many more there are.
func listKeys(skipped []string) string {
	const most = 5
	if len(skipped) <= most {
		return strings.Join(skipped, ", ")
	}
	return strings.Join(skipped[:most], ", ") + fmt.Sprintf(" and %d more", len(skipped)-most)
}

type jwk struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func (k jwk) key() (Key, bool) {
	if k.Use != "" && k.Use != "sig" {
		return Key{}, false
	}
	switch k.Kty {
	case "RSA":
		if k.Alg != "" && k.Alg != "RS256" {
			return Key{}, false
		}
		n, err1 := b64.DecodeString(k.N)
		e, err2 := b64.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(n) == 0 || len(e) == 0 || len(e) > 4 {
			return Key{}, false
		}
		N := new(big.Int).SetBytes(n)
		E := new(big.Int).SetBytes(e)
		if N.BitLen() < 2048 || !E.IsInt64() || !validExponent(E.Int64()) {
			return Key{}, false
		}
		return Key{id: k.Kid, alg: "RS256", rsa: &rsa.PublicKey{N: N, E: int(E.Int64())}}, true
	case "EC":
		if k.Crv != "P-256" || k.Alg != "" && k.Alg != "ES256" {
			return Key{}, false
		}
		x, err1 := b64.DecodeString(k.X)
		y, err2 := b64.DecodeString(k.Y)
		if err1 != nil || err2 != nil || len(x) != 32 || len(y) != 32 {
			return Key{}, false
		}
		pt := append(append([]byte{4}, x...), y...)
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pt)
		if err != nil {
			return Key{}, false
		}
		return Key{id: k.Kid, alg: "ES256", ec: pub}, true
	}
	return Key{}, false
}

// describe says which key k is and why key did not read it, for an error and a log line.
func (k jwk) describe() string {
	kid := k.Kid
	if len(kid) > 64 {
		kid = kid[:64]
	}
	what := func() string {
		if k.Use != "" && k.Use != "sig" {
			return fmt.Sprintf("has use %q", clip(k.Use))
		}
		switch {
		case k.Kty == "RSA" && k.Alg != "" && k.Alg != "RS256":
			return "is RSA/" + clip(k.Alg)
		case k.Kty == "EC" && k.Crv != "P-256":
			return "is EC/" + clip(k.Crv)
		case k.Kty == "EC" && k.Alg != "" && k.Alg != "ES256":
			return "is EC/" + clip(k.Alg)
		case k.Kty == "RSA":
			return "is an RSA key under 2048 bits or one that cannot be read"
		case k.Kty == "EC":
			return "is an EC key that cannot be read"
		}
		alg := k.Alg
		if alg == "" {
			alg = k.Crv
		}
		return "is " + clip(k.Kty) + "/" + clip(alg)
	}
	return fmt.Sprintf("kid %q %s", kid, what())
}

// clip is s cut to what a message has room for, with nothing but printable ASCII.
func clip(s string) string {
	if len(s) > 16 {
		s = s[:16]
	}
	return strings.Map(func(r rune) rune {
		if r <= ' ' || r > '~' {
			return '?'
		}
		return r
	}, s)
}
