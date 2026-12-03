package bites_test

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/nevindra/bites"
)

// The rows of the refusal table of ADR 0007 for the rules a type carries in its methods (Length,
// Range, Items, Members, Unique, MultipleOf, the exclusive bounds, Pattern, Format, Check, Values),
// its Example, its Descriptions and DeprecatedFields, and a JSONSchema method. The harness (here,
// at, the runner and the shared fixtures) is refusal_test.go.

// The types of the CSV and near-name rows (ADR 0042, ADR 0021): a CommaSeparated that is not the
// rule, and a method one edit from a rule's name with the rule's shape.
type (
	typoSlug string
	typoTags []string
	typoQty  int
)

func (typoSlug) Lenght() (min, max int) { return 3, 40 }
func (typoTags) Item() (min, max int)   { return 1, 5 }
func (typoQty) Rnage() (min, max int64) { return 1, 99 }

type (
	TypoLength struct{ Query struct{ Slug typoSlug } }
	TypoItems  struct{ Body struct{ Tags typoTags } }
	TypoInBody struct {
		Body struct{ Lines []struct{ Qty typoQty } }
	}
	BadEnum struct{ Query struct{ Kind emptyKind } }
)

type (
	BadLengthBody struct {
		Body struct{ Name badLength }
	}
	CountLengthBody struct {
		Body struct{ Name lengthIsACount }
	}
	RangeOnStringQuery struct {
		Query struct{ Name rangeOnString }
	}
	LengthOnIntBody struct {
		Body struct{ N lengthOnInt }
	}
	CheckBoolBody struct {
		Body struct{ Mail checkReturnsBool }
	}
	KeyedBody struct {
		Body struct{ ByName map[bites.NonEmpty]int }
	}
	BadLengthQuery struct {
		Query struct{ Name badLength }
	}
	BadOwnRangeBody struct {
		Body struct{ N badOwnRange }
	}
	NarrowRangeBody struct {
		Body struct{ N narrowRange }
	}
	WholeRangeBody struct {
		Body struct{ N wholeRange }
	}
	WholeLengthBody struct {
		Body struct{ S wholeLength }
	}
	PtrCheckBody struct {
		Body struct{ Mail ptrCheck }
	}
	BadItemsBody struct {
		Body struct{ L badItems }
	}
	ZeroMaxItemsBody struct {
		Body struct{ L zeroMaxItems }
	}
	CountItemsBody struct {
		Body struct{ L itemsIsACount }
	}
	ItemsOnStringQuery struct {
		Query struct{ S itemsOnString }
	}
	ItemsOnBytesBody struct {
		Body struct{ B itemsOnBytes }
	}
	BadItemsQuery struct {
		Query struct{ L badItems }
	}
	EmptyFormatBody struct {
		Body struct{ S emptyFormat }
	}
	FormatLayoutBody struct {
		Body struct{ S formatLayout }
	}
	FormatOnIntBody struct {
		Body struct{ N formatOnInt }
	}
	EmptyFormatOut   struct{ S emptyFormat }
	EmptyPatternBody struct {
		Body struct{ S emptyPattern }
	}
	BrokenPatternBody struct {
		Body struct{ S brokenPattern }
	}
	DotPatternBody struct {
		Body struct{ S dotPattern }
	}
	SpacePatternBody struct {
		Body struct{ S spacePattern }
	}
	NamedPatternBody struct {
		Body struct{ S namedPattern }
	}
	FlagPatternBody struct {
		Body struct{ S flagPattern }
	}
	TextAnchorPatternBody struct {
		Body struct{ S textAnchorPattern }
	}
	PosixPatternBody struct {
		Body struct{ S posixPattern }
	}
	ScriptPatternBody struct {
		Body struct{ S scriptPattern }
	}
	BracePatternBody struct {
		Body struct{ S bracePattern }
	}
	ClassEscapeRangePatternBody struct {
		Body struct{ S classEscapeRangePattern }
	}
	AnchorRepeatPatternBody struct {
		Body struct{ S anchorRepeatPattern }
	}
	IntPatternBody struct {
		Body struct{ S intPattern }
	}
	PatternIsALayoutBody struct {
		Body struct{ S patternIsALayout }
	}
	EnumPatternBody struct {
		Body struct{ S enumPattern }
	}
	TextPatternBody struct {
		Body struct{ S textPattern }
	}
	NaNRangeBody struct {
		Body struct{ F nanRange }
	}
	InfRangeBody struct {
		Body struct{ F infRange }
	}
	BackwardsFloatRangeBody struct {
		Body struct{ F backwardsFloatRange }
	}
	WholeFloatRangeBody struct {
		Body struct{ F wholeFloatRange }
	}
	WholeFloat32RangeBody struct {
		Body struct{ F wholeFloat32Range }
	}
	WideFloat32RangeBody struct {
		Body struct{ F wideFloat32Range }
	}
	IntRangeOnFloatBody struct {
		Body struct{ F intRangeOnFloat }
	}
	FloatRangeOnIntBody struct {
		Body struct{ N floatRangeOnInt }
	}
	FloatRangeIsACountBody struct {
		Body struct{ F floatRangeIsACount }
	}
	CheckedFormatOnListBody struct {
		Body struct{ L checkedFormatOnList }
	}
	CheckedFormatOnEnumBody struct {
		Body struct{ S checkedFormatOnEnum }
	}
	CheckedFormatOnTextBody struct {
		Body struct{ S checkedFormatOnText }
	}
	CheckedFormatOnListOut struct{ L checkedFormatOnList }
)

type (
	badItems                []string
	zeroMaxItems            []string
	itemsIsACount           []string
	itemsOnString           string
	itemsOnBytes            []byte
	emptyFormat             string
	formatLayout            string
	formatOnInt             int32
	emptyPattern            string
	brokenPattern           string
	dotPattern              string
	spacePattern            string
	namedPattern            string
	flagPattern             string
	textAnchorPattern       string
	posixPattern            string
	scriptPattern           string
	bracePattern            string
	classEscapeRangePattern string
	anchorRepeatPattern     string
	intPattern              int32
	patternIsALayout        string
	enumPattern             string
	textPattern             string
)

func (badItems) Items() (int, int)        { return 4, 2 }
func (zeroMaxItems) Items() (int, int)    { return 0, 0 }
func (itemsIsACount) Items() int          { return 0 }
func (itemsOnString) Items() (int, int)   { return 1, 2 }
func (itemsOnBytes) Items() (int, int)    { return 1, 2 }
func (emptyFormat) Format() string        { return "" }
func (formatLayout) Format(string) string { return "x" }
func (formatOnInt) Format() string        { return "port" }

