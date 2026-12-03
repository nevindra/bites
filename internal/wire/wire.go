// Package wire holds the foundations that the JSON codec, the text decoders and the public
// package share: the presence types Opt and Null (ADR 0041), the naming rules that turn Go
// names into wire names (ADR 0011), the per-request text Slab (ADR 0008), the allocation-free
// query iterator and the per-type text decoders (ADR 0042), whose errors are the client-facing
// messages of ADR 0012.
//
// Everything here is either run once at Registration (naming, CompileText) or built to cost
// no allocation per request (Slab, EachQuery, the compiled TextDecoders). The root package
// declares the value types an application holds (Opt, Null, Date, ULID...) as types of its own,
// so that go doc lists their methods; the decoders know them by package path and name
// (PublicPath), and the types of the same names here are their twins for this tree's tests.
//
// The package imports the standard library only (ADR 0006).
package wire
