package bites

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/testcodec"
	"github.com/nevindra/bites/internal/wire"
)

func init() {
	testcodec.Form = func(app any, v any) ([][2]string, []string, bool, error) { return app.(*App).formPairs(v) }
}

// formPairs writes v, the value of a Form section, as a client of the app sends it, for bitetest:
// the section is compiled as a route's is, and each text field written as Route.URL writes a
// query parameter.
func (a *App) formPairs(v any) (pairs [][2]string, files []string, multipart bool, err error) {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() || rv.Kind() != reflect.Struct {
		return nil, nil, false, fmt.Errorf("a Form is a struct whose fields are the form fields, not %T", v)
	}
	t := rv.Type()
	c := &compiler{a: a, method: "POST", inName: typeLabel(t), cfg: routeConfig{maxBody: math.MaxInt64, maxBodySet: true}}
	multipart = formHoldsFile(t)
	kind := secForm
	if multipart {
		kind = secMultipart
	}
	s, err := c.section(kind, typeLabel(t), t, 0)
	if err != nil {
		return nil, nil, false, err
	}
	p := reflect.New(t)
	p.Elem().Set(rv)
	types := sectionFieldTypes(t)
	for i := range s.fields {
		f := &s.fields[i]
		if f.file != nil {
			files = append(files, f.wire)
			continue
		}
		q := url.Values{}
		if err := appendQuery(q, f, types[i], unsafe.Add(p.UnsafePointer(), f.off)); err != nil {
			return nil, nil, false, fmt.Errorf("%s %v", f.goPath, err)
		}
		for _, k := range slices.Sorted(maps.Keys(q)) {
			for _, val := range q[k] {
				pairs = append(pairs, [2]string{k, val})
			}
		}
	}
	return pairs, files, multipart, nil
}

// maxEchoedKey bounds a client-supplied field name echoed in a location (ADR 0012).
const maxEchoedKey = 64

const (
	msgUnknownField = "unknown field"
	msgUnknownQuery = "unknown query parameter"
	msgFormType     = "the body must be sent as application/x-www-form-urlencoded"
	msgFormNotMP    = "the body must be sent as application/x-www-form-urlencoded: this form has no file field, so it is not read as multipart/form-data"
	msgFormFields   = "request body has too many fields"
)

// formSection compiles the Form section of an Input (ADR 0044). t is a struct whose fields are
// the form's fields, decoded exactly like a Query section's (ADR 0042). A Form that holds a file
// field is read as multipart/form-data (multipart.go); one that holds none is read as
// application/x-www-form-urlencoded only, so that its body is read whole like a JSON body, with
// Decompress and Idempotency, and a multipart body sent to it is a 415 that says so.
func (c *compiler) formSection(goPath string, t reflect.Type, off uintptr) (*bodyPlan, error) {
	if t.Kind() == reflect.Pointer {
		return nil, refusalf("%s is a pointer; a section is a struct taken by value, and a pointer cannot say whether nil meant absent or null", goPath)
	}
	if k, _, _, _ := wire.PresenceOf(t); k != wire.None || t.Kind() != reflect.Struct {
		return nil, refusalf("%s is %s; a Form is a struct whose fields are the form fields, and a field that may be missing is an Opt inside it", goPath, typeLabel(t))
	}
	if formHoldsFile(t) {
		return c.multipartForm(goPath, t, off)
	}
	s, err := c.section(secForm, goPath, t, off)
	if err != nil {
		return nil, err
	}
	s.unknown = c.cfg.unknown
	return &bodyPlan{kind: bodyForm, off: off, form: s}, nil
}

// readForm reads and decodes a urlencoded Form body. It answers 415 for another media type, 413 for a body
// over the limit or a form with more than maxFields fields, and collects every field error.
// It reports false when it has already answered.
func (b *bodyPlan) readForm(ex *engine.Exchange, in unsafe.Pointer, errs *jsoncodec.Errors, cfg *routeConfig, maxFields int) bool {
	head := ex.Head()
	if (head.Chunked || head.ContentLength > 0) && !isFormContentType(head) {
		msg := msgFormType
		if isMultipartContentType(head) {
			msg = msgFormNotMP
		}
		problem(ex, 415, msg)
		return false
	}
	body, err := ex.ReadBody(cfg.maxBody, cfg.bodyTimeout)
	if err != nil {
		var he *h1.Error
		if errors.As(err, &he) {
			problem(ex, he.Status, he.Reason)
		} else {
			problem(ex, 400, "")
		}
		return false
	}
	body, ok := decoded(ex, body, cfg)
	if !ok {
		return false
	}
	// Counted before anything is decoded, so a body of a million '&' costs one scan. n separators
	// bound n+1 fields, so the form is over the limit when the separators reach it.
	if maxFields > 0 && bytes.Count(body, ampersand) >= maxFields {
		problem(ex, 413, msgFormFields)
		return false
	}
	decodeForm(b.form, body, in, ex.Slab(), errs)
	return true
}

var ampersand = []byte{'&'}

//go:noinline
func decodeForm(s *textSection, body []byte, in unsafe.Pointer, slab *wire.Slab, errs *jsoncodec.Errors) {
	r := textRun{sec: s, base: unsafe.Add(in, s.off), slab: slab, errs: errs}
	for r.phase = 0; r.phase < 2; r.phase++ {
		if r.phase == 0 && s.lists == 0 {
			continue
		}
		wire.EachQuery(body, r.formPair)
	}
	r.finish()
}