func (emptyPattern) Pattern() string            { return "" }
func (brokenPattern) Pattern() string           { return `^[a-$` }
func (dotPattern) Pattern() string              { return `^.+$` }
func (spacePattern) Pattern() string            { return `^\s*$` }
func (namedPattern) Pattern() string            { return `(?P<year>\d{4})` }
func (flagPattern) Pattern() string             { return `(?i)abc` }
func (textAnchorPattern) Pattern() string       { return `\Aabc\z` }
func (posixPattern) Pattern() string            { return `^[[:alpha:]]+$` }
func (scriptPattern) Pattern() string           { return `^\pL+$` }
func (bracePattern) Pattern() string            { return `a{` }
func (classEscapeRangePattern) Pattern() string { return `[\d-x]` }
func (anchorRepeatPattern) Pattern() string     { return `^*a` }
func (intPattern) Pattern() string              { return `^a$` }
func (patternIsALayout) Pattern(string) string  { return `^a$` }
func (enumPattern) Pattern() string             { return `^a$` }
func (enumPattern) Values() []enumPattern       { return []enumPattern{"a"} }
func (*textPattern) Pattern() string            { return `^a$` }
func (*textPattern) UnmarshalText([]byte) error { return nil }

type (
	nanRange            float64
	infRange            float64
	backwardsFloatRange float64
	wholeFloatRange     float64
	wholeFloat32Range   float32
	wideFloat32Range    float32
	intRangeOnFloat     float64
	floatRangeOnInt     int64
	floatRangeIsACount  float64
	checkedFormatOnList []string
	checkedFormatOnEnum string
	checkedFormatOnText string
)

func (nanRange) Range() (float64, float64)                { return math.NaN(), 1 }
func (infRange) Range() (float64, float64)                { return 0, math.Inf(1) }
func (backwardsFloatRange) Range() (float64, float64)     { return 5, 1.5 }
func (wholeFloatRange) Range() (float64, float64)         { return -math.MaxFloat64, math.MaxFloat64 }
func (wholeFloat32Range) Range() (float64, float64)       { return -math.MaxFloat32, math.MaxFloat32 }
func (wideFloat32Range) Range() (float64, float64)        { return 0, 1e39 }
func (intRangeOnFloat) Range() (int64, int64)             { return 1, 9 }
func (floatRangeOnInt) Range() (float64, float64)         { return 0.5, 9 }
func (floatRangeIsACount) Range() float64                 { return 1 }
func (checkedFormatOnList) Format() string                { return "email" }
func (checkedFormatOnEnum) Format() string                { return "uuid" }
func (checkedFormatOnEnum) Values() []checkedFormatOnEnum { return []checkedFormatOnEnum{"a"} }
func (*checkedFormatOnText) Format() string               { return "hostname" }
func (*checkedFormatOnText) UnmarshalText([]byte) error   { return nil }

type ptrCheck string

func (*ptrCheck) Check() error { return nil }

type badLength string

func (badLength) Length() (int, int) { return 5, 2 }

type badOwnRange int

func (badOwnRange) Range() (int64, int64) { return 9, 1 }

type wholeRange int64

func (wholeRange) Range() (int64, int64) { return math.MinInt64, math.MaxInt64 }

type wholeLength string

func (wholeLength) Length() (int, int) { return 0, math.MaxInt }

type narrowRange int32

func (narrowRange) Range() (int64, int64) { return 1, 9 }

type (
	lengthIsACount   string
	rangeOnString    string
	lengthOnInt      int
	checkReturnsBool string
)

func (lengthIsACount) Length() int      { return 0 }
func (rangeOnString) Range() (int, int) { return 1, 64 }
func (lengthOnInt) Length() (int, int)  { return 1, 9 }
func (checkReturnsBool) Check() bool    { return true }

type emptyKind string

func (emptyKind) Values() []emptyKind { return nil }

type (
	typoBody    struct{ Name string }
	typoOut     struct{ Total int }
	typoPath    struct{ ID int64 }
	TypoBodyIn  struct{ Body typoBody }
	TypoOutIn   struct{}
	TypoQueryIn struct{ Query typoQuery }
	typoQuery   struct{ Page int }
)

func (typoBody) Descriptions() map[string]string  { return map[string]string{"Nmae": "x", "Name": "ok"} }
func (typoOut) Descriptions() map[string]string   { return map[string]string{"Totl": "x"} }
func (typoQuery) Descriptions() map[string]string { return map[string]string{"Pag": "x"} }

type EmbeddedTypoIn struct{ Query struct{ typoQuery } }

func typoOutOut(context.Context, Empty) (typoOut, error) { return typoOut{}, nil }

func TestEveryMistakeInARuleOfATypeIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_rules_test.go", []refusal{
		{"a method one edit from Length", func(a *bites.App) { here(); a.Get("/x", ok[TypoLength]) },
			"GET /x: TypoLength.Query.Slug: typoSlug has a method Lenght, one edit from the rule Length, which Registration reads and would not find; did you mean Length? Rename it Length if it states the rule, or give it a name that is not one edit from a rule's if it means something else", false},
		{"a method one edit from Items in a JSON Body", func(a *bites.App) { here(); a.Post("/x", ok[TypoItems]) },
			"POST /x: TypoItems.Body.Tags: typoTags has a method Item, one edit from the rule Items, which Registration reads and would not find; did you mean Items? Rename it Items if it states the rule, or give it a name that is not one edit from a rule's if it means something else", false},
		{"a method one edit from Range on a list element", func(a *bites.App) { here(); a.Post("/x", ok[TypoInBody]) },
			"POST /x: TypoInBody.Body.Lines.Qty: typoQty has a method Rnage, one edit from the rule Range, which Registration reads and would not find; did you mean Range? Rename it Range if it states the rule, or give it a name that is not one edit from a rule's if it means something else", false},
		{"an enum that lists nothing", func(a *bites.App) { here(); a.Get("/x", ok[BadEnum]) },
			"GET /x: BadEnum.Query.Kind: bites_test.emptyKind: Values returned nothing, so no request could ever be valid", false},
		{"a named string type whose Length is not a length, in Body", func(a *bites.App) { here(); a.Post("/x", ok[BadLengthBody]) },
			"POST /x: BadLengthBody.Body.Name: bites_test.badLength.Length returns (5, 2), which is not a length: it must be 0 <= min <= max with max at least 1", false},
		{"a Length method that means something else", func(a *bites.App) { here(); a.Post("/x", ok[CountLengthBody]) },
			"POST /x: CountLengthBody.Body.Name: bites_test.lengthIsACount has a Length method, so it carries a bound, but Length must be func() (min, max int): rename the method if it means something else", false},
		{"a Range on a string type", func(a *bites.App) { here(); a.Get("/x", ok[RangeOnStringQuery]) },
			"GET /x: RangeOnStringQuery.Query.Name: bites_test.rangeOnString has a Range method, but a string type's bound is its length: name it Length, func() (min, max int), in characters", false},
		{"a Length on an integer type", func(a *bites.App) { here(); a.Post("/x", ok[LengthOnIntBody]) },
			"POST /x: LengthOnIntBody.Body.N: bites_test.lengthOnInt has a Length method, but an integer type's bound is its value: name it Range, func() (min, max int64)", false},
		{"a Check method that is not func() error", func(a *bites.App) { here(); a.Post("/x", ok[CheckBoolBody]) },
			"POST /x: CheckBoolBody.Body.Mail: bites_test.checkReturnsBool has a Check method, so it checks its value, but Check must be func() error: rename the method if it means something else", false},
		{"a named string type whose Length is not a length", func(a *bites.App) { here(); a.Get("/x", ok[BadLengthQuery]) },
			"GET /x: BadLengthQuery.Query.Name: bites_test.badLength.Length returns (5, 2), which is not a length: it must be 0 <= min <= max with max at least 1", false},
		{"a named integer type whose Range has max below min", func(a *bites.App) { here(); a.Post("/x", ok[BadOwnRangeBody]) },
			"POST /x: BadOwnRangeBody.Body.N: bites_test.badOwnRange.Range returns (9, 1), and max is below min, so no value could be valid", false},
		{"a Range on an integer type other than int and int64", func(a *bites.App) { here(); a.Post("/x", ok[NarrowRangeBody]) },
			"POST /x: NarrowRangeBody.Body.N: bites_test.narrowRange has a Range, which is read on an int or int64 type, and bites_test.narrowRange is a int32", false},
		{"a Check with a pointer receiver", func(a *bites.App) { here(); a.Post("/x", ok[PtrCheckBody]) },
			"POST /x: PtrCheckBody.Body.Mail: bites_test.ptrCheck.Check has a pointer receiver, but a value is checked as it was decoded and must not be kept: declare it on ptrCheck", false},
		{"an Items whose max is below its min", func(a *bites.App) { here(); a.Post("/x", ok[BadItemsBody]) },
			"POST /x: BadItemsBody.Body.L: bites_test.badItems.Items returns (4, 2), which is not a count of items: it must be 0 <= min <= max with max at least 1", false},
		{"an Items whose max is below one", func(a *bites.App) { here(); a.Post("/x", ok[ZeroMaxItemsBody]) },
			"POST /x: ZeroMaxItemsBody.Body.L: bites_test.zeroMaxItems.Items returns (0, 0), which is not a count of items: it must be 0 <= min <= max with max at least 1", false},
		{"an Items method that means something else", func(a *bites.App) { here(); a.Post("/x", ok[CountItemsBody]) },
			"POST /x: CountItemsBody.Body.L: bites_test.itemsIsACount has a Items method, so it carries a bound, but Items must be func() (min, max int): rename the method if it means something else", false},
		{"an Items on a string type", func(a *bites.App) { here(); a.Get("/x", ok[ItemsOnStringQuery]) },
			"GET /x: ItemsOnStringQuery.Query.S: bites_test.itemsOnString has an Items method, but Items bounds a list: it is read on a named slice type, and bites_test.itemsOnString is a string", false},
		{"an Items on a byte slice type", func(a *bites.App) { here(); a.Post("/x", ok[ItemsOnBytesBody]) },
			"POST /x: ItemsOnBytesBody.Body.B: bites_test.itemsOnBytes has an Items method, but it decodes itself, so its items are not counted", false},
		{"a list type whose Items is not a count, in Query", func(a *bites.App) { here(); a.Get("/x", ok[BadItemsQuery]) },
			"GET /x: BadItemsQuery.Query.L: bites_test.badItems.Items returns (4, 2), which is not a count of items: it must be 0 <= min <= max with max at least 1", false},
		{"a Format that returns an empty string", func(a *bites.App) { here(); a.Post("/x", ok[EmptyFormatBody]) },
			"POST /x: EmptyFormatBody.Body.S: bites_test.emptyFormat.Format returns an empty string, which names no format: remove the method or name one", false},
		{"a Format that returns an empty string, in a response", func(a *bites.App) { here(); a.Get("/x", outOf[EmptyFormatOut]) },
			"GET /x: the output type cannot be written as JSON: EmptyFormatOut.S: bites_test.emptyFormat.Format returns an empty string, which names no format: remove the method or name one", false},
		{"a Format method that means something else", func(a *bites.App) { here(); a.Post("/x", ok[FormatLayoutBody]) },
			"POST /x: FormatLayoutBody.Body.S: bites_test.formatLayout has a Format method, so it names its format in the API document, but Format must be func() string: rename the method if it means something else", false},
		{"a Format on an integer type, which has a format of its own", func(a *bites.App) { here(); a.Post("/x", ok[FormatOnIntBody]) },
			"POST /x: FormatOnIntBody.Body.N: bites_test.formatOnInt has a Format method, but Format is read on a string type: the API document already gives a int32 its own format", false},
		{"an ExclusiveMin on an integer type", func(a *bites.App) { here(); a.Post("/x", ok[ExMinOnIntBody]) },
			"POST /x: ExMinOnIntBody.Body.N: bites_test.exMinOnInt has an ExclusiveMin method, but an integer's bound is stated once, as Range, func() (min, max int64), both included: for a value above n write Range(n+1, ...) and for a value below n write Range(..., n-1)", false},
		{"an ExclusiveMin beside a Range that bounds the minimum", func(a *bites.App) { here(); a.Post("/x", ok[ExBothMinBody]) },
			"POST /x: ExBothMinBody.Body.N: bites_test.exBothMin has ExclusiveMin and a Range that already bounds the minimum (1): a side is stated once, so leave Range's min at -math.MaxFloat64 and keep the exclusive bound, or drop ExclusiveMin", false},
		{"an ExclusiveMax beside a Range that bounds the maximum", func(a *bites.App) { here(); a.Post("/x", ok[ExBothMaxBody]) },
			"POST /x: ExBothMaxBody.Body.N: bites_test.exBothMax has ExclusiveMax and a Range that already bounds the maximum (10): a side is stated once, so leave Range's max at math.MaxFloat64 and keep the exclusive bound, or drop ExclusiveMax", false},
		{"exclusive bounds that leave no value", func(a *bites.App) { here(); a.Post("/x", ok[ExEmptyBody]) },
			"POST /x: ExEmptyBody.Body.N: bites_test.exEmpty states a minimum of 5 and a maximum of 5, and an exclusive bound leaves no value between them", false},
		{"an ExclusiveMin with another signature", func(a *bites.App) { here(); a.Post("/x", ok[ExWrongSigBody]) },
			"POST /x: ExWrongSigBody.Body.N: bites_test.exclWrongSig has a ExclusiveMin method, so it carries a rule, but ExclusiveMin must be func() float64: rename the method if it means something else", false},
		{"an ExclusiveMax on a string type", func(a *bites.App) { here(); a.Post("/x", ok[ExOnStringBody]) },
			"POST /x: ExOnStringBody.Body.N: bites_test.exOnString has a ExclusiveMax method, but ExclusiveMax is read on a number type and bites_test.exOnString is a string: a string's bound is its length, a Length method, func() (min, max int), in characters", false},
		{"an ExclusiveMin at the limit of its type", func(a *bites.App) { here(); a.Post("/x", ok[ExAtLimitBody]) },
			"POST /x: ExAtLimitBody.Body.N: bites_test.exAtLimit.ExclusiveMin returns -1.7976931348623157e+308, which is the limit of float64 and not a bound: drop the method, or give a number inside the type's range", false},
		{"an ExclusiveMax that is NaN", func(a *bites.App) { here(); a.Post("/x", ok[ExNaNBody]) },
			"POST /x: ExNaNBody.Body.N: bites_test.exNaN.ExclusiveMax returns NaN, and a bound must be a finite number", false},
		{"a MultipleOf of zero on an integer type", func(a *bites.App) { here(); a.Post("/x", ok[MulZeroIntBody]) },
			"POST /x: MulZeroIntBody.Body.N: bites_test.mulZeroInt.MultipleOf returns 0, and a step must be at least 1", false},
		{"a MultipleOf of one on an integer type", func(a *bites.App) { here(); a.Post("/x", ok[MulOneIntBody]) },
			"POST /x: MulOneIntBody.Body.N: bites_test.mulOneInt.MultipleOf returns 1, and every integer is a multiple of 1, so it bounds nothing: drop the method", false},
		{"a MultipleOf below zero on a float type", func(a *bites.App) { here(); a.Post("/x", ok[MulNegFloatBody]) },
			"POST /x: MulNegFloatBody.Body.N: bites_test.mulNegFloat.MultipleOf returns -0.5, and a step must be greater than 0", false},
		{"a MultipleOf on a string type", func(a *bites.App) { here(); a.Post("/x", ok[MulOnStringBody]) },
			"POST /x: MulOnStringBody.Body.N: bites_test.mulOnString has a MultipleOf method, but MultipleOf is read on a number type and bites_test.mulOnString is a string: a string's bound is its length, a Length method, func() (min, max int), in characters", false},
		{"a MultipleOf on an integer type other than int and int64", func(a *bites.App) { here(); a.Post("/x", ok[MulOnInt32Body]) },
			"POST /x: MulOnInt32Body.Body.N: bites_test.mulOnInt32 has a MultipleOf, which is read on an int or int64 type, and bites_test.mulOnInt32 is a int32", false},
		{"a MultipleOf on a bool type", func(a *bites.App) { here(); a.Post("/x", ok[MulOnBoolBody]) },
			"POST /x: MulOnBoolBody.Body.N: bites_test.mulOnBool has a MultipleOf method, but MultipleOf is read on an int, int64, float32 or float64 type, and bites_test.mulOnBool is a bool", false},
		{"an integer MultipleOf with a Range that holds no multiple", func(a *bites.App) { here(); a.Post("/x", ok[MulNoneInRangeBody]) },
			"POST /x: MulNoneInRangeBody.Body.N: bites_test.mulNoneInRange.Range returns (6, 9) and MultipleOf returns 5, and no integer between the two is a multiple of 5, so no value could be valid", false},
		{"a MultipleOf with another signature", func(a *bites.App) { here(); a.Post("/x", ok[MulWrongSigBody]) },
			"POST /x: MulWrongSigBody.Body.N: bites_test.mulWrongSig has a MultipleOf method, so it carries a rule, but MultipleOf must be func() int64: rename the method if it means something else", false},
		{"a float MultipleOf with a range that holds no multiple", func(a *bites.App) { here(); a.Post("/x", ok[MulFloatNoneInBody]) },
			"POST /x: MulFloatNoneInBody.Body.N: bites_test.mulFloatNoneIn states a minimum of 0.011, a maximum of 0.019 and MultipleOf 0.01, and no number between the two is a multiple of it, so no value could be valid", false},
		{"a MultipleOf on a slice type", func(a *bites.App) { here(); a.Post("/x", ok[MulOnSliceBody]) },
			"POST /x: MulOnSliceBody.Body.N: bites_test.mulOnSlice has a MultipleOf method, but MultipleOf is read on an int, int64, float32 or float64 type, and bites_test.mulOnSlice is a slice", false},
		{"a Unique that returns false", func(a *bites.App) { here(); a.Post("/x", ok[UniqueFalseBody]) },
			"POST /x: UniqueFalseBody.Body.L: bites_test.uniqueFalse.Unique returns false, which states nothing: drop the method, since a list may repeat an item unless Unique returns true", false},
		{"a Unique on a map type", func(a *bites.App) { here(); a.Post("/x", ok[UniqueOnMapBody]) },
			"POST /x: UniqueOnMapBody.Body.M: bites_test.uniqueOnMap has a Unique method, but Unique says a list holds no item twice: it is read on a named slice type, and bites_test.uniqueOnMap is a map", false},
		{"a Unique on a string type", func(a *bites.App) { here(); a.Post("/x", ok[UniqueOnStringBody]) },
			"POST /x: UniqueOnStringBody.Body.S: bites_test.uniqueOnString has a Unique method, but Unique says a list holds no item twice: it is read on a named slice type, and bites_test.uniqueOnString is a string", false},
		{"a Unique on a list of structs", func(a *bites.App) { here(); a.Post("/x", ok[UniqueOfStructsBody]) },
			"POST /x: UniqueOfStructsBody.Body.L: bites_test.uniqueOfStructs.Unique cannot be checked: its item type struct { A string } is a struct, and only a string, boolean, number, UUID or ULID has an equality a client can be told: state which part of the item must not repeat in the Input's Validate", false},
		{"a Unique with another signature", func(a *bites.App) { here(); a.Post("/x", ok[UniqueWrongSigBody]) },
			"POST /x: UniqueWrongSigBody.Body.L: bites_test.uniqueWrongSig has a Unique method, so it says its items are distinct, but Unique must be func() bool: rename the method if it means something else", false},
		{"a Unique on a byte slice type", func(a *bites.App) { here(); a.Post("/x", ok[UniqueOnBytesBody]) },
			"POST /x: UniqueOnBytesBody.Body.B: bites_test.uniqueOnBytes has a Unique method, but it decodes itself, so its items are not counted", false},
		{"a Unique on an integer type", func(a *bites.App) { here(); a.Post("/x", ok[UniqueOnIntBody]) },
			"POST /x: UniqueOnIntBody.Body.N: bites_test.uniqueOnInt has a Unique method, but Unique says a list holds no item twice: it is read on a named slice type, and bites_test.uniqueOnInt is a int", false},
		{"a Unique that returns false, in Query", func(a *bites.App) { here(); a.Get("/x", ok[UniqueFalseQuery]) },
			"GET /x: UniqueFalseQuery.Query.L: bites_test.uniqueFalse.Unique returns false, which states nothing: drop the method, since a list may repeat an item unless Unique returns true", false},
		{"a Members on a list type", func(a *bites.App) { here(); a.Post("/x", ok[MembersOnListBody]) },
			"POST /x: MembersOnListBody.Body.L: bites_test.membersOnList has a Members method, but Members bounds a map and bites_test.membersOnList is a list: a list's length is its Items method, func() (min, max int)", false},
		{"a Members on a string type", func(a *bites.App) { here(); a.Post("/x", ok[MembersOnStringBody]) },
			"POST /x: MembersOnStringBody.Body.S: bites_test.membersOnString has a Members method, but Members bounds a map: it is read on a named map type, and bites_test.membersOnString is a string", false},
		{"a Members that is not a count", func(a *bites.App) { here(); a.Post("/x", ok[MembersBadBody]) },
			"POST /x: MembersBadBody.Body.M: bites_test.membersBad.Members returns (3, 1), which is not a count of members: it must be 0 <= min <= max with max at least 1", false},
		{"an Items on a map type", func(a *bites.App) { here(); a.Post("/x", ok[ItemsOnMapBody]) },
			"POST /x: ItemsOnMapBody.Body.M: bites_test.itemsOnMap has an Items method, but Items bounds a list and bites_test.itemsOnMap is a map: a map's size is its Members method, func() (min, max int)", false},
		{"a Members with another signature", func(a *bites.App) { here(); a.Post("/x", ok[MembersWrongSigBody]) },
			"POST /x: MembersWrongSigBody.Body.M: bites_test.membersWrongSig has a Members method, so it carries a bound, but Members must be func() (min, max int): rename the method if it means something else", false},
		{"a Members on an integer type", func(a *bites.App) { here(); a.Post("/x", ok[MembersOnIntBody]) },
			"POST /x: MembersOnIntBody.Body.N: bites_test.membersOnInt has a Members method, but Members bounds a map: it is read on a named map type, and bites_test.membersOnInt is a int", false},
		{"a Pattern that returns an empty string", func(a *bites.App) { here(); a.Post("/x", ok[EmptyPatternBody]) },
			"POST /x: EmptyPatternBody.Body.S: bites_test.emptyPattern.Pattern returns an empty string, which every value matches: remove the method or write a pattern", false},
		{"a Pattern that does not compile", func(a *bites.App) { here(); a.Post("/x", ok[BrokenPatternBody]) },
			"POST /x: BrokenPatternBody.Body.S: bites_test.brokenPattern.Pattern \"^[a-$\" does not compile: error parsing regexp: invalid character class range: `a-$`", false},
		{"a Pattern that uses the dot", func(a *bites.App) { here(); a.Post("/x", ok[DotPatternBody]) },
			"POST /x: DotPatternBody.Body.S: bites_test.dotPattern.Pattern \"^.+$\" uses ., which RE2 reads as any character but \\n and ECMA-262 as any but \\n, \\r, U+2028 and U+2029: write the class, as [^\\n\\r]", false},
		{"a Pattern that uses \\s", func(a *bites.App) { here(); a.Post("/x", ok[SpacePatternBody]) },
			"POST /x: SpacePatternBody.Body.S: bites_test.spacePattern.Pattern \"^\\\\s*$\" uses \\s, which RE2 reads as [\\t\\n\\f\\r ] and ECMA-262 as that and \\v, U+00A0, U+FEFF and the Unicode spaces: write the class, as [ \\t\\n\\r\\f]", false},
		{"a Pattern with a (?P<name>) group", func(a *bites.App) { here(); a.Post("/x", ok[NamedPatternBody]) },
			"POST /x: NamedPatternBody.Body.S: bites_test.namedPattern.Pattern \"(?P<year>\\\\d{4})\" uses a (?P<name>...) group, which ECMA-262 does not have: write (?<name>...) or (...)", false},
		{"a Pattern with an inline flag", func(a *bites.App) { here(); a.Post("/x", ok[FlagPatternBody]) },
			"POST /x: FlagPatternBody.Body.S: bites_test.flagPattern.Pattern \"(?i)abc\" uses a flag or lookaround group (?i, which ECMA-262 does not read as RE2 does: only (?:...) and (?<name>...) are allowed", false},
		{"a Pattern with \\A and \\z", func(a *bites.App) { here(); a.Post("/x", ok[TextAnchorPatternBody]) },
			"POST /x: TextAnchorPatternBody.Body.S: bites_test.textAnchorPattern.Pattern \"\\\\Aabc\\\\z\" uses the escape \\A, which RE2 and ECMA-262 (with the u flag) do not read alike: only \\d \\D \\w \\W \\b \\B \\t \\n \\r \\f \\v \\xHH, \\p{X} and a backslash before ^$\\.*+?()[]{}|/ are allowed", false},
		{"a Pattern with a POSIX class", func(a *bites.App) { here(); a.Post("/x", ok[PosixPatternBody]) },
			"POST /x: PosixPatternBody.Body.S: bites_test.posixPattern.Pattern \"^[[:alpha:]]+$\" uses a POSIX class like [[:alpha:]], which ECMA-262 does not have: write the range, as a-zA-Z", false},
		{"a Pattern with \\p without braces", func(a *bites.App) { here(); a.Post("/x", ok[ScriptPatternBody]) },
			"POST /x: ScriptPatternBody.Body.S: bites_test.scriptPattern.Pattern \"^\\\\pL+$\" uses \\p other than \\p{L} with a general category name: ECMA-262 has no one-letter \\pL and reads scripts as \\p{Script=Greek}", false},
		{"a Pattern with a { that is not a repeat count", func(a *bites.App) { here(); a.Post("/x", ok[BracePatternBody]) },
			"POST /x: BracePatternBody.Body.S: bites_test.bracePattern.Pattern \"a{\" has a { that does not begin a repeat count, which ECMA-262 refuses: write \\{", false},
		{"a Pattern with a class escape as a range start", func(a *bites.App) { here(); a.Post("/x", ok[ClassEscapeRangePatternBody]) },
			"POST /x: ClassEscapeRangePatternBody.Body.S: bites_test.classEscapeRangePattern.Pattern \"[\\\\d-x]\" uses a range with \\d, \\D, \\w or \\W as its start, which ECMA-262 refuses", false},
		{"a Pattern that repeats an anchor", func(a *bites.App) { here(); a.Post("/x", ok[AnchorRepeatPatternBody]) },
			"POST /x: AnchorRepeatPatternBody.Body.S: bites_test.anchorRepeatPattern.Pattern \"^*a\" repeats an anchor, which ECMA-262 refuses", false},
		{"a Pattern on an integer type", func(a *bites.App) { here(); a.Post("/x", ok[IntPatternBody]) },
			"POST /x: IntPatternBody.Body.S: bites_test.intPattern has a Pattern method, but Pattern is read on a string type, and bites_test.intPattern is a int32", false},
		{"a Pattern method that means something else", func(a *bites.App) { here(); a.Post("/x", ok[PatternIsALayoutBody]) },
			"POST /x: PatternIsALayoutBody.Body.S: bites_test.patternIsALayout has a Pattern method, so it carries a pattern, but Pattern must be func() string: rename the method if it means something else", false},
		{"a Pattern on an enum", func(a *bites.App) { here(); a.Post("/x", ok[EnumPatternBody]) },
			"POST /x: EnumPatternBody.Body.S: bites_test.enumPattern has a Pattern method and a Values method, but an enum lists every value it accepts: drop the Pattern", false},
		{"a Pattern on a type that decodes itself", func(a *bites.App) { here(); a.Post("/x", ok[TextPatternBody]) },
			"POST /x: TextPatternBody.Body.S: bites_test.textPattern has a Pattern method, but it decodes itself, so its pattern would not be checked", false},
		{"a Range on a float type with a NaN bound", func(a *bites.App) { here(); a.Post("/x", ok[NaNRangeBody]) }, `POST /x: NaNRangeBody.Body.F: bites_test.nanRange.Range returns (NaN, 1), and a bound must be a finite number: use -math.MaxFloat64 or math.MaxFloat64 for no bound on a side`, false},
		{"a Range on a float type with an infinite bound", func(a *bites.App) { here(); a.Post("/x", ok[InfRangeBody]) }, `POST /x: InfRangeBody.Body.F: bites_test.infRange.Range returns (0, +Inf), and a bound must be a finite number: use -math.MaxFloat64 or math.MaxFloat64 for no bound on a side`, false},
		{"a Range on a float type whose max is below its min", func(a *bites.App) { here(); a.Post("/x", ok[BackwardsFloatRangeBody]) }, `POST /x: BackwardsFloatRangeBody.Body.F: bites_test.backwardsFloatRange.Range returns (5, 1.5), and max is below min, so no value could be valid`, false},
		{"a Range on a float64 type that is the whole of it", func(a *bites.App) { here(); a.Post("/x", ok[WholeFloatRangeBody]) }, `POST /x: WholeFloatRangeBody.Body.F: bites_test.wholeFloatRange.Range returns the whole of float64 and bounds nothing: drop the method`, false},
		{"a Range on a float32 type that is the whole of it", func(a *bites.App) { here(); a.Post("/x", ok[WholeFloat32RangeBody]) }, `POST /x: WholeFloat32RangeBody.Body.F: bites_test.wholeFloat32Range.Range returns the whole of float32 and bounds nothing: drop the method`, false},
		{"a Range on a float32 type with a bound outside float32", func(a *bites.App) { here(); a.Post("/x", ok[WideFloat32RangeBody]) }, `POST /x: WideFloat32RangeBody.Body.F: bites_test.wideFloat32Range.Range returns (0, 1e+39), which is outside the range of a float32 (-3.4028234663852886e+38 to 3.4028234663852886e+38): use -math.MaxFloat32 or math.MaxFloat32 for no bound on a side, or make bites_test.wideFloat32Range a float64 type`, false},
		{"a Range with integer bounds on a float type", func(a *bites.App) { here(); a.Post("/x", ok[IntRangeOnFloatBody]) }, `POST /x: IntRangeOnFloatBody.Body.F: bites_test.intRangeOnFloat has a Range method that returns int64 bounds, but a float type's bound is float64: name it Range, func() (min, max float64), or make bites_test.intRangeOnFloat an int64 type`, false},
		{"a Range with float bounds on an integer type", func(a *bites.App) { here(); a.Post("/x", ok[FloatRangeOnIntBody]) }, `POST /x: FloatRangeOnIntBody.Body.N: bites_test.floatRangeOnInt has a Range method that returns float64 bounds, but an integer type's bound is int64: name it Range, func() (min, max int64), or make bites_test.floatRangeOnInt a float64 type`, false},
		{"a Range on a float type with another signature", func(a *bites.App) { here(); a.Post("/x", ok[FloatRangeIsACountBody]) }, `POST /x: FloatRangeIsACountBody.Body.F: bites_test.floatRangeIsACount has a Range method, so it carries a bound, but Range must be func() (min, max float64): rename the method if it means something else`, false},
		{"a checked Format on a type that is not a string", func(a *bites.App) { here(); a.Post("/x", ok[CheckedFormatOnListBody]) }, `POST /x: CheckedFormatOnListBody.Body.L: bites_test.checkedFormatOnList.Format returns "email", a format the framework checks, but bites_test.checkedFormatOnList is a slice and only a string can be checked: make it a string type, or name another format`, false},
		{"a checked Format on a type that is not a string, in a response", func(a *bites.App) { here(); a.Get("/x", outOf[CheckedFormatOnListOut]) }, `GET /x: the output type cannot be written as JSON: CheckedFormatOnListOut.L: bites_test.checkedFormatOnList.Format returns "email", a format the framework checks, but bites_test.checkedFormatOnList is a slice and only a string can be checked: make it a string type, or name another format`, false},
		{"a checked Format on an enum", func(a *bites.App) { here(); a.Post("/x", ok[CheckedFormatOnEnumBody]) }, `POST /x: CheckedFormatOnEnumBody.Body.S: bites_test.checkedFormatOnEnum has a Format method naming "uuid", which the framework checks, and a Values method, but an enum lists every value it accepts: drop the Format or the Values`, false},
		{"a checked Format on a type that decodes itself", func(a *bites.App) { here(); a.Post("/x", ok[CheckedFormatOnTextBody]) }, `POST /x: CheckedFormatOnTextBody.Body.S: bites_test.checkedFormatOnText has a Format method naming "hostname", which the framework checks, but it decodes itself, so its format would not be checked: drop the Format or check in its UnmarshalText`, false},
		{"a constraint type as a map key", func(a *bites.App) { here(); a.Post("/x", ok[KeyedBody]) },
			"POST /x: KeyedBody.Body.ByName: a map key cannot be bites.NonEmpty: a key is not checked against a constraint, so the type would promise what nothing enforces", false},
		{"Example that its own type refuses in a Body", func(a *bites.App) {
			here()
			a.Post("/x", docEcho[struct{ Body struct{ H exBadHandle } }, bites.NoContent])
		},
			"POST /x: the API description cannot describe the Body: exBadHandle.Example returns \"ab\", which its own type refuses: must be between 3 and 12 characters: change the value so the type accepts it", false},
		{"Example that its own type refuses in a Query", func(a *bites.App) {
			here()
			a.Get("/x", docEcho[struct{ Query struct{ H exBadHandle } }, bites.NoContent])
		},
			"GET /x: the API description cannot describe exBadHandle: exBadHandle.Example returns \"ab\", which its own type refuses: must be between 3 and 12 characters: change the value so the type accepts it", false},
		{"Example that panics", func(a *bites.App) {
			here()
			a.Get("/x", docEcho[struct{ Query struct{ P exPanicky } }, bites.NoContent])
		},
			"GET /x: the API description cannot describe exPanicky: exPanicky.Example panicked: no example today", false},
		{"Example that returns another type", func(a *bites.App) {
			here()
			a.Get("/x", docEcho[struct{ Query struct{ W exWrongSig } }, bites.NoContent])
		},
			"GET /x: the API description cannot describe exWrongSig: exWrongSig.Example has the signature func() string, but an example is a method that returns the type's own value: write func (exWrongSig) Example() exWrongSig, or rename the method", false},
		{"DeprecatedFields naming a field a Body does not have", func(a *bites.App) { here(); a.Post("/x", docEcho[struct{ Body exStaleDeprecation }, bites.NoContent]) },
			"POST /x: the API description cannot describe the Body: exStaleDeprecation.DeprecatedFields names Nmae, which is not a field of exStaleDeprecation on the wire (its fields: Name)", false},
		{"DeprecatedFields naming a field a Query does not have", func(a *bites.App) { here(); a.Get("/x", docEcho[struct{ Query exStaleSection }, bites.NoContent]) },
			"GET /x: struct { Query bites_test.exStaleSection }.Query.DeprecatedFields names Nmae, which is not a field of exStaleSection (its fields: Name)", false},
		{"a body field description that names no field", func(a *bites.App) { here(); a.Post("/x", ok[TypoBodyIn]) },
			"POST /x: the API description cannot describe the Body: typoBody.Descriptions names Nmae, which is not a field of typoBody on the wire (its fields: Name)", false},
		{"a response field description that names no field", func(a *bites.App) { here(); a.Get("/x", typoOutOut) },
			"GET /x: the API description cannot describe the response typoOut: typoOut.Descriptions names Totl, which is not a field of typoOut on the wire (its fields: Total)", false},
		{"a Range that is the whole of its type", func(a *bites.App) { here(); a.Post("/x", ok[WholeRangeBody]) },
			"POST /x: WholeRangeBody.Body.N: bites_test.wholeRange.Range returns the whole of int64 and bounds nothing: drop the method", false},
		{"a Length that is the whole of a string", func(a *bites.App) { here(); a.Post("/x", ok[WholeLengthBody]) },
			"POST /x: WholeLengthBody.Body.S: bites_test.wholeLength.Length returns (0, math.MaxInt), which is the whole of a string and bounds nothing: drop the method", false},
		{"an embedded section whose Descriptions names a field it lacks", func(a *bites.App) { here(); a.Get("/x", ok[EmbeddedTypoIn]) },
			"GET /x: typoQuery.Descriptions names Pag, which is not a field of typoQuery (its fields: Page)", false},
		{"a section field description that names no field", func(a *bites.App) { here(); a.Get("/x", ok[TypoQueryIn]) },
			"GET /x: TypoQueryIn.Query.Descriptions names Pag, which is not a field of typoQuery (its fields: Page)", false},
	})
}

