package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// tsUsage is the usage of bites ts (ADR 0114).
const tsUsage = `usage: bites ts [-o path] [document.json]

  -o path   write the client to path (default: standard output)

The client is made from the OpenAPI document in document.json, or, with no file, from the one
"go run . openapi" prints in the current directory.
`

// runTS is bites ts, apart from the process: it reads the document, maps it to one TypeScript
// file and writes it to -o or to stdout. Exit 2 is a usage mistake and 1 is a failure to read or
// map the document.
func runTS(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bites ts", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, tsUsage) }
	out := fs.String("o", "", "write the client to this file")
	// Flags may come before or after the document, as they do for bites new.
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return 2 // the flag set has said what is wrong and printed the usage
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	if len(pos) > 1 {
		fmt.Fprintf(stderr, "bites ts: %d arguments; give one document, or none to read it from \"go run . openapi\"\n%s", len(pos), tsUsage)
		return 2
	}
	var doc []byte
	var err error
	if len(pos) == 1 {
		doc, err = os.ReadFile(pos[0])
		if err != nil {
			fmt.Fprintln(stderr, "bites ts:", err)
			return 1
		}
	} else if doc, err = documentFromApp(); err != nil {
		fmt.Fprintln(stderr, "bites ts:", err)
		return 1
	}
	ts, skipped, err := generateTS(doc)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	for _, m := range skipped {
		fmt.Fprintln(stderr, "bites ts:", m)
	}
	if *out == "" {
		_, err = io.WriteString(stdout, ts)
	} else {
		err = os.WriteFile(*out, []byte(ts), 0o644)
	}
	if err != nil {
		fmt.Fprintln(stderr, "bites ts:", err)
		return 1
	}
	return 0
}

// documentFromApp runs the application's openapi command in the current directory.
func documentFromApp() ([]byte, error) {
	cmd := exec.Command("go", "run", ".", "openapi")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		return nil, fmt.Errorf("`go run . openapi` failed: %v\n%s\nrun it where the application's main package is, or pass the document: bites ts openapi.json", err, msg)
	}
	return out.Bytes(), nil
}

// tsReserved are the names the generated file declares itself and the global types its text
// names, so a schema or an operation may not take one: a schema called Record or Response would
// shadow the global in the whole file.
var tsReserved = []string{"FieldError", "Problem", "ProblemError", "ClientOptions", "Client", "createClient", "_Param", "_Op", "_Input", "_str", "_problemFrom", "_readBody", "_send",
	"Array", "Blob", "BodyInit", "Error", "FormData", "Headers", "HeadersInit", "Parameters", "Promise", "Record", "RequestCredentials", "Response", "ReturnType", "URLSearchParams"}

// tsGen is one generation: the document, the names given so far, and the mistakes found.
type tsGen struct {
	schemas jm
	resps   jm                // component responses a $ref may name
	idents  map[string]string // component name -> TypeScript name
	taken   map[string]string // TypeScript name -> what holds it
	errs    []string
	skipped []string // operations left out of the client, each with the reason
	wide    []string // where a 64-bit integer with no maximum within 2^53 is typed number
	stream  bool     // the answer being mapped is an event stream
}

type jm = map[string]any

func (g *tsGen) fail(format string, a ...any) { g.errs = append(g.errs, fmt.Sprintf(format, a...)) }

