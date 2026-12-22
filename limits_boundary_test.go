package bites_test

// The boundary table (ADR 0003, ADR 0033): every number a Limits field states, read from its doc
// comment, held at it and one past it. A change to the code behind a limit keeps its row or adds
// one; TestEveryFieldOfOptionsAndLimitsHasARowOrAReason fails for a field with neither.
//
// A row is written from the comment, not from the code. A row sends one request over its limit,
// and a value of math.MaxInt64 is met with a request just past the default, never one near it.
// What a request full of unknown keys costs is held in budget_test.go, which counts allocations
// and so cannot run among these rows.
// The rows of the timeouts are in limits_boundary_time_test.go, those of the WebSocket numbers in
// limits_boundary_ws_test.go; the fields with no row here are listed in boundary_census_test.go.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// boundaryRow is one number of one field, or of one route option.
type boundaryRow struct {
	field string // as the census names it
	says  string // the words of the doc comment the row reads, with the number it states
	name  string // the way the number is reached and the value it has
	run   func(t *testing.T)
}

func TestEveryNumberALimitsFieldStatesHoldsAtItAndOnePastIt(t *testing.T) {
	var rows []boundaryRow
	rows = append(rows, bodyRows()...)
	rows = append(rows, headAndFieldRows()...)
	rows = append(rows, formRows()...)
	rows = append(rows, connectionRows()...)
	rows = append(rows, timeRows()...)
	rows = append(rows, socketRows()...)
	rows = append(rows, optionRows()...)
	rows = append(rows, derivedRows()...)
	rows = append(rows, twoAppRows()...)
	for _, r := range rows {
		t.Run(r.field+"/"+r.name, func(t *testing.T) {
			t.Parallel()
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("the row that failed: %s, whose doc comment says %q", r.field, r.says)
				}
			})
			r.run(t)
		})
	}
}

// ---- the app and the requests of the rows ----

func boundaryApp(t *testing.T, set func(o *bites.Options), register func(app *bites.App)) *bitetest.Client {
	t.Helper()
	o := bites.Options{Logger: slog.New(slog.DiscardHandler)}
	if set != nil {
		set(&o)
	}
	app := bites.New(o)
	register(app)
	return bitetest.New(t, app)
}

// sendRaw writes raw on a connection of its own and reads one answer.
func sendRaw(t *testing.T, c *bitetest.Client, raw string) *bitetest.Response {
	t.Helper()
	conn := c.Conn("203.0.113.9:4000")
	defer conn.Close()
	// The server may answer and close before the whole request is read, so a write error is not
	// the test's: the answer is what the row reads.
	go io.WriteString(conn, raw)
	return c.ReadResponse(conn, false)
}

func wantStatus(t *testing.T, what string, r *bitetest.Response, status int, holds string) {
	t.Helper()
	if r.Status != status || !strings.Contains(r.Text(), holds) {
		t.Fatalf("%s: answered %d %.300s, want %d holding %q", what, r.Status, r.Text(), status, holds)
	}
}

// accepted is what every handler of the table answers: how much of the thing it was given, so a
// limit that lets a request in and cuts it short is seen.
type accepted struct {
	N int `json:"n"`
}

func wantAll(t *testing.T, what string, r *bitetest.Response, n int) {
	t.Helper()
	wantStatus(t, what, r, 200, fmt.Sprintf(`{"n":%d}`, n))
}

// sizeRow holds a number that counts something a request carries: that many are accepted and
// all reach the handler, and one more is refused.
type sizeRow struct {
	field, says, reach string
	def                int64 // the default the comment states
	min                int64 // the smallest count the reach can carry
	option             bool  // the number is a route option, which has no default of its own
	unlimited          int64 // the largest value the field's type takes
	limits             func(l *bites.Limits, n int64)
	route              func(app *bites.App, n int64) // n is the value of a route option
	send               func(t *testing.T, c *bitetest.Client, n int) *bitetest.Response
	refused            int
	located            string // what the refusal's body holds
}

func (s sizeRow) rows() []boundaryRow {
	type value struct {
		name string
		set  int64 // the value given to the field; 0 leaves the default
		at   int64 // the count that is exactly the limit
		over bool  // whether one past it is refused
	}
	values := []value{
		{"the default " + strconv.FormatInt(s.def, 10), 0, s.def, true},
		{"set to " + strconv.FormatInt(s.min, 10), s.min, s.min, true},
		{"set to twice the default", 2 * s.def, 2 * s.def, true},
		{"set to the largest value of its type", s.unlimited, s.def + 1, false},
	}
	if s.option {
		values = values[1:]
	}
	var rows []boundaryRow
	for _, v := range values {
		rows = append(rows, boundaryRow{field: s.field, says: s.says, name: s.reach + " " + v.name, run: func(t *testing.T) {
			c := boundaryApp(t, func(o *bites.Options) {
				if s.limits != nil && v.set != 0 {
					s.limits(&o.Limits, v.set)
				}
			}, func(app *bites.App) { s.route(app, v.set) })
			at := s.send(t, c, int(v.at))
			wantAll(t, fmt.Sprintf("%s %d, a request carrying %d", s.field, v.at, v.at), at, int(v.at))
			if v.over {
				wantStatus(t, fmt.Sprintf("%s %d, a request carrying %d", s.field, v.at, v.at+1), s.send(t, c, int(v.at+1)), s.refused, s.located)
			}
		}})
	}
	return rows
}

// ---- MaxBody: the JSON, []byte, urlencoded, gzip, chunked, streamed and multipart reaches ----

type bodyReach struct {
	name  string
	min   int64
	route func(app *bites.App, opts []bites.RouteOption)
	send  func(t *testing.T, c *bitetest.Client, n int) *bitetest.Response
	// needsOption marks a route that is refused without a MaxBody of its own.
	needsOption bool
}

