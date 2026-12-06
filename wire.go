package bites

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/xmlcodec"
)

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
		if err := r.rows(tw, opts); err != nil {
			return err
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	return nil
}

func (r *wireRoute) rows(tw *tabwriter.Writer, opts jsoncodec.Options) error {
	label := typeLabel(r.inT)
	for _, s := range []*textSection{r.in.path, r.in.query, r.in.header, r.in.cookie} {
		wireSection(tw, s)
	}
	if b := r.in.body; b != nil {
		switch b.kind {
		case bodyBytes:
			fmt.Fprintf(tw, "  body\t%s.Body\t(raw bytes)\t[]byte\n", label)
		case bodyReader:
			fmt.Fprintf(tw, "  body\t%s.Body\t(raw stream)\tBodyReader\n", label)
		case bodyUpload:
			fmt.Fprintf(tw, "  body\t%s.Body\t(multipart parts)\tUpload\n", label)
		case bodyForm, bodyMultipart:
			wireSection(tw, b.form)
		default:
			bt, _ := r.inT.FieldByName("Body")
			if b.opt {
				fmt.Fprintf(tw, "  body\t%s.Body\t(may be absent)\t%s\n", label, typeText(bt.Type))
			}
			t := bodyValueType(bt.Type)
			if isOwn(t, "Raw[") {
				t = t.Field(0).Type
			}
			if b.xdec != nil {
				if err := walkXML(tw, "body", label+".Body", "", t); err != nil {
					return err
				}
				break
			}
			o := opts
			o.AllowUnknown = r.unknown
			if err := walkWire(tw, "body", label+".Body", "", t, o, jsoncodec.Decoding, nil); err != nil {
				return err
			}
		}
	}
	return r.responses(tw, opts)
}

