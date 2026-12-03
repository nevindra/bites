// Package testulid holds a ULID type of a package other than the core's, as github.com/oklog/ulid
// is, for the tests of how the app tells it apart from bites.ULID (ADR 0109). Its import path
// names ulid, which is how the app tells such a type.
package testulid

import "errors"

// ULID is 16 bytes written as 32 hex digits, which is not what a ULID is written as.
type ULID [16]byte

// UnmarshalText reads 32 characters.
func (u *ULID) UnmarshalText(b []byte) error {
	if len(b) != 32 {
		return errors.New("testulid: not 32 characters")
	}
	return nil
}

// MarshalText writes 32 zeros.
func (u ULID) MarshalText() ([]byte, error) { return []byte("00000000000000000000000000000000"), nil }
