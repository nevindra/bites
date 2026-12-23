package bites

import (
	"context"
	"crypto/subtle"
	"database/sql/driver"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"
	"uuid"

	"github.com/nevindra/bites/internal/idgen"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/internal/wire"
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
// text is fixed, so an error that wraps it may reach the client without the client's value.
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

// Date is a calendar date: a year, a month and a day with no time of day and no zone (ADR 0042).
// It is read from YYYY-MM-DD in a path, query, header, cookie or Form field and a JSON body, written the same way, and described
// as type string, format date. A text that is not a calendar day (a timestamp, 2026-02-30, a year
// outside 1 to 9999, 2026-1-3) is a 400 saying "expected a date as YYYY-MM-DD", which never holds
// the client's value. It is decoded where it lies and costs no allocation.
//
// The zero Date is 0001-01-01, as the zero time.Time is that day. A Date is comparable with ==.
// It has no instant, so there is no Time method: In names the zone when one is needed, and month
// arithmetic goes through In and time.Time.AddDate, where the choice is visible. Make one with
// NewDate, DateOf or ParseDate.
type Date struct{ d wire.Date }

// ErrInvalidDate is the error NewDate, ParseDate, Date.AddDays and Date.UnmarshalText return. Its
// text, "expected a date as YYYY-MM-DD", is fixed, so an error that wraps it may reach the client
// without the client's value.
var ErrInvalidDate = wire.ErrInvalidDate

// NewDate returns the Date of a year (1 to 9999), a month and a day, or ErrInvalidDate for a day
// that does not exist. Nothing is normalised: NewDate(2026, 2, 30) is an error, where time.Date
// would answer 2 March.
func NewDate(year int, month time.Month, day int) (Date, error) {
	d, err := wire.NewDate(year, month, day)
	return Date{d}, err
}

// DateOf returns the calendar day t falls on in t's own location: 01:00 on the 3rd in Jakarta is
// the 3rd, though it is the 2nd in UTC. A year outside 1 to 9999 gives the zero Date.
func DateOf(t time.Time) Date { return Date{wire.DateOf(t)} }

// ParseDate reads YYYY-MM-DD, or returns ErrInvalidDate. A timestamp is an error, not its day.
func ParseDate(s string) (Date, error) {
	d, err := wire.ParseDate(s)
	return Date{d}, err
}

// Year returns the year, 1 to 9999.
func (d Date) Year() int { return d.d.Year() }

// Month returns the month.
func (d Date) Month() time.Month { return d.d.Month() }

// Day returns the day of the month, 1 to 31.
func (d Date) Day() int { return d.d.Day() }

// In returns midnight at the start of d in loc, or in UTC when loc is nil.
func (d Date) In(loc *time.Location) time.Time { return d.d.In(loc) }

// IsZero reports whether d is the zero Date, 0001-01-01.
func (d Date) IsZero() bool { return d.d.IsZero() }

// Before reports whether d is earlier than u.
func (d Date) Before(u Date) bool { return d.d.Before(u.d) }

// After reports whether d is later than u.
func (d Date) After(u Date) bool { return d.d.After(u.d) }

// Equal reports whether d and u are the same day, as d == u does.
func (d Date) Equal(u Date) bool { return d.d.Equal(u.d) }

// Compare returns -1, 0 or +1 as d is before, the same as, or after u.
func (d Date) Compare(u Date) int { return d.d.Compare(u.d) }

// AddDays returns the date n days after d, before it when n is negative. A result outside
// 0001-01-01 to 9999-12-31 is ErrInvalidDate, not a panic, since n may come from a client.
func (d Date) AddDays(n int) (Date, error) {
	v, err := d.d.AddDays(n)
	return Date{v}, err
}

// Sub returns the number of days from u to d, positive when d is later, so a due date's lateness
// is today.Sub(due).
func (d Date) Sub(u Date) int { return d.d.Sub(u.d) }

// String returns YYYY-MM-DD.
func (d Date) String() string { return d.d.String() }

// AppendText appends YYYY-MM-DD to b, as MarshalText writes it.
func (d Date) AppendText(b []byte) []byte { return d.d.AppendText(b) }

// MarshalText returns YYYY-MM-DD.
func (d Date) MarshalText() ([]byte, error) { return d.d.MarshalText() }

// UnmarshalText reads YYYY-MM-DD, or returns ErrInvalidDate and leaves d as it was.
func (d *Date) UnmarshalText(b []byte) error { return d.d.UnmarshalText(b) }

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

// Opt is a value that may be absent (ADR 0041): the zero Opt is absent, Some(v) is present, and
// OptOf(p) is absent for a nil p. It is a field type, in a field of an Input and in an
// Output, where an absent Opt is left out of the JSON; as a list element or a map value it is
// refused, since absence means nothing there. Opt[Null[T]] is the PATCH field: absent leaves the
// stored value, null clears it. It is comparable when T is. In the API document an Opt field is
// not required.
//
// Outside the app's codec (encoding/json, encoding/json/v2, and so a cache, a sealed value or
// an outgoing request) a present Opt is the JSON of its value and an absent one is null: tag the
// field `json:",omitzero"` to leave it out instead. An Opt[Null[T]] needs that tag to keep absent
// apart from null. Do not embed an Opt in a struct: its JSON methods would become the struct's.
type Opt[T any] struct {
	// The value comes first and the flag second: the decoders read both offsets by field index
	// and write a request's value in place, with no reflect call per request.
	value T
	set   bool
}

// Some returns an Opt that is present and holds v.
func Some[T any](v T) Opt[T] { return Opt[T]{value: v, set: true} }

// OptOf returns an Opt that is absent when p is nil and holds a copy of *p otherwise; a pointer
// to the zero value is present. It is for the boundary with a service that speaks *T, and Opt.Ptr
// is the way back; an Input still cannot hold a pointer (ADR 0041).
func OptOf[T any](p *T) Opt[T] {
	if p == nil {
		return Opt[T]{}
	}
	return Opt[T]{value: *p, set: true}
}

// Get returns the value and whether it was sent. When it was not, the value is T's zero.
func (o Opt[T]) Get() (T, bool) {
	if !o.set {
		var zero T
		return zero, false
	}
	return o.value, true
}

// IsSet reports whether the value was sent.
func (o Opt[T]) IsSet() bool { return o.set }

// Or returns the value, or def when it was not sent.
func (o Opt[T]) Or(def T) T {
	if o.set {
		return o.value
	}
	return def
}

// Ptr returns nil when the value was not sent, and a pointer to a copy of it otherwise. The copy
// is the caller's: writing through it changes nothing in the Opt.
func (o Opt[T]) Ptr() *T {
	if !o.set {
		return nil
	}
	v := o.value
	return &v
}

// Set makes o present and holding v, even when v is T's zero. It is for code that fills an Opt
// through reflection, such as modules/config and modules/pg, which cannot call the generic Some
// for a type known only at run time (reflect.Value.Addr().MethodByName("Set")) and, as modules,
// use the exported API only (ADR 0070). Application code builds an Opt with Some or OptOf.
func (o *Opt[T]) Set(v T) {
	o.value = v
	o.set = true
}

// MarshalJSON writes the value's JSON, or null when the Opt is absent. It is for encoding/json and
// encoding/json/v2; the app's own codec does not call it and leaves an absent Opt out. A nil slice
// is written [] and a nil map {}, as that codec writes them. A value whose JSON is null anyway (a
// nil pointer or a nil any) reads back as an absent Opt.
func (o Opt[T]) MarshalJSON() ([]byte, error) {
	if !o.set {
		return []byte("null"), nil
	}
	return presenceJSON(&o.value)
}

// UnmarshalJSON reads a value into a present Opt, by encoding/json's rules. null leaves the Opt
// absent, except in an Opt[Null[T]], where it is a present null. On an error o is left as it was.
func (o *Opt[T]) UnmarshalJSON(b []byte) error {
	var v T
	if string(b) == "null" {
		_, o.set = any(&v).(presentNull)
		o.value = v
		return nil
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	o.value, o.set = v, true
	return nil
}

// IsZero reports whether the Opt is absent, which is what `json:",omitzero"` leaves out.
func (o Opt[T]) IsZero() bool { return !o.set }

// String prints the value, or "<absent>".
func (o Opt[T]) String() string {
	if !o.set {
		return "<absent>"
	}
	return fmt.Sprint(o.value)
}

// GoString prints a form that reads back as the Go that made it: bites.Some(v), or the zero Opt.
func (o Opt[T]) GoString() string {
	if !o.set {
		return fmt.Sprintf("%T{}", o)
	}
	return fmt.Sprintf("bites.Some(%#v)", o.value)
}

// Null is a value that may be sent as null (ADR 0041): the zero Null is null, which is also what
// the decoder leaves for a JSON null, and NonNull(v) holds a value. A required field sent as null
// is a 400 unless its type is Null; a Null in Path, Query, Header or Cookie is refused, since text
// has no null. In an Output a null Null is written as null. It is comparable when T is.
// encoding/json and encoding/json/v2 read and write it the same way: null, or the value's JSON.
// Do not embed a Null in a struct: its JSON methods would become the struct's.
type Null[T any] struct {
	value T
	valid bool
}

// NonNull returns a Null that holds v. There is no constructor for the null: the zero Null is it.
func NonNull[T any](v T) Null[T] { return Null[T]{value: v, valid: true} }

// NullOf returns the null when p is nil and a Null holding a copy of *p otherwise; a pointer to
// the zero value is not null. It is for the boundary with a service that speaks *T, and Null.Ptr
// is the way back; an Input still cannot hold a pointer (ADR 0041). It makes a null or a value,
// never an absent Opt: for a PATCH's Opt[Null[T]], Some(NullOf(p)) says a nil p clears the value,
// and where a nil p means leave it alone, leave the Opt zero.
func NullOf[T any](p *T) Null[T] {
	if p == nil {
		return Null[T]{}
	}
	return Null[T]{value: *p, valid: true}
}

// Get returns the value, and false when it is null. When null, the value is T's zero.
func (n Null[T]) Get() (T, bool) {
	if !n.valid {
		var zero T
		return zero, false
	}
	return n.value, true
}

// IsNull reports whether the value is null.
func (n Null[T]) IsNull() bool { return !n.valid }

// Ptr returns nil when the value is null, and a pointer to a copy of it otherwise. The copy is
// the caller's: writing through it changes nothing in the Null. NullOf is the way back. In an
// Opt[Null[T]], Opt.Ptr gives a *Null[T] that is nil when the field was not sent; a nil from this
// Ptr is a null that was sent, so ask the Opt first where the two differ.
func (n Null[T]) Ptr() *T {
	if !n.valid {
		return nil
	}
	v := n.value
	return &v
}

// MarshalJSON writes the value's JSON, or null when the Null is null. A nil slice is written [] and
// a nil map {}, as the app's codec writes them. A value whose JSON is null anyway (a nil pointer
// or a nil any) reads back as the null.
func (n Null[T]) MarshalJSON() ([]byte, error) {
	if !n.valid {
		return []byte("null"), nil
	}
	return presenceJSON(&n.value)
}

// UnmarshalJSON reads null into the zero Null and anything else into a valid one, by
// encoding/json's rules. On an error n is left as it was.
func (n *Null[T]) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*n = Null[T]{}
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n.value, n.valid = v, true
	return nil
}

// IsZero reports whether the value is null, which is what `json:",omitzero"` leaves out.
func (n Null[T]) IsZero() bool { return !n.valid }

// presentNull marks a *Null[T], so an Opt that reads null knows it holds one.
type presentNull interface{ presenceNull() }

func (*Null[T]) presenceNull() {}

// presenceJSON is encoding/json's JSON of a held value, except that a nil slice or map is written
// empty: null would read back as an absent Opt or a null Null. A type with a JSON method of its
// own, json.RawMessage among them, writes what it writes.
func presenceJSON[T any](p *T) ([]byte, error) {
	b, err := json.Marshal(p)
	if err != nil || string(b) != "null" {
		return b, err
	}
	v := reflect.ValueOf(p).Elem()
	if _, own := any(p).(json.Marshaler); own || v.Type() == reflect.TypeFor[json.RawMessage]() {
		return b, nil
	}
	switch {
	case v.Kind() == reflect.Map && v.IsNil():
		return []byte("{}"), nil
	case v.Kind() == reflect.Slice && v.IsNil() && v.Type().Elem().Kind() == reflect.Uint8:
		return []byte(`""`), nil
	case v.Kind() == reflect.Slice && v.IsNil():
		return []byte("[]"), nil
	}
	return b, nil
}

// String prints the value, or "null".
func (n Null[T]) String() string {
	if !n.valid {
		return "null"
	}
	return fmt.Sprint(n.value)
}

// GoString prints a form that reads back as the Go that made it: bites.NonNull(v), or the zero
// Null.
func (n Null[T]) GoString() string {
	if !n.valid {
		return fmt.Sprintf("%T{}", n)
	}
	return fmt.Sprintf("bites.NonNull(%#v)", n.value)
}

// Secrets and keys (ADR 0108): the two types an application keeps a credential in. A Secret is a
// string that cannot be printed by accident; a Key is the 32 random bytes the framework's sealing
// and signing take. Both read themselves from text, so a settings struct loaded by modules/config
// holds them as fields and a wrong value is refused when the settings load, not on the first
// request that needs it.

// secretMask is what a Secret prints as, whatever the verb and whatever prints it.
const secretMask = "[secret]"

// Secret is a value that must not reach a log, an error or an answer: a shared token, an API key,
// a database URL with its password. It holds its text in an unexported field, so string(s) does
// not compile, and it prints as [secret] under every fmt verb, in slog attributes, and in JSON
// and text encodings; the one way to read it is Reveal, a call a reader and a search can find. The
// zero Secret is empty: Reveal returns "" and APIKey and BearerToken refuse it.
//
// A Secret is a plain value and may be compared with ==, which compares the text byte by byte: to
// check a request's credential against one, use APIKey or BearerToken, which compare in constant
// time, and not ==.
//
//	token := bites.BearerToken(settings.Token) // Token is a bites.Secret
type Secret struct {
	s string
}

// NewSecret makes a Secret holding s. An empty s makes the zero Secret.
func NewSecret(s string) Secret { return Secret{s: s} }

// Reveal returns the text of the Secret: the one place it leaves the type. Call it where the value
// is used (the Authorization header of an outgoing request, the password of a connection) and
// keep the result out of logs and errors.
func (s Secret) Reveal() string { return s.s }

// String is "[secret]", so a Secret printed with %s or %v shows nothing.
func (s Secret) String() string { return secretMask }

// GoString is "[secret]", so %#v shows nothing either.
func (s Secret) GoString() string { return secretMask }

// Format writes "[secret]" under every verb, including %x and %q, which would otherwise reach the
// text of a struct with a String method through its fields.
func (s Secret) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(secretMask)) }

