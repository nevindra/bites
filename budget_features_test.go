package bites

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/internal/sniff"
)

type routeBudgetIn struct {
	ID int64 `path:"id"`
}

func TestBuildingTheURLOfARouteWithOnePathParameterAndNoQueryCostsThreeAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	app := New()

	show := app.Public().Get("/things/{id}", func(context.Context, routeBudgetIn) (string, error) { return "", nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in routeBudgetIn
	in.ID = 9
	if got := testing.AllocsPerRun(1000, func() { _ = show.URL(in) }); got > 3 {
		t.Fatalf("allocations per URL = %v, want at most 3 (ADR 0107)", got)
	}
}

type budgetMapIn struct {
	Filter map[string]string `query:"filter"`
}

type budgetMapIntIn struct {
	Filter map[string]int `query:"filter"`
}

func TestAMapInTheQueryCostsAFixedNumberOfAllocationsWhateverItsSize(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	get := func(target string) []byte { return []byte("GET " + target + " HTTP/1.1\r\nHost: x\r\n\r\n") }
	run := func(members int) float64 {
		var q strings.Builder
		for i := 0; i < members; i++ {
			if i > 0 {
				q.WriteByte('&')
			}
			q.WriteString("filter[k" + strconv.Itoa(i) + "]=v" + strconv.Itoa(i))
		}
		return keepAlive(t, memRig(t, func(a *App) {
			a.Public().Get("/x", func(_ context.Context, in budgetMapIn) (budgetOut, error) {
				return budgetOut{Age: len(in.Filter)}, nil
			})
		}), get("/x?"+q.String()), "HTTP/1.1 200 OK")
	}
	small, eight, nine, hundred := run(1), run(8), run(9), run(100)
	ints := keepAlive(t, memRig(t, func(a *App) {
		a.Public().Get("/x", func(_ context.Context, in budgetMapIntIn) (budgetOut, error) {
			return budgetOut{Age: len(in.Filter)}, nil
		})
	}), get("/x?filter[a]=1&filter[b]=2&filter[c]=3"), "HTTP/1.1 200 OK")
	t.Logf("allocations per request: map[string]string of 1 member %v, 8 members %v, 9 members %v, 100 members %v; map[string]int of 3 %v", small, eight, nine, hundred, ints)
	// The slab and the context, then the run's state, the map and its table (no reflect scratch pair for map[string]{string,int,int64}).
	if small != 5 || eight != 5 || ints != 5 || nine != 7 || hundred != 7 {
		t.Fatalf("a map of up to 8 members costs 5 allocations and one of 9 to 100 costs 7, whatever its members hold: got %v, %v, %v, %v and %v", small, eight, ints, nine, hundred)
	}
}

func BenchmarkQueryMap50(b *testing.B) {
	var q strings.Builder
	for i := range 50 {
		if i > 0 {
			q.WriteByte('&')
		}
		q.WriteString("filter[k" + strconv.Itoa(i) + "]=v" + strconv.Itoa(i))
	}
	req := []byte("GET /x?" + q.String() + " HTTP/1.1\r\nHost: x\r\n\r\n")
	app := New(Options{Clock: clock.NewFake(time.Now()), Logger: quiet()})
	app.Public().Get("/x", func(_ context.Context, in budgetMapIn) (budgetOut, error) {
		return budgetOut{Age: len(in.Filter)}, nil
	})
	ln := memconn.Listen(app.clk)
	go app.Serve(context.Background(), ln)
	b.Cleanup(func() { app.close() })
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = c.Close() })
	br := bufio.NewReader(c)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := c.Write(req); err != nil {
			b.Fatal(err)
		}
		// drain response
		var cl int
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				b.Fatal(err)
			}
			if line == "\r\n" {
				break
			}
			if after, ok := strings.CutPrefix(line, "Content-Length: "); ok {
				cl, _ = strconv.Atoi(strings.TrimSpace(after))
			}
		}
		if cl > 0 {
			if _, err := io.CopyN(io.Discard, br, int64(cl)); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// The XML row of ADR 0003 (ADR 0120): the typed POST of budgetIn with its body and its answer in
// XML. The custom pull-tokenizer in internal/xmlcodec allocates nothing on the request path, so
// XML matches the JSON row's 2 allocations (the context and the slab).

type budgetXMLIn struct {
	ID     int64     `path:"id"`
	Expand Opt[bool] `query:"expand"`
	Page   int       `query:"page"`
	Body   budgetXMLUser
}

type budgetXMLUser struct {
	XMLName xml.Name `xml:"urn:users User"`
	Name    string   `xml:"Name"`
	Email   string   `xml:"Email"`
	Age     int      `xml:"Age"`
}

type budgetXMLOut struct {
	XMLName xml.Name `xml:"urn:users User"`
	ID      int64    `xml:"id,attr"`
	Name    string   `xml:"Name"`
	Email   string   `xml:"Email"`
	Age     int      `xml:"Age"`
	Page    int      `xml:"Page"`
}

func budgetXMLHandler(_ context.Context, in budgetXMLIn) (budgetXMLOut, error) {
	b := in.Body
	return budgetXMLOut{ID: in.ID, Name: b.Name, Email: b.Email, Age: b.Age, Page: in.Page}, nil
}

const typedXMLBody = `<User xmlns="urn:users"><Name>Ada Lovelace</Name><Email>ada@example.com</Email><Age>36</Age></User>`

// xmlBudgetAllocs is the number in the XML row of ADR 0003, measured by the test below on the
// request of the JSON row with its body and answer in XML.
const xmlBudgetAllocs = 2

func TestATypedXMLPOSTCostsTheNumberInItsRowOfADR0003(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	c := memRig(t, func(a *App) { a.Public().Post("/users/{id}", budgetXMLHandler) })
	req := []byte("POST /users/42?expand=true&page=3 HTTP/1.1\r\nHost: x\r\nContent-Type: application/xml\r\nContent-Length: " + strconv.Itoa(len(typedXMLBody)) + "\r\n\r\n" + typedXMLBody)
	got := keepAlive(t, c, req, "HTTP/1.1 200 OK")
	t.Logf("allocations per request, typed XML POST with an XML answer: %v", got)
	if got != xmlBudgetAllocs {
		t.Fatalf("allocs/request = %v, want exactly %d (ADR 0003, the XML row of ADR 0120)", got, xmlBudgetAllocs)
	}
}

// The cost of checking a file by its content (ADR 0044, ADR 0003).

type budgetNoRuleIn struct {
	Form struct {
		Pic FormFile `validate:"maxsize=512KiB"`
	}
}
type budgetSniffedIn struct {
	Form struct {
		Pic FormFile `validate:"accept=image/png image/jpeg,maxsize=512KiB"`
	}
}
type budgetMeasuredIn struct {
	Form struct {
		Pic FormFile `validate:"accept=image/png,maxsize=512KiB,width=8-4096,height=8-4096"`
	}
}

func budgetPNGForm(path string, w, h int) []byte {
	var img bytes.Buffer
	png.Encode(&img, image.NewRGBA(image.Rect(0, 0, w, h)))
	const b = "budget-boundary"
	body := "--" + b + "\r\nContent-Disposition: form-data; name=\"pic\"; filename=\"a.png\"\r\nContent-Type: image/png\r\n\r\n" + img.String() + "\r\n--" + b + "--\r\n"
	return []byte("POST " + path + " HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=" + b +
		"\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body)
}

func TestACheckOfAFilesContentCostsNoAllocationAndItsPixelBoundsCostTheHeaderReader(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	a := New(Options{Clock: clock.NewFake(time.Now()), Logger: quiet(), Limits: Limits{UploadDir: t.TempDir()}})

	a.Public().Post("/plain", func(context.Context, budgetNoRuleIn) (Text, error) { return Text{Body: "ok"}, nil }, MaxBody(1<<20))
	a.Public().Post("/sniffed", func(context.Context, budgetSniffedIn) (Text, error) { return Text{Body: "ok"}, nil }, MaxBody(1<<20))
	a.Public().Post("/measured", func(context.Context, budgetMeasuredIn) (Text, error) { return Text{Body: "ok"}, nil }, MaxBody(1<<20))
	ln := memconn.Listen(a.clk)
	go a.Serve(context.Background(), ln)
	t.Cleanup(func() { a.close() })
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		t.Fatal(err)
	}
	net_ := net.Conn(c)
	got := func(path string) float64 {
		return keepAlive(t, net_, budgetPNGForm(path, 64, 64), "HTTP/1.1 200 OK")
	}
	plain, sniffed, measured := got("/plain"), got("/sniffed"), got("/measured")
	t.Logf("one PNG of 64 x 64 in memory: %v allocations with no rule, %v with Accept, %v with Accept and Dimensions", plain, sniffed, measured)
	if sniffed != plain {
		t.Errorf("Accept costs %v allocations more than a bare FormFile, want none: the type is named from the window already read", sniffed-plain)
	}
	if want := plain + 5; measured != want {
		t.Errorf("Dimensions costs %v allocations more, want 5 (the reader, the image package's buffered reader and its 4 KiB buffer, and its decoder)", measured-plain)
	}
}

func TestEveryTypeTheSnifferReturnsHasAnExtAndNoOtherTypeHasOne(t *testing.T) {
	for _, ty := range sniff.Types {
		if ext := (FormFile{ContentType: ty}).Ext(); len(ext) < 2 || ext[0] != '.' {
			t.Errorf("Ext of %s = %q, want a dot and a name", ty, ext)
		}
	}
	if len(sniffedExt) != len(sniff.Types) {
		t.Errorf("sniffedExt has %d types, the sniffer %d", len(sniffedExt), len(sniff.Types))
	}
	if got := (FormFile{ContentType: "image/png", DeclaredType: "image/gif", FileName: "a.gif"}).Ext(); got != ".png" {
		t.Errorf("Ext follows what the client declared: %q", got)
	}
	if got := (FormFile{}).Ext(); got != "" {
		t.Errorf("Ext of a FormFile that holds no file = %q", got)
	}
}

// The allocation cost of a policy (ADR 0102, a row of ADR 0003): a policy is one more step of the
// route's Providers, whose dependencies live on its frame, so a route with policies costs what the
// same route with its Providers costs, and a Public route costs nothing at all.

func TestATypedJSONPOSTBehindPoliciesStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const token = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJhZGEifQ.c2lnbmF0dXJlLXNpZ25hdHVyZQ"
	bearer := func(_ context.Context, tok BearerCredential) (budgetUser, error) {
		if string(tok) != token {
			return budgetUser{}, Unauthorized("the token is not valid")
		}
		return budgetUser{ID: "ada"}, nil
	}
	anyone := func(context.Context, struct{}) error { return nil }
	isAda := func(_ context.Context, u budgetUser) error {
		if u.ID != "ada" {
			return Forbidden("only ada")
		}
		return nil
	}
	admin := func(_ context.Context, d struct {
		Role string `header:"X-Role"`
	}) error {
		if d.Role != "admin" {
			return Forbidden("not an admin")
		}
		return nil
	}
	for _, tc := range []struct {
		name, extra string
		reg         func(a *App)
	}{
		{"a Public route", "", func(a *App) { a.Public().Post("/users/{id}", budgetHandler) }},
		{"a policy with no dependency", "", func(a *App) { a.Require(Allow(anyone)).Post("/users/{id}", budgetHandler) }},
		{"a policy that reads the User of a BearerCredential Provider, which the Input reads too", "Authorization: Bearer " + token + "\r\n", func(a *App) {
			a.Provide(bearer)
			a.Require(Allow(isAda)).Post("/users/{id}", budgetAuthedHandler)
		}},
		{"a policy that reads the User the Input does not read", "Authorization: Bearer " + token + "\r\n", func(a *App) {
			a.Provide(bearer)
			a.Require(Allow(isAda)).Post("/users/{id}", budgetHandler)
		}},
		{"three policies, a group's and the route's, one reading a header field", "Authorization: Bearer " + token + "\r\nX-Role: admin\r\n", func(a *App) {
			a.Provide(bearer)
			g := a.Require(Allow(anyone), Allow(admin)).Group("/users")
			g.Require(Allow(isAda)).Post("/{id}", budgetAuthedHandler)
		}},
	} {
		c := memRigWith(t, nil, tc.reg)
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != 2 {
			t.Errorf("%s: allocs/request = %v, want exactly 2 (ADR 0102: a policy is a step on the stack)", tc.name, got)
		}
	}
}

