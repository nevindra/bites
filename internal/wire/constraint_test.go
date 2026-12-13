package wire

import (
	"errors"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unsafe"
)

// parseRule parses tag on a field of type T that sits in a query.
func parseRule[T any](tag reflect.StructTag) (FieldRules, error) {
	return parseRuleAt[T](tag, PlaceQuery)
}

func parseRuleAt[T any](tag reflect.StructTag, place FieldPlace) (FieldRules, error) {
	return ParseFieldRules(reflect.StructField{Name: "F", Type: reflect.TypeFor[T](), Tag: tag}, place)
}

// runRuled decodes each case into a T that carries tag, as a query field does.
func runRuled[T comparable](t *testing.T, tag reflect.StructTag, cases []textCase[T]) {
	t.Helper()
	r, err := parseRule[T](tag)
	if err != nil {
		t.Fatalf("%s: %v", tag, err)
	}
	dec, err := CompileTextRules(reflect.TypeFor[T](), nil, &r)
	if err != nil {
		t.Fatalf("%s: %v", tag, err)
	}
	for _, c := range cases {
		var got T
		err := dec(unsafe.Pointer(&got), c.in)
		if msg(err) != c.err {
			t.Errorf("%s %q: error %q, want %q", tag, c.in, msg(err), c.err)
			continue
		}
		if c.err == "" && got != c.want {
			t.Errorf("%s %q: got %v, want %v", tag, c.in, got, c.want)
		}
		if c.err != "" && got != *new(T) {
			t.Errorf("%s %q: destination written on error: %v", tag, c.in, got)
		}
	}
}

func TestANonEmptyStringIsRefusedWhenEmptyAndStoredWhenNot(t *testing.T) {
	runText(t, []textCase[NonEmpty]{{"a", "a", ""}, {"日本", "日本", ""}, {"", "", "must not be empty"}})
}

func TestAPositiveIntegerKeepsTheMessageOfItsBaseTypeForNonNumbersAndRefusesZeroAndBelow(t *testing.T) {
	runText(t, []textCase[PositiveInt]{
		{"1", 1, ""}, {"9223372036854775807", 9223372036854775807, ""},
		{"0", 0, "expected a positive integer"}, {"-4", 0, "expected a positive integer"},
		{"x", 0, "expected an integer"}, {"", 0, "expected an integer"},
	})
	runText(t, []textCase[PositiveInt64]{
		{"7", 7, ""}, {"0", 0, "expected a positive integer"}, {"1.5", 0, "expected an integer"},
		{"9223372036854775808", 0, "expected an integer between -9223372036854775808 and 9223372036854775807"},
	})
}

func TestAStringsLengthCountsCharactersAndNamesItsBoundsInTheMessage(t *testing.T) {
	runRuled(t, `validate:"min=2,max=5"`, []textCase[string]{
		{"ab", "ab", ""}, {"abcde", "abcde", ""}, {"日本語字", "日本語字", ""},
		{"a", "", "must be between 2 and 5 characters"}, {"abcdef", "", "must be between 2 and 5 characters"},
		{"", "", "must be between 2 and 5 characters"},
	})
	runRuled(t, `validate:"max=3"`, []textCase[string]{{"", "", ""}, {"abc", "abc", ""}, {"abcd", "", "must be at most 3 characters"}})
	runRuled(t, `validate:"len=4"`, []textCase[string]{{"abcd", "abcd", ""}, {"abc", "", "must be exactly 4 characters"}})
	runRuled(t, `validate:"min=2"`, []textCase[string]{{"ab", "ab", ""}, {"a", "", "must be at least 2 characters"}})
}

func TestAHostileStringLongerThanAnyValidOneIsRefusedWithoutBeingCounted(t *testing.T) {
	r, err := parseRule[string](`validate:"min=2,max=5"`)
	if err != nil {
		t.Fatal(err)
	}
	if r.Con.OKString(strings.Repeat("x", 6*1024*1024)) {
		t.Error("accepted")
	}
}

