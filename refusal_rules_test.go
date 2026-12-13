package bites_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nevindra/bites"
)

// The rows of the refusal table of ADR 0007 for the rule tags of a field (validate, pattern and
// example, ADR 0021 and ADR 0020), for a type that still declares one of the rule methods that are
// no longer read, and for a type's Descriptions, DeprecatedFields and JSONSchema. The harness
// (here, at, the runner and the shared fixtures) is refusal_test.go.

type (
	nullVariantUnion struct {
		A bites.Opt[struct{ N int }]
		B bites.Opt[bites.Null[struct{ M int }]]
	}
	omittedEmbed struct{ Kept int }
)

func (nullVariantUnion) Discriminator() string { return "type" }

// The Inputs of the tag rows: one field each, whose tag is the mistake its row names.
type (
	TagTypo struct {
		Slug string `query:"slug" validate:"mx=40"`
	}
	TagSlugish struct {
		Body struct {
			Name string `validate:"slugish"`
		}
	}
	TagGte struct {
		Page int `query:"page" validate:"gte=1"`
	}
	TagLte struct {
		Body struct {
			Qty int `validate:"lte=99"`
		}
	}
	TagRequired struct {
		Body struct {
			Name string `validate:"required,max=40"`
		}
	}
	TagOmitempty struct {
		Sort string `query:"sort" validate:"omitempty,oneof=asc desc"`
	}
	TagCrossField struct {
		Body struct {
			Password string `validate:"eqfield=Confirm"`
		}
	}
	TagKeys struct {
		Filter map[string]string `query:"filter" validate:"dive,keys,oneof=a b,endkeys"`
	}
	TagTwice struct {
		Body struct {
			Name string `validate:"max=4,max=5"`
		}
	}
	TagNoArg struct {
		Body struct {
			Name string `validate:"max"`
		}
	}
	TagArg struct {
		Body struct {
			Tags []string `validate:"unique=true"`
		}
	}
	TagEmpty struct {
		Body struct {
			Name string `validate:""`
		}
	}
	TagComma struct {
		Body struct {
			Name string `validate:"min=1,,max=4"`
		}
	}
	TagMinAboveMax struct {
		Body struct {
			Name string `validate:"min=5,max=2"`
		}
	}
	TagMinAboveMaxQuery struct {
		Name string `query:"name" validate:"min=5,max=2"`
	}
	TagMaxZero struct {
		Body struct {
			Name string `validate:"max=0"`
		}
	}
	TagLenAndMin struct {
		Body struct {
			Code string `validate:"len=4,min=1"`
		}
	}
	TagLengthText struct {
		Body struct {
			Name string `validate:"max=ten"`
		}
	}
	TagLengthNeg struct {
		Body struct {
			Name string `validate:"min=-1"`
		}
	}
	TagMinOnBool struct {
		Body struct {
			On bool `validate:"min=1"`
		}
	}
	TagItemsBackwards struct {
		Body struct {
			Tags []string `validate:"min=4,max=2"`
		}
	}
	TagItemsZero struct {
		Body struct {
			Tags []string `validate:"max=0"`
		}
	}
	TagItemsBackwardsQuery struct {
		Tags []string `query:"tags" validate:"min=4,max=2"`
	}
	TagMembersBackwards struct {
		Body struct {
			Meta map[string]string `validate:"min=3,max=1"`
		}
	}
	TagMinOnBytes struct {
		Body struct {
			Blob []byte `validate:"min=1"`
		}
	}
	TagMinOnStruct struct {
		Body struct {
			Addr struct{ City string } `validate:"min=1"`
		}
	}
	TagOnText struct {
		Body struct {
			At bites.Date `validate:"min=1"`
		}
	}
	TagNarrowInt struct {
		Body struct {
			N int8 `validate:"max=300"`
		}
	}
	TagIntBackwards struct {
		Body struct {
			N int `validate:"min=9,max=1"`
		}
	}
	TagIntFraction struct {
		Body struct {
			N int `validate:"min=0.5"`
		}
	}
	TagGtOnInt struct {
		Body struct {
			N int `validate:"gt=0"`
		}
	}
	TagGtAndMin struct {
		Body struct {
			F float64 `validate:"gt=0,min=1"`
		}
	}
	TagLtAndMax struct {
		Body struct {
			F float64 `validate:"lt=1,max=1"`
		}
	}
	TagGtLtEmpty struct {
		Body struct {
			F float64 `validate:"gt=1,lt=1"`
		}
	}
	TagGtOnString struct {
		Body struct {
			S string `validate:"gt=1"`
		}
	}
	TagNaN struct {
		Body struct {
			F float64 `validate:"lt=NaN"`
		}
	}
	TagInf struct {
		Body struct {
			F float64 `validate:"max=+Inf"`
		}
	}
	TagFloatBackwards struct {
		Body struct {
			F float64 `validate:"min=5,max=1.5"`
		}
	}
	TagWideFloat32 struct {
		Body struct {
			F float32 `validate:"max=1e39"`
		}
	}
	TagMulZero struct {
		Body struct {
			N int `validate:"multipleof=0"`
		}
	}
	TagMulOne struct {
		Body struct {
			N int `validate:"multipleof=1"`
		}
	}
	TagMulNeg struct {
		Body struct {
			F float64 `validate:"multipleof=-0.5"`
		}
	}
	TagMulOnString struct {
		Body struct {
			S string `validate:"multipleof=2"`
		}
	}
	TagMulOnBool struct {
		Body struct {
			B bool `validate:"multipleof=2"`
		}
	}
	TagMulNoneIn struct {
		Body struct {
			N int `validate:"min=1,max=4,multipleof=5"`
		}
	}
	TagMulFloatNoneIn struct {
		Body struct {
			F float64 `validate:"min=0.1,max=0.4,multipleof=0.5"`
		}
	}
	TagUintNegative struct {
		Body struct {
			N uint16 `validate:"min=-1"`
		}
	}
	TagUintWide struct {
		Body struct {
			N uint8 `validate:"max=300"`
		}
	}
	TagUintHuge struct {
		Body struct {
			N uint64 `validate:"max=18446744073709551615"`
		}
	}
	TagUintZeroMin struct {
		Body struct {
			N uint `validate:"min=0"`
		}
	}
	TagNullVariant struct {
		Body struct{ Frame nullVariantUnion }
	}
	TagEmbeddedOmit struct {
		Body struct {
			omittedEmbed `json:",omitempty"`
		}
	}
	TagMulOnList struct {
		Body struct {
			L []int `validate:"multipleof=2"`
		}
	}
	TagUniqueOnMap struct {
		Body struct {
			M map[string]string `validate:"unique"`
		}
	}
	TagUniqueOnString struct {
		Body struct {
			S string `validate:"unique"`
		}
	}
	TagUniqueOfStructs struct {
		Body struct {
			L []struct{ A string } `validate:"unique"`
		}
	}
	TagUniqueOnBytes struct {
		Body struct {
			B []byte `validate:"unique"`
		}
	}
	TagUniqueOnInt struct {
		Body struct {
			N int `validate:"unique"`
		}
	}
	TagOneofEmpty struct {
		Kind string `query:"kind" validate:"oneof="`
	}
	TagOneofTwice struct {
		Kind string `query:"kind" validate:"oneof=a b a"`
	}
	TagOneofIntWord struct {
		Body struct {
			N int `validate:"oneof=1 two"`
		}
	}
	TagOneofAndMax struct {
		Body struct {
			S string `validate:"oneof=a b,max=3"`
		}
	}
	TagOneofFloat struct {
		Body struct {
			F float64 `validate:"oneof=1 2"`
		}
	}
	TagFormatOnInt struct {
		Body struct {
			N int `validate:"email"`
		}
	}
	TagFormatOnList struct {
		Body struct {
			L []string `validate:"email"`
		}
	}
	TagFormatAndOneof struct {
		Body struct {
			S string `validate:"uuid,oneof=a"`
		}
	}
	TagFormatOnText struct {
		Body struct {
			At bites.Date `validate:"hostname"`
		}
	}
	TagTwoFormats struct {
		Body struct {
			S string `validate:"email,url"`
		}
	}
	TagFormatOut struct {
		L []string `validate:"email"`
	}
	TagDiveOnString struct {
		Body struct {
			S string `validate:"dive,max=3"`
		}
	}
	TagDiveEmpty struct {
		Body struct {
			L []string `validate:"max=3,dive"`
		}
	}
	TagReadOnlyQuery struct {
		ID string `query:"id" validate:"readonly"`
	}
	TagReadOnlyDive struct {
		Body struct {
			L []string `validate:"dive,readonly"`
		}
	}
	TagPatternEmpty struct {
		Body struct {
			S string `pattern:""`
		}
	}
	TagPatternBroken struct {
		Body struct {
			S string `pattern:"(ab"`
		}
	}
	TagPatternDot struct {
		Body struct {
			S string `pattern:"^.+$"`
		}
	}
	TagPatternSpace struct {
		Body struct {
			S string `pattern:"^\\s*$"`
		}
	}
	TagPatternNamed struct {
		Body struct {
			S string `pattern:"(?P<year>\\d{4})"`
		}
	}
	TagPatternFlag struct {
		Body struct {
			S string `pattern:"(?i)abc"`
		}
	}
	TagPatternTextAnchor struct {
		Body struct {
			S string `pattern:"\\Aabc\\z"`
		}
	}
	TagPatternPosix struct {
		Body struct {
			S string `pattern:"^[[:alpha:]]+$"`
		}
	}
	TagPatternScript struct {
		Body struct {
			S string `pattern:"^\\pL+$"`
		}
	}
	TagPatternBrace struct {
		Body struct {
			S string `pattern:"a{"`
		}
	}
	TagPatternClassRange struct {
		Body struct {
			S string `pattern:"[\\d-x]"`
		}
	}
	TagPatternAnchorRepeat struct {
		Body struct {
			S string `pattern:"^*a"`
		}
	}
	TagPatternOnInt struct {
		Body struct {
			N int32 `pattern:"^a$"`
		}
	}
	TagPatternAndOneof struct {
		Body struct {
			S string `validate:"oneof=a" pattern:"^a$"`
		}
	}
	TagPatternOnText struct {
		Body struct {
			At bites.Date `pattern:"^a$"`
		}
	}
	TagExampleBody struct {
		Body struct {
			H string `validate:"min=3,max=12" example:"ab"`
		}
	}
	TagExampleQuery struct {
		H string `query:"h" validate:"min=3,max=12" example:"ab"`
	}
	TagExampleNotJSON struct {
		Body struct {
			N int `example:"seven"`
		}
	}
	TagExampleQueryInt struct {
		N int `query:"n" example:"seven"`
	}
)

