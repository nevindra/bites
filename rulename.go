package bites

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/nevindra/bites/internal/wire"
)

// A rule is a method of a fixed name that Registration reads on a type an Input reaches (ADR 0021,
// ADR 0041, ADR 0042): a misspelled one would be ignored, and the bound, the default or the wire
// name its author meant would be missing in silence. So a method one edit from a rule's name
// (Lenght, Item, Defualts) with the rule's shape is refused, saying which rule it is near.

// ruleShape is the shape of a rule method's results; every rule takes no argument.
type ruleShape uint8

const (
	shapePair   ruleShape = iota // two numbers: Length, Range, Items, Members
	shapeNumber                  // one number: MultipleOf, ExclusiveMin, ExclusiveMax, MaxSize
	shapeBool                    // Unique
	shapeString                  // Pattern, Format, Discriminator
	shapeError                   // Check, Validate
	shapeList                    // Values, ServerOnly, DeprecatedFields, Accept
	shapeMap                     // Descriptions (and the retired WireNames and Defaults)
	shapeStruct                  // JSONSchema
	shapeAny                     // Example
)

// ruleMethods is every rule method a type an Input reaches may declare, with its shape.
var ruleMethods = map[string]ruleShape{
	"Length": shapePair, "Range": shapePair, "Items": shapePair, "Members": shapePair,
	"MultipleOf": shapeNumber, "ExclusiveMin": shapeNumber, "ExclusiveMax": shapeNumber, "MaxSize": shapeNumber,
	"Unique":  shapeBool,
	"Pattern": shapeString, "Format": shapeString, "Discriminator": shapeString,
	"Check": shapeError, "Validate": shapeError,
	"Values": shapeList, "ServerOnly": shapeList, "DeprecatedFields": shapeList, "Accept": shapeList,
	"Descriptions": shapeMap,
	"JSONSchema":   shapeStruct,
	"Example":      shapeAny,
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
	if mt.NumIn() != 1 {
		return false
	}
	numeric := func(t reflect.Type) bool {
		return t.Kind() >= reflect.Int && t.Kind() <= reflect.Float64
	}
	if s == shapePair {
		return mt.NumOut() == 2 && numeric(mt.Out(0)) && numeric(mt.Out(1))
	}
	if mt.NumOut() != 1 {
		return false
	}
	out := mt.Out(0)
	switch s {
	case shapeNumber:
		return numeric(out)
	case shapeBool:
		return out.Kind() == reflect.Bool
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
	return true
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
		if editDistance(name, r) == 1 && ruleMethods[r].fits(mt) {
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
			if err := retiredRuleOf(t, goPath); err != nil {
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

// retiredRules are the rule methods an earlier version read and this one does not, each with what
// says it now (decisions D1, D2): a type that still declares one would lose its rule in silence.
var retiredRules = map[string]string{
	"CommaSeparated": `a list sent as one comma-separated value is a field tagged query:"tags,comma" (or header:"X-Tags,comma")`,
	"Dimensions":     `an image's pixel bounds are the FormFile field's validate:"width=64-4096,height=64-4096"`,
}

// retiredRuleOf refuses a method of t named in retiredRules.
func retiredRuleOf(t reflect.Type, goPath string) error {
	pt := reflect.PointerTo(t)
	for _, name := range slices.Sorted(maps.Keys(retiredRules)) {
		if _, ok := pt.MethodByName(name); ok {
			return refusalf("%s: %s has a method %s, which bites no longer reads: %s", goPath, typeLabel(t), name, retiredRules[name])
		}
	}
	return nil
}

// refuseRetiredInputMethods refuses a WireNames or Defaults method on the Input t, on a struct it
// embeds whose fields join it, or on its Form: a field names itself with its source or form tag
// and states its default with a default tag, so either method would be read by nothing.
func refuseRetiredInputMethods(t reflect.Type, label string) error {
	check := func(t reflect.Type, goPath string) error {
		pt := reflect.PointerTo(t)
		if m, ok := pt.MethodByName("WireNames"); ok && shapeMap.fits(m.Type) {
			return refusalf("%s has a WireNames method, which bites no longer reads: the name a client sends is written on the field, as `query:\"page_size\"`, `header:\"X-Token\"` or, in a Form, `form:\"page_size\"`", goPath)
		}
		if m, ok := pt.MethodByName("Defaults"); ok && shapeMap.fits(m.Type) {
			return refusalf("%s has a Defaults method, which bites no longer reads: a default is a tag on the field, as `query:\"limit\" default:\"50\"`", goPath)
		}
		return nil
	}
	if err := check(t, label); err != nil {
		return err
	}
	for i := range t.NumField() {
		f := t.Field(i)
		path := label + "." + f.Name
		switch {
		case f.Anonymous && f.Type.Kind() == reflect.Struct && holdsSources(f.Type):
			if err := refuseRetiredInputMethods(f.Type, path); err != nil {
				return err
			}
		case f.Name == "Form" && f.Type.Kind() == reflect.Struct:
			if err := check(f.Type, path); err != nil {
				return err
			}
		}
	}
	return nil
}
