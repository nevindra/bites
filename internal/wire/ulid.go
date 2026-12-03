package wire

import (
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"unsafe"
	"uuid"
)

// ULID is a 128-bit identifier written as 26 characters of Crockford base32, the first 48 bits
// of which are the time in milliseconds it was made (ADR 0109). Two ULIDs made by one App sort
// in the order they were made as bytes, as text and as a Postgres uuid, so it is an index-friendly
// key that is also short, case-insensitive and safe in a URL. The zero ULID is
// 00000000000000000000000000 and is never one NewULID makes.
type ULID [16]byte

const (
	ulidAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	// ULIDLen is the number of characters of a ULID's text.
	ULIDLen = 26
)

// ULIDPattern is the regular expression of a ULID's text, which the API document states beside
// format ulid, since ulid is no format a generic client knows and the pattern is what it checks.
const ULIDPattern = "^[0-7][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{25}$"

// ErrInvalidULID is what ParseULID and UnmarshalText return. Its text is fixed so that it never
// carries the value a client sent.
var ErrInvalidULID = errors.New("expected a ULID: 26 characters of Crockford base32 (0-9 and A-Z without I, L, O and U), the first no greater than 7")

var ulidValue = func() (t [256]int8) {
	for i := range t {
		t[i] = -1
	}
	for i := range len(ulidAlphabet) {
		c := ulidAlphabet[i]
		t[c] = int8(i)
		if c >= 'A' {
			t[c+'a'-'A'] = int8(i)
		}
	}
	return
}()

// ParseULID reads 26 characters of Crockford base32 in either case. A text of another length, a
// character outside the alphabet (I, L, O and U are not in it and are not read as other
// characters), or a first character above 7 (the value would not fit 128 bits) is ErrInvalidULID.
func ParseULID(s string) (ULID, error) {
	u, ok := parseULID(s)
	if !ok {
		return ULID{}, ErrInvalidULID
	}
	return u, nil
}

func parseULID(s string) (u ULID, ok bool) {
	if len(s) != ULIDLen || s[0] > '7' {
		return ULID{}, false
	}
	var hi, lo uint64
	for i := range ULIDLen {
		v := ulidValue[s[i]]
		if v < 0 {
			return ULID{}, false
		}
		hi = hi<<5 | lo>>59
		lo = lo<<5 | uint64(v)
	}
	binary.BigEndian.PutUint64(u[:8], hi)
	binary.BigEndian.PutUint64(u[8:], lo)
	return u, true
}

// IsZero reports whether u is the zero ULID, which NewULID never makes: a field left unset.
func (u ULID) IsZero() bool { return u == ULID{} }

// Compare returns -1, 0 or 1 as u sorts before, equal to or after v, which is the order they
// were made in when one App made them.
func (u ULID) Compare(v ULID) int {
	for i := range u {
		if u[i] != v[i] {
			if u[i] < v[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// UUID is the same 128 bits as a uuid.UUID, the form a Postgres uuid column and another system's
// API hold. It is not a version 7 UUID: a ULID has no version or variant bits.
func (u ULID) UUID() uuid.UUID { return uuid.UUID(u) }

// ULIDOf is the ULID of the same 128 bits as a uuid.UUID.
func ULIDOf(u uuid.UUID) ULID { return ULID(u) }

// String returns the 26 characters, in upper case.
func (u ULID) String() string { return string(u.AppendText(make([]byte, 0, ULIDLen))) }

// AppendText appends the 26 characters, in upper case.
func (u ULID) AppendText(b []byte) []byte {
	hi, lo := binary.BigEndian.Uint64(u[:8]), binary.BigEndian.Uint64(u[8:])
	var out [ULIDLen]byte
	for i := range ULIDLen {
		shift := uint(125 - 5*i)
		var v uint64
		switch {
		case shift >= 64:
			v = hi >> (shift - 64)
		case shift > 59:
			v = lo>>shift | hi<<(64-shift)
		default:
			v = lo >> shift
		}
		out[i] = ulidAlphabet[v&31]
	}
	return append(b, out[:]...)
}

// MarshalText writes the 26 characters, in upper case.
func (u ULID) MarshalText() ([]byte, error) { return u.AppendText(make([]byte, 0, ULIDLen)), nil }

// UnmarshalText reads what ParseULID reads, or returns ErrInvalidULID.
func (u *ULID) UnmarshalText(b []byte) error {
	v, ok := parseULID(unsafe.String(unsafe.SliceData(b), len(b)))
	if !ok {
		return ErrInvalidULID
	}
	*u = v
	return nil
}

// Value is what a database driver stores: the identifier as the hyphenated text of a uuid, which a
// Postgres uuid column holds as 16 bytes that sort as the ULID does (ADR 0109).
func (u ULID) Value() (driver.Value, error) { return uuid.UUID(u).String(), nil }

// Scan reads what a uuid column gives: 16 bytes, or the text of a uuid or of a ULID. NULL is an
// error, as a ULID is never absent: read a nullable column into bites.Opt or bites.Null.
func (u *ULID) Scan(src any) error {
	switch v := src.(type) {
	case [16]byte:
		*u = ULID(v)
		return nil
	case []byte:
		if len(v) == 16 {
			copy(u[:], v)
			return nil
		}
		return u.scanText(string(v))
	case string:
		return u.scanText(v)
	case nil:
		return errors.New("a ULID cannot be read from NULL: read a nullable column into bites.Opt[bites.ULID] or bites.Null[bites.ULID]")
	}
	return errors.New("a ULID cannot be read from a value of this type: read a uuid column, or text of 26 characters")
}

func (u *ULID) scanText(s string) error {
	if len(s) == ULIDLen {
		v, ok := parseULID(s)
		if !ok {
			return ErrInvalidULID
		}
		*u = v
		return nil
	}
	var id uuid.UUID
	if err := id.UnmarshalText([]byte(s)); err != nil {
		return errors.New("a ULID cannot be read from this text: it is neither 26 characters of Crockford base32 nor a uuid")
	}
	*u = ULID(id)
	return nil
}

var errULID = &TextError{msg: "expected a ULID: 26 characters of Crockford base32", Rule: RuleType}

// decodeULID is the text decoder of a ULID.
func decodeULID(dst unsafe.Pointer, s string) error {
	v, ok := parseULID(s)
	if !ok {
		return errULID
	}
	*(*ULID)(dst) = v
	return nil
}
