package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/nevindra/bites"
)

const maxSecretFile = 64 << 10 // 64 KiB

type fileValue struct {
	n    *node
	line int
}

// layer is one File, read: a dotenv file as the variables it holds, or a JSON or YAML file as a
// tree. Both are nil for an optional file that does not exist, or one that is wrong (reported).
type layer struct {
	name      string
	dot       *envLayer
	tree      *node
	values    map[*field]fileValue
	conflicts map[*field]bool
}

type loader struct {
	c      *compiler
	src    Sources
	sc     *schema
	leaves []*field
	root   reflect.Value

	probs       []Problem
	unread      bool // a File holds settings that were not read, so none is reported missing
	layers      []layer
	fileProbs   [][]Problem // per File: what is wrong with reading it
	fileUnknown [][]Problem // per File: the keys and variables no setting has
	flagSet     map[string]string
	flagProbs   []Problem // flag mistakes and unknown flags, in the order found
	procEnv     map[string]string
	subSchemas  map[reflect.Type]*schema // cached compiled schemas for structs inside slices/maps
}

func (l *loader) add(key, origin, msg string) {
	l.probs = append(l.probs, Problem{Key: key, Origin: origin, Message: msg})
}

// addBad lists the things wrong with the value of f, each at its place in it.
func (l *loader) addBad(f *field, origin string, errs []bad) {
	for _, e := range errs {
		l.add(f.key+e.at, origin, e.msg)
	}
}

func fileOrigin(name string, line int) string {
	return "file " + name + ", line " + strconv.Itoa(line)
}

// run reads every origin and fills the struct. It returns a *Error, or the help error.
func (l *loader) run() error {
	n := len(l.src.Files)
	l.layers = make([]layer, n)
	l.fileProbs = make([][]Problem, n)
	l.fileUnknown = make([][]Problem, n)
	for i, f := range l.src.Files {
		l.readFile(i, f)
	}
	if len(l.src.Args) > 0 && l.anyFlag() {
		if help := l.readFlags(l.src.Args); help {
			return &helpError{l.usage()}
		}
	}
	l.procEnv = map[string]string{}
	for _, kv := range l.src.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			l.procEnv[k] = v
		}
	}
	for _, f := range l.leaves {
		l.resolve(f)
	}
	for i := range l.src.Files {
		l.probs = append(l.probs, l.fileProbs[i]...)
		l.probs = append(l.probs, l.fileUnknown[i]...)
	}
	l.probs = append(l.probs, l.flagProbs...)
	if len(l.probs) > 0 {
		return &Error{Problems: l.probs}
	}
	return nil
}

// readFile reads the i-th File into its layer and lists what is wrong with it.
func (l *loader) readFile(i int, f File) {
	data, err := fs.ReadFile(f.FS, f.Name)
	if err != nil {
		if f.Optional && errors.Is(err, fs.ErrNotExist) {
			return
		}
		msg := "the file cannot be read: " + trimPath(err, f.Name)
		if errors.Is(err, fs.ErrNotExist) {
			msg = "the file does not exist"
		}
		l.fileProbs[i] = append(l.fileProbs[i], Problem{Key: f.Name, Origin: "file " + f.Name, Message: msg})
		l.unread = l.unread || !errors.Is(err, fs.ErrNotExist)
		return
	}
	if kindOf(f.Name) == kindDotenv {
		l.readDotenv(i, f, data)
		return
	}
	root, probs, fatal := parseFile(f.Name, data)
	if fatal != nil {
		l.unread = true
		l.fileProbs[i] = append(l.fileProbs[i], Problem{Key: f.Name, Origin: fileOrigin(f.Name, fatal.line), Message: fatal.msg})
		return
	}
	l.unread = l.unread || slices.ContainsFunc(probs, func(p fileProblem) bool { return p.msg == yamlSecondDocument })
	root.nulls("", &probs)
	for _, p := range probs {
		if p.key == "" {
			p.key = f.Name // the problem is the file's, not one setting's
		}
		l.fileProbs[i] = append(l.fileProbs[i], Problem{Key: p.key, Origin: fileOrigin(f.Name, p.line), Message: p.msg})
	}
	ly := layer{name: f.Name, tree: root}
	l.indexTree(i, &ly, root, f.Name)
	l.layers[i] = ly
}

func trimPath(err error, name string) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// envLayer is the variables of a dotenv file.
type envLayer struct {
	set   map[string]string
	order []string       // names in file order, for the unknown ones
	lines map[string]int // line of each name
	file  string
}