// generateTS maps an OpenAPI 3 document to the text of the client.
func generateTS(doc []byte) (string, []string, error) {
	var d jm
	if err := json.Unmarshal(doc, &d); err != nil {
		return "", nil, fmt.Errorf("bites ts: the document is not JSON: %v", err)
	}
	if v, _ := d["openapi"].(string); !strings.HasPrefix(v, "3.") {
		return "", nil, fmt.Errorf("bites ts: the document says openapi %q; this reads OpenAPI 3.x, which is what app.OpenAPIDocument() writes", v)
	}
	g := &tsGen{idents: map[string]string{}, taken: map[string]string{}}
	for _, n := range tsReserved {
		g.taken[n] = "the generated client itself"
	}
	comps, _ := d["components"].(jm)
	g.schemas, _ = comps["schemas"].(jm)
	g.resps, _ = comps["responses"].(jm)
	var b strings.Builder
	info, _ := d["info"].(jm)
	title, _ := info["title"].(string)
	version, _ := info["version"].(string)
	b.WriteString(tsPrelude)

	names := sortedKeys(g.schemas)
	for _, n := range names {
		id := tsIdent(n)
		if what, ok := g.taken[id]; ok {
			g.fail("schema %q is written as %s, which %s already holds: rename the Go type, or name it with Info.SchemaName", n, id, what)
		}
		g.taken[id] = "schema " + strconv.Quote(n)
		g.idents[n] = id
	}
	if len(names) > 0 {
		b.WriteString("\n// ---- Schemas\n")
	}
	for _, n := range names {
		s := g.schemas[n]
		b.WriteString("\n")
		if m, ok := s.(jm); ok {
			b.WriteString(docComment(m, ""))
		}
		t := g.typ(s, "", "schema "+strconv.Quote(n))
		// A map that holds itself (type Tree map[string]Tree) is a circular alias as a Record and
		// not as an index signature, which is the same type.
		if v, ok := strings.CutPrefix(t, "Record<string, "); ok && strings.HasSuffix(v, ">") {
			t = "{ [key: string]: " + strings.TrimSuffix(v, ">") + " }"
		}
		fmt.Fprintf(&b, "export type %s = %s;\n", g.idents[n], t)
	}

	ops := g.operations(d)
	if len(ops) > 0 {
		b.WriteString("\n// ---- Operations\n")
	}
	for _, op := range ops {
		b.WriteString("\n")
		b.WriteString(op.types)
	}
	b.WriteString("\n// ---- Client\n\n")
	b.WriteString("/** The client: one method for each operation of the document. */\n")
	b.WriteString("export function createClient(o: ClientOptions) {\n  return {\n")
	for _, op := range ops {
		b.WriteString(op.method)
	}
	b.WriteString("  };\n}\n\n")
	b.WriteString("export type Client = ReturnType<typeof createClient>;\n\n")
	b.WriteString("// ---- Runtime\n\n")
	b.WriteString(tsRuntime)

	if len(g.errs) > 0 {
		var e strings.Builder
		e.WriteString("bites ts: the document cannot be mapped to TypeScript:\n")
		for _, m := range g.errs {
			e.WriteString("  - " + m + "\n")
		}
		return "", nil, errors.New(strings.TrimRight(e.String(), "\n"))
	}
	var h strings.Builder
	fmt.Fprintf(&h, "// Generated by `bites ts` from the OpenAPI document %s, version %s.\n", strconv.Quote(title), strconv.Quote(version))
	h.WriteString("// Do not edit it by hand: change the application and generate it again.\n")
	h.WriteString("// It needs fetch, Headers and URLSearchParams (a browser, Node 18 or later, Deno, Bun) and no package.\n")
	h.WriteString(securityNote(comps))
	if len(g.skipped) > 0 {
		h.WriteString("// Left out, with no method:\n")
		for _, m := range g.skipped {
			h.WriteString("//   " + m + "\n")
		}
	}
	h.WriteString("\n")
	var notes []string
	for _, m := range g.skipped {
		notes = append(notes, "left out: "+m)
	}
	if w := g.wideWarning(); w != "" {
		notes = append(notes, w)
	}
	return h.String() + b.String(), notes, nil
}

