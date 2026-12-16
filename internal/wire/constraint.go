package wire

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"unicode/utf8"
	"unsafe"
)

// The rules of ADR 0021 are tags of the field (validate, pattern), parsed by ParseFieldRules
// into a Constraint, read once at Registration. The three types below are the bounds common
// enough to name as types, so a field needs no tag for them. Each is an ordinary string or integer
// type, so a handler reads it with a conversion and nothing is allocated for it.

// NonEmpty is a string with at least one character.
type NonEmpty string

// PositiveInt is an int greater than zero.
type PositiveInt int

// PositiveInt64 is an int64 greater than zero.
type PositiveInt64 int64

// The rule codes of ADR 0012: the "rule" member of an entry in the 400's errors list, so a client
// can translate a message without parsing it. RuleLength, RuleRange, RuleItems and RuleMembers also carry "min" and "max"; RuleMultiple carries "multiple".
const (
	RuleType     = "type"
	RuleRequired = "required"
	RuleLength   = "length"
	RuleRange    = "range"
	RuleNonEmpty = "nonempty"
	RulePositive = "positive"
	RuleValues   = "values"
	RuleReadOnly = "readonly"
	RuleItems    = "items"
	RulePattern  = "pattern"
	RuleMultiple = "multiple"
	RuleMembers  = "members"
	RuleUnique   = "unique"
)

// RuleFormat (format.go) is the rule code of a value that is not of its field's checked format.

// ConstraintKind says which check a constraint type makes.
type ConstraintKind uint8

const (
	// ConNone: the type is not a constraint type.
	ConNone ConstraintKind = iota
	// ConLength: a string whose length in characters is within MinLen and MaxLen.
	ConLength
	// ConMin: an integer of at least MinInt (unless NoMin), and at most MaxInt when HasMax.
	ConMin
	// ConPattern: a string that matches Pat, with no bound on its length. A string field with a
	// length and a pattern is ConLength with Pat set.
	ConPattern
	// ConFormat: a string of the checked format in Fmt, with no bound on its length and no Pat.
	ConFormat
	// ConFloat: a number of at least MinF (unless NoMin) and at most MaxF (unless !HasMax).
	ConFloat
)

// Constraint is what a field's rules (or a constraint type: NonEmpty, PositiveInt) demand of a
// value, and the sentence a client is told when a value falls short. It is built once at
// Registration.
type Constraint struct {
	Kind           ConstraintKind
	MinLen, MaxLen int   // ConLength; MaxLen is -1 when there is no upper bound
	MinInt, MaxInt int64 // ConMin; MaxInt counts only when HasMax
	HasMax         bool
	NoMin          bool // ConMin: the lower bound is the base type's own minimum, so there is none to state
	// Unsigned says a ConMin constraint is of an unsigned integer: a value is checked with OKUint,
	// MinInt is 0 or more (and 0 is the type's own minimum, stated by no rule), and MaxInt and
	// MulInt are at most math.MaxInt64.
	Unsigned   bool
	Message    string
	Rule       string      // the rule code of ADR 0012
	Pat        *Pattern    // a string's pattern tag, nil when it has none
	Fmt        *FormatRule // a string's checked format (validate:"email"), nil when it has none
	MinF, MaxF float64     // ConFloat: the bounds as the author wrote them, for the document and the sentence
	loF, hiF   float64     // ConFloat: the bounds a stored value is compared with (float32 rounds them)

	// ExMin and ExMax say that MinF or MaxF is an exclusive bound (gt or lt), so a value equal to
	// it fails. They are for ConFloat only.
	ExMin, ExMax bool
	// MulInt is the step a ConMin value must be a multiple of, and MulF the step of a ConFloat
	// value, both 0 when the field has no multipleof. MulMessage is the sentence for a value that
	// is in range and not a multiple.
	MulInt     int64
	MulF       float64
	MulMessage string
	mulF       float64 // the step a stored value is compared with (float32 rounds it)
	mulEps     float64 // the relative tolerance of a float multiple
}

