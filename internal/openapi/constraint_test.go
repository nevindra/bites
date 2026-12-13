package openapi

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nevindra/bites/internal/wire"
)

type oCode string

type oShort string

type Constrained struct {
	Name  wire.NonEmpty
	Code  oCode  `validate:"min=2,max=40"`
	Short oShort `validate:"max=9"`
	N     wire.PositiveInt
	Big   wire.PositiveInt64
	Maybe wire.Opt[wire.NonEmpty]
	Tags  []wire.NonEmpty
}

func TestConstraintTypesAndRuleTagsAreStatedInARequestSchema(t *testing.T) {
	s := schemaOf[Constrained](t, Request)
	want := `{"additionalProperties":false,"properties":{` +
		`"big":{"format":"int64","minimum":1,"type":"integer"},` +
		`"code":{"maxLength":40,"minLength":2,"type":"string"},` +
		`"maybe":{"minLength":1,"type":"string"},` +
		`"n":{"format":"int64","minimum":1,"type":"integer"},` +
		`"name":{"minLength":1,"type":"string"},` +
		`"short":{"maxLength":9,"minLength":0,"type":"string"},` +
		`"tags":{"items":{"minLength":1,"type":"string"},"type":"array"}},` +
		`"required":["name","code","short","n","big","tags"],"type":"object"}`
	if got := asJSON(s); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestConstraintTypesAndRuleTagsAreNotClaimedForAResponseWhichDoesNotCheckThem(t *testing.T) {
	s := schemaOf[Constrained](t, Response)
	props := s["properties"].(Schema)
	if asJSON(props["name"]) != `{"type":"string"}` || asJSON(props["n"]) != `{"format":"int64","type":"integer"}` || asJSON(props["code"]) != `{"type":"string"}` {
		t.Fatalf("%s", asJSON(props))
	}
}

type ruled struct {
	ID     int64             `validate:"readonly"`
	Title  string            `validate:"min=1,max=200" example:"Groceries"`
	Slug   string            `pattern:"^[a-z-]+$"`
	Email  wire.Opt[string]  `validate:"email" example:"ada@example.com"`
	Price  float64           `validate:"gt=0,lt=1000,multipleof=0.01" example:"9.99"`
	Qty    int               `validate:"min=1,max=99" example:"3"`
	Tags   []string          `validate:"max=10,unique,dive,min=1,max=32"`
	Counts map[string]int    `validate:"min=1,max=5,dive,min=0"`
	Where  wire.Null[string] `validate:"uri"`
}

func TestEveryRuleTagIsStatedBesideItsFieldInARequestAndTheFormatEnumAndReadOnlyInBoth(t *testing.T) {
	req := asJSON(schemaOf[ruled](t, Request))
	want := `{"additionalProperties":false,"properties":{` +
		`"counts":{"additionalProperties":{"format":"int64","minimum":0,"type":"integer"},"maxProperties":5,"minProperties":1,"type":"object"},` +
		`"email":{"examples":["ada@example.com"],"format":"email","type":"string"},` +
		`"id":{"format":"int64","readOnly":true,"type":"integer"},` +
		`"price":{"examples":[9.99],"exclusiveMaximum":1000,"exclusiveMinimum":0,"format":"double","multipleOf":0.01,"type":"number"},` +
		`"qty":{"examples":[3],"format":"int64","maximum":99,"minimum":1,"type":"integer"},` +
		`"slug":{"pattern":"^[a-z-]+$","type":"string"},` +
		`"tags":{"items":{"maxLength":32,"minLength":1,"type":"string"},"maxItems":10,"minItems":0,"type":"array","uniqueItems":true},` +
		`"title":{"examples":["Groceries"],"maxLength":200,"minLength":1,"type":"string"},` +
		`"where":{"format":"uri","type":["string","null"]}},` +
		`"required":["title","slug","price","qty","tags","counts","where"],"type":"object"}`
	if req != want {
		t.Fatalf("got  %s\nwant %s", req, want)
	}
	resp := schemaOf[ruled](t, Response)["properties"].(Schema)
	if got := asJSON(resp["id"]); got != `{"format":"int64","readOnly":true,"type":"integer"}` {
		t.Errorf("id: %s", got)
	}
	if got := asJSON(resp["title"]); got != `{"examples":["Groceries"],"type":"string"}` {
		t.Errorf("title: %s", got)
	}
}

func TestAnExampleItsFieldRefusesIsAnErrorNamingTheField(t *testing.T) {
	type badEx struct {
		Title string `validate:"max=3" example:"Groceries"`
	}
	type notJSON struct {
		N int `example:"three"`
	}
	r := New(Options{})
	for typ, want := range map[reflect.Type]string{
		reflect.TypeFor[badEx]():   `badEx.Title: example:"Groceries" is refused by the field's own type or rules: must be at most 3 characters: change the example so the field accepts it`,
		reflect.TypeFor[notJSON](): `notJSON.N: example:"three" is not JSON`,
	} {
		_, err := r.Schema(typ, Request)
		var ee *ExampleError
		if !errors.As(err, &ee) || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%v: %v, want %q", typ, err, want)
		}
	}
}

type formBody struct {
	Name wire.NonEmpty
	Tags []string
	Page wire.Opt[int]
}

func TestAFormSectionIsDescribedWithTheSchemaOfItsStructNamedAfterTheInput(t *testing.T) {
	type UploadNote struct{ Form struct{ Name wire.NonEmpty } }
	r := New(Options{})
	s, err := r.FormSchema(reflect.TypeFor[formBody](), Request, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s["$ref"]; !ok {
		t.Fatalf("a struct body is a reference to its component: %v", s)
	}
	anon := reflect.TypeFor[UploadNote]().Field(0).Type
	if _, err := r.FormSchema(anon, Request, reflect.TypeFor[UploadNote](), nil); err != nil {
		t.Fatal(err)
	}
	comps, err := r.Components()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"additionalProperties":false,"properties":{"name":{"minLength":1,"type":"string"},"page":{"format":"int64","type":"integer"},"tags":{"items":{"type":"string"},"type":"array"}},"required":["name","tags"],"type":"object"}`
	if got := asJSON(comps["formBody"]); got != want {
		t.Fatalf("%s\nwant %s", got, want)
	}
	if _, ok := comps["UploadNoteForm"]; !ok {
		t.Fatalf("an anonymous Form struct is named after its Input with Form appended: %v", comps)
	}
}

func TestAnUnsignedIntegersOneofIsDocumentedAsNumbers(t *testing.T) {
	type ported struct {
		Port uint16   `validate:"oneof=80 443"`
		List []uint64 `validate:"dive,oneof=1 2"`
	}
	got := asJSON(schemaOf[ported](t, Request))
	for _, want := range []string{`"enum":[80,443]`, `"enum":[1,2]`} {
		if !strings.Contains(got, want) {
			t.Errorf("want %s in %s", want, got)
		}
	}
}
