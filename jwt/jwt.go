// Package jwt verifies JSON Web Tokens (RFC 7519) for a Provider of the application's that asks
// for a bites.BearerCredential, with the standard library's crypto.
//
// The key fixes the algorithm. A Key is made for one algorithm (HS256, RS256 or ES256) and that
// algorithm is never taken from the token: a token whose header names another one, "none" included,
// is refused with ErrAlgorithm before its signature is looked at. This is what makes the
// "alg: none" token and the confusion of an RSA public key with an HMAC secret impossible.
//
// Verify checks, in this order: the size of the token, its three base64url parts and its header,
// the key the header's kid names, the algorithm, the signature, and only then the claims. A token
// must carry exp. exp, nbf and iat are compared with the clock given in Config.Clock, widened by
// Config.Leeway (30 seconds when zero). iss is checked when Config.Issuers is set, and aud is always
// checked: Config.Audiences is required, and Config.AnyAudience is the one way to accept a token for
// any audience. The payload is decoded into the type C only after all of that holds.
//
// Names are case-sensitive and unique (RFC 7519 section 4): "EXP" is not exp, and a header or a
// payload that holds one name twice, or a payload that holds two claims whose names differ only in
// case, is malformed. C is decoded with encoding/json/v2, which matches names exactly, so every
// exported field of C, and of the types inside it, names its claim in a json tag: New refuses one
// that does not.
//
// Every failure of the token is one of the Err values below, which answer 401: a Provider that
// returns it unchanged gives the client the challenge with error="invalid_token". A key source
// that could not look (a key set endpoint that is down) is any other error, and the answer is a
// 500 that the framework logs, so an outage never tells every client its token is wrong. The
// framework answers a request that carries no Bearer token itself, before the Provider runs, with
// a 401 that wraps bites.ErrNoCredential; an empty token given to Verify is ErrNoToken, the same
// answer, and no other error of this package wraps it, so a bad token is never passed over as an
// absent one. The 401 says which check failed ("the token has expired", "the signature is not
// valid") and never holds the token, a part of it, or what was expected (the issuer, the
// audience).
//
// JWKS, a KeySource that fetches a JSON Web Key Set, uses net/http and is optional: an app with
// fixed keys never needs it. Its client is an httpclient.Doer, the one interface of the modules
// that make a request (an *http.Client and the httpclient module's *Client both are one); the
// module requires the httpclient module for that type and nothing else besides the core.
//
//	v := jwt.New[Claims](jwt.Config{
//		Keys:     jwt.Keys(jwt.HS256("2026-11", secret)),
//		Issuers:   []string{"https://id.example.com"},
//		Audiences: []string{"api"},
//		Clock:    clock, // the one given to bites.Options.Clock
//	})
//	app.Provide(func(ctx context.Context, tok bites.BearerCredential) (Claims, error) {
//		return v.Verify(ctx, string(tok))
//	})
package jwt

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"math/big"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/nevindra/bites"
)

// tokenError is a failure of the token itself: the Err values below. It is a bites.HasStatus, so a
// Provider that returns it, or an error that wraps it, answers 401 with a message that says what
// was wrong with the token and never holds a part of it.
type tokenError struct{ msg string }

func (e *tokenError) Error() string { return "jwt: " + e.msg }

// HTTPError is the 401 a client reads: the same text, without the package's name.
func (e *tokenError) HTTPError() *bites.StatusError {
	return bites.Unauthorized("%s", e.msg).WithCode("unauthorized")
}

// noToken is ErrNoToken: a 401 that is also an absent credential.
type noToken struct{}

func (noToken) Error() string { return "jwt: there is no token" }

// HTTPError is the 401 a client reads.
func (noToken) HTTPError() *bites.StatusError {
	return bites.Unauthorized("a token is required").WithCode("unauthorized")
}

// Unwrap makes it an absent credential, which AnyOf passes to the next policy and an Opt leaves
// absent.
func (noToken) Unwrap() error { return bites.ErrNoCredential }

// ErrNoToken is what Verify returns for an empty token: a 401 that wraps bites.ErrNoCredential, so
// a Provider that reads its token from somewhere the framework does not parse (a cookie, a query
// parameter) and has none says "absent", and the route's AnyOf tries its next policy. A token that
// is there and not good is one of the Err values below, which wrap nothing of the kind: a bad
// token is the answer at once.
var ErrNoToken error = noToken{}