// formPair looks up one key and hands its value to the field. A key the type does not have is an
// error naming it, unless the route accepts unknown members (ADR 0015); it is reported in the
// second pass only, so that a list's count pass does not report it twice.
func (r *textRun) formPair(key, value []byte) bool {
	var idx int
	var ok bool
	var name string
	if bytes.IndexByte(key, '%') < 0 && bytes.IndexByte(key, '+') < 0 {
		if idx, ok = r.sec.lookup(key); !ok && r.phase == 1 {
			name = string(key)
		}
	} else if k, err := r.slab.Unescape(key, true); err == nil {
		idx, ok = r.sec.lookup(unsafe.Slice(unsafe.StringData(k), len(k)))
		name = k
	} else {
		if r.phase == 1 {
			addError(r.errs, "body", msgEscape)
		}
		return true
	}
	switch {
	case ok:
		r.offer(idx, value)
	case r.phase == 1 && !r.sec.unknown:
		addError(r.errs, "body."+clipKey(name), msgUnknownField)
	}
	return true
}

// clipKey cuts a client-supplied name to 64 bytes on a rune boundary.
func clipKey(n string) string {
	if len(n) <= maxEchoedKey {
		return n
	}
	i := maxEchoedKey
	for i > 0 && n[i]&0xC0 == 0x80 {
		i--
	}
	return n[:i]
}

// isFormContentType accepts application/x-www-form-urlencoded, any case, parameters ignored.
func isFormContentType(head *h1.Request) bool {
	for i := range head.Headers {
		h := &head.Headers[i]
		if !equalFold(h.Name, "content-type") {
			continue
		}
		v := h.Value
		if i := bytes.IndexByte(v, ';'); i >= 0 {
			v = v[:i]
		}
		return equalFold(bytes.TrimSpace(v), "application/x-www-form-urlencoded")
	}
	return false
}

// isMultipartContentType reports whether the body is declared multipart/form-data, for the 415 of
// a form with no file field. It runs on the error path only.
func isMultipartContentType(head *h1.Request) bool {
	for i := range head.Headers {
		h := &head.Headers[i]
		if equalFold(h.Name, "content-type") {
			v, _, _ := bytes.Cut(h.Value, []byte{';'})
			return equalFold(bytes.TrimSpace(v), "multipart/form-data")
		}
	}
	return false
}

// maxListedKeys is how many declared query keys the message of an unknown one lists.
const maxListedKeys = 8

// unknownQueryMessage is the sentence for a query key the section does not name: the plain
// sentence, then the declared key nearest to it when one is close, then the keys the route takes
// (ADR 0042). It runs on the error path only, so the strings it builds cost the success path
// nothing. Only names the route declares are written, and the route's middleware has already run
// by the time a query is decoded, so a client the route's sign-in refuses never sees them.
func (s *textSection) unknownQueryMessage(key string) string {
	if len(s.keys) == 0 {
		return msgUnknownQuery + "; this route takes no query parameters"
	}
	var b strings.Builder
	b.WriteString(msgUnknownQuery)
	if near, ok := nearestKey(key, s.keys); ok {
		b.WriteString(`; did you mean "`)
		b.WriteString(near)
		if s.fields[s.byName[near]].mapT != nil {
			b.WriteString("[key]")
		}
		b.WriteString(`"?`)
	}
	b.WriteString("; this route takes ")
	for i, k := range s.keys {
		if i == maxListedKeys {
			b.WriteString(", and ")
			b.WriteString(strconv.Itoa(len(s.keys) - maxListedKeys))
			b.WriteString(" more")
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(k)
		if s.fields[i].mapT != nil {
			b.WriteString("[key]")
		}
	}
	return b.String()
}

// nearestKey is the declared key closest to key, if one is close enough to be a misspelling and
// not another parameter. Case, '_' and '-' are not differences (userId, user_id and user-id are
// one name), and past that a key is near when an edit distance of one (two for a name of eight
// bytes or more, three for sixteen or more) turns one into the other, a swap of two neighbours
// counting as one edit. A tie goes to the key declared first. A declared key that is the sent
// key with its separators removed is always near, however long.
func nearestKey(key string, declared []string) (string, bool) {
	k := foldKey(key)
	best, bestD := "", 1<<30
	for _, d := range declared {
		dk := foldKey(d)
		dist := editDistance(k, dk)
		longer := max(len(k), len(dk))
		limit := 1 + longer/8
		if dist <= limit && dist < bestD {
			best, bestD = d, dist
		}
	}
	return best, bestD != 1<<30
}

// foldKey lower-cases a key and drops '_' and '-'.
func foldKey(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '_' || c == '-':
		case 'A' <= c && c <= 'Z':
			b.WriteByte(c + 'a' - 'A')
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// editDistance is the optimal string alignment distance of a and b: insertions, deletions,
// substitutions and the swap of two neighbours, each one edit. The keys are cut to 64 bytes, so
// the table is small.
func editDistance(a, b string) int {
	prev2 := make([]int, len(b)+1)
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(b)]
}