// LogValue is "[secret]", so a Secret in a slog attribute is logged as nothing.
func (s Secret) LogValue() slog.Value { return slog.StringValue(secretMask) }

// MarshalJSON writes the JSON string "[secret]": a Secret in a struct that is encoded for an
// answer or a log never writes its text.
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + secretMask + `"`), nil }

// MarshalText writes "[secret]", as MarshalJSON does.
func (s Secret) MarshalText() ([]byte, error) { return []byte(secretMask), nil }

// UnmarshalText sets the Secret to text, which is how modules/config fills a settings field from
// the environment, and how a JSON or text decoder fills one from a value that is the secret
// itself. It refuses "[secret]", the text every Secret writes: a Secret is never written, so a
// value read back from a cache, a job or a file holds no secret, and the read fails instead of
// handing out the mask. A setting that is truly "[secret]" is refused too.
func (s *Secret) UnmarshalText(text []byte) error {
	if string(text) == secretMask {
		return errors.New(`"` + secretMask + `" is what a Secret writes, not its value: a Secret is never written, so read it from the settings, or keep its text in a field of type string (Reveal) if it must be stored`)
	}
	s.s = string(text)
	return nil
}

// Key is 32 random bytes: what a seal.Signer, a seal.Sealer and a session.Sessions are made from. It is written in
// settings as 64 hexadecimal characters or as base64 (openssl rand -hex 32, openssl rand -base64
// 32), which UnmarshalText and ParseKey decode and check, so a key of the wrong length or all
// zeros is refused where the settings load and not when the first link is signed. Generate one
// with crypto/rand and keep it outside the source, as any secret.
//
// The zero Key is all zeros, a placeholder: seal.NewSigner, seal.NewSealer and session.NewSessions refuse it. It
// prints as [key] under %v, %s, %x and %#v, so a log that holds one shows nothing.
type Key [32]byte