// jsonBody is a JSON object of exactly n bytes, n at least 8.
func jsonBody(n int) []byte { return []byte(`{"s":"` + strings.Repeat("x", n-8) + `"}`) }

func postBytes(c *bitetest.Client, contentType string, body []byte, header ...string) *bitetest.Response {
	h := map[string][]string{"Content-Type": {contentType}}
	for i := 0; i+1 < len(header); i += 2 {
		h[header[i]] = []string{header[i+1]}
	}
	return c.Do(bitetest.Request{Method: "POST", Target: "/t", Header: h, Body: body})
}

func gzipped(p []byte) []byte {
	var b bytes.Buffer
	w, _ := gzip.NewWriterLevel(&b, gzip.BestSpeed)
	w.Write(p)
	w.Close()
	return b.Bytes()
}

// multipartOf is a multipart body of exactly n bytes: one field, and a preamble that pads it.
func multipartOf(n int) []byte {
	const part = "--B\r\nContent-Disposition: form-data; name=\"a\"; filename=\"a.txt\"\r\n\r\nx\r\n--B--\r\n"
	return []byte(strings.Repeat("p", n-len(part)-2) + "\r\n" + part)
}

const smallestMultipart = 90

func bodyReaches() []bodyReach {
	jsonRoute := func(app *bites.App, opts []bites.RouteOption) {
		app.Public().Post("/t", func(_ context.Context, in struct{ Body struct{ S string } }) (accepted, error) {
			return accepted{len(in.Body.S) + 8}, nil
		}, opts...)
	}
	return []bodyReach{
		{name: "a JSON body", min: 8, route: jsonRoute, send: func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
			return postBytes(c, "application/json", jsonBody(n))
		}},
		{name: "a gzip JSON body", min: 1000, route: func(app *bites.App, opts []bites.RouteOption) {
			jsonRoute(app, append([]bites.RouteOption{bites.Decompress()}, opts...))
		}, send: func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
			return postBytes(c, "application/json", gzipped(jsonBody(n)), "Content-Encoding", "gzip")
		}},
		{name: "a chunked JSON body", min: 8, route: jsonRoute, send: func(t *testing.T, c *bitetest.Client, n int) *bitetest.Response {
			body := jsonBody(n)
			return sendRaw(t, c, fmt.Sprintf("POST /t HTTP/1.1\r\nHost: t\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", len(body), body))
		}},
		{name: "a []byte body", min: 1, route: func(app *bites.App, opts []bites.RouteOption) {
			app.Public().Post("/t", func(_ context.Context, in struct{ Body []byte }) (accepted, error) {
				return accepted{len(in.Body)}, nil
			}, opts...)
		}, send: func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
			return postBytes(c, "application/octet-stream", bytes.Repeat([]byte("x"), n))
		}},
		{name: "a urlencoded Form", min: 2, route: func(app *bites.App, opts []bites.RouteOption) {
			app.Public().Post("/t", func(_ context.Context, in struct{ Form struct{ A string } }) (accepted, error) {
				return accepted{len(in.Form.A) + 2}, nil
			}, opts...)
		}, send: func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
			return postBytes(c, "application/x-www-form-urlencoded", []byte("a="+strings.Repeat("x", n-2)))
		}},
		{name: "a BodyReader", min: 1, needsOption: true, route: func(app *bites.App, opts []bites.RouteOption) {
			app.Public().Post("/t", func(_ context.Context, in struct{ Body bites.BodyReader }) (accepted, error) {
				n, err := io.Copy(io.Discard, in.Body)
				return accepted{int(n)}, err
			}, opts...)
		}, send: func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
			return postBytes(c, "application/octet-stream", bytes.Repeat([]byte("x"), n))
		}},
		{name: "an Upload", min: smallestMultipart, needsOption: true, route: func(app *bites.App, opts []bites.RouteOption) {
			app.Public().Post("/t", func(_ context.Context, in struct{ Body bites.Upload }) (accepted, error) {
				for {
					p, err := in.Body.NextPart()
					if err == io.EOF {
						return accepted{}, nil
					}
					if err != nil {
						return accepted{}, err
					}
					if _, err := io.Copy(io.Discard, p); err != nil {
						return accepted{}, err
					}
				}
			}, opts...)
		}, send: func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
			return postBytes(c, "multipart/form-data; boundary=B", multipartOf(n))
		}},
	}
}

func bodyRows() []boundaryRow {
	const says = "request body per route, 1 MiB; over it is a 413"
	var rows []boundaryRow
	for _, r := range bodyReaches() {
		s := sizeRow{
			field: "Limits.MaxBody", says: says, reach: r.name, def: 1 << 20, min: r.min, unlimited: math.MaxInt64,
			limits: func(l *bites.Limits, n int64) { l.MaxBody = n },
			route:  func(app *bites.App, _ int64) { r.route(app, nil) },
			send:   r.send, refused: 413,
		}
		if !r.needsOption {
			rows = append(rows, s.rows()...)
		}
		s.field, s.says, s.option, s.limits = "MaxBody", "MaxBody sets the most bytes of request body this route reads; over it is a 413", true, nil
		s.route = func(app *bites.App, n int64) { r.route(app, []bites.RouteOption{bites.MaxBody(n)}) }
		if r.name == "an Upload" {
			// The handler answers no count: its parts hold one byte whatever the body's size.
			rows = append(rows, uploadBodyRows(r)...)
			continue
		}
		rows = append(rows, s.rows()...)
	}
	// One byte: the smallest limit there is.
	rows = append(rows, boundaryRow{field: "Limits.MaxBody", says: says, name: "a body of one byte set to 1", run: func(t *testing.T) {
		c := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxBody = 1 }, func(app *bites.App) {
			app.Public().Post("/t", func(_ context.Context, in struct{ Body []byte }) (accepted, error) {
				return accepted{len(in.Body)}, nil
			})
		})
		wantAll(t, "MaxBody 1, a body of 1 byte", postBytes(c, "application/octet-stream", []byte("7")), 1)
		wantStatus(t, "MaxBody 1, a body of 2 bytes", postBytes(c, "application/octet-stream", []byte("12")), 413, "")
	}})
	return rows
}

