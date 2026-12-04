package auth

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nevindra/bites"
)

// maxEmail is the longest address: 254 bytes, the limit of RFC 5321's path less its brackets, and
// the one the core's validate:"email" holds.
const maxEmail = 254

// errInvalidEmail is what Email's decoders return for text that is not an email address. A client
// never reads it: the 400 of the Input says the field is not a valid value of type auth.Email.
var errInvalidEmail = errors.New("auth: not an email address: one @, a local part of at most 64 characters, and a domain of at least two labels, 254 characters at most")

// Email is an email address that trims and lower-cases itself as it is decoded and refuses what is
// not an address, so sign-up and sign-in store and look up the same form: a field of this type in
// an Input is the address as the accounts table holds it, and a request with " Ada@Example.COM "
// reads "ada@example.com". An address that is not valid, or is over 254 bytes, is a 400 naming the
// field. The zero value is the empty string, which no request can produce.
//
// The check is the core's validate:"email": one @, a local part of 1 to 64 characters of letters,
// digits, dots (none leading, trailing or doubled) and !#$%&'*+-/=?^_`{|}~, and a domain of host
// name labels with at least one dot. A field of type string with that tag takes the same
// addresses, but keeps the case and the spaces the client wrote, which is what this type is for.
// It is documented as a string of format email.
type Email string

// canonical is the form an email is stored and looked up in: without the ASCII white space around
// it, and with the letters A to Z in lower case. Only those letters: strings.ToLower would turn the
// Kelvin sign (U+212A) into a "k" and a dotted capital I (U+0130) into an "i", two characters the
// address check refuses, into a spelling that passes it.
func canonical(e Email) Email {
	s := strings.Trim(string(e), " \t\n\v\f\r")
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return Email(b)
		}
	}
	return Email(s)
}

// UnmarshalText trims and lower-cases text and checks it. A value that is not an address is
// errInvalidEmail and leaves e unchanged.
func (e *Email) UnmarshalText(text []byte) error {
	s := string(canonical(Email(text)))
	if !isEmail(s) {
		return errInvalidEmail
	}
	*e = Email(s)
	return nil
}

// MarshalText writes the address as it is held.
func (e Email) MarshalText() ([]byte, error) { return []byte(e), nil }

// isEmail is the core's check of validate:"email" (a test holds the two together): one '@', a
// local part of 1 to 64 bytes of atext and dots (no leading, trailing or doubled dot), a domain
// that is a host name of at least two labels, 254 bytes at most.
func isEmail(s string) bool {
	if len(s) > maxEmail {
		return false
	}
	at := -1
	for i := 0; i < len(s); i++ {
		if s[i] == '@' {
			if at >= 0 {
				return false
			}
			at = i
		}
	}
	if at < 1 || at > 64 {
		return false
	}
	local, domain := s[:at], s[at+1:]
	if local[0] == '.' || local[len(local)-1] == '.' {
		return false
	}
	for i := 0; i < len(local); i++ {
		c := local[i]
		if c == '.' {
			if local[i-1] == '.' {
				return false
			}
		} else if !isAtext(c) {
			return false
		}
	}
	return strings.Contains(domain, ".") && isHostname(domain)
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func isAtext(c byte) bool {
	if isAlnum(c) {
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '/', '=', '?', '^', '_', '`', '{', '|', '}', '~':
		return true
	}
	return false
}

// isHostname: RFC 1123 labels of letters, digits and '-', 1 to 63 bytes, not starting or ending
// with '-', at most 253 bytes in all. A trailing dot is refused.
func isHostname(s string) bool {
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	start := 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] != '.' {
			c := s[i]
			if !isAlnum(c) && c != '-' {
				return false
			}
			continue
		}
		n := i - start
		if n < 1 || n > 63 || s[start] == '-' || s[i-1] == '-' {
			return false
		}
		start = i + 1
	}
	return true
}

// JSONSchema states the document's description of an Email: a string of format email.
func (Email) JSONSchema() bites.JSONSchema { return bites.JSONSchema{Type: "string", Format: "email"} }

// MarshalJSON writes the address as a JSON string.
func (e Email) MarshalJSON() ([]byte, error) { return json.Marshal(string(e)) }

// UnmarshalJSON reads a JSON string as UnmarshalText reads text.
func (e *Email) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errInvalidEmail
	}
	return e.UnmarshalText([]byte(s))
}
