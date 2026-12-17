// Package schemacheck holds a value of a response to the schema an OpenAPI 3.1 document states
// for it, for the keywords bites writes (ADR 0126). It is what bitetest checks answers with, and
// is not a general JSON Schema validator: a keyword bites never writes is not read.
package schemacheck

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nevindra/bites/internal/wire"
)

// maxViolations is how many violations one value reports.
const maxViolations = 8

// Document is a parsed OpenAPI document. It is safe for concurrent use.
type Document struct {
	root     map[string]any
	patterns sync.Map // pattern -> *regexp.Regexp, nil when Go cannot compile it
}

// FromRoot wraps an already-built in-memory OpenAPI document or components root map without
// JSON serialization or parsing. The map must not be mutated after this call.
func FromRoot(root map[string]any) *Document {
	return &Document{root: root}
}

// Parse reads the JSON of a document, keeping numbers as written.
func Parse(b []byte) (*Document, error) {
	v, err := Decode(b)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the document is not an object")
	}
	return &Document{root: m}, nil
}

// Decode reads one JSON value, keeping a number as a json.Number, and refuses anything after it.
func Decode(b []byte) (any, error) {
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, fmt.Errorf("there is more after the JSON value")
	}
	return v, nil
}

// Operation is the operation of method under the path template, or nil.
func (d *Document) Operation(method, template string) map[string]any {
	paths, _ := d.root["paths"].(map[string]any)
	item, _ := paths[template].(map[string]any)
	op, _ := item[strings.ToLower(method)].(map[string]any)
	return op
}

// Deref follows the $ref of m, a schema or a response of the document, to what it names.
func (d *Document) Deref(m map[string]any) map[string]any {
	for range 32 {
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		var at any = d.root
		for part := range strings.SplitSeq(strings.TrimPrefix(ref, "#/"), "/") {
			switch obj := at.(type) {
			case map[string]any:
				at = obj[part]
			case map[string]map[string]any:
				at = obj[part]
			default:
				at = nil
			}
		}
		next, ok := at.(map[string]any)
		if !ok {
			return m
		}
		m = next
	}
	return m
}

// Validate returns how v, a value Decode read, differs from schema, each as "path: what", with
// path the location of the value under root (body.items[2].status). No result means it fits.
func (d *Document) Validate(schema map[string]any, v any, root string) []string {
	var out []string
	d.check(schema, v, root, &out, 0)
	if len(out) > maxViolations {
		out = append(out[:maxViolations], "and more")
	}
	return out
}

func (d *Document) check(s map[string]any, v any, path string, out *[]string, depth int) {
	if len(*out) > maxViolations || depth > 64 || len(s) == 0 {
		return
	}
	fail := func(format string, args ...any) {
		*out = append(*out, path+": "+fmt.Sprintf(format, args...))
	}
	if _, ok := s["$ref"]; ok {
		target := d.Deref(s)
		if _, still := target["$ref"]; still {
			fail("the document's reference %v names nothing", s["$ref"])
			return
		}
		d.check(target, v, path, out, depth+1)
		return
	}
	if all, ok := s["allOf"].([]any); ok {
		for _, sub := range all {
			m, _ := sub.(map[string]any)
			d.check(m, v, path, out, depth+1)
		}
	}
	if alts, ok := s["anyOf"].([]any); ok {
		d.alternatives(alts, v, path, out, depth)
	}
	if alts, ok := s["oneOf"].([]any); ok {
		if disc, ok := s["discriminator"].(map[string]any); ok {
			d.discriminated(disc, v, path, out, depth)
		} else {
			// Two answers of one status may overlap (a response's object accepts members it does
			// not list), so a value that fits one of them or more is held to be of the union.
			d.alternatives(alts, v, path, out, depth)
		}
	}
	if types := typesOf(s); types != nil && !slices.ContainsFunc(types, func(t string) bool { return isType(v, t) }) {
		fail("expected %s, got %s", strings.Join(types, " or "), describe(v))
		return
	}
	if c, ok := s["const"]; ok && !equal(c, v) {
		fail("expected the constant %s, got %s", show(c), show(v))
	}
	if enum, ok := s["enum"].([]any); ok && !slices.ContainsFunc(enum, func(e any) bool { return equal(e, v) }) {
		names := make([]string, len(enum))
		for i, e := range enum {
			names[i] = show(e)
		}
		fail("expected one of %s, got %s", strings.Join(names, ", "), show(v))
	}
	switch x := v.(type) {
	case string:
		d.checkString(s, x, fail)
	case json.Number:
		checkNumber(s, x, fail)
	case []any:
		d.checkArray(s, x, path, out, depth, fail)
	case map[string]any:
		d.checkObject(s, x, path, out, depth, fail)
	}
}