// keyMask is what a Key prints as.
const keyMask = "[key]"

// String is "[key]".
func (k Key) String() string { return keyMask }

// GoString is "[key]".
func (k Key) GoString() string { return keyMask }

// Format writes "[key]" under every verb, including %x, which would otherwise print the bytes of
// a Stringer's text.
func (k Key) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(keyMask)) }

// LogValue is "[key]", so a Key in a slog attribute is logged as nothing.
func (k Key) LogValue() slog.Value { return slog.StringValue(keyMask) }

// MarshalJSON writes the JSON string "[key]": a Key in a struct that is encoded for an answer, a
// log or a debug dump never writes its bytes (a [32]byte would otherwise encode as 32 numbers).
func (k Key) MarshalJSON() ([]byte, error) { return []byte(`"` + keyMask + `"`), nil }

// MarshalText writes "[key]", as MarshalJSON does. A Key read back from it is refused by
// UnmarshalText: a key is never written, only read from the settings.
func (k Key) MarshalText() ([]byte, error) { return []byte(keyMask), nil }

// UnmarshalText sets the Key from 64 hexadecimal characters or from base64 of 32 bytes (standard
// or URL alphabet, padded or not). The error names what is wrong and never holds the value. A key
// of all zeros is refused as a placeholder.
func (k *Key) UnmarshalText(text []byte) error {
	v, err := ParseKey(string(text))
	if err != nil {
		return err
	}
	*k = v
	return nil
}

