package bites

// The constraint types of ADR 0021. Each is an ordinary string or integer type that decoding
// checks in every section and the API document states; a handler converts it (string(in.Body.Name))
// and nothing is allocated for it. A value that fails is a 400 naming the field, together with the
// other decoding errors. Any other bound is carried by the application's own named type, in a
// method read at Registration:
//
//	type RoomName string
//	func (RoomName) Length() (min, max int) { return 3, 40 } // characters
//
//	type Guests int
//	func (Guests) Range() (min, max int64) { return 1, 6 }
//
//	type Email string
//	func (e Email) Check() error { ... } // run on each decoded value

// NonEmpty is a string with at least one character. A failure answers "must not be empty", and the
// API document states minLength: 1.
type NonEmpty string

// PositiveInt is an int greater than zero. A failure answers "expected a positive integer"; a
// value that is not a number keeps the int's sentence, "expected an integer".
type PositiveInt int

// PositiveInt64 is an int64 greater than zero, answered as PositiveInt is.
type PositiveInt64 int64
