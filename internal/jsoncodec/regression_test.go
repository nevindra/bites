package jsoncodec

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/wire"
)

// selfJSON reads and writes itself, and says what it is.
type selfJSON struct{ raw []byte }

func (s *selfJSON) UnmarshalJSON(b []byte) error { s.raw = append(s.raw[:0], b...); return nil }
func (s selfJSON) MarshalJSON() ([]byte, error)  { return []byte(`"x"`), nil }
func (selfJSON) JSONSchema() wire.JSONSchema     { return wire.JSONSchema{Type: "any"} }

type deepBody struct {
	Frame wire.Opt[clientFrame]
	Self  wire.Opt[selfJSON]
	Raw   wire.Opt[json.RawMessage]
	Name  wire.Opt[string]
}

func nested(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }

func TestAValueHandedOnWholeIsHeldToMaxDepthLikeAnyOther(t *testing.T) {
	o := Options{MaxDepth: 8, AllowUnknown: true}
	for name, body := range map[string]string{
		"a union with no discriminator":   `{"frame":{"a":` + nested(20) + `}}`,
		"a union with an unknown tag":     `{"frame":{"type":"shout","a":` + nested(20) + `}}`,
		"a union's known variant":         `{"frame":{"type":"ping","a":` + nested(20) + `}}`,
		"a type that reads itself":        `{"self":` + nested(20) + `}`,
		"raw JSON":                        `{"raw":` + nested(20) + `}`,
		"one level over":                  `{"raw":` + nested(8) + `}`,
		"past the tokenizer's own limit":  `{"raw":` + nested(20000) + `}`,
		"past it in a union as well":      `{"frame":{"a":` + nested(20000) + `}}`,
		"brackets after a closing string": `{"raw":{"a":"]]]]","b":` + nested(8) + `}}`,
	} {
		if _, _, err := decodeInto[deepBody](t, o, body); !errors.Is(err, ErrDepth) {
			t.Errorf("%s: %v, want ErrDepth", name, err)
		}
	}
	for name, body := range map[string]string{
		"exactly MaxDepth":            `{"raw":` + nested(7) + `}`,
		"brackets inside a string":    `{"raw":"` + strings.Repeat("[", 50) + `\"` + strings.Repeat("{", 50) + `"}`,
		"a number":                    `{"self":12}`,
		"brackets after a string end": `{"raw":"a","name":"` + strings.Repeat("[", 50) + `"}`,
	} {
		if _, errs, err := decodeInto[deepBody](t, o, body); err != nil || len(errs.List) > 0 {
			t.Errorf("%s: %v %+v", name, err, errs.List)
		}
	}
}

func TestABufferPastTheCapIsNotKeptForTheNextRequest(t *testing.T) {
	s := &state{scratch: make([]byte, maxPooled+1), locBuf: make([]byte, 0, maxPooled+1), path: []seg{{name: "key"}}}
	held := s.path[:1]
	s.trim()
	if s.scratch != nil || s.locBuf != nil {
		t.Errorf("scratch and locBuf past the cap are still held: %d, %d", cap(s.scratch), cap(s.locBuf))
	}
	if len(s.path) != 0 || held[0].name != "" {
		t.Errorf("the path still names a member of the request: %+v", held)
	}
	s = &state{scratch: make([]byte, 100), locBuf: make([]byte, 0, 100)}
	s.trim()
	if cap(s.scratch) != 100 || cap(s.locBuf) != 100 {
		t.Error("a small buffer is reused")
	}
}

type nullVariant struct {
	A wire.Opt[joinFrame]
	B wire.Opt[wire.Null[sayFrame]]
}

func (nullVariant) Discriminator() string { return "type" }

type colonUnion struct {
	A wire.Opt[joinFrame] `json:"a:one"`
	B wire.Opt[sayFrame]  `json:"b:two"`
}

func (colonUnion) Discriminator() string { return "kind:of" }

func TestAUnionVariantThatIsANullIsRefused(t *testing.T) {
	for _, err := range []error{
		compileErr(CompileEncoder(reflect.TypeFor[nullVariant](), Options{})),
		compileErr(CompileDecoder(reflect.TypeFor[nullVariant](), Options{})),
	} {
		if err == nil || !strings.Contains(err.Error(), "make it Opt[S] of a plain struct S") {
			t.Errorf("got %v", err)
		}
	}
}

