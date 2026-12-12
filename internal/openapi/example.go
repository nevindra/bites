package openapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"strconv"

	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/wire"
)

// ExampleError is an example tag that cannot be used: its text is not a value of the field's
// type, or the field's own rules refuse it (ADR 0020). Field is the field's Go path.
type ExampleError struct {
	Field  string
	Text   string
	Reason string
}

func (e *ExampleError) Error() string {
	return e.Field + ": example:" + strconv.Quote(e.Text) + " " + e.Reason
}

// WithRules returns s, the schema of a field of type t, with what the field's rule tags say
// stated beside it (ADR 0021): the bounds, the pattern, the count and the unique rule of a request
// (m is Request or RequestOpen; a response is not checked, so it states none of these), and in
// every mode the format, the enum, readOnly and the example. s is not modified. goPath names the
// field in an ExampleError. text says the field is a path, query, header, cookie or Form value,
// whose example is decoded as a client would send it; a Body member's is JSON, or the text itself
// for a member written as a JSON string.
func (r *Registry) WithRules(s Schema, goPath string, t reflect.Type, rules *wire.FieldRules, m Mode, text bool) (Schema, error) {
	if rules.IsZero() {
		return s, nil
	}
	out := maps.Clone(s)
	if out == nil {
		out = Schema{}
	}
	inner := t
	for {
		k, elem, _, _ := wire.PresenceOf(inner)
		if k == wire.None {
			break
		}
		inner = elem
	}
	if err := r.addRules(out, inner, rules, m); err != nil {
		return nil, err
	}
	if rules.ReadOnly {
		out["readOnly"] = true
	}
	if rules.HasExample {
		v, err := r.exampleValue(goPath, t, rules, text)
		if err != nil {
			return nil, err
		}
		out["examples"] = []any{v}
	}
	return out, nil
}

// addRules states rules on s, the schema of a value of t (an Opt's or a Null's T).
func (r *Registry) addRules(s Schema, t reflect.Type, rules *wire.FieldRules, m Mode) error {
	checked := m != Response
	if checked {
		addConstraint(s, rules.Con)
	}
	if f := rules.Con.Fmt; f != nil {
		s["format"] = f.Name
	}
	if rules.Enum != nil {
		vals := make([]any, len(rules.Enum))
		for i, v := range rules.Enum {
			vals[i] = v
			if k := t.Kind(); k >= reflect.Int && k <= reflect.Int64 {
				n, _ := strconv.ParseInt(v, 10, 64)
				vals[i] = n
			} else if k >= reflect.Uint && k <= reflect.Uint64 {
				n, _ := strconv.ParseUint(v, 10, 64)
				vals[i] = n
			}
		}
		if ts, ok := s["type"].([]any); ok && len(ts) == 2 && ts[1] == "null" {
			vals = append(vals, nil)
		}
		s["enum"] = vals
	}
	if checked && rules.Items != nil {
		if it := rules.Items; it.Bounded {
			s["minItems"] = it.Min
			if it.Max != math.MaxInt {
				s["maxItems"] = it.Max
			}
		}
		if rules.Items.Dup != nil {
			s["uniqueItems"] = true
		}
	}
	if checked && rules.Members != nil {
		if rules.Members.Min > 0 {
			s["minProperties"] = rules.Members.Min
		}
		if rules.Members.Max != math.MaxInt {
			s["maxProperties"] = rules.Members.Max
		}
	}
	if rules.Elem != nil {
		key := "items"
		if t.Kind() == reflect.Map {
			key = "additionalProperties"
		}
		if es, ok := s[key].(Schema); ok && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map) {
			es = maps.Clone(es)
			if err := r.addRules(es, t.Elem(), rules.Elem, m); err != nil {
				return err
			}
			s[key] = es
		}
	}
	return nil
}

