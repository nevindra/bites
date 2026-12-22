// Package seal keeps a value secret and tamper-evident outside a session, and signs URLs that
// expire (ADR 0101, ADR 0108, ADR 0124): a Sealer turns a value of a type into one string and back,
// and a Signer makes the links SignedURL allows.
//
//	tokens := seal.NewSealer[Token]("email-change", key)
//	signer := seal.NewSigner(key)
//	app.Require(seal.SignedURL(signer)).Get("/files/{key}", download)
package seal

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/roundtrip"
)

// What this package needs of the core, fetched typed once (internal/coreapi).
var (
	checkKeys = coreapi.GetKeys[bites.Key]().CheckKeys
	urlPolicy = coreapi.GetRoutes[bites.Router, bites.RouteOption, bites.Policy, bites.Request]().URLPolicy
)

// refuse panics with a *bites.RegistrationError for a constructor fn ("NewSealer") that was given
// a configuration that cannot work (ADR 0007), naming the application's line.
func refuse(fn, format string, args ...any) {
	coreapi.Fail(fn + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + coreapi.Where())
}

// Sealed values (ADR 0108): a value of the application's type T that must stay secret and
// tamper-evident outside a session, kept as one string: a token in a URL, a refresh token in a
// column, a cookie of the application's own. The Sealer encrypts and authenticates it, binds it to
// one purpose, and carries an optional expiry.

// oneSpelling is base64url that refuses a last character with unused bits set, so bytes have one
// text: whoever remembers the texts it has used sees each value once.
var oneSpelling = base64.RawURLEncoding.Strict()

// SealMaxLen is the most JSON a sealed value may encode to: 64 KiB. Seal refuses a larger value
// and Open refuses, without decoding it, a string longer than such a value seals to, so a client
// cannot make the application decrypt or decode more than this.
const SealMaxLen = 64 << 10

// sealPurposeMax is the longest purpose, in bytes.
const sealPurposeMax = 64

// sealPrefix is the string every key is derived with, so a key that is also used for a session or
// a Signer opens nothing of theirs and none of theirs opens a sealed value.
const sealPrefix = "bites/seal/v1"

const (
	// sealAEADKeyLen is the length of the AES-256 key derived from a Key.
	sealAEADKeyLen = 32
	sealVersion    = 1
	sealKeyIDLen   = 4
	sealHeadLen    = 1 + sealKeyIDLen // version, key id: the additional data besides the purpose
	sealNonceLen   = 12
	sealExpiryLen  = 8
	sealTagLen     = 16
	// sealOverhead is what a sealed value adds to the JSON it holds, before base64.
	sealOverhead = sealHeadLen + sealNonceLen + sealExpiryLen + sealTagLen
	// sealMaxText is the longest string Open looks at.
	sealMaxText = (sealOverhead + SealMaxLen + 2) / 3 * 4
)

// The two reasons Open returns for a value it does not give back. Both state their answer
// (HasStatus), so a handler returns the error as it is: ErrSealInvalid is a 403 and ErrSealExpired a
// 410, each with a message that names nothing about the key, the purpose or the value, so a
// client learns no more than "this is not good" and "this ran out". Find them with errors.Is; the
// text of the error that Open returns says what was wrong, for the log, and is never the answer.
var (
	// ErrSealInvalid is a value that does not open: it was not made by this Sealer's keys, was
	// changed, was sealed for another purpose, is not text Seal wrote, is longer than SealMaxLen
	// allows, or holds a value T cannot be decoded from.
	ErrSealInvalid error = sealError{status: 403, msg: "this value is not valid: it was changed, made for something else, or made with a key this app no longer has"}
	// ErrSealExpired is a value that is authentic and whose expiry has passed. It is returned only
	// after the value opened, so a forged value is never told it "expired".
	ErrSealExpired error = sealError{status: 410, msg: "this value has expired: ask for a new one"}
)

// sealError is the sentinel type: an error that states its HTTP answer (HasStatus).
type sealError struct {
	status int
	msg    string
}

func (e sealError) Error() string                 { return "bites: " + e.msg }
func (e sealError) HTTPError() *bites.StatusError { return bites.NewError(e.status, "%s", e.msg) }

func sealFail(why string, a ...any) error {
	return &sealDetail{base: ErrSealInvalid, why: fmt.Sprintf(why, a...)}
}

// sealDetail is ErrSealInvalid with the reason Open found, for the log; the answer is the base's.
type sealDetail struct {
	base error
	why  string
}

func (d *sealDetail) Error() string { return d.base.Error() + " (" + d.why + ")" }
func (d *sealDetail) Unwrap() error { return d.base }

// Sealer encrypts and signs values of type T for one purpose, and opens them (ADR 0108). Make one
// with NewSealer for each thing the application keeps secret and keep it for the life of the
// app: it holds the keys, is safe for use by many goroutines, and changes nothing after it is
// made. The zero value has no key: Seal and Open on it return an error.
//
// A sealed value is a string of base64url characters, safe in a URL, a cookie, a form and a text
// column. It is AES-256-GCM over the JSON of the value and its expiry, so it is both secret and
// tamper-evident: the holder of it reads nothing and changes nothing. It is not a session and not
// a token anyone can be revoked from: whoever holds the string may present it until it expires,
// and a value that must be revoked one at a time is a row, not a sealed string.
type Sealer[T any] struct {
	purpose string
	keys    []sealKey
}