// The errors Verify returns for a token that is there. Each answers 401 (a bites.HasStatus), and
// none wraps bites.ErrNoCredential.
var (
	// ErrMalformed is a token that is not three base64url parts, has bad JSON or one name twice in an
	// object, has two claims whose names differ only in case, a registered claim of the wrong type,
	// is over MaxSize, has a crit header, padding or bytes outside the base64url alphabet.
	ErrMalformed error = &tokenError{"the token is malformed"}
	// ErrAlgorithm is a header whose alg is not the algorithm of the key selected for the token.
	ErrAlgorithm error = &tokenError{"the token's algorithm is not the key's"}
	// ErrUnknownKey is a kid the key source does not have.
	ErrUnknownKey error = &tokenError{"no key matches the token"}
	// ErrSignature is a signature that does not verify.
	ErrSignature error = &tokenError{"the signature is not valid"}
	// ErrExpired is a token whose exp has passed, beyond the leeway.
	ErrExpired error = &tokenError{"the token has expired"}
	// ErrNotYetValid is a token whose nbf, or whose iat beyond the leeway, is in the future.
	ErrNotYetValid error = &tokenError{"the token is not valid yet"}
	// ErrIssuer is an iss that is none of Config.Issuers.
	ErrIssuer error = &tokenError{"the issuer is not the expected one"}
	// ErrAudience is an aud that holds none of Config.Audiences.
	ErrAudience error = &tokenError{"the audience does not hold the expected one"}
	// ErrNoExpiry is a token without exp, which is refused.
	ErrNoExpiry error = &tokenError{"the token has no exp"}
)

// Key is one verification key. Its algorithm is fixed when it is made and never taken from a token.
// The zero Key is not usable.
type Key struct {
	id  string
	alg string
	hs  *hs256Key
	rsa *rsa.PublicKey
	ec  *ecdsa.PublicKey
}

type hs256Key struct {
	ipad [sha256.BlockSize]byte
	opad [sha256.BlockSize]byte
}

func newHS256Key(secret []byte) *hs256Key {
	var k [sha256.BlockSize]byte
	if len(secret) > sha256.BlockSize {
		sum := sha256.Sum256(secret)
		copy(k[:], sum[:])
	} else {
		copy(k[:], secret)
	}
	hk := new(hs256Key)
	for i := range sha256.BlockSize {
		hk.ipad[i] = k[i] ^ 0x36
		hk.opad[i] = k[i] ^ 0x5c
	}
	return hk
}

var sha256Pool = sync.Pool{
	New: func() any { return sha256.New() },
}

func (hk *hs256Key) verify(signed, sig []byte) bool {
	if len(sig) != sha256.Size {
		return false
	}
	const stackLimit = 2048
	if len(signed) > stackLimit {
		return hk.verifyLarge(signed, sig)
	}
	var inner [sha256.BlockSize + stackLimit]byte
	copy(inner[:sha256.BlockSize], hk.ipad[:])
	copy(inner[sha256.BlockSize:], signed)
	innerSum := sha256.Sum256(inner[:sha256.BlockSize+len(signed)])
	var outer [sha256.BlockSize + sha256.Size]byte
	copy(outer[:sha256.BlockSize], hk.opad[:])
	copy(outer[sha256.BlockSize:], innerSum[:])
	mac := sha256.Sum256(outer[:])
	return subtle.ConstantTimeCompare(mac[:], sig) == 1
}

func (hk *hs256Key) verifyLarge(signed, sig []byte) bool {
	h := sha256Pool.Get().(hash.Hash)
	h.Reset()
	h.Write(hk.ipad[:])
	h.Write(signed)
	var innerSum [sha256.Size]byte
	h.Sum(innerSum[:0])
	sha256Pool.Put(h)
	var outer [sha256.BlockSize + sha256.Size]byte
	copy(outer[:sha256.BlockSize], hk.opad[:])
	copy(outer[sha256.BlockSize:], innerSum[:])
	mac := sha256.Sum256(outer[:])
	return subtle.ConstantTimeCompare(mac[:], sig) == 1
}

func caller() string {
	_, file, line, _ := runtime.Caller(2)
	return fmt.Sprintf("%s:%d", file, line)
}

func fail(fn, where, format string, args ...any) {
	panic(fmt.Sprintf("jwt.%s: %s\n\tregistered at %s", fn, fmt.Sprintf(format, args...), where))
}

// HS256 returns a key that verifies HMAC SHA-256 signatures with secret. It panics for a secret
// shorter than 32 bytes (RFC 7518 section 3.2). The secret is copied.
func HS256(id string, secret []byte) Key {
	if len(secret) < 32 {
		fail("HS256", caller(), "the secret is %d bytes and must be at least 32 (RFC 7518 section 3.2)", len(secret))
	}
	return Key{id: id, alg: "HS256", hs: newHS256Key(secret)}
}