func TestAnIntegersRangeBoundsItsValueAndNamesTheRangeInTheMessage(t *testing.T) {
	runRuled(t, `validate:"min=1,max=6"`, []textCase[int]{
		{"1", 1, ""}, {"6", 6, ""}, {"0", 0, "expected an integer between 1 and 6"},
		{"7", 0, "expected an integer between 1 and 6"}, {"x", 0, "expected an integer"},
	})
	runRuled(t, `validate:"min=-5,max=5"`, []textCase[int64]{{"-5", -5, ""}, {"-6", 0, "expected an integer between -5 and 5"}})
	runRuled(t, `validate:"max=9"`, []textCase[int16]{{"-300", -300, ""}, {"10", 0, "expected an integer of at most 9"}})
	runRuled(t, `validate:"min=1"`, []textCase[int8]{{"1", 1, ""}, {"0", 0, "expected an integer of at least 1"}})
	runRuled(t, `validate:"multipleof=5"`, []textCase[int32]{{"10", 10, ""}, {"11", 0, "expected a multiple of 5"}})
}

func TestAnIntegerEnumAcceptsOnlyItsListedValues(t *testing.T) {
	runRuled(t, `validate:"oneof=1 2 4"`, []textCase[int]{{"2", 2, ""}, {"3", 0, "expected one of: 1, 2, 4"}, {"x", 0, "expected an integer"}})
	for tag, want := range map[reflect.StructTag]string{
		`validate:"oneof=1 x"`:     "oneof lists x, which is not an integer int can hold",
		`validate:"oneof=01"`:      "oneof lists 01, which a client writes 1",
		`validate:"oneof=1,min=0"`: "oneof lists every value",
	} {
		if _, err := parseRule[int](tag); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", tag, err, want)
		}
	}
}

func TestAFloatsRangeBoundsItsValueAndNamesTheRangeInTheMessage(t *testing.T) {
	runRuled(t, `validate:"min=0.01,max=1000000"`, []textCase[float64]{
		{"0.01", 0.01, ""}, {"1000000", 1000000, ""}, {"12.5", 12.5, ""},
		{"0.0099", 0, "expected a number between 0.01 and 1000000"}, {"1000000.01", 0, "expected a number between 0.01 and 1000000"},
		{"x", 0, "expected a number"}, {"NaN", 0, "expected a number"},
	})
	runRuled(t, `validate:"min=0"`, []textCase[float64]{{"0", 0, ""}, {"1e300", 1e300, ""}, {"-0.1", 0, "expected a number of at least 0"}})
	runRuled(t, `validate:"max=9.5"`, []textCase[float64]{{"-1e300", -1e300, ""}, {"9.5", 9.5, ""}, {"9.6", 0, "expected a number of at most 9.5"}})
	runRuled(t, `validate:"gt=0,lt=1"`, []textCase[float64]{{"0.5", 0.5, ""}, {"0", 0, "expected a number greater than 0 and less than 1"}, {"1", 0, "expected a number greater than 0 and less than 1"}})
	runRuled(t, `validate:"gt=0"`, []textCase[float64]{{"0.1", 0.1, ""}, {"0", 0, "expected a number greater than 0"}})
}

func TestAFloat32RangeComparesInFloat32SoABoundWrittenAsADecimalIncludesItself(t *testing.T) {
	runRuled(t, `validate:"min=0.1,max=0.9"`, []textCase[float32]{
		{"0.1", 0.1, ""}, {"0.9", 0.9, ""}, {"0.05", 0, "expected a number between 0.1 and 0.9"}, {"0.95", 0, "expected a number between 0.1 and 0.9"},
	})
}

func TestAFloatRangeCarriesItsBoundsAndLeavesOutASideThatIsNotABound(t *testing.T) {
	r, err := parseRule[float64](`validate:"min=0"`)
	c := r.Con
	if err != nil || c.Kind != ConFloat || c.Rule != RuleRange {
		t.Fatalf("%+v %v", c, err)
	}
	if lo, hi := c.FloatBounds(); lo != 0 || !math.IsInf(hi, 1) {
		t.Errorf("bounds %v %v", lo, hi)
	}
}