// A denial is an error answer, which pays for its problem+json as any client error does
// (ADR 0003). The attribute that names the policy for the access log goes into the request's list,
// whose room is kept from one request to the next, so it adds nothing.
func TestADenialByAPolicyCostsNoMoreThanAForbiddenFromTheHandler(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	deny := func(context.Context, struct{}) error { return Forbidden("no") }
	handlerDenies := func(context.Context, struct {
		Q string `query:"q"` // text, so the handler's route makes the slab a policy's chain makes
	}) (string, error) {
		return "", Forbidden("no")
	}
	measure := func(reg func(a *App)) float64 {
		c := memRigWith(t, nil, reg)
		return keepAlive(t, c, postWith("/x?q=a", "", "{}"), "HTTP/1.1 403 Forbidden")
	}
	byHandler := measure(func(a *App) { a.Public().Post("/x", handlerDenies) })
	byPolicy := measure(func(a *App) { a.Require(Allow(deny)).Post("/x", handlerDenies) })
	t.Logf("a 403 from the handler: %v allocations; from a policy: %v", byHandler, byPolicy)
	if byPolicy > byHandler {
		t.Errorf("a denial by a policy allocates %v, more than the handler's %v", byPolicy, byHandler)
	}
}

type idBudgetIn struct {
	ID uuid.UUID `path:"id"`
}

