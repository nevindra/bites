package bites

import (
	"reflect"
	"slices"
	"strings"

	"github.com/nevindra/bites/internal/wire"
)

// A rule is a method of a fixed name that Registration reads on a type an Input reaches (ADR 0021,
// ADR 0041, ADR 0042): a misspelled one would be ignored in silence. So a method one edit from a
// rule's name (Validat, Descriptons) with the rule's shape is refused, saying which rule it is
// near.

// ruleShape is the shape of a rule method's results; every rule takes no argument.
type ruleShape uint8

const (
	shapeString ruleShape = iota // Discriminator
	shapeError                   // Validate
	shapeList                    // DeprecatedFields
	shapeMap                     // Descriptions
	shapeStruct                  // JSONSchema
)

// ruleMethods is every rule method a type an Input reaches may declare, with its shape.
var ruleMethods = map[string]ruleShape{
	"Discriminator":    shapeString,
	"Validate":         shapeError,
	"DeprecatedFields": shapeList,
	"Descriptions":     shapeMap,
	"JSONSchema":       shapeStruct,
}

// ruleNames is ruleMethods' names in order, so a method near two rules is told the first.
var ruleNames = slices.Sorted(func(yield func(string) bool) {
	for n := range ruleMethods {
		if !yield(n) {
			return
		}
	}
})

// fits reports whether a method of type mt (receiver first) has the shape s.
func (s ruleShape) fits(mt reflect.Type) bool {
	if mt.NumIn() != 1 || mt.NumOut() != 1 {
		return false
	}
	out := mt.Out(0)
	switch s {
	case shapeString:
		return out.Kind() == reflect.String
	case shapeError:
		return out == reflect.TypeFor[error]()
	case shapeList:
		return out.Kind() == reflect.Slice
	case shapeMap:
		return out.Kind() == reflect.Map
	case shapeStruct:
		return out.Kind() == reflect.Struct
	}
	return false
}

// nearRule is the rule whose name name is one edit from, a swap of two neighbours counting as
// one, when the method's type mt has that rule's shape. A rule's own name is no near name.
func nearRule(name string, mt reflect.Type) (string, bool) {
	if _, ok := ruleMethods[name]; ok {
		return "", false
	}
	for _, r := range ruleNames {
		if d := len(name) - len(r); d < -1 || d > 1 {
			continue
		}
		if wire.EditDistance(name, r) == 1 && ruleMethods[r].fits(mt) {
			return r, true
		}
	}
	return "", false
}

// refuseNearRuleNames refuses a method one edit from a rule's name, with the rule's shape, on the
// Input t or on any type its sections reach: their fields, list elements, map keys and values, and
// what an Opt, a Null or a RawJSON holds. The core's own types are not read, since their methods
// are known; what they hold is.
func refuseNearRuleNames(t reflect.Type, label string) error {
	seen := map[reflect.Type]bool{}
	var walk func(t reflect.Type, goPath string) error
	walk = func(t reflect.Type, goPath string) error {
		if seen[t] {
			return nil
		}
		seen[t] = true
		own := t.PkgPath() == wire.PublicPath || strings.HasPrefix(t.PkgPath(), wire.PublicPath+"/internal/")
		if t.Name() != "" && !own {
			if err := nearRuleOf(t, goPath); err != nil {
				return err
			}
		}
		if k, elem, _, _ := wire.PresenceOf(t); k != wire.None {
			return walk(elem, goPath)
		}
		if elem, ok := wire.RawJSONOf(t); ok {
			return walk(elem, goPath)
		}
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			return walk(t.Elem(), goPath)
		case reflect.Map:
			if err := walk(t.Key(), goPath); err != nil {
				return err
			}
			return walk(t.Elem(), goPath)
		case reflect.Struct:
			for i := range t.NumField() {
				f := t.Field(i)
				if !f.IsExported() && !own {
					continue
				}
				if own && strings.HasPrefix(f.Type.PkgPath(), wire.PublicPath+"/internal/") {
					continue
				}
				path := goPath + "." + f.Name
				if f.Anonymous || own {
					path = goPath
				}
				if err := walk(f.Type, path); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := nearRuleOf(t, label); err != nil {
		return err
	}
	seen[t] = true
	var fields func(t reflect.Type, goPath string) error
	fields = func(t reflect.Type, goPath string) error {
		for i := range t.NumField() {
			f := t.Field(i)
			path := goPath + "." + f.Name
			if f.Anonymous && f.Type.Kind() == reflect.Struct && holdsSources(f.Type) {
				if err := nearRuleOf(f.Type, path); err != nil {
					return err
				}
				seen[f.Type] = true
				if err := fields(f.Type, path); err != nil {
					return err
				}
				continue
			}
			if !f.IsExported() {
				continue
			}
			read := f.Name == "Body" || f.Name == "Form"
			for _, k := range sourceKeys {
				if _, ok := f.Tag.Lookup(k); ok {
					read = true
				}
			}
			if !read {
				continue
			}
			if err := walk(f.Type, path); err != nil {
				return err
			}
		}
		return nil
	}
	return fields(t, label)
}

// nearRuleOf refuses the first method of t, in name order, that nearRule finds.
func nearRuleOf(t reflect.Type, goPath string) error {
	pt := reflect.PointerTo(t)
	for i := range pt.NumMethod() {
		m := pt.Method(i)
		if r, ok := nearRule(m.Name, m.Type); ok {
			return refusalf("%s: %s has a method %s, one edit from the rule %s, which Registration reads and would not find; did you mean %s? Rename it %s if it states the rule, or give it a name that is not one edit from a rule's if it means something else", goPath, typeLabel(t), m.Name, r, r, r)
		}
	}
	return nil
}
