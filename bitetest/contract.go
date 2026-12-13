package bitetest

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"maps"
	"mime"
	"slices"
	"strconv"
	"strings"

	"github.com/nevindra/bites/internal/schemacheck"
	"github.com/nevindra/bites/internal/servehook"
)

// The contract check (ADR 0126): every answer a Client reads from a route the API document
// describes is held to that document, so a handler cannot answer what its own document, and the
// clients generated from it, do not allow. It runs here only, so the app pays nothing for it.

// WithoutContractCheck returns a Client that does not hold answers to the app's API document
// (see New), and shares this Client's cookies, header fields and test. It is for a test that
// provokes an answer the document does not describe on purpose, such as a middleware that
// rewrites a body or a status the route does not state. The Clients made from it (WithHeader,
// Fresh, For, ActingAs) do not check either.
//
//	c.WithoutContractCheck().Get("/legacy").Expect(299)
func (c *Client) WithoutContractCheck() *Client {
	out := *c
	out.noContract = true
	return &out
}

// document is the app's API document, read on the first answer it is needed for. It is nil when
// the set of types has none, which is logged once.
func (c *Client) document() *schemacheck.Document {
	s := c.srv
	s.docOnce.Do(func() {
		b, err := servehook.Document(s.app)
		if err == nil {
			s.doc, err = schemacheck.Parse(b)
		}
		if err != nil {
			c.tb.Logf("bitetest: answers are not checked against the API document, which cannot be built: %v", err)
		}
	})
	return s.doc
}

// operationOf is the document's operation for the request, or nil for a request no route of the
// document answers: an unmatched path, a mounted http.Handler, a Static or an Undocumented route.
func (c *Client) operationOf(method, target string) (*schemacheck.Document, map[string]any) {
	if c.noContract || c.srv == nil {
		return nil, nil
	}
	path, _, _ := strings.Cut(target, "?")
	if !strings.HasPrefix(path, "/") {
		return nil, nil
	}
	template, ok := servehook.Operation(c.srv.app, method, path)
	if !ok {
		return nil, nil
	}
	doc := c.document()
	if doc == nil {
		return nil, nil
	}
	op := doc.Operation(method, template)
	if op == nil && method == "HEAD" {
		op = doc.Operation("GET", template) // the implicit HEAD of a GET route (ADR 0018)
	}
	if op == nil {
		return nil, nil
	}
	return doc, op
}

// checkContract fails the test when resp, the answer to r, is not one the document describes.
func (c *Client) checkContract(r Request, resp *Response) {
	c.tb.Helper()
	doc, op := c.operationOf(r.Method, r.Target)
	if op == nil || resp.Status < 200 {
		return
	}
	conditional := false
	for name := range r.Header {
		conditional = conditional || strings.EqualFold(name, "If-None-Match") || strings.EqualFold(name, "If-Modified-Since")
	}
	if found := contractViolations(c.tb.Logf, doc, op, r.Method, conditional, resp); len(found) > 0 {
		body := resp.Body
		if len(body) > 2000 {
			body = append(slices.Clone(body[:2000]), "..."...)
		}
		c.tb.Errorf("bitetest: %s answered %d, which the app's API document does not describe (contract drift):\n  %s\nbody: %s\n"+
			"Make the handler answer what its output type and options say, or change them (ErrorStatuses, MediaType, a field's validate tag). "+
			"A test that provokes this on purpose sends it from c.WithoutContractCheck().",
			resp.req, resp.Status, strings.Join(found, "\n  "), body)
	}
}

// contractViolations is how resp differs from the responses of op, one line each.
func contractViolations(logf func(string, ...any), doc *schemacheck.Document, op map[string]any, method string, conditional bool, resp *Response) []string {
	responses, _ := op["responses"].(map[string]any)
	status := strconv.Itoa(resp.Status)
	described, ok := responses[status].(map[string]any)
	if !ok && resp.Status >= 400 {
		described, ok = responses["default"].(map[string]any)
	}
	if !ok && resp.Status < 300 {
		described, ok = runtimeStatus(doc, responses)
	}
	if !ok {
		if resp.Status == 304 && conditional {
			return nil // the answer to a conditional request is HTTP's, whatever the handler returns
		}
		codes := slices.Sorted(maps.Keys(responses))
		return []string{fmt.Sprintf("status: the document lists %s for this operation, not %s", strings.Join(codes, ", "), status)}
	}
	described = doc.Deref(described)
	var out []string
	headers, _ := described["headers"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		h, _ := headers[name].(map[string]any)
		h = doc.Deref(h)
		values := resp.Header[strings.ToLower(name)]
		if len(values) == 0 {
			if h["required"] == true {
				out = append(out, "header."+name+": the document requires it, and the answer has none")
			}
			continue
		}
		if schema, ok := h["schema"].(map[string]any); ok {
			for _, v := range values {
				out = append(out, doc.Validate(schema, headerValue(doc.Deref(schema), v), "header."+name)...)
			}
		}
	}
	if method == "HEAD" || resp.Status == 204 || resp.Status == 304 {
		return out
	}
	content, _ := described["content"].(map[string]any)
	if len(content) == 0 {
		if len(resp.Body) > 0 {
			out = append(out, "body: the document states no body for this status, and the answer has one")
		}
		return out
	}
	ct := resp.Get("Content-Type")
	media, _, err := mime.ParseMediaType(ct)
	if len(resp.Body) == 0 {
		for _, m := range slices.Sorted(maps.Keys(content)) {
			if !jsonMedia(m) {
				return out // an empty text, stream or file is an answer
			}
		}
		return append(out, "body: the document states "+strings.Join(slices.Sorted(maps.Keys(content)), " or ")+", and the answer has no body")
	}
	if err != nil {
		return append(out, fmt.Sprintf("header.Content-Type: %q is not a media type", ct))
	}
	mt, ok := mediaTypeOf(content, media)
	if !ok {
		return append(out, fmt.Sprintf("header.Content-Type: the document states %s for this status, and the answer is %s",
			strings.Join(slices.Sorted(maps.Keys(content)), " or "), media))
	}
	body := resp.Body
	switch enc := resp.Get("Content-Encoding"); enc {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err == nil {
			body, err = io.ReadAll(zr)
		}
		if err != nil {
			return append(out, "body: it says Content-Encoding gzip and is not: "+err.Error())
		}
	default:
		logf("bitetest: the %s body of %s is not checked against the API document: bitetest decodes gzip only", enc, resp.req)
		return out
	}
	schema, _ := mt["schema"].(map[string]any)
	switch {
	case jsonMedia(media) && schema != nil:
		v, err := schemacheck.Decode(body)
		if err != nil {
			return append(out, "body: it is not JSON: "+err.Error())
		}
		out = append(out, doc.Validate(schema, v, "body")...)
	case media == "text/event-stream":
		if item := eventData(mt); item != nil {
			for i, data := range eventsData(body) {
				out = append(out, checkData(doc, item, data, "event["+strconv.Itoa(i)+"].data")...)
			}
		}
	}
	return out
}