// securityNote lists the schemes the document states, so a reader knows what headers to give.
func securityNote(comps jm) string {
	sc, _ := comps["securitySchemes"].(jm)
	if len(sc) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("// Security the document states (send credentials with the headers option; an API key in a query goes in the query option):\n")
	for _, n := range sortedKeys(sc) {
		m, _ := sc[n].(jm)
		desc, _ := m["type"].(string)
		switch desc {
		case "http":
			s, _ := m["scheme"].(string)
			desc += " " + s
		case "apiKey":
			in, _ := m["in"].(string)
			name, _ := m["name"].(string)
			desc += " in " + in + " " + name
		}
		fmt.Fprintf(&b, "//   %s: %s\n", oneLine(n), oneLine(desc))
	}
	return b.String()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func sortedKeys(m jm) []string {
	k := make([]string, 0, len(m))
	for n := range m {
		k = append(k, n)
	}
	sort.Strings(k)
	return k
}

// tsIdent writes a component name as a TypeScript identifier: a character outside letters,
// digits and _ becomes _, and a leading digit gets a _ before it.
func tsIdent(n string) string {
	var b strings.Builder
	for _, r := range n {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	s := b.String()
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		s = "_" + s
	}
	return s
}

var tsPlainName = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// tsKey is a property name, quoted when it is not an identifier.
func tsKey(n string) string {
	if tsPlainName.MatchString(n) {
		return n
	}
	return strconv.Quote(n)
}

// escapeComment keeps text of the document from ending the /* */ comment it is written in.
// Every such text goes through it: a media type of "*/*" would otherwise close the comment early.
func escapeComment(s string) string { return strings.ReplaceAll(s, "*/", "*\\/") }

// mediaNote is the comment that lists the media types of a body the client does not parse.
func mediaNote(content jm) string {
	return "/* " + escapeComment(oneLine(strings.Join(sortedKeys(content), ", "))) + " */"
}

// docComment is a /** */ block from a schema's or operation's prose, indented by ind.
func docComment(m jm, ind string) string {
	var lines []string
	for _, k := range []string{"summary", "description"} {
		if s, _ := m[k].(string); strings.TrimSpace(s) != "" {
			lines = append(lines, strings.Split(strings.TrimSpace(s), "\n")...)
			if k == "summary" {
				lines = append(lines, "")
			}
		}
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if dep, _ := m["deprecated"].(bool); dep {
		lines = append(lines, "@deprecated")
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) == 1 {
		return ind + "/** " + escapeComment(lines[0]) + " */\n"
	}
	var b strings.Builder
	b.WriteString(ind + "/**\n")
	for _, l := range lines {
		l = escapeComment(strings.TrimRight(l, " \t\r"))
		b.WriteString(strings.TrimRight(ind+" * "+l, " ") + "\n")
	}
	b.WriteString(ind + " */\n")
	return b.String()
}

var unsupportedKeywords = []string{"not", "if", "prefixItems", "patternProperties", "$dynamicRef", "$recursiveRef", "dependentSchemas", "unevaluatedProperties", "unevaluatedItems"}

// typ maps a schema to a TypeScript type. ind is the indentation of the line the type starts on
// and where says what is being mapped, for an error.
func (g *tsGen) typ(s any, ind, where string) string {
	switch v := s.(type) {
	case bool:
		if v {
			return "unknown /* any JSON value */"
		}
		return "never"
	case jm:
		return g.typObject(v, ind, where)
	}
	g.fail("%s: a schema is not an object or a boolean", where)
	return "never"
}

func (g *tsGen) typObject(m jm, ind, where string) string {
	if ref, ok := m["$ref"].(string); ok {
		const p = "#/components/schemas/"
		name := strings.TrimPrefix(ref, p)
		if !strings.HasPrefix(ref, p) || g.idents[name] == "" {
			g.fail("%s: $ref %q names no component schema; bites writes every reference as #/components/schemas/<name>", where, ref)
			return "never"
		}
		return g.idents[name]
	}
	for _, k := range unsupportedKeywords {
		if _, ok := m[k]; ok {
			g.fail("%s: the keyword %q has no TypeScript type; bites does not write it, so this document was edited or made by another tool", where, k)
			return "never"
		}
	}
	if c, ok := m["const"]; ok {
		return literal(c)
	}
	if e, ok := m["enum"].([]any); ok {
		parts := make([]string, len(e))
		for i, x := range e {
			parts[i] = literal(x)
		}
		return strings.Join(parts, " | ")
	}
	for _, k := range []string{"oneOf", "anyOf"} {
		if alts, ok := m[k].([]any); ok {
			parts := make([]string, len(alts))
			for i, a := range alts {
				parts[i] = g.typ(a, ind, where)
			}
			return strings.Join(parts, " | ")
		}
	}
	if alts, ok := m["allOf"].([]any); ok {
		parts := make([]string, len(alts))
		for i, a := range alts {
			t := g.typ(a, ind, where)
			if strings.Contains(t, " | ") {
				t = "(" + t + ")"
			}
			parts[i] = t
		}
		return strings.Join(parts, " & ")
	}
	var kinds []string
	switch t := m["type"].(type) {
	case string:
		kinds = []string{t}
	case []any:
		for _, x := range t {
			s, _ := x.(string)
			kinds = append(kinds, s)
		}
	case nil:
		switch {
		case m["properties"] != nil || m["additionalProperties"] != nil:
			kinds = []string{"object"}
		case m["items"] != nil:
			kinds = []string{"array"}
		default:
			return "unknown /* any JSON value */"
		}
	}
	parts := make([]string, 0, len(kinds))
	for _, k := range kinds {
		parts = append(parts, g.base(k, m, ind, where))
	}
	return strings.Join(parts, " | ")
}

// maxSafeInteger is the largest integer a JavaScript number holds exactly, 2^53 - 1.
const maxSafeInteger = 9007199254740991

// wideWarning is the line printed when the client types a 64-bit integer as number with nothing to
// keep it below 2^53: a value past it loses digits in JSON.parse, in silence (ADR 0114). It names
// the first places and what to change; "" when there are none.
func (g *tsGen) wideWarning() string {
	if len(g.wide) == 0 {
		return ""
	}
	seen := map[string]bool{}
	var uniq []string
	for _, w := range g.wide {
		if !seen[w] {
			seen[w] = true
			uniq = append(uniq, w)
		}
	}
	shown := uniq
	if len(shown) > 5 {
		shown = shown[:5]
	}
	return fmt.Sprintf("warning: %d 64-bit integers are typed number, which loses digits above %d in JSON.parse (first: %s); bound each with max in its Input, or send the value as a string", len(uniq), maxSafeInteger, strings.Join(shown, ", "))
}

func literal(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "never"
	}
	return string(b)
}

func (g *tsGen) base(kind string, m jm, ind, where string) string {
	format, _ := m["format"].(string)
	note := ""
	if format != "" {
		note = " /* " + escapeComment(oneLine(format)) + " */"
	}
	switch kind {
	case "string":
		return "string" + note
	case "integer", "number":
		if kind == "integer" {
			// A uint64 is written with a maximum and no format, so the maximum speaks first.
			mx, bounded := m["maximum"].(float64)
			if bounded && mx > maxSafeInteger || !bounded && (format == "int64" || format == "uint64") {
				g.wide = append(g.wide, where)
			}
		}
		return "number" + note
	case "boolean":
		return "boolean"
	case "null":
		return "null"
	case "array":
		items, ok := m["items"]
		if !ok {
			return "unknown[] /* items are not described */"
		}
		e := g.typ(items, ind, where+" items")
		if regexp.MustCompile(`^[A-Za-z0-9_$]+$`).MatchString(e) {
			return e + "[]"
		}
		return "Array<" + e + ">"
	case "object":
		return g.object(m, ind, where)
	}
	g.fail("%s: the type %q is not a JSON type", where, kind)
	return "never"
}

func (g *tsGen) object(m jm, ind, where string) string {
	props, _ := m["properties"].(jm)
	req := map[string]bool{}
	if r, ok := m["required"].([]any); ok {
		for _, x := range r {
			if s, ok := x.(string); ok {
				req[s] = true
			}
		}
	}
	var extra string
	switch ap := m["additionalProperties"].(type) {
	case jm:
		extra = "Record<string, " + g.typ(ap, ind, where+" additionalProperties") + ">"
	case bool:
		if ap {
			extra = "Record<string, unknown> /* any members besides the named */"
		} else if len(props) == 0 {
			return "Record<string, never>"
		}
	case nil:
		if len(props) == 0 {
			return "Record<string, unknown> /* a free-form object */"
		}
	}
	if len(props) == 0 {
		return extra
	}
	var b strings.Builder
	b.WriteString("{\n")
	for _, n := range sortedKeys(props) {
		pm, _ := props[n].(jm)
		b.WriteString(docComment(pm, ind+"  "))
		opt := "?"
		if req[n] {
			opt = ""
		}
		fmt.Fprintf(&b, "%s  %s%s: %s;\n", ind, tsKey(n), opt, g.typ(props[n], ind+"  ", where+"."+n))
	}
	b.WriteString(ind + "}")
	if extra != "" {
		return b.String() + " & " + extra
	}
	return b.String()
}

// tsOp is one operation as written: its types and its method of the client.
type tsOp struct {
	id            string
	types, method string
}

var httpMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

func (g *tsGen) operations(d jm) []tsOp {
	paths, _ := d["paths"].(jm)
	var ops []tsOp
	methodNames := map[string]string{}
	for _, p := range sortedKeys(paths) {
		item, _ := paths[p].(jm)
		for _, hm := range httpMethods {
			om, ok := item[hm].(jm)
			if !ok {
				continue
			}
			where := "operation " + strings.ToUpper(hm) + " " + p
			id, _ := om["operationId"].(string)
			if id == "" {
				g.fail("%s has no operationId: bites gives every route one, so this document was not made by bites; give the route one with OperationID", where)
				continue
			}
			if _, ok := om["x-websocket"]; ok {
				g.skipped = append(g.skipped, fmt.Sprintf("%s (%s %s): a WebSocket handshake, which fetch cannot open; use a WebSocket on its URL", id, strings.ToUpper(hm), p))
				continue
			}
			where += " (" + id + ")"
			camel := camelCase(id)
			if prev, ok := methodNames[camel]; ok {
				g.fail("%s and %s are both the client method %s: give one route another OperationID", where, prev, camel)
				continue
			}
			methodNames[camel] = where
			if op, ok := g.operation(camel, hm, p, item, om, where); ok {
				ops = append(ops, op)
			}
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].id < ops[j].id })
	return ops
}

