package idempotency

// NewMemoryForTest is the in-memory store of the middleware with room for a test's keys, so the
// conformance suite of bitetest holds the store the middleware uses by default to the contract it
// states for every Store (ADR 0086, ADR 0090).
func NewMemoryForTest() Store { return newMemory(1000, 1<<20) }
