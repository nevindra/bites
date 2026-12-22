package config

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// The rule tags of a setting are the tags of an Input's field (ADR 0021, wave 1): the core's
// parser reads default, validate, pattern and example once, at Load (corewire.go), and this file
// checks a decoded value against what it returned, with the sentences the core answers a query
// with.

// bad is one thing wrong with a value: at says where in it ("" for the value, "[2]" for the third
// item of a list, "[key]" for a member of a map), msg what, in words that never hold the value.
type bad struct{ at, msg string }

// fieldRules reads the rule tags of a top-level field into f.
func (c *compiler) fieldRules(f *field, sf reflect.StructField) {
	def, hasDef := sf.Tag.Lookup(tagDefault)
	if f.cplx && hasDef {
		c.fail("field %s has a default tag, but a map or a list of structs is read from a file only, so write its default in a file", f.goPath)
	}
	if f.opt && f.list && hasDef {
		// The core's parser refuses this for any other Opt, but a list's default is kept from it.
		c.fail("field %s: default:%q: a default removes the absence an Opt exists to report; write the list as a plain field, or drop the default", f.goPath, def)
	}
	// Before the rules are parsed: the parser reads min=1s as a mistake in an integer's bound,
	// which sends the author to write a number of nanoseconds.
	if f.rulesDuration(sf.Tag) {
		c.fail("field %s is a time.Duration, whose bounds would be counted in nanoseconds; remove the validate tag and check it in Validate on %s", f.goPath, c.root)
	}
	rsf := sf
	rsf.Tag = ruleTags(sf.Tag, !(f.list && hasDef))
	r, err := parseRules(rsf)
	if err != nil {
		c.fail("field %s: %v", f.goPath, err)
	}
	f.rules = r
	if f.list && hasDef {
		// ParseFieldRules refuses a default on a list, which a request could not share; a setting is
		// read once, and its list default is the comma-separated text the environment takes.
		f.rules.Default, f.rules.HasDefault = def, true
	}
	if hasDef {
		c.setDefault(f, def)
	}
}

// rulesDuration reports whether a tag puts a rule on a time.Duration: any validate or pattern tag
// on one, and on a list of them a rule after dive or a pattern. A rule before dive counts the list.
func (f *field) rulesDuration(tag reflect.StructTag) bool {
	validate, hasValidate := tag.Lookup(tagValidate)
	_, hasPattern := tag.Lookup(tagPattern)
	if f.elem == durationType {
		return hasValidate || hasPattern
	}
	return f.list && f.elem.Elem() == durationType &&
		(hasPattern || slices.Contains(strings.Split(validate, ","), "dive"))
}

// ruleTags rebuilds the tags ParseFieldRules reads, leaving the default out when withDefault is false.
func ruleTags(tag reflect.StructTag, withDefault bool) reflect.StructTag {
	var b strings.Builder
	for _, k := range ruleTagKeys {
		if k == tagDefault && !withDefault {
			continue
		}
		if v, ok := tag.Lookup(k); ok {
			b.WriteString(k + ":" + strconv.Quote(v) + " ")
		}
	}
	return reflect.StructTag(strings.TrimSpace(b.String()))
}

// setDefault reads the default tag of f into f.def, or refuses it at Load: a default its type or
// its own rules refuse is a mistake of the code, not of the deployment.
func (c *compiler) setDefault(f *field, text string) {
	_, errs := f.fromText(text)
	if len(errs) > 0 {
		c.fail("the default of %s, %q, is refused: %s", f.goPath, text, joinBad(errs))
	}
	f.def, f.hasDef = text, true
}

func joinBad(errs []bad) string {
	parts := make([]string, len(errs))
	for i, e := range errs {
		parts[i] = strings.TrimSpace(e.at + " " + e.msg)
	}
	return strings.Join(parts, "; ")
}

