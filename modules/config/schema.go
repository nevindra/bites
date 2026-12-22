package config

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/nevindra/bites"
)

// field is one setting, or, inside a map or a list of structs, one member of an element.
type field struct {
	goName    string       // the field's own Go name
	goPath    string       // from the root: DB.PoolMax
	env       string       // the env tag, "" when the field has none
	flag      string       // the flag tag, "" when the field has none
	fkey      string       // the flat key in a JSON or YAML file: the env name in lower case
	nestedKey string       // the snake-case file key: dotted inside a group ("database.url"), or at root when it differs from fkey ("listen")
	rootName  string       // snake-case Go field name for a field directly on the root struct (or embedded at root)
	key       string       // what a problem calls the setting: the variable, else -flag
	index     []int        // from the root struct
	typ       reflect.Type // the declared type
	elem      reflect.Type // the type after Opt is removed
	opt       bool
	list      bool    // a slice of leaves: comma-separated in the environment and in a flag
	cplx      bool    // a map or a slice of structs: read from a file only
	sub       *schema // a nested struct inside an element
	lf        *leaf   // the leaf, or the element leaf of a list
	secret    bool    // a Secret or a Key: no flag
	rules     fieldRules
	def       string
	hasDef    bool
	desc      string // the description bites-doc wrote from the field's doc comment, for the usage
	deprec    bool   // the field's doc comment has a Deprecated: paragraph
}

// groupNode is one level of the Go struct group hierarchy for nested JSON and YAML files.
type groupNode struct {
	goPath   string
	groups   map[string]*groupNode // child struct groups, keyed by snake_case Go field name
	fields   map[string]*field     // direct settings in this group, keyed by snake_case Go field name
	keyOrder []string              // child group and field names in declaration order
}

func newGroupNode(goPath string) *groupNode {
	return &groupNode{
		goPath: goPath,
		groups: map[string]*groupNode{},
		fields: map[string]*field{},
	}
}

// schema is the settings of a struct, groups flattened, plus the group hierarchy for nested files.
type schema struct {
	typ    reflect.Type
	fields []*field
	root   *groupNode
}

type compiler struct {
	root string // the root type's name, for messages
	site string
	open map[reflect.Type]bool // the structs, slices and maps being read, to find one that contains itself
}

func (c *compiler) fail(format string, args ...any) {
	panic(fmt.Sprintf("config.Load[%s]: %s\n\tcalled at %s", c.root, fmt.Sprintf(format, args...), c.site))
}

var (
	envNameRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	flagNameRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	secretType = reflect.TypeFor[bites.Secret]()
	keyType    = reflect.TypeFor[bites.Key]()
)

func isLeafStruct(t reflect.Type) bool {
	return t == timeType || t == dateType || reflect.PointerTo(t).Implements(textUnm)
}

// isGroup says whether t is a plain struct, whose fields are settings of the same struct.
func isGroup(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || isLeafStruct(t) {
		return false
	}
	o, n, _ := presence(t)
	return !o && !n
}

func hasRuleTag(tag reflect.StructTag) bool {
	for _, k := range ruleTagKeys {
		if _, ok := tag.Lookup(k); ok {
			return true
		}
	}
	return false
}