func uploadBodyRows(r bodyReach) []boundaryRow {
	var rows []boundaryRow
	for _, v := range []struct {
		name string
		set  int64
		at   int
		over bool
	}{
		{"set to the smallest upload", smallestMultipart, smallestMultipart, true},
		{"set to 2 MiB", 2 << 20, 2 << 20, true},
		{"set to the largest value of its type", math.MaxInt64, 1<<20 + 1, false},
	} {
		rows = append(rows, boundaryRow{field: "MaxBody", name: r.name + " " + v.name,
			says: "MaxBody sets the most bytes of request body this route reads; over it is a 413",
			run: func(t *testing.T) {
				c := boundaryApp(t, nil, func(app *bites.App) { r.route(app, []bites.RouteOption{bites.MaxBody(v.set)}) })
				wantStatus(t, fmt.Sprintf("MaxBody(%d), an upload of %d bytes", v.set, v.at), r.send(t, c, v.at), 200, "")
				if v.over {
					wantStatus(t, fmt.Sprintf("MaxBody(%d), an upload of %d bytes", v.set, v.at+1), r.send(t, c, v.at+1), 413, "")
				}
			}})
	}
	return rows
}

// ---- MaxHead, MaxFields, MaxDepth ----

// headOf is a GET head of exactly n bytes, the request line, the headers and the final CRLF.
func headOf(n int) string {
	const base = "GET /t HTTP/1.1\r\nHost: t\r\n"
	if pad := n - len(base) - len("\r\n") - len("X-Pad: \r\n"); pad >= 0 {
		return base + "X-Pad: " + strings.Repeat("p", pad) + "\r\n\r\n"
	}
	return base + "\r\n"
}

func headRoute(app *bites.App, _ int64) {
	app.Public().Get("/t", func(context.Context, struct{}) (accepted, error) { return accepted{}, nil })
}

func headAndFieldRows() []boundaryRow {
	const (
		headSays   = "request head, 8 KiB; over it is a 431"
		fieldsSays = "header or Form fields, or members of a Query map, 100; over it is a 431 (413 for a Form, 400 for a map)"
		depthSays  = "JSON nesting, 64; over it is a 400"
	)
	var rows []boundaryRow
	bare := len(headOf(0))
	for _, v := range []struct {
		name string
		set  int
		at   int
		over bool
	}{
		{"the default 8192", 0, 8192, true},
		{"set to the smallest head there is", bare, bare, false},
		{"set to 16384", 16384, 16384, true},
		{"set to the largest value of its type", math.MaxInt, 8193, false},
	} {
		rows = append(rows, boundaryRow{field: "Limits.MaxHead", says: headSays, name: "a head " + v.name, run: func(t *testing.T) {
			c := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxHead = v.set }, func(app *bites.App) { headRoute(app, 0) })
			wantStatus(t, fmt.Sprintf("MaxHead %d, a head of %d bytes", v.set, v.at), sendRaw(t, c, headOf(v.at)), 200, "")
			if v.over {
				wantStatus(t, fmt.Sprintf("MaxHead %d, a head of %d bytes", v.set, v.at+1), sendRaw(t, c, headOf(v.at+1)), 431, "Limits.MaxHead")
			}
		}})
	}
	rows = append(rows, boundaryRow{field: "Limits.MaxHead", says: headSays, name: "a head set to one byte less than the smallest there is", run: func(t *testing.T) {
		for _, set := range []int{1, bare - 1} {
			c := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxHead = set }, func(app *bites.App) { headRoute(app, 0) })
			wantStatus(t, fmt.Sprintf("MaxHead %d, a head of %d bytes", set, bare), sendRaw(t, c, headOf(bare)), 431, "Limits.MaxHead")
		}
	}})

	// Header fields: Host is one of them.
	headers := sizeRow{
		field: "Limits.MaxFields", says: fieldsSays, reach: "header fields", def: 100, min: 1, unlimited: math.MaxInt,
		limits: func(l *bites.Limits, n int64) { l.MaxFields = int(n) },
		route: func(app *bites.App, _ int64) {
			app.Public().Get("/t", func(_ context.Context, in struct{ bites.Request }) (accepted, error) {
				n := 1
				for i := 1; in.Header("X-"+strconv.Itoa(i)) != ""; i++ {
					n++
				}
				return accepted{n}, nil
			})
		},
		send: func(t *testing.T, c *bitetest.Client, n int) *bitetest.Response {
			var b strings.Builder
			b.WriteString("GET /t HTTP/1.1\r\nHost: t\r\n")
			for i := 1; i < n; i++ {
				fmt.Fprintf(&b, "X-%d: v\r\n", i)
			}
			b.WriteString("\r\n")
			return sendRaw(t, c, b.String())
		},
		refused: 431, located: "Limits.MaxFields",
	}
	rows = append(rows, headers.rows()...)

	form := headers
	form.reach, form.refused, form.located = "the fields of a urlencoded Form", 413, "too many fields"
	form.min = 8 // the request's own headers are held to the same number
	form.route = func(app *bites.App, _ int64) {
		app.Public().Post("/t", func(_ context.Context, in struct{ Form struct{ A []string } }) (accepted, error) {
			return accepted{len(in.Form.A)}, nil
		})
	}
	form.send = func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
		return postBytes(c, "application/x-www-form-urlencoded", []byte(strings.TrimSuffix(strings.Repeat("a=v&", n), "&")))
	}
	rows = append(rows, form.rows()...)

	query := headers
	query.reach, query.refused, query.located = "the members of a Query map", 400, "query.f"
	query.min = 8
	// One type for every value: the rows register it in Apps of their own, and each keeps the
	// MaxFields of its own (issue #191).
	query.route = func(app *bites.App, _ int64) { queryMapRoute[string](app) }
	query.send = func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
		var b strings.Builder
		b.WriteString("/t?")
		for i := range n {
			fmt.Fprintf(&b, "f[k%d]=v&", i)
		}
		return c.Get(strings.TrimSuffix(b.String(), "&"))
	}
	rows = append(rows, query.rows()...)

	// Depth counts the objects and arrays a value is inside of, itself included.
	depth := sizeRow{
		field: "Limits.MaxDepth", says: depthSays, def: 64, min: 1, unlimited: math.MaxInt,
		limits:  func(l *bites.Limits, n int64) { l.MaxDepth = int(n) },
		refused: 400,
	}
	rawDepth := depth
	rawDepth.reach, rawDepth.min = "arrays kept as raw JSON", 2
	rawDepth.route = func(app *bites.App, _ int64) {
		app.Public().Post("/t", func(_ context.Context, in struct{ Body []json.RawMessage }) (accepted, error) {
			return accepted{1 + strings.Count(string(in.Body[0]), "[")}, nil
		})
	}
	rawDepth.send = func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
		return postBytes(c, "application/json", []byte(strings.Repeat("[", n)+strings.Repeat("]", n)))
	}
	rows = append(rows, rawDepth.rows()...)

	typed := depth
	typed.reach = "objects and arrays read into a type"
	typed.route = func(app *bites.App, _ int64) {
		app.Public().Post("/t", func(_ context.Context, in struct{ Body boxed }) (accepted, error) {
			n := 1
			for b := in.Body; ; {
				inner, ok := b.C.Get()
				if !ok {
					return accepted{n}, nil
				}
				if n++; len(inner) == 0 {
					return accepted{n}, nil
				}
				n, b = n+1, inner[0]
			}
		})
	}
	typed.send = func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
		// An odd depth ends in an empty object, an even one in an empty array.
		inner, around := "{}", (n-1)/2
		if n%2 == 0 {
			inner, around = `{"c":[]}`, (n-2)/2
		}
		return postBytes(c, "application/json", []byte(strings.Repeat(`{"c":[`, around)+inner+strings.Repeat("]}", around)))
	}
	rows = append(rows, typed.rows()...)

	// A member nobody declared is skipped, and is still nesting.
	skipped := depth
	skipped.reach, skipped.min = "arrays in a member that is skipped", 2
	skipped.route = func(app *bites.App, _ int64) {
		app.Public().Post("/t", func(_ context.Context, in struct{ Body struct{ N int } }) (accepted, error) {
			return accepted{in.Body.N}, nil
		}, bites.AcceptUnknownMembers())
	}
	skipped.send = func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
		return postBytes(c, "application/json", fmt.Appendf(nil, `{"n":%d,"x":%s%s}`, n, strings.Repeat("[", n-1), strings.Repeat("]", n-1)))
	}
	rows = append(rows, skipped.rows()...)
	return rows
}