// fromText decodes text into a new value of f's type without Opt, then checks the rules of f. A
// list is the comma-separated text of the environment and of a flag.
func (f *field) fromText(text string) (reflect.Value, []bad) {
	v := reflect.New(f.elem).Elem()
	if f.list {
		var items []string
		if strings.TrimSpace(text) != "" {
			for _, p := range strings.Split(text, ",") {
				items = append(items, strings.TrimSpace(p))
			}
		}
		sl := reflect.MakeSlice(f.elem, len(items), len(items))
		var errs []bad
		for i, it := range items {
			if err := f.lf.dec(sl.Index(i), it); err != nil {
				errs = append(errs, bad{"[" + strconv.Itoa(i) + "]", err.Error() + "; an element cannot contain a comma here, a list of such values is set in a file"})
			}
		}
		if len(errs) > 0 {
			return v, errs
		}
		v.Set(sl)
		return v, f.check(v)
	}
	if err := f.lf.dec(v, text); err != nil {
		return v, []bad{{"", err.Error()}}
	}
	return v, f.check(v)
}

// check runs the rules of f on a decoded value.
func (f *field) check(v reflect.Value) []bad {
	var out []bad
	checkRules(v, &f.rules, "", &out)
	return out
}

// checkRules holds v against r: its length, bounds, pattern, format and enum, the count and the
// uniqueness of a list, the count of a map, and the rules after dive for each element.
func checkRules(v reflect.Value, r *fieldRules, at string, out *[]bad) {
	if r == nil || !r.Checks() {
		return
	}
	add := func(msg string) { *out = append(*out, bad{at, msg}) }
	switch v.Kind() {
	case reflect.String:
		s := v.String()
		switch {
		case r.Enum != nil:
			if !contains(r.Enum, s) {
				add("expected one of: " + strings.Join(r.Enum, ", "))
			}
		case r.Con.Kind != conNone && !r.Con.OKString(s):
			msg, _, _, _, _ := r.Con.FailString(s)
			add(msg)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n := v.Int()
		switch {
		case r.Enum != nil:
			if !contains(r.Enum, strconv.FormatInt(n, 10)) {
				add("expected one of: " + strings.Join(r.Enum, ", "))
			}
		case r.Con.Kind == conMin && !r.Con.OKInt(n):
			if !r.Con.InRangeInt(n) {
				add(r.Con.Message)
			} else {
				add(r.Con.MulMessage)
			}
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		// The bounds of an unsigned integer are read from the same fields as a signed one's, all
		// zero or more.
		n := v.Uint()
		switch {
		case r.Enum != nil:
			if !contains(r.Enum, strconv.FormatUint(n, 10)) {
				add("expected one of: " + strings.Join(r.Enum, ", "))
			}
		case r.Con.Kind == conMin:
			switch {
			case n < uint64(r.Con.MinInt) || r.Con.HasMax && n > uint64(r.Con.MaxInt):
				add(r.Con.Message)
			case r.Con.MulInt != 0 && n%uint64(r.Con.MulInt) != 0:
				add(r.Con.MulMessage)
			}
		}
	case reflect.Float32, reflect.Float64:
		x := v.Float()
		if r.Con.Kind == conFloat && !r.Con.OKFloat(x) {
			if !r.Con.InRangeFloat(x) {
				add(r.Con.Message)
			} else {
				add(r.Con.MulMessage)
			}
		}
	case reflect.Slice:
		n := v.Len()
		if r.Items != nil {
			if !r.Items.OK(n) {
				add(r.Items.Message)
			} else if r.Items.Dup != nil && n > 1 {
				if i := r.Items.Dup(v.Index(0).Addr().UnsafePointer(), n); i >= 0 {
					*out = append(*out, bad{at + "[" + strconv.Itoa(i) + "]", uniqueMessage})
				}
			}
		}
		if r.Elem != nil {
			for i := range n {
				checkRules(v.Index(i), r.Elem, at+"["+strconv.Itoa(i)+"]", out)
			}
		}
	case reflect.Map:
		if r.Members != nil && !r.Members.OK(v.Len()) {
			add(r.Members.Message)
		}
		if r.Elem != nil {
			keys := v.MapKeys()
			names := make(map[string]reflect.Value, len(keys))
			for _, k := range keys {
				names[k.String()] = v.MapIndex(k)
			}
			for _, k := range sortedKeys(names) {
				checkRules(names[k], r.Elem, at+"["+k+"]", out)
			}
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