// RS256 returns a key that verifies RSASSA-PKCS1-v1_5 SHA-256 signatures. It panics for a nil key,
// for a modulus under 2048 bits and for a public exponent that is even, under 3 or over 2^31-1.
func RS256(id string, pub *rsa.PublicKey) Key {
	switch {
	case pub == nil || pub.N == nil:
		fail("RS256", caller(), "the public key is nil")
	case pub.N.BitLen() < 2048:
		fail("RS256", caller(), "the modulus is %d bits and must be at least 2048", pub.N.BitLen())
	case !validExponent(int64(pub.E)):
		fail("RS256", caller(), "the public exponent is %d and must be an odd number from 3 to 2147483647 (it is usually 65537)", pub.E)
	}
	cp := *pub
	cp.N = new(big.Int).Set(pub.N)
	return Key{id: id, alg: "RS256", rsa: &cp}
}

// validExponent reports whether e is a public exponent an RSA key may have.
func validExponent(e int64) bool { return e >= 3 && e%2 == 1 && e <= math.MaxInt32 }

// ES256 returns a key that verifies ECDSA P-256 SHA-256 signatures. It panics for a nil key and for
// a curve other than P-256.
func ES256(id string, pub *ecdsa.PublicKey) Key {
	switch {
	case pub == nil || pub.Curve == nil || pub.X == nil || pub.Y == nil:
		fail("ES256", caller(), "the public key is nil")
	case pub.Curve != elliptic.P256():
		fail("ES256", caller(), "the curve is %s and must be P-256", pub.Curve.Params().Name)
	}
	cp := ecdsa.PublicKey{Curve: pub.Curve, X: new(big.Int).Set(pub.X), Y: new(big.Int).Set(pub.Y)}
	return Key{id: id, alg: "ES256", ec: &cp}
}

// ID is the key's id, the kid a token names it by.
func (k Key) ID() string { return k.id }

// Algorithm is "HS256", "RS256" or "ES256", and "" for the zero Key.
func (k Key) Algorithm() string { return k.alg }

// KeySource finds the key a token names by its kid, "" when the header has none. It returns an
// error wrapping ErrUnknownKey for a kid it does not have, which is the token's fault and an
// bad token. Any other error means it could not look (a key set endpoint that is down): that is
// not the token's fault, and the answer is a 500.
type KeySource interface {
	Key(ctx context.Context, kid string) (Key, error)
}

type fixed struct {
	keys []Key
	byID map[string]Key
}

// Keys returns a fixed KeySource. With one key, a token with no kid uses it; with several, a token
// must name one by kid. It panics for no key, a zero Key, two keys with one id, and several keys
// when one of them has an empty id.
func Keys(keys ...Key) KeySource {
	where := caller()
	if len(keys) == 0 {
		fail("Keys", where, "no key given")
	}
	f := &fixed{keys: append([]Key(nil), keys...), byID: make(map[string]Key, len(keys))}
	for _, k := range keys {
		switch {
		case k.alg == "":
			fail("Keys", where, "a key is the zero Key: make it with HS256, RS256 or ES256")
		case len(keys) > 1 && k.id == "":
			fail("Keys", where, "several keys are given and one has an empty id: a token could not name it")
		}
		if _, dup := f.byID[k.id]; dup {
			fail("Keys", where, "two keys have the id %q", k.id)
		}
		f.byID[k.id] = k
	}
	return f
}

func (f *fixed) Key(_ context.Context, kid string) (Key, error) {
	if kid == "" {
		if len(f.keys) == 1 {
			return f.keys[0], nil
		}
		return Key{}, ErrUnknownKey
	}
	if k, ok := f.byID[kid]; ok {
		return k, nil
	}
	return Key{}, ErrUnknownKey
}

// Config configures New.
type Config struct {
	// Keys finds the key of a token. Required.
	Keys KeySource
	// Issuers, when not empty, are the iss values accepted: the token's iss must equal one of them.
	// Empty checks nothing, and so accepts a token from any issuer the key source has a key for;
	// give it whenever the key source is shared. One entry is the usual case, more are for a
	// service that trusts several identity providers or a provider that renamed itself.
	Issuers []string
	// Audiences are the aud values accepted: the token's aud (a string or an array) must hold at
	// least one of them. Required: New panics when it is empty and AnyAudience is false, because a
	// verifier that checks no audience accepts every token the key source's issuer made for any
	// other application. Give the identifier of this API, as the identity provider calls it.
	Audiences []string
	// AnyAudience, when true, accepts a token whatever its aud holds, which is what an empty
	// Audiences used to mean. Use it only when the key is private to this application (an HS256
	// secret only it and its issuer know), never with a key set shared with other applications.
	// New panics when it is true and Audiences is not empty. False when zero.
	AnyAudience bool
	// Leeway is the clock skew allowed for exp, nbf and iat. 30 seconds when zero; New refuses a
	// negative one and one over 5 minutes.
	Leeway time.Duration
	// Clock is the clock exp, nbf and iat are judged on. When nil it is bites.Now of Verify's
	// context: the clock of the app the request is in (bites.Options.Clock, so a test that moves
	// it moves token time too), and the real clock for a context that is not a request's.
	Clock bites.Clock
	// MaxSize is the longest token accepted, in bytes. 8192 when zero; New refuses a negative one.
	MaxSize int
}