// compileStruct reads the settings of struct t. At the top (elem false) a field is a setting by
// its env or flag tag and a struct without a tag groups the fields it holds; inside a map or a
// list of structs (elem true) a field has no tag, its key in the file being its snake-case name.
func (c *compiler) compileStruct(t reflect.Type, goPrefix, nestedPrefix string, index []int, elem bool, group *groupNode) *schema {
	sc := &schema{typ: t}
	desc, deprec := c.documentation(t, goPrefix)
	defer func() {
		// sc.fields holds the fields of this struct and of the groups it holds: a group's own methods
		// were read by its own call.
		for _, f := range sc.fields {
			key := strings.TrimPrefix(f.goPath, goPrefix)
			if strings.Contains(key, ".") {
				continue // a field of a group, which has its own methods
			}
			if d, ok := desc[key]; ok {
				f.desc = d
			}
			if deprec[key] {
				f.deprec = true
			}
		}
	}()
	for i := range t.NumField() {
		sf := t.Field(i)
		path := goPrefix + sf.Name
		idx := append(slices.Clone(index), i)
		if !sf.IsExported() {
			c.fail("field %s is unexported, so no origin can fill it; export it or move it out of %s", path, c.root)
		}
		ft := sf.Type
		envTag, hasEnv := sf.Tag.Lookup("env")
		flagTag, hasFlag := sf.Tag.Lookup("flag")
		if isGroup(ft) && (!elem || sf.Anonymous) {
			if hasEnv || hasFlag || hasRuleTag(sf.Tag) {
				c.fail("field %s is a struct, a group of settings, so it takes no tag: put the env, flag, default and validate tags on the fields it holds", path)
			}
			if hasMethod(reflect.PointerTo(ft), "Validate") {
				c.fail("field %s has a Validate method, which is never called; declare it on %s", path, c.root)
			}
			sub := goPrefix
			subNested := nestedPrefix
			subGroup := group
			if !sf.Anonymous {
				sub = path + "."
				if !elem && group != nil {
					gkey := bites.SnakeCase(sf.Name)
					subNested = joinKey(nestedPrefix, gkey)
					if prev, ok := group.groups[gkey]; ok {
						c.fail("%s and %s are both the nested group %q of a JSON or YAML file; rename one of the fields", prev.goPath, path, subNested)
					}
					if prev, ok := group.fields[gkey]; ok {
						c.fail("%s and the group %s are both the nested key %q of a JSON or YAML file; rename one of the fields", prev.goPath, path, subNested)
					}
					subGroup = newGroupNode(path)
					group.groups[gkey] = subGroup
					group.keyOrder = append(group.keyOrder, gkey)
				}
			}
			sc.fields = append(sc.fields, c.compileStruct(ft, sub, subNested, idx, elem, subGroup).fields...)
			continue
		}
		f := &field{goName: sf.Name, goPath: path, index: idx, typ: ft, elem: ft}
		if elem {
			if hasRuleTag(sf.Tag) {
				c.fail("field %s is inside a map or a list of structs, whose members no rule tag checks; remove the tag, or check the value in Validate on %s", path, c.root)
			}
			f.fkey = bites.SnakeCase(sf.Name)
			if hasEnv {
				f.fkey = strings.ToLower(envTag)
			}
			f.key = f.fkey
		} else {
			c.nameTags(f, sf, envTag, hasEnv, flagTag, hasFlag)
			if group != nil {
				if nestedPrefix != "" {
					nkey := bites.SnakeCase(sf.Name)
					f.nestedKey = joinKey(nestedPrefix, nkey)
					if prev, ok := group.fields[nkey]; ok {
						c.fail("%s and %s are both the nested key %q of a JSON or YAML file; rename one of the fields", prev.goPath, f.goPath, f.nestedKey)
					}
					if prev, ok := group.groups[nkey]; ok {
						c.fail("the group %s and %s are both the nested key %q of a JSON or YAML file; rename one of the fields", prev.goPath, f.goPath, f.nestedKey)
					}
					group.fields[nkey] = f
					group.keyOrder = append(group.keyOrder, nkey)
				} else {
					f.rootName = bites.SnakeCase(sf.Name)
				}
			}
		}
		c.classify(f)
		if !elem {
			if f.secret && f.flag != "" {
				c.fail("field %s is a %s, which has no flag, because the command line is visible to every user of the machine; remove the flag tag and set it by the variable or a file", f.goPath, typeName(f.elem))
			}
			c.fieldRules(f, sf)
		}
		sc.fields = append(sc.fields, f)
	}
	return sc
}

// nameTags reads the env and flag tags of a top-level setting.
func (c *compiler) nameTags(f *field, sf reflect.StructField, envTag string, hasEnv bool, flagTag string, hasFlag bool) {
	if !hasEnv && !hasFlag {
		c.fail("field %s has no env or flag tag, so no origin can fill it; write env:%q", f.goPath, strings.ToUpper(bites.SnakeCase(sf.Name)))
	}
	if hasEnv {
		if !envNameRe.MatchString(envTag) {
			c.fail("field %s has the tag env:%q, which is not a variable name (letters, digits and _, not starting with a digit; no options after a comma)", f.goPath, envTag)
		}
		f.env = envTag
		f.fkey = strings.ToLower(envTag)
		f.key = envTag
	}
	if hasFlag {
		if !flagNameRe.MatchString(flagTag) {
			hint := ""
			if strings.HasPrefix(flagTag, "-") {
				hint = ": write the name without its dash"
			}
			c.fail("field %s has the tag flag:%q, which is not a flag name (lower-case words joined by -)%s", f.goPath, flagTag, hint)
		}
		if flagTag == "h" || flagTag == "help" {
			c.fail("field %s has the tag flag:%q, which -h and -help own; choose another name", f.goPath, flagTag)
		}
		f.flag = flagTag
		if !hasEnv {
			f.fkey = strings.ReplaceAll(flagTag, "-", "_")
			f.key = "-" + flagTag
		}
	}
}