func queryMapRoute[K ~string](app *bites.App) {
	app.Public().Get("/t", func(_ context.Context, in struct {
		F map[K]string `query:"f"`
	}) (accepted, error) {
		return accepted{len(in.F)}, nil
	})
}

// boxed is JSON nesting read into a type: an object holding an array holding an object.
type boxed struct {
	C bites.Opt[[]boxed] `json:"c"`
}

// ---- MaxFieldBytes, MaxFormBytes, MaxParts, UploadMemory, UploadRetryAfter ----

type textForm struct {
	A []string
	F bites.Opt[bites.FormFile] `validate:"maxsize=1KiB"`
}

func textRoute(app *bites.App, _ int64) {
	app.Public().Post("/t", func(_ context.Context, in struct{ Form textForm }) (accepted, error) {
		n := 0
		for _, a := range in.Form.A {
			n += len(a)
		}
		return accepted{n}, nil
	})
}

func partsOf(values ...string) []byte {
	var b strings.Builder
	for _, v := range values {
		b.WriteString("--B\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n" + v + "\r\n")
	}
	b.WriteString("--B--\r\n")
	return []byte(b.String())
}

func formRows() []boundaryRow {
	const (
		fieldSays = "the most bytes of one text field of a multipart Form, 64 KiB; over it is a 413 located at the field"
		formSays  = "the most bytes of all the text fields of one multipart Form together, 1 MiB; over it is a 413 located at the field that passed it"
	)
	var rows []boundaryRow
	field := sizeRow{
		field: "Limits.MaxFieldBytes", says: fieldSays, reach: "one text field", def: 64 << 10, min: 1, unlimited: math.MaxInt,
		limits: func(l *bites.Limits, n int64) { l.MaxFieldBytes = int(n) },
		route:  textRoute,
		send: func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
			return postBytes(c, "multipart/form-data; boundary=B", partsOf(strings.Repeat("x", n)))
		},
		refused: 413, located: "form.a",
	}
	rows = append(rows, field.rows()...)

	// Two fields, so that the total is what passes and no one field does.
	total := sizeRow{
		field: "Limits.MaxFormBytes", says: formSays, reach: "two text fields", def: 1 << 20, min: 2, unlimited: math.MaxInt,
		limits: func(l *bites.Limits, n int64) { l.MaxFormBytes = int(n) },
		route:  textRoute,
		send: func(_ *testing.T, c *bitetest.Client, n int) *bitetest.Response {
			return postBytes(c, "multipart/form-data; boundary=B", partsOf(strings.Repeat("x", n/2), strings.Repeat("x", n-n/2)))
		},
		refused: 413, located: "form.a",
	}
	// Each field is under MaxFieldBytes only while that is larger than the total.
	wide := total.limits
	total.limits = func(l *bites.Limits, n int64) { wide(l, n); l.MaxFieldBytes = math.MaxInt }
	for _, row := range total.rows() {
		if strings.Contains(row.name, "the default") {
			run := func(t *testing.T) {
				c := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxFieldBytes = math.MaxInt }, func(app *bites.App) { textRoute(app, 0) })
				wantAll(t, "MaxFormBytes 1 MiB, 1 MiB of text", total.send(t, c, 1<<20), 1<<20)
				wantStatus(t, "MaxFormBytes 1 MiB, 1 MiB and a byte of text", total.send(t, c, 1<<20+1), 413, "form.a")
			}
			row.run = run
		}
		rows = append(rows, row)
	}

	for _, set := range []int{0, 1, 200} {
		limit := set
		if limit == 0 {
			limit = 128
		}
		rows = append(rows, boundaryRow{field: "MaxParts",
			says: "MaxParts sets the most parts one upload on this route may have; more is a 413. The default is 128",
			name: fmt.Sprintf("a multipart Form set to %d", set),
			run: func(t *testing.T) {
				c := boundaryApp(t, nil, func(app *bites.App) {
					var opts []bites.RouteOption
					if set != 0 {
						opts = append(opts, bites.MaxParts(set))
					}
					app.Public().Post("/t", func(_ context.Context, in struct{ Form textForm }) (accepted, error) {
						return accepted{len(in.Form.A)}, nil
					}, opts...)
				})
				send := func(n int) *bitetest.Response {
					return postBytes(c, "multipart/form-data; boundary=B", partsOf(make([]string, n)...))
				}
				wantAll(t, fmt.Sprintf("MaxParts %d, %d parts", limit, limit), send(limit), limit)
				wantStatus(t, fmt.Sprintf("MaxParts %d, %d parts", limit, limit+1), send(limit+1), 413, "")
			}})
	}

	rows = append(rows, uploadMemoryRows()...)
	rows = append(rows, retryAfterRows()...)
	return rows
}