// Verifier verifies tokens and decodes their claims into C. It is safe for concurrent use.
//
// C is decoded with encoding/json/v2: a claim fills the field whose json tag names it exactly, so
// "SUB" does not fill `json:"sub"`. Every exported field names its claim in its tag (`json:"-"` for
// one that is never read); an embedded struct needs none, since its fields are the claims. A type
// with an UnmarshalJSON, UnmarshalJSONFrom or UnmarshalText method decodes itself and is not
// looked into.
type Verifier[C any] struct {
	keys      KeySource
	issuers   []string
	audiences []string
	anyAud    bool
	leeway    time.Duration
	clock     bites.Clock // Config.Clock; nil for bites.Now of the context
	maxSize   int
}

// New returns a Verifier of C. It panics, naming the file and line of the call, for a nil Keys, a
// Leeway that is negative or over 5 minutes, a negative MaxSize, empty Audiences without
// AnyAudience, AnyAudience with Audiences, and an empty string in Audiences or Issuers (an unset
// setting: a token's missing iss reads as "" and would pass an empty issuer). It panics for a claims
// type C that would not be read as written: an exported field whose json tag names no claim, a
// case:ignore option, a string option on anything but a number, a time.Duration, and a struct
// encoding/json/v2 refuses (two fields of one name, a struct with no exported field).
func New[C any](cfg Config) *Verifier[C] {
	where := caller()
	switch {
	case cfg.Keys == nil:
		fail("New", where, "Config.Keys is nil: give jwt.Keys(...) or jwt.JWKS(...)")
	case cfg.Leeway < 0 || cfg.Leeway > 5*time.Minute:
		fail("New", where, "Config.Leeway is %s and must be between 0 and 5m", cfg.Leeway)
	case cfg.MaxSize < 0:
		fail("New", where, "Config.MaxSize is %d and must not be negative", cfg.MaxSize)
	case len(cfg.Audiences) == 0 && !cfg.AnyAudience:
		fail("New", where, "Config.Audiences is empty, so no token's audience would be checked: give the identifier of this API (Audiences: []string{\"api\"}), or AnyAudience: true when the key is private to this application")
	case len(cfg.Audiences) > 0 && cfg.AnyAudience:
		fail("New", where, "Config.AnyAudience is true and Config.Audiences is set: drop one of them")
	case slices.Contains(cfg.Audiences, ""):
		fail("New", where, "Config.Audiences holds an empty string, which is not the identifier of any API: look for an unset environment variable or an empty list entry")
	case slices.Contains(cfg.Issuers, ""):
		fail("New", where, "Config.Issuers holds an empty string, which a token with no iss would pass: look for an unset environment variable or an empty list entry, or leave Issuers nil to check none")
	}
	if m := claimsMistake(reflect.TypeFor[C](), map[reflect.Type]bool{}); m != "" {
		fail("New", where, "the claims type %s: %s", reflect.TypeFor[C](), m)
	}
	v := &Verifier[C]{keys: cfg.Keys, issuers: slices.Clone(cfg.Issuers), audiences: slices.Clone(cfg.Audiences), anyAud: cfg.AnyAudience, leeway: cfg.Leeway, clock: cfg.Clock, maxSize: cfg.MaxSize}
	if v.leeway == 0 {
		v.leeway = 30 * time.Second
	}
	if v.maxSize == 0 {
		v.maxSize = 8192
	}
	return v
}

var b64 = base64.RawURLEncoding.Strict()

// Expiry is the exp claim of a token, for a claims type to embed: Verify has checked it is there
// and has not passed, and ExpiresAt gives it to the handler of a WebSocket, which is
// authenticated once, at the handshake, so that it can close the socket when the token expires:
//
//	type Claims struct {
//		jwt.Expiry
//		Sub string `json:"sub"`
//	}
//	// in the handler, with in.Claims the Provider's answer:
//	s.CloseAt(in.Claims.ExpiresAt(), bites.CloseUnauthorized, "token expired")
type Expiry struct {
	// Exp is the expiry in seconds since the Unix epoch, as the token states it. Verify refuses a
	// token that has none, so it is never zero in a claims type Verify returned.
	Exp float64 `json:"exp"`
}