// runtimeStatus is the success response that stands for a 2xx the document does not list: one
// whose body is not JSON. A Stream, Bytes or File states its own status at run time (206, say),
// which the document has no way to list.
func runtimeStatus(doc *schemacheck.Document, responses map[string]any) (map[string]any, bool) {
	for _, code := range slices.Sorted(maps.Keys(responses)) {
		if !strings.HasPrefix(code, "2") {
			continue
		}
		r, _ := responses[code].(map[string]any)
		content, _ := doc.Deref(r)["content"].(map[string]any)
		if len(content) > 0 && !slices.ContainsFunc(slices.Collect(maps.Keys(content)), jsonMedia) {
			return r, true
		}
	}
	return nil, false
}

// mediaTypeOf is the entry of content for media: its own, then its type/*, then */*. A type with
// the +json suffix is JSON, so it is held to the application/json entry.
func mediaTypeOf(content map[string]any, media string) (map[string]any, bool) {
	kind, _, _ := strings.Cut(media, "/")
	for _, key := range []string{media, kind + "/*", "*/*"} {
		if m, ok := content[key].(map[string]any); ok {
			return m, true
		}
	}
	if m, ok := content["application/json"].(map[string]any); ok && strings.HasSuffix(media, "+json") {
		return m, true
	}
	return nil, false
}

func jsonMedia(m string) bool {
	return m == "application/json" || strings.HasSuffix(m, "+json")
}

// headerValue is the text of a header as the JSON value its schema's type reads it as.
func headerValue(schema map[string]any, v string) any {
	switch schema["type"] {
	case "integer", "number":
		if n, err := schemacheck.Decode([]byte(v)); err == nil {
			return n
		}
	case "boolean":
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return v
}

// eventData is the schema of the JSON in an event's data, from the x-itemSchema bites writes for
// an Events answer, or nil when it states none.
func eventData(mt map[string]any) map[string]any {
	item, _ := mt["x-itemSchema"].(map[string]any)
	if item == nil {
		return nil
	}
	items := []any{item}
	if alts, ok := item["oneOf"].([]any); ok {
		items = alts
	}
	var data []any
	for _, it := range items {
		m, _ := it.(map[string]any)
		props, _ := m["properties"].(map[string]any)
		d, _ := props["data"].(map[string]any)
		s, ok := d["contentSchema"].(map[string]any)
		if !ok {
			return nil // an Events[string] beside it: its data is any text, and nothing says which answered
		}
		data = append(data, s)
	}
	switch len(data) {
	case 0:
		return nil
	case 1:
		return data[0].(map[string]any)
	}
	return map[string]any{"anyOf": data}
}

func checkData(doc *schemacheck.Document, schema map[string]any, data, at string) []string {
	v, err := schemacheck.Decode([]byte(data))
	if err != nil {
		return []string{at + ": it is not JSON: " + err.Error()}
	}
	return doc.Validate(schema, v, at)
}

// eventsData is the data of each event of a whole event stream, in order.
func eventsData(body []byte) []string {
	var out, data []string
	for line := range strings.SplitSeq(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n") {
		if line == "" {
			if data != nil {
				out = append(out, strings.Join(data, "\n"))
				data = nil
			}
			continue
		}
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			data = append(data, strings.TrimPrefix(v, " "))
		}
	}
	return out
}

// eventDataOf is the schema of the data of each event of op's 200 answer, or nil.
func eventDataOf(doc *schemacheck.Document, op map[string]any) map[string]any {
	responses, _ := op["responses"].(map[string]any)
	ok, _ := responses["200"].(map[string]any)
	content, _ := doc.Deref(ok)["content"].(map[string]any)
	mt, _ := content["text/event-stream"].(map[string]any)
	return eventData(mt)
}

// checkEvent fails the test when the data of an event is not what the document states.
func (e *EventStream) checkEvent(ev Event) {
	if e.data == nil || ev.comment || ev.Data == "" {
		return
	}
	e.tb.Helper()
	i := e.n
	e.n++
	if found := checkData(e.doc, e.data, ev.Data, "event["+strconv.Itoa(i)+"].data"); len(found) > 0 {
		e.tb.Errorf("bitetest: an event of %s is not one the app's API document describes (contract drift):\n  %s\ndata: %s",
			e.req, strings.Join(found, "\n  "), ev.Data)
	}
}
