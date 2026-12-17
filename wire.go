package bites

import (
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/wire"
	"github.com/nevindra/bites/internal/xmlcodec"
)

// wireRow is one row of a route's wire table, used both for formatted printing (WriteWireTable)
// and directly by collectLocations without formatting and re-parsing ASCII.
type wireRow struct {
	section, goField, wireName, typ string
}

// wireRoute is what a typed route keeps for WriteWireTable: the types and the plans Registration
// compiled, so the table is read from the same plans the decoder and the encoder run (ADR 0011).
type wireRoute struct {
	method, pattern, where string
	inT, outT              reflect.Type
	in                     *inputPlan
	out                    *outPlan
	unknown                bool // the route accepts body members the type does not have

	// locs and free are what lacks reads, found on the first InvalidAt a handler returns.
	locsOnce sync.Once
	locs     map[string]struct{} // every location of the Input, lower-cased, a list element as name[]
	free     []string            // lower-cased prefixes under which any location is accepted
}

// WriteWireTable writes, route by route in registration order, every name a client sees: the
// source, the Go field path, the wire name and the type of each field tagged path, query, header
// or cookie, of the Body and the Form (nested objects and lists included, as address.city and
// items[].sku), and of the success responses. The names are the ones the source tags, the form and
// json tags and the app's naming policy produced, read from the plans Registration built, so the
// table cannot disagree with
// the decoder, the encoder or the API document, and it works for any NamingPolicy. It is for a
// test, a `go run` main or a review aid, never a request, and it allocates freely (ADR 0011). It
// runs Check first and returns its RegistrationErrors.
func (a *App) WriteWireTable(w io.Writer) error {
	if err := a.Check(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	opts := jsoncodec.Options{Names: a.naming, Formats: a.formats, MaxDepth: a.limits.MaxDepth}
	for i, r := range a.wires {
		if i > 0 {
			if _, err := io.WriteString(w, "\n"); err != nil {
				return err
			}
		}
		fmt.Fprintf(w, "%s %s  (registered at %s)\n", r.method, r.pattern, r.where)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  SECTION\tGO FIELD\tWIRE NAME\tTYPE")
		if err := r.rows(opts, func(row wireRow) {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", row.section, row.goField, row.wireName, row.typ)
		}); err != nil {
			return err
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	return nil
}

func (r *wireRoute) rows(opts jsoncodec.Options, emit func(wireRow)) error {
	label := typeLabel(r.inT)
	for _, s := range []*textSection{r.in.path, r.in.query, r.in.header, r.in.cookie} {
		wireSection(s, emit)
	}
	if b := r.in.body; b != nil {
		switch b.kind {
		case bodyBytes:
			emit(wireRow{"body", label + ".Body", "(raw bytes)", "[]byte"})
		case bodyReader:
			emit(wireRow{"body", label + ".Body", "(raw stream)", "BodyReader"})
		case bodyUpload:
			emit(wireRow{"body", label + ".Body", "(multipart parts)", "Upload"})
		case bodyForm, bodyMultipart:
			wireSection(b.form, emit)
		default:
			bt, _ := r.inT.FieldByName("Body")
			if b.opt {
				emit(wireRow{"body", label + ".Body", "(may be absent)", typeText(bt.Type)})
			}
			t := bodyValueType(bt.Type)
			if isOwn(t, "Raw[") {
				t = t.Field(0).Type
			}
			if b.xdec != nil {
				if err := walkXML("body", label+".Body", "", t, emit); err != nil {
					return err
				}
				break
			}
			o := opts
			o.AllowUnknown = r.unknown
			if err := walkWire("body", label+".Body", "", t, o, jsoncodec.Decoding, nil, emit); err != nil {
				return err
			}
		}
	}
	return r.responses(opts, emit)
}

// wireSection lists the fields of a text section; an Opt is marked optional and a list is its
// slice type.
func wireSection(s *textSection, emit func(wireRow)) {
	if s == nil {
		return
	}
	for _, f := range s.fields {
		typ := typeText(f.typ)
		if !f.required && s.kind != secPath {
			typ += " (optional)"
		}
		emit(wireRow{secNames[s.kind], f.goPath, f.wire, typ})
	}
}

// responses lists the body of each success answer, with the same choice of type answersOf makes
// for the API document.
func (r *wireRoute) responses(opts jsoncodec.Options, emit func(wireRow)) error {
	one := func(t reflect.Type, p *outPlan) error {
		var bt reflect.Type
		status := 200
		switch p.wk {
		case wrapNone:
			bt = t
		case wrapOK, wrapCreated, wrapAccepted:
			f, _ := t.FieldByName("Body")
			bt, status = f.Type, wrapStatus[p.wk]
		case wrapEvents:
			bt = p.events.eventType()
		default:
			return nil
		}
		label, _, _ := strings.Cut(typeLabel(t), "[")
		if p.wk != wrapNone && p.wk != wrapEvents {
			label += ".Body"
		}
		sec := fmt.Sprintf("response %d", status)
		if p.xenc != nil {
			return walkXML(sec, label, "", bt, emit)
		}
		return walkWire(sec, label, "", bt, opts, jsoncodec.Encoding, nil, emit)
	}
	switch {
	case r.out.dynamic:
		for _, v := range r.out.variants {
			if err := one(v.t, v.plan); err != nil {
				return err
			}
		}
	case r.out.alts != nil:
		for _, al := range r.out.alts {
			if err := one(al.t, al.plan); err != nil {
				return err
			}
		}
	default:
		return one(r.outT, r.out)
	}
	return nil
}

// walkXML emits the members of the XML struct t by their XML locations (ADR 0120): Qty, @id,
// Line[].SKU, Tags.Tag[].
func walkXML(section, goPath, wirePath string, t reflect.Type, emit func(wireRow)) error {
	sh, err := xmlcodec.Describe(t, xmlcodec.Options{AllowUnknown: true})
	if err != nil {
		return err
	}
	if wirePath == "" {
		emit(wireRow{section, goPath, "(XML, the element " + strings.TrimSpace(sh.Space+" "+sh.Local) + ")", typeText(t)})
	}
	walkXMLShape(section, goPath, wirePath, sh, emit)
	return nil
}

func walkXMLShape(section, goPath, wirePath string, sh *xmlcodec.Shape, emit func(wireRow)) {
	for _, m := range sh.Members {
		gp := goPath + "." + m.GoPath[strings.LastIndexByte(m.GoPath, '.')+1:]
		wp := m.Loc
		if m.Text {
			wp = "(text)"
		}
		if wirePath != "" {
			wp = wirePath + "." + wp
		}
		if m.List {
			wp += "[]"
		}
		if m.Group {
			walkXMLShape(section, goPath, wp, m.Struct, emit)
			continue
		}
		typ := typeText(m.Field)
		if m.Optional && !m.List {
			typ += " (optional)"
		}
		emit(wireRow{section, gp, wp, typ})
		if m.Struct != nil {
			walkXMLShape(section, gp, wp, m.Struct, emit)
		}
	}
}

// walkWire emits the fields of t, the body or response type, through the codec's own Describe, and
// descends into nested structs, lists and maps. wirePath is the dotted wire path so far, and stack
// the struct types being walked, so a recursive type is printed once and then named.
func walkWire(section, goPath, wirePath string, t reflect.Type, o jsoncodec.Options, dir jsoncodec.Direction, stack []reflect.Type, emit func(wireRow)) error {
	sh, err := jsoncodec.Describe(t, o, dir)
	if err != nil {
		return err
	}
	switch sh.Kind {
	case jsoncodec.KindOpt, jsoncodec.KindNull, jsoncodec.KindPtr, jsoncodec.KindRaw:
		return walkWire(section, goPath, wirePath, sh.Elem, o, dir, stack, emit)
	case jsoncodec.KindSlice, jsoncodec.KindArray:
		if wirePath == "" {
			emit(wireRow{section, goPath, "(a list)", typeText(t)})
		}
		return walkWire(section, goPath, wirePath+"[]", sh.Elem, o, dir, stack, emit)
	case jsoncodec.KindMap:
		if wirePath == "" {
			emit(wireRow{section, goPath, "(a map)", typeText(t)})
		}
		return walkWire(section, goPath, wirePath+"{}", sh.Elem, o, dir, stack, emit)
	case jsoncodec.KindStruct:
	default:
		if wirePath == "" {
			emit(wireRow{section, goPath, "(the value)", typeText(t)})
		}
		return nil
	}
	for _, s := range stack {
		if s == t {
			emit(wireRow{section, goPath, wirePath, "(recursive: " + typeLabel(t) + ")"})
			return nil
		}
	}
	stack = append(stack, t)
	for _, f := range sh.Fields {
		// GoPath of a nested field starts with the struct's own type, which for an anonymous
		// struct is its whole source text, so only the field's name is taken from it.
		gp := goPath + "." + f.GoPath[strings.LastIndexByte(f.GoPath, '.')+1:]
		wp := f.Name
		if wirePath != "" {
			wp = wirePath + "." + f.Name
		}
		inner, err := jsoncodec.Describe(f.Type, o, dir)
		if err != nil {
			return err
		}
		emit(wireRow{section, gp, wp, typeText(f.Type)})
		if inner.Kind == jsoncodec.KindStruct || inner.Elem != nil {
			if err := descend(section, gp, wp, f.Type, o, dir, stack, emit); err != nil {
				return err
			}
		}
	}
	return nil
}

// descend lists the fields below a field that holds a struct, directly or inside Opt, Null, a
// list or a map. A list or map of plain values has nothing below it.
func descend(section, goPath, wirePath string, t reflect.Type, o jsoncodec.Options, dir jsoncodec.Direction, stack []reflect.Type, emit func(wireRow)) error {
	sh, err := jsoncodec.Describe(t, o, dir)
	if err != nil {
		return err
	}
	switch sh.Kind {
	case jsoncodec.KindOpt, jsoncodec.KindNull, jsoncodec.KindPtr, jsoncodec.KindRaw:
		return descend(section, goPath, wirePath, sh.Elem, o, dir, stack, emit)
	case jsoncodec.KindSlice, jsoncodec.KindArray:
		return descend(section, goPath+"[]", wirePath+"[]", sh.Elem, o, dir, stack, emit)
	case jsoncodec.KindMap:
		return descend(section, goPath+"{}", wirePath+"{}", sh.Elem, o, dir, stack, emit)
	case jsoncodec.KindStruct:
		return walkWire(section, goPath, wirePath, t, o, dir, stack, emit)
	}
	return nil
}

// typeText is a type as a reader of the table knows it.
func typeText(t reflect.Type) string { return t.String() }

// lacks reports whether loc, an InvalidAt location, names nothing in the route's Input: its path,
// query, header, cookie, Body or Form fields, read from the table WriteWireTable prints. A list
// element (body.items[2].qty) is matched as body.items[].qty, a header or cookie name without
// regard to case, and what lies under a map, an XML body or a Provider's section is accepted, since
// the table does not name it. Found on the first call and kept; it runs on the error path only.
func (r *wireRoute) lacks(a *App, loc string) bool {
	r.locsOnce.Do(func() { r.collectLocations(a) })
	if r.locs == nil {
		return false
	}
	l := normalizeLocation(loc)
	for {
		if _, ok := r.locs[l]; ok {
			return false
		}
		for _, f := range r.free {
			if l == f || strings.HasPrefix(l, f) && (l[len(f)] == '.' || l[len(f)] == '[') {
				return false
			}
		}
		if !strings.HasSuffix(l, "[]") {
			return true
		}
		l = strings.TrimSuffix(l, "[]")
	}
}

// normalizeLocation lower-cases loc and turns each list index into [].
func normalizeLocation(loc string) string {
	var b strings.Builder
	for i := 0; i < len(loc); i++ {
		c := loc[i]
		if c == '[' {
			j := i + 1
			for j < len(loc) && loc[j] >= '0' && loc[j] <= '9' {
				j++
			}
			if j > i+1 && j < len(loc) && loc[j] == ']' {
				b.WriteString("[]")
				i = j
				continue
			}
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// collectLocations fills locs and free directly from the structured rows of the route's Input. A
// failure to describe the Input leaves locs nil, which accepts everything: the check never refuses
// a location on a table it could not read.
func (r *wireRoute) collectLocations(a *App) {
	opts := jsoncodec.Options{Names: a.naming, Formats: a.formats, MaxDepth: a.limits.MaxDepth}
	locs := map[string]struct{}{}
	var free []string
	if len(r.in.provs) > 0 {
		// A Provider reads its own header, cookie or query keys, which the table does not list.
		free = append(free, "query", "header", "cookie")
	}
	if err := r.rows(opts, func(row wireRow) {
		if strings.HasPrefix(row.section, "response") {
			return
		}
		locs[row.section] = struct{}{}
		switch {
		case row.wireName == "(a map)" || strings.HasPrefix(row.wireName, "(XML"):
			free = append(free, row.section)
		case strings.HasPrefix(row.wireName, "("):
		default:
			full := row.section + "." + row.wireName
			if strings.HasPrefix(row.wireName, "[") {
				full = row.section + row.wireName
			}
			full = strings.ToLower(full)
			locs[full] = struct{}{}
			if i := strings.Index(full, "{}"); i >= 0 {
				free = append(free, full[:i])
			}
			if strings.HasPrefix(row.typ, "(recursive") {
				free = append(free, full)
			}
		}
	}); err != nil {
		return
	}
	r.free, r.locs = free, locs
}

// NamingPolicy turns a Go field name into its wire name (ADR 0011): the JSON member, the query
// parameter, the form field and the API document's property. One is chosen per app with
// Options.Naming; SnakeCase is the default and CamelCase the other one the core ships.
type NamingPolicy func(goName string) string

// SnakeCase is the default naming policy: ItemID is item_id.
func SnakeCase(goName string) string { return wire.SnakeCase(goName) }

// CamelCase is the lowerCamel naming policy: ItemID is itemId.
func CamelCase(goName string) string { return wire.CamelCase(goName) }

var (
	snakeCasePtr = reflect.ValueOf(SnakeCase).Pointer()
	camelCasePtr = reflect.ValueOf(CamelCase).Pointer()
	wireSnakePtr = reflect.ValueOf(wire.SnakeCase).Pointer()
	wireCamelPtr = reflect.ValueOf(wire.CamelCase).Pointer()
)

// normalizeNaming maps the exported SnakeCase and CamelCase wrappers to wire's own functions so
// jsoncodec's compiled-plan cache recognizes them across Apps.
func normalizeNaming(p NamingPolicy) wire.Policy {
	switch reflect.ValueOf(p).Pointer() {
	case snakeCasePtr:
		return wire.SnakeCase
	case camelCasePtr:
		return wire.CamelCase
	default:
		return wire.Policy(p)
	}
}