// ExpiresAt is the time the token's exp names, without the leeway Verify allows: a socket closed
// then is closed when the token stops being good for a new request on a clock that agrees with the
// issuer's. It is the zero time when Exp is zero or out of range.
func (e Expiry) ExpiresAt() time.Time {
	t, ok := numericDate(e.Exp)
	if !ok || e.Exp == 0 {
		return time.Time{}
	}
	return t
}

var allowInvalidUTF8 = jsontext.AllowInvalidUTF8(true)

const maxPooledScratch = 16384

// jwtScratch holds per-Verify temporary buffers that never reach user code.
type jwtScratch struct {
	buf      []byte
	nameBuf  []byte
	nameEnds []int
	br       bytes.Reader
	dec      *jsontext.Decoder
}

var scratchPool = sync.Pool{
	New: func() any {
		s := &jwtScratch{
			buf:      make([]byte, 0, 2048),
			nameBuf:  make([]byte, 0, 256),
			nameEnds: make([]int, 0, 16),
		}
		s.dec = jsontext.NewDecoder(&s.br, allowInvalidUTF8)
		return s
	},
}

func getScratch(need int) *jwtScratch {
	sc := scratchPool.Get().(*jwtScratch)
	if cap(sc.buf) < need {
		sc.buf = make([]byte, need)
	} else {
		sc.buf = sc.buf[:need]
	}
	return sc
}

func putScratch(sc *jwtScratch) {
	sc.br.Reset(nil)
	if cap(sc.buf) > maxPooledScratch {
		sc.buf = nil
	}
	if cap(sc.nameBuf) > maxPooledScratch {
		sc.nameBuf = nil
	}
	if cap(sc.nameEnds) > 256 {
		sc.nameEnds = nil
	}
	scratchPool.Put(sc)
}

func decodeB64Part(dst []byte, part string) ([]byte, error) {
	src := unsafe.Slice(unsafe.StringData(part), len(part))
	n, err := b64.Decode(dst, src)
	if err != nil {
		return nil, err
	}
	return dst[:n], nil
}

// Verify checks the token and decodes its claims into a C. Call it from a Provider that asks for a
// bites.BearerCredential, with string(tok), and return its error as it is. The error is or wraps
// one of the Err values, which answer 401, except for an empty token (ErrNoToken, a 401 that is an
// absent credential) and when the key source failed: that error is returned wrapped, answers 500 and
// is not one of the Err values.
func (v *Verifier[C]) Verify(ctx context.Context, token string) (C, error) {
	var zero C
	if token == "" {
		return zero, ErrNoToken
	}
	if len(token) > v.maxSize {
		return zero, fmt.Errorf("the token is longer than %d bytes: %w", v.maxSize, ErrMalformed)
	}
	i := strings.IndexByte(token, '.')
	if i < 0 {
		return zero, ErrMalformed
	}
	j := strings.IndexByte(token[i+1:], '.')
	if j < 0 {
		return zero, ErrMalformed
	}
	j += i + 1
	if strings.IndexByte(token[j+1:], '.') >= 0 {
		return zero, ErrMalformed
	}
	hPart := token[:i]
	pPart := token[i+1 : j]
	sPart := token[j+1:]
	hMax := b64.DecodedLen(len(hPart))
	pMax := b64.DecodedLen(len(pPart))
	sMax := b64.DecodedLen(len(sPart))

	sc := getScratch(hMax + pMax + sMax)
	defer putScratch(sc)

	rawHeader, err := decodeB64Part(sc.buf[:hMax], hPart)
	if err != nil {
		return zero, ErrMalformed
	}
	rawPayload, err := decodeB64Part(sc.buf[hMax:hMax+pMax], pPart)
	if err != nil {
		return zero, ErrMalformed
	}
	sig, err := decodeB64Part(sc.buf[hMax+pMax:], sPart)
	if err != nil {
		return zero, ErrMalformed
	}
	alg, kid, err := parseHeader(sc, rawHeader)
	if err != nil {
		return zero, err
	}
	key, err := v.keys.Key(ctx, kid)
	if err != nil {
		if errors.Is(err, ErrUnknownKey) {
			return zero, err
		}
		return zero, fmt.Errorf("jwt: the key source failed: %w", err)
	}
	if key.alg == "" || alg != key.alg {
		return zero, ErrAlgorithm
	}
	signed := unsafe.Slice(unsafe.StringData(token), j)
	if !key.verify(signed, sig) {
		return zero, ErrSignature
	}
	if err := v.checkClaims(ctx, sc, rawPayload); err != nil {
		return zero, err
	}
	var c C
	// v2 matches a name exactly, so no claim fills a field tagged with another spelling.
	sc.br.Reset(rawPayload)
	sc.dec.Reset(&sc.br, allowInvalidUTF8)
	if err := jsonv2.UnmarshalDecode(sc.dec, &c); err != nil {
		return zero, fmt.Errorf("the claims do not fit the claims type: %w", ErrMalformed)
	}
	return c, nil
}