func TestANumberRuleThatCannotWorkIsRefusedAtRegistration(t *testing.T) {
	type tc struct {
		parse func(reflect.StructTag) (FieldRules, error)
		tag   reflect.StructTag
		want  string
	}
	f64 := parseRule[float64]
	f32 := parseRule[float32]
	i := parseRule[int]
	i8 := parseRule[int8]
	for _, c := range []tc{
		{f64, `validate:"min=NaN"`, "min=NaN is not a finite number"},
		{f64, `validate:"min=2,max=1"`, "the least value 2 is not below the greatest 1"},
		{f64, `validate:"gt=1,lt=1"`, "the least value 1 is not below the greatest 1"},
		{f64, `validate:"min=1,gt=0"`, "min and gt both bound the least value"},
		{f32, `validate:"max=1e300"`, "is beyond what float32 can hold"},
		{f32, `validate:"max=3.4028234663852886e38"`, "is the limit of float32 and not a bound"},
		{f64, `validate:"multipleof=0"`, "multipleof=0 is not a step"},
		{f64, `validate:"min=0x1p3"`, "min=0x1p3 is not a number"},
		{f64, `validate:"len=3"`, "len is the length of a string or the count of a list"},
		{f64, `validate:"oneof=1 2"`, "oneof lists the values of a string or an integer"},
		{i, `validate:"min=abc"`, "min=abc is not an integer"},
		{i, `validate:"min=5,max=3"`, "min=5 is above max=3"},
		{i, `validate:"gt=0"`, "gt is an exclusive bound, and an integer's bound is stated once, both included: write min=1"},
		{i, `validate:"lt=10"`, "write max=9"},
		{i, `validate:"multipleof=1"`, "multipleof=1 bounds nothing"},
		{i, `validate:"min=1,max=4,multipleof=5"`, "no integer between 1 and 4 is a multiple of 5"},
		{i8, `validate:"max=1000"`, "max=1000 is beyond what int8 can hold (-128 to 127)"},
		{i8, `validate:"min=-128"`, "the bounds are the whole of int8"},
		{i, `validate:"email"`, "email does not fit int, an integer"},
		{parseRule[uint], `validate:"min=-1"`, "min=-1 is not a non-negative integer"},
		{parseRule[uint], `validate:"min=0"`, "min=0 is the least any value has"},
		{parseRule[uint], `validate:"gt=0"`, "write min=1"},
		{parseRule[uint], `validate:"min=5,max=3"`, "min=5 is above max=3"},
		{parseRule[uint], `validate:"email"`, "email does not fit uint, an unsigned integer"},
		{parseRule[uint8], `validate:"max=1000"`, "max=1000 is beyond what uint8 can hold (0 to 255)"},
		{parseRule[uint8], `validate:"min=0,max=255"`, "the bounds are the whole of uint8"},
		{parseRule[uint64], `validate:"max=18446744073709551615"`, "the greatest number a rule can state"},
		{parseRule[uint], `validate:"oneof=1 -2"`, "oneof lists -2, which is not an integer uint can hold"},
		{parseRule[uint], `validate:"min=1,max=4,multipleof=5"`, "no integer between 1 and 4 is a multiple of 5"},
		{parseRule[bool], `validate:"min=1"`, "min does not fit bool, a bool"},
	} {
		if _, err := c.parse(c.tag); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.tag, err, c.want)
		}
	}
}