// classify decides what a field is, or refuses it.
func (c *compiler) classify(f *field) {
	t := f.typ
	if t.Kind() == reflect.Pointer {
		c.fail("field %s is a %s; use bites.Opt[%s] for a setting that may be missing", f.goPath, t, t.Elem())
	}
	if opt, null, el := presence(t); opt {
		f.opt, f.elem = true, el
		t = el
		if t.Kind() == reflect.Pointer {
			c.fail("field %s holds a %s inside an Opt; use bites.Opt[%s]", f.goPath, t, t.Elem())
		}
		if o, n, _ := presence(t); o || n {
			c.fail("field %s has type %s, which cannot be read from text; an Opt holds a plain value", f.goPath, f.typ)
		}
	} else if null {
		c.fail("field %s has type %s, which cannot be read from text; a setting is present or absent, use bites.Opt[%s]", f.goPath, typeName(t), el)
	}
	if lf, refusal := compileLeaf(t); lf != nil {
		f.lf = lf
		f.secret = isSecret(t)
		return
	} else if refusal != "" {
		c.fail("field %s %s", f.goPath, refusal)
	}
	switch t.Kind() {
	case reflect.Struct:
		if f.opt {
			c.fail("field %s is an Opt of a struct, which cannot be read from text; make the struct's fields Opt", f.goPath)
		}
		if f.env != "" || f.flag != "" {
			c.fail("field %s is a struct, a group of settings, so it takes no env or flag tag: put them on the fields it holds", f.goPath)
		}
		f.sub = c.compileStruct(t, f.goPath+".", "", f.index, true, nil)
		return
	case reflect.Slice:
		el := t.Elem()
		if el.Kind() == reflect.Pointer {
			c.fail("field %s is a %s; use bites.Opt[%s] for a setting that may be missing", f.goPath, el, el.Elem())
		}
		if lf, refusal := compileLeaf(el); lf != nil {
			f.list, f.lf, f.secret = true, lf, isSecret(el)
			return
		} else if refusal != "" {
			c.fail("field %s %s", f.goPath, refusal)
		}
		c.complexOK(f, el)
		f.cplx = true
		return
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			c.fail("field %s has type %s, whose key is not a string, so it cannot be read from a file; use a string key", f.goPath, t)
		}
		c.complexOK(f, t.Elem())
		f.cplx = true
		return
	}
	c.fail("field %s has type %s, which cannot be read from text; use a string and open it in main", f.goPath, typeName(t))
}

func isSecret(t reflect.Type) bool { return t == secretType || t == keyType }

func hasMethod(t reflect.Type, name string) bool {
	_, ok := t.MethodByName(name)
	return ok
}

// complexOK checks that the element of a map or of a list of structs can be read from a file.
func (c *compiler) complexOK(f *field, el reflect.Type) {
	if el.Kind() == reflect.Pointer {
		c.fail("field %s is a %s; use bites.Opt[%s] for a setting that may be missing", f.goPath, el, el.Elem())
	}
	if lf, refusal := compileLeaf(el); lf != nil {
		return
	} else if refusal != "" {
		c.fail("field %s %s", f.goPath, refusal)
	}
	if c.open[el] {
		c.fail("field %s has type %s, which contains itself, and a setting is a tree of a known depth: give each level a type of its own", f.goPath, el)
	}
	if c.open == nil {
		c.open = map[reflect.Type]bool{}
	}
	c.open[el] = true
	defer delete(c.open, el)
	switch el.Kind() {
	case reflect.Struct:
		if o, n, _ := presence(el); o || n {
			c.fail("field %s has type %s, which cannot be read from text; use a plain struct", f.goPath, el)
		}
		c.compileStruct(el, f.goPath+".", "", f.index, true, nil)
	case reflect.Slice:
		c.complexOK(f, el.Elem())
	case reflect.Map:
		if el.Key().Kind() != reflect.String {
			c.fail("field %s has type %s, whose key is not a string, so it cannot be read from a file", f.goPath, el)
		}
		c.complexOK(f, el.Elem())
	default:
		c.fail("field %s has type %s, which cannot be read from text; use a string and open it in main", f.goPath, el)
	}
}

