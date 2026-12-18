package jsoncodec

import (
	"reflect"
	"testing"
	"unsafe"

	"github.com/nevindra/bites/internal/wire"
)

// Flat has one field of every kind the fast path decodes, an Opt of two of them and two
// constraint types.
type Flat struct {
	Name   string
	Small  int8
	Age    int
	Count  uint16
	Big    uint64
	Ratio  float32
	Score  float64
	Active bool
	Level  Level `validate:"oneof=low high"`
	Code   jCode `validate:"min=1,max=3"`
	N      wire.PositiveInt
	Nick   wire.Opt[string]
	Page   wire.Opt[int]
}

const flatBody = `{"name":"Ada Lovelace","small":-5,"age":36,"count":65535,"big":18446744073709551615,` +
	`"ratio":1.5,"score":-2.5e-3,"active":true,"level":"high","code":"abc","n":7,"nick":"ada","page":3}`

// flatRest is every required member but name, so a case can vary name alone.
const flatRest = `"small":1,"age":1,"count":1,"big":1,"ratio":1,"score":1,"active":true,"level":"low","code":"a","n":1}`

func flatDecoder(tb testing.TB) *Decoder {
	tb.Helper()
	d, err := CompileDecoder(reflect.TypeFor[Flat](), Options{})
	if err != nil {
		tb.Fatal(err)
	}
	if !d.fast {
		tb.Fatal("Flat is not on the fast path")
	}
	return d
}

// agree checks the property the fast path is held to: whatever it accepts, the tokenizer accepts
// with no error and decodes to the same value.
func agree(t *testing.T, d *Decoder, body []byte) (fast bool) {
	t.Helper()
	var a, b Flat
	if !d.decodeFast(body, unsafe.Pointer(&a), wire.NewSlab(len(body)+64)) {
		return false
	}
	var errs Errors
	if err := d.decodeTokens(body, unsafe.Pointer(&b), wire.NewSlab(len(body)+64), &errs); err != nil || len(errs.List) > 0 {
		t.Fatalf("the fast path accepted %q, the tokenizer refused it: %v %v", body, err, errs.List)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("%q decodes to\n%+v on the fast path and\n%+v through the tokenizer", body, a, b)
	}
	return true
}

func TestAFlatBodyInsideTheSubsetIsDecodedOnTheFastPathAndAgreesWithTheTokenizer(t *testing.T) {
	d := flatDecoder(t)
	for _, s := range []string{
		flatBody,
		" \t\r\n" + flatBody + "\n ",
		`{"name":"","small":0,"age":-0,"count":0,"big":0,"ratio":0,"score":1E+2,"active":false,"level":"low","code":"a","n":1}`,
		`{ "n" : 1 , "code" : "ab" , "level" : "low" , "active" : true , "score" : 0.5 , "ratio" : 2 , "big" : 1 , "count" : 1 , "age" : 1 , "small" : 127 , "name" : "x~` + "\x7f" + `" }`,
		`{"name":"` + "\\" + `u0041",` + flatRest,
		`{"name":"é",` + flatRest,
		`{"name":"a\tb",` + flatRest,
	} {
		if !agree(t, d, []byte(s)) {
			t.Errorf("%q fell back to the tokenizer, want the fast path", s)
		}
	}
}

func TestABodyOutsideTheSubsetFallsBackAndTheTokenizerAnswersAsBefore(t *testing.T) {
	d := flatDecoder(t)
	for _, s := range []string{
		``, `null`, `[]`, `{}`, `{} x`, `{"name":"a"`, flatBody + `,`,
		"{\"name\":\"a\tb\"," + flatRest,          // raw control byte 0x09
		"{\"name\":\"a\xffb\"," + flatRest,        // invalid UTF-8
		`{"name":"a\xb",` + flatRest,              // invalid escape
		`{"name":"a","name":"b"}`,                 // a duplicate
		`{"other":1}`,                             // unknown
		`{"age":1.0}`, `{"age":1e2}`, `{"age":01}`, `{"small":128}`, `{"count":-1}`, `{"ratio":1e999}`,
		`{"active":tru}`, `{"active":truex}`, `{"level":"mid"}`, `{"code":""}`, `{"n":0}`, `{"nick":null}`,
		`{"name":"a","small":1,"age":1,"count":1,"big":1,"ratio":1,"score":1,"active":true,"level":"low","code":"a"}`, // n missing
	} {
		if agree(t, d, []byte(s)) {
			t.Errorf("%q was taken by the fast path, want the tokenizer", s)
		}
	}
	// The error a client sees is the tokenizer's, as it was before the fast path.
	var v Flat
	var errs Errors
	if err := d.Decode([]byte(`{"age":1.5,"name":"a"}`), unsafe.Pointer(&v), wire.NewSlab(64), &errs); err != nil {
		t.Fatal(err)
	}
	if len(errs.List) == 0 || errs.List[0].Location != "age" {
		t.Fatalf("errors = %v, want age named first", errs.List)
	}
}