// Types that still declare a rule method that is no longer read: each is refused, naming the tag
// that states the same rule.
type (
	oldLength        string
	oldRange         int
	oldFloatRange    float64
	oldItems         []string
	oldMembers       map[string]string
	oldMultipleOf    int
	oldExclusive     float64
	oldUnique        []string
	oldPattern       string
	oldFormat        string
	oldOwnFormat     string
	oldValues        string
	oldEmptyValues   string
	oldCheck         string
	oldPtrCheck      string
	oldExample       string
	oldPanicky       string
	oldStruct        struct{ City string }
	checkReturnsBool string
	exampleOfString  string
)

func (oldLength) Length() (int, int)            { return 3, 40 }
func (oldRange) Range() (int64, int64)          { return 1, 99 }
func (oldFloatRange) Range() (float64, float64) { return 0, 1.5 }
func (oldItems) Items() (int, int)              { return 1, 5 }
func (oldMembers) Members() (int, int)          { return 1, 2 }
func (oldMultipleOf) MultipleOf() int64         { return 5 }
func (oldExclusive) ExclusiveMin() float64      { return 0 }
func (oldUnique) Unique() bool                  { return true }
func (oldPattern) Pattern() string              { return `^[a-z]+\d$` }
func (oldFormat) Format() string                { return "email" }
func (oldOwnFormat) Format() string             { return "port" }
func (oldValues) Values() []oldValues           { return []oldValues{"asc", "desc"} }
func (oldEmptyValues) Values() []oldEmptyValues { return nil }
func (oldCheck) Check() error                   { return nil }
func (*oldPtrCheck) Check() error               { return nil }
func (oldExample) Example() oldExample          { return "ayu_k" }
func (oldPanicky) Example() oldPanicky          { panic("no example today") }
func (oldStruct) Example() oldStruct            { return oldStruct{City: "Bandung"} }
func (checkReturnsBool) Check() bool            { return true }
func (exampleOfString) Example() string         { return "x" }