// The types and Inputs of the refusals of ADR 0021's exclusive bounds, MultipleOf, Unique and Members.
type (
	exMinOnInt      int
	exBothMin       float64
	exBothMax       float64
	exEmpty         float64
	exclWrongSig    float64
	exOnString      string
	exAtLimit       float64
	exNaN           float64
	mulZeroInt      int
	mulOneInt       int
	mulNegFloat     float64
	mulOnString     string
	mulOnInt32      int32
	mulOnBool       bool
	mulNoneInRange  int
	mulWrongSig     int
	mulFloatNoneIn  float64
	mulOnSlice      []string
	uniqueFalse     []string
	uniqueOnMap     map[string]string
	uniqueOnString  string
	uniqueOfStructs []struct{ A string }
	uniqueWrongSig  []string
	uniqueOnBytes   []byte
	uniqueOnInt     int
	membersOnList   []string
	membersOnString string
	membersBad      map[string]string
	itemsOnMap      map[string]string
	membersWrongSig map[string]string
	membersOnInt    int
)

func (exMinOnInt) ExclusiveMin() float64 { return 0 }
func (exBothMin) Range() (min, max float64) {
	return 1, 10
}
func (exBothMin) ExclusiveMin() float64 { return 0 }
func (exBothMax) Range() (min, max float64) {
	return -math.MaxFloat64, 10
}
func (exBothMax) ExclusiveMax() float64 { return 5 }
func (exEmpty) ExclusiveMin() float64   { return 5 }
func (exEmpty) ExclusiveMax() float64   { return 5 }
func (exclWrongSig) ExclusiveMin() int  { return 0 }
func (exOnString) ExclusiveMax() float64 {
	return 5
}
func (exAtLimit) ExclusiveMin() float64 { return -math.MaxFloat64 }
func (exNaN) ExclusiveMax() float64     { return math.NaN() }