// sealKey is one key, derived for the purpose: the id it is named by in a sealed value and the
// AEAD it seals and opens with.
type sealKey struct {
	id   [sealKeyIDLen]byte
	aead cipher.AEAD
}

// NewSealer returns the Sealer for purpose, with keys, each a Key (32 random bytes, for AES-256-GCM),
// kept outside the source as any secret. The first key seals and every one opens. A key is rotated
// in two deploys, because an instance that has not been updated yet refuses what an updated one
// seals with a key it does not have: add the new key after the old one and deploy, then move it
// first and deploy. Drop the old one once the last value sealed with it has expired or been sealed
// again. A value names its key by an id sealed in its header, so opening tries one key and not all.
//
// purpose says what the value is for, as "oauth-refresh-token" or "email-change". It is required,
// 1 to 64 visible ASCII characters, and it is part of what is authenticated, and also of the key
// each value is sealed with: a value sealed for one purpose does not open as another, even with the
// same keys and the same type. Give each use its own Sealer and its own purpose, and a key of its
// own if you can, since the framework derives a different key for each purpose from one key but
// cannot know which of your uses share a type.
//
// It panics, with a *RegistrationError naming the line, when no key is given, a key is all zeros
// (a placeholder), two keys are the same, purpose is empty, too long or not visible ASCII, or T
// does not read back what it writes as JSON: an unexported field without json:"-", an interface, a
// bites.Secret or Key, a time.Duration, a channel, a function or a complex number.
func NewSealer[T any](purpose string, keys ...bites.Key) *Sealer[T] {
	const fn = "NewSealer"
	switch {
	case purpose == "":
		refuse(fn, "purpose is empty: say what the value is for, as \"oauth-refresh-token\", so a value sealed for one use never opens as another")
	case len(purpose) > sealPurposeMax:
		refuse(fn, "purpose is %d bytes; at most %d: it names a use, not the value", len(purpose), sealPurposeMax)
	}
	for i := 0; i < len(purpose); i++ {
		if purpose[i] <= ' ' || purpose[i] >= 0x7f {
			refuse(fn, "purpose %q holds a space, a control or a non-ASCII byte: use visible ASCII characters, as \"oauth-refresh-token\"", purpose)
		}
	}
	if msg := checkKeys(keys); msg != "" {
		refuse(fn, "%s", msg)
	}
	label := coreapi.TypeLabel(reflect.TypeFor[T]())
	if m := roundtrip.Mistake(reflect.TypeFor[T](), label); m != "" {
		refuse(fn, "%s does not read back what it writes: %s", label, m)
	}
	var zero T
	if _, err := jsonv2.Marshal(zero); err != nil {
		refuse(fn, "%s cannot be encoded as JSON: a sealed value is the JSON of its type, so give a type of exported fields, as a Session's: %v", label, err)
	}
	s := &Sealer[T]{purpose: purpose}
	for _, k := range keys {
		// One derivation gives the AEAD key and the id, from the key and the purpose, so the id
		// of a key differs between purposes and says nothing about the key.
		okm, err := hkdf.Key(sha256.New, k[:], nil, sealPrefix+"\x00"+purpose, sealAEADKeyLen+sealKeyIDLen)
		if err != nil {
			panic(err) // unreachable: the length is far under what HKDF-SHA256 gives
		}
		b, _ := aes.NewCipher(okm[:sealAEADKeyLen])
		g, _ := cipher.NewGCMWithRandomNonce(b)
		sk := sealKey{aead: g}
		copy(sk.id[:], okm[sealAEADKeyLen:])
		s.keys = append(s.keys, sk)
	}
	return s
}