// A file that does not fit in memory is written to Limits.UploadDir, so a directory that has been
// removed since New tells a file kept in memory (served) from one that spilled (not served).
func uploadMemoryRows() []boundaryRow {
	const says = "the bytes of multipart Form files all requests of the app keep in memory at once, 32 MiB; a file that would pass it is written to a temporary file. One request keeps at most 256 KiB of files in memory"
	var rows []boundaryRow
	// The 256 KiB of one request is taken with room for what the body says is left, so the row of
	// that number sends a KiB less than it at, and a byte more than it past.
	for _, v := range []struct {
		name          string
		set           int64
		kept, spilled int
	}{
		{"set to 1", 1, 1, 2},
		{"set to 4096", 4096, 4096, 4097},
		{"the default, held to the 256 KiB of one request", 0, 255 << 10, 256<<10 + 1},
		{"set to the largest value of its type, held to the 256 KiB of one request", math.MaxInt64, 255 << 10, 256<<10 + 1},
	} {
		rows = append(rows, boundaryRow{field: "Limits.UploadMemory", says: says, name: "a file " + v.name, run: func(t *testing.T) {
			dir := t.TempDir()
			c := boundaryApp(t, func(o *bites.Options) {
				o.Limits.UploadMemory, o.Limits.UploadDir = v.set, dir
			}, func(app *bites.App) {
				app.Public().Post("/t", func(_ context.Context, in struct {
					Form struct {
						F bites.FormFile `validate:"maxsize=1MiB"`
					}
				}) (accepted, error) {
					return accepted{int(in.Form.F.Size)}, nil
				})
			})
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			send := func(n int) *bitetest.Response {
				body := "--B\r\nContent-Disposition: form-data; name=\"f\"; filename=\"f.bin\"\r\n\r\n" + strings.Repeat("\x00", n) + "\r\n--B--\r\n"
				return postBytes(c, "multipart/form-data; boundary=B", []byte(body))
			}
			wantAll(t, fmt.Sprintf("UploadMemory %d, a file of %d bytes with no directory to spill to", v.set, v.kept), send(v.kept), v.kept)
			wantStatus(t, fmt.Sprintf("UploadMemory %d, a file of %d bytes with no directory to spill to", v.set, v.spilled), send(v.spilled), 500, "")
		}})
	}
	return rows
}

func retryAfterRows() []boundaryRow {
	const says = "the Retry-After duration sent on a 503 (code \"upload_busy\"), 5 s (rounded up to whole seconds, at least 1 s)"
	var rows []boundaryRow
	for _, v := range []struct {
		set  time.Duration
		want string
	}{
		{0, "5"}, {1, "1"}, {time.Second, "1"}, {time.Second + 1, "2"}, {90 * time.Second, "90"},
		{math.MaxInt64, "9223372037"},
	} {
		rows = append(rows, boundaryRow{field: "Limits.UploadRetryAfter", says: says, name: "set to " + v.set.String(), run: func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			c := boundaryApp(t, func(o *bites.Options) { o.Limits.UploadRetryAfter = v.set }, func(app *bites.App) {
				app.Public().Post("/t", func(context.Context, struct{ Body bites.Upload }) (accepted, error) {
					entered <- struct{}{}
					<-release
					return accepted{}, nil
				}, bites.MaxBody(1024), bites.MaxInFlight(1))
			})
			held := c.Conn("203.0.113.9:4000")
			defer held.Close()
			const head = "POST /t HTTP/1.1\r\nHost: t\r\nContent-Type: multipart/form-data; boundary=B\r\nContent-Length: 7\r\n\r\n"
			io.WriteString(held, head+"--B--\r\n")
			<-entered
			r := sendRaw(t, c, head+"--B--\r\n")
			if got := r.Get("Retry-After"); r.Status != 503 || got != v.want {
				t.Errorf("UploadRetryAfter %v: answered %d with Retry-After %q, want 503 with %q", v.set, r.Status, got, v.want)
			}
			release <- struct{}{}
			c.ReadResponse(held, false)
		}})
	}
	return rows
}