func (mulZeroInt) MultipleOf() int64    { return 0 }
func (mulOneInt) MultipleOf() int64     { return 1 }
func (mulNegFloat) MultipleOf() float64 { return -0.5 }
func (mulOnString) MultipleOf() int64   { return 3 }
func (mulOnInt32) MultipleOf() int64    { return 3 }
func (mulOnBool) MultipleOf() int64     { return 3 }
func (mulNoneInRange) Range() (min, max int64) {
	return 6, 9
}
func (mulNoneInRange) MultipleOf() int64 { return 5 }
func (mulWrongSig) MultipleOf() int      { return 5 }
func (mulFloatNoneIn) Range() (min, max float64) {
	return 0.011, 0.019
}
func (mulFloatNoneIn) MultipleOf() float64 { return 0.01 }
func (mulOnSlice) MultipleOf() float64     { return 0.5 }

func (uniqueFalse) Unique() bool      { return false }
func (uniqueOnMap) Unique() bool      { return true }
func (uniqueOnString) Unique() bool   { return true }
func (uniqueOfStructs) Unique() bool  { return true }
func (uniqueWrongSig) Unique() string { return "yes" }
func (uniqueOnBytes) Unique() bool    { return true }
func (uniqueOnInt) Unique() bool      { return true }

func (membersOnList) Members() (int, int)   { return 1, 2 }
func (membersOnString) Members() (int, int) { return 1, 2 }
func (membersBad) Members() (int, int)      { return 3, 1 }
func (itemsOnMap) Items() (int, int)        { return 1, 2 }
func (membersWrongSig) Members() int        { return 2 }
func (membersOnInt) Members() (int, int)    { return 1, 2 }