// nearest returns the candidate that differs from s in case, in _ and -, or by one edit.
func nearest(s string, candidates []string) (string, bool) {
	ns := normalise(s)
	for _, c := range candidates {
		if normalise(c) == ns {
			return c, true
		}
	}
	for _, c := range candidates {
		if oneEdit(strings.ToLower(s), strings.ToLower(c)) {
			return c, true
		}
	}
	return "", false
}

// normalise folds case and the separators together, for a near miss.
func normalise(s string) string {
	return strings.NewReplacer("_", "", "-", "", ".", "").Replace(strings.ToLower(s))
}

func oneEdit(a, b string) bool {
	if a == b {
		return true
	}
	la, lb := len(a), len(b)
	if la-lb > 1 || lb-la > 1 {
		return false
	}
	i := 0
	for i < la && i < lb && a[i] == b[i] {
		i++
	}
	switch {
	case la == lb:
		return a[i+1:] == b[i+1:]
	case la > lb:
		return a[i+1:] == b[i:]
	}
	return a[i:] == b[i+1:]
}

// typeName writes a type as the application spells it: the core's presence types live in an
// internal package and are exported as bites.Opt and bites.Null.
func typeName(t reflect.Type) string { return strings.ReplaceAll(t.String(), "wire.", "bites.") }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// documentation reads the Descriptions and DeprecatedFields methods bites-doc writes from the doc
// comments of a struct (ADR 0020), for the usage text: a field's description is shown under its
// line in the usage and a deprecated field says so there. Nothing else reads them, and a value read
// from the deployment is never changed by one. A name in either that is no field of t (a comment
// that was edited, a field renamed, and the generated file not rewritten) is refused, as the core
// refuses it on an Input, so a stale file is not left saying what the code no longer does.
func (c *compiler) documentation(t reflect.Type, goPrefix string) (map[string]string, map[string]bool) {
	pt := reflect.PointerTo(t)
	var desc map[string]string
	var deprec map[string]bool
	label := strings.TrimSuffix(goPrefix, ".")
	if label == "" {
		label = t.Name()
	}
	if m, ok := pt.MethodByName("Descriptions"); ok {
		if m.Type.NumIn() != 1 || m.Type.NumOut() != 1 || m.Type.Out(0) != reflect.TypeFor[map[string]string]() {
			c.fail("%s has a Descriptions method that is not func() map[string]string, the shape bites-doc writes; delete it and write each description as the doc comment of its field", label)
		}
		desc = reflect.New(t).MethodByName("Descriptions").Call(nil)[0].Interface().(map[string]string)
	}
	if m, ok := pt.MethodByName("DeprecatedFields"); ok {
		if m.Type.NumIn() != 1 || m.Type.NumOut() != 1 || m.Type.Out(0) != reflect.TypeFor[[]string]() {
			c.fail("%s has a DeprecatedFields method that is not func() []string, the shape bites-doc writes; delete it and write a Deprecated: paragraph in the doc comment of the field", label)
		}
		deprec = map[string]bool{}
		for _, n := range reflect.New(t).MethodByName("DeprecatedFields").Call(nil)[0].Interface().([]string) {
			deprec[n] = true
		}
	}
	if desc == nil && deprec == nil {
		return nil, nil
	}
	names := fieldNames(t)
	check := func(method, key string) {
		if !names[key] {
			c.fail("%s.%s names %q, which is no field of %s: the generated file is stale; run bites-doc again (or go generate) to rewrite it", label, method, key, t.Name())
		}
	}
	for _, k := range sortedKeys(desc) {
		check("Descriptions", k)
	}
	for _, k := range sortedKeys(deprec) {
		check("DeprecatedFields", k)
	}
	return desc, deprec
}

// fieldNames is the keys a Descriptions or DeprecatedFields method of t may have: the Go names of
// its fields and of the structs it embeds, which bites-doc describes in the outer type's methods.
// A field of a named group is described by the group's own methods, and one of an unnamed struct
// has no description (bites-doc says so and names the type to declare).
func fieldNames(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	for i := range t.NumField() {
		f := t.Field(i)
		out[f.Name] = true
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			for k := range fieldNames(f.Type) {
				out[k] = true
			}
		}
	}
	return out
}