// ---- MaxConns and MaxRefusedDrain ----

func connectionRows() []boundaryRow {
	var rows []boundaryRow
	const getT = "GET /t HTTP/1.1\r\nHost: t\r\n\r\n"
	for _, set := range []int{1, 3} {
		rows = append(rows, boundaryRow{field: "Limits.MaxConns", says: "connections, 90% of the file descriptor limit",
			name: fmt.Sprintf("open connections set to %d", set),
			run: func(t *testing.T) {
				c := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxConns = set }, func(app *bites.App) { headRoute(app, 0) })
				var held []net.Conn
				for i := range set {
					conn := c.Conn("203.0.113.9:4000")
					defer conn.Close()
					io.WriteString(conn, getT)
					wantStatus(t, fmt.Sprintf("MaxConns %d, connection %d", set, i+1), c.ReadResponse(conn, false), 200, "")
					held = append(held, conn)
				}
				past := c.Conn("203.0.113.9:4000")
				defer past.Close()
				answered := make(chan *bitetest.Response, 1)
				go func() {
					io.WriteString(past, getT)
					answered <- c.ReadResponse(past, false)
				}()
				select {
				case r := <-answered:
					t.Fatalf("MaxConns %d: connection %d was answered %d while %d are open, want it to wait", set, set+1, r.Status, set)
				case <-time.After(50 * time.Millisecond):
				}
				held[0].Close()
				wantStatus(t, fmt.Sprintf("MaxConns %d, the waiting connection once one closed", set), <-answered, 200, "")
			}})
	}
	rows = append(rows, boundaryRow{field: "Limits.MaxConns", says: "connections, 90% of the file descriptor limit",
		name: "open connections set to the largest value of its type",
		run: func(t *testing.T) {
			c := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxConns = math.MaxInt }, func(app *bites.App) { headRoute(app, 0) })
			for range 3 {
				wantStatus(t, "MaxConns math.MaxInt, a connection", sendRaw(t, c, getT), 200, "")
			}
		}})

	const drainSays = "the most unread request body bytes the engine drains after an early response or refusal before closing the socket, 256 KiB"
	for _, v := range []struct {
		name string
		set  int64
		at   int
		over bool
	}{
		{"the default 262144", 0, 256 << 10, true},
		{"set to 1", 1, 1, true},
		{"set to 1 MiB", 1 << 20, 1 << 20, true},
		{"set to the largest value of its type", math.MaxInt64, 256<<10 + 1, false},
	} {
		rows = append(rows, boundaryRow{field: "Limits.MaxRefusedDrain", says: drainSays, name: "a refused body " + v.name, run: func(t *testing.T) {
			c := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxRefusedDrain = v.set }, func(app *bites.App) {
				headRoute(app, 0)
				app.Require(bites.APIKey("X-Key", bites.NewSecret("0123456789abcdef0123456789abcdef"))).Post("/no", func(context.Context, struct{}) (accepted, error) { return accepted{}, nil })
			})
			// The head alone is sent first, so all of the body is unread when the refusal is written.
			refused := func(n int) (next error) {
				conn := c.Conn("203.0.113.9:4000")
				defer conn.Close()
				fmt.Fprintf(conn, "POST /no HTTP/1.1\r\nHost: t\r\nContent-Length: %d\r\n\r\n", n)
				wantStatus(t, "the refusal", c.ReadResponse(conn, false), 401, "")
				go func() {
					conn.Write(make([]byte, n))
					io.WriteString(conn, getT)
				}()
				line := make([]byte, len("HTTP/1.1 200"))
				conn.SetReadDeadline(time.Now().Add(100 * 365 * 24 * time.Hour))
				_, next = io.ReadFull(conn, line)
				if next == nil && string(line) != "HTTP/1.1 200" {
					next = fmt.Errorf("read %q", line)
				}
				return next
			}
			if err := refused(v.at); err != nil {
				t.Errorf("MaxRefusedDrain %d, %d unread bytes: the next request on the connection was not answered: %v", v.set, v.at, err)
			}
			if v.over {
				if err := refused(v.at + 1); err == nil {
					t.Errorf("MaxRefusedDrain %d, %d unread bytes: the next request was answered, want the socket closed", v.set, v.at+1)
				}
			}
		}})
	}
	return rows
}

// ---- the numbers that are not Limits fields: MaxInFlight, the compression floors, Static ----