func TestAStringRuleThatCannotWorkIsRefusedAtRegistrationNamingTheTagAndWhatToWrite(t *testing.T) {
	for tag, want := range map[reflect.StructTag]string{
		`validate:"mx=3"`:                `validate:"mx=3": mx is not a rule: did you mean max?`,
		`validate:"lenght=3"`:            "lenght is not a rule (the rules: min, max, len,",
		`validate:"length=3"`:            "length is not a rule bites reads: a string's length and a list's count are min and max, or len for an exact one",
		`validate:"gte=3"`:               "gte is not a rule bites reads: bites bounds are inclusive and have one word each: write min=3",
		`validate:"lte=3"`:               "write max=3",
		`validate:"required"`:            "required is not a rule bites reads: a plain field must be present and an Opt[T] may be absent, so drop required, and write min=1 to refuse an empty string or list",
		`validate:"omitempty,max=3"`:     "drop omitempty",
		`validate:"required_if=A 1"`:     "is a rule across fields",
		`validate:"min=1,,max=3"`:        "an empty rule between two commas",
		`validate:""`:                    "an empty tag states no rule",
		`validate:"max=3,max=4"`:         "max is written twice",
		`validate:"max"`:                 "max takes an argument: write max=10",
		`validate:"email=1"`:             "email takes no argument",
		`validate:"min=-1"`:              "min=-1 is not a count of characters",
		`validate:"min=0"`:               "min=0 is the least any value has",
		`validate:"max=0"`:               "max=0 allows only an empty value",
		`validate:"len=3,max=4"`:         "len states the exact count",
		`validate:"email,uri"`:           "email and uri are two formats",
		`validate:"gt=1"`:                "gt is an exclusive bound of a float",
		`validate:"unique"`:              "unique does not fit string, a string",
		`validate:"dive,min=1"`:          "dive applies the rules after it to each element of a list or each value of a map, and string, a string is neither",
		`validate:"readonly"`:            "readonly marks a Body member only the server sends, and a query field is always read from the request",
		`validate:"maxsize=5MiB"`:        "maxsize is a rule of a file",
		`default:"x" validate:"oneof=a"`: "",
	} {
		_, err := parseRule[string](tag)
		if want == "" {
			if err != nil {
				t.Errorf("%s: %v", tag, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", tag, err, want)
		}
	}
}

func TestOnlyAFieldWithARuleTagHasRules(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[string](), reflect.TypeFor[int](), reflect.TypeFor[int64]()} {
		r, err := ParseFieldRules(reflect.StructField{Name: "F", Type: typ, Tag: `json:"f" query:"f"`}, PlaceQuery)
		if err != nil || !r.IsZero() {
			t.Errorf("%v: %+v %v", typ, r, err)
		}
		if c, err := ConstraintOf(typ); err != nil || c.Kind != ConNone {
			t.Errorf("%v: %v %v", typ, c, err)
		}
	}
}

func TestAStringWithACheckedFormatRefusesAValueOfAnotherFormatWithoutEchoingIt(t *testing.T) {
	r, err := parseRule[string](`validate:"email"`)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := CompileTextRules(reflect.TypeFor[string](), nil, &r)
	if err != nil {
		t.Fatal(err)
	}
	var v string
	err = dec(unsafe.Pointer(&v), "not an email")
	var te *TextError
	if !errors.As(err, &te) || te.Rule != RuleFormat || te.Format != "email" || te.Error() != "must be an email address" || v != "" {
		t.Fatalf("%v %+v %q", err, te, v)
	}
	if err := dec(unsafe.Pointer(&v), "ada@example.com"); err != nil || v != "ada@example.com" {
		t.Fatalf("%v %q", err, v)
	}
}

func TestEveryFormatWordChecksItsFormat(t *testing.T) {
	for w, cases := range map[string][2]string{
		"email": {"a@b.co", "a"}, "url": {"https://example.com/a", "mailto:a@b.co"}, "uri": {"mailto:a@b.co", "a b"},
		"uuid": {"6ba7b810-9dad-11d1-80b4-00c04fd430c8", "6ba7"}, "hostname": {"a.example", "-a"},
		"ipv4": {"10.0.0.1", "::1"}, "ipv6": {"::1", "10.0.0.1"}, "ip": {"::1", "a"},
		"date": {"2024-02-29", "2023-02-29"}, "datetime": {"2024-02-29T10:00:00Z", "2024-02-29"},
	} {
		r, err := parseRule[string](reflect.StructTag(`validate:"` + w + `"`))
		if err != nil || r.Con.Fmt == nil {
			t.Fatalf("%s: %+v %v", w, r, err)
		}
		if !r.Con.OKString(cases[0]) || r.Con.OKString(cases[1]) {
			t.Errorf("%s: %q should pass and %q fail", w, cases[0], cases[1])
		}
	}
}

func TestTheFormatIsCheckedAfterTheLengthAndThePattern(t *testing.T) {
	r, err := parseRule[string](`validate:"min=1,max=12,email" pattern:"^[a-z]"`)
	c := r.Con
	if err != nil || c.Kind != ConLength || c.Pat == nil || c.Fmt == nil {
		t.Fatalf("%+v %v", c, err)
	}
	for in, want := range map[string]string{
		"a@b.co": "", "a@b.company.example": "must be between 1 and 12 characters", "A@B.CO": "must match the pattern", "a@b": "must be an email address",
	} {
		if c.OKString(in) != (want == "") {
			t.Errorf("%q: OKString %v", in, c.OKString(in))
		}
		if want != "" {
			if msg, _, _, _, _ := c.FailString(in); msg != want {
				t.Errorf("%q: %q, want %q", in, msg, want)
			}
		}
	}
}

func TestAFloatMultipleToleratesTheErrorOfDecimalDigitsForEveryWholeNumberOfCents(t *testing.T) {
	r64, err1 := parseRule[float64](`validate:"multipleof=0.01"`)
	r32, err2 := parseRule[float32](`validate:"multipleof=0.01"`)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	for _, tc := range []struct {
		c    Constraint
		bits int
	}{{r64.Con, 64}, {r32.Con, 32}} {
		c := tc.c
		if c.Kind != ConFloat || c.MulF != 0.01 {
			t.Fatalf("%d: %+v", tc.bits, c)
		}
		for i := -3000; i <= 300000; i++ {
			s := strconv.FormatFloat(float64(i)/100, 'f', 2, 64)
			v, _ := strconv.ParseFloat(s, tc.bits)
			if tc.bits == 32 && i > 100000 {
				continue // a float32 holds about seven digits
			}
			if !c.OKFloat(v) {
				t.Fatalf("%d: %s is %d cents and was refused", tc.bits, s, i)
			}
			half, _ := strconv.ParseFloat(strconv.FormatFloat(float64(i)/100, 'f', 2, 64)+"5", tc.bits)
			if c.OKFloat(half) {
				t.Fatalf("%d: %s5 is not a whole number of cents and was accepted", tc.bits, s)
			}
		}
	}
}

func TestAnIntegerMultipleWithARangeThatHoldsNoMultipleIsRefused(t *testing.T) {
	if _, err := parseRule[int](`validate:"multipleof=5"`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		lo, hi, step int64
		want         bool
	}{{1, 4, 5, false}, {1, 5, 5, true}, {-4, -1, 5, false}, {-5, -1, 5, true}, {6, 9, 5, false}, {0, 0, 5, true}, {math.MaxInt64 - 1, math.MaxInt64, 5, false}} {
		if got := hasMultipleIn(tc.lo, tc.hi, tc.step); got != tc.want {
			t.Errorf("hasMultipleIn(%d, %d, %d) = %v, want %v", tc.lo, tc.hi, tc.step, got, tc.want)
		}
	}
}

func TestUniqueFindsTheFirstRepeatPairwiseAndThroughASetAndAllocatesNothingForAShortList(t *testing.T) {
	r, err := parseRule[[]string](`validate:"unique"`)
	it := r.Items
	if err != nil || it == nil || it.Dup == nil || it.Bounded {
		t.Fatalf("%+v %v", it, err)
	}
	if !it.OK(0) || !it.OK(1<<20) {
		t.Error("a unique with no count bounds no length")
	}
	short := []string{"a", "b", "c", "b"}
	if i := it.Dup(unsafe.Pointer(unsafe.SliceData(short)), len(short)); i != 3 {
		t.Errorf("first repeat at %d, want 3", i)
	}
	long := make([]string, 100)
	for i := range long {
		long[i] = strconv.Itoa(i)
	}
	if i := it.Dup(unsafe.Pointer(unsafe.SliceData(long)), len(long)); i != -1 {
		t.Errorf("a list of distinct items has a repeat at %d", i)
	}
	long[70] = "5"
	if i := it.Dup(unsafe.Pointer(unsafe.SliceData(long)), len(long)); i != 70 {
		t.Errorf("first repeat at %d, want 70", i)
	}
	p := unsafe.Pointer(unsafe.SliceData(short[:3]))
	if n := testing.AllocsPerRun(100, func() { it.Dup(p, 3) }); n != 0 {
		t.Errorf("a short list costs %v allocations, want 0", n)
	}
}

func TestAListsAndAMapsCountAndDiveRulesLandWhereTheDecodersReadThem(t *testing.T) {
	r, err := parseRule[[]string](`validate:"min=1,max=5,unique,dive,min=2,max=8"`)
	if err != nil {
		t.Fatal(err)
	}
	if r.Items == nil || !r.Items.Bounded || r.Items.Min != 1 || r.Items.Max != 5 || r.Items.Dup == nil || r.Items.Message != "must have between 1 and 5 items" {
		t.Errorf("items %+v", r.Items)
	}
	if r.Elem == nil || r.Elem.Con.Kind != ConLength || r.Elem.Con.MinLen != 2 || r.Elem.Con.MaxLen != 8 {
		t.Errorf("elem %+v", r.Elem)
	}
	m, err := parseRule[map[string]int](`validate:"max=3,dive,min=1"`)
	if err != nil || m.Members == nil || m.Members.Max != 3 || m.Members.Message != "must have at most 3 members" || m.Elem == nil || m.Elem.Con.Kind != ConMin {
		t.Fatalf("%+v %v", m, err)
	}
	for tag, want := range map[reflect.StructTag]string{
		`validate:"email"`:                 `email is about one value, and []string, a list: write it after dive to apply it to each element (validate:"dive,email")`,
		`validate:"dive"`:                  "dive is followed by no rule",
		`validate:"dive,min=1,dive,min=1"`: "dive applies the rules after it to each element of a list or each value of a map, and string, a string is neither",
		`validate:"dive,readonly"`:         "readonly marks a Body member only the server sends",
		`validate:"unique,gt=1"`:           "gt is about one value",
	} {
		if _, err := parseRule[[]string](tag); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", tag, err, want)
		}
	}
	if _, err := parseRule[[]struct{ A []int }](`validate:"unique"`); err == nil || !strings.Contains(err.Error(), "unique cannot be checked") {
		t.Errorf("unique on structs: %v", err)
	}
	if _, err := parseRule[[3]int](`validate:"max=3"`); err == nil || !strings.Contains(err.Error(), "an array of a fixed length") {
		t.Errorf("array: %v", err)
	}
}

