package config

import (
	"encoding"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/nevindra/bites"
)

// A leaf is a type read from one piece of text. Its decoder writes into dst (settable) and
// returns an error whose text is a sentence that never holds the text it was given.
type leaf struct {
	dec  func(dst reflect.Value, s string) error
	noun string // "a duration", used when a default is refused
	desc string // the type as an operator reads it, for the usage
}

// decodeError is a sentence for the operator: it never contains the value read.
type decodeError struct{ msg string }

func (e *decodeError) Error() string { return e.msg }

func sentence(s string) error { return &decodeError{s} }

var (
	errInteger  = sentence("expected an integer")
	errNonNeg   = sentence("expected a non-negative integer")
	errBool     = sentence("expected true or false")
	errNumber   = sentence("expected a number")
	errTime     = sentence("expected an RFC 3339 time with an offset")
	errDate     = sentence("expected a date as YYYY-MM-DD")
	errUnmarsh  = sentence("expected a valid value")
	errDuration = sentence("expected a duration such as 5s or 1m30s")
)

var (
	timeType     = reflect.TypeFor[time.Time]()
	durationType = reflect.TypeFor[time.Duration]()
	dateType     = reflect.TypeFor[bites.Date]()
	textUnm      = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// compileLeaf returns the leaf of t, or ok false when t is not a leaf (a struct, a slice, a
// map). A type that cannot be a setting at all is returned as a refusal text.
func compileLeaf(t reflect.Type) (lf *leaf, refusal string) {
	return baseLeaf(t)
}

func baseLeaf(t reflect.Type) (*leaf, string) {
	switch t {
	case timeType:
		return &leaf{noun: "an RFC 3339 time", desc: "time", dec: func(dst reflect.Value, s string) error {
			v, err := time.Parse(time.RFC3339, s)
			if err != nil {
				return errTime
			}
			dst.Set(reflect.ValueOf(v))
			return nil
		}}, ""
	case durationType:
		return &leaf{noun: "a duration", desc: "duration", dec: func(dst reflect.Value, s string) error {
			v, err := time.ParseDuration(s)
			if err != nil {
				return errDuration
			}
			dst.SetInt(int64(v))
			return nil
		}}, ""
	case dateType:
		return &leaf{noun: "a date", desc: "date", dec: func(dst reflect.Value, s string) error {
			v, err := bites.ParseDate(s)
			if err != nil {
				return errDate
			}
			dst.Set(reflect.ValueOf(v))
			return nil
		}}, ""
	}
	if t.Kind() != reflect.Pointer && reflect.PointerTo(t).Implements(textUnm) {
		return &leaf{noun: "a valid value", desc: t.String(), dec: func(dst reflect.Value, s string) error {
			if err := dst.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s)); err != nil {
				if t == keyType {
					// bites.Key's errors name what to write and never hold the text.
					return sentence(strings.TrimPrefix(err.Error(), "bites: "))
				}
				return errUnmarsh
			}
			return nil
		}}, ""
	}
	switch t.Kind() {
	case reflect.String:
		return stringLeaf(t)
	case reflect.Bool:
		return &leaf{noun: "true or false", desc: "bool", dec: func(dst reflect.Value, s string) error {
			switch s {
			case "true", "1":
				dst.SetBool(true)
			case "false", "0":
				dst.SetBool(false)
			default:
				return errBool
			}
			return nil
		}}, ""
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return intLeaf(t)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		bits := t.Bits()
		hi := uint64(math.MaxUint64) >> (64 - bits)
		rangeErr := sentence(fmt.Sprintf("expected an integer between 0 and %d", hi))
		return &leaf{noun: "a non-negative integer", desc: "integer", dec: func(dst reflect.Value, s string) error {
			v, err := strconv.ParseUint(s, 10, bits)
			if err != nil {
				if errors.Is(err, strconv.ErrRange) {
					return rangeErr
				}
				return errNonNeg
			}
			dst.SetUint(v)
			return nil
		}}, ""
	case reflect.Float32, reflect.Float64:
		return floatLeaf(t)
	}
	return nil, ""
}

func stringLeaf(t reflect.Type) (*leaf, string) {
	desc := "string"
	if t != reflect.TypeFor[string]() {
		desc = t.Name()
	}
	return &leaf{noun: "a string", desc: desc, dec: func(dst reflect.Value, s string) error {
		dst.SetString(s)
		return nil
	}}, ""
}

func intLeaf(t reflect.Type) (*leaf, string) {
	bits := t.Bits()
	lo, hi := int64(math.MinInt64)>>(64-bits), int64(math.MaxInt64)>>(64-bits)
	rangeErr := sentence(fmt.Sprintf("expected an integer between %d and %d", lo, hi))
	desc := "integer"
	if t.Name() != "" && t.PkgPath() != "" {
		desc = t.Name()
	}
	return &leaf{noun: "an integer", desc: desc, dec: func(dst reflect.Value, s string) error {
		v, err := strconv.ParseInt(s, 10, bits)
		if err != nil {
			if errors.Is(err, strconv.ErrRange) {
				return rangeErr
			}
			return errInteger
		}
		dst.SetInt(v)
		return nil
	}}, ""
}

func floatLeaf(t reflect.Type) (*leaf, string) {
	bits := t.Bits()
	return &leaf{noun: "a number", desc: "number", dec: func(dst reflect.Value, s string) error {
		if strings.ContainsAny(s, "xX_") {
			return errNumber
		}
		v, err := strconv.ParseFloat(s, bits)
		if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
			return errNumber
		}
		dst.SetFloat(v)
		return nil
	}}, ""
}