func optionRows() []boundaryRow {
	var rows []boundaryRow
	for _, set := range []int{1, 3, math.MaxInt} {
		rows = append(rows, boundaryRow{field: "MaxInFlight", says: "MaxInFlight bounds the uploads of this route running at once; a request over it is answered 503", name: "uploads at once set to " + strconv.Itoa(set), run: func(t *testing.T) {
			held := min(set, 4)
			entered, release := make(chan struct{}, 8), make(chan struct{})
			c := boundaryApp(t, nil, func(app *bites.App) {
				app.Public().Post("/t", func(context.Context, struct{ Body bites.Upload }) (accepted, error) {
					entered <- struct{}{}
					<-release
					return accepted{}, nil
				}, bites.MaxBody(1024), bites.MaxInFlight(set))
			})
			const req = "POST /t HTTP/1.1\r\nHost: t\r\nContent-Type: multipart/form-data; boundary=B\r\nContent-Length: 7\r\n\r\n--B--\r\n"
			var conns []net.Conn
			for range held {
				conn := c.Conn("203.0.113.9:4000")
				defer conn.Close()
				io.WriteString(conn, req)
				<-entered
				conns = append(conns, conn)
			}
			if set <= 4 {
				wantStatus(t, fmt.Sprintf("MaxInFlight(%d), upload %d", set, set+1), sendRaw(t, c, req), 503, "")
			}
			close(release)
			for _, conn := range conns {
				wantStatus(t, fmt.Sprintf("MaxInFlight(%d), an upload within it", set), c.ReadResponse(conn, false), 200, "")
			}
		}})
	}

	for _, v := range []struct {
		name   string
		set    int
		stated int
	}{{"the default 1024", 0, 1 << 10}, {"set to 4096", 4096, 4096}, {"set to the largest value of its type", math.MaxInt, math.MaxInt}} {
		rows = append(rows, boundaryRow{field: "Compression.MinSize", says: "the smallest body that is compressed, in bytes. Zero is the default of 1 KiB", name: "an answer " + v.name, run: func(t *testing.T) {
			c := boundaryApp(t, func(o *bites.Options) { o.Compression = &bites.Compression{MinSize: v.set} }, func(app *bites.App) {
				// {"s":"..."}, N bytes in all.
				app.Public().Get("/t", func(_ context.Context, in struct {
					N int `query:"n"`
				}) (struct {
					S string `json:"s"`
				}, error) {
					return struct {
						S string `json:"s"`
					}{strings.Repeat("x", in.N-8)}, nil
				})
			})
			coded := func(n int) string {
				return c.Do(bitetest.Request{Method: "GET", Target: "/t?n=" + strconv.Itoa(n), Header: map[string][]string{"Accept-Encoding": {"gzip"}}}).Get("Content-Encoding")
			}
			if v.set == math.MaxInt {
				if got := coded(1 << 20); got != "" {
					t.Errorf("MinSize math.MaxInt: an answer of 1 MiB has Content-Encoding %q, want none", got)
				}
				return
			}
			if got := coded(v.stated); got != "gzip" {
				t.Errorf("MinSize %d: an answer of %d bytes has Content-Encoding %q, want gzip", v.set, v.stated, got)
			}
			if got := coded(v.stated - 1); got != "" {
				t.Errorf("MinSize %d: an answer of %d bytes has Content-Encoding %q, want none", v.set, v.stated-1, got)
			}
		}})
	}

	for _, v := range []struct {
		name   string
		set    int
		stated int
	}{{"the default 256", 0, 256}, {"set to 512", 512, 512}, {"set to the largest value of its type", math.MaxInt, math.MaxInt}} {
		rows = append(rows, boundaryRow{field: "WebSocketCompression.MinSize", says: "the smallest message payload, in bytes, that is compressed. Zero is the default of 256 bytes", name: "a message " + v.name, run: func(t *testing.T) {
			c, _, s := socketApp(t, func(o *bites.Options) { o.WebSocketCompression = &bites.WebSocketCompression{MinSize: v.set} })
			w := memWS(t, c, "/raw", offerDeflate)
			out := <-s.raw
			compressed := func(n int) bool {
				if err := out.Send([]byte(strings.Repeat("a", n))); err != nil {
					t.Fatal(err)
				}
				first, _, _ := w.nextRaw()
				return first&0x40 != 0
			}
			if v.set == math.MaxInt {
				if compressed(64 << 10) {
					t.Errorf("MinSize math.MaxInt: a message of 64 KiB went compressed")
				}
				return
			}
			if !compressed(v.stated) {
				t.Errorf("MinSize %d: a message of %d bytes went as it is, want it compressed", v.set, v.stated)
			}
			if compressed(v.stated - 1) {
				t.Errorf("MinSize %d: a message of %d bytes went compressed, want it as it is", v.set, v.stated-1)
			}
		}})
	}

	const whole = time.Duration(math.MaxInt64/int64(time.Second)) * time.Second
	for _, v := range []struct {
		set  time.Duration
		want string
	}{{0, "no-cache"}, {time.Second, "max-age=1"}, {time.Hour, "max-age=3600"}, {whole, "max-age=9223372036"}} {
		rows = append(rows, boundaryRow{field: "Static.MaxAge", says: "the max-age of a name with no content hash; zero sends \"no-cache\". It is whole seconds", name: "a file kept " + v.set.String(), run: func(t *testing.T) {
			c := boundaryApp(t, nil, func(app *bites.App) {
				app.Public().Static("/s", bites.Static{FS: fstest.MapFS{"a.txt": {Data: []byte("a")}}, MaxAge: v.set})
			})
			if got := c.Get("/s/a.txt").Get("Cache-Control"); got != v.want {
				t.Errorf("Static.MaxAge %v: Cache-Control %q, want %q", v.set, got, v.want)
			}
		}})
	}
	return rows
}

// ---- the MaxBody derived for a Form of files (ADR 0044) ----

const derivedSays = "The route's MaxBody is derived at Registration from the form: the maxsize of every file (times the max of a list of files), Limits.MaxFormBytes for its text, and 1 KiB of framing for each of its MaxParts parts"

// picsForm holds a list of at most three files of 1 KiB and one text field.
type picsForm struct {
	Form struct {
		A    string
		Pics []bites.FormFile `validate:"min=1,max=3,maxsize=1KiB"`
	}
}

func picsRoute(app *bites.App) {
	app.Public().Post("/t", func(_ context.Context, in picsForm) (accepted, error) {
		return accepted{len(in.Form.Pics)}, nil
	}, bites.MaxParts(4))
}