// unquoteJSONString decodes a JSON string token (already validated by jsontext.Decoder) into bytes,
// avoiding any copy or allocation when there are no backslash escapes.
func unquoteJSONString(raw []byte, scratch []byte) ([]byte, error) {
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return inner, nil
	}
	return jsontext.AppendUnquote(scratch[:0], raw)
}

func parseHeader(sc *jwtScratch, b []byte) (alg, kid string, err error) {
	sc.br.Reset(b)
	sc.dec.Reset(&sc.br, allowInvalidUTF8)
	if sc.dec.PeekKind() != '{' {
		return "", "", ErrMalformed
	}
	if _, err := sc.dec.ReadToken(); err != nil {
		return "", "", ErrMalformed
	}
	var (
		hasCrit bool
		hasAlg  bool
		badAlg  bool
		badKid  bool
		tmp     [64]byte
	)
	for sc.dec.PeekKind() != '}' {
		// jsontext.Decoder refuses a name twice in any object, at any depth.
		rawKey, err := sc.dec.ReadValue()
		if err != nil || len(rawKey) < 2 || rawKey[0] != '"' {
			return "", "", ErrMalformed
		}
		key, err := unquoteJSONString(rawKey, tmp[:])
		if err != nil {
			return "", "", ErrMalformed
		}
		switch string(key) {
		case "crit":
			hasCrit = true
			if err := sc.dec.SkipValue(); err != nil {
				return "", "", ErrMalformed
			}
		case "alg":
			hasAlg = true
			if sc.dec.PeekKind() != '"' {
				badAlg = true
				if err := sc.dec.SkipValue(); err != nil {
					return "", "", ErrMalformed
				}
				continue
			}
			rawVal, err := sc.dec.ReadValue()
			if err != nil {
				return "", "", ErrMalformed
			}
			val, err := unquoteJSONString(rawVal, tmp[:])
			if err != nil {
				badAlg = true
				continue
			}
			switch string(val) {
			case "HS256":
				alg = "HS256"
			case "RS256":
				alg = "RS256"
			case "ES256":
				alg = "ES256"
			default:
				alg = string(val)
			}
		case "kid":
			if sc.dec.PeekKind() != '"' {
				badKid = true
				if err := sc.dec.SkipValue(); err != nil {
					return "", "", ErrMalformed
				}
				continue
			}
			rawVal, err := sc.dec.ReadValue()
			if err != nil {
				return "", "", ErrMalformed
			}
			val, err := unquoteJSONString(rawVal, tmp[:])
			if err != nil {
				badKid = true
				continue
			}
			if len(val) == 0 {
				kid = ""
			} else {
				kid = string(val)
			}
		default:
			if err := sc.dec.SkipValue(); err != nil {
				return "", "", ErrMalformed
			}
		}
	}
	if _, err := sc.dec.ReadToken(); err != nil {
		return "", "", ErrMalformed
	}
	if _, err := sc.dec.ReadToken(); err != io.EOF {
		return "", "", ErrMalformed
	}
	if hasCrit {
		return "", "", fmt.Errorf("the header has a crit member, which is not supported: %w", ErrMalformed)
	}
	if !hasAlg || badAlg {
		return "", "", fmt.Errorf("the header has no alg string: %w", ErrMalformed)
	}
	if badKid {
		return "", "", fmt.Errorf("the header's kid is not a string: %w", ErrMalformed)
	}
	return alg, kid, nil
}

func (k Key) verify(signed, sig []byte) bool {
	switch k.alg {
	case "HS256":
		return k.hs.verify(signed, sig)
	case "RS256":
		h := sha256.Sum256(signed)
		return rsa.VerifyPKCS1v15(k.rsa, crypto.SHA256, h[:], sig) == nil
	case "ES256":
		if len(sig) != 64 {
			return false
		}
		h := sha256.Sum256(signed)
		return verifyES256Raw(k.ec, h[:], sig)
	}
	return false
}

