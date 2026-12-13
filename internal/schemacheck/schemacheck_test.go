package schemacheck

import (
	"strings"
	"testing"
)

const doc = `{"openapi":"3.1.0","paths":{},"components":{"schemas":{
 "Node":{"type":"object","properties":{"next":{"anyOf":[{"$ref":"#/components/schemas/Node"},{"type":"null"}]},"n":{"type":"integer","format":"int32"}},"required":["n"]},
 "Cat":{"type":"object","properties":{"kind":{"type":"string","const":"cat"},"lives":{"type":"integer","minimum":0}},"required":["kind","lives"]}}}}`

func TestAValueIsHeldToEveryKeywordTheDocumentStates(t *testing.T) {
	d, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, schema, value, want string }{
		{"a type", `{"type":"string"}`, `1`, `v: expected string, got a number (1)`},
		{"a nullable type", `{"type":["string","null"]}`, `null`, ``},
		{"an integer written with a fraction", `{"type":"integer"}`, `1.5`, `expected integer`},
		{"a big unsigned integer", `{"type":"integer","maximum":18446744073709551615}`, `18446744073709551615`, ``},
		{"int32", `{"type":"integer","format":"int32"}`, `2147483648`, `32-bit`},
		{"an enum", `{"type":"string","enum":["a","b"]}`, `"c"`, `expected one of "a", "b", got "c"`},
		{"a numeric enum", `{"type":"integer","enum":[1,2]}`, `2`, ``},
		{"date-time", `{"type":"string","format":"date-time"}`, `"yesterday"`, `expected the format date-time`},
		{"date", `{"type":"string","format":"date"}`, `"2026-02-30"`, `expected the format date`},
		{"uuid", `{"type":"string","format":"uuid"}`, `"x"`, `expected the format uuid`},
		{"email", `{"type":"string","format":"email"}`, `""`, `expected the format email`},
		{"uri", `{"type":"string","format":"uri"}`, `"/a"`, `expected the format uri`},
		{"a pattern", `{"type":"string","pattern":"^a+$"}`, `"b"`, `matching ^a+$`},
		{"lengths in characters", `{"type":"string","maxLength":2}`, `"éé"`, ``},
		{"minLength", `{"type":"string","minLength":1}`, `""`, `at least 1 characters`},
		{"minimum", `{"type":"number","minimum":1}`, `0.5`, `at least 1`},
		{"exclusiveMaximum", `{"type":"number","exclusiveMaximum":1}`, `1`, `less than 1`},
		{"multipleOf", `{"type":"number","multipleOf":0.01}`, `0.29`, ``},
		{"base64", `{"type":"string","contentEncoding":"base64"}`, `"!"`, `base64`},
		{"minItems", `{"type":"array","minItems":1}`, `[]`, `at least 1 items`},
		{"an item", `{"type":"array","items":{"type":"integer"}}`, `[1,"2"]`, `v[1]: expected integer`},
		{"uniqueItems", `{"type":"array","uniqueItems":true}`, `[1,1.0]`, `twice`},
		{"required", `{"type":"object","required":["a"]}`, `{}`, `the required member "a" is missing`},
		{"no other members", `{"type":"object","additionalProperties":false,"properties":{"a":{}}}`, `{"a":1,"b":2}`, `v.b: the schema has no such member`},
		{"a map's values", `{"type":"object","additionalProperties":{"type":"string"}}`, `{"k":1}`, `v.k: expected string`},
		{"propertyNames", `{"type":"object","propertyNames":{"enum":["a"]}}`, `{"b":1}`, `the member's name`},
		{"a recursive reference", `{"$ref":"#/components/schemas/Node"}`, `{"n":1,"next":{"n":"x","next":null}}`, `v.next.n: expected integer`},
		{"a reference to nothing", `{"$ref":"#/components/schemas/Gone"}`, `1`, `names nothing`},
		{"oneOf fits one", `{"oneOf":[{"type":"string"},{"type":"integer"}]}`, `1`, ``},
		{"oneOf fits none", `{"oneOf":[{"type":"string"},{"type":"boolean"}]}`, `1`, `expected`},
		{"a discriminator", `{"oneOf":[{"$ref":"#/components/schemas/Cat"}],"discriminator":{"propertyName":"kind","mapping":{"cat":"#/components/schemas/Cat"}}}`, `{"kind":"cat","lives":-1}`, `v.lives: expected a number of at least 0`},
		{"an unknown discriminator", `{"oneOf":[],"discriminator":{"propertyName":"kind","mapping":{"cat":"#/components/schemas/Cat"}}}`, `{"kind":"dog"}`, `v.kind: expected one of "cat", got "dog"`},
		{"allOf", `{"allOf":[{"type":"object","required":["a"]},{"type":"object","required":["b"]}]}`, `{"a":1}`, `"b" is missing`},
		{"an empty schema", `{}`, `[1,null]`, ``},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, err := Decode([]byte(c.schema))
			if err != nil {
				t.Fatal(err)
			}
			v, err := Decode([]byte(c.value))
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(d.Validate(s.(map[string]any), v, "v"), "; ")
			if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
				t.Errorf("Validate(%s, %s) = %q, want %q", c.schema, c.value, got, c.want)
			}
		})
	}
}