// alternatives passes v when it fits one of alts, and else reports the nearest one.
func (d *Document) alternatives(alts []any, v any, path string, out *[]string, depth int) {
	var nearest []string
	for _, sub := range alts {
		m, _ := sub.(map[string]any)
		var errs []string
		d.check(m, v, path, &errs, depth+1)
		if len(errs) == 0 {
			return
		}
		// A null alternative says nothing about a value that is not null.
		if t, _ := m["type"].(string); t == "null" && v != nil {
			continue
		}
		if nearest == nil || len(errs) < len(nearest) {
			nearest = errs
		}
	}
	if nearest == nil {
		nearest = []string{path + ": fits no alternative of the schema, got " + describe(v)}
	}
	*out = append(*out, nearest...)
}

func (d *Document) discriminated(disc map[string]any, v any, path string, out *[]string, depth int) {
	name, _ := disc["propertyName"].(string)
	mapping, _ := disc["mapping"].(map[string]any)
	obj, ok := v.(map[string]any)
	if !ok {
		*out = append(*out, path+": expected an object with the member "+name+", got "+describe(v))
		return
	}
	tag, _ := obj[name].(string)
	ref, ok := mapping[tag].(string)
	if !ok {
		tags := make([]string, 0, len(mapping))
		for t := range mapping {
			tags = append(tags, strconv.Quote(t))
		}
		slices.Sort(tags)
		*out = append(*out, fmt.Sprintf("%s.%s: expected one of %s, got %s", path, name, strings.Join(tags, ", "), show(obj[name])))
		return
	}
	d.check(map[string]any{"$ref": ref}, v, path, out, depth+1)
}

func typesOf(s map[string]any) []string {
	switch t := s["type"].(type) {
	case string:
		return []string{t}
	case []string:
		return t
	case []any:
		var out []string
		for _, x := range t {
			if n, ok := x.(string); ok {
				out = append(out, n)
			}
		}
		return out
	}
	return nil
}

func isType(v any, t string) bool {
	switch x := v.(type) {
	case nil:
		return t == "null"
	case bool:
		return t == "boolean"
	case string:
		return t == "string"
	case json.Number:
		if t == "number" {
			return true
		}
		r, ok := new(big.Rat).SetString(x.String())
		return t == "integer" && ok && r.IsInt()
	case []any:
		return t == "array"
	case map[string]any:
		return t == "object"
	}
	return false
}

func describe(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean (" + show(v) + ")"
	case string:
		return "a string (" + show(v) + ")"
	case json.Number:
		return "a number (" + show(v) + ")"
	case []any:
		return "an array"
	}
	return "an object"
}

// show is v as JSON, cut short.
func show(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	if r := []rune(string(b)); len(r) > 80 {
		return string(r[:80]) + "..."
	}
	return string(b)
}

func equal(a, b any) bool {
	if x, ok1 := rat(a); ok1 {
		if y, ok2 := rat(b); ok2 {
			return x.Cmp(y) == 0
		}
		return false
	}
	switch av := a.(type) {
	case nil, bool, string:
		return a == b
	case []any:
		bv, ok := b.([]any)
		return ok && slices.EqualFunc(av, bv, equal)
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k, x := range av {
			y, ok := bv[k]
			if !ok || !equal(x, y) {
				return false
			}
		}
		return true
	}
	return false
}

func rat(v any) (*big.Rat, bool) {
	switch n := v.(type) {
	case json.Number:
		return new(big.Rat).SetString(n.String())
	case int:
		return new(big.Rat).SetInt64(int64(n)), true
	case int64:
		return new(big.Rat).SetInt64(n), true
	case uint64:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(n)), true
	case float64:
		r := new(big.Rat).SetFloat64(n)
		return r, r != nil
	}
	return nil, false
}

func checkNumber(s map[string]any, n json.Number, fail func(string, ...any)) {
	x, ok := new(big.Rat).SetString(n.String())
	if !ok {
		return
	}
	bound := func(key string, bad func(int) bool, words string) {
		if b, ok := rat(s[key]); ok && bad(x.Cmp(b)) {
			fail("expected a number %s %s, got %s", words, s[key], n)
		}
	}
	bound("minimum", func(c int) bool { return c < 0 }, "of at least")
	bound("maximum", func(c int) bool { return c > 0 }, "of at most")
	bound("exclusiveMinimum", func(c int) bool { return c <= 0 }, "greater than")
	bound("exclusiveMaximum", func(c int) bool { return c >= 0 }, "less than")
	if m, ok := rat(s["multipleOf"]); ok && m.Sign() != 0 && !new(big.Rat).Quo(x, m).IsInt() {
		fail("expected a multiple of %s, got %s", s["multipleOf"], n)
	}
	if f, _ := s["format"].(string); f == "int32" && x.IsInt() && (!x.Num().IsInt64() || x.Num().Int64() < -1<<31 || x.Num().Int64() > 1<<31-1) {
		fail("expected a 32-bit integer, got %s", n)
	}
}