func compileErr[T any](_ T, err error) error { return err }

func TestTwoVariantsSetAreNamedWholeWhenATagHoldsAColon(t *testing.T) {
	var u colonUnion
	u.A.Set(joinFrame{})
	u.B.Set(sayFrame{})
	_, err := encodeOf(t, Options{}, u)
	if err == nil || !strings.Contains(err.Error(), `"a:one" and "b:two"`) {
		t.Fatalf("got %v", err)
	}
}

type schemaWrong struct{}

func (schemaWrong) MarshalJSON() ([]byte, error)  { return []byte(`1`), nil }
func (*schemaWrong) UnmarshalJSON(_ []byte) error { return nil }
func (schemaWrong) JSONSchema() string            { return "" }

type holdsWrong struct{ W schemaWrong }

func TestASchemaTheAppStatesWronglyIsRefusedByEveryPlan(t *testing.T) {
	typ := reflect.TypeFor[holdsWrong]()
	_, dErr := CompileDecoder(typ, Options{})
	_, eErr := CompileEncoder(typ, Options{})
	_, sErr := Describe(reflect.TypeFor[schemaWrong](), Options{}, Decoding)
	for name, err := range map[string]error{"decoder": dErr, "encoder": eErr, "describe": sErr} {
		if err == nil || !strings.Contains(err.Error(), "is not func() bites.JSONSchema") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// writesOnly has a MarshalJSON and is read from its fields.
type writesOnly struct{ ID string }

func (writesOnly) MarshalJSON() ([]byte, error) { return []byte(`"w"`), nil }
func (writesOnly) JSONSchema() wire.JSONSchema  { return wire.JSONSchema{Type: "string"} }

// textOnly is a string in both directions, so an object schema cannot be true of it.
type textOnly struct{}

func (textOnly) MarshalText() ([]byte, error) { return []byte("t"), nil }
func (*textOnly) UnmarshalText([]byte) error  { return nil }
func (textOnly) JSONSchema() wire.JSONSchema  { return wire.JSONSchema{Type: "object"} }

func TestADeclaredSchemaDescribesOnlyTheDirectionItsMethodsServe(t *testing.T) {
	typ := reflect.TypeFor[writesOnly]()
	out, err := Describe(typ, Options{}, Encoding)
	if err != nil || out.Kind != KindDeclared {
		t.Fatalf("encoding: %+v %v", out, err)
	}
	in, err := Describe(typ, Options{}, Decoding)
	if err != nil || in.Kind != KindStruct || len(in.Fields) != 1 {
		t.Fatalf("decoding reads the fields, so the document lists them: %+v %v", in, err)
	}
	if _, err := Describe(reflect.TypeFor[textOnly](), Options{}, Encoding); err == nil || !strings.Contains(err.Error(), "it is a string") {
		t.Fatalf("an object schema on a text type: %v", err)
	}
}

type zeroPtr struct{ z bool }

func (p *zeroPtr) IsZero() bool { return p.z }

type zeroFace interface{ IsZero() bool }

type omits struct {
	At    *time.Time `json:",omitzero"`
	Own   *zeroPtr   `json:",omitzero"`
	Face  zeroFace   `json:",omitzero"`
	Plain zeroPtr    `json:",omitzero"`
}

func TestOmitzeroAsksIsZeroOfAPointerAndAnInterfaceAsV2Does(t *testing.T) {
	var nilPtr *zeroPtr
	for name, v := range map[string]omits{
		"nil":          {Plain: zeroPtr{z: true}},
		"zero values":  {At: &time.Time{}, Own: &zeroPtr{z: true}, Face: &zeroPtr{z: true}, Plain: zeroPtr{z: true}},
		"nil in a box": {Face: nilPtr, Plain: zeroPtr{z: true}},
	} {
		got, err := encodeOf(t, Options{}, v)
		if err != nil || got != `{}` {
			t.Errorf("%s: %s %v, want {}", name, got, err)
		}
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	got, err := encodeOf(t, Options{}, struct {
		At *time.Time `json:",omitzero"`
	}{&at})
	if want := `{"at":"2026-01-01T00:00:00Z"}`; err != nil || got != want {
		t.Errorf("a set pointer: %s %v, want %s", got, err, want)
	}
}

type embedded struct{ A int }
type omitEmbedded struct {
	embedded `json:",omitempty"`
}
type badName struct {
	A int `json:"\xff"`
}

func TestWhatTheCompilerRefusesTheDescriptionRefusesToo(t *testing.T) {
	for _, c := range []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeFor[time.Duration](), "nanoseconds"},
		{reflect.TypeFor[wire.RawJSON[any]](), "names no shape"},
		{reflect.TypeFor[selfOpaque](), "cannot see its shape"},
		{reflect.TypeFor[omitEmbedded](), "takes no omitempty or omitzero"},
		{reflect.TypeFor[badName](), "not valid UTF-8"},
	} {
		for _, dir := range []Direction{Decoding, Encoding} {
			if _, err := Describe(c.typ, Options{}, dir); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s, direction %d: %v, want %q", c.typ, dir, err, c.want)
			}
		}
	}
}