// wireSection lists the fields of a text section; an Opt is marked optional and a list is its
// slice type.
func wireSection(tw *tabwriter.Writer, s *textSection) {
	if s == nil {
		return
	}
	for _, f := range s.fields {
		typ := typeText(f.typ)
		if !f.required && s.kind != secPath {
			typ += " (optional)"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", secNames[s.kind], f.goPath, f.wire, typ)
	}
}

// responses lists the body of each success answer, with the same choice of type answersOf makes
// for the API document.
func (r *wireRoute) responses(tw *tabwriter.Writer, opts jsoncodec.Options) error {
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
		if p.xenc != nil {
			return walkXML(tw, fmt.Sprintf("response %d", status), label, "", bt)
		}
		return walkWire(tw, fmt.Sprintf("response %d", status), label, "", bt, opts, jsoncodec.Encoding, nil)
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

// walkXML prints the members of the XML struct t by their XML locations (ADR 0120): Qty, @id,
// Line[].SKU, Tags.Tag[].
func walkXML(tw *tabwriter.Writer, section, goPath, wirePath string, t reflect.Type) error {
	sh, err := xmlcodec.Describe(t, xmlcodec.Options{AllowUnknown: true})
	if err != nil {
		return err
	}
	if wirePath == "" {
		fmt.Fprintf(tw, "  %s\t%s\t(XML, the element %s)\t%s\n", section, goPath, strings.TrimSpace(sh.Space+" "+sh.Local), typeText(t))
	}
	walkXMLShape(tw, section, goPath, wirePath, sh)
	return nil
}

func walkXMLShape(tw *tabwriter.Writer, section, goPath, wirePath string, sh *xmlcodec.Shape) {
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
			walkXMLShape(tw, section, goPath, wp, m.Struct)
			continue
		}
		typ := typeText(m.Field)
		if m.Optional && !m.List {
			typ += " (optional)"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", section, gp, wp, typ)
		if m.Struct != nil {
			walkXMLShape(tw, section, gp, wp, m.Struct)
		}
	}
}

// walkWire prints the fields of t, the body or response type, through the codec's own Describe, and
// descends into nested structs, lists and maps. wirePath is the dotted wire path so far, and stack
// the struct types being walked, so a recursive type is printed once and then named.
func walkWire(tw *tabwriter.Writer, section, goPath, wirePath string, t reflect.Type, o jsoncodec.Options, dir jsoncodec.Direction, stack []reflect.Type) error {
	sh, err := jsoncodec.Describe(t, o, dir)
	if err != nil {
		return err
	}
	switch sh.Kind {
	case jsoncodec.KindOpt, jsoncodec.KindNull, jsoncodec.KindPtr, jsoncodec.KindRaw:
		return walkWire(tw, section, goPath, wirePath, sh.Elem, o, dir, stack)
	case jsoncodec.KindSlice, jsoncodec.KindArray:
		if wirePath == "" {
			fmt.Fprintf(tw, "  %s\t%s\t(a list)\t%s\n", section, goPath, typeText(t))
		}
		return walkWire(tw, section, goPath, wirePath+"[]", sh.Elem, o, dir, stack)
	case jsoncodec.KindMap:
		if wirePath == "" {
			fmt.Fprintf(tw, "  %s\t%s\t(a map)\t%s\n", section, goPath, typeText(t))
		}
		return walkWire(tw, section, goPath, wirePath+"{}", sh.Elem, o, dir, stack)
	case jsoncodec.KindStruct:
	default:
		if wirePath == "" {
			fmt.Fprintf(tw, "  %s\t%s\t(the value)\t%s\n", section, goPath, typeText(t))
		}
		return nil
	}
	for _, s := range stack {
		if s == t {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t(recursive: %s)\n", section, goPath, wirePath, typeLabel(t))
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
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", section, gp, wp, typeText(f.Type))
		if inner.Kind == jsoncodec.KindStruct || inner.Elem != nil {
			if err := descend(tw, section, gp, wp, f.Type, o, dir, stack); err != nil {
				return err
			}
		}
	}
	return nil
}

// descend lists the fields below a field that holds a struct, directly or inside Opt, Null, a
// list or a map. A list or map of plain values has nothing below it.
func descend(tw *tabwriter.Writer, section, goPath, wirePath string, t reflect.Type, o jsoncodec.Options, dir jsoncodec.Direction, stack []reflect.Type) error {
	sh, err := jsoncodec.Describe(t, o, dir)
	if err != nil {
		return err
	}
	switch sh.Kind {
	case jsoncodec.KindOpt, jsoncodec.KindNull, jsoncodec.KindPtr, jsoncodec.KindRaw:
		return descend(tw, section, goPath, wirePath, sh.Elem, o, dir, stack)
	case jsoncodec.KindSlice, jsoncodec.KindArray:
		return descend(tw, section, goPath+"[]", wirePath+"[]", sh.Elem, o, dir, stack)
	case jsoncodec.KindMap:
		return descend(tw, section, goPath+"{}", wirePath+"{}", sh.Elem, o, dir, stack)
	case jsoncodec.KindStruct:
		return walkWire(tw, section, goPath, wirePath, t, o, dir, stack)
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

// collectLocations fills locs and free from the rows of the route's Input. A failure to describe
// the Input leaves locs nil, which accepts everything: the check never refuses a location on a
// table it could not read.
func (r *wireRoute) collectLocations(a *App) {
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 8, 1, '\t', 0)
	opts := jsoncodec.Options{Names: a.naming, Formats: a.formats, MaxDepth: a.limits.MaxDepth}
	if err := r.rows(tw, opts); err != nil {
		return
	}
	if err := tw.Flush(); err != nil {
		return
	}
	locs := map[string]struct{}{}
	var free []string
	if len(r.in.provs) > 0 {
		// A Provider reads its own header, cookie or query keys, which the table does not list.
		free = append(free, "query", "header", "cookie")
	}
	for line := range strings.SplitSeq(buf.String(), "\n") {
		var cols []string
		for c := range strings.SplitSeq(line, "\t") {
			if c = strings.TrimSpace(c); c != "" {
				cols = append(cols, c)
			}
		}
		if len(cols) < 3 || strings.HasPrefix(cols[0], "response") {
			continue
		}
		section, wire := cols[0], cols[2]
		locs[section] = struct{}{}
		switch {
		case wire == "(a map)" || strings.HasPrefix(wire, "(XML"):
			free = append(free, section)
		case strings.HasPrefix(wire, "("):
		default:
			full := section + "." + wire
			if strings.HasPrefix(wire, "[") {
				full = section + wire
			}
			full = strings.ToLower(full)
			locs[full] = struct{}{}
			if i := strings.Index(full, "{}"); i >= 0 {
				free = append(free, full[:i])
			}
			if strings.HasPrefix(cols[len(cols)-1], "(recursive") {
				free = append(free, full)
			}
		}
	}
	r.free, r.locs = free, locs
}