// origin says where the variable name was read from.
func (ly *envLayer) origin(name string) string { return fileOrigin(ly.file, ly.lines[name]) }

// readDotenv reads a dotenv file into a layer. A name no setting has is not an error, as PATH is
// not, but a name that is a near miss of one that a setting has is.
func (l *loader) readDotenv(i int, f File, data []byte) {
	if len(data) > maxDotenv {
		l.unread = true
		l.fileProbs[i] = append(l.fileProbs[i], Problem{Key: f.Name, Origin: "file " + f.Name, Message: fmt.Sprintf("the file is over %d bytes, which a file of settings is not", maxDotenv)})
		return
	}
	entries, probs := parseDotenv(data)
	for _, p := range probs {
		l.fileProbs[i] = append(l.fileProbs[i], Problem{Key: f.Name, Origin: fileOrigin(f.Name, p.line), Message: p.msg})
	}
	ly := &envLayer{set: map[string]string{}, lines: map[string]int{}, file: f.Name}
	for _, e := range entries {
		ly.set[e.name] = e.value
		ly.lines[e.name] = e.line
		ly.order = append(ly.order, e.name)
	}
	if len(probs) > 0 {
		l.unread = true
		return
	}
	l.layers[i] = layer{name: f.Name, dot: ly}
	var names []string
	known := map[string]bool{}
	for _, f := range l.leaves {
		if f.env != "" {
			names = append(names, f.env)
			known[f.env] = true
		}
	}
	for _, name := range ly.order {
		if known[name] {
			continue
		}
		if near, ok := nearest(name, names); ok && len(name) >= 5 {
			l.fileUnknown[i] = append(l.fileUnknown[i], Problem{Key: name, Origin: ly.origin(name), Message: "unknown setting; did you mean " + near + "?", unknown: true})
		}
	}
}

// declared says whether some field is read from the variable name.
func (l *loader) declared(name string) bool {
	for _, f := range l.leaves {
		if f.env == name {
			return true
		}
	}
	return false
}

// source is where one setting was read.
type source struct {
	origin string // "env X"
	text   string
	n      *node // a file's value
	line   int
}

func (l *loader) resolve(f *field) {
	var src *source
	bad := false
	if v, ok := l.flagSet[f.flag]; ok && f.flag != "" && !f.cplx {
		src = &source{origin: "flag -" + f.flag, text: v}
	}
	if f.env != "" {
		fileVar := f.env + "_FILE"
		fv, hasFile := l.procEnv[fileVar]
		if !f.secret || l.declared(fileVar) {
			hasFile = false
		}
		v, hasVal := l.procEnv[f.env]
		switch {
		case hasFile && l.src.SecretFiles == nil:
			l.add(f.key, "env "+fileVar, fileVar+" names a file, which Load does not read without Sources.SecretFiles: set Sources.SecretFiles, put the value in "+f.env+", or in a dotenv file given as a File")
			bad = true
		case hasFile && hasVal:
			l.add(f.key, "env "+fileVar, fmt.Sprintf("%s and %s are both set; set one", f.env, fileVar))
			bad = true
		case hasFile:
			text, msg := l.readSecretFile(fv)
			if msg != "" {
				l.add(f.key, "env "+fileVar, msg)
				bad = true
			} else if src == nil && !bad {
				src = &source{origin: "env " + fileVar, text: text}
			}
		case hasVal:
			if f.cplx {
				l.add(f.key, "env "+f.env, "a map or a list of structs is read from a file only; set "+strconv.Quote(f.fkey)+" in a JSON or YAML file")
				bad = true
			} else if src == nil && !bad {
				src = &source{origin: "env " + f.env, text: v}
			}
		}
	}
	for i := len(l.layers) - 1; i >= 0 && src == nil && !bad; i-- {
		ly := l.layers[i]
		switch {
		case ly.dot != nil && f.env != "":
			if v, ok := ly.dot.set[f.env]; ok {
				if f.cplx {
					l.add(f.key, ly.dot.origin(f.env), "a map or a list of structs is read from a file only; set "+strconv.Quote(f.fkey)+" in a JSON or YAML file")
					bad = true
				} else {
					src = &source{origin: ly.dot.origin(f.env), text: v}
				}
			}
		case ly.tree != nil:
			if ly.conflicts[f] {
				bad = true // reported with the file
			} else if fv, ok := ly.values[f]; ok {
				switch fv.n.kind {
				case nNull, nRefused:
					bad = true // reported with the file
				default:
					src = &source{origin: fileOrigin(ly.name, fv.line), n: fv.n, line: fv.line}
				}
			}
		}
	}
	if bad {
		return
	}
	if src == nil && f.hasDef {
		src = &source{origin: "default", text: f.def}
	}
	if src == nil {
		// A file that was not read may be where the setting is, and a list of settings "missing"
		// for that reason would push the file's own problem past the lines Error shows.
		if f.opt || l.unread {
			return
		}
		l.add(f.key, "", "missing"+l.ways(f))
		return
	}
	l.fill(f, src)
}