func (g *tsGen) claim(name, what string) {
	if prev, ok := g.taken[name]; ok {
		g.fail("%s is written as %s, which %s already holds: give the route another OperationID, or rename that schema", what, name, prev)
	}
	g.taken[name] = what
}

func (g *tsGen) operation(method, hm, path string, item, om jm, where string) (tsOp, bool) {
	before := len(g.errs)
	pascal := strings.ToUpper(method[:1]) + method[1:]
	inName, outName := pascal+"Input", pascal+"Output"
	g.claim(inName, where+" input")
	g.claim(outName, where+" output")

	// Parameters, path level first, then the operation's, which win by name.
	type param struct {
		in, name string
		m        jm
	}
	var ps []param
	seen := map[string]int{}
	for _, list := range []any{item["parameters"], om["parameters"]} {
		l, _ := list.([]any)
		for _, x := range l {
			pm, _ := x.(jm)
			if _, ok := pm["$ref"]; ok {
				g.fail("%s: a parameter is a $ref, which bites does not write", where)
				continue
			}
			in, _ := pm["in"].(string)
			name, _ := pm["name"].(string)
			key := in + ":" + name
			if i, ok := seen[key]; ok {
				ps[i] = param{in, name, pm}
				continue
			}
			seen[key] = len(ps)
			ps = append(ps, param{in, name, pm})
		}
	}
	sections := map[string][]string{}
	required := map[string]bool{}
	var table []string
	for _, p := range ps {
		switch p.in {
		case "path", "query", "header", "cookie":
		default:
			g.fail("%s: parameter %q is in %q, which is not path, query, header or cookie", where, p.name, p.in)
			continue
		}
		pw := where + " " + p.in + " parameter " + strconv.Quote(p.name)
		sch := p.m["schema"]
		if sch == nil {
			sch = jm{}
		}
		spec := "{ in: " + strconv.Quote(p.in) + ", name: " + strconv.Quote(p.name)
		if sm, ok := sch.(jm); ok && p.in == "query" && g.isKind(sm, "array") {
			style, _ := p.m["style"].(string)
			explode, hasExplode := p.m["explode"].(bool)
			switch {
			case style == "spaceDelimited" || style == "pipeDelimited":
				g.fail("%s: style %s has no mapping in the client; use a CSV (style form, explode false) or a repeated name", pw, style)
			case hasExplode && !explode:
				spec += ", csv: true"
			}
		}
		if sm, ok := sch.(jm); ok && p.in == "query" && g.isKind(sm, "object") {
			if style, _ := p.m["style"].(string); style != "deepObject" {
				g.fail("%s: an object in a query is only mapped with style deepObject, which is how bites writes a map", pw)
			}
		}
		spec += " }"
		table = append(table, spec)
		req, _ := p.m["required"].(bool)
		if p.in == "path" {
			req = true
		}
		opt := "?"
		if req {
			opt = ""
			required[p.in] = true
		}
		line := docComment(p.m, "    ") + "    " + tsKey(p.name) + opt + ": " + g.typ(sch, "    ", pw) + ";\n"
		sections[p.in] = append(sections[p.in], line)
	}

	var in strings.Builder
	in.WriteString(docComment(om, ""))
	fmt.Fprintf(&in, "export type %s = {\n", inName)
	hasInput, mustInput := false, false
	for _, s := range []string{"path", "query", "header", "cookie"} {
		if len(sections[s]) == 0 {
			continue
		}
		hasInput = true
		opt := "?"
		if required[s] {
			opt, mustInput = "", true
		}
		if s == "cookie" {
			in.WriteString("  /** Sent via Cookie header in server runtimes; browsers forbid setting Cookie in fetch (use credentials instead). */\n")
		}
		fmt.Fprintf(&in, "  %s%s: {\n%s  };\n", s, opt, strings.Join(sections[s], ""))
	}
	bodyKind := ""
	if rb, ok := om["requestBody"].(jm); ok {
		bt, kind := g.requestBody(rb, where)
		bodyKind = kind
		if bt != "" {
			opt := "?"
			if r, _ := rb["required"].(bool); r {
				opt, mustInput = "", true
			}
			hasInput = true
			fmt.Fprintf(&in, "  body%s: %s;\n", opt, bt)
		}
	}
	if !hasInput {
		in.Reset()
		in.WriteString(docComment(om, ""))
		fmt.Fprintf(&in, "export type %s = Record<string, never>;\n", inName)
	} else {
		in.WriteString("};\n")
	}

	g.stream = false
	out, multi := g.responses(om, outName, where)
	if g.stream {
		out, multi = fmt.Sprintf("/** An event stream: read response.body as a stream, or open the URL with an EventSource. */\nexport type %s = Response;\n", outName), false
	}
	types := in.String() + "\n" + out

	// The method.
	var m strings.Builder
	m.WriteString(docComment(om, "    "))
	arg, pass := "", "undefined"
	switch {
	case hasInput && mustInput:
		arg, pass = "input: "+inName, "input"
	case hasInput:
		arg, pass = "input: "+inName+" = {}", "input"
	}
	spec := "{ method: " + strconv.Quote(strings.ToUpper(hm)) + ", path: " + strconv.Quote(path) + ", params: [" + strings.Join(table, ", ") + "]"
	if bodyKind != "" {
		spec += ", body: " + strconv.Quote(bodyKind)
	}
	if g.stream {
		spec += ", raw: true"
	}
	spec += ", multi: " + strconv.FormatBool(multi) + " }"
	fmt.Fprintf(&m, "    async %s(%s): Promise<%s> {\n      return (await _send(o, %s, %s)) as %s;\n    },\n", method, arg, outName, spec, pass, outName)
	return tsOp{id: method, types: types, method: m.String()}, len(g.errs) == before
}