type idBudgetOut struct {
	ID   uuid.UUID `json:"id"`
	Next uuid.UUID `json:"next"`
}

type idBudgetPlainIn struct {
	ID string `path:"id"`
}

type idBudgetPlainOut struct {
	ID   string    `json:"id"`
	Next uuid.UUID `json:"next"`
}

// An ID in the path and the next one made in the handler add nothing to the two allocations of a
// typed request (ADR 0003, ADR 0109): the uuid.UUID is decoded in place from the slab, NewID
// allocates nothing, and the answer's uuid.UUID is written from the array.
func TestAUUIDInThePathAndANewIDInTheHandlerStillAllocateTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const id = "0194f5a2-7c3e-7b1d-9a4e-5c6d7e8f9a0b"
	withID := keepAlive(t, memRig(t, func(a *App) {
		a.Public().Get("/notes/{id}", func(ctx context.Context, in idBudgetIn) (idBudgetOut, error) {
			return idBudgetOut{ID: in.ID, Next: NewID(ctx)}, nil
		})
	}), []byte("GET /notes/"+id+" HTTP/1.1\r\nHost: x\r\n\r\n"), "HTTP/1.1 200 OK")
	plain := keepAlive(t, memRig(t, func(a *App) {
		a.Public().Get("/notes/{id}", func(ctx context.Context, in idBudgetPlainIn) (idBudgetPlainOut, error) {
			return idBudgetPlainOut{ID: in.ID, Next: NewID(ctx)}, nil
		})
	}), []byte("GET /notes/"+id+" HTTP/1.1\r\nHost: x\r\n\r\n"), "HTTP/1.1 200 OK")
	t.Logf("allocations per request: uuid.UUID in the path %v, a string in the path %v", withID, plain)
	if withID != 2 || withID > plain {
		t.Fatalf("allocs/request = %v with a uuid.UUID in the path (a string: %v), want exactly 2 and no more than the string", withID, plain)
	}
}