// ways says every way to set f, for the missing sentence.
func (l *loader) ways(f *field) string {
	var parts []string
	if f.flag != "" && !f.cplx {
		parts = append(parts, "-"+f.flag)
	}
	if f.env != "" && !f.cplx {
		parts = append(parts, f.env)
		if f.secret && l.src.SecretFiles != nil && !l.declared(f.env+"_FILE") {
			parts = append(parts, f.env+"_FILE")
		}
	}
	for _, fo := range l.src.Files {
		if kindOf(fo.Name) == kindDotenv {
			if f.env != "" && !f.cplx {
				parts = append(parts, fmt.Sprintf("%s in %s", f.env, fo.Name))
			}
			continue
		}
		parts = append(parts, fmt.Sprintf("%q in %s", f.fkey, fo.Name))
	}
	switch len(parts) {
	case 0:
		return "; it is read from a JSON or YAML file only, and no File was given to Load"
	case 1:
		return "; set " + parts[0]
	}
	return "; set " + strings.Join(parts[:len(parts)-1], ", ") + " or " + parts[len(parts)-1]
}

// readSecretFile reads the secret at path p from Sources.SecretFiles, stripping at most one
// leading slash, validating the path, bounding the read to maxSecretFile bytes, and trimming a
// single trailing \r\n or \n. Neither the path nor the contents ever appear in an error message.
func (l *loader) readSecretFile(p string) (string, string) {
	p = strings.TrimPrefix(p, "/")
	if !fs.ValidPath(p) || p == "." {
		return "", `the path is not valid for Sources.SecretFiles (no "..", no empty element)`
	}
	f, err := l.src.SecretFiles.Open(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", "the secret file does not exist"
		}
		return "", "the secret file cannot be read: " + trimPath(err, p)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSecretFile+1))
	if err != nil {
		return "", "the secret file cannot be read: " + trimPath(err, p)
	}
	if len(b) > maxSecretFile {
		return "", fmt.Sprintf("the secret file is over %d bytes, which a secret is not", maxSecretFile)
	}
	s := string(b)
	if strings.HasSuffix(s, "\r\n") {
		s = s[:len(s)-2]
	} else if strings.HasSuffix(s, "\n") {
		s = s[:len(s)-1]
	}
	return s, ""
}

// fill decodes src into f's place in the struct.
func (l *loader) fill(f *field, src *source) {
	target := l.root.FieldByIndex(f.index)
	var v reflect.Value
	switch {
	case f.cplx:
		if src.n == nil {
			l.add(f.key, src.origin, "a map or a list of structs is read from a file only")
			return
		}
		v = reflect.New(f.elem).Elem()
		if !l.fillTree(src.n, v, f.key, fileNameOf(src.origin)) {
			return
		}
		if errs := f.check(v); len(errs) > 0 {
			l.addBad(f, src.origin, errs)
			return
		}
	case f.list && src.n != nil:
		var ok bool
		if v, ok = l.fillList(f, src); !ok {
			return
		}
	default:
		text := src.text
		if src.n != nil {
			if src.n.kind != nScalar {
				l.add(f.key, src.origin, "expected a single value, not "+kindName(src.n.kind))
				return
			}
			text = src.n.text
		}
		var errs []bad
		if v, errs = f.fromText(text); len(errs) > 0 {
			l.addBad(f, src.origin, errs)
			return
		}
	}
	if f.opt {
		target.Addr().MethodByName("Set").Call([]reflect.Value{v})
	} else {
		target.Set(v)
	}
}

func fileNameOf(origin string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(origin, "file "), ", line ")
	return name
}

func kindName(k nodeKind) string {
	switch k {
	case nMap:
		return "an object"
	case nList:
		return "a list"
	}
	return "a value"
}