// verifyES256Raw verifies a 64-byte raw (r || s) P-256 signature by encoding it as ASN.1 DER on the
// stack so ecdsa.VerifyASN1 runs without allocating big.Int values.
func verifyES256Raw(pub *ecdsa.PublicKey, hash, sig []byte) bool {
	r := trimLeadingZeros(sig[:32])
	s := trimLeadingZeros(sig[32:])
	if len(r) == 0 || len(s) == 0 {
		return false
	}
	rPad := r[0] >> 7
	sPad := s[0] >> 7
	rLen := len(r) + int(rPad)
	sLen := len(s) + int(sPad)
	seqLen := 2 + rLen + 2 + sLen
	var der [72]byte
	der[0] = 0x30
	der[1] = byte(seqLen)
	pos := 2
	der[pos] = 0x02
	der[pos+1] = byte(rLen)
	pos += 2
	if rPad != 0 {
		der[pos] = 0
		pos++
	}
	pos += copy(der[pos:], r)
	der[pos] = 0x02
	der[pos+1] = byte(sLen)
	pos += 2
	if sPad != 0 {
		der[pos] = 0
		pos++
	}
	pos += copy(der[pos:], s)
	return ecdsa.VerifyASN1(pub, hash, der[:pos])
}

func trimLeadingZeros(b []byte) []byte {
	i := 0
	for i < len(b) && b[i] == 0 {
		i++
	}
	return b[i:]
}

func numericDate(f float64) (time.Time, bool) {
	if math.IsNaN(f) || math.Abs(f) > 1e14 {
		return time.Time{}, false
	}
	sec := math.Floor(f)
	return time.Unix(int64(sec), int64((f-sec)*1e9)), true
}

// equalFoldBytes reports whether a and b are equal under Unicode case-folding, with a fast ASCII
// path for the common case of ASCII claim names.
func equalFoldBytes(a, b []byte) bool {
	if len(a) == len(b) {
		ascii := true
		for i := range a {
			ca, cb := a[i], b[i]
			if ca >= 0x80 || cb >= 0x80 {
				ascii = false
				break
			}
			if ca == cb {
				continue
			}
			if ca >= 'A' && ca <= 'Z' {
				ca += 'a' - 'A'
			}
			if cb >= 'A' && cb <= 'Z' {
				cb += 'a' - 'A'
			}
			if ca != cb {
				return false
			}
		}
		if ascii {
			return true
		}
	}
	return bytes.EqualFold(a, b)
}

func sliceContainsBytes(list []string, val []byte) bool {
	for _, s := range list {
		if len(s) == len(val) && string(val) == s {
			return true
		}
	}
	return false
}