func TestNewIDAndNewULIDAllocateNothingOnARequestsContextAndOnABareOne(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	var rctx context.Context
	c := memRig(t, func(a *App) {
		a.Public().Get("/x", func(ctx context.Context, _ struct{}) (struct{}, error) { rctx = ctx; return struct{}{}, nil })
	})
	keepAlive(t, c, []byte("GET /x HTTP/1.1\r\nHost: x\r\n\r\n"), "HTTP/1.1 200")
	for name, ctx := range map[string]context.Context{"a request's": rctx, "a bare": context.Background()} {
		if got := testing.AllocsPerRun(1000, func() { NewID(ctx) }); got != 0 {
			t.Errorf("NewID on %s context allocates %v, want 0", name, got)
		}
		if got := testing.AllocsPerRun(1000, func() { NewULID(ctx) }); got != 0 {
			t.Errorf("NewULID on %s context allocates %v, want 0", name, got)
		}
	}
}

type ulidBudgetIn struct {
	ID    ULID      `path:"id"`
	After Opt[ULID] `query:"after"`
	Body  struct{ Ref ULID }
}

type ulidBudgetPlainIn struct {
	ID    string      `path:"id"`
	After Opt[string] `query:"after"`
	Body  struct{ Ref string }
}

type ulidBudgetOut struct {
	ID   ULID `json:"id"`
	Next ULID `json:"next"`
}

