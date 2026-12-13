package bites

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
)

// Secrets and keys (ADR 0108): the two types an application keeps a credential in. A Secret is a
// string that cannot be printed by accident; a Key is the 32 random bytes the framework's sealing
// and signing take. Both read themselves from text, so a settings struct loaded by modules/config
// holds them as fields and a wrong value is refused when the settings load, not on the first
// request that needs it.

// secretMask is what a Secret prints as, whatever the verb and whatever prints it.
const secretMask = "[secret]"

// Secret is a value that must not reach a log, an error or an answer: a shared token, an API key,
// a database URL with its password. It holds its text in an unexported field, so string(s) does
// not compile, and it prints as [secret] under every fmt verb, in slog attributes, and in JSON
// and text encodings; the one way to read it is Reveal, a call a reader and a search can find. The
// zero Secret is empty: Reveal returns "" and APIKey and BearerToken refuse it.
//
// A Secret is a plain value and may be compared with ==, which compares the text byte by byte: to
// check a request's credential against one, use APIKey or BearerToken, which compare in constant
// time, and not ==.
//
//	token := bites.BearerToken(settings.Token) // Token is a bites.Secret
type Secret struct {
	s string
}

// NewSecret makes a Secret holding s. An empty s makes the zero Secret.
func NewSecret(s string) Secret { return Secret{s: s} }

// Reveal returns the text of the Secret: the one place it leaves the type. Call it where the value
// is used (the Authorization header of an outgoing request, the password of a connection) and
// keep the result out of logs and errors.
func (s Secret) Reveal() string { return s.s }

// String is "[secret]", so a Secret printed with %s or %v shows nothing.
func (s Secret) String() string { return secretMask }

// GoString is "[secret]", so %#v shows nothing either.
func (s Secret) GoString() string { return secretMask }

// Format writes "[secret]" under every verb, including %x and %q, which would otherwise reach the
// text of a struct with a String method through its fields.
func (s Secret) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(secretMask)) }

// LogValue is "[secret]", so a Secret in a slog attribute is logged as nothing.
func (s Secret) LogValue() slog.Value { return slog.StringValue(secretMask) }

// MarshalJSON writes the JSON string "[secret]": a Secret in a struct that is encoded for an
// answer or a log never writes its text.
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + secretMask + `"`), nil }

// MarshalText writes "[secret]", as MarshalJSON does.
func (s Secret) MarshalText() ([]byte, error) { return []byte(secretMask), nil }

// UnmarshalText sets the Secret to text, which is how modules/config fills a settings field from
// the environment, and how a JSON or text decoder fills one from a value that is the secret
// itself. It never fails.
func (s *Secret) UnmarshalText(text []byte) error {
	s.s = string(text)
	return nil
}

// Key is 32 random bytes: what a seal.Signer, a seal.Sealer and a session.Sessions are made from. It is written in
// settings as 64 hexadecimal characters or as base64 (openssl rand -hex 32, openssl rand -base64
// 32), which UnmarshalText and ParseKey decode and check, so a key of the wrong length or all
// zeros is refused where the settings load and not when the first link is signed. Generate one
// with crypto/rand and keep it outside the source, as any secret.
//
// The zero Key is all zeros, a placeholder: seal.NewSigner, seal.NewSealer and session.NewSessions refuse it. It
// prints as [key] under %v, %s, %x and %#v, so a log that holds one shows nothing.
type Key [32]byte

// keyMask is what a Key prints as.
const keyMask = "[key]"

// String is "[key]".
func (k Key) String() string { return keyMask }

// GoString is "[key]".
func (k Key) GoString() string { return keyMask }

// Format writes "[key]" under every verb, including %x, which would otherwise print the bytes of
// a Stringer's text.
func (k Key) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(keyMask)) }

// LogValue is "[key]", so a Key in a slog attribute is logged as nothing.
func (k Key) LogValue() slog.Value { return slog.StringValue(keyMask) }

// MarshalJSON writes the JSON string "[key]": a Key in a struct that is encoded for an answer, a
// log or a debug dump never writes its bytes (a [32]byte would otherwise encode as 32 numbers).
func (k Key) MarshalJSON() ([]byte, error) { return []byte(`"` + keyMask + `"`), nil }

// MarshalText writes "[key]", as MarshalJSON does. A Key read back from it is refused by
// UnmarshalText: a key is never written, only read from the settings.
func (k Key) MarshalText() ([]byte, error) { return []byte(keyMask), nil }

// UnmarshalText sets the Key from 64 hexadecimal characters or from base64 of 32 bytes (standard
// or URL alphabet, padded or not). The error names what is wrong and never holds the value. A key
// of all zeros is refused as a placeholder.
func (k *Key) UnmarshalText(text []byte) error {
	v, err := ParseKey(string(text))
	if err != nil {
		return err
	}
	*k = v
	return nil
}

// ParseKey reads a Key from 64 hexadecimal characters or from base64 of 32 bytes (standard or URL
// alphabet, padded or not), as UnmarshalText does. It returns an error, naming what to write,
// for a text that is neither, for one that decodes to another length, and for one that decodes to
// all zeros. The error never holds the text.
func ParseKey(s string) (Key, error) {
	var k Key
	var raw []byte
	var err error
	switch {
	case s == "":
		return k, errors.New("bites: the key is empty: write 64 hexadecimal characters or base64 of 32 random bytes (openssl rand -hex 32)")
	case len(s) == 64 && isHexString(s):
		raw, err = hex.DecodeString(s)
	default:
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if raw, err = enc.DecodeString(s); err == nil {
				break
			}
		}
	}
	if err != nil {
		return k, fmt.Errorf("bites: the key is not 64 hexadecimal characters or base64 (it has %d characters): generate one with openssl rand -hex 32", len(s))
	}
	if len(raw) != len(k) {
		return k, fmt.Errorf("bites: the key decodes to %d bytes; a key is %d random bytes, written as 64 hexadecimal characters or as base64 (openssl rand -hex 32)", len(raw), len(k))
	}
	copy(k[:], raw)
	if k.isZero() {
		return Key{}, errors.New("bites: the key is all zeros, a placeholder and not a key: generate 32 random bytes (openssl rand -hex 32)")
	}
	return k, nil
}

func (k Key) isZero() bool { return subtle.ConstantTimeCompare(k[:], make([]byte, len(k))) == 1 }

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

// checkKeys is the check seal.NewSigner and seal.NewSealer share on their keys: at least one, none all
// zeros, no two the same. It returns the first mistake as a sentence naming the key by its
// position, or "".
func checkKeys(keys []Key) string {
	if len(keys) == 0 {
		return "no key is given: give at least one Key (32 random bytes, kept outside the source), from bites.ParseKey or a bites.Key field of the settings"
	}
	for i, k := range keys {
		if k.isZero() {
			return fmt.Sprintf("key %d is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand (openssl rand -hex 32)", i+1)
		}
		for j := range i {
			if subtle.ConstantTimeCompare(k[:], keys[j][:]) == 1 {
				return fmt.Sprintf("key %d is the same key as key %d", i+1, j+1)
			}
		}
	}
	return ""
}