// fillList decodes a list written in a file, one element a node.
func (l *loader) fillList(f *field, src *source) (reflect.Value, bool) {
	v := reflect.New(f.elem).Elem()
	if src.n.kind != nList {
		l.add(f.key, src.origin, "expected a list, not "+kindName(src.n.kind))
		return v, false
	}
	ok := true
	sl := reflect.MakeSlice(f.elem, len(src.n.vals), len(src.n.vals))
	for i, it := range src.n.vals {
		key := f.key + "[" + strconv.Itoa(i) + "]"
		if it.kind != nScalar {
			if it.kind == nMap || it.kind == nList {
				l.add(key, fileOrigin(fileNameOf(src.origin), it.line), "expected a single value, not "+kindName(it.kind))
			}
			ok = false
			continue
		}
		if err := f.lf.dec(sl.Index(i), it.text); err != nil {
			l.add(key, fileOrigin(fileNameOf(src.origin), it.line), err.Error())
			ok = false
		}
	}
	if !ok {
		return v, false
	}
	v.Set(sl)
	if errs := f.check(v); len(errs) > 0 {
		l.addBad(f, src.origin, errs)
		return v, false
	}
	return v, true
}

// fillTree fills dst from a file node. It reports false when something was wrong.
func (l *loader) fillTree(n *node, dst reflect.Value, key, file string) bool {
	if n.kind == nNull || n.kind == nRefused {
		return false
	}
	origin := fileOrigin(file, n.line)
	t := dst.Type()
	if lf, _ := compileLeaf(t); lf != nil {
		if n.kind != nScalar {
			l.add(key, origin, "expected a single value, not "+kindName(n.kind))
			return false
		}
		if err := lf.dec(dst, n.text); err != nil {
			l.add(key, origin, err.Error())
			return false
		}
		return true
	}
	ok := true
	switch t.Kind() {
	case reflect.Slice:
		if n.kind != nList {
			l.add(key, origin, "expected a list, not "+kindName(n.kind))
			return false
		}
		sl := reflect.MakeSlice(t, len(n.vals), len(n.vals))
		for i, it := range n.vals {
			ok = l.fillTree(it, sl.Index(i), key+"["+strconv.Itoa(i)+"]", file) && ok
		}
		dst.Set(sl)
	case reflect.Map:
		if n.kind != nMap {
			l.add(key, origin, "expected an object, not "+kindName(n.kind))
			return false
		}
		m := reflect.MakeMapWithSize(t, len(n.keys))
		for i, k := range n.keys {
			e := reflect.New(t.Elem()).Elem()
			ok = l.fillTree(n.vals[i], e, joinKey(key, k), file) && ok
			m.SetMapIndex(reflect.ValueOf(k).Convert(t.Key()), e)
		}
		dst.Set(m)
	case reflect.Struct:
		if n.kind != nMap {
			l.add(key, origin, "expected an object, not "+kindName(n.kind))
			return false
		}
		sc := l.subSchemas[t]
		if sc == nil {
			sub := &compiler{root: l.c.root, site: l.c.site}
			sc = sub.compileStruct(t, "", "", nil, true, nil)
			if l.subSchemas == nil {
				l.subSchemas = map[reflect.Type]*schema{}
			}
			l.subSchemas[t] = sc
		}
		ok = l.fillStruct(sc, n, dst, key, file)
	}
	return ok
}

// fillStruct fills a struct inside a map or a list from an object, by the snake-case names of
// its fields.
func (l *loader) fillStruct(sc *schema, n *node, dst reflect.Value, key, file string) bool {
	ok := true
	known := make([]string, 0, len(sc.fields))
	for _, f := range sc.fields {
		known = append(known, f.fkey)
		k := joinKey(key, f.fkey)
		child, _ := n.child(f.fkey)
		target := dst.FieldByIndex(f.index)
		switch {
		case f.sub != nil:
			empty := child
			if empty == nil {
				empty = &node{kind: nMap, line: n.line}
			}
			if empty.kind != nMap {
				l.add(k, fileOrigin(file, empty.line), "expected an object, not "+kindName(empty.kind))
				ok = false
				continue
			}
			ok = l.fillStruct(f.sub, empty, dst, k, file) && ok
		case child == nil:
			if !f.opt {
				l.add(k, fileOrigin(file, n.line), "missing")
				ok = false
			}
		default:
			v := reflect.New(f.elem).Elem()
			if !l.fillTree(child, v, k, file) {
				ok = false
				continue
			}
			if f.opt {
				target.Addr().MethodByName("Set").Call([]reflect.Value{v})
			} else {
				target.Set(v)
			}
		}
	}
	for i, k := range n.keys {
		found := false
		for _, s := range known {
			found = found || s == k
		}
		if !found {
			msg := "unknown setting"
			if near, ok := nearest(k, known); ok {
				msg += "; did you mean " + joinKey(key, near) + "?"
			}
			l.probs = append(l.probs, Problem{Key: joinKey(key, k), Origin: fileOrigin(file, n.keyLines[i]), Message: msg, unknown: true})
			ok = false
		}
	}
	return ok
}

