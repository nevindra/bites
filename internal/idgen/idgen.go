// Package idgen makes version 7 UUIDs (RFC 9562) on a clock the caller gives, so a test that
// moves a fake clock gets the identifiers that clock would have made (ADR 0109).
package idgen

import (
	"crypto/rand"
	"sync"
	"time"
	"uuid"
)

// backStep is how far the clock may read behind the last identifier before the generator trusts
// the clock again, in milliseconds. A smaller step back is a clock read twice in a millisecond or
// nudged by a time service, and the generator keeps the order; a larger one is a clock that was
// set back on purpose, and keeping to the last identifier would write times that never were.
const backStep = 1000

// Gen makes identifiers that sort in the order they were made, whatever the clock reads. The
// zero value is ready and Gen is safe for concurrent use; an App keeps one, so the order holds
// across its requests and its services.
type Gen struct {
	mu  sync.Mutex
	ms  uint64 // the millisecond of the last identifier, which may run ahead of the clock
	seq uint16 // its 12-bit counter
}

// tick takes the next (millisecond, counter) pair for an identifier made at now, with the random
// bytes the identifier's tail is made of. The counter starts at a random value under 2048 in each
// new millisecond, so the first identifier does not tell how many were made before it, and when
// it passes 4095 the identifier takes the next millisecond, so the order never breaks.
func (g *Gen) tick(now time.Time) (ms uint64, seq uint16, r [10]byte) {
	rand.Read(r[:])
	ms = uint64(now.UnixMilli())
	g.mu.Lock()
	switch {
	case ms > g.ms || g.ms-ms > backStep:
		g.ms, g.seq = ms, (uint16(r[8])<<8|uint16(r[9]))&0x7ff
	case g.seq == 0xfff:
		g.ms, g.seq = g.ms+1, 0
	default:
		g.seq++
	}
	ms, seq = g.ms, g.seq
	g.mu.Unlock()
	return
}

// New returns the version 7 UUID at the instant now: 48 bits of Unix milliseconds, the 12-bit
// counter of tick, and 62 random bits.
func (g *Gen) New(now time.Time) uuid.UUID {
	ms, seq, r := g.tick(now)
	var u uuid.UUID
	put48(u[:], ms)
	u[6] = 0x70 | byte(seq>>8)
	u[7] = byte(seq)
	copy(u[8:], r[:8])
	u[8] = u[8]&0x3f | 0x80
	return u
}

// ULID returns the 128 bits of a ULID at the instant now: 48 bits of Unix milliseconds, the
// counter of tick in the next 16 bits, and 64 random bits. A ULID has no version or variant bits,
// so the counter takes whole bytes, and the same Gen orders it with the UUIDs it makes.
func (g *Gen) ULID(now time.Time) [16]byte {
	ms, seq, r := g.tick(now)
	var u [16]byte
	put48(u[:], ms)
	u[6] = byte(seq >> 8)
	u[7] = byte(seq)
	copy(u[8:], r[:8])
	return u
}

func put48(b []byte, ms uint64) {
	b[0], b[1], b[2], b[3], b[4], b[5] = byte(ms>>40), byte(ms>>32), byte(ms>>24), byte(ms>>16), byte(ms>>8), byte(ms)
}
