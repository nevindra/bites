package jsoncodec

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"github.com/nevindra/bites/internal/wire"
)

type jCode string

type constrained struct {
	Name  wire.NonEmpty
	Code  jCode `validate:"min=1,max=3"`
	N     wire.PositiveInt
	Big   wire.PositiveInt64
	Maybe wire.Opt[wire.NonEmpty]
	List  []wire.NonEmpty
}

func decodeConstrained(t *testing.T, body string) (constrained, []FieldError) {
	t.Helper()
	d, err := CompileDecoder(reflect.TypeFor[constrained](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	var v constrained
	var errs Errors
	if err := d.Decode([]byte(body), unsafe.Pointer(&v), wire.NewSlab(1024), &errs); err != nil {
		t.Fatal(err)
	}
	return v, errs.List
}

func TestConstraintTypesInABodyAreCheckedAndNamedByWireLocation(t *testing.T) {
	v, errs := decodeConstrained(t, `{"name":"a","code":"abc","n":1,"big":2,"maybe":"m","list":["x"]}`)
	if len(errs) != 0 || v.Name != "a" || v.N != 1 || v.Big != 2 {
		t.Fatalf("%+v %v", v, errs)
	}
	_, errs = decodeConstrained(t, `{"name":"","code":"abcd","n":0,"big":-1,"maybe":"","list":["x",""]}`)
	want := []FieldError{
		{Location: "name", Message: "must not be empty", Rule: "nonempty"},
		{Location: "code", Message: "must be between 1 and 3 characters", Rule: "length", Min: 1, Max: 3},
		{Location: "n", Message: "expected a positive integer", Rule: "positive"},
		{Location: "big", Message: "expected a positive integer", Rule: "positive"},
		{Location: "maybe", Message: "must not be empty", Rule: "nonempty"},
		{Location: "list[1]", Message: "must not be empty", Rule: "nonempty"},
	}
	if !reflect.DeepEqual(errs, want) {
		t.Fatalf("got %v\nwant %v", errs, want)
	}
}

func TestDescribeCarriesAFieldsRulesAndAConstraintTypesCheckWhenDecodingOnly(t *testing.T) {
	sh, err := Describe(reflect.TypeFor[constrained](), Options{}, Decoding)
	if err != nil || sh.Kind != KindStruct || sh.Fields[1].Rules.Con.MinLen != 1 || sh.Fields[1].Rules.Con.MaxLen != 3 {
		t.Fatalf("%+v %v", sh, err)
	}
	sh, err = Describe(reflect.TypeFor[wire.PositiveInt64](), Options{}, Decoding)
	if err != nil || sh.Kind != KindInt || sh.Constraint.Kind != wire.ConMin || sh.Constraint.MinInt != 1 {
		t.Fatalf("%+v %v", sh, err)
	}
	sh, _ = Describe(reflect.TypeFor[wire.NonEmpty](), Options{}, Encoding)
	if sh.Constraint.Kind != wire.ConNone {
		t.Errorf("an encoded value is not checked, so it carries no constraint: %+v", sh)
	}
}

func TestAConstraintTypeAsAMapKeyIsRefusedByTheDecoderAndTheDescription(t *testing.T) {
	typ := reflect.TypeFor[map[wire.NonEmpty]int]()
	_, cerr := CompileDecoder(typ, Options{})
	_, derr := Describe(typ, Options{}, Decoding)
	if cerr == nil || derr == nil || cerr.Error() != derr.Error() {
		t.Fatalf("%v vs %v", cerr, derr)
	}
}

type jPage int

func TestARangeAndAnIntegerEnumInABodyCarryTheirRuleAndBounds(t *testing.T) {
	type in struct {
		Page jPage `validate:"min=1,max=50"`
		Even int   `validate:"oneof=2 4 6"`
	}
	d, err := CompileDecoder(reflect.TypeFor[in](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	var v in
	var errs Errors
	if err := d.Decode([]byte(`{"page":51,"even":3}`), unsafe.Pointer(&v), wire.NewSlab(1024), &errs); err != nil {
		t.Fatal(err)
	}
	want := []FieldError{
		{Location: "page", Message: "expected an integer between 1 and 50", Rule: "range", Min: 1, Max: 50},
		{Location: "even", Message: "expected one of: 2, 4, 6", Rule: "values"},
	}
	if !reflect.DeepEqual(errs.List, want) {
		t.Fatalf("got %+v\nwant %+v", errs.List, want)
	}
}

type jTags []string

type jMail string

func TestDescribeCarriesAFieldsCountAndFormatInItsRules(t *testing.T) {
	type in struct {
		Tags jTags `validate:"min=1,max=2"`
		Mail jMail `validate:"email"`
	}
	for _, dir := range []Direction{Decoding, Encoding} {
		sh, err := Describe(reflect.TypeFor[in](), Options{}, dir)
		if err != nil || sh.Fields[0].Rules.Items == nil || sh.Fields[0].Rules.Items.Max != 2 || sh.Fields[1].Rules.Con.Fmt == nil {
			t.Fatalf("%v: %+v %v", dir, sh, err)
		}
	}
	sh, err := Describe(reflect.TypeFor[jTags](), Options{}, Decoding)
	if err != nil || sh.Kind != KindSlice {
		t.Fatalf("%+v %v", sh, err)
	}
}

func TestAListPastItsMaxIsSkippedAndAnErrorNamesTheListOnce(t *testing.T) {
	type in struct {
		Tags jTags `validate:"min=1,max=2"`
	}
	d, err := CompileDecoder(reflect.TypeFor[in](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	var v in
	var errs Errors
	if err := d.Decode([]byte(`{"tags":["a","b","c","d"]}`), unsafe.Pointer(&v), wire.NewSlab(1024), &errs); err != nil {
		t.Fatal(err)
	}
	want := []FieldError{{Location: "tags", Message: "must have between 1 and 2 items", Rule: "items", Min: 1, Max: 2}}
	if !reflect.DeepEqual(errs.List, want) || len(v.Tags) != 2 {
		t.Fatalf("got %+v with %d stored\nwant %+v", errs.List, len(v.Tags), want)
	}
}

type jAmount float64

type jRate float32

type jEmail2 string

type jBounds struct {
	Amount jAmount           `validate:"min=0.01,max=1000000"`
	Rate   jRate             `validate:"max=0.5"`
	Maybe  wire.Opt[jAmount] `validate:"min=0.01,max=1000000"`
	List   []jAmount         `validate:"dive,min=0.01,max=1000000"`
	Mail   jEmail2           `validate:"email"`
	Mails  []jEmail2         `validate:"dive,email"`
}

func decodeBounds(t *testing.T, body string) (jBounds, []FieldError) {
	t.Helper()
	d, err := CompileDecoder(reflect.TypeFor[jBounds](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	var v jBounds
	var errs Errors
	if err := d.Decode([]byte(body), unsafe.Pointer(&v), wire.NewSlab(1024), &errs); err != nil {
		t.Fatal(err)
	}
	return v, errs.List
}

func TestAFloatRangeAndACheckedFormatAreCheckedInABodyInOptAndInLists(t *testing.T) {
	v, errs := decodeBounds(t, `{"amount":12.5,"rate":0.5,"maybe":1,"list":[0.01,1000000],"mail":"a@b.co","mails":["x@y.org"]}`)
	if len(errs) != 0 || v.Amount != 12.5 || v.Rate != 0.5 || v.Mail != "a@b.co" {
		t.Fatalf("%+v %v", v, errs)
	}
	_, errs = decodeBounds(t, `{"amount":0,"rate":0.51,"maybe":2000000,"list":[1,0.001],"mail":"nope","mails":["x@y.org","a@b"]}`)
	want := []FieldError{
		{Location: "amount", Message: "expected a number between 0.01 and 1000000", Rule: "range", Float: true, MinF: 0.01, MaxF: 1000000},
		{Location: "rate", Message: "expected a number of at most 0.5", Rule: "range", Float: true, MinF: math.Inf(-1), MaxF: 0.5},
		{Location: "maybe", Message: "expected a number between 0.01 and 1000000", Rule: "range", Float: true, MinF: 0.01, MaxF: 1000000},
		{Location: "list[1]", Message: "expected a number between 0.01 and 1000000", Rule: "range", Float: true, MinF: 0.01, MaxF: 1000000},
		{Location: "mail", Message: "must be an email address", Rule: "format", Format: "email"},
		{Location: "mails[1]", Message: "must be an email address", Rule: "format", Format: "email"},
	}
	if !reflect.DeepEqual(errs, want) {
		t.Fatalf("got %+v\nwant %+v", errs, want)
	}
}

func TestAPassingFloatRangeAndFormatAllocateNothingOnTheFastPathAndThroughTheTokenizer(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are not meaningful under the race detector")
	}
	type in struct {
		Amount jAmount `validate:"min=0.01,max=1000000"`
		Rate   jRate   `validate:"max=0.5"`
		Mail   jEmail2 `validate:"email"`
	}
	d, err := CompileDecoder(reflect.TypeFor[in](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"fast":      `{"amount":12.5,"rate":0.25,"mail":"ada@example.com"}`,
		"tokenizer": `{"amount":12.5,"rate":0.25,"mail":"ada@example.com"}`,
	} {
		b := []byte(body)
		slab := wire.NewSlab(1 << 16)
		var errs Errors
		var v in
		run := func() {
			errs.Reset()
			if err := d.Decode(b, unsafe.Pointer(&v), slab, &errs); err != nil || len(errs.List) > 0 {
				t.Fatal(err, errs.List)
			}
		}
		run()
		if n := testing.AllocsPerRun(200, run); n != 0 {
			t.Errorf("%s: %v allocations a decode, want 0", name, n)
		}
		if v.Amount != 12.5 || v.Mail != "ada@example.com" {
			t.Errorf("%s: %+v", name, v)
		}
	}
}

func TestAConstrainedFieldHasItsOwnNodeAndTheTypesNodeStaysUnchecked(t *testing.T) {
	type in struct {
		Bounded jAmount `validate:"max=1"`
		Free    jAmount
		Tags    []string `validate:"max=1,dive,max=2"`
		More    []string
	}
	d, err := CompileDecoder(reflect.TypeFor[in](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	var v in
	var errs Errors
	if err := d.Decode([]byte(`{"bounded":2,"free":2,"tags":["abc"],"more":["abc","def"]}`), unsafe.Pointer(&v), wire.NewSlab(1024), &errs); err != nil {
		t.Fatal(err)
	}
	want := []FieldError{
		{Location: "bounded", Message: "expected a number of at most 1", Rule: "range", Float: true, MinF: math.Inf(-1), MaxF: 1},
		{Location: "tags[0]", Message: "must be at most 2 characters", Rule: "length", Max: 2},
	}
	if !reflect.DeepEqual(errs.List, want) || v.Free != 2 || len(v.More) != 2 {
		t.Fatalf("got %+v %+v\nwant %+v", errs.List, v, want)
	}
}

func TestAReadonlyMemberSentByAClientIsA400NamingItAndIsNotRequired(t *testing.T) {
	type in struct {
		ID   int64 `validate:"readonly"`
		Name string
	}
	d, err := CompileDecoder(reflect.TypeFor[in](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string][]FieldError{
		`{"name":"a"}`:          nil,
		`{"id":7,"name":"a"}`:   {{Location: "id", Message: "is set by the server: leave it out", Rule: "readonly"}},
		`{"name":"a","id":"x"}`: {{Location: "id", Message: "is set by the server: leave it out", Rule: "readonly"}},
	} {
		var v in
		var errs Errors
		if err := d.Decode([]byte(body), unsafe.Pointer(&v), wire.NewSlab(1024), &errs); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(errs.List, want) || v.ID != 0 {
			t.Errorf("%s: got %+v %+v, want %+v", body, errs.List, v, want)
		}
	}
	server, err := CompileDecoder(reflect.TypeFor[in](), Options{ServerVariants: true})
	if err != nil {
		t.Fatal(err)
	}
	var v in
	var errs Errors
	if err := server.Decode([]byte(`{"id":7,"name":"a"}`), unsafe.Pointer(&v), wire.NewSlab(1024), &errs); err != nil || len(errs.List) != 0 || v.ID != 7 {
		t.Fatalf("a plan for the server's own bytes reads it: %v %+v %+v", err, errs.List, v)
	}
}

func TestARuleTagThatCannotWorkIsRefusedNamingTheMember(t *testing.T) {
	type in struct {
		Body struct {
			Name string `validate:"mx=3"`
		}
	}
	_, err := CompileDecoder(reflect.TypeFor[in](), Options{})
	if err == nil || !strings.HasSuffix(err.Error(), `.Name: validate:"mx=3": mx is not a rule: did you mean max? (the rules: min, max, len, gt, lt, multipleof, oneof, unique, dive, readonly, email, url, uri, uuid, hostname, ipv4, ipv6, ip, date, datetime, accept, maxsize, width, height)`) {
		t.Fatalf("%v", err)
	}
}

type jOldLength string

func (jOldLength) Length() (int, int) { return 1, 3 }

func TestADomainTypeWithALengthMethodCompilesInBothDirections(t *testing.T) {
	type in struct{ Code jOldLength }
	if _, err := CompileDecoder(reflect.TypeFor[in](), Options{}); err != nil {
		t.Fatalf("decoder refused domain method: %v", err)
	}
	if _, err := CompileEncoder(reflect.TypeFor[in](), Options{}); err != nil {
		t.Fatalf("encoder refused domain method: %v", err)
	}
}

func TestNonEmptyAndPositiveIntKeepTheirMinimumWhenCombinedWithMaxTag(t *testing.T) {
	type in struct {
		Name wire.NonEmpty    `validate:"max=5"`
		N    wire.PositiveInt `validate:"max=10"`
	}
	d, err := CompileDecoder(reflect.TypeFor[in](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	var v in
	var errs Errors
	if err := d.Decode([]byte(`{"name":"","n":0}`), unsafe.Pointer(&v), wire.NewSlab(1024), &errs); err != nil {
		t.Fatal(err)
	}
	if len(errs.List) != 2 || errs.List[0].Location != "name" || errs.List[1].Location != "n" {
		t.Fatalf("expected both empty name and zero n refused, got %+v", errs.List)
	}
	errs.Reset()
	if err := d.Decode([]byte(`{"name":"ok","n":5}`), unsafe.Pointer(&v), wire.NewSlab(1024), &errs); err != nil || len(errs.List) != 0 {
		t.Fatalf("valid input failed: err=%v errs=%+v", err, errs.List)
	}
}