// addConstraint states a string's length and pattern or a number's bounds and step on s.
func addConstraint(s Schema, c wire.Constraint) {
	switch c.Kind {
	case wire.ConMin:
		if c.NoMin {
			delete(s, "minimum")
		} else {
			s["minimum"] = c.MinInt
		}
		if c.HasMax {
			s["maximum"] = c.MaxInt
		}
		if c.MulInt != 0 {
			s["multipleOf"] = c.MulInt
		}
	case wire.ConFloat:
		lo, hi := c.FloatBounds()
		// An exclusive bound is exclusiveMinimum or exclusiveMaximum, a number, as OpenAPI 3.1
		// (JSON Schema 2020-12) states it.
		minKey, maxKey := "minimum", "maximum"
		if c.ExMin {
			minKey = "exclusiveMinimum"
		}
		if c.ExMax {
			maxKey = "exclusiveMaximum"
		}
		if !math.IsInf(lo, 0) {
			s[minKey] = lo
		}
		if !math.IsInf(hi, 0) {
			s[maxKey] = hi
		}
		if c.MulF != 0 {
			s["multipleOf"] = c.MulF
		}
	case wire.ConLength:
		s["minLength"] = c.MinLen
		if c.MaxLen >= 0 {
			s["maxLength"] = c.MaxLen
		}
	}
	if c.Pat != nil {
		s["pattern"] = c.Pat.Src
	}
}

// exampleValue is the JSON value of a field's example tag, checked against the field's type and
// rules as a request's value would be.
func (r *Registry) exampleValue(goPath string, t reflect.Type, rules *wire.FieldRules, text bool) (any, error) {
	ex := rules.Example
	fail := func(format string, args ...any) (any, error) {
		return nil, &ExampleError{Field: goPath, Text: ex, Reason: fmt.Sprintf(format, args...)}
	}
	if text && t.Kind() != reflect.Slice && t.Kind() != reflect.Map {
		dec, err := wire.CompileTextRules(t, r.opt.Formats, rules)
		if err != nil {
			return fail("cannot be checked: %v", err)
		}
		v := reflect.New(t)
		if err := dec(v.UnsafePointer(), ex); err != nil {
			return fail("is refused by the field's own type or rules: %v: change the example so the field accepts it", err)
		}
		if raw, ok := jsonScalar(ex, t); ok {
			return raw, nil
		}
		return ex, nil
	}
	raw := []byte(ex)
	if r.stringish(t) {
		raw, _ = json.Marshal(ex)
	} else if !json.Valid(raw) {
		return fail("is not JSON, and a Body member that is not a string has its example written as JSON (a number, true, an object or a list)")
	}
	o := r.codecOptions(Request)
	if err := jsoncodec.CheckValue(t, rules, raw, o); err != nil {
		return fail("is refused by the field's own type or rules: %v: change the example so the field accepts it", err)
	}
	return json.RawMessage(raw), nil
}

// jsonScalar is the text of a number or a boolean field's example as the JSON value it is, so
// the document states 20 and not "20".
func jsonScalar(text string, t reflect.Type) (json.RawMessage, bool) {
	for {
		k, elem, _, _ := wire.PresenceOf(t)
		if k == wire.None {
			break
		}
		t = elem
	}
	switch k := t.Kind(); {
	case k == reflect.Bool, k >= reflect.Int && k <= reflect.Uint64, k == reflect.Float32, k == reflect.Float64:
		if json.Valid([]byte(text)) {
			return json.RawMessage(text), true
		}
	}
	return nil, false
}

// stringish reports whether a value of t (an Opt's or a Null's T) is a JSON string on the wire.
func (r *Registry) stringish(t reflect.Type) bool {
	o := r.codecOptions(Request)
	for {
		sh, err := jsoncodec.Describe(t, o, jsoncodec.Decoding)
		if err != nil {
			return false
		}
		switch sh.Kind {
		case jsoncodec.KindOpt, jsoncodec.KindNull:
			t = sh.Elem
			continue
		case jsoncodec.KindString, jsoncodec.KindEnum, jsoncodec.KindUUID, jsoncodec.KindULID, jsoncodec.KindTime,
			jsoncodec.KindDate, jsoncodec.KindText, jsoncodec.KindBytes:
			return true
		case jsoncodec.KindDeclared:
			return sh.Declared.Type == "string"
		}
		return false
	}
}