// indexTree indexes every flat and nested setting value in a JSON or YAML file, checks that
// struct groups are objects, refuses unknown keys at every level, and refuses conflicts when both
// a flat key and a nested key set the same setting in the same file.
func (l *loader) indexTree(i int, ly *layer, root *node, file string) {
	byKey := map[string]*field{}
	topCandidates := make([]string, 0, len(l.leaves)+len(l.sc.root.keyOrder))
	for _, f := range l.leaves {
		topCandidates = append(topCandidates, f.fkey)
		byKey[f.fkey] = f
	}
	if l.sc.root != nil {
		topCandidates = append(topCandidates, l.sc.root.keyOrder...)
	}
	flatHit := map[*field]fileValue{}
	nestedHit := map[*field]fileValue{}
	for j, k := range root.keys {
		val, kline := root.vals[j], root.keyLines[j]
		if f := byKey[k]; f != nil {
			flatHit[f] = fileValue{n: val, line: kline}
			continue
		}
		if l.sc.root != nil {
			if g := l.sc.root.groups[k]; g != nil {
				l.walkGroup(i, g, k, val, file, nestedHit)
				continue
			}
			if f := l.sc.root.fields[k]; f != nil {
				nestedHit[f] = fileValue{n: val, line: kline}
				continue
			}
		}
		msg := "unknown setting"
		if near, ok := nearest(k, topCandidates); ok {
			msg += "; did you mean " + near + "?"
		}
		l.fileUnknown[i] = append(l.fileUnknown[i], Problem{Key: k, Origin: fileOrigin(file, kline), Message: msg, unknown: true})
	}
	ly.values = map[*field]fileValue{}
	ly.conflicts = map[*field]bool{}
	for _, f := range l.leaves {
		flat, hasFlat := flatHit[f]
		nested, hasNested := nestedHit[f]
		switch {
		case hasFlat && hasNested:
			ly.conflicts[f] = true
			line := nested.line
			if flat.line > line {
				line = flat.line
			}
			l.fileProbs[i] = append(l.fileProbs[i], Problem{
				Key:     f.key,
				Origin:  fileOrigin(file, line),
				Message: fmt.Sprintf("set by both %q (line %d) and %q (line %d); set one", f.fkey, flat.line, f.nestedKey, nested.line),
			})
		case hasFlat:
			ly.values[f] = flat
		case hasNested:
			ly.values[f] = nested
		}
	}
}

func (l *loader) walkGroup(i int, g *groupNode, prefix string, val *node, file string, nestedHit map[*field]fileValue) {
	if val.kind == nNull || val.kind == nRefused {
		return // already reported with the file
	}
	if val.kind != nMap {
		l.fileProbs[i] = append(l.fileProbs[i], Problem{Key: prefix, Origin: fileOrigin(file, val.line), Message: "expected an object, not " + kindName(val.kind)})
		return
	}
	for j, k := range val.keys {
		child, kline := val.vals[j], val.keyLines[j]
		dotted := joinKey(prefix, k)
		if sub := g.groups[k]; sub != nil {
			l.walkGroup(i, sub, dotted, child, file, nestedHit)
			continue
		}
		if f := g.fields[k]; f != nil {
			nestedHit[f] = fileValue{n: child, line: kline}
			continue
		}
		msg := "unknown setting"
		if near, ok := nearest(k, g.keyOrder); ok {
			msg += "; did you mean " + joinKey(prefix, near) + "?"
		}
		l.fileUnknown[i] = append(l.fileUnknown[i], Problem{Key: dotted, Origin: fileOrigin(file, kline), Message: msg, unknown: true})
	}
}

// anyFlag says whether some setting has a flag. Without one the arguments are not Load's: they
// are the program's own (a subcommand, or what go test passes), and none is a mistake.
func (l *loader) anyFlag() bool {
	for _, f := range l.leaves {
		if f.flag != "" && !f.cplx {
			return true
		}
	}
	return false
}

