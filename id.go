package bites

import (
	"context"
	"uuid"

	"github.com/nevindra/bites/internal/idgen"
	"github.com/nevindra/bites/internal/reqctx"
)

// NewID returns a new identifier for a row or a resource an application shows to its clients: a
// version 7 UUID (RFC 9562), a standard library uuid.UUID that every path, query, header, cookie and Form field decodes, every JSON
// body writes as its hyphenated lowercase text, the API document describes as format uuid and a
// Postgres uuid column stores. Its first 48 bits are the time in milliseconds on the clock of
// the app that ctx belongs to ([Now]: the one Options.Clock gave, so a test moves it), so identifiers
// made later sort after identifiers made earlier, in a b-tree index and in a list ordered by id,
// and its other bits are random, so one cannot be guessed from another.
//
// Identifiers made by one app are strictly increasing, also inside one millisecond and also on a
// clock a test never advances, and an app never makes the same one twice. A clock that reads up to
// a second before the last identifier keeps the order; one set back further is trusted, and what
// it makes sorts before. On a ctx that belongs to no app (context.Background, a nil one), NewID is
// uuid.NewV7 on the machine's clock, which keeps the same order on its own.
//
// An identifier states, to the millisecond, when it was made. An application that must not show
// that uses uuid.NewV4 and gives up the order; there is no option for it, because a flag that
// changes what an index holds is one way too many. The zero uuid.UUID is never returned, so
// a field left unset (the Nil UUID) is told from one NewID filled. NewID costs no allocation.
func NewID(ctx context.Context) uuid.UUID {
	if g := idGen(ctx); g != nil {
		return g.New(Now(ctx))
	}
	return uuid.NewV7()
}

// NewULID returns a new ULID for a row or a resource an application shows to its clients that is
// written as 26 characters (ADR 0109): the first 48 bits are the time in milliseconds on the clock
// of the app that ctx belongs to ([Now], so a test moves it), then a 16-bit counter and 64 random
// bits. It orders, is made and is guaranteed exactly as [NewID] is: strictly increasing within
// one app also inside one millisecond and on a clock a test never advances, never the zero ULID,
// no allocation, and the same count and clock as the UUIDs the app makes. On a ctx that belongs to
// no app (context.Background, a nil one) it is the bits of uuid.NewV7 on the machine's clock, a
// ULID that sorts by time and is no less valid, which keeps its order on its own.
//
// Choose a ULID or a UUID by how the identifier is shown, never by a flag: see ADR 0109.
func NewULID(ctx context.Context) ULID {
	if g := idGen(ctx); g != nil {
		return ULID(g.ULID(Now(ctx)))
	}
	return ULID(uuid.NewV7())
}

// idGen is the generator of the app ctx belongs to, or nil.
func idGen(ctx context.Context) *idgen.Gen {
	if ctx == nil {
		return nil
	}
	if c := reqctx.Of(ctx); c != nil {
		return c.IDs()
	}
	if a := serviceApp(ctx); a != nil {
		return a.IDs
	}
	return nil
}