// A ULID decoded from the path, the query and a JSON body, and written in the answer, costs the
// two allocations of a typed request, as the same fields read as strings do (ADR 0003, ADR 0109).
func TestAULIDInThePathTheQueryAndTheBodyAndAnotherInTheAnswerStillAllocateTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const id = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	body := `{"ref":"` + id + `"}`
	withULID := keepAlive(t, memRig(t, func(a *App) {
		a.Public().Post("/docs/{id}", func(ctx context.Context, in ulidBudgetIn) (ulidBudgetOut, error) {
			return ulidBudgetOut{ID: in.ID, Next: NewULID(ctx)}, nil
		})
	}), post("/docs/"+id+"?after="+id, body), "HTTP/1.1 200 OK")
	plain := keepAlive(t, memRig(t, func(a *App) {
		a.Public().Post("/docs/{id}", func(ctx context.Context, in ulidBudgetPlainIn) (ulidBudgetOut, error) {
			return ulidBudgetOut{Next: NewULID(ctx)}, nil
		})
	}), post("/docs/"+id+"?after="+id, body), "HTTP/1.1 200 OK")
	t.Logf("allocations per request: ULID in path, query and body %v, strings %v", withULID, plain)
	if withULID != 2 || withULID > plain {
		t.Fatalf("allocs/request = %v with a ULID in the path, the query and the body (strings: %v), want exactly 2 and no more", withULID, plain)
	}
}

// The allocation axis of ADR 0003 for the validators of ADR 0089: an OK with an ETag, its 304, an
// answer whose tag is made from the body, and a write that checks If-Match each cost what a typed
// route costs, and a route that uses none of them is the row it was.

type etagBudgetDoc struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type etagBudgetPut struct {
	ID      int64   `path:"id"`
	IfMatch IfMatch `header:"If-Match"`
	Body    struct{ Title string }
}

func TestAnOKWithAnETagItsMatching304ATagMadeFromTheBodyAndACreatedWithAnETagAllocateOnce(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	c := memRig(t, func(a *App) {
		a.Public().Get("/docs/{id}", func(_ context.Context, in GetPlain) (OK[etagBudgetDoc], error) {
			return OK[etagBudgetDoc]{Body: etagBudgetDoc{ID: in.ID, Title: "Ada"}, ETag: ETagOf("v1")}, nil
		})
		a.Public().Get("/hashed/{id}", func(_ context.Context, in GetPlain) (OK[etagBudgetDoc], error) {
			return OK[etagBudgetDoc]{Body: etagBudgetDoc{ID: in.ID, Title: "Ada"}, ETag: ETagOfBody()}, nil
		})
		a.Public().Post("/docs/{id}", func(_ context.Context, in GetPlain) (Created[etagBudgetDoc], error) {
			return Created[etagBudgetDoc]{Body: etagBudgetDoc{ID: in.ID, Title: "Ada"}, Location: "/docs/42", ETag: ETagOf("v1")}, nil
		})
	})
	for _, row := range []struct{ name, req, status string }{
		{"an OK with the ETag of a version", "GET /docs/42 HTTP/1.1\r\nHost: x\r\n\r\n", "HTTP/1.1 200 OK"},
		{"its 304", "GET /docs/42 HTTP/1.1\r\nHost: x\r\nIf-None-Match: \"v1\"\r\n\r\n", "HTTP/1.1 304 Not Modified"},
		{"an OK whose ETag is made from the body", "GET /hashed/42 HTTP/1.1\r\nHost: x\r\n\r\n", "HTTP/1.1 200 OK"},
		{"a Created with a Location and an ETag", "POST /docs/42 HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\n\r\n", "HTTP/1.1 201 Created"},
	} {
		got := keepAlive(t, c, []byte(row.req), row.status)
		t.Logf("allocations per request, %s: %v", row.name, got)
		if got != 1 {
			t.Errorf("%s: allocs/request = %v, want exactly 1 (ADR 0003: the context; the Input holds no text, so no slab)", row.name, got)
		}
	}
}