// FloatBounds returns the "min" and "max" of a float range, with -Inf or +Inf for a side the
// type does not bound (ADR 0021): the 400 leaves that side out.
func (c *Constraint) FloatBounds() (lo, hi float64) {
	lo, hi = c.MinF, c.MaxF
	if c.NoMin {
		lo = math.Inf(-1)
	}
	if !c.HasMax {
		hi = math.Inf(1)
	}
	return lo, hi
}

// OKFloat reports whether v, the value as it is stored (a float32's value widened), satisfies a
// ConFloat constraint.
func (c *Constraint) OKFloat(v float64) bool {
	return c.InRangeFloat(v) && (c.MulF == 0 || multipleOfFloat(v, c.mulF, c.mulEps))
}

// InRangeFloat reports whether v is within the bounds of a ConFloat constraint, leaving its
// MultipleOf aside: an inclusive bound admits its own value, an exclusive one does not.
func (c *Constraint) InRangeFloat(v float64) bool {
	if !c.NoMin && (v < c.loF || c.ExMin && v == c.loF) {
		return false
	}
	return !c.HasMax || (v < c.hiF || !c.ExMax && v == c.hiF)
}

// multipleOfFloat reports whether v is a whole multiple of m. A float cannot hold 0.3 or 0.1
// exactly, so v/m is compared with the nearest whole number and the two may differ by a few
// units in the last place (eps, relative to that number) and still be a multiple: 0.3 is a
// multiple of 0.1 although 0.3/0.1 is 2.9999999999999996. Zero is a multiple of everything and
// only zero is within reach of the whole number 0. Above 2^50 steps every float passes, since
// the spacing of floats there is wider than the step.
func multipleOfFloat(v, m, eps float64) bool {
	q := v / m
	if math.IsInf(q, 0) {
		return true
	}
	r := math.Round(q)
	if r == 0 {
		return v == 0
	}
	return math.Abs(q-r) <= eps*math.Abs(r)
}

// Bounds returns the "min" and "max" a client is told with the rule, and whether the rule has any.
// A side the type does not bound is math.MinInt64 or math.MaxInt64, which the 400 leaves out
// (ADR 0021): a bound equal to the base type's own limit is not a bound.
func (c *Constraint) Bounds() (lo, hi int64, ok bool) {
	switch c.Rule {
	case RuleLength:
		hi = int64(c.MaxLen)
		if c.MaxLen < 0 {
			hi = math.MaxInt64
		}
		return int64(c.MinLen), hi, true
	case RuleRange:
		lo, hi = c.MinInt, c.MaxInt
		if c.NoMin || c.Unsigned && c.MinInt == 0 {
			lo = math.MinInt64
		}
		if !c.HasMax {
			hi = math.MaxInt64
		}
		return lo, hi, true
	}
	return 0, 0, false
}

// Items is what a list field demands of its length and of its members: its min, max, len and
// unique rules, parsed once at Registration (ADR 0021). Min and Max count items; Max is at least
// 1. A field with unique and no count has Bounded false, Min 0 and Max math.MaxInt, so OK holds
// for every length and a document states no bound.
type Items struct {
	Min, Max int
	Message  string
	// Bounded says the field states a count; the document states minItems and maxItems only then.
	Bounded bool
	// Dup is set when the field states unique: it returns the index of the first item of the
	// n items at p that equals an earlier one, or -1. It allocates nothing for a list of at most
	// uniquePairwise items.
	Dup func(p unsafe.Pointer, n int) int
}

// UniqueMessage is the sentence for an item that repeats an earlier one. It never carries the
// client's value.
const UniqueMessage = "repeats an earlier item"

// uniquePairwise is the longest list whose items are compared pairwise, which allocates nothing.
// A longer list is compared through a set sized to it.
const uniquePairwise = 16

// OK reports whether a list of n items is within the bounds.
func (it *Items) OK(n int) bool { return n >= it.Min && n <= it.Max }

func isUniqueSig(mt reflect.Type) bool {
	return mt.NumIn() == 1 && mt.NumOut() == 1 && mt.Out(0) == reflect.TypeFor[bool]()
}