func (g *tsGen) isKind(m jm, kind string) bool {
	if ref, ok := m["$ref"].(string); ok {
		m, _ = g.schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(jm)
	}
	switch t := m["type"].(type) {
	case string:
		return t == kind
	case []any:
		for _, x := range t {
			if x == kind {
				return true
			}
		}
	}
	return false
}

// jsonMedia finds the JSON media type of a body or an answer, application/json or any +json.
func jsonMedia(content jm) (string, bool) {
	for _, mt := range sortedKeys(content) {
		base := strings.ToLower(strings.TrimSpace(strings.SplitN(mt, ";", 2)[0]))
		if base == "application/json" || strings.HasSuffix(base, "+json") {
			return mt, true
		}
	}
	return "", false
}

func (g *tsGen) requestBody(rb jm, where string) (typ, kind string) {
	if _, ok := rb["$ref"]; ok {
		g.fail("%s: the request body is a $ref, which bites does not write", where)
		return "", ""
	}
	content, _ := rb["content"].(jm)
	bw := where + " request body"
	if mt, ok := jsonMedia(content); ok {
		sch := (content[mt].(jm))["schema"]
		if sch == nil {
			sch = jm{}
		}
		return g.typ(sch, "  ", bw), "json"
	}
	for _, mt := range sortedKeys(content) {
		base := strings.ToLower(strings.TrimSpace(strings.SplitN(mt, ";", 2)[0]))
		switch base {
		case "application/x-www-form-urlencoded":
			sch := (content[mt].(jm))["schema"]
			if sch == nil {
				sch = jm{}
			}
			return g.typ(sch, "  ", bw), "form"
		case "multipart/form-data":
			return "FormData /* multipart/form-data: append each field to it */", "multipart"
		}
	}
	if len(content) == 0 {
		return "", ""
	}
	return "BodyInit " + mediaNote(content), "raw"
}