func TestAPutThatChecksIfMatchAndAnswersAnOKWithAnETagAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	c := memRig(t, func(a *App) {
		a.Public().Put("/docs/{id}", func(_ context.Context, in etagBudgetPut) (OK[etagBudgetDoc], error) {
			if err := in.IfMatch.Check("v1"); err != nil {
				return OK[etagBudgetDoc]{}, err
			}
			return OK[etagBudgetDoc]{Body: etagBudgetDoc{ID: in.ID, Title: in.Body.Title}, ETag: ETagOf("v2")}, nil
		})
	})
	body := `{"title":"Ada"}`
	put := fmt.Sprintf("PUT /docs/42 HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nIf-Match: \"v1\"\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	got := keepAlive(t, c, []byte(put), "HTTP/1.1 200 OK")
	t.Logf("allocations per request, a PUT that checks If-Match and answers an OK with an ETag: %v", got)
	if got != 2 {
		t.Fatalf("allocs/request = %v, want exactly 2", got)
	}
}

type etagBenchList struct {
	Items []etagBudgetDoc `json:"items"`
}

// BenchmarkETagAnswers is the time axis of ADR 0089, not a guard: the same list answered plain,
// as an OK with the ETag of a version, as an OK whose ETag is made from the body, and as the 304
// of the version, over the in-memory connection, for a body of about 0.8 KB (20 items) and about
// 8 KB (200 items).
func BenchmarkETagAnswers(b *testing.B) {
	for _, n := range []int{20, 200} {
		items := make([]etagBudgetDoc, n)
		for i := range items {
			items[i] = etagBudgetDoc{ID: int64(i), Title: "title number " + strconv.Itoa(i*7919)}
		}
		app := New(Options{Clock: clock.NewFake(time.Now()), Logger: quiet()})

		app.Public().Get("/plain", func(context.Context, struct{}) (etagBenchList, error) { return etagBenchList{items}, nil })
		app.Public().Get("/version", func(context.Context, struct{}) (OK[etagBenchList], error) {
			return OK[etagBenchList]{Body: etagBenchList{items}, ETag: ETagOf("v1")}, nil
		})
		app.Public().Get("/body", func(context.Context, struct{}) (OK[etagBenchList], error) {
			return OK[etagBenchList]{Body: etagBenchList{items}, ETag: ETagOfBody()}, nil
		})
		ln := memconn.Listen(app.clk)
		go app.Serve(context.Background(), ln)
		c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
		if err != nil {
			b.Fatal(err)
		}
		for _, row := range []struct{ name, req string }{
			{"plain", "GET /plain HTTP/1.1\r\nHost: x\r\n\r\n"},
			{"version", "GET /version HTTP/1.1\r\nHost: x\r\n\r\n"},
			{"body", "GET /body HTTP/1.1\r\nHost: x\r\n\r\n"},
			{"version304", "GET /version HTTP/1.1\r\nHost: x\r\nIf-None-Match: \"v1\"\r\n\r\n"},
		} {
			b.Run(fmt.Sprintf("%s/%d", row.name, n), func(b *testing.B) {
				buf := make([]byte, 64<<10)
				c.Write([]byte(row.req))
				want, _ := c.Read(buf)
				for want < 1 {
					want, _ = c.Read(buf)
				}
				// The first read may be a part of the answer: read what is left of it.
				do := func() {
					c.Write([]byte(row.req))
					io.ReadFull(c, buf[:want])
				}
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					do()
				}
			})
		}
		c.Close()
		app.close()
	}
}