type (
	OldLengthIn struct {
		Slug oldLength `query:"slug"`
	}
	OldRangeIn      struct{ Body struct{ N oldRange } }
	OldFloatRangeIn struct{ Body struct{ F oldFloatRange } }
	OldItemsIn      struct{ Body struct{ L oldItems } }
	OldItemsQueryIn struct {
		L oldItems `query:"l"`
	}
	OldMembersIn    struct{ Body struct{ M oldMembers } }
	OldMultipleOfIn struct{ Body struct{ N oldMultipleOf } }
	OldExclusiveIn  struct{ Body struct{ F oldExclusive } }
	OldUniqueIn     struct{ Body struct{ L oldUnique } }
	OldPatternIn    struct{ Body struct{ S oldPattern } }
	OldFormatIn     struct{ Body struct{ S oldFormat } }
	OldOwnFormatIn  struct{ Body struct{ S oldOwnFormat } }
	OldValuesIn     struct {
		Sort oldValues `query:"sort"`
	}
	OldEmptyValuesIn struct {
		Kind oldEmptyValues `query:"kind"`
	}
	OldCheckIn    struct{ Body struct{ S oldCheck } }
	OldPtrCheckIn struct{ Body struct{ S oldPtrCheck } }
	OldExampleIn  struct {
		H oldExample `query:"h"`
	}
	OldPanickyIn    struct{ Body struct{ H oldPanicky } }
	OldStructIn     struct{ Body struct{ A oldStruct } }
	OldListElemIn   struct{ Body struct{ L []oldLength } }
	OldResponse     struct{ S oldFormat }
	DomainMethodsIn struct {
		Body struct {
			S checkReturnsBool
			E exampleOfString
		}
	}
)

type (
	typoBody    struct{ Name string }
	typoOut     struct{ Total int }
	TypoBodyIn  struct{ Body typoBody }
	TypoQueryIn struct{ typoQuery }
	typoQuery   struct {
		Page int `query:"page"`
	}
)

func (typoBody) Descriptions() map[string]string  { return map[string]string{"Nmae": "x", "Name": "ok"} }
func (typoOut) Descriptions() map[string]string   { return map[string]string{"Totl": "x"} }
func (typoQuery) Descriptions() map[string]string { return map[string]string{"Pag": "x"} }

type EmbeddedTypoIn struct{ typoQuery }

type (
	AnonKeyTypoIn struct {
		Body struct{ Title string }
	}
	AnonDeprecatedTypoIn struct {
		Body struct{ Title string }
	}
	AnonInnerTypoIn struct {
		Body struct{ Inner struct{ N int } }
	}
	AnonNamedBodyIn struct{ Body typoNamedBody }
	AnonNoSectionIn struct {
		Body struct{ Title string }
	}
	AnonOtherHeadIn struct {
		Page int `query:"page"`
		Body struct{ Title string }
	}
	AnonFormTypoIn struct {
		Form struct{ Title string }
	}
	typoNamedBody struct{ Title string }
)

func (AnonKeyTypoIn) Descriptions() map[string]string { return map[string]string{"Body.Titel": "x"} }
func (AnonDeprecatedTypoIn) DeprecatedFields() []string {
	return []string{"Body.Titel"}
}
func (AnonInnerTypoIn) Descriptions() map[string]string {
	return map[string]string{"Body.Inner.M": "x"}
}
func (AnonNamedBodyIn) Descriptions() map[string]string { return map[string]string{"Body.Title": "x"} }
func (AnonNoSectionIn) Descriptions() map[string]string { return map[string]string{"Title": "x"} }
func (AnonOtherHeadIn) Descriptions() map[string]string { return map[string]string{"Query.Page": "x"} }
func (AnonFormTypoIn) Descriptions() map[string]string  { return map[string]string{"Form.Titel": "x"} }

func typoOutOut(context.Context, Empty) (typoOut, error) { return typoOut{}, nil }

func TestEveryMistakeInARuleTagIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_rules_test.go", []refusal{
		{"a word that is not a rule, one edit from one", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagTypo]) },
			"GET /x: TagTypo.Slug: validate:\"mx=40\": mx is not a rule: did you mean max? (the rules: min, max, len, gt, lt, multipleof, oneof, unique, dive, readonly, email, url, uri, uuid, hostname, ipv4, ipv6, ip, date, datetime, accept, maxsize, width, height)", false},
		{"a word that is not a rule and near none", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagSlugish]) },
			"POST /x: TagSlugish.Body.Name: validate:\"slugish\": slugish is not a rule (the rules: min, max, len, gt, lt, multipleof, oneof, unique, dive, readonly, email, url, uri, uuid, hostname, ipv4, ipv6, ip, date, datetime, accept, maxsize, width, height)", false},
		{"gte, which bites writes min", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagGte]) },
			"GET /x: TagGte.Page: validate:\"gte=1\": gte is not a rule bites reads: bites bounds are inclusive and have one word each: write min=1", false},
		{"lte, which bites writes max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagLte]) },
			"POST /x: TagLte.Body.Qty: validate:\"lte=99\": lte is not a rule bites reads: bites bounds are inclusive and have one word each: write max=99", false},
		{"required, which a plain field already is", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagRequired]) },
			"POST /x: TagRequired.Body.Name: validate:\"required,max=40\": required is not a rule bites reads: a plain field must be present and an Opt[T] may be absent, so drop required, and write min=1 to refuse an empty string or list", false},
		{"omitempty, which an Opt states", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagOmitempty]) },
			"GET /x: TagOmitempty.Sort: validate:\"omitempty,oneof=asc desc\": omitempty is not a rule bites reads: a plain field is required, an Opt[T] may be absent: drop omitempty and make the field an Opt[T] if it may be left out", false},
		{"a rule across fields", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagCrossField]) },
			"POST /x: TagCrossField.Body.Password: validate:\"eqfield=Confirm\": eqfield is a rule across fields, which a tag does not state: check it in the Input's Validate", false},
		{"keys, which a map's key type states", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagKeys]) },
			"GET /x: TagKeys.Filter: validate:\"dive,keys,oneof=a b,endkeys\": keys is not a rule bites reads: the keys of a map are its key type's to check: give the map a key type that decodes itself, or check the keys in the Input's Validate", false},
		{"a rule written twice", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagTwice]) },
			"POST /x: TagTwice.Body.Name: validate:\"max=4,max=5\": max is written twice: state each rule once", false},
		{"a rule that takes an argument written without one", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagNoArg]) },
			"POST /x: TagNoArg.Body.Name: validate:\"max\": max takes an argument: write max=10", false},
		{"a rule that takes no argument written with one", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagArg]) },
			"POST /x: TagArg.Body.Tags: validate:\"unique=true\": unique takes no argument: write unique alone", false},
		{"an empty validate tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagEmpty]) },
			"POST /x: TagEmpty.Body.Name: validate:\"\": an empty tag states no rule: remove it", false},
		{"two commas with no rule between", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagComma]) },
			"POST /x: TagComma.Body.Name: validate:\"min=1,,max=4\": an empty rule between two commas: remove the extra comma", false},
		{"a min above the max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMinAboveMax]) },
			"POST /x: TagMinAboveMax.Body.Name: validate:\"min=5,max=2\": min=5 is above max=2, so no value could be valid", false},
		{"a min above the max, in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagMinAboveMaxQuery]) },
			"GET /x: TagMinAboveMaxQuery.Name: validate:\"min=5,max=2\": min=5 is above max=2, so no value could be valid", false},
		{"a max of zero", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMaxZero]) },
			"POST /x: TagMaxZero.Body.Name: validate:\"max=0\": max=0 allows only an empty value: the most must be at least 1", false},
		{"len beside min", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagLenAndMin]) },
			"POST /x: TagLenAndMin.Body.Code: validate:\"len=4,min=1\": len states the exact count of characters, so min and max beside it say nothing more: drop them", false},
		{"a length that is not a number", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagLengthText]) },
			"POST /x: TagLengthText.Body.Name: validate:\"max=ten\": max=ten is not a count of characters: write a whole number of 0 or more, as max=10", false},
		{"a negative length", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagLengthNeg]) },
			"POST /x: TagLengthNeg.Body.Name: validate:\"min=-1\": min=-1 is not a count of characters: write a whole number of 0 or more, as min=10", false},
		{"min on a bool", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMinOnBool]) },
			"POST /x: TagMinOnBool.Body.On: validate:\"min=1\": min does not fit bool, a bool: min bounds a string's length, a number, or a list's or a map's count: drop it", false},
		{"a count on a list whose min is above its max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagItemsBackwards]) },
			"POST /x: TagItemsBackwards.Body.Tags: validate:\"min=4,max=2\": min=4 is above max=2, so no value could be valid", false},
		{"a count on a list whose max is zero", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagItemsZero]) },
			"POST /x: TagItemsZero.Body.Tags: validate:\"max=0\": max=0 allows only an empty value: the most must be at least 1", false},
		{"a count on a list, in Query, whose min is above its max", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagItemsBackwardsQuery]) },
			"GET /x: TagItemsBackwardsQuery.Tags: validate:\"min=4,max=2\": min=4 is above max=2, so no value could be valid", false},
		{"a count on a map whose min is above its max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMembersBackwards]) },
			"POST /x: TagMembersBackwards.Body.Meta: validate:\"min=3,max=1\": min=3 is above max=1, so no value could be valid", false},
		{"a min on a byte slice", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMinOnBytes]) },
			"POST /x: TagMinOnBytes.Body.Blob: validate:\"min=1\": min does not fit []uint8, bytes: its text is its own to check, in its UnmarshalText or UnmarshalJSON", false},
		{"a min on a struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMinOnStruct]) },
			"POST /x: TagMinOnStruct.Body.Addr: validate:\"min=1\": min does not fit struct { City string }, a struct: min bounds a string's length, a number, or a list's or a map's count: drop it", false},
		{"a rule on a type that decodes itself", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagOnText]) },
			"POST /x: TagOnText.Body.At: validate:\"min=1\": min does not fit bites.Date, a date: its text is its own to check, in its UnmarshalText or UnmarshalJSON", false},
		{"an integer bound outside the field's type", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagNarrowInt]) },
			"POST /x: TagNarrowInt.Body.N: validate:\"max=300\": max=300 is beyond what int8 can hold (-128 to 127)", false},
		{"an integer min above its max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagIntBackwards]) },
			"POST /x: TagIntBackwards.Body.N: validate:\"min=9,max=1\": min=9 is above max=1, so no value could be valid", false},
		{"a fractional bound on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagIntFraction]) },
			"POST /x: TagIntFraction.Body.N: validate:\"min=0.5\": min=0.5 is not an integer: write a whole number, as min=10", false},
		{"gt on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagGtOnInt]) },
			"POST /x: TagGtOnInt.Body.N: validate:\"gt=0\": gt is an exclusive bound, and an integer's bound is stated once, both included: write min=1", false},
		{"gt beside min", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagGtAndMin]) },
			"POST /x: TagGtAndMin.Body.F: validate:\"gt=0,min=1\": min and gt both bound the least value, and a side is stated once: keep min for an inclusive bound or gt for an exclusive one", false},
		{"lt beside max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagLtAndMax]) },
			"POST /x: TagLtAndMax.Body.F: validate:\"lt=1,max=1\": max and lt both bound the greatest value, and a side is stated once: keep max for an inclusive bound or lt for an exclusive one", false},
		{"gt and lt that leave no value", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagGtLtEmpty]) },
			"POST /x: TagGtLtEmpty.Body.F: validate:\"gt=1,lt=1\": the least value 1 is not below the greatest 1, so no value could be valid", false},
		{"gt on a string", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagGtOnString]) },
			"POST /x: TagGtOnString.Body.S: validate:\"gt=1\": gt is an exclusive bound of a float, and string, a string: its length is min, max or len, in characters", false},
		{"a NaN bound", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagNaN]) },
			"POST /x: TagNaN.Body.F: validate:\"lt=NaN\": lt=NaN is not a finite number: write it in decimal, as lt=0.5", false},
		{"an infinite bound", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagInf]) },
			"POST /x: TagInf.Body.F: validate:\"max=+Inf\": max=+Inf is not a finite number: write it in decimal, as max=0.5", false},
		{"a float min above its max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagFloatBackwards]) },
			"POST /x: TagFloatBackwards.Body.F: validate:\"min=5,max=1.5\": the least value 5 is not below the greatest 1.5, so no value could be valid", false},
		{"a float32 bound outside float32", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagWideFloat32]) },
			"POST /x: TagWideFloat32.Body.F: validate:\"max=1e39\": max=1e39 is beyond what float32 can hold: give a number inside the type's range, or drop it", false},
		{"multipleof=0 on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulZero]) },
			"POST /x: TagMulZero.Body.N: validate:\"multipleof=0\": multipleof=0 is not a step: a step is at least 2", false},
		{"multipleof=1 on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulOne]) },
			"POST /x: TagMulOne.Body.N: validate:\"multipleof=1\": multipleof=1 bounds nothing, since every integer is a multiple of 1: drop it", false},
		{"a negative multipleof on a float", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulNeg]) },
			"POST /x: TagMulNeg.Body.F: validate:\"multipleof=-0.5\": multipleof=-0.5 is not a step: a step is greater than 0", false},
		{"multipleof on a string", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulOnString]) },
			"POST /x: TagMulOnString.Body.S: validate:\"multipleof=2\": multipleof does not fit string, a string: multipleof is the step of a number: drop it", false},
		{"multipleof on a bool", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulOnBool]) },
			"POST /x: TagMulOnBool.Body.B: validate:\"multipleof=2\": multipleof does not fit bool, a bool: multipleof is the step of a number: drop it", false},
		{"an integer multipleof with bounds that hold no multiple", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulNoneIn]) },
			"POST /x: TagMulNoneIn.Body.N: validate:\"min=1,max=4,multipleof=5\": no integer between 1 and 4 is a multiple of 5, so no value could be valid", false},
		{"a float multipleof with bounds that hold no multiple", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulFloatNoneIn]) },
			"POST /x: TagMulFloatNoneIn.Body.F: validate:\"min=0.1,max=0.4,multipleof=0.5\": no number between 0.1 and 0.4 is a multiple of 0.5, so no value could be valid", false},
		{"a negative bound on an unsigned integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUintNegative]) },
			"POST /x: TagUintNegative.Body.N: validate:\"min=-1\": min=-1 is not a non-negative integer: write a whole number of 0 or more, as min=10", false},
		{"a bound beyond an unsigned type", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUintWide]) },
			"POST /x: TagUintWide.Body.N: validate:\"max=300\": max=300 is beyond what uint8 can hold (0 to 255)", false},
		{"a bound beyond what a rule can state", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUintHuge]) },
			"POST /x: TagUintHuge.Body.N: validate:\"max=18446744073709551615\": max=18446744073709551615 is above 9223372036854775807, the greatest number a rule can state: write one up to that, or check it in the Input's Validate", false},
		{"a lower bound of zero on an unsigned integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUintZeroMin]) },
			"POST /x: TagUintZeroMin.Body.N: validate:\"min=0\": min=0 is the least any value has, so it bounds nothing: drop it", false},
		{"a union variant that is a Null", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagNullVariant]) },
			"POST /x: nullVariantUnion.B: the variant bites.Null[struct { M int }] is an Opt or a Null, but a variant is a struct of fields the union writes with its discriminator, and a variant is absent by not being set: make it Opt[S] of a plain struct S", false},
		{"omitempty on an embedded struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagEmbeddedOmit]) },
			"POST /x: TagEmbeddedOmit.Body.omittedEmbed: json:\",omitempty\": an embedded struct is inlined, so it takes no omitempty or omitzero: drop them and tag the fields of omittedEmbed, or give the embedded struct a name", false},
		{"multipleof on a list", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulOnList]) },
			"POST /x: TagMulOnList.Body.L: validate:\"multipleof=2\": multipleof is about one value, and []int, a list: write it after dive to apply it to each element (validate:\"dive,multipleof=2\")", false},
		{"unique on a map", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueOnMap]) },
			"POST /x: TagUniqueOnMap.Body.M: validate:\"unique\": unique says a list holds no item twice, and map[string]string, a map, whose keys are distinct already", false},
		{"unique on a string", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueOnString]) },
			"POST /x: TagUniqueOnString.Body.S: validate:\"unique\": unique does not fit string, a string: unique says a list holds no item twice: drop it", false},
		{"unique on a list of structs", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueOfStructs]) },
			"POST /x: TagUniqueOfStructs.Body.L: validate:\"unique\": unique cannot be checked on []struct { A string }, a list: its item type struct { A string } is a struct, and only a string, boolean, number, UUID or ULID has an equality a client can be told: state which part of the item must not repeat in the Input's Validate", false},
		{"unique on a byte slice", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueOnBytes]) },
			"POST /x: TagUniqueOnBytes.Body.B: validate:\"unique\": unique does not fit []uint8, bytes: its text is its own to check, in its UnmarshalText or UnmarshalJSON", false},
		{"unique on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueOnInt]) },
			"POST /x: TagUniqueOnInt.Body.N: validate:\"unique\": unique does not fit int, an integer: unique says a list holds no item twice: drop it", false},
		{"a oneof that lists nothing", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagOneofEmpty]) },
			"GET /x: TagOneofEmpty.Kind: validate:\"oneof=\": oneof takes an argument: write oneof=a b c", false},
		{"a oneof that lists a value twice", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagOneofTwice]) },
			"GET /x: TagOneofTwice.Kind: validate:\"oneof=a b a\": oneof lists a twice: list each value once", false},
		{"a oneof on an integer that lists a word", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagOneofIntWord]) },
			"POST /x: TagOneofIntWord.Body.N: validate:\"oneof=1 two\": oneof lists two, which is not an integer int can hold", false},
		{"a oneof beside a length", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagOneofAndMax]) },
			"POST /x: TagOneofAndMax.Body.S: validate:\"oneof=a b,max=3\": oneof lists every value a Body member accepts, so a length or a format beside it says nothing more: drop them", false},
		{"a oneof on a float", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagOneofFloat]) },
			"POST /x: TagOneofFloat.Body.F: validate:\"oneof=1 2\": oneof lists the values of a string or an integer, and float64, a float: bound it with min and max", false},
		{"a format on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagFormatOnInt]) },
			"POST /x: TagFormatOnInt.Body.N: validate:\"email\": email does not fit int, an integer: email is the format of a string: drop it, or make the field a string", false},
		{"a format on a list, without dive", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagFormatOnList]) },
			"POST /x: TagFormatOnList.Body.L: validate:\"email\": email is about one value, and []string, a list: write it after dive to apply it to each element (validate:\"dive,email\")", false},
		{"a format beside oneof", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagFormatAndOneof]) },
			"POST /x: TagFormatAndOneof.Body.S: validate:\"uuid,oneof=a\": oneof lists every value a Body member accepts, so a length or a format beside it says nothing more: drop them", false},
		{"a format on a type that decodes itself", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagFormatOnText]) },
			"POST /x: TagFormatOnText.Body.At: validate:\"hostname\": hostname does not fit bites.Date, a date: its text is its own to check, in its UnmarshalText or UnmarshalJSON", false},
		{"two formats", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagTwoFormats]) },
			"POST /x: TagTwoFormats.Body.S: validate:\"email,url\": email and url are two formats, and a value has one: keep one", false},
		{"a format in a response", func(a *bites.App) { here(); a.Public().Get("/x", outOf[TagFormatOut]) },
			"GET /x: the output type cannot be written as JSON: TagFormatOut.L: validate:\"email\": email is about one value, and []string, a list: write it after dive to apply it to each element (validate:\"dive,email\")", false},
		{"dive on a string", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagDiveOnString]) },
			"POST /x: TagDiveOnString.Body.S: validate:\"dive,max=3\": dive applies the rules after it to each element of a list or each value of a map, and string, a string is neither", false},
		{"dive followed by no rule", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagDiveEmpty]) },
			"POST /x: TagDiveEmpty.Body.L: validate:\"max=3,dive\": dive is followed by no rule: write the rules of each element after it, or drop dive", false},
		{"readonly in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagReadOnlyQuery]) },
			"GET /x: TagReadOnlyQuery.ID: validate:\"readonly\": readonly marks a Body member only the server sends, and a query field is always read from the request: drop readonly", false},
		{"readonly after dive", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagReadOnlyDive]) },
			"POST /x: TagReadOnlyDive.Body.L: validate:\"dive,readonly\": readonly is about the member, not each of its elements: write it before dive", false},
		{"an empty pattern", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternEmpty]) },
			"POST /x: TagPatternEmpty.Body.S: pattern:\"\": an empty pattern matches every value: remove the tag or write a pattern", false},
		{"a pattern that does not compile", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternBroken]) },
			"POST /x: TagPatternBroken.Body.S: pattern:\"(ab\": does not compile: error parsing regexp: missing closing ): `(ab`", false},
		{"a pattern that uses the dot", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternDot]) },
			"POST /x: TagPatternDot.Body.S: pattern:\"^.+$\": uses ., which RE2 reads as any character but \\n and ECMA-262 as any but \\n, \\r, U+2028 and U+2029: write the class, as [^\\n\\r]", false},
		{"a pattern that uses \\\\s", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternSpace]) },
			"POST /x: TagPatternSpace.Body.S: pattern:\"^\\\\s*$\": uses \\s, which RE2 reads as [\\t\\n\\f\\r ] and ECMA-262 as that and \\v, U+00A0, U+FEFF and the Unicode spaces: write the class, as [ \\t\\n\\r\\f]", false},
		{"a pattern with a (?P<name>) group", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternNamed]) },
			"POST /x: TagPatternNamed.Body.S: pattern:\"(?P<year>\\\\d{4})\": uses a (?P<name>...) group, which ECMA-262 does not have: write (?<name>...) or (...)", false},
		{"a pattern with an inline flag", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternFlag]) },
			"POST /x: TagPatternFlag.Body.S: pattern:\"(?i)abc\": uses a flag or lookaround group (?i, which ECMA-262 does not read as RE2 does: only (?:...) and (?<name>...) are allowed", false},
		{"a pattern with \\\\A and \\\\z", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternTextAnchor]) },
			"POST /x: TagPatternTextAnchor.Body.S: pattern:\"\\\\Aabc\\\\z\": uses the escape \\A, which RE2 and ECMA-262 (with the u flag) do not read alike: only \\d \\D \\w \\W \\b \\B \\t \\n \\r \\f \\v \\xHH, \\p{X} and a backslash before ^$\\.*+?()[]{}|/ are allowed", false},
		{"a pattern with a POSIX class", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternPosix]) },
			"POST /x: TagPatternPosix.Body.S: pattern:\"^[[:alpha:]]+$\": uses a POSIX class like [[:alpha:]], which ECMA-262 does not have: write the range, as a-zA-Z", false},
		{"a pattern with \\\\p without braces", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternScript]) },
			"POST /x: TagPatternScript.Body.S: pattern:\"^\\\\pL+$\": uses \\p other than \\p{L} with a general category name: ECMA-262 has no one-letter \\pL and reads scripts as \\p{Script=Greek}", false},
		{"a pattern with a { that is not a repeat count", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternBrace]) },
			"POST /x: TagPatternBrace.Body.S: pattern:\"a{\": has a { that does not begin a repeat count, which ECMA-262 refuses: write \\{", false},
		{"a pattern with a class escape as a range start", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternClassRange]) },
			"POST /x: TagPatternClassRange.Body.S: pattern:\"[\\\\d-x]\": uses a range with \\d, \\D, \\w or \\W as its start, which ECMA-262 refuses", false},
		{"a pattern that repeats an anchor", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternAnchorRepeat]) },
			"POST /x: TagPatternAnchorRepeat.Body.S: pattern:\"^*a\": repeats an anchor, which ECMA-262 refuses", false},
		{"a pattern on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternOnInt]) },
			"POST /x: TagPatternOnInt.Body.N: pattern:\"^a$\": a pattern is checked on a string, and the field is int32, an integer", false},
		{"a pattern beside oneof", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternAndOneof]) },
			"POST /x: TagPatternAndOneof.Body.S: pattern:\"^a$\": the field is a oneof, which lists every value it accepts: drop the pattern", false},
		{"a pattern on a type that decodes itself", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternOnText]) },
			"POST /x: TagPatternOnText.Body.At: pattern:\"^a$\": a pattern is checked on a string, and the field is bites.Date, a date", false},
		{"an example its own rules refuse, in a Body", func(a *bites.App) { here(); a.Public().Post("/x", docEcho[TagExampleBody, bites.NoContent]) },
			"POST /x: the API description cannot describe the Body: TagExampleBody.Body.H: example:\"ab\" is refused by the field's own type or rules: must be between 3 and 12 characters: change the example so the field accepts it", false},
		{"an example its own rules refuse, in a Query", func(a *bites.App) { here(); a.Public().Get("/x", docEcho[TagExampleQuery, bites.NoContent]) },
			"GET /x: TagExampleQuery.H has example:\"ab\", which its own type or rules refuse: must be between 3 and 12 characters", false},
		{"an example of a number that is not JSON", func(a *bites.App) { here(); a.Public().Post("/x", docEcho[TagExampleNotJSON, bites.NoContent]) },
			"POST /x: the API description cannot describe the Body: TagExampleNotJSON.Body.N: example:\"seven\" is not JSON, and a Body member that is not a string has its example written as JSON (a number, true, an object or a list)", false},
		{"an example of an integer in a Query that is not one", func(a *bites.App) { here(); a.Public().Get("/x", docEcho[TagExampleQueryInt, bites.NoContent]) },
			"GET /x: TagExampleQueryInt.N has example:\"seven\", which its own type or rules refuse: expected an integer", false},
	})
}

