package wire

import (
	"reflect"
	"slices"
	"strings"
)

// Mistakes is every reason one codec plan was refused, so that Registration lists them all at once
// (ADR 0007). The zero value holds none.
type Mistakes []error

func (m Mistakes) Error() string {
	texts := make([]string, len(m))
	for i, err := range m {
		texts[i] = err.Error()
	}
	return strings.Join(texts, "; ")
}

// Add appends err, or each mistake it holds. A nil err adds nothing, and so does one whose text m
// already has: a type reached twice has its mistake once.
func (m *Mistakes) Add(err error) {
	switch e := err.(type) {
	case nil:
	case Mistakes:
		for _, one := range e {
			m.Add(one)
		}
	default:
		text := e.Error()
		if !slices.ContainsFunc(*m, func(have error) bool { return have.Error() == text }) {
			*m = append(*m, e)
		}
	}
}

// Err is m as an error: nil when it is empty, and the one mistake itself when there is one.
func (m Mistakes) Err() error {
	switch len(m) {
	case 0:
		return nil
	case 1:
		return m[0]
	}
	return m
}

// FieldMistake is a mistake of one field of a struct, so that two plans that meet the field (a
// decoder and an encoder, a tag walk and a codec) report it once.
type FieldMistake struct {
	Type  reflect.Type // the struct that declares the field
	Field string       // the field's Go name
	Tag   bool         // the field's tags are refused, not its type
	Cause error
}

func (m *FieldMistake) Error() string { return m.Cause.Error() }

// Unwrap returns the mistake itself.
func (m *FieldMistake) Unwrap() error { return m.Cause }