// dupFinder returns the comparison for a list whose items are of type et, which must be a kind
// whose equality is plain and cheap: a string, a boolean, an integer, a float, a UUID or a ULID. A
// struct, a list, a map or an Opt has no one reading of "equal" that a client could be told, so
// the application states which of its parts must not repeat in a Validate.
func dupFinder(et reflect.Type) (func(unsafe.Pointer, int) int, error) {
	if et == uuidType || Canonical(et) == ulidType {
		return firstDup[[16]byte], nil
	}
	switch et.Kind() {
	case reflect.String:
		return firstDup[string], nil
	case reflect.Bool:
		return firstDup[bool], nil
	case reflect.Int:
		return firstDup[int], nil
	case reflect.Int8:
		return firstDup[int8], nil
	case reflect.Int16:
		return firstDup[int16], nil
	case reflect.Int32:
		return firstDup[int32], nil
	case reflect.Int64:
		return firstDup[int64], nil
	case reflect.Uint:
		return firstDup[uint], nil
	case reflect.Uint8:
		return firstDup[uint8], nil
	case reflect.Uint16:
		return firstDup[uint16], nil
	case reflect.Uint32:
		return firstDup[uint32], nil
	case reflect.Uint64:
		return firstDup[uint64], nil
	case reflect.Float32:
		return firstDup[float32], nil
	case reflect.Float64:
		return firstDup[float64], nil
	}
	return nil, fmt.Errorf("its item type %s is a %s, and only a string, boolean, number, UUID or ULID has an equality a client can be told: state which part of the item must not repeat in the Input's Validate", et, et.Kind())
}

// firstDup returns the index of the first of the n values at p that equals an earlier one, or -1.
// Up to uniquePairwise values are compared pairwise, which allocates nothing; more go through a
// set sized to the list, whose memory is a constant factor on the list the request already is.
// Floats compare by ==, so 1 and 1.0 are one value, as in JSON Schema, and -0 is 0; a JSON number
// is never NaN.
func firstDup[T comparable](p unsafe.Pointer, n int) int {
	if n < 2 {
		return -1
	}
	s := unsafe.Slice((*T)(p), n)
	if n <= uniquePairwise {
		for i := 1; i < n; i++ {
			for j := 0; j < i; j++ {
				if s[i] == s[j] {
					return i
				}
			}
		}
		return -1
	}
	seen := make(map[T]struct{}, n)
	for i, v := range s {
		if _, dup := seen[v]; dup {
			return i
		}
		seen[v] = struct{}{}
	}
	return -1
}

// Members is what a map field demands of its number of members: its min, max and len rules,
// parsed once at Registration (ADR 0021). Min and Max count members; Max is at least 1.
type Members struct {
	Min, Max int
	Message  string
}

// OK reports whether a map of n members is within the bounds.
func (m *Members) OK(n int) bool { return n >= m.Min && n <= m.Max }

// OKString reports whether s satisfies the length, the pattern and the checked format of a string constraint.
func (c *Constraint) OKString(s string) bool {
	return c.OKLength(s) && c.OKPattern(s) && (c.Fmt == nil || c.Fmt.OK(s))
}

// OKPattern reports whether s matches the constraint's Pattern, true when it has none. The
// match is unanchored, as ECMA-262's is.
func (c *Constraint) OKPattern(s string) bool { return c.Pat == nil || c.Pat.Re.MatchString(s) }

// FailString returns the sentence, rule, bounds and format name of the check s fails: the length
// first, then the pattern, then the format. It is meant for an s that OKString refused.
func (c *Constraint) FailString(s string) (msg, rule string, lo, hi int64, format string) {
	if !c.OKLength(s) {
		lo, hi, _ = c.Bounds()
		return c.Message, c.Rule, lo, hi, ""
	}
	if !c.OKPattern(s) {
		return PatternMessage, RulePattern, 0, 0, ""
	}
	return c.Fmt.Message, RuleFormat, 0, 0, c.Fmt.Name
}

// OKLength reports whether s satisfies a ConLength constraint, true for any other kind.
// Characters are counted, not bytes, and a string longer in bytes than the most characters can
// occupy fails without being walked, so a hostile string costs nothing to refuse.
func (c *Constraint) OKLength(s string) bool {
	if c.Kind != ConLength {
		return true
	}
	if c.MaxLen >= 0 && c.MaxLen <= math.MaxInt/utf8.UTFMax && len(s) > c.MaxLen*utf8.UTFMax {
		return false
	}
	n := utf8.RuneCountInString(s)
	return n >= c.MinLen && (c.MaxLen < 0 || n <= c.MaxLen)
}

