package bites

import "github.com/nevindra/bites/internal/jsoncodec"

// ServerOnlyError is the error of Socket.Send, of a Topic's publish to its Sockets and of an
// answer's encoding when a tagged union holds a variant its ServerOnly method names (ADR 0083):
// such a variant is never sent to a client. Find it with errors.As. Union is the union's type,
// Variant the tag of the variant that was set, and Field its Go field; Error says all three and
// what to do.
type ServerOnlyError = jsoncodec.ServerOnlyError
