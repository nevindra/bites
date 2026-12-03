package bites

import (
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
	shapeBool                    // Unique, CommaSeparated
	shapeString                  // Pattern, Format, Discriminator
	shapeError                   // Check, Validate
	shapeList                    // Values, ServerOnly, DeprecatedFields, Accept
	shapeMap                     // WireNames, Defaults, Descriptions
	shapeStruct                  // JSONSchema, Dimensions
	shapeAny                     // Example
)

// ruleMethods is every rule method a type an Input reaches may declare, with its shape.
var ruleMethods = map[string]ruleShape{
	"Length": shapePair, "Range": shapePair, "Items": shapePair, "Members": shapePair,
	"MultipleOf": shapeNumber, "ExclusiveMin": shapeNumber, "ExclusiveMax": shapeNumber, "MaxSize": shapeNumber,
	"Unique": shapeBool, "CommaSeparated": shapeBool,
	"Pattern": shapeString, "Format": shapeString, "Discriminator": shapeString,
	"Check": shapeError, "Validate": shapeError,
	"Values": shapeList, "ServerOnly": shapeList, "DeprecatedFields": shapeList, "Accept": shapeList,
	"WireNames": shapeMap, "Defaults": shapeMap, "Descriptions": shapeMap,
	"JSONSchema": shapeStruct, "Dimensions": shapeStruct,
	"Example": shapeAny,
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
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if isSectionName(f.Name) || (f.Anonymous && f.Type.Kind() == reflect.Struct && sectionsHeld(f.Type)) {
			if err := walk(f.Type, label+"."+f.Name); err != nil {
				return err
			}
		}
	}
	return nil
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

// refuseMisplacedSectionRules refuses a WireNames or Defaults method on the Input t itself: both
// are read on a section's own type, and a method on the Input would be ignored. An inline section,
// Query struct{ ... }, cannot carry a method, so the refusal says to name the section's type.
func refuseMisplacedSectionRules(t reflect.Type, label string) error {
	pt := reflect.PointerTo(t)
	for _, name := range []string{"Defaults", "WireNames"} {
		if m, ok := pt.MethodByName(name); ok && shapeMap.fits(m.Type) {
			return refusalf("%s has a %s method, but %s is read on a section's own type, and the Input is not one: declare the section as a named type (type listQuery struct{ ... }, then Query listQuery) and give that type the method, since an inline Query struct{ ... } cannot carry a method", label, name, name)
		}
	}
	return nil
}

// sectionsHeld reports whether the struct t holds a section, through its own embedded structs too.
func sectionsHeld(t reflect.Type) bool {
	has, _ := sectionsOf(t)
	return has
}