type selfOpaque struct{}

func (selfOpaque) MarshalJSON() ([]byte, error) { return []byte(`1`), nil }
func (*selfOpaque) UnmarshalJSON([]byte) error  { return nil }

type ports struct {
	Port  uint16         `validate:"min=1,max=65535"`
	Count uint           `validate:"max=100"`
	Big   uint64         `validate:"min=2"`
	Step  uint32         `validate:"multipleof=5"`
	Pick  uint8          `validate:"oneof=1 2 3"`
	Maybe wire.Opt[uint] `validate:"min=10"`
	List  []uint         `validate:"dive,max=9"`
}

func TestAnUnsignedIntegersRulesAreCheckedInABody(t *testing.T) {
	const ok = `{"port":8080,"count":100,"big":18446744073709551615,"step":10,"pick":2,"maybe":10,"list":[9]}`
	v, errs, err := decodeInto[ports](t, Options{}, ok)
	if err != nil || len(errs.List) > 0 || v.Port != 8080 || v.Big != 18446744073709551615 {
		t.Fatalf("%v %+v %+v", err, errs.List, v)
	}
	_, errs, err = decodeInto[ports](t, Options{}, `{"port":0,"count":101,"big":1,"step":7,"pick":4,"maybe":9,"list":[10]}`)
	if err != nil {
		t.Fatal(err)
	}
	wantErrors(t, errs,
		FieldError{Location: "port", Message: "expected an integer of at least 1"},
		FieldError{Location: "count", Message: "expected an integer of at most 100"},
		FieldError{Location: "big", Message: "expected an integer of at least 2"},
		FieldError{Location: "step", Message: "expected a multiple of 5"},
		FieldError{Location: "pick", Message: "expected one of: 1, 2, 3"},
		FieldError{Location: "maybe", Message: "expected an integer of at least 10"},
		FieldError{Location: "list[0]", Message: "expected an integer of at most 9"},
	)
	if e := errs.List[1]; e.Rule != "range" || e.Max != 100 || e.Min >= 0 {
		t.Errorf("a side the type bounds is left out of the 400: %+v", e)
	}
}

type flatUint struct {
	N uint   `validate:"min=5"`
	P uint16 `validate:"oneof=80 443"`
}

// The fast path and the tokenizer must hold the same values (FuzzTheFastPathAgreesWithTheTokenizer).
func TestTheFastPathHoldsUnsignedRulesAsTheTokenizerDoes(t *testing.T) {
	d, err := CompileDecoder(reflect.TypeFor[flatUint](), Options{})
	if err != nil || !d.fast {
		t.Fatalf("not on the fast path: %v", err)
	}
	var v flatUint
	if !d.decodeFast([]byte(`{"n":5,"p":443}`), unsafe.Pointer(&v), nil) || v.N != 5 || v.P != 443 {
		t.Fatalf("decoded %+v", v)
	}
	for _, body := range []string{`{"n":4,"p":80}`, `{"n":5,"p":81}`} {
		if d.decodeFast([]byte(body), unsafe.Pointer(&v), nil) {
			t.Errorf("the fast path accepted %s", body)
		}
	}
}