// The allocation rows of the security track (ADR 0025, ADR 0053 to ADR 0057), beside budget_test.go
// and measured the same way: the typed JSON POST of ADR 0003, kept alive on one in-memory
// connection, behind the middleware or Provider under test.

var readsClient = MiddlewareFunc(func(ctx context.Context, req Request, next Next) (Response, error) {
	if !req.ClientAddr().IsValid() || req.Scheme() == "" {
		panic("no client address")
	}
	return next.Call(ctx), nil
})

func TestClientAddrAndSchemeAllocateNothingBehindTrustedProxies(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	for _, tc := range []struct {
		name, extra string
		opts        []Option
	}{
		{"no trusted proxy", "X-Forwarded-For: 198.51.100.9\r\n", nil},
		{"a trusted peer, X-Forwarded-For of three", "X-Forwarded-For: 1.2.3.4, 198.51.100.9:5123, 203.0.113.1\r\nX-Forwarded-Proto: https\r\n",
			[]Option{WithTrustedProxies(TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}})}},
		{"a trusted peer, IPv6 in brackets", "X-Forwarded-For: [2001:db8::1]:443\r\n",
			[]Option{WithTrustedProxies(TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}})}},
		{"a trusted peer, a single-address header", "CF-Connecting-IP: 198.51.100.9\r\n",
			[]Option{WithTrustedProxies(TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, Header: "CF-Connecting-IP"})}},
	} {
		c := memRigWith(t, tc.opts, func(a *App) { a.Use(readsClient); a.Public().Post("/users/{id}", budgetHandler) })
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != 2 {
			t.Errorf("%s: allocs/request = %v, want exactly 2 (ADR 0025: ClientAddr and Scheme allocate nothing)", tc.name, got)
		}
	}
}

var publicURLSink string

var readsPublicHostAndPrefix = MiddlewareFunc(func(ctx context.Context, req Request, next Next) (Response, error) {
	if req.PublicHost() == "" || req.PublicPrefix() == "" {
		panic("no public host or prefix")
	}
	return next.Call(ctx), nil
})

var readsPublicURL = MiddlewareFunc(func(ctx context.Context, req Request, next Next) (Response, error) {
	publicURLSink = req.PublicURL("/users/42")
	return next.Call(ctx), nil
})

func TestPublicHostAndPrefixAllocateNothingAndPublicURLAllocatesItsString(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	rewriters := []Option{WithTrustedProxies(TrustedProxies{
		Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, ForwardedHost: true, ForwardedPrefix: true,
	})}
	forwarded := "X-Forwarded-Host: [2001:db8::1]:8443\r\nX-Forwarded-Prefix: /internal, /api/\r\nX-Forwarded-Proto: https\r\n"
	for _, tc := range []struct {
		name, extra string
		mw          Middleware
		want        float64
	}{
		{"PublicHost and PublicPrefix from a trusted peer", forwarded, readsPublicHostAndPrefix, 2},
		{"PublicURL from a trusted peer", forwarded, readsPublicURL, 3},
	} {
		c := memRigWith(t, rewriters, func(a *App) { a.Use(tc.mw); a.Public().Post("/users/{id}", budgetHandler) })
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != tc.want {
			t.Errorf("%s: allocs/request = %v, want exactly %v (ADR 0025: PublicHost and PublicPrefix allocate nothing, PublicURL its string)", tc.name, got, tc.want)
		}
	}
	if publicURLSink != "https://[2001:db8::1]:8443/api/users/42" {
		t.Errorf("PublicURL = %q", publicURLSink)
	}
}