func TestFastPathCoversNestedStructsSlicesAndFormatsWhileMapsStayOnTokenizer(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[Small](), reflect.TypeFor[constrained]()} {
		d, err := CompileDecoder(typ, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if !d.fast {
			t.Errorf("%v is not on the fast path", typ)
		}
	}
	type withMap struct {
		Meta map[string]string
	}
	dm, err := CompileDecoder(reflect.TypeFor[withMap](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if dm.fast {
		t.Errorf("withMap is on the fast path, want tokenizer")
	}
	if !raceEnabled {
		body := []byte(`{"meta":{"a":"1","b":"2","c":"3","d":"4","e":"5","f":"6","g":"7","h":"8"}}`)
		slab := wire.NewSlab(64)
		var errs Errors
		n := testing.AllocsPerRun(100, func() {
			var v withMap
			errs.Reset()
			if err := dm.Decode(body, unsafe.Pointer(&v), slab, &errs); err != nil || len(errs.List) > 0 || len(v.Meta) != 8 {
				t.Fatal(err, errs.List, len(v.Meta))
			}
		})
		if n > 2 {
			t.Fatalf("map[string]string of 8 entries allocated %v times, want <= 2", n)
		}
	}
}

func TestTheFastPathAllocatesNothing(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	d := flatDecoder(t)
	body := []byte(flatBody)
	slab := wire.NewSlab(64)
	var errs Errors
	n := testing.AllocsPerRun(200, func() {
		var v Flat
		if err := d.Decode(body, unsafe.Pointer(&v), slab, &errs); err != nil || len(errs.List) > 0 {
			t.Fatal(err, errs.List)
		}
	})
	if n != 0 {
		t.Fatalf("%v allocations, want 0", n)
	}
}

func FuzzTheFastPathAgreesWithTheTokenizer(f *testing.F) {
	for _, s := range []string{
		flatBody, `{}`, `{"age":1.0}`, `{"name":"a","name":"b"}`, `{"small":-128}`, `{"count":65536}`,
		`{"score":-0.0e-0}`, `{"ratio":3.4028235e38}`, `{"ratio":3.5e38}`, `{"level":"low"}`, `{"nick":"x","page":-1}`,
	} {
		f.Add([]byte(s))
	}
	d := flatDecoder(f)
	f.Fuzz(func(t *testing.T, body []byte) {
		agree(t, d, body)
	})
}

func BenchmarkDecodeAFlatBody(b *testing.B) {
	d := flatDecoder(b)
	body := []byte(flatBody)
	slab := wire.NewSlab(64)
	var errs Errors
	b.Run("fast", func(b *testing.B) {
		for range b.N {
			var v Flat
			d.Decode(body, unsafe.Pointer(&v), slab, &errs)
		}
	})
	b.Run("tokenizer", func(b *testing.B) {
		for range b.N {
			var v Flat
			d.decodeTokens(body, unsafe.Pointer(&v), slab, &errs)
		}
	})
}

type fastMail string

type CheckedFlat struct {
	Mail fastMail           `pattern:"^[^@]"`
	Cc   wire.Opt[fastMail] `pattern:"^[^@]"`
	N    int                `validate:"oneof=1 2"`
	ID   int64              `validate:"readonly"`
}

func TestAFlatBodyWhoseFieldsHaveRulesStaysOnTheFastPathUntilARuleFails(t *testing.T) {
	d, err := CompileDecoder(reflect.TypeFor[CheckedFlat](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !d.fast {
		t.Fatal("a flat struct whose fields have rules is not on the fast path")
	}
	var v CheckedFlat
	if !d.decodeFast([]byte(`{"mail":"a@b","cc":"c@d","n":2}`), unsafe.Pointer(&v), nil) || v.Mail != "a@b" || v.Cc.Or("") != "c@d" || v.N != 2 {
		t.Fatalf("a body whose rules pass was not decoded on the fast path: %+v", v)
	}
	for _, body := range []string{`{"mail":"@b","n":1}`, `{"mail":"a","n":3}`, `{"mail":"a","n":1,"id":4}`} {
		if d.decodeFast([]byte(body), unsafe.Pointer(&v), nil) {
			t.Fatalf("%s: a body a rule refuses was accepted by the fast path, which reports no errors", body)
		}
	}
}

// The cost of a rule on the fast path: one body, decoded into a type whose second field is a
// plain string and into one whose second field is checked as an email (docs/research/type-rules at 4d6702c).
type (
	benchPlain   struct{ Name, Mail string }
	benchChecked struct {
		Name string
		Mail string `validate:"email"`
	}
)

func benchFast[T any](b *testing.B) {
	d, err := CompileDecoder(reflect.TypeFor[T](), Options{})
	if err != nil {
		b.Fatal(err)
	}
	var v T
	body := []byte(`{"name":"Ada Lovelace","mail":"ada@example.com"}`)
	b.ReportAllocs()
	for b.Loop() {
		if !d.decodeFast(body, unsafe.Pointer(&v), nil) {
			b.Fatal("the body left the fast path")
		}
	}
}

func BenchmarkAFlatBodyWithAPlainField(b *testing.B)   { benchFast[benchPlain](b) }
func BenchmarkAFlatBodyWithACheckedField(b *testing.B) { benchFast[benchChecked](b) }