func (v *Verifier[C]) checkClaims(ctx context.Context, sc *jwtScratch, payload []byte) error {
	sc.br.Reset(payload)
	sc.dec.Reset(&sc.br, allowInvalidUTF8)
	if sc.dec.PeekKind() != '{' {
		return fmt.Errorf("the payload is not a JSON object: %w", ErrMalformed)
	}
	if _, err := sc.dec.ReadToken(); err != nil {
		return fmt.Errorf("the payload holds a name twice, is not JSON or has a registered claim of the wrong type: %w", ErrMalformed)
	}

	sc.nameBuf = sc.nameBuf[:0]
	sc.nameEnds = sc.nameEnds[:0]
	var (
		tmp [128]byte

		caseCollision bool
		hasExp        bool
		expVal        float64
		hasNbf        bool
		nbfVal        float64
		hasIat        bool
		iatVal        float64
		issMatch      bool
		audMatch      bool
		audErr        error
	)

	malformed := func() error {
		return fmt.Errorf("the payload holds a name twice, is not JSON or has a registered claim of the wrong type: %w", ErrMalformed)
	}

	for sc.dec.PeekKind() != '}' {
		// jsontext.Decoder refuses one name twice in any object, at any depth (RFC 7519 section 4).
		rawKey, err := sc.dec.ReadValue()
		if err != nil || len(rawKey) < 2 || rawKey[0] != '"' {
			return malformed()
		}
		key, err := unquoteJSONString(rawKey, tmp[:])
		if err != nil {
			return malformed()
		}
		if !caseCollision {
			start := 0
			for _, end := range sc.nameEnds {
				if equalFoldBytes(sc.nameBuf[start:end], key) {
					caseCollision = true
					break
				}
				start = end
			}
			sc.nameBuf = append(sc.nameBuf, key...)
			sc.nameEnds = append(sc.nameEnds, len(sc.nameBuf))
		}

		switch string(key) {
		case "exp":
			switch sc.dec.PeekKind() {
			case 'n':
				if err := sc.dec.SkipValue(); err != nil {
					return malformed()
				}
			case '0':
				tok, err := sc.dec.ReadToken()
				if err != nil {
					return malformed()
				}
				f, err := tok.Float()
				if err != nil {
					return malformed()
				}
				hasExp = true
				expVal = f
			default:
				return malformed()
			}
		case "nbf":
			switch sc.dec.PeekKind() {
			case 'n':
				if err := sc.dec.SkipValue(); err != nil {
					return malformed()
				}
			case '0':
				tok, err := sc.dec.ReadToken()
				if err != nil {
					return malformed()
				}
				f, err := tok.Float()
				if err != nil {
					return malformed()
				}
				hasNbf = true
				nbfVal = f
			default:
				return malformed()
			}
		case "iat":
			switch sc.dec.PeekKind() {
			case 'n':
				if err := sc.dec.SkipValue(); err != nil {
					return malformed()
				}
			case '0':
				tok, err := sc.dec.ReadToken()
				if err != nil {
					return malformed()
				}
				f, err := tok.Float()
				if err != nil {
					return malformed()
				}
				hasIat = true
				iatVal = f
			default:
				return malformed()
			}
		case "iss":
			switch sc.dec.PeekKind() {
			case 'n':
				if err := sc.dec.SkipValue(); err != nil {
					return malformed()
				}
			case '"':
				rawVal, err := sc.dec.ReadValue()
				if err != nil {
					return malformed()
				}
				if len(v.issuers) > 0 {
					val, err := unquoteJSONString(rawVal, tmp[:])
					if err != nil {
						return malformed()
					}
					issMatch = sliceContainsBytes(v.issuers, val)
				}
			default:
				return malformed()
			}
		case "aud":
			switch sc.dec.PeekKind() {
			case 'n':
				if err := sc.dec.SkipValue(); err != nil {
					return malformed()
				}
			case '"':
				rawVal, err := sc.dec.ReadValue()
				if err != nil {
					return malformed()
				}
				val, err := unquoteJSONString(rawVal, tmp[:])
				if err != nil {
					audErr = fmt.Errorf("aud is malformed: %w", ErrMalformed)
				} else if !v.anyAud && !audMatch {
					audMatch = sliceContainsBytes(v.audiences, val)
				}
			case '[':
				if _, err := sc.dec.ReadToken(); err != nil {
					return malformed()
				}
				for sc.dec.PeekKind() != ']' {
					if sc.dec.PeekKind() != '"' {
						if err := sc.dec.SkipValue(); err != nil {
							return malformed()
						}
						if audErr == nil {
							audErr = fmt.Errorf("aud is not an array of strings: %w", ErrMalformed)
						}
						continue
					}
					rawElem, err := sc.dec.ReadValue()
					if err != nil {
						return malformed()
					}
					elem, err := unquoteJSONString(rawElem, tmp[:])
					if err != nil {
						if audErr == nil {
							audErr = fmt.Errorf("aud is not an array of strings: %w", ErrMalformed)
						}
						continue
					}
					if !v.anyAud && !audMatch {
						audMatch = sliceContainsBytes(v.audiences, elem)
					}
				}
				if _, err := sc.dec.ReadToken(); err != nil {
					return malformed()
				}
			default:
				if err := sc.dec.SkipValue(); err != nil {
					return malformed()
				}
				audErr = fmt.Errorf("aud is neither a string nor an array: %w", ErrMalformed)
			}
		default:
			if err := sc.dec.SkipValue(); err != nil {
				return malformed()
			}
		}
	}
	if _, err := sc.dec.ReadToken(); err != nil {
		return malformed()
	}
	if _, err := sc.dec.ReadToken(); err != io.EOF {
		return malformed()
	}
	if caseCollision {
		return fmt.Errorf("two claims of the payload differ only in the case of their name: %w", ErrMalformed)
	}
	var exp, nbf, iat time.Time
	if hasExp {
		t, ok := numericDate(expVal)
		if !ok {
			return fmt.Errorf("a date claim is out of range: %w", ErrMalformed)
		}
		exp = t
	}
	if hasNbf {
		t, ok := numericDate(nbfVal)
		if !ok {
			return fmt.Errorf("a date claim is out of range: %w", ErrMalformed)
		}
		nbf = t
	}
	if hasIat {
		t, ok := numericDate(iatVal)
		if !ok {
			return fmt.Errorf("a date claim is out of range: %w", ErrMalformed)
		}
		iat = t
	}
	if audErr != nil {
		return audErr
	}
	var now time.Time
	if v.clock != nil {
		now = v.clock.Now()
	} else {
		now = bites.Now(ctx)
	}
	switch {
	case !hasExp:
		return ErrNoExpiry
	case !now.Before(exp.Add(v.leeway)):
		return ErrExpired
	case hasNbf && now.Add(v.leeway).Before(nbf):
		return ErrNotYetValid
	case hasIat && iat.After(now.Add(v.leeway)):
		return ErrNotYetValid
	case len(v.issuers) > 0 && !issMatch:
		return ErrIssuer
	case !v.anyAud && !audMatch:
		return ErrAudience
	}
	return nil
}