// ParseKey reads a Key from 64 hexadecimal characters or from base64 of 32 bytes (standard or URL
// alphabet, padded or not), as UnmarshalText does. It returns an error, naming what to write,
// for a text that is neither, for one that decodes to another length, and for one that decodes to
// all zeros. The error never holds the text.
func ParseKey(s string) (Key, error) {
	var k Key
	var raw []byte
	var err error
	switch {
	case s == "":
		return k, errors.New("bites: the key is empty: write 64 hexadecimal characters or base64 of 32 random bytes (openssl rand -hex 32)")
	case len(s) == 64 && isHexString(s):
		raw, err = hex.DecodeString(s)
	default:
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if raw, err = enc.DecodeString(s); err == nil {
				break
			}
		}
	}
	if err != nil {
		return k, fmt.Errorf("bites: the key is not 64 hexadecimal characters or base64 (it has %d characters): generate one with openssl rand -hex 32", len(s))
	}
	if len(raw) != len(k) {
		return k, fmt.Errorf("bites: the key decodes to %d bytes; a key is %d random bytes, written as 64 hexadecimal characters or as base64 (openssl rand -hex 32)", len(raw), len(k))
	}
	copy(k[:], raw)
	if k.isZero() {
		return Key{}, errors.New("bites: the key is all zeros, a placeholder and not a key: generate 32 random bytes (openssl rand -hex 32)")
	}
	return k, nil
}