// Seal returns v sealed with the first key, as base64url text, valid until expires.
//
// expires is the moment the value stops opening, to the second. The zero Time means the value
// never expires, which is right for a value kept in a column until the application replaces it
// and wrong for a value in a link or a cookie: give those a time, as time.Now().Add(time.Hour). A
// nonzero time before 1970 is refused. A time already past is not refused, because Seal does not
// know the app's clock (Options.Clock); the value is ErrSealExpired when it is opened.
//
// Each call makes a different string for the same v, because each uses a random nonce, so two
// seals of one value cannot be compared to find that they are equal. Compare the opened values.
//
// It returns an error, naming what to change, for a Sealer that NewSealer did not make, an
// expires before 1970, a value that cannot be encoded as JSON, and one whose JSON is longer than
// SealMaxLen.
func (s *Sealer[T]) Seal(v T, expires time.Time) (string, error) {
	switch {
	case s == nil || len(s.keys) == 0:
		return "", errors.New("bites: Seal: the Sealer has no key: make it with NewSealer")
	case !expires.IsZero() && (expires.Unix() <= 0 || expires.Unix() > 999999999999):
		return "", fmt.Errorf("bites: Seal %q: expires is %v: give the moment the value stops opening, as time.Now().Add(time.Hour), or the zero Time for a value that never expires", s.purpose, expires)
	}
	data, err := jsonv2.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("bites: Seal %q: the value cannot be encoded as JSON: %w", s.purpose, err)
	}
	if len(data) > SealMaxLen {
		return "", fmt.Errorf("bites: Seal %q: the value is %d bytes as JSON; a sealed value holds at most %d: keep the rest in a row and seal its id", s.purpose, len(data), SealMaxLen)
	}
	var at uint64
	if !expires.IsZero() {
		at = uint64(expires.Unix())
	}
	k := s.keys[0]
	// head, then the sealed nonce and ciphertext: GCM with a random nonce writes the nonce first.
	out := make([]byte, sealHeadLen, sealOverhead+len(data))
	out[0] = sealVersion
	copy(out[1:], k.id[:])
	plain := make([]byte, sealExpiryLen, sealExpiryLen+len(data))
	binary.BigEndian.PutUint64(plain, at)
	plain = append(plain, data...)
	out = k.aead.Seal(out, nil, plain, s.aad(out[:sealHeadLen]))
	return base64.RawURLEncoding.EncodeToString(out), nil
}

// aad is the data GCM authenticates without sealing: the header and the purpose.
func (s *Sealer[T]) aad(head []byte) []byte {
	a := make([]byte, 0, sealHeadLen+len(s.purpose))
	return append(append(a, head...), s.purpose...)
}

// Open returns the value sealed in text, if a key of the Sealer made it for this purpose and it
// has not expired. The expiry is read on the app's clock (Options.Clock) through bites.Now(ctx), so a test
// moves it with bitetest.Clock; a value is expired from the second in its expiry on.
//
// The error says which of two things happened, found with errors.Is. ErrSealInvalid is a value
// that is not good, for whatever reason: not text Seal wrote, longer than SealMaxLen allows,
// changed, sealed for another purpose, sealed with a key the Sealer no longer has, or not a T.
// ErrSealExpired is a value that is good and ran out, and only a value that opened is ever told
// so. Returned from a handler or a Provider as it is, they are a 403 and a 410 problem+json that
// name no key, purpose or value; the text of the error, for the log, says more (the log is
// where an agent finds that a key was dropped too soon).
//
// Only the text Seal wrote opens: another base64url spelling of the same bytes (an unused bit set,
// a line ending) is invalid, so a value made single use by remembering its text is one value.
//
// It decodes at most the text of a SealMaxLen value, allocates the decoded bytes and the T, and
// never retains text.
func (s *Sealer[T]) Open(ctx context.Context, text string) (T, error) {
	var zero T
	if s == nil || len(s.keys) == 0 {
		return zero, errors.New("bites: Open: the Sealer has no key: make it with NewSealer")
	}
	if len(text) > sealMaxText {
		return zero, sealFail("%d characters, more than a value of SealMaxLen seals to", len(text))
	}
	raw, err := oneSpelling.DecodeString(text)
	// The decoder skips line endings, so the length is checked too.
	if err != nil || len(raw) < sealOverhead || len(text) != oneSpelling.EncodedLen(len(raw)) {
		return zero, sealFail("not base64url text of a sealed value")
	}
	if raw[0] != sealVersion {
		return zero, sealFail("version %d, which this Sealer does not know", raw[0])
	}
	named := false
	for i, k := range s.keys {
		if subtle.ConstantTimeCompare(raw[1:sealHeadLen], k.id[:]) != 1 {
			continue
		}
		// Two keys may share an id (32 bits): the next one with it is tried before giving up. A
		// failed Open overwrites its destination, so only the last key with this id opens in place.
		dst := raw[sealHeadLen:sealHeadLen]
		if slices.ContainsFunc(s.keys[i+1:], func(o sealKey) bool { return o.id == k.id }) {
			dst = nil
		}
		plain, err := k.aead.Open(dst, nil, raw[sealHeadLen:], s.aad(raw[:sealHeadLen]))
		if err != nil {
			named = true
			continue
		}
		if at := binary.BigEndian.Uint64(plain); at != 0 && int64(at) <= bites.Now(ctx).Unix() {
			return zero, fmt.Errorf("%w (%q value expired at %s)", ErrSealExpired, s.purpose, time.Unix(int64(at), 0).UTC().Format(time.RFC3339))
		}
		var v T
		if jsonv2.Unmarshal(plain[sealExpiryLen:], &v) != nil {
			return zero, sealFail("opened, but its JSON is not a %s: the type changed since it was sealed", coreapi.TypeLabel(reflect.TypeFor[T]()))
		}
		return v, nil
	}
	if named {
		return zero, sealFail("does not open with the key it names: it was changed, or sealed for another purpose than %q", s.purpose)
	}
	return zero, sealFail("sealed with a key this Sealer does not have: a key was dropped before the last value it sealed was done with, or the value is another app's")
}