func TestARuleOnAnOptAppliesToItsValue(t *testing.T) {
	r, err := parseRule[Opt[string]](`validate:"max=3"`)
	if err != nil || r.Con.Kind != ConLength {
		t.Fatalf("%+v %v", r, err)
	}
	dec, err := CompileTextRules(reflect.TypeFor[Opt[string]](), nil, &r)
	if err != nil {
		t.Fatal(err)
	}
	var o Opt[string]
	if err := dec(unsafe.Pointer(&o), "abcd"); err == nil || o.IsSet() {
		t.Fatalf("%v %v", err, o)
	}
	if err := dec(unsafe.Pointer(&o), "abc"); err != nil || !o.IsSet() {
		t.Fatalf("%v %v", err, o)
	}
}

func TestADefaultIsRefusedWhereNothingCouldReadIt(t *testing.T) {
	for _, tc := range []struct {
		parse func() (FieldRules, error)
		want  string
	}{
		{func() (FieldRules, error) { return parseRuleAt[int](`default:"1"`, PlacePath) }, "a path parameter is always present"},
		{func() (FieldRules, error) { return parseRuleAt[int](`default:"1"`, PlaceBody) }, "a JSON Body member has no default"},
		{func() (FieldRules, error) { return parseRule[Opt[int]](`default:"1"`) }, "a default removes the absence an Opt exists to report: make the field a plain int"},
		{func() (FieldRules, error) { return parseRule[[]int](`default:"1"`) }, "a list has no default"},
		{func() (FieldRules, error) { return parseRule[map[string]int](`default:"1"`) }, "a map has no default"},
	} {
		if _, err := tc.parse(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v, want %q", err, tc.want)
		}
	}
	r, err := parseRule[int](`default:"50" example:"20"`)
	if err != nil || !r.HasDefault || r.Default != "50" || !r.HasExample || r.Example != "20" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestReadonlyIsABodyMembersOnly(t *testing.T) {
	r, err := parseRuleAt[int64](`validate:"readonly"`, PlaceBody)
	if err != nil || !r.ReadOnly || !r.Checks() {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := parseRuleAt[int64](`validate:"readonly"`, PlaceForm); err == nil || !strings.Contains(err.Error(), "a Form member is always read from the request") {
		t.Fatalf("%v", err)
	}
}

type fileForm struct{ Name string }

func TestAFilesRulesAreReadAndItsSizeIsRequired(t *testing.T) {
	r, err := parseRuleAt[fileForm](`validate:"accept=image/png image/jpeg,maxsize=5MiB,width=64-4096,height=1-100"`, PlaceFile)
	if err != nil || r.File == nil || r.File.MaxSize != 5<<20 || len(r.File.Accept) != 2 || r.File.Width != (PixelRange{64, 4096}) || r.File.Height != (PixelRange{1, 100}) {
		t.Fatalf("%+v %v", r, err)
	}
	l, err := parseRuleAt[[]fileForm](`validate:"max=4,maxsize=1KiB"`, PlaceFile)
	if err != nil || l.Items == nil || l.Items.Max != 4 || l.Items.Message != "must have at most 4 files" || l.File.MaxSize != 1024 {
		t.Fatalf("%+v %v", l, err)
	}
	for tag, want := range map[reflect.StructTag]string{
		`validate:"accept=image/png"`:                               "a file states the largest size it may have",
		`validate:"maxsize=5Mb"`:                                    "maxsize=5Mb is not a size",
		`validate:"maxsize=5MiB,accept=image/svg+xml"`:              "accept lists image/svg+xml, which the sniffer never answers",
		`validate:"maxsize=5MiB,accept=png"`:                        "is not a media type",
		`validate:"maxsize=5MiB,width=10-1"`:                        "width=10-1 is not a range of pixels",
		`validate:"maxsize=5MiB,width=1-10"`:                        "width and height are read from a PNG, a JPEG or a GIF",
		`validate:"maxsize=5MiB,accept=application/pdf,height=1-9"`: "width and height are read from a PNG",
		`validate:"maxsize=5MiB,min=1"`:                             "min counts a list of files, and this is one file",
		`validate:"maxsize=5MiB,email"`:                             "email does not fit a file",
		`validate:"maxsize=5MiB" example:"x"`:                       "a file has no example",
		`validate:"maxsize=5MiB" pattern:"x"`:                       "a file's content is checked by accept",
	} {
		if _, err := parseRuleAt[fileForm](tag, PlaceFile); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", tag, err, want)
		}
	}
}

// The types of the rule methods that are no longer read.
type (
	oldLength  string
	oldRange   int64
	oldFRange  float64
	oldItems   []string
	oldMembers map[string]int
	oldMul     float64
	oldExMin   float64
	oldUnique  []int
	oldPattern string
	oldFormat  string
	oldMoney   string
	oldValues  string
	oldCheck   string
	oldExample string
	oldStruct  struct{ A int }
	ownLength  string
	ownFormat  struct{}
)

func (oldLength) Length() (int, int)          { return 1, 200 }
func (oldRange) Range() (int64, int64)        { return 1, 6 }
func (oldFRange) Range() (float64, float64)   { return 0.01, 100 }
func (oldItems) Items() (int, int)            { return 1, 5 }
func (oldMembers) Members() (int, int)        { return 0, 3 }
func (oldMul) MultipleOf() float64            { return 0.01 }
func (oldExMin) ExclusiveMin() float64        { return 0 }
func (oldUnique) Unique() bool                { return true }
func (oldPattern) Pattern() string            { return `^\d+$` }
func (oldFormat) Format() string              { return "date-time" }
func (oldMoney) Format() string               { return "money" }
func (oldValues) Values() []oldValues         { return []oldValues{"draft", "sent"} }
func (oldCheck) Check() error                 { return nil }
func (oldExample) Example() oldExample        { return "ada@example.com" }
func (oldStruct) Example() oldStruct          { return oldStruct{} }
func (oldStruct) ServerOnly() []string        { return []string{"A"} }
func (ownLength) Length() int                 { return 3 }
func (ownFormat) Format(layout string) string { return layout }

func TestATypeThatStillDeclaresARuleMethodIsRefusedWithTheTagToWriteInstead(t *testing.T) {
	for typ, want := range map[reflect.Type]string{
		reflect.TypeFor[oldLength]():  `bites.oldLength has a Length method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:"min=1,max=200" on each field of type bites.oldLength`,
		reflect.TypeFor[oldRange]():   `validate:"min=1,max=6"`,
		reflect.TypeFor[oldFRange]():  `validate:"min=0.01,max=100"`,
		reflect.TypeFor[oldItems]():   `has an Items method, which is no longer read`,
		reflect.TypeFor[oldMembers](): `validate:"min=0,max=3"`,
		reflect.TypeFor[oldMul]():     `validate:"multipleof=0.01"`,
		reflect.TypeFor[oldExMin]():   `validate:"gt=0"`,
		reflect.TypeFor[oldUnique]():  `validate:"unique"`,
		reflect.TypeFor[oldPattern](): `pattern:"^\\d+$"`,
		reflect.TypeFor[oldFormat]():  `validate:"datetime"`,
		reflect.TypeFor[oldMoney]():   `"money" is not one, so remove the method`,
		reflect.TypeFor[oldValues]():  `validate:"oneof=draft sent"`,
		reflect.TypeFor[oldCheck]():   "has a Check method, which is no longer read",
		reflect.TypeFor[oldExample](): `example:"ada@example.com"`,
		reflect.TypeFor[oldStruct]():  "has an Example method, which is no longer read: give each field an example tag",
	} {
		if err := RuleMethodRefusal(typ); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", typ, err, want)
		}
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[ownLength](), reflect.TypeFor[ownFormat](), reflect.TypeFor[string](), reflect.TypeFor[Date]()} {
		if err := RuleMethodRefusal(typ); err != nil {
			t.Errorf("%v: a method of another shape is the domain's own: %v", typ, err)
		}
	}
	if _, err := CompileText(reflect.TypeFor[oldLength]()); err == nil || !strings.Contains(err.Error(), "no longer read") {
		t.Errorf("CompileText: %v", err)
	}
}

func TestABoundOfOneNamesTheUnitInTheSingular(t *testing.T) {
	max := math.MaxInt
	for _, c := range []struct{ got, want string }{
		{lengthConstraint(1, max).Message, "must be at least 1 character"},
		{lengthConstraint(2, max).Message, "must be at least 2 characters"},
		{lengthConstraint(1, 1).Message, "must be exactly 1 character"},
		{lengthConstraint(0, 1).Message, "must be at most 1 character"},
		{lengthConstraint(0, 5).Message, "must be at most 5 characters"},
		{lengthConstraint(0, 1).Message, "must be at most 1 character"},
		{lengthConstraint(1, 3).Message, "must be between 1 and 3 characters"},
		{lengthConstraint(3, 4).Message, "must be between 3 and 4 characters"},
		{CountMessage(1, max, "item"), "must have at least 1 item"},
		{CountMessage(0, 1, "file"), "must have at most 1 file"},
		{CountMessage(1, 1, "member"), "must have exactly 1 member"},
		{CountMessage(1, 2, "item"), "must have between 1 and 2 items"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}