// picsBody is a form of three files of 1 KiB and a text field, padded after its last boundary to
// exactly n bytes.
func picsBody(n int) []byte {
	var b strings.Builder
	b.WriteString("--B\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\nx\r\n")
	for range 3 {
		b.WriteString("--B\r\nContent-Disposition: form-data; name=\"pics\"; filename=\"f\"\r\n\r\n" + strings.Repeat("p", 1<<10) + "\r\n")
	}
	b.WriteString("--B--\r\n")
	b.WriteString(strings.Repeat(" ", n-b.Len()))
	return []byte(b.String())
}

// picsDerived holds the app of c to the MaxBody its picsForm derives from a MaxFormBytes of text.
func picsDerived(t *testing.T, c *bitetest.Client, text int) {
	t.Helper()
	derived := 3<<10 + text + 4<<10
	send := func(n int) *bitetest.Response {
		return postBytes(c, "multipart/form-data; boundary=B", picsBody(n))
	}
	wantAll(t, fmt.Sprintf("the derived MaxBody %d, a body of %d bytes", derived, derived), send(derived), 3)
	wantStatus(t, fmt.Sprintf("the derived MaxBody %d, a body of %d bytes", derived, derived+1), send(derived+1), 413, "")
}

// checkRefuses holds an app of register to a Check that fails with words.
func checkRefuses(t *testing.T, register func(app *bites.App), words string) {
	t.Helper()
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	register(app)
	if err := app.Check(); err == nil || !strings.Contains(err.Error(), words) {
		t.Fatalf("Check = %v, want a refusal holding %q", err, words)
	}
}

func derivedRows() []boundaryRow {
	var rows []boundaryRow
	for _, text := range []int{2 << 10, 8 << 10} {
		rows = append(rows, boundaryRow{field: "MaxBody", says: derivedSays,
			name: fmt.Sprintf("derived from a list with a max, MaxFormBytes %d", text),
			run: func(t *testing.T) {
				c := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxFormBytes = text }, picsRoute)
				picsDerived(t, c, text)
			}})
	}
	rows = append(rows, boundaryRow{field: "MaxBody", says: "A list of files with no max leaves nothing to derive from, so such a route must be given MaxBody",
		name: "a list with a min and no max is refused",
		run: func(t *testing.T) {
			checkRefuses(t, func(app *bites.App) {
				app.Public().Post("/t", func(context.Context, struct {
					Form struct {
						Pics []bites.FormFile `validate:"min=1,maxsize=1KiB"`
					}
				}) (accepted, error) {
					return accepted{}, nil
				})
			}, "is a list of files with no max")
		}})
	return rows
}

// ---- two Apps of one Input type ----

// A binary may build two Apps over the same types, and each holds its own numbers (issue #191).

type (
	firstKey  string
	secondKey string
)

// membersOf is an App whose query map takes at most n members, and the check that it does.
func membersOf[K ~string](t *testing.T, n int) (held func()) {
	t.Helper()
	c := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxFields = n }, queryMapRoute[K])
	send := func(m int) *bitetest.Response {
		var b strings.Builder
		b.WriteString("/t?")
		for i := range m {
			fmt.Fprintf(&b, "f[k%d]=v&", i)
		}
		return c.Get(strings.TrimSuffix(b.String(), "&"))
	}
	return func() {
		t.Helper()
		wantAll(t, fmt.Sprintf("MaxFields %d, %d members", n, n), send(n), n)
		wantStatus(t, fmt.Sprintf("MaxFields %d, %d members", n, n+1), send(n+1), 400, "query.f")
	}
}

type (
	firstCover struct {
		Form struct {
			Cover bites.FormFile `validate:"maxsize=2KiB"`
		}
	}
	secondCover struct {
		Form struct {
			Cover bites.FormFile `validate:"maxsize=2KiB"`
		}
	}
)

// coverRoute takes In under a MaxBody of n bytes.
func coverRoute[In any](n int64) func(app *bites.App) {
	return func(app *bites.App) {
		app.Public().Post("/t", func(context.Context, In) (accepted, error) { return accepted{}, nil }, bites.MaxBody(n))
	}
}

func twoAppRows() []boundaryRow {
	const tooSmall = "above the route's MaxBody(1024)"
	return []boundaryRow{
		{field: "Limits.MaxFields", says: "header or Form fields, or members of a Query map, 100", name: "two Apps of one query map, the larger built first",
			run: func(t *testing.T) {
				large := membersOf[firstKey](t, 12)
				small := membersOf[firstKey](t, 9)
				small()
				large()
			}},
		{field: "Limits.MaxFields", says: "header or Form fields, or members of a Query map, 100", name: "two Apps of one query map, the smaller built first",
			run: func(t *testing.T) {
				small := membersOf[secondKey](t, 9)
				large := membersOf[secondKey](t, 12)
				large()
				small()
			}},
		{field: "MaxBody", says: "A MaxBody given to the route or a group above it that is smaller is refused", name: "two Apps of one Form of files, the larger built first",
			run: func(t *testing.T) {
				boundaryApp(t, nil, coverRoute[firstCover](1<<20))
				checkRefuses(t, coverRoute[firstCover](1<<10), tooSmall)
			}},
		{field: "MaxBody", says: "A MaxBody given to the route or a group above it that is smaller is refused", name: "two Apps of one Form of files, the smaller built first",
			run: func(t *testing.T) {
				checkRefuses(t, coverRoute[secondCover](1<<10), tooSmall)
				boundaryApp(t, nil, coverRoute[secondCover](1<<20))
			}},
		{field: "MaxBody", says: derivedSays, name: "two Apps of one Form of files derive each its own",
			run: func(t *testing.T) {
				first := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxFormBytes = 3 << 10 }, picsRoute)
				second := boundaryApp(t, func(o *bites.Options) { o.Limits.MaxFormBytes = 5 << 10 }, picsRoute)
				picsDerived(t, second, 5<<10)
				picsDerived(t, first, 3<<10)
			}},
	}
}