func (k Key) isZero() bool { return subtle.ConstantTimeCompare(k[:], make([]byte, len(k))) == 1 }

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

// checkKeys is the check seal.NewSigner and seal.NewSealer share on their keys: at least one, none all
// zeros, no two the same. It returns the first mistake as a sentence naming the key by its
// position, or "".
func checkKeys(keys []Key) string {
	if len(keys) == 0 {
		return "no key is given: give at least one Key (32 random bytes, kept outside the source), from bites.ParseKey or a bites.Key field of the settings"
	}
	for i, k := range keys {
		if k.isZero() {
			return fmt.Sprintf("key %d is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand (openssl rand -hex 32)", i+1)
		}
		for j := range i {
			if subtle.ConstantTimeCompare(k[:], keys[j][:]) == 1 {
				return fmt.Sprintf("key %d is the same key as key %d", i+1, j+1)
			}
		}
	}
	return ""
}

// JSONSchema is the shape of a type that writes or reads its own JSON, declared once with
// JSONSchemaOf or, for a type of the app's own, by a method func() JSONSchema named JSONSchema
// on the type (ADR 0076). The codec cannot see inside such a type, so the app says what it is once
// and the API document states it wherever the type appears. The type's own methods still decide
// what is valid: the schema states and does not enforce. The zero JSONSchema has no Type and is
// refused by Check.
type JSONSchema struct {
	// Type is the JSON type: "string", "number", "integer", "boolean", "object" or "array", or
	// "any" for a value that is free-form JSON, described as {}. Leave empty when using Types or OneOf.
	Type string
	// Types lists several JSON Schema types the value may have ("string", "number", "integer",
	// "boolean", "object", "array" or "null"), written as an OpenAPI 3.1 type array such as
	// ["number", "string"]. Needs at least two distinct valid types; setting both Type and Types
	// is refused. The zero value (nil) uses Type or OneOf.
	Types []string
	// OneOf lists alternative schemas the value may match, written as JSON Schema "oneOf". Needs
	// at least two schemas, each checked by the same rules as a top-level JSONSchema, and cannot
	// be combined with Type, Types, Enum, Format, Properties, Open or Items. The zero value (nil)
	// states no alternatives.
	OneOf []JSONSchema
	// Enum lists the fixed values the schema allows, written as JSON Schema "enum". Each value
	// must match Type or Types (string, integer, number, boolean or null, with no duplicates) and
	// cannot be combined with OneOf, Properties, Open, Items or Type "any". Named Go scalar values
	// such as type Theme string constants are normalized to their underlying JSON scalar. A named
	// type whose JSONSchema sets Enum is emitted once under components.schemas so every field and
	// parameter references it. The zero value (nil) states no fixed set of values.
	Enum []any
	// Format is the OpenAPI format of a "string", "number" or "integer" type. Empty states none.
	Format string
	// Nullable says the type's own methods can write null (or read it), so the document allows
	// null beside Type or Types: in a response, and on a member or an element nested in a
	// request's value (never on the value itself, where a null is refused before the type's method
	// is asked). Refused when Types already includes "null".
	Nullable bool
	// Properties are the members an "object" has, each with its own schema, in the order the
	// document lists them. Empty for an object whose members are not stated, described as a bare
	// "object". When it is set, Open says whether members beyond these may appear.
	Properties []JSONProperty
	// Open says an "object" with Properties may carry members that are not listed, which the
	// document states as additionalProperties: true, as for a type that keeps every field a client
	// sent. False states additionalProperties: false: the listed members are all there are. It is
	// only for an object with Properties.
	Open bool
	// Items is the schema of each element of an "array". Nil leaves the elements unstated.
	Items *JSONSchema
}

// JSONProperty is one named member of a JSONSchema of Type "object".
type JSONProperty struct {
	// Name is the member's name on the wire, as the type's own methods write it.
	Name string
	// Schema is the shape of its value.
	Schema JSONSchema
	// Required says a value of the type always has the member.
	Required bool
}

// Check returns what is wrong with s, or nil: the same rules a schema given by JSONSchemaOf or a
// JSONSchema method is held to at Registration, for a program that builds a schema. A message names a property by its path
// from s, such as properties "meta.tags".
func (s JSONSchema) Check() error { return s.wire().Check() }

// wire is s as the codec and the API document read it.
func (s JSONSchema) wire() wire.JSONSchema { return wire.SchemaFrom(reflect.ValueOf(s)) }

// ServerOnlyError is the error of Socket.Send, of a Topic's publish to its Sockets and of an
// answer's encoding when a tagged union holds a variant its ServerOnly method names (ADR 0083):
// such a variant is never sent to a client. Find it with errors.As. Union is the union's type,
// Variant the tag of the variant that was set, and Field its Go field; Error says all three and
// what to do.
type ServerOnlyError = jsoncodec.ServerOnlyError