type (
	ExMinOnIntBody      struct{ Body struct{ N exMinOnInt } }
	ExBothMinBody       struct{ Body struct{ N exBothMin } }
	ExBothMaxBody       struct{ Body struct{ N exBothMax } }
	ExEmptyBody         struct{ Body struct{ N exEmpty } }
	ExWrongSigBody      struct{ Body struct{ N exclWrongSig } }
	ExOnStringBody      struct{ Body struct{ N exOnString } }
	ExAtLimitBody       struct{ Body struct{ N exAtLimit } }
	ExNaNBody           struct{ Body struct{ N exNaN } }
	MulZeroIntBody      struct{ Body struct{ N mulZeroInt } }
	MulOneIntBody       struct{ Body struct{ N mulOneInt } }
	MulNegFloatBody     struct{ Body struct{ N mulNegFloat } }
	MulOnStringBody     struct{ Body struct{ N mulOnString } }
	MulOnInt32Body      struct{ Body struct{ N mulOnInt32 } }
	MulOnBoolBody       struct{ Body struct{ N mulOnBool } }
	MulNoneInRangeBody  struct{ Body struct{ N mulNoneInRange } }
	MulWrongSigBody     struct{ Body struct{ N mulWrongSig } }
	MulFloatNoneInBody  struct{ Body struct{ N mulFloatNoneIn } }
	MulOnSliceBody      struct{ Body struct{ N mulOnSlice } }
	UniqueFalseBody     struct{ Body struct{ L uniqueFalse } }
	UniqueOnMapBody     struct{ Body struct{ M uniqueOnMap } }
	UniqueOnStringBody  struct{ Body struct{ S uniqueOnString } }
	UniqueOfStructsBody struct{ Body struct{ L uniqueOfStructs } }
	UniqueWrongSigBody  struct{ Body struct{ L uniqueWrongSig } }
	UniqueOnBytesBody   struct{ Body struct{ B uniqueOnBytes } }
	UniqueOnIntBody     struct{ Body struct{ N uniqueOnInt } }
	UniqueFalseQuery    struct{ Query struct{ L uniqueFalse } }
	MembersOnListBody   struct{ Body struct{ L membersOnList } }
	MembersOnStringBody struct{ Body struct{ S membersOnString } }
	MembersBadBody      struct{ Body struct{ M membersBad } }
	ItemsOnMapBody      struct{ Body struct{ M itemsOnMap } }
	MembersWrongSigBody struct{ Body struct{ M membersWrongSig } }
	MembersOnIntBody    struct{ Body struct{ N membersOnInt } }
)

