package wire

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"
)

type valueSchema struct{}

func (valueSchema) JSONSchema() JSONSchema { return JSONSchema{Type: "string"} }

type promotedSchema struct{ *valueSchemaPtr }

type valueSchemaPtr struct{ s JSONSchema }

func (v valueSchemaPtr) JSONSchema() JSONSchema { return v.s }

type schemaIface interface{ JSONSchema() JSONSchema }

func TestDeclaredOfAsksNothingOfATypeItCannotCall(t *testing.T) {
	for _, typ := range []reflect.Type{nil, reflect.TypeFor[*valueSchema](), reflect.TypeFor[schemaIface]()} {
		if _, has, err := DeclaredOf(typ); has || err != nil {
			t.Errorf("%v: has %v, err %v", typ, has, err)
		}
	}
	if _, has, err := DeclaredOf(reflect.TypeFor[promotedSchema]()); !has || err == nil || !strings.Contains(err.Error(), "panics on a zero value") {
		t.Errorf("a method promoted through a nil pointer: has %v, err %v", has, err)
	}
}

func TestASchemaThatHoldsItselfIsRefused(t *testing.T) {
	items := JSONSchema{Type: "array"}
	items.Items = &items
	props := []JSONProperty{{Name: "a"}, {Name: "b"}}
	props[0].Schema = JSONSchema{Type: "object", Properties: props}
	props[1].Schema = JSONSchema{Type: "object", Properties: props}
	for name, s := range map[string]JSONSchema{"items": items, "properties": {Type: "object", Properties: props}} {
		copied := SchemaFrom(reflect.ValueOf(rootLike(s)))
		for _, c := range []JSONSchema{s, copied} {
			if err := c.Check(); err == nil || !strings.Contains(err.Error(), "holds itself") {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	shared := &JSONSchema{Type: "string"}
	twice := JSONSchema{Type: "object", Properties: []JSONProperty{
		{Name: "a", Schema: JSONSchema{Type: "array", Items: shared}},
		{Name: "b", Schema: JSONSchema{Type: "array", Items: shared}},
	}}
	if err := twice.Check(); err != nil {
		t.Errorf("a schema used twice is not a cycle: %v", err)
	}
}

// rootLike is a JSONSchema of another type with the same members, as the root package's is, so
// SchemaFrom copies it member by member.
type rootLikeSchema struct {
	Type       string
	Format     string
	Nullable   bool
	Properties []rootLikeProperty
	Open       bool
	Items      *rootLikeSchema
}

type rootLikeProperty struct {
	Name     string
	Schema   rootLikeSchema
	Required bool
}

func rootLike(s JSONSchema) rootLikeSchema {
	items := map[*JSONSchema]*rootLikeSchema{}
	props := map[*JSONProperty][]rootLikeProperty{}
	var walk func(JSONSchema) rootLikeSchema
	walk = func(s JSONSchema) rootLikeSchema {
		r := rootLikeSchema{Type: s.Type}
		if len(s.Properties) > 0 {
			key := unsafe.SliceData(s.Properties)
			if r.Properties = props[key]; r.Properties == nil {
				r.Properties = make([]rootLikeProperty, len(s.Properties))
				props[key] = r.Properties
				for i, p := range s.Properties {
					r.Properties[i] = rootLikeProperty{Name: p.Name, Schema: walk(p.Schema)}
				}
			}
		}
		if s.Items != nil {
			if r.Items = items[s.Items]; r.Items == nil {
				r.Items = new(rootLikeSchema)
				items[s.Items] = r.Items
				*r.Items = walk(*s.Items)
			}
		}
		return r
	}
	return walk(s)
}

func TestATimeInTextIsHeldToTheSameRFC3339AsATimeInJSON(t *testing.T) {
	dec, err := CompileText(reflect.TypeFor[time.Time]())
	if err != nil {
		t.Fatal(err)
	}
	var v time.Time
	for _, s := range []string{"2026-01-01T12:00:00,5Z", "2026-01-01T12:00:00+99:99", "2026-01-01T1:00:00Z", "2026-01-01", "2026-01-01T12:00:00+01:60"} {
		if dec(unsafe.Pointer(&v), s) == nil {
			t.Errorf("%q was accepted", s)
		}
	}
	for _, s := range []string{"2026-01-01T12:00:00.5Z", "2026-01-01T12:00:00+07:00"} {
		if err := dec(unsafe.Pointer(&v), s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
}

func TestBytesOutsideTheAliasedSourceAreCopiedNotAliased(t *testing.T) {
	buf := []byte("before|head|after")
	src := buf[7:11]
	s := NewSlab(64)
	s.Alias(src, "HEAD")
	for _, c := range []struct {
		b    []byte
		want string
	}{{src[1:3], "EA"}, {src, "HEAD"}, {buf[:6], "before"}, {buf[12:], "after"}, {buf[9:13], "ad|a"}, {[]byte("x"), "x"}} {
		if got := s.Copy(c.b); got != c.want {
			t.Errorf("Copy(%q) = %q, want %q", c.b, got, c.want)
		}
	}
	if _, ok := s.alias(nil); ok {
		t.Error("nil lies inside no source")
	}
}

func TestAHeaderNameIsSplitByRunesNotBytes(t *testing.T) {
	for in, want := range map[string]string{"Xé": "Xé", "XÉtat": "X-État", "XAPIKey": "X-Api-Key"} {
		if got := HeaderName(in); got != want {
			t.Errorf("HeaderName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOnlyThisPackagesTypesAreRenamedForTheApplication(t *testing.T) {
	for want, typ := range map[string]reflect.Type{
		"bites.Opt[int64]":        reflect.TypeFor[Opt[int64]](),
		"[]bites.Opt[bites.Date]": reflect.TypeFor[[]Opt[Date]](),
		"*bites.ULID":             reflect.TypeFor[*ULID](),
		"time.Time":               reflect.TypeFor[time.Time](),
	} {
		if got := PublicName(typ); got != want {
			t.Errorf("PublicName = %q, want %q", got, want)
		}
	}
}

type intValues string

func (intValues) Values() []int { return nil }

type intServerOnly struct{}

func (intServerOnly) ServerOnly() []int { return nil }

func TestARuleMethodsNameWithAnotherElementTypeIsTheDomainsOwn(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[intValues](), reflect.TypeFor[intServerOnly]()} {
		if err := RuleMethodRefusal(typ); err != nil {
			t.Errorf("%s: %v", typ, err)
		}
	}
}