// OKInt reports whether v satisfies a ConMin constraint: its bounds and its MultipleOf.
func (c *Constraint) OKInt(v int64) bool {
	return c.InRangeInt(v) && (c.MulInt == 0 || v%c.MulInt == 0)
}

// InRangeInt reports whether v is within the bounds of a ConMin constraint, leaving its
// MultipleOf aside.
func (c *Constraint) InRangeInt(v int64) bool { return v >= c.MinInt && (!c.HasMax || v <= c.MaxInt) }

var (
	nonEmptyType    = reflect.TypeFor[NonEmpty]()
	positiveIntType = reflect.TypeFor[PositiveInt]()
	positive64Type  = reflect.TypeFor[PositiveInt64]()
)

// ConstraintOf reports the constraint of t, one of the three constraint types NonEmpty,
// PositiveInt and PositiveInt64, or a zero Constraint for any other type: every other rule is a
// tag of the field (ParseFieldRules), and a type that still declares a rule method is refused by
// RuleMethodRefusal.
func ConstraintOf(t reflect.Type) (Constraint, error) {
	switch Canonical(t) {
	case nonEmptyType:
		return Constraint{Kind: ConLength, MinLen: 1, MaxLen: -1, Message: "must not be empty", Rule: RuleNonEmpty}, nil
	case positiveIntType, positive64Type:
		return Constraint{Kind: ConMin, MinInt: 1, Message: "expected a positive integer", Rule: RulePositive}, nil
	}
	return Constraint{}, nil
}

// OKUint is OKInt for the value of an unsigned integer (Unsigned).
func (c *Constraint) OKUint(v uint64) bool {
	return c.InRangeUint(v) && (c.MulInt == 0 || v%uint64(c.MulInt) == 0)
}

// InRangeUint is InRangeInt for the value of an unsigned integer (Unsigned).
func (c *Constraint) InRangeUint(v uint64) bool {
	return v >= uint64(c.MinInt) && (!c.HasMax || v <= uint64(c.MaxInt))
}

// hasMultipleIn reports whether some multiple of step lies in [lo, hi], for lo <= hi.
func hasMultipleIn(lo, hi, step int64) bool {
	r := lo % step
	if r == 0 {
		return true
	}
	gap := step - r
	if r < 0 {
		gap = -r
	}
	return uint64(hi)-uint64(lo) >= uint64(gap)
}

// hasMultipleIn reports whether a multiple of the step lies within the bounds of a ConFloat
// constraint with both sides bounded, by trying the first multiple at or above the minimum.
func (c *Constraint) hasMultipleIn() bool {
	k := math.Ceil(c.loF / c.mulF)
	for _, n := range []float64{k - 1, k, k + 1} {
		if v := n * c.mulF; c.OKFloat(v) {
			return true
		}
	}
	return false
}

// lowerPart and upperPart write one side of a range: "at least 5" and "greater than 5", "at most
// 9" and "less than 9". A side alone reads "of at least 5", so the sentence is "expected a number
// of at least 5" and "expected a number greater than 5".
func lowerPart(v float64, exclusive, alone bool) string {
	switch {
	case exclusive:
		return "greater than " + fmtFloat(v)
	case alone:
		return "of at least " + fmtFloat(v)
	}
	return "at least " + fmtFloat(v)
}

func upperPart(v float64, exclusive, alone bool) string {
	switch {
	case exclusive:
		return "less than " + fmtFloat(v)
	case alone:
		return "of at most " + fmtFloat(v)
	}
	return "at most " + fmtFloat(v)
}

// fmtFloat writes a bound the way a person writes it: digits and no exponent unless the number
// is very large or very small.
func fmtFloat(f float64) string {
	return string(AppendFloat(nil, f))
}

// AppendFloat appends f as a JSON number in the shortest digits that read back, without an
// exponent unless f is below 1e-6 or at least 1e21.
func AppendFloat(dst []byte, f float64) []byte {
	format := byte('f')
	if a := math.Abs(f); a != 0 && (a < 1e-6 || a >= 1e21) {
		format = 'e'
	}
	return strconv.AppendFloat(dst, f, format, -1, 64)
}

