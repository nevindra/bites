package bites

import (
	"database/sql/driver"
	"uuid"

	"github.com/nevindra/bites/internal/wire"
)

// ULID is a 128-bit identifier written as 26 characters of Crockford base32, whose first 48 bits
// are the time in milliseconds it was made, so ULIDs made by one App sort in the order they were
// made, as bytes, as text and as a Postgres uuid (ADR 0109). It is read from a Path, Query, Header,
// Cookie or JSON body in either case, written in upper case, and described as type string, format
// ulid with its pattern. A text that is not a ULID is a 400 naming the field and saying "expected
// a ULID", which never holds the client's value. It is decoded where it lies and costs no
// allocation.
//
// It is a [16]byte: comparable with ==, a map key, and an item of a list that states Unique. The
// zero ULID, 00000000000000000000000000, is an unset field, and NewULID never returns it. It is
// stored as a Postgres uuid column, through Value and Scan. Make one with NewULID, ParseULID or
// ULIDOf.
type ULID [16]byte

// ErrInvalidULID is the error ParseULID, ULID.UnmarshalText and a text ULID.Scan reads return. Its
// text is fixed, so a Check method may return it and it reaches the client without the client's
// value.
var ErrInvalidULID = wire.ErrInvalidULID

// ParseULID reads 26 characters of Crockford base32 in either case, or returns ErrInvalidULID: for
// another length, a character outside the alphabet (I, L, O and U are not in it), or a first
// character above 7.
func ParseULID(s string) (ULID, error) {
	u, err := wire.ParseULID(s)
	return ULID(u), err
}

// ULIDOf returns the ULID of the same 128 bits as a uuid.UUID, as ULID.UUID is the reverse. The
// bits do not change: a version 7 UUID becomes a ULID whose time is the same 48 bits.
func ULIDOf(u uuid.UUID) ULID { return ULID(u) }

// String returns the 26 characters, in upper case.
func (u ULID) String() string { return wire.ULID(u).String() }

// AppendText appends the 26 characters, in upper case, to b.
func (u ULID) AppendText(b []byte) []byte { return wire.ULID(u).AppendText(b) }

// MarshalText returns the 26 characters, in upper case.
func (u ULID) MarshalText() ([]byte, error) { return wire.ULID(u).MarshalText() }

// UnmarshalText reads what ParseULID reads, or returns ErrInvalidULID and leaves u as it was.
func (u *ULID) UnmarshalText(b []byte) error { return (*wire.ULID)(u).UnmarshalText(b) }

// Compare returns -1, 0 or +1 as u is before, the same as, or after v: the order they were made in.
func (u ULID) Compare(v ULID) int { return wire.ULID(u).Compare(wire.ULID(v)) }

// IsZero reports whether u is the zero ULID, an unset field.
func (u ULID) IsZero() bool { return u == ULID{} }

// UUID returns the same 128 bits as a uuid.UUID. It is not a version 7 UUID: a ULID has no version
// bits.
func (u ULID) UUID() uuid.UUID { return uuid.UUID(u) }

// Value is database/sql/driver.Valuer: the hyphenated uuid text a driver stores, which a Postgres
// uuid column holds as 16 bytes that sort as the ULID does. Use a uuid column: a text column reads
// back, but stores 36 characters.
func (u ULID) Value() (driver.Value, error) { return wire.ULID(u).Value() }

// Scan is database/sql.Scanner: it reads 16 bytes, uuid text or ULID text. NULL is an error saying
// to read a nullable column into Opt[ULID] or Null[ULID].
func (u *ULID) Scan(src any) error { return (*wire.ULID)(u).Scan(src) }
