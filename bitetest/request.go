package bitetest

import (
	"bytes"
	"encoding"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nevindra/bites/internal/testcodec"
)

// Form is the body of a form request: the field names a browser sends, which are the wire names
// the route reads, each with its value. A value is a string or anything that prints as one (a
// number, a bool, a time.Time as RFC 3339, a fmt.Stringer or an encoding.TextMarshaler); a slice
// sends the field once for each element, which is how a list field arrives; a nil value is left
// out, as an absent Opt is; a FileField, or a slice of them, is a file. PostForm sends it
// urlencoded, or as multipart/form-data when it holds a file.
//
//	bitetest.Form{"title": "dot", "tags": []string{"a", "b"}, "file": bitetest.File("x.png", png)}
type Form map[string]any

// FileField is a file of a Form, made with File. Its Name is the file name sent with it and its
// Data the bytes; ContentType is the media type declared for it, application/octet-stream when
// empty (bites checks the content, never this).
type FileField struct {
	// Name is the file name sent with the file; "upload" when empty, since a file part needs one.
	Name string
	// ContentType is the media type the client declares for the file; application/octet-stream
	// when empty.
	ContentType string
	// Data is the file's bytes.
	Data []byte
}

// File is a file for a Form: name is the file name a browser sends, data its bytes.
//
//	bitetest.Form{"cover": bitetest.File("c.png", png)}
func File(name string, data []byte) FileField { return FileField{Name: name, Data: data} }

// formFile is one file of a multipart body being written.
type formFile struct {
	field string
	FileField
}

// requestBytes is r on the wire, with its JSON written as the app writes JSON. A Request with two
// of Body, JSON and Form, or a JSON value the app's codec cannot write, fails the test.
func (c *Client) requestBytes(r Request) []byte {
	c.tb.Helper()
	given := 0
	for _, has := range []bool{r.Body != nil, r.JSON != nil, r.Form != nil} {
		if has {
			given++
		}
	}
	if given > 1 {
		c.tb.Fatalf("bitetest: the Request to %s %s has more than one of Body, JSON and Form: give JSON for a Go value written as the app writes JSON, Form for a form written as the route reads it, or Body for the bytes themselves, one of them", r.Method, r.Target)
	}
	if r.Form != nil {
		r = c.formRequest(r)
	}
	if r.JSON != nil {
		if hint := bodyWrapper(r.JSON); hint != "" {
			c.tb.Fatalf("bitetest: the JSON of the Request to %s %s is a %T, a Body type of bites and not a JSON value: %s", r.Method, r.Target, r.JSON, hint)
		}
		b, err := testcodec.Encode(c.srv.getApp(), r.JSON)
		if err != nil {
			c.tb.Fatalf("bitetest: writing the JSON of the Request to %s %s, a %T, as the app writes JSON: %v; send hand-written JSON in Body instead", r.Method, r.Target, r.JSON, err)
		}
		r.Body = b
		r.Header = withContentType(r.Header, "application/json")
	}
	return wireBytes(r)
}

// withContentType is h with Content-Type set to ct, unless h has one; h itself is not changed.
func withContentType(h map[string][]string, ct string) map[string][]string {
	if hasHeader(h, "Content-Type") {
		return h
	}
	out := make(map[string][]string, len(h)+1)
	for k, v := range h {
		out[k] = v
	}
	out["Content-Type"] = []string{ct}
	return out
}