// Types whose JSONSchema method is wrong in each way a refusal names (ADR 0076).
type (
	schemaWrongSig struct{ raw []byte }
	schemaNoJSON   struct{ A int }
	schemaInvalid  struct{ raw []byte }
	schemaTwice    struct{ raw []byte }

	OutWrongSig struct{ N schemaWrongSig }
	OutNoJSON   struct{ N schemaNoJSON }
	OutInvalid  struct{ N schemaInvalid }
	OutTwice    struct{ N schemaTwice }
)

func (s schemaWrongSig) MarshalJSON() ([]byte, error) { return s.raw, nil }
func (schemaWrongSig) JSONSchema() string             { return "object" }

func (schemaNoJSON) JSONSchema() bites.JSONSchema { return bites.JSONSchema{Type: "object"} }

func (s schemaInvalid) MarshalJSON() ([]byte, error) { return s.raw, nil }
func (schemaInvalid) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{Type: "object", Open: true}
}

func (s schemaTwice) MarshalJSON() ([]byte, error) { return s.raw, nil }
func (schemaTwice) JSONSchema() bites.JSONSchema   { return bites.JSONSchema{Type: "object"} }

func TestAJSONSchemaMethodThatCannotBeReadIsRefusedNamingWhatToChange(t *testing.T) {
	for _, c := range []struct {
		name string
		reg  func(*bites.App)
		opts []bites.Option
		want string
	}{
		{"a method with another signature", func(a *bites.App) { a.Get("/x", out[OutWrongSig]) }, nil,
			"GET /x: the API description cannot describe the response OutWrongSig: schemaWrongSig: bites_test.schemaWrongSig has a JSONSchema method that is not func() bites.JSONSchema, so it would never be read: change its signature to return the shape its own JSON methods write, or rename it"},
		{"a method on a type with no JSON method", func(a *bites.App) { a.Get("/x", out[OutNoJSON]) }, nil,
			"GET /x: the API description cannot describe the response OutNoJSON: schemaNoJSON: bites_test.schemaNoJSON has a JSONSchema method but no JSON method of its own, so its JSON is written from its fields and the method would hide them: drop the method, or give the type MarshalJSON"},
		{"a method that states a schema that is not valid", func(a *bites.App) { a.Get("/x", out[OutInvalid]) }, nil,
			`GET /x: the API description cannot describe the response OutInvalid: schemaInvalid: the JSONSchema method of bites_test.schemaInvalid states a schema that is not valid: Open is set but there are no Properties: Open says an object with Properties has members beyond them; for an object whose members are not stated, give Type "object" alone`},
		{"a method and a WithJSONSchema for the same type", func(a *bites.App) { a.Get("/x", out[OutTwice]) },
			[]bites.Option{bites.WithJSONSchema[schemaTwice](bites.JSONSchema{Type: "object"})}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				r := recover()
				got := fmt.Sprint(r)
				if c.want == "" {
					c.want = "WithJSONSchema[schemaTwice]: it states its schema through a JSONSchema method, and a type is described one way: drop the method, or this registration"
				}
				if r == nil || !strings.HasPrefix(got, c.want) {
					t.Fatalf("recovered %q\nwant      %q", got, c.want)
				}
			}()
			app := bites.New(c.opts...)
			app.Public()
			c.reg(app)
		})
	}
}

