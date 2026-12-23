package wire

import (
	"fmt"
	"reflect"
	"strings"
)

var isZeroerType = reflect.TypeFor[interface{ IsZero() bool }]()

// OmitEmptyMistake is why a field tagged json:",omitempty" is refused where it is written, and ""
// when it is not: its type already says that a value is absent (a pointer, an interface, an Opt,
// a Null), and omitempty would also leave out a value that is there and is written as "", [], {}
// or null. where names the field. kept says the JSON is read back by the framework (a session, a
// sealed value, a Topic's payload), so the value is changed and not only left out of an answer.
func OmitEmptyMistake(where string, f reflect.StructField, kept bool) string {
	tag := f.Tag.Get("json")
	name, opts, _ := strings.Cut(tag, ",")
	if tag == "-" || opts == "" {
		return ""
	}
	omitEmpty := false
	for o := range strings.SplitSeq(opts, ",") {
		omitEmpty = omitEmpty || o == "omitempty"
	}
	if !omitEmpty {
		return ""
	}
	t := f.Type
	presence, _, _, _ := PresenceOf(t)
	if presence == None && t.Kind() != reflect.Pointer && t.Kind() != reflect.Interface {
		return "" // a string, a list, a map: omitempty says what only it can
	}
	omitzero := fmt.Sprintf("write json:%q", name+",omitzero")
	var lost, instead string
	switch {
	case presence == Optional:
		lost = `so one set to a value written as "", [], {} or null is left out like an unset one`
		instead = "drop ,omitempty, since an unset Opt is left out without it"
		if kept {
			lost = `so one set to a value written as "", [], {} or null is not written and reads back unset`
			instead = omitzero + ", which leaves out only an unset one"
		}
	case presence == Nullable:
		lost = `so a null is left out, and so is a value written as "", [], {} or null`
		instead = "drop ,omitempty to write the null, or " + omitzero + " to leave out only the null"
		if kept {
			lost = `so a value written as "", [], {} or null is not written and reads back as null`
			instead = omitzero + ", which leaves out only a null"
		}
	default:
		lost = `so a value written as "", [], {} or null is left out, not only a nil`
		if kept {
			lost = `so a value written as "", [], {} or null is not written and reads back as nil`
		}
		instead = omitzero + ", which leaves out only a nil"
		// omitzero asks an IsZero method where there is one, a *time.Time's among them.
		if t.Implements(isZeroerType) || reflect.PointerTo(t).Implements(isZeroerType) {
			instead = omitzero + ", which leaves out a nil and, since " + PublicName(t) + " has an IsZero method, a value that method calls zero"
			if kept {
				instead = "drop ,omitempty, so every value is written"
			}
		}
	}
	on := "a " + PublicName(t)
	if t.Kind() == reflect.Interface {
		on = "an interface"
	}
	return fmt.Sprintf("%s is tagged ,omitempty on %s, %s: %s", where, on, lost, instead)
}
