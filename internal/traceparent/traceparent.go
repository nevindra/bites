// Package traceparent reads a W3C traceparent header and encodes a trace in a request's context.
// The root package reads it (Options.TraceContext) and bites/observe answers from it, and neither
// may import the other for it (ADR 0059, ADR 0124).
package traceparent

import (
	"encoding/hex"
	"math/rand/v2"
)

// Fields is a trace context: what observe.Trace holds.
type Fields struct {
	ID     [16]byte
	Span   [8]byte
	Parent [8]byte
	Flags  byte
	State  string
}

// Parse reads a traceparent header value, returning the trace id, the caller's span as Parent and
// the flags, and false when the value is not valid.
func Parse[S string | []byte](s S) (Fields, bool) {
	var t Fields
	if len(s) < 55 || s[2] != '-' || s[35] != '-' || s[52] != '-' {
		return t, false
	}
	var v [1]byte
	if !unhexInto(v[:], s[0:2]) || v[0] == 0xff {
		return t, false
	}
	switch {
	case v[0] == 0 && len(s) != 55:
		return t, false
	case len(s) > 55 && s[55] != '-':
		return t, false
	}
	var f [1]byte
	if !unhexInto(t.ID[:], s[3:35]) || !unhexInto(t.Parent[:], s[36:52]) || !unhexInto(f[:], s[53:55]) {
		return t, false
	}
	if t.ID == ([16]byte{}) || t.Parent == ([8]byte{}) {
		return t, false
	}
	t.Flags = f[0]
	if v[0] != 0 {
		t.Flags &= 0x03
	}
	return t, true
}

// unhexInto decodes lower-case hex digits into dst, which is half as long as s.
func unhexInto[S string | []byte](dst []byte, s S) bool {
	for i := range dst {
		hi, lo := lowerHex(s[2*i]), lowerHex(s[2*i+1])
		if hi < 0 || lo < 0 {
			return false
		}
		dst[i] = byte(hi<<4 | lo)
	}
	return true
}

func lowerHex(c byte) int {
	switch {
	case '0' <= c && c <= '9':
		return int(c - '0')
	case 'a' <= c && c <= 'f':
		return int(c-'a') + 10
	}
	return -1
}

// NewSpan returns a random span id that is not zero, from math/rand/v2's per-thread ChaCha8
// generator: unique enough to tell spans apart, and not a secret.
func NewSpan() [8]byte {
	for {
		if v := rand.Uint64(); v != 0 {
			var id [8]byte
			for i := range id {
				id[i] = byte(v >> (56 - 8*i))
			}
			return id
		}
	}
}

// NewID returns a random trace id that is not zero.
func NewID() [16]byte {
	var id [16]byte
	for id == ([16]byte{}) {
		a, b := rand.Uint64(), rand.Uint64()
		for i := range 8 {
			id[i], id[8+i] = byte(a>>(56-8*i)), byte(b>>(56-8*i))
		}
	}
	return id
}

// Len is the length of the encoding of a trace without its State: the hex digits of ID (32),
// Span (16), Parent (16) and Flags (2). Hex rather than bytes so that a log line slices the ids
// out of it without allocating. State follows.
const Len = 66

// Encode writes the hex of t's ids and flags into b[:Len].
func Encode(b []byte, t *Fields) {
	hex.Encode(b[0:32], t.ID[:])
	hex.Encode(b[32:48], t.Span[:])
	hex.Encode(b[48:64], t.Parent[:])
	hex.Encode(b[64:66], []byte{t.Flags})
}

// Decode is the inverse of Encode followed by State.
func Decode(s string) Fields {
	var t Fields
	var f [1]byte
	unhexInto(t.ID[:], s[0:32])
	unhexInto(t.Span[:], s[32:48])
	unhexInto(t.Parent[:], s[48:64])
	unhexInto(f[:], s[64:66])
	t.Flags, t.State = f[0], s[Len:]
	return t
}