func TestATypeThatStillDeclaresARuleMethodIsRefusedNamingTheTagToWrite(t *testing.T) {
	runRefusals(t, "refusal_rules_test.go", []refusal{
		{"a Length method", func(a *bites.App) { here(); a.Public().Get("/x", ok[OldLengthIn]) },
			"GET /x: OldLengthIn.Slug: bites_test.oldLength has a Length method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"min=3,max=40\" on each field of type bites_test.oldLength", false},
		{"a Length method on the element of a list", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldListElemIn]) },
			"POST /x: OldListElemIn.Body.L[]: bites_test.oldLength has a Length method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"min=3,max=40\" on each field of type bites_test.oldLength", false},
		{"a Range method on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldRangeIn]) },
			"POST /x: OldRangeIn.Body.N: bites_test.oldRange has a Range method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"min=1,max=99\" on each field of type bites_test.oldRange", false},
		{"a Range method on a float", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldFloatRangeIn]) },
			"POST /x: OldFloatRangeIn.Body.F: bites_test.oldFloatRange has a Range method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"min=0,max=1.5\" on each field of type bites_test.oldFloatRange", false},
		{"an Items method", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldItemsIn]) },
			"POST /x: OldItemsIn.Body.L: bites_test.oldItems has an Items method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"min=1,max=5\" on each field of type bites_test.oldItems", false},
		{"an Items method, in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[OldItemsQueryIn]) },
			"GET /x: OldItemsQueryIn.L: bites_test.oldItems has an Items method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"min=1,max=5\" on each field of type bites_test.oldItems", false},
		{"a Members method", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldMembersIn]) },
			"POST /x: OldMembersIn.Body.M: bites_test.oldMembers has a Members method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"min=1,max=2\" on each field of type bites_test.oldMembers", false},
		{"a MultipleOf method", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldMultipleOfIn]) },
			"POST /x: OldMultipleOfIn.Body.N: bites_test.oldMultipleOf has a MultipleOf method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"multipleof=5\" on each field of type bites_test.oldMultipleOf", false},
		{"an ExclusiveMin method", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldExclusiveIn]) },
			"POST /x: OldExclusiveIn.Body.F: bites_test.oldExclusive has an ExclusiveMin method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"gt=0\" on each field of type bites_test.oldExclusive", false},
		{"a Unique method", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldUniqueIn]) },
			"POST /x: OldUniqueIn.Body.L: bites_test.oldUnique has a Unique method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"unique\" on each field of type bites_test.oldUnique", false},
		{"a Pattern method", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldPatternIn]) },
			"POST /x: OldPatternIn.Body.S: bites_test.oldPattern has a Pattern method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write pattern:\"^[a-z]+\\\\d$\" on each field of type bites_test.oldPattern (the tag is a quoted Go string, so a backslash is written twice)", false},
		{"a Format method naming a checked format", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldFormatIn]) },
			"POST /x: OldFormatIn.Body.S: bites_test.oldFormat has a Format method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"email\" on each field of type bites_test.oldFormat", false},
		{"a Format method naming a format the framework does not check", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldOwnFormatIn]) },
			"POST /x: OldOwnFormatIn.Body.S: bites_test.oldOwnFormat has a Format method, which is no longer read: a format the framework checks is a validate word (email, url, uri, uuid, hostname, ipv4, ipv6, ip, date, datetime), and \"port\" is not one, so remove the method", false},
		{"a Values method", func(a *bites.App) { here(); a.Public().Get("/x", ok[OldValuesIn]) },
			"GET /x: OldValuesIn.Sort: bites_test.oldValues has a Values method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"oneof=asc desc\" on each field of type bites_test.oldValues", false},
		{"a Values method that lists nothing", func(a *bites.App) { here(); a.Public().Get("/x", ok[OldEmptyValuesIn]) },
			"GET /x: OldEmptyValuesIn.Kind: bites_test.oldEmptyValues has a Values method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"oneof=a b c\" on each field of type bites_test.oldEmptyValues", false},
		{"a Check method", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldCheckIn]) },
			"POST /x: OldCheckIn.Body.S: bites_test.oldCheck has a Check method, which is no longer read: state the rule as a tag of the field (validate:\"email\", pattern:\"...\"), parse and check the value in the type's UnmarshalText, or check it in the Input's Validate", false},
		{"a Check method on the pointer receiver", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldPtrCheckIn]) },
			"POST /x: OldPtrCheckIn.Body.S: bites_test.oldPtrCheck has a Check method, which is no longer read: state the rule as a tag of the field (validate:\"email\", pattern:\"...\"), parse and check the value in the type's UnmarshalText, or check it in the Input's Validate", false},
		{"an Example method", func(a *bites.App) { here(); a.Public().Get("/x", ok[OldExampleIn]) },
			"GET /x: OldExampleIn.H: bites_test.oldExample has an Example method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write example:\"ayu_k\" on each field of type bites_test.oldExample", false},
		{"an Example method that panics", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldPanickyIn]) },
			"POST /x: OldPanickyIn.Body.H: bites_test.oldPanicky has an Example method, which is no longer read: give each field an example tag (example:\"ada@example.com\"), which the API document states beside the field", false},
		{"an Example method on a struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[OldStructIn]) },
			"POST /x: OldStructIn.Body.A: bites_test.oldStruct has an Example method, which is no longer read: give each field an example tag (example:\"ada@example.com\"), which the API document states beside the field", false},
		{"a rule method on a type in a response", func(a *bites.App) { here(); a.Public().Get("/x", outOf[OldResponse]) },
			"GET /x: the output type cannot be written as JSON: OldResponse.S: bites_test.oldFormat has a Format method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write validate:\"email\" on each field of type bites_test.oldFormat", false},
	})
}