// formRequest writes the Form of r into its Body, as the route reads it.
func (c *Client) formRequest(r Request) Request {
	c.tb.Helper()
	var pairs [][2]string
	var files []formFile
	multipart := false
	switch f := r.Form.(type) {
	case Form:
		pairs, files = formParts(f)
		multipart = len(files) > 0
	default:
		var fileFields []string
		var err error
		pairs, fileFields, multipart, err = testcodec.Form(c.srv.getApp(), r.Form)
		if err != nil {
			c.tb.Fatalf("bitetest: writing the Form of the Request to %s %s, a %T, as a client of the app writes it: %v; send a bitetest.Form to give the fields yourself", r.Method, r.Target, r.Form, err)
		}
		if len(fileFields) > 0 {
			c.tb.Logf("bitetest: the Form of the Request to %s %s, a %T, has file fields (%s) that a value cannot fill, so none is sent: give a bitetest.Form with File values to send a file", r.Method, r.Target, r.Form, strings.Join(fileFields, ", "))
		}
	}
	if !multipart {
		var b strings.Builder
		for i, p := range pairs {
			if i > 0 {
				b.WriteByte('&')
			}
			b.WriteString(url.QueryEscape(p[0]))
			b.WriteByte('=')
			b.WriteString(url.QueryEscape(p[1]))
		}
		r.Body = []byte(b.String())
		r.Form = nil
		r.Header = withContentType(r.Header, "application/x-www-form-urlencoded")
		return r
	}
	boundary := formBoundary(pairs, files)
	var b bytes.Buffer
	for _, p := range pairs {
		fmt.Fprintf(&b, "--%s\r\nContent-Disposition: form-data; name=%q\r\n\r\n%s\r\n", boundary, p[0], p[1])
	}
	for _, f := range files {
		name, ct := f.Name, f.ContentType
		if name == "" {
			name = "upload"
		}
		if ct == "" {
			ct = "application/octet-stream"
		}
		fmt.Fprintf(&b, "--%s\r\nContent-Disposition: form-data; name=%q; filename=%q\r\nContent-Type: %s\r\n\r\n", boundary, f.field, name, ct)
		b.Write(f.Data)
		b.WriteString("\r\n")
	}
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	r.Body = b.Bytes()
	r.Form = nil
	r.Header = withContentType(r.Header, "multipart/form-data; boundary="+boundary)
	return r
}

// formParts splits a Form into its text fields and its files, each in the order of the field names.
func formParts(f Form) (pairs [][2]string, files []formFile) {
	names := make([]string, 0, len(f))
	for n := range f {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for _, v := range formValues(f[n]) {
			switch x := v.(type) {
			case FileField:
				files = append(files, formFile{field: n, FileField: x})
			default:
				pairs = append(pairs, [2]string{n, formText(v)})
			}
		}
	}
	return pairs, files
}

// formValues is the values one field of a Form sends: the elements of a slice, the value itself
// otherwise, none for nil.
func formValues(v any) []any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	if (rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array) && rv.Type().Elem().Kind() != reflect.Uint8 {
		out := make([]any, rv.Len())
		for i := range out {
			out[i] = rv.Index(i).Interface()
		}
		return out
	}
	return []any{v}
}

// formText is v as the text a browser sends.
func formText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case time.Time:
		return x.Format(time.RFC3339Nano)
	case encoding.TextMarshaler:
		if b, err := x.MarshalText(); err == nil {
			return string(b)
		}
	case fmt.Stringer:
		return x.String()
	}
	return fmt.Sprint(v)
}

// formBoundary is a multipart boundary that appears in none of the values and files it frames.
func formBoundary(pairs [][2]string, files []formFile) string {
	for n := 0; ; n++ {
		b := "bitetest-boundary-" + strconv.Itoa(n)
		clash := false
		for _, p := range pairs {
			clash = clash || strings.Contains(p[1], b)
		}
		for _, f := range files {
			clash = clash || bytes.Contains(f.Data, []byte(b))
		}
		if !clash {
			return b
		}
	}
}

// bodyWrapper says what to send instead when v is one of the Body types of bites that wrap or
// replace a JSON value, whose own fields would otherwise be written ({"value":...}); "" for any
// other value.
func bodyWrapper(v any) string {
	t := reflect.TypeOf(v)
	if t.PkgPath() != "github.com/nevindra/bites" {
		return ""
	}
	name := t.Name()
	switch {
	case strings.HasPrefix(name, "Raw["):
		return "give the value it decodes, in.Body.Value, as JSON"
	case name == "Upload", name == "BodyReader":
		return "an upload is not JSON: send the bytes in Body with their Content-Type"
	}
	return ""
}

// hasHeader reports whether h has a field called name, in any case.
func hasHeader(h map[string][]string, name string) bool {
	for k := range h {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// wireBytes is r on the wire, its body as Body holds it.
func wireBytes(r Request) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\n", r.Method, r.Target)
	has := map[string]bool{}
	for k, vs := range r.Header {
		has[strings.ToLower(k)] = true
		for _, v := range vs {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	if !has["host"] {
		b.WriteString("Host: test\r\n")
	}
	if len(r.Body) > 0 && !has["content-length"] && !has["transfer-encoding"] {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(r.Body))
	}
	b.WriteString("\r\n")
	b.Write(r.Body)
	return b.Bytes()
}

// remoteOf is the client address r is sent from.
func remoteOf(r Request) string {
	if r.Remote == "" {
		return "203.0.113.9:4000"
	}
	return r.Remote
}
