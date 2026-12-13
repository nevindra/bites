package wire

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// CSVOf reports whether t is read as one comma-separated value, `?stage=won,lost` (ADR 0042): a
// named slice type whose CommaSeparated method, func() bool, returns true. The rule is a method,
// as Items and Unique are, so an application's own named type states it and nothing is inherited
// from a marker type. A method of that name with another signature, one that returns false, or one
// on a type that is not a slice (a struct's method is the domain's own) is an error, so that the
// wire format of a list never changes in silence.
func CSVOf(t reflect.Type) (bool, error) {
	if t.Name() == "" {
		return false, nil
	}
	m, ok := methodOf(t, "CommaSeparated")
	if !ok {
		return false, nil
	}
	if t.Kind() == reflect.Struct {
		return false, nil
	}
	if !isUniqueSig(m.Type) {
		return false, fmt.Errorf("%s has a CommaSeparated method, so it says it is read as one comma-separated value, but CommaSeparated must be func() bool: rename the method if it means something else", PublicName(t))
	}
	if t.Kind() != reflect.Slice {
		return false, fmt.Errorf("%s has a CommaSeparated method, but CommaSeparated says a list is sent as one value: it is read on a named slice type, and %s is a %s", PublicName(t), PublicName(t), t.Kind())
	}
	if !m.Func.Call([]reflect.Value{reflect.New(t)})[0].Bool() {
		return false, fmt.Errorf("%s.CommaSeparated returns false, which states nothing: drop the method, since a list is read from repeated keys unless CommaSeparated returns true", PublicName(t))
	}
	return true, nil
}

// PublicName is t as the application writes it: a type of this package that this tree's own tests
// use in place of the root package's twin is named as that twin, so wire.Opt[int64] is named
// bites.Opt[int64] in a message.
func PublicName(t reflect.Type) string {
	// Only this package's own types are renamed: an application may have a package named wire too.
	switch {
	case t.Name() == "":
		switch t.Kind() {
		case reflect.Pointer:
			return "*" + PublicName(t.Elem())
		case reflect.Slice:
			return "[]" + PublicName(t.Elem())
		case reflect.Array:
			return "[" + strconv.Itoa(t.Len()) + "]" + PublicName(t.Elem())
		case reflect.Map:
			return "map[" + PublicName(t.Key()) + "]" + PublicName(t.Elem())
		}
		return t.String()
	}
	// The type arguments of a generic name are written with their full import path.
	name := strings.ReplaceAll(t.String(), wirePkgPath+".", "bites.")
	if t.PkgPath() == wirePkgPath {
		name = "bites." + strings.TrimPrefix(name, "wire.")
	}
	return name
}