func TestAMethodNamedLikeARuleWithAnotherSignatureIsTheDomainsOwnAndIsAccepted(t *testing.T) {
	a := bites.New()

	a.Public().Post("/x", ok[DomainMethodsIn])
}

func TestEveryMistakeInADescriptionOrADeprecationIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_rules_test.go", []refusal{
		{"DeprecatedFields naming a field a Body does not have", func(a *bites.App) {
			here()
			a.Public().Post("/x", docEcho[struct{ Body exStaleDeprecation }, bites.NoContent])
		},
			"POST /x: the API description cannot describe the Body: exStaleDeprecation.DeprecatedFields names Nmae, which is not a field of exStaleDeprecation on the wire (its fields: Name)", false},
		{"DeprecatedFields naming a field a Query does not have", func(a *bites.App) { here(); a.Public().Get("/x", docEcho[struct{ exStaleSection }, bites.NoContent]) },
			"GET /x: exStaleSection.DeprecatedFields names Nmae, which is not a field of exStaleSection (its fields: Name)", false},
		{"a body field description that names no field", func(a *bites.App) { here(); a.Public().Post("/x", ok[TypoBodyIn]) },
			"POST /x: the API description cannot describe the Body: typoBody.Descriptions names Nmae, which is not a field of typoBody on the wire (its fields: Name)", false},
		{"a dotted description that names no field of the anonymous Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonKeyTypoIn]) },
			"POST /x: AnonKeyTypoIn.Descriptions names Body.Titel, which is not a field of the anonymous Body struct on the wire (its fields: Body.Title)", false},
		{"a dotted deprecation that names no field of the anonymous Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonDeprecatedTypoIn]) },
			"POST /x: AnonDeprecatedTypoIn.DeprecatedFields names Body.Titel, which is not a field of the anonymous Body struct on the wire (its fields: Body.Title)", false},
		{"a dotted description that names no field of an inner anonymous struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonInnerTypoIn]) },
			"POST /x: AnonInnerTypoIn.Descriptions names Body.Inner.M, which is not a field of the anonymous Body struct on the wire (its fields: Body.Inner, Body.Inner.N)", false},
		{"a dotted description that names no field of the anonymous Form", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonFormTypoIn]) },
			"POST /x: AnonFormTypoIn.Descriptions names Form.Titel, which is not a field of the anonymous Form struct on the wire (its fields: Form.Title)", false},
		{"a dotted description for a Body of a named type", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonNamedBodyIn]) },
			"POST /x: AnonNamedBodyIn.Descriptions names Body.Title, but the Body of AnonNamedBodyIn is typoNamedBody, which is not an anonymous struct: a named type describes its own fields (write the comment on the field of typoNamedBody), and Body has no fields of its own", false},
		{"a description of an Input with no text section that names no field of it", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonNoSectionIn]) },
			"POST /x: AnonNoSectionIn.Descriptions names Title, which is not a field of AnonNoSectionIn (its fields: Body)", false},
		{"a dotted description that does not start with Body or Form", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonOtherHeadIn]) },
			"POST /x: AnonOtherHeadIn.Descriptions names Query.Page, which is not a field of AnonOtherHeadIn (its fields: Page); a name with a dot is Body.<field> or Form.<field>, a field of an anonymous Body or Form struct", false},
		{"a response field description that names no field", func(a *bites.App) { here(); a.Public().Get("/x", typoOutOut) },
			"GET /x: the API description cannot describe the response typoOut: typoOut.Descriptions names Totl, which is not a field of typoOut on the wire (its fields: Total)", false},
		{"an embedded section whose Descriptions names a field it lacks", func(a *bites.App) { here(); a.Public().Get("/x", ok[EmbeddedTypoIn]) },
			"GET /x: typoQuery.Descriptions names Pag, which is not a field of typoQuery (its fields: Page)", false},
		{"a section field description that names no field", func(a *bites.App) { here(); a.Public().Get("/x", ok[TypoQueryIn]) },
			"GET /x: typoQuery.Descriptions names Pag, which is not a field of typoQuery (its fields: Page)", false},
	})
}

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
		opts bites.Options
		want string
	}{
		{"a method with another signature", func(a *bites.App) { a.Public().Get("/x", out[OutWrongSig]) }, bites.Options{},
			"GET /x: the output type cannot be written as JSON: OutWrongSig.N: bites_test.schemaWrongSig has a JSONSchema method that is not func() bites.JSONSchema, so it would never be read: change its signature to return the shape its own JSON methods write, or rename it"},
		{"a method on a type with no JSON method", func(a *bites.App) { a.Public().Get("/x", out[OutNoJSON]) }, bites.Options{},
			"GET /x: the output type cannot be written as JSON: OutNoJSON.N: bites_test.schemaNoJSON has a JSONSchema method but no JSON method of its own, so its JSON is written from its fields and the method would hide them: drop the method, or give the type MarshalJSON"},
		{"a method that states a schema that is not valid", func(a *bites.App) { a.Public().Get("/x", out[OutInvalid]) }, bites.Options{},
			`GET /x: the output type cannot be written as JSON: OutInvalid.N: the JSONSchema method of bites_test.schemaInvalid states a schema that is not valid: Open is set but there are no Properties: Open says an object with Properties has members beyond them; for an object whose members are not stated, give Type "object" alone`},
		{"a method and a JSONSchemaOf for the same type", func(a *bites.App) { a.Public().Get("/x", out[OutTwice]) },
			bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[schemaTwice](bites.JSONSchema{Type: "object"})}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				r := recover()
				got := fmt.Sprint(r)
				if c.want == "" {
					c.want = "JSONSchemaOf[schemaTwice]: it states its schema through a JSONSchema method, and a type is described one way: drop the method, or this registration"
				}
				if r == nil || !strings.HasPrefix(got, c.want) {
					t.Fatalf("recovered %q\nwant      %q", got, c.want)
				}
			}()
			app := bites.New(c.opts)
			c.reg(app)
			if err := app.Check(); err != nil {
				panic(err)
			}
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
				if want := "JSONSchemaOf[stamp]: " + c.want; !strings.HasPrefix(got, want) {
					t.Fatalf("recovered %q\nwant      %q", got, want)
				}
			}()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](c.s)}})
		})
	}
}