// responses writes the Output type: the body of the one 2xx answer, or the union of every one.
func (g *tsGen) responses(om jm, outName, where string) (string, bool) {
	rs, _ := om["responses"].(jm)
	type answer struct {
		status int
		typ    string
	}
	var as []answer
	for _, code := range sortedKeys(rs) {
		n, err := strconv.Atoi(code)
		if err != nil || n < 200 || n > 299 {
			continue
		}
		r, _ := rs[code].(jm)
		if ref, ok := r["$ref"].(string); ok {
			name := strings.TrimPrefix(ref, "#/components/responses/")
			r, ok = g.resps[name].(jm)
			if !ok {
				g.fail("%s response %s: $ref %q names no component response", where, code, ref)
				continue
			}
		}
		as = append(as, answer{n, g.answerType(r, where+" response "+code)})
	}
	if len(as) == 0 {
		g.fail("%s documents no 2xx answer, so the client has no result to type: state its success answer", where)
		return "", false
	}
	sort.Slice(as, func(i, j int) bool { return as[i].status < as[j].status })
	if len(as) == 1 {
		return fmt.Sprintf("export type %s = %s;\n", outName, as[0].typ), false
	}
	var b strings.Builder
	fmt.Fprintf(&b, "export type %s =\n", outName)
	for i, a := range as {
		end := ""
		if i == len(as)-1 {
			end = ";"
		}
		fmt.Fprintf(&b, "  | { status: %d; body: %s }%s\n", a.status, a.typ, end)
	}
	return b.String(), true
}