func TestAHostsListCostsTheTypedRequestNothing(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	// Three dozen entries with the match last, the worst a name walks, and an address matched by a
	// prefix, which goes through netip.ParseAddr.
	var many []string
	for i := range 36 {
		many = append(many, "svc"+strconv.Itoa(i)+".example.com", "*.svc"+strconv.Itoa(i)+".example.org")
	}
	for _, tc := range []struct {
		name, host string
		hosts      []string
	}{
		{"a name, matched by the last of 73 entries", "x", append(many[:len(many):len(many)], "x")},
		{"an address with a port, matched by a prefix", "10.1.2.3:8080", append(many[:len(many):len(many)], "10.0.0.0/8")},
		{"a wildcard, matched in front of its name", "a.b.svc35.example.org", many},
	} {
		c := memRigWith(t, []Option{WithHosts(tc.hosts...)}, func(a *App) { a.Public().Post("/users/{id}", budgetHandler) })
		req := bytes.Replace(postWith("/users/42?expand=true&page=3", "", typedBody), []byte("Host: x\r\n"), []byte("Host: "+tc.host+"\r\n"), 1)
		got := keepAlive(t, c, req, "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != 2 {
			t.Errorf("%s: allocs/request = %v, want exactly 2 (ADR 0119: matching the Host allocates nothing)", tc.name, got)
		}
	}
}

// memRigWith is memRig with extra options for New. The client is 203.0.113.9:4000.
func memRigWith(t *testing.T, opts []Option, register func(*App)) net.Conn {
	t.Helper()
	app := newWith(append([]Option{WithClock(clock.NewFake(time.Now())), WithLogger(quiet())}, opts...)...)

	register(app)
	ln := memconn.Listen(app.clk)
	go app.Serve(context.Background(), ln)
	t.Cleanup(func() { app.close() })
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type budgetUser struct{ ID string }

type budgetAuthedIn struct {
	User   budgetUser
	ID     int64     `path:"id"`
	Expand Opt[bool] `query:"expand"`
	Page   int       `query:"page"`
	Body   struct {
		Name  string
		Email string
		Age   int
	}
}

func budgetAuthedHandler(_ context.Context, in budgetAuthedIn) (budgetOut, error) {
	return budgetOut{ID: in.ID, Name: in.Body.Name, Email: in.Body.Email, Age: in.Body.Age, Page: in.Page}, nil
}

// budgetOptIn is budgetAuthedIn with the user optional (ADR 0069).
type budgetOptIn struct {
	User   Opt[budgetUser]
	ID     int64     `path:"id"`
	Expand Opt[bool] `query:"expand"`
	Page   int       `query:"page"`
	Body   struct {
		Name  string
		Email string
		Age   int
	}
}

func budgetOptHandler(_ context.Context, in budgetOptIn) (budgetOut, error) {
	return budgetOut{ID: in.ID, Name: in.Body.Name, Email: in.Body.Email, Age: in.Body.Age, Page: in.Page}, nil
}

// TestTheWholeSecurityStackOnATypedPOSTStillAllocatesTwice, with a limit.Rate in the stack, is in
// limit/budget_test.go: package limit imports this one, so a test of this package cannot use it.

func TestATypedRequestOverAPROXYProtocolConnectionStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	app := New(Options{Clock: clock.NewFake(time.Now()), Logger: quiet(), TrustedProxies: TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}}})

	app.Use(readsClient)
	app.Public().Post("/users/{id}", budgetHandler)
	ln := memconn.Listen(app.clk)
	go app.Serve(context.Background(), ln, ProxyProtocol())
	t.Cleanup(func() { app.close() })
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		t.Fatal(err)
	}
	// The header is read once, with the connection's first bytes; every request after it reads
	// the client it named through RemoteAddrPort (ADR 0058).
	c.Write([]byte("PROXY TCP4 198.51.100.9 203.0.113.1 5123 443\r\n"))
	got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", "X-Forwarded-For: 1.2.3.4\r\n", typedBody), "HTTP/1.1 200 OK")
	t.Logf("a typed POST over a PROXY protocol connection: %v allocations per request", got)
	if got != 2 {
		t.Errorf("allocs/request = %v, want exactly 2 (ADR 0058: the client the header named costs nothing per request)", got)
	}
}