// The Inputs of the rows of ADR 0123: a named type whose fields carry different rules.
type (
	SameName      string
	SameNote      string
	SameRulesBody struct {
		Body struct {
			Name SameName `validate:"min=1,max=64"`
		}
	}
	SameRulesQuery struct {
		Name SameName `query:"name"`
	}
	SameRulesNote struct {
		Body struct {
			Note SameNote `validate:"max=200"`
		}
	}
	SameRulesPause struct {
		Body struct {
			Opt bites.Opt[struct {
				Note SameNote `validate:"max=100"`
			}]
		}
	}
)

func TestANamedTypeWhoseFieldsCarryDifferentRulesIsRefusedNamingEveryField(t *testing.T) {
	runRefusals(t, "refusal_rules_test.go", []refusal{
		{"a rule on one field of the type and none on another", func(a *bites.App) {
			a.Public().Post("/names", atFirst(ok[SameRulesBody]))
			a.Public().Get("/names", at(ok[SameRulesQuery]))
		}, "the fields of type bites_test.SameName carry different rules, so one accepts a value another refuses: put the same validate and pattern tags on each, or check the value in an UnmarshalText of bites_test.SameName and drop the tags; a field whose rules differ on purpose takes another type (plain string, or a type of its own)" +
			"\n\tPOST /names: SameRulesBody.Body.Name (body.name): validate:\"min=1,max=64\", registered at refusal_rules_test.go:%[2]d" +
			"\n\tGET /names: SameRulesQuery.Name (query.name): no rule, registered at refusal_rules_test.go:%[1]d", true},
		{"other numbers on a field in an inline struct inside an Opt", func(a *bites.App) {
			a.Public().Post("/notes", atFirst(ok[SameRulesNote]))
			a.Public().Post("/pause", at(ok[SameRulesPause]))
		}, "the fields of type bites_test.SameNote carry different rules, so one accepts a value another refuses: put the same validate and pattern tags on each, or check the value in an UnmarshalText of bites_test.SameNote and drop the tags; a field whose rules differ on purpose takes another type (plain string, or a type of its own)" +
			"\n\tPOST /notes: SameRulesNote.Body.Note (body.note): validate:\"max=200\", registered at refusal_rules_test.go:%[2]d" +
			"\n\tPOST /pause: SameRulesPause.Body.Opt.Note (body.opt.note): validate:\"max=100\", registered at refusal_rules_test.go:%[1]d", true},
	})
}