// methodOf finds t's method name on the value or the pointer.
func methodOf(t reflect.Type, name string) (reflect.Method, bool) {
	return reflect.PointerTo(t).MethodByName(name)
}

func lengthConstraint(lo, hi int) Constraint {
	var msg string
	if hi == math.MaxInt {
		return Constraint{Kind: ConLength, MinLen: lo, MaxLen: -1, Message: "must be at least " + plural(lo, "character"), Rule: RuleLength}
	}
	switch {
	case lo == hi:
		msg = "must be exactly " + plural(hi, "character")
	case lo == 0:
		msg = "must be at most " + plural(hi, "character")
	default:
		msg = "must be between " + strconv.Itoa(lo) + " and " + plural(hi, "character")
	}
	return Constraint{Kind: ConLength, MinLen: lo, MaxLen: hi, Message: msg, Rule: RuleLength}
}

// plural writes n and its unit, the unit in the singular for 1: "1 character", "2 characters".
func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return strconv.Itoa(n) + " " + unit + "s"
}

// constrainedDecoder decodes a constraint type (ADR 0021): the base type's decoder, then the
// check. A value that fails is not stored, so the destination stays as it was.
func constrainedDecoder(t reflect.Type, c Constraint) TextDecoder {
	lo, hi, _ := c.Bounds()
	err := &TextError{msg: c.Message, Rule: c.Rule, Min: lo, Max: hi}
	merr := &TextError{msg: c.MulMessage, Rule: RuleMultiple, Min: c.MulInt}
	if c.Kind == ConFloat {
		flo, fhi := c.FloatBounds()
		err.Float, err.MinF, err.MaxF, err.ExMin, err.ExMax = true, flo, fhi, c.ExMin, c.ExMax
		merr.Float, merr.MinF, merr.Min = true, c.MulF, 0
		if t.Kind() == reflect.Float32 {
			base := floatDecoder[float32](32)
			return func(dst unsafe.Pointer, s string) error {
				old := *(*float32)(dst)
				if e := base(dst, s); e != nil {
					return e
				}
				if v := float64(*(*float32)(dst)); !c.OKFloat(v) {
					*(*float32)(dst) = old
					if !c.InRangeFloat(v) {
						return err
					}
					return merr
				}
				return nil
			}
		}
		base := floatDecoder[float64](64)
		return func(dst unsafe.Pointer, s string) error {
			old := *(*float64)(dst)
			if e := base(dst, s); e != nil {
				return e
			}
			if v := *(*float64)(dst); !c.OKFloat(v) {
				*(*float64)(dst) = old
				if !c.InRangeFloat(v) {
					return err
				}
				return merr
			}
			return nil
		}
	}
	if c.Kind == ConLength || c.Kind == ConPattern || c.Kind == ConFormat {
		perr := &TextError{msg: PatternMessage, Rule: RulePattern}
		var ferr *TextError
		if c.Fmt != nil {
			ferr = &TextError{msg: c.Fmt.Message, Rule: RuleFormat, Format: c.Fmt.Name}
		}
		return func(dst unsafe.Pointer, s string) error {
			if !c.OKLength(s) {
				return err
			}
			if !c.OKPattern(s) {
				return perr
			}
			if ferr != nil && !c.Fmt.OK(s) {
				return ferr
			}
			*(*string)(dst) = s
			return nil
		}
	}
	if t.Kind() == reflect.Int {
		base := intDecoder[int](strconv.IntSize)
		return func(dst unsafe.Pointer, s string) error {
			old := *(*int)(dst)
			if e := base(dst, s); e != nil {
				return e
			}
			if v := int64(*(*int)(dst)); !c.OKInt(v) {
				*(*int)(dst) = old
				if !c.InRangeInt(v) {
					return err
				}
				return merr
			}
			return nil
		}
	}
	base := intDecoder[int64](64)
	return func(dst unsafe.Pointer, s string) error {
		old := *(*int64)(dst)
		if e := base(dst, s); e != nil {
			return e
		}
		if v := *(*int64)(dst); !c.OKInt(v) {
			*(*int64)(dst) = old
			if !c.InRangeInt(v) {
				return err
			}
			return merr
		}
		return nil
	}
}
