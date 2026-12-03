package bites

import "encoding/json"

// RawJSON is a JSON value read and written as bytes and described in the API document as T
// (ADR 0084), for a member whose JSON the application owns: a patch of style fields, a batch of
// operations. JSON holds the bytes exactly as sent, or to send; null is accepted and written like
// any value, and a nil JSON is written as null. T is not checked against the bytes, it only
// decides the schema, which allows null. T may be a struct, list, map or scalar, never an
// interface, a pointer or free-form JSON itself (use json.RawMessage for any JSON).
type RawJSON[T any] struct {
	// JSON is the value exactly as it arrived, or the bytes to write. Nil is null on the wire.
	JSON json.RawMessage
	_    [0]T // T for the API document; no data
}

// MarshalJSON writes JSON as it is, or null when it is empty.
func (r RawJSON[T]) MarshalJSON() ([]byte, error) {
	if len(r.JSON) == 0 {
		return []byte("null"), nil
	}
	return r.JSON, nil
}

// UnmarshalJSON keeps a copy of b, null included.
func (r *RawJSON[T]) UnmarshalJSON(b []byte) error {
	r.JSON = append(r.JSON[:0], b...)
	return nil
}