func TestAPropertyOfAJSONSchemaIsRefusedWhenItHasNoNameTwiceTheNameOrOpenWithNoProperties(t *testing.T) {
	for _, c := range []struct {
		name string
		s    bites.JSONSchema
		want string
	}{
		{"no name", bites.JSONSchema{Type: "object", Properties: []bites.JSONProperty{{Schema: bites.JSONSchema{Type: "string"}}}},
			"a property has no Name: give the member's name on the wire"},
		{"a name twice", bites.JSONSchema{Type: "object", Properties: []bites.JSONProperty{{Name: "a", Schema: bites.JSONSchema{Type: "string"}}, {Name: "a", Schema: bites.JSONSchema{Type: "string"}}}},
			`the property "a" is listed twice`},
		{"a bad schema inside a property", bites.JSONSchema{Type: "object", Properties: []bites.JSONProperty{{Name: "meta", Schema: bites.JSONSchema{Type: "object", Properties: []bites.JSONProperty{{Name: "n", Schema: bites.JSONSchema{Type: "text"}}}}}}},
			`the type is "text", which is not a JSON type: give one of string, number, integer, boolean, object, array, any (property "meta.n")`},
		{"properties on a string", bites.JSONSchema{Type: "string", Properties: []bites.JSONProperty{{Name: "a", Schema: bites.JSONSchema{Type: "string"}}}},
			`Properties and Open belong to an object, and the type is "string"`},
		{"items on an object", bites.JSONSchema{Type: "object", Items: &bites.JSONSchema{Type: "string"}},
			`Items belongs to an array, and the type is "object"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				got := fmt.Sprint(recover())
				if want := "WithJSONSchema[stamp]: " + c.want; !strings.HasPrefix(got, want) {
					t.Fatalf("recovered %q\nwant      %q", got, want)
				}
			}()
			bites.New(bites.WithJSONSchema[stamp](c.s))
		})
	}
}