func (g *tsGen) answerType(r jm, where string) string {
	content, _ := r["content"].(jm)
	if len(content) == 0 {
		return "undefined"
	}
	if mt, ok := jsonMedia(content); ok {
		sch := (content[mt].(jm))["schema"]
		if sch == nil {
			sch = jm{}
		}
		return g.typ(sch, "  ", where)
	}
	allText := true
	for _, mt := range sortedKeys(content) {
		base := strings.ToLower(strings.TrimSpace(strings.SplitN(mt, ";", 2)[0]))
		if base == "text/event-stream" {
			g.stream = true
			return "Response"
		}
		if !strings.HasPrefix(base, "text/") {
			allText = false
		}
	}
	if allText {
		return "string"
	}
	return "Blob " + mediaNote(content)
}

// camelCase writes an operationId as a method name: ids bites makes are already camelCase, and
// one given with OperationID that has _, - or . in it is joined at them.
func camelCase(id string) string {
	words := strings.FieldsFunc(id, func(r rune) bool { return r == '_' || r == '-' || r == '.' || r == ' ' })
	if len(words) == 0 {
		return "_" + tsIdent(id)
	}
	var b strings.Builder
	for i, w := range words {
		if i == 0 {
			b.WriteString(strings.ToLower(w[:1]) + w[1:])
		} else {
			b.WriteString(strings.ToUpper(w[:1]) + w[1:])
		}
	}
	return tsIdent(b.String())
}
