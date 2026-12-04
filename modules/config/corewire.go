package config

import (
	"reflect"

	"github.com/nevindra/bites/internal/wire"
)

// This file is the one place the module reads the core's internal package (a kept exception, ADR 0080: the core does not export its rule parser, for one caller). The day the
// core exports what it needs (ADR 0070: a module uses the exported API and nothing else) the
// change is this file and nothing else. What it takes, by name: ParseFieldRules, PlaceConfig,
// FieldRules (with Constraint, Items, Members and their OK, OKString, OKInt, OKFloat, InRangeInt,
// InRangeFloat, FailString methods), RuleMethodRefusal, PresenceOf, UniqueMessage and the tag
// keys. A test holds the import to this file.

// fieldRules is what the rule tags of one field say.
type fieldRules = wire.FieldRules

const (
	conNone  = wire.ConNone
	conMin   = wire.ConMin
	conFloat = wire.ConFloat

	tagDefault = wire.TagDefault

	uniqueMessage = wire.UniqueMessage
)

// ruleTagKeys are the tag keys the core's parser reads.
var ruleTagKeys = []string{wire.TagValidate, wire.TagPattern, wire.TagDefault, wire.TagExample}

// parseRules reads the rule tags of a configuration field with the core's parser.
func parseRules(sf reflect.StructField) (fieldRules, error) {
	return wire.ParseFieldRules(sf, wire.PlaceConfig)
}

// ruleMethodRefusal says why a type may not be a setting, when it still carries a rule in a
// method that is no longer read.
func ruleMethodRefusal(t reflect.Type) error { return wire.RuleMethodRefusal(t) }

// presence says whether t is a bites.Opt (opt) or a bites.Null, and the type it holds.
func presence(t reflect.Type) (opt, null bool, elem reflect.Type) {
	k, el, _, _ := wire.PresenceOf(t)
	return k == wire.Optional, k == wire.Nullable, el
}