func intKeyword(s map[string]any, key string) (int, bool) {
	r, ok := rat(s[key])
	if !ok || !r.IsInt() {
		return 0, false
	}
	return int(r.Num().Int64()), true
}

func (d *Document) checkString(s map[string]any, x string, fail func(string, ...any)) {
	n := utf8.RuneCountInString(x)
	if m, ok := intKeyword(s, "minLength"); ok && n < m {
		fail("expected at least %d characters, got %d (%s)", m, n, show(x))
	}
	if m, ok := intKeyword(s, "maxLength"); ok && n > m {
		fail("expected at most %d characters, got %d", m, n)
	}
	if p, ok := s["pattern"].(string); ok {
		if re := d.pattern(p); re != nil && !re.MatchString(x) {
			fail("expected a string matching %s, got %s", p, show(x))
		}
	}
	if f, ok := s["format"].(string); ok {
		if rule := wire.FormatRuleNamed(f); rule != nil && !rule.OK(x) {
			fail("expected the format %s, got %s", f, show(x))
		}
	}
	if s["contentEncoding"] == "base64" {
		if _, err := base64.StdEncoding.DecodeString(x); err != nil {
			fail("expected base64, got %s", show(x))
		}
	}
}

func (d *Document) pattern(p string) *regexp.Regexp {
	if v, ok := d.patterns.Load(p); ok {
		re, _ := v.(*regexp.Regexp)
		return re
	}
	re, err := regexp.Compile(p)
	if err != nil {
		re = nil // a pattern of another dialect, which a registered JSONSchema may hold, is not checked
	}
	d.patterns.Store(p, re)
	return re
}

func (d *Document) checkArray(s map[string]any, x []any, path string, out *[]string, depth int, fail func(string, ...any)) {
	if m, ok := intKeyword(s, "minItems"); ok && len(x) < m {
		fail("expected at least %d items, got %d", m, len(x))
	}
	if m, ok := intKeyword(s, "maxItems"); ok && len(x) > m {
		fail("expected at most %d items, got %d", m, len(x))
	}
	if s["uniqueItems"] == true {
		for i := range x {
			if slices.ContainsFunc(x[:i], func(y any) bool { return equal(x[i], y) }) {
				fail("expected no value twice, got %s twice", show(x[i]))
				break
			}
		}
	}
	if items, ok := s["items"].(map[string]any); ok {
		for i, e := range x {
			d.check(items, e, path+"["+strconv.Itoa(i)+"]", out, depth+1)
		}
	}
}

func (d *Document) checkObject(s map[string]any, x map[string]any, path string, out *[]string, depth int, fail func(string, ...any)) {
	if m, ok := intKeyword(s, "minProperties"); ok && len(x) < m {
		fail("expected at least %d members, got %d", m, len(x))
	}
	if m, ok := intKeyword(s, "maxProperties"); ok && len(x) > m {
		fail("expected at most %d members, got %d", m, len(x))
	}
	switch req := s["required"].(type) {
	case []any:
		for _, r := range req {
			if name, ok := r.(string); ok {
				if _, have := x[name]; !have {
					fail("the required member %q is missing", name)
				}
			}
		}
	case []string:
		for _, name := range req {
			if _, have := x[name]; !have {
				fail("the required member %q is missing", name)
			}
		}
	}
	props, _ := s["properties"].(map[string]any)
	names, _ := s["propertyNames"].(map[string]any)
	keys := make([]string, 0, len(x))
	for k := range x {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		at := path + "." + k
		if names != nil {
			d.check(names, k, at+" (the member's name)", out, depth+1)
		}
		if p, ok := props[k].(map[string]any); ok {
			d.check(p, x[k], at, out, depth+1)
			continue
		}
		if _, ok := props[k]; ok {
			continue
		}
		switch add := s["additionalProperties"].(type) {
		case bool:
			if !add {
				*out = append(*out, at+": the schema has no such member and allows no others")
			}
		case map[string]any:
			d.check(add, x[k], at, out, depth+1)
		}
	}
}