// readFlags parses the arguments. It reports true for -h and -help. A word that is not a flag
// (a subcommand: app serve -listen=:9) is the program's own and is skipped; a flag no setting has
// is an error.
func (l *loader) readFlags(args []string) (help bool) {
	l.flagSet = map[string]string{}
	byName := map[string]*field{}
	var names []string
	for _, f := range l.leaves {
		if f.flag != "" && !f.cplx {
			byName[f.flag] = f
			names = append(names, "-"+f.flag)
		}
	}
	problem := func(key, origin, msg string, unknown bool) {
		l.flagProbs = append(l.flagProbs, Problem{Key: key, Origin: origin, Message: msg, unknown: unknown})
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		val := ""
		hasVal := false
		if k, v, ok := strings.Cut(name, "="); ok {
			name, val, hasVal = k, v, true
		}
		if name == "h" || name == "help" {
			return true
		}
		f := byName[name]
		if f == nil {
			msg := "unknown setting"
			if near, ok := nearest("-"+name, names); ok {
				msg += "; did you mean " + near + "?"
			}
			problem("-"+name, "flag", msg, true)
			continue
		}
		if !hasVal {
			if f.elem.Kind() == reflect.Bool && !f.list {
				val = "true"
				// The word after a bool flag is the program's own and is not its value, so
				// -read-only false would set true: refused, not guessed.
				if i+1 < len(args) && isBoolWord(args[i+1]) {
					problem(f.key, "flag -"+name, "a bool flag takes no separate value: write -"+name+"="+args[i+1], false)
				}
			} else if i+1 < len(args) {
				i++
				val = args[i]
			} else {
				problem(f.key, "flag -"+name, "needs a value", false)
				continue
			}
		}
		if _, dup := l.flagSet[name]; dup {
			problem(f.key, "flag -"+name, "given twice; give it once", false)
			continue
		}
		l.flagSet[name] = val
	}
	return false
}

// isBoolWord says whether s is a word a bool setting is read from.
func isBoolWord(s string) bool { return s == "true" || s == "false" || s == "1" || s == "0" }

// validate runs the root's Validate and lists what it returns.
func (l *loader) validate(cfg any) {
	rv := reflect.ValueOf(cfg)
	err := rv.MethodByName("Validate").Call(nil)[0].Interface()
	if err == nil {
		return
	}
	l.collect(err.(error))
}

// locate names the setting a location of InvalidAt means: its variable, its -flag or its file key.
func (l *loader) locate(loc string) string {
	for _, f := range l.leaves {
		if loc == f.env || loc == f.fkey || loc == f.nestedKey && f.nestedKey != "" || loc == "-"+f.flag && f.flag != "" || loc == f.goPath {
			return f.key
		}
	}
	return loc
}

// invalidAt reads the address and the message of a bites.Invalid error, which the core builds
// from a pointer into the struct Validate's receiver points to and locates by wire name for an
// Input. Here the field is found by its address among the settings. The core's error answers these
// two methods for it (validate.go), so no unexported field is read.
func invalidAt(err error) (at uintptr, msg string, ok bool) {
	inv, ok := err.(interface {
		InvalidAddress() uintptr
		InvalidMessage() string
	})
	if !ok {
		return 0, "", false
	}
	return inv.InvalidAddress(), inv.InvalidMessage(), true
}

func (l *loader) collect(err error) {
	// An InvalidAt names its setting; an Invalid has no Location here (the core locates it by wire
	// name for an Input only), so it is found by its address below.
	if fe, ok := err.(*bites.FieldError); ok && fe.Location != "" {
		l.add(l.locate(fe.Location), "", fe.Message)
		return
	}
	if at, msg, ok := invalidAt(err); ok {
		for _, f := range l.leaves {
			if uintptr(l.root.FieldByIndex(f.index).Addr().Pointer()) == at {
				l.add(f.key, "", msg)
				return
			}
		}
		l.add("", "", "Validate: bites.Invalid was given a pointer that is not a field of the settings ("+msg+"); give a pointer into the receiver, or name the setting with bites.InvalidAt(\"NAME\", ...)")
		return
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, c := range j.Unwrap() {
			l.collect(c)
		}
		return
	}
	var fe *bites.FieldError
	if u := errors.Unwrap(err); u != nil && errors.As(u, &fe) {
		l.collect(u)
		return
	}
	l.add("", "", "Validate: "+err.Error())
}
