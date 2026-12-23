package bites_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
)

var update = flag.Bool("update", false, "rewrite the golden API documents in testdata/openapi")

// The types of a representative application, one of each thing the document describes.
type (
	docRole string
	docName string

	docUser struct {
		ID      int64
		Name    string
		Email   bites.Opt[string]
		Role    docRole `validate:"oneof=admin member"`
		Created time.Time
	}
	docNewUser struct {
		Name  docName `validate:"min=1,max=64"`
		Email string
		Role  bites.Opt[docRole] `validate:"oneof=admin member"`
	}
	docPage struct {
		Items []docUser
		Total int
	}
	docEvent struct{ Kind string }
	docLogin struct {
		Name     string
		Password string
		Remember bites.Opt[bool]
	}
	docAdmin  struct{ Name string }
	docMsg    struct{ Text string }
	docResult interface{}
)

func (docUser) Descriptions() map[string]string {
	return map[string]string{"ID": "The user's id.", "Email": "Where mail goes; absent for a user without one."}
}

type docListQuery struct {
	Page int      `query:"page" validate:"min=1"`
	Tags []string `query:"tags"`
}

func (docListQuery) Descriptions() map[string]string {
	return map[string]string{"Page": "The page, from 1.", "Tags": "Only users with all of these tags."}
}

type docListIn2 struct {
	docListQuery
	RequestToken string            `header:"Request-Token"`
	Session      bites.Opt[string] `cookie:"session"`
}

type docGetIn struct {
	ID int64 `path:"id"`
}

func docEcho[In, Out any](_ context.Context, _ In) (Out, error) {
	var o Out
	return o, nil
}

// docApp registers one route of every kind the document describes.
func docApp(app *bites.App) {
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Users", Version: "1.4.0", Description: "The users API."})
	app.Provide(func(context.Context, struct{}) (docAdmin, error) { return docAdmin{}, nil })
	app.Public().Get("/users", docEcho[docListIn2, docPage], bites.Summary("List users"), bites.Tag("users"))
	app.Public().Get("/users/{id}", docEcho[docGetIn, docUser], bites.Summary("Get a user"), bites.Description("Finds a user by id.\n\nA missing user is a 404."), bites.Tag("users"))
	app.Public().Post("/users", docEcho[struct{ Body docNewUser }, bites.Created[docUser]], bites.Tag("users"))
	app.Public().Put("/users/{id}", docEcho[struct {
		ID   int64 `path:"id"`
		Body docNewUser
	}, docResult], bites.Returns[bites.OK[docUser]](), bites.Returns[bites.Created[docUser]](), bites.Returns[docUser](), bites.Tag("users"))
	app.Public().Delete("/users/{id}", docEcho[docGetIn, bites.NoContent], bites.Tag("users"))
	app.Public().Post("/webhooks", docEcho[struct{ Body bites.Raw[docEvent] }, bites.Accepted[docEvent]])
	app.Public().Post("/blobs", docEcho[struct{ Body []byte }, bites.Bytes])
	app.Public().Post("/login", docEcho[struct{ Form docLogin }, bites.SeeOther])
	app.Public().Post("/avatars", docEcho[struct{ Body bites.Upload }, bites.Text], bites.MaxBody(1<<20))
	app.Public().Put("/chunks", docEcho[struct{ Body bites.BodyReader }, bites.Text], bites.MaxBody(8<<20))
	app.Public().Get("/export", docEcho[struct{}, bites.File])
	app.Public().Get("/events", docEcho[struct{}, bites.Events[string]])
	app.Public().Get("/feed", docEcho[struct{}, bites.Stream])
	app.Public().Get("/old", docEcho[struct{}, bites.Redirect])
	app.Public().Get("/moved", docEcho[struct{}, bites.RedirectPermanent])
	app.Public().Get("/me", docEcho[struct{ Admin docAdmin }, docAdmin])
	app.Public().WebSocket("/chat", docEcho3)
	app.Public().Handle("PURGE", "/cache", docEcho[struct{}, bites.NoContent])
	admin := app.Public().Group("/admin")
	admin.Get("/stats", docEcho[struct{}, map[string]int], bites.Tag("admin"), bites.Tag("stats"))
	legacy := app.Public().Group("/legacy")
	deprecated := []bites.RouteOption{bites.Deprecated()}
	legacy.Get("/users/{id}", docEcho[docGetIn, docUser], deprecated...)
	legacy.Group("/admin").Get("/stats", docEcho[struct{}, map[string]int], deprecated...)
}

func docEcho3(context.Context, struct{}, *bites.Socket[docMsg]) (bites.Inbox[docMsg], error) {
	return bites.Inbox[docMsg]{}, nil
}

func docBytes(t *testing.T, register func(*bites.App)) (*bitetest.Client, []byte) {
	t.Helper()
	srv := start(t, register)
	r := srv.Do(req("GET", "/openapi.json"))
	if r.Status != 200 || r.Get("content-type") != "application/json" {
		t.Fatalf("%d %s %s", r.Status, r.Get("content-type"), r.Text())
	}
	return srv, r.Body
}

func docOf(t *testing.T, register func(*bites.App)) map[string]any {
	t.Helper()
	_, b := docBytes(t, register)
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("the document is not JSON: %v\n%s", err, b)
	}
	return doc
}

// dig follows keys through nested objects and returns nil when one is missing.
func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func jsonOf(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return strings.TrimSpace(buf.String())
}

func TestTheDocumentOfARepresentativeAppMatchesItsGolden(t *testing.T) {
	_, b := docBytes(t, docApp)
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, b, "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	golden := filepath.Join("testdata", "openapi", "app.json")
	if *update {
		os.MkdirAll(filepath.Dir(golden), 0o755)
		if err := os.WriteFile(golden, pretty.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pretty.Bytes(), want) {
		t.Errorf("the document differs from %s (run with -update to rewrite it)\n got:\n%s", golden, pretty.Bytes())
	}
}

func TestTheDocumentIsBuiltOnceAndServedAsTheSameBytesForGETAndHEAD(t *testing.T) {
	srv, first := docBytes(t, docApp)
	second := srv.Do(req("GET", "/openapi.json")).Body
	if !bytes.Equal(first, second) {
		t.Fatal("two requests got different bytes")
	}
	h := srv.Do(req("HEAD", "/openapi.json"))
	if h.Status != 200 || len(h.Body) != 0 || h.Get("content-type") != "application/json" {
		t.Fatalf("HEAD: %d %q %q", h.Status, h.Get("content-type"), h.Body)
	}
}

func TestTheDocumentNamesTheAPIAndItsTagsAndLeavesOutWhatOpenAPICannotDescribe(t *testing.T) {
	doc := docOf(t, docApp)
	if doc["openapi"] != "3.1.0" || jsonOf(doc["info"]) != `{"description":"The users API.","title":"Users","version":"1.4.0"}` {
		t.Fatalf("%v %v", doc["openapi"], doc["info"])
	}
	if got := jsonOf(doc["tags"]); got != `[{"name":"admin"},{"name":"stats"},{"name":"users"}]` {
		t.Errorf("tags: %s", got)
	}
	paths := doc["paths"].(map[string]any)
	for _, absent := range []string{"/cache", "/openapi.json"} {
		if _, ok := paths[absent]; ok {
			t.Errorf("%s is in the document", absent)
		}
	}
	if dig(paths, "/chat", "get", "responses", "101") == nil {
		t.Errorf("the WebSocket route is a GET that answers 101: %v", paths["/chat"])
	}
	if got := jsonOf(dig(paths, "/admin/stats", "get", "tags")); got != `["admin","stats"]` {
		t.Errorf("a group's tag comes first: %s", got)
	}
	if _, ok := paths["/users/{id}"].(map[string]any)["get"]; !ok {
		t.Error("GET /users/{id} is missing")
	}
}

func TestSummaryDescriptionAndTagLandOnTheOperation(t *testing.T) {
	doc := docOf(t, docApp)
	op := dig(doc, "paths", "/users/{id}", "get")
	if dig(op, "summary") != "Get a user" || dig(op, "description") != "Finds a user by id.\n\nA missing user is a 404." || jsonOf(dig(op, "tags")) != `["users"]` {
		t.Fatalf("%s", jsonOf(op))
	}
}

func TestADeprecatedRouteIsDeprecatedInTheDocumentAndToldToUseEach(t *testing.T) {
	var seen []bites.RouteInfo
	doc := docOf(t, func(app *bites.App) {
		app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) { seen = append(seen, r); return nil, nil })
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/a", docEcho[struct{}, docMsg], bites.Deprecated())
		app.Public().Get("/b", docEcho[struct{}, docMsg])
		app.Public().Get("/c", docEcho[struct{}, docMsg], bites.Summary("c"), bites.Deprecated())
		g := app.Public().Group("/g")
		dep := []bites.RouteOption{bites.Deprecated()}
		g.Get("/d", docEcho[struct{}, docMsg], dep...)
		g.Group("/n").Get("/e", docEcho[struct{}, docMsg], dep...)
		g.Get("/f", docEcho[struct{}, docMsg], bites.Deprecated(), bites.Deprecated()) // both: harmless
		app.Public().Group("/h").Get("/i", docEcho[struct{}, docMsg], dep...)
		g.WebSocket("/ws", docEcho3, dep...)
		g.Static("/files", bites.Static{FS: staticEmbed}, dep...)
		g.Get("/hidden", docEcho[struct{}, docMsg], bites.Deprecated(), bites.Undocumented())
	})
	for path, want := range map[string]bool{"/a": true, "/b": false, "/c": true, "/g/d": true, "/g/n/e": true, "/g/f": true, "/h/i": true} {
		op := dig(doc, "paths", path, "get").(map[string]any)
		got, has := op["deprecated"]
		if want && got != true || !want && has {
			t.Errorf("GET %s: deprecated = %v (present %v), want deprecated %v", path, got, has, want)
		}
	}
	if got := jsonOf(dig(doc, "paths", "/g/hidden")); got != "null" {
		t.Errorf("an Undocumented route is in the document: %s", got)
	}
	deprecated := map[string]bool{}
	for _, r := range seen {
		deprecated[r.Pattern] = r.Deprecated
	}
	for _, p := range []string{"/a", "/c", "/g/d", "/g/n/e", "/g/f", "/h/i", "/g/ws", "/g/files/{path...}", "/g/hidden"} {
		if !deprecated[p] {
			t.Errorf("UseEach was not told %s is deprecated (saw %v)", p, deprecated)
		}
	}
	if deprecated["/b"] || deprecated["/openapi.json"] {
		t.Errorf("UseEach was told a route that is not deprecated is: %v", deprecated)
	}
}

func TestEveryTaggedFieldIsDescribedAsAParameterWithItsDescriptionAndRequiredness(t *testing.T) {
	doc := docOf(t, docApp)
	got := jsonOf(dig(doc, "paths", "/users", "get", "parameters"))
	want := `[{"description":"The page, from 1.","in":"query","name":"page","required":true,"schema":{"format":"int64","minimum":1,"type":"integer"}},` +
		`{"description":"Only users with all of these tags.","in":"query","name":"tags","required":true,"schema":{"items":{"type":"string"},"type":"array"}},` +
		`{"in":"header","name":"Request-Token","required":true,"schema":{"type":"string"}},` +
		`{"in":"cookie","name":"session","required":false,"schema":{"type":"string"}}]`
	if got != want {
		t.Errorf("\n got  %s\n want %s", got, want)
	}
	if got := jsonOf(dig(doc, "paths", "/users/{id}", "get", "parameters")); got != `[{"in":"path","name":"id","required":true,"schema":{"format":"int64","type":"integer"}}]` {
		t.Errorf("path: %s", got)
	}
}

func TestAProvidedFieldIsNotAParameterOrABody(t *testing.T) {
	doc := docOf(t, docApp)
	op := dig(doc, "paths", "/me", "get").(map[string]any)
	if _, ok := op["parameters"]; ok {
		t.Errorf("parameters: %s", jsonOf(op["parameters"]))
	}
	if _, ok := op["requestBody"]; ok {
		t.Error("a requestBody")
	}
	// A route with only a Provider takes no query, so a request with one is a 400 and the document lists it.
	if jsonOf(op["responses"].(map[string]any)["400"]) != `{"$ref":"#/components/responses/InvalidInput"}` {
		t.Errorf("responses: %s", jsonOf(op["responses"]))
	}
}

func TestEachBodyTypeIsDescribedByTheWayItIsRead(t *testing.T) {
	doc := docOf(t, docApp)
	media := func(path string) string {
		c := dig(doc, "paths", path, "post", "requestBody", "content").(map[string]any)
		out := make([]string, 0, 1)
		for m, v := range c {
			out = append(out, m+"="+jsonOf(v))
		}
		return strings.Join(out, ";")
	}
	cases := map[string]string{
		"/users":    `application/json={"schema":{"$ref":"#/components/schemas/docNewUser"}}`,
		"/webhooks": `application/json={"schema":{"$ref":"#/components/schemas/docEvent.Request"}}`,
		"/blobs":    `*/*={}`,
		"/login":    `application/x-www-form-urlencoded={"schema":{"$ref":"#/components/schemas/docLogin"}}`,
		"/avatars":  `multipart/form-data={"schema":{"type":"object"}}`,
	}
	for path, want := range cases {
		if got := media(path); got != want {
			t.Errorf("%s:\n got  %s\n want %s", path, got, want)
		}
	}
	if dig(doc, "paths", "/users", "post", "requestBody", "required") != true {
		t.Error("a body is required")
	}
}

// docNote and docPhotoUp are Inputs whose Form sections are anonymous structs, named after them.
type docNote struct {
	Form struct{ Title string }
}

type docPhotoUp struct {
	Form struct {
		Title string
		Pic   bites.FormFile `validate:"maxsize=1MiB"`
	}
}

func TestAFormIsURLEncodedOrMultipartByWhetherItHoldsAFileAndItsStructIsNamedAfterTheInput(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/notes", docEcho[docNote, bites.NoContent])
		app.Public().Post("/photos", docEcho[docPhotoUp, bites.NoContent])
	})
	for path, want := range map[string]string{
		"/notes":  `{"application/x-www-form-urlencoded":{"schema":{"$ref":"#/components/schemas/docNoteForm"}}}`,
		"/photos": `{"multipart/form-data":{"schema":{"$ref":"#/components/schemas/docPhotoUpForm"}}}`,
	} {
		if got := jsonOf(dig(doc, "paths", path, "post", "requestBody", "content")); got != want {
			t.Errorf("%s:\n got  %s\n want %s", path, got, want)
		}
	}
	if got := jsonOf(dig(doc, "components", "schemas", "docPhotoUpForm", "properties", "pic")); !strings.Contains(got, `"format":"binary"`) {
		t.Errorf("a file of a multipart Form is a binary string: %s", got)
	}
}

func TestEachWrapperIsDescribedByItsStatusAndMediaType(t *testing.T) {
	doc := docOf(t, docApp)
	status := func(path, method string) map[string]any {
		return dig(doc, "paths", path, method, "responses").(map[string]any)
	}
	if r := status("/users", "post"); dig(r, "201", "headers", "Location", "required") != nil || dig(r, "201", "content", "application/json") == nil || r["200"] != nil {
		t.Errorf("Created: %s", jsonOf(r))
	}
	if r := status("/users/{id}", "delete"); dig(r, "204") == nil || dig(r, "204", "content") != nil {
		t.Errorf("NoContent: %s", jsonOf(r))
	}
	if r := status("/webhooks", "post"); dig(r, "202", "content", "application/json") == nil {
		t.Errorf("Accepted: %s", jsonOf(r))
	}
	if r := status("/login", "post"); dig(r, "303", "headers", "Location") == nil {
		t.Errorf("SeeOther: %s", jsonOf(r))
	}
	if r := status("/old", "get"); len(r) != 3 || dig(r, "307", "headers", "Location") == nil || dig(r, "308") != nil {
		t.Errorf("Redirect: %s", jsonOf(r))
	}
	if r := status("/moved", "get"); len(r) != 3 || dig(r, "308", "headers", "Location") == nil {
		t.Errorf("RedirectPermanent: %s", jsonOf(r))
	}
	for path, want := range map[string]string{"/avatars": "text/plain", "/blobs": "*/*", "/export": "*/*", "/feed": "*/*", "/events": "text/event-stream"} {
		method := "get"
		if path == "/avatars" || path == "/blobs" {
			method = "post"
		}
		if c, _ := dig(status(path, method), "200", "content").(map[string]any); c == nil || c[want] == nil {
			t.Errorf("%s: %s", path, jsonOf(status(path, method)))
		}
	}
}

type (
	docTick   struct{ N int }
	docNotice struct{ Text string }
)

// eventsApp registers the ways an Events reaches the document: alone, beside a JSON value in an
// interface return, two of them in one, and one beside an Events of strings.
func eventsApp(app *bites.App) {
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Feeds", Version: "1"})
	app.Public().Get("/ticks", docEcho[struct{}, bites.Events[docTick]])
	app.Public().Get("/either", docEcho[struct{}, docResult], bites.Returns[docTick](), bites.Returns[bites.Events[docTick]]())
	app.Public().Get("/two", docEcho[struct{}, docResult], bites.Returns[bites.Events[docTick]](), bites.Returns[bites.Events[docNotice]]())
	app.Public().Get("/mixed", docEcho[struct{}, docResult], bites.Returns[bites.Events[docTick]](), bites.Returns[bites.Events[string]]())
}

func TestAnEventsStatesItsEventsAndTheSchemaOfTheirDataUnderTextEventStream(t *testing.T) {
	doc := docOf(t, eventsApp)
	mt := dig(doc, "paths", "/ticks", "get", "responses", "200", "content", "text/event-stream")
	if got := jsonOf(dig(mt, "schema")); got != `{"type":"string"}` {
		t.Errorf("the stream's schema: %s", got)
	}
	want := `{"properties":{"data":{"contentMediaType":"application/json","contentSchema":{"$ref":"#/components/schemas/docTick"},"type":"string"},"event":{"type":"string"},"id":{"type":"string"},"retry":{"minimum":0,"type":"integer"}},"required":["data"],"type":"object"}`
	if got := jsonOf(dig(mt, "x-itemSchema")); got != want {
		t.Errorf("x-itemSchema\n got %s\nwant %s", got, want)
	}
	if dig(doc, "components", "schemas", "docTick") == nil {
		t.Errorf("the event's type is not a component: %s", jsonOf(dig(doc, "components", "schemas")))
	}
	either := dig(doc, "paths", "/either", "get", "responses", "200", "content")
	if dig(either, "application/json", "schema") == nil || jsonOf(dig(either, "text/event-stream", "x-itemSchema")) != want {
		t.Errorf("an interface of a value and an Events: %s", jsonOf(either))
	}
	two := dig(doc, "paths", "/two", "get", "responses", "200", "content", "text/event-stream", "x-itemSchema", "oneOf")
	if l, _ := two.([]any); len(l) != 2 {
		t.Errorf("two Events in one interface: %s", jsonOf(two))
	}
	mixed := dig(doc, "paths", "/mixed", "get", "responses", "200", "content", "text/event-stream", "x-itemSchema", "oneOf")
	if l, _ := mixed.([]any); len(l) != 2 || jsonOf(dig(l[1], "properties", "data")) != `{"type":"string"}` {
		t.Errorf("an Events beside an Events[string] states both items, the second's data plain text as it is sent: %s", jsonOf(mixed))
	}
}

func TestTheDocumentOfAnAppWithEventsMatchesItsGolden(t *testing.T) {
	_, b := docBytes(t, eventsApp)
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, b, "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	golden := filepath.Join("testdata", "openapi", "events.json")
	if *update {
		if err := os.WriteFile(golden, pretty.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pretty.Bytes(), want) {
		t.Errorf("the document differs from %s (run with -update to rewrite it)\n got:\n%s", golden, pretty.Bytes())
	}
}

func TestAnInterfaceReturnIsDescribedByTheStatusOfEveryTypeItDeclared(t *testing.T) {
	doc := docOf(t, docApp)
	r := dig(doc, "paths", "/users/{id}", "put", "responses").(map[string]any)
	if dig(r, "201", "headers", "Location", "schema") == nil || dig(r, "201", "headers", "Location", "required") != nil {
		t.Errorf("201 states its Location as optional: %s", jsonOf(r))
	}
	// OK[docUser] and the plain docUser are both a 200 with the same schema: listed once.
	if got := jsonOf(dig(r, "200", "content", "application/json")); got != `{"schema":{"$ref":"#/components/schemas/docUser"}}` {
		t.Errorf("200: %s", got)
	}
}

func TestEveryOperationNamesTheProblemAnswersItCanGive(t *testing.T) {
	doc := docOf(t, docApp)
	r := dig(doc, "paths", "/users", "post", "responses").(map[string]any)
	for status, ref := range map[string]string{"400": "InvalidInput", "413": "Error", "415": "Error", "default": "Error"} {
		if got := jsonOf(r[status]); got != `{"$ref":"#/components/responses/`+ref+`"}` {
			t.Errorf("%s: %s", status, got)
		}
	}
	if _, ok := dig(doc, "paths", "/blobs", "post", "responses").(map[string]any)["415"]; ok {
		t.Error("a []byte body takes any media type, so it has no 415")
	}
	errs := dig(doc, "components", "responses", "InvalidInput", "content", "application/problem+json", "schema", "properties", "errors")
	if errs == nil || dig(doc, "components", "responses", "Error", "content", "application/problem+json") == nil {
		t.Errorf("components: %s", jsonOf(dig(doc, "components", "responses")))
	}
}

func TestAFieldDescriptionIsOnItsPropertyOfTheSchema(t *testing.T) {
	doc := docOf(t, docApp)
	props := dig(doc, "components", "schemas", "docUser", "properties")
	if dig(props, "id", "description") != "The user's id." || dig(props, "email", "description") != "Where mail goes; absent for a user without one." || dig(props, "name", "description") != nil {
		t.Errorf("%s", jsonOf(props))
	}
}

func TestAWebSocketRouteIsAGETThatAnswers101AndStatesItsMessagesItsTagAndItsSummary(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		g := app.Public().Group("/g")
		g.WebSocket("/chat", docEcho3, bites.Tag("g"), bites.Summary("Chat"), bites.ErrorStatuses(404))
		app.Public().WebSocket("/hidden", docEcho3, bites.Undocumented())
	})
	op := dig(doc, "paths", "/g/chat", "get")
	if op == nil {
		t.Fatalf("paths: %s", jsonOf(doc["paths"]))
	}
	if dig(op, "summary") != "Chat" || jsonOf(dig(op, "tags")) != `["g"]` {
		t.Errorf("summary and tag: %s", jsonOf(op))
	}
	rs := dig(op, "responses").(map[string]any)
	for _, st := range []string{"101", "400", "403", "404", "426", "default"} {
		if rs[st] == nil {
			t.Errorf("the WebSocket route answers %s: %s", st, jsonOf(rs))
		}
	}
	if dig(op, "x-websocket", "clientMessage", "$ref") != "#/components/schemas/docMsg.Request" || dig(op, "x-websocket", "serverMessage", "$ref") != "#/components/schemas/docMsg.Response" {
		t.Errorf("x-websocket: %s", jsonOf(dig(op, "x-websocket")))
	}
	if dig(doc, "paths", "/hidden") != nil {
		t.Error("Undocumented leaves a WebSocket route out")
	}
}

func TestAWebSocketRouteTakesOperationIDAndErrorStatuses(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().WebSocket("/ws", docEcho3, bites.OperationID("wsOp"), bites.Description("Echo"), bites.Deprecated(),
			bites.ErrorStatuses(409), bites.ErrorStatus[docUser](422))
	})
	op := dig(doc, "paths", "/ws", "get")
	if dig(op, "operationId") != "wsOp" || dig(op, "description") != "Echo" || dig(op, "deprecated") != true {
		t.Errorf("operationId, description and deprecated: %s", jsonOf(op))
	}
	if dig(op, "responses", "409") == nil || dig(op, "responses", "422") == nil {
		t.Errorf("the stated error statuses: %s", jsonOf(dig(op, "responses")))
	}
}

func TestADocumentOfAnAppWithNoOpenAPICallIsNeverBuiltAndHasNoRoute(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/users/{id}", getUser) })
	if r := srv.Do(req("GET", "/openapi.json")); r.Status != 404 {
		t.Fatalf("%d", r.Status)
	}
}

func TestTheComponentsAreTheSameWhateverOrderTheRoutesWereRegisteredIn(t *testing.T) {
	a := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/a", docEcho[struct{}, docUser])
		app.Public().Get("/b", docEcho[struct{}, docPage])
	})
	b := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/b", docEcho[struct{}, docPage])
		app.Public().Get("/a", docEcho[struct{}, docUser])
	})
	if !reflect.DeepEqual(a["components"], b["components"]) {
		t.Errorf("components differ with the order routes were registered in")
	}
}

// The security of the document (ADR 0069): the schemes come from the Providers a route runs, and
// the 401, 403 and 429 answers from the auth Providers, CSRF and a limit.Rate on the route.
type (
	docCaller  struct{ ID string }
	docService struct{ Name string }
	docTenant  struct{ ID string }
	docStaff   struct{ Name string }
)

func docBearer(context.Context, bites.BearerCredential) (docCaller, error) {
	return docCaller{ID: "u1"}, nil
}

func docAPIKey(context.Context, struct {
	Key bites.APIKeyCredential `header:"X-API-Key"`
}) (docService, error) {
	return docService{Name: "s"}, nil
}

func docTenantKey(context.Context, struct {
	Key bites.APIKeyCredential `header:"X-Tenant-Key"`
}) (docTenant, error) {
	return docTenant{ID: "t"}, nil
}

func docBasic(context.Context, bites.BasicCredential) (docStaff, error) {
	return docStaff{Name: "ada"}, nil
}

// securedApp is a representative app with every scheme, a limit.Rate, CSRF and routes left out
// of the document, served behind a proxy that strips /shop (its servers, ADR 0025).
func securedApp(app *bites.App) {
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Shop", Version: "2.0.0", Servers: []bites.Server{
		{URL: "https://shop.example.com/shop", Description: "production"}, {URL: "/shop"},
	}})
	app.Provide(docBearer)
	rate := limit.NewRate(limit.RateOptions{Name: "api", Limit: 100, Period: time.Minute})
	app.Public().Get("/health/deep", docEcho[struct{}, bites.NoContent], bites.Undocumented())
	app.Public().Get("/me", docEcho[struct{ Caller docCaller }, docCaller], bites.Summary("The signed-in caller"))
	app.Public().Get("/products", docEcho[struct{}, []docEvent], bites.Use(rate))
	machines := app.Public().Group("/v1")
	machines.Provide(docAPIKey)
	machines.Post("/orders", docEcho[struct {
		Service docService
		Body    docEvent
	}, bites.Created[docEvent]], bites.Tag("machines"))
	tenants := machines.Group("/tenants")
	tenants.Provide(docTenantKey)
	tenants.Post("/orders", docEcho[struct {
		Service docService
		Tenant  docTenant
	}, bites.NoContent], bites.Tag("machines"))
	pages := app.Public().Group("/admin")
	pages.Provide(docBasic)
	pages.Use(middleware.CSRF(middleware.CSRFOptions{Origins: []string{"https://shop.example.com"}}))
	pages.Get("/stats", docEcho[struct{ Staff docStaff }, map[string]int])
	pages.Post("/reindex", docEcho[struct{ Staff docStaff }, bites.Accepted[docEvent]])
	internal := app.Public().Group("/internal")
	internal.Get("/debug", docEcho[struct{}, any], bites.Undocumented(), bites.Tag("internal"), bites.Returns[docEvent]())
	// A product page for the signed-in caller and the anonymous one alike, named by hand.
	app.Public().Get("/products/{id}", docEcho[struct {
		ID     int64 `path:"id"`
		Caller bites.Opt[docCaller]
	}, docEvent], bites.OperationID("getProduct"))
	// Partners reach /v2 with a session cookie, and /v3 with a token or a key.
	partners := app.Public().Group("/v2")
	partners.Provide(docPartnerSession)
	partners.Get("/orders", docEcho[struct{ Partner docPartner }, []docEvent])
	either := app.Require(bites.AnyOf(bites.BearerToken(bites.NewSecret("partner")), bites.APIKey("X-Partner-Key", bites.NewSecret("partner")))).Group("/v3")
	either.Get("/reports", docEcho[struct{}, []docEvent])
	// A token endpoint, whose errors RFC 6749 fixes: each body stands beside the problem the
	// framework answers at the same status.
	app.Public().Post("/oauth/token", docEcho[struct {
		Form struct {
			GrantType string `form:"grant_type"`
		}
	}, bites.OneOf2[docEvent, bites.Bytes]], bites.Use(rate),
		bites.ErrorBody[docOAuthError](400), bites.ErrorBody[docOAuthError](401), bites.ErrorBody[docOAuthError](429))
}

type docOAuthError struct {
	Error            string            `json:"error"`
	ErrorDescription bites.Opt[string] `json:"error_description"`
}

type docPartner struct{ ID string }

func docPartnerSession(context.Context, struct {
	Sid bites.APIKeyCredential `cookie:"sid"`
}) (docPartner, error) {
	return docPartner{ID: "p"}, nil
}

func TestTheDocumentOfASecuredAppMatchesItsGolden(t *testing.T) {
	_, b := docBytes(t, securedApp)
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, b, "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	golden := filepath.Join("testdata", "openapi", "secured.json")
	if *update {
		if err := os.WriteFile(golden, pretty.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pretty.Bytes(), want) {
		t.Errorf("the document differs from %s (run with -update to rewrite it)\n got:\n%s", golden, pretty.Bytes())
	}
}

func TestARouteWhoseProviderReadsACredentialRequiresItsSchemeAndCanAnswer401(t *testing.T) {
	doc := docOf(t, securedApp)
	if got := jsonOf(dig(doc, "paths", "/me", "get", "security")); got != `[{"bearerAuth":[]}]` {
		t.Errorf("security: %s", got)
	}
	r := dig(doc, "paths", "/me", "get", "responses").(map[string]any)
	if jsonOf(r["401"]) != `{"$ref":"#/components/responses/Unauthorized"}` || jsonOf(r["400"]) != `{"$ref":"#/components/responses/InvalidInput"}` {
		t.Errorf("responses: %s", jsonOf(r))
	}
	if dig(doc, "components", "responses", "Unauthorized", "headers", "WWW-Authenticate") == nil {
		t.Errorf("components: %s", jsonOf(dig(doc, "components", "responses")))
	}
	want := `{"apiKeyAuth":{"in":"header","name":"X-API-Key","type":"apiKey"},"apiKeyAuth.X-Partner-Key":{"in":"header","name":"X-Partner-Key","type":"apiKey"},"apiKeyAuth.X-Tenant-Key":{"in":"header","name":"X-Tenant-Key","type":"apiKey"},"basicAuth":{"scheme":"basic","type":"http"},"bearerAuth":{"scheme":"bearer","type":"http"},"cookieAuth.sid":{"in":"cookie","name":"sid","type":"apiKey"}}`
	if got := jsonOf(dig(doc, "components", "securitySchemes")); got != want {
		t.Errorf("securitySchemes:\n got  %s\n want %s", got, want)
	}
}

func TestARouteThatAsksForNoCredentialHasNoSecurityThoughAProviderCoversIt(t *testing.T) {
	doc := docOf(t, securedApp)
	op := dig(doc, "paths", "/products", "get").(map[string]any)
	if _, ok := op["security"]; ok {
		t.Errorf("an app Provider the route does not run is not a requirement: %s", jsonOf(op))
	}
	if _, ok := op["responses"].(map[string]any)["401"]; ok {
		t.Errorf("%s", jsonOf(op))
	}
}

func TestARouteThatRunsTwoCredentialProvidersRequiresBothTogether(t *testing.T) {
	doc := docOf(t, securedApp)
	if got := jsonOf(dig(doc, "paths", "/v1/tenants/orders", "post", "security")); got != `[{"apiKeyAuth":[],"apiKeyAuth.X-Tenant-Key":[]}]` {
		t.Errorf("security: %s", got)
	}
}

func TestAProviderThatNeedsTheCallerMakesItsRouteRequireTheCallersScheme(t *testing.T) {
	type admin struct{ Name string }
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Provide(docBearer)
		app.Provide(func(_ context.Context, c docCaller) (admin, error) {
			return admin{c.ID}, nil
		})
		app.Public().Get("/admin", docEcho[struct{ Admin admin }, bites.NoContent])
	})
	if got := jsonOf(dig(doc, "paths", "/admin", "get", "security")); got != `[{"bearerAuth":[]}]` {
		t.Errorf("security: %s", got)
	}
}

func TestAProviderThatAsksForNoCredentialTypeIsNeverCalledAtRegistrationAndAddsNoSecurity(t *testing.T) {
	calls := 0
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Provide(func(context.Context, struct{}) (docCaller, error) { calls++; return docCaller{}, nil })
		app.Public().Get("/me", docEcho[struct{ Caller docCaller }, bites.NoContent])
	})
	if calls != 0 {
		t.Errorf("the application's Provider was called %d times at Registration", calls)
	}
	if op := dig(doc, "paths", "/me", "get").(map[string]any); op["security"] != nil || dig(doc, "components", "securitySchemes") != nil || dig(doc, "components", "responses", "Unauthorized") != nil {
		t.Errorf("%s", jsonOf(doc))
	}
}

func TestALimitRateGivesEveryOperationA429AndCSRFGivesStateChangingOnesA403(t *testing.T) {
	doc := docOf(t, securedApp)
	status := func(path, method, code string) string {
		return jsonOf(dig(doc, "paths", path, method, "responses", code))
	}
	if status("/products", "get", "429") != `{"$ref":"#/components/responses/TooManyRequests"}` || status("/me", "get", "429") != "null" {
		t.Errorf("429: %s %s", status("/products", "get", "429"), status("/me", "get", "429"))
	}
	if status("/admin/reindex", "post", "403") != `{"$ref":"#/components/responses/Error"}` || status("/admin/stats", "get", "403") != "null" {
		t.Errorf("403: %s %s", status("/admin/reindex", "post", "403"), status("/admin/stats", "get", "403"))
	}
	if dig(doc, "components", "responses", "TooManyRequests", "headers", "Retry-After") == nil {
		t.Errorf("components: %s", jsonOf(dig(doc, "components", "responses")))
	}
}

func TestAppMiddlewareGivenAfterTheRoutesStillAddsItsAnswersToEveryOperation(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/a", docEcho[struct{}, bites.NoContent])
		app.Public().Post("/b", docEcho[struct{}, bites.NoContent])
		app.Use(limit.NewRate(limit.RateOptions{Name: "api", Limit: 1, Period: time.Second}), middleware.CSRF(middleware.CSRFOptions{Origins: []string{"https://a.example"}}))
	})
	for _, c := range []struct{ path, method, code, want string }{
		{"/a", "get", "429", "TooManyRequests"}, {"/b", "post", "429", "TooManyRequests"}, {"/b", "post", "403", "Error"},
	} {
		if got := jsonOf(dig(doc, "paths", c.path, c.method, "responses", c.code)); got != `{"$ref":"#/components/responses/`+c.want+`"}` {
			t.Errorf("%s %s %s: %s", c.method, c.path, c.code, got)
		}
	}
	if dig(doc, "paths", "/a", "get", "responses", "403") != nil {
		t.Error("a GET is not refused by CSRF")
	}
}

// paywallMW is a middleware of the application's that declares the 402 it answers (ADR 0022).
type paywallMW struct{}

func (paywallMW) Serve(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
	return next.Call(ctx), nil
}

func (paywallMW) Describe() bites.MiddlewareInfo {
	return bites.MiddlewareInfo{Name: "paywall", Answers: []int{402}}
}

func TestAMiddlewareOfTheApplicationsPutsTheStatusesItDeclaresInTheDocumentOfItsRoutesOnly(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/paid", docEcho[struct{}, bites.NoContent], bites.Use(paywallMW{}))
		app.Public().Get("/free", docEcho[struct{}, bites.NoContent])
	})
	if got := jsonOf(dig(doc, "paths", "/paid", "get", "responses", "402")); got != `{"$ref":"#/components/responses/Error"}` {
		t.Errorf("402 on /paid: %s", got)
	}
	if dig(doc, "paths", "/free", "get", "responses", "402") != nil {
		t.Error("/free has a 402 its middleware never declared")
	}
}

func TestARouteBehindTimeoutStatesThe503ItAnswersWhenTheDeadlinePasses(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/slow", docEcho[struct{}, bites.NoContent], bites.Timeout(time.Second))
		app.Public().Get("/fast", docEcho[struct{}, bites.NoContent])
	})
	if dig(doc, "paths", "/slow", "get", "responses", "503") == nil {
		t.Error("/slow is behind Timeout and states no 503")
	}
	if dig(doc, "paths", "/fast", "get", "responses", "503") != nil {
		t.Error("/fast has a 503 nothing on it answers")
	}
}

func TestALimitRateWrappedInAFunctionWithWrapKeepsIts429AndAMiddlewareFuncOfItDoesNot(t *testing.T) {
	rate := limit.NewRate(limit.RateOptions{Name: "api", Limit: 1, Period: time.Second})
	logged := func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		return rate.Serve(ctx, req, next)
	}
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/wrapped", docEcho[struct{}, bites.NoContent], bites.Use(bites.Wrap(rate, logged)))
		app.Public().Get("/plain", docEcho[struct{}, bites.NoContent], bites.Use(bites.MiddlewareFunc(logged)))
	})
	if got := jsonOf(dig(doc, "paths", "/wrapped", "get", "responses", "429")); got != `{"$ref":"#/components/responses/TooManyRequests"}` {
		t.Errorf("429 on /wrapped: %s", got)
	}
	if dig(doc, "paths", "/plain", "get", "responses", "429") != nil {
		t.Error("a MiddlewareFunc declared a 429")
	}
}

func TestALimitConcurrencysDeclared503IsTheServiceUnavailableAnswer(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/r", docEcho[struct{}, bites.NoContent], bites.Use(limit.NewConcurrency(limit.ConcurrencyOptions{Name: "r", Limit: 1})))
	})
	if got := jsonOf(dig(doc, "paths", "/r", "get", "responses", "503")); got != `{"$ref":"#/components/responses/ServiceUnavailable"}` {
		t.Errorf("503: %s", got)
	}
}

func TestAnUndocumentedRouteIsServedButLeftOutOfTheDocumentWithItsTypes(t *testing.T) {
	srv, b := docBytes(t, securedApp)
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/health/deep", "/internal/debug"} {
		if dig(doc, "paths", p) != nil {
			t.Errorf("%s is in the document", p)
		}
	}
	if strings.Contains(string(b), `"internal"`) {
		t.Errorf("the tag of an undocumented group is in the document: %s", b)
	}
	if r := srv.Do(req("GET", "/health/deep")); r.Status != 204 {
		t.Errorf("the undocumented route answered %d", r.Status)
	}
}

func TestAnUndocumentedRouteMayShareAShapeTheDocumentCouldNotHold(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/u/{id}", docEcho[docGetIn, bites.NoContent])
		app.Public().Post("/u/{uid}", docEcho[struct {
			UID int64 `path:"uid"`
		}, bites.NoContent], bites.Undocumented())
	})
	if got := jsonOf(dig(doc, "paths", "/u/{id}")); !strings.Contains(got, `"get"`) || strings.Contains(got, `"post"`) {
		t.Errorf("%s", got)
	}
}

func TestEveryOperationHasAnOperationIdMadeFromItsMethodAndPath(t *testing.T) {
	doc := docOf(t, docApp)
	for _, c := range []struct{ path, method, want string }{
		{"/users", "get", "getUsers"}, {"/users", "post", "postUsers"}, {"/users/{id}", "get", "getUsersById"},
		{"/users/{id}", "delete", "deleteUsersById"}, {"/admin/stats", "get", "getAdminStats"},
	} {
		if got := dig(doc, "paths", c.path, c.method, "operationId"); got != c.want {
			t.Errorf("%s %s: %v, want %s", c.method, c.path, got, c.want)
		}
	}
	doc = docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/{$}", docEcho[struct{}, bites.NoContent])
		app.Public().Get("/files/{path...}", docEcho[struct {
			Path string `path:"path"`
		}, bites.NoContent])
		app.Public().Get("/api.v1/user-groups/{group}", docEcho[struct {
			Group string `path:"group"`
		}, bites.NoContent])
	})
	for path, want := range map[string]string{"/": "getRoot", "/files/{path}": "getFilesByPath", "/api.v1/user-groups/{group}": "getApiV1UserGroupsByGroup"} {
		if got := dig(doc, "paths", path, "get", "operationId"); got != want {
			t.Errorf("%s: %v, want %s", path, got, want)
		}
	}
}

func TestOperationIDGivesTheOperationTheIdTheApplicationChose(t *testing.T) {
	doc := docOf(t, securedApp)
	if got := dig(doc, "paths", "/products/{id}", "get", "operationId"); got != "getProduct" {
		t.Errorf("%v", got)
	}
}

func TestAnOptFieldMakesTheCredentialOptionalWithAnEmptyRequirement(t *testing.T) {
	doc := docOf(t, securedApp)
	if got := jsonOf(dig(doc, "paths", "/products/{id}", "get", "security")); got != `[{"bearerAuth":[]},{}]` {
		t.Errorf("security: %s", got)
	}
	if jsonOf(dig(doc, "paths", "/products/{id}", "get", "responses", "401")) != `{"$ref":"#/components/responses/Unauthorized"}` {
		t.Error("a credential that is not good is still a 401")
	}
}

func TestAnAnyOfRouteListsEachPoliciesCredentialAsAnAlternative(t *testing.T) {
	doc := docOf(t, securedApp)
	if got := jsonOf(dig(doc, "paths", "/v2/orders", "get", "security")); got != `[{"cookieAuth.sid":[]}]` {
		t.Errorf("security: %s", got)
	}
	if got := jsonOf(dig(doc, "paths", "/v3/reports", "get", "security")); got != `[{"bearerAuth":[]},{"apiKeyAuth.X-Partner-Key":[]}]` {
		t.Errorf("security: %s", got)
	}
}

func TestEveryAlternativeOfAnAnyOfIsRequiredTogetherWithACredentialTheRouteAlsoAsksFor(t *testing.T) {
	type tenant struct{ ID string }
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Provide(func(context.Context, struct {
			Key bites.APIKeyCredential `header:"X-Tenant-Key"`
		}) (tenant, error) {
			return tenant{}, nil
		})
		either := app.Require(bites.AnyOf(bites.BearerToken(bites.NewSecret("t")), bites.APIKey("X-API-Key", bites.NewSecret("k"))))
		either.Get("/orders", docEcho[struct{ Tenant bites.Opt[tenant] }, bites.NoContent])
	})
	want := `[{"apiKeyAuth.X-Tenant-Key":[],"bearerAuth":[]},{"apiKeyAuth":[],"apiKeyAuth.X-Tenant-Key":[]},{"bearerAuth":[]},{"apiKeyAuth":[]}]`
	if got := jsonOf(dig(doc, "paths", "/orders", "get", "security")); got != want {
		t.Errorf("security:\n got  %s\n want %s", got, want)
	}
}

type docEmailAddr string

type docContact struct {
	Email docEmailAddr `validate:"email"`
}

func TestAFormatMethodIsStatedInAResponseSchemaAsInARequestSchema(t *testing.T) {
	doc := docOf(t, func(a *bites.App) {
		a.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		a.Public().Get("/c", docEcho[Empty, docContact])
		a.Public().Post("/c", docEcho[struct{ Body docContact }, Empty])
	})
	for _, name := range []string{"docContact.Request", "docContact.Response"} {
		if got := jsonOf(dig(doc, "components", "schemas", name, "properties", "email")); got != `{"format":"email","type":"string"}` {
			t.Errorf("%s states the format: %s", name, got)
		}
	}
}

func TestInfoSchemaNameChoosesTheComponentNames(t *testing.T) {
	var asked []string
	doc := docOf(t, func(a *bites.App) {
		a.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1", SchemaName: func(pkg, name string) string {
			asked = append(asked, pkg+"."+name)
			if name == "docUser" {
				return "AccountListItem"
			}
			return ""
		}})
		a.Public().Get("/u", docEcho[Empty, docUser])
		a.Public().Get("/a", docEcho[Empty, docAdmin])
	})
	schemas := dig(doc, "components", "schemas").(map[string]any)
	if schemas["AccountListItem"] == nil || schemas["docAdmin"] == nil || schemas["docUser"] != nil {
		t.Errorf("names: %s", jsonOf(schemas))
	}
	if got := jsonOf(dig(doc, "paths", "/u", "get", "responses", "200", "content", "application/json", "schema")); got != `{"$ref":"#/components/schemas/AccountListItem"}` {
		t.Errorf("the reference follows the chosen name: %s", got)
	}
	if len(asked) < 2 {
		t.Errorf("asked once per type: %v", asked)
	}
}

// ---- Descriptions on embedded sections (ADR 0020) ----

type (
	embFilter struct {
		Status string `query:"status"`
	}
	embPaging struct {
		Limit  int `query:"limit"`
		Offset int `query:"offset"`
	}
	embBoth struct {
		embFilter
		embPaging
	}
	embOuter struct {
		embFilter
		embPaging
		Sort string `query:"sort"`
	}
	embPromoted struct {
		embFilter
		Sort string `query:"sort"`
	}
)

func (embFilter) Descriptions() map[string]string {
	return map[string]string{"Status": "Filter by status."}
}
func (embPaging) Descriptions() map[string]string {
	return map[string]string{"Limit": "How many rows.", "Offset": "How many to skip."}
}

// The Query struct of embOuter is anonymous, so its own Descriptions comes from a named wrapper.
type (
	embNamed struct {
		embFilter
		embPaging
		Sort string `query:"sort"`
	}
	embNamedIn   struct{ embNamed }
	embOnlyOne   struct{ embPromotedQ }
	embPromotedQ struct {
		embFilter
		Sort string `query:"sort"`
	}
)

func (embNamed) Descriptions() map[string]string {
	return map[string]string{"Limit": "Rows per page, at most 50.", "Sort": "Column to order by."}
}

func parameterDescriptions(t *testing.T, register func(*bites.App)) map[string]string {
	t.Helper()
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		register(app)
	})
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct{ Name, Description string }
		}
	}
	if err := json.Unmarshal([]byte(srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()), &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range doc.Paths["/x"]["get"].Parameters {
		out[p.Name] = p.Description
	}
	return out
}

func TestEachEmbeddedSectionDescribesItsOwnFieldsWhenBothHaveTheMethod(t *testing.T) {
	got := parameterDescriptions(t, func(a *bites.App) { a.Public().Get("/x", ok[embBoth]) })
	want := map[string]string{"status": "Filter by status.", "limit": "How many rows.", "offset": "How many to skip."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestTheSectionsOwnDescriptionsWinOverAnEmbeddedOnesAndAddItsOwnFields(t *testing.T) {
	got := parameterDescriptions(t, func(a *bites.App) { a.Public().Get("/x", ok[embNamedIn]) })
	want := map[string]string{"status": "Filter by status.", "limit": "Rows per page, at most 50.", "offset": "How many to skip.", "sort": "Column to order by."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestADescriptionsMethodPromotedFromTheOnlyEmbeddedSectionIsNotTakenForTheSectionsOwn(t *testing.T) {
	// embPromotedQ has no Descriptions of its own: the method is embFilter's, promoted. Taken as
	// the section's own it would name Status (a field it has) and leave Sort undescribed either
	// way, so the check is that the same answer arrives with no refusal for the embedded name.
	got := parameterDescriptions(t, func(a *bites.App) { a.Public().Get("/x", ok[embOnlyOne]) })
	want := map[string]string{"status": "Filter by status.", "sort": ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// A JSON body is described the same way: each struct the codec inlines describes its own fields.
type (
	embFilterJSON struct{ Status string }
	embPagingJSON struct{ Limit, Offset int }
	embBody       struct {
		embFilterJSON
		embPagingJSON
		Sort string
	}
	embBodyOwn struct {
		embFilterJSON
		embPagingJSON
		Sort string
	}
	embBodyIn    struct{ Body embBody }
	embBodyOwnIn struct{ Body embBodyOwn }
)

func (embFilterJSON) Descriptions() map[string]string {
	return map[string]string{"Status": "Filter by status."}
}
func (embPagingJSON) Descriptions() map[string]string {
	return map[string]string{"Limit": "How many rows.", "Offset": "How many to skip."}
}

func (embBodyOwn) Descriptions() map[string]string {
	return map[string]string{"Limit": "Rows per page, at most 50.", "Sort": "Column to order by."}
}

// bodyDescriptions is the description of each property of the JSON body of POST /x.
func bodyDescriptions(t *testing.T, register func(*bites.App)) map[string]string {
	t.Helper()
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		register(app)
	})
	ref, _ := dig(doc, "paths", "/x", "post", "requestBody", "content", "application/json", "schema", "$ref").(string)
	name, ok := strings.CutPrefix(ref, "#/components/schemas/")
	if !ok {
		t.Fatalf("the body is not a component: %q", ref)
	}
	props, _ := dig(doc, "components", "schemas", name, "properties").(map[string]any)
	out := map[string]string{}
	for k, v := range props {
		d, _ := dig(v, "description").(string)
		out[k] = d
	}
	return out
}

func TestEachStructInlinedIntoAJSONBodyDescribesItsOwnFieldsWhenBothHaveTheMethod(t *testing.T) {
	got := bodyDescriptions(t, func(a *bites.App) { a.Public().Post("/x", ok[embBodyIn]) })
	want := map[string]string{"status": "Filter by status.", "limit": "How many rows.", "offset": "How many to skip.", "sort": ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestABodyStructsOwnDescriptionsWinOverThoseOfTheStructsItInlines(t *testing.T) {
	got := bodyDescriptions(t, func(a *bites.App) { a.Public().Post("/x", ok[embBodyOwnIn]) })
	want := map[string]string{"status": "Filter by status.", "limit": "Rows per page, at most 50.", "offset": "How many to skip.", "sort": "Column to order by."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// ---- An anonymous Body struct is a component named after its Input (ADR 0020) ----

type (
	CreateThing struct {
		Body struct {
			Name string
			Qty  int
		}
	}
	UpdateThing struct {
		Body struct {
			Name string
			Qty  int
		}
	}
)

func TestAnAnonymousBodyStructIsAComponentNamedAfterItsInput(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1", SchemaName: func(_, name string) string {
			if name == "CreateThingBody" {
				return "NewThing"
			}
			return ""
		}})
		app.Public().Post("/things", ok[CreateThing])
	})
	var doc struct {
		Paths struct {
			Things struct {
				Post struct {
					RequestBody struct {
						Content map[string]struct{ Schema map[string]any }
					}
				}
			} `json:"/things"`
		}
		Components struct{ Schemas map[string]map[string]any }
	}
	if err := json.Unmarshal([]byte(srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()), &doc); err != nil {
		t.Fatal(err)
	}
	ref := doc.Paths.Things.Post.RequestBody.Content["application/json"].Schema["$ref"]
	if ref != "#/components/schemas/NewThing" {
		t.Fatalf("the Body is a $ref named through Info.SchemaName, got %v", doc.Paths.Things.Post.RequestBody)
	}
	if _, ok := doc.Components.Schemas["NewThing"]["properties"]; !ok {
		t.Fatalf("the component holds the properties: %v", doc.Components.Schemas)
	}
}

func TestTwoInputsWithTheSameAnonymousBodyKeepDistinctComponentNames(t *testing.T) {
	var docs []string
	for _, order := range [][2]string{{"c", "u"}, {"u", "c"}} {
		srv := start(t, func(app *bites.App) {
			app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
			for _, o := range order {
				if o == "c" {
					app.Public().Post("/c", ok[CreateThing])
				} else {
					app.Public().Post("/u", ok[UpdateThing])
				}
			}
		})
		doc := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
		var d map[string]any
		if err := json.Unmarshal([]byte(doc), &d); err != nil {
			t.Fatal(err)
		}
		if got := dig(d, "paths", "/c", "post", "requestBody", "content", "application/json", "schema", "$ref"); got != "#/components/schemas/CreateThingBody" {
			t.Errorf("registration order %v: /c ref = %v, want #/components/schemas/CreateThingBody", order, got)
		}
		if got := dig(d, "paths", "/u", "post", "requestBody", "content", "application/json", "schema", "$ref"); got != "#/components/schemas/UpdateThingBody" {
			t.Errorf("registration order %v: /u ref = %v, want #/components/schemas/UpdateThingBody", order, got)
		}
		for _, name := range []string{"CreateThingBody", "UpdateThingBody"} {
			if dig(d, "components", "schemas", name, "properties", "name") == nil {
				t.Errorf("registration order %v: missing component %s", order, name)
			}
		}
		docs = append(docs, doc)
	}
	if docs[0] != docs[1] {
		t.Errorf("the order of Registration changed the document")
	}
}

func TestAnonymousBodiesAndFormsKeepDistinctComponentsWhileNamedBodiesShareOne(t *testing.T) {
	type SharedBody struct{ ID string }
	type SharedA struct{ Body SharedBody }
	type SharedB struct{ Body SharedBody }
	type AnonBodyA struct{ Body struct{ ID string } }
	type AnonBodyB struct{ Body struct{ ID string } }
	type AnonFormA struct{ Form struct{ ID string } }
	type AnonFormB struct{ Form struct{ ID string } }

	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/shared-a", ok[SharedA])
		app.Public().Post("/shared-b", ok[SharedB])
		app.Public().Post("/anon-body-a", ok[AnonBodyA])
		app.Public().Post("/anon-body-b", ok[AnonBodyB])
		app.Public().Post("/anon-form-a", ok[AnonFormA])
		app.Public().Post("/anon-form-b", ok[AnonFormB])
	})
	// Named bodies share one component $ref.
	for _, p := range []string{"/shared-a", "/shared-b"} {
		if got := dig(doc, "paths", p, "post", "requestBody", "content", "application/json", "schema", "$ref"); got != "#/components/schemas/SharedBody" {
			t.Errorf("%s ref = %v, want #/components/schemas/SharedBody", p, got)
		}
	}
	// Identical anonymous Body structs keep distinct named components.
	if got := dig(doc, "paths", "/anon-body-a", "post", "requestBody", "content", "application/json", "schema", "$ref"); got != "#/components/schemas/AnonBodyABody" {
		t.Errorf("/anon-body-a ref = %v", got)
	}
	if got := dig(doc, "paths", "/anon-body-b", "post", "requestBody", "content", "application/json", "schema", "$ref"); got != "#/components/schemas/AnonBodyBBody" {
		t.Errorf("/anon-body-b ref = %v", got)
	}
	// Identical anonymous Form structs keep distinct named components.
	if got := dig(doc, "paths", "/anon-form-a", "post", "requestBody", "content", "application/x-www-form-urlencoded", "schema", "$ref"); got != "#/components/schemas/AnonFormAForm" {
		t.Errorf("/anon-form-a ref = %v", got)
	}
	if got := dig(doc, "paths", "/anon-form-b", "post", "requestBody", "content", "application/x-www-form-urlencoded", "schema", "$ref"); got != "#/components/schemas/AnonFormBForm" {
		t.Errorf("/anon-form-b ref = %v", got)
	}
	schemas := dig(doc, "components", "schemas").(map[string]any)
	for _, want := range []string{"SharedBody", "AnonBodyABody", "AnonBodyBBody", "AnonFormAForm", "AnonFormBForm"} {
		if schemas[want] == nil {
			t.Errorf("missing component schema %q in %v", want, schemas)
		}
	}
}

// ---- The document's bytes without serving it ----

func TestOpenAPIDocumentReturnsTheBytesTheAppServes(t *testing.T) {
	app := bites.New()

	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Public().Post("/things", ok[CreateThing])
	before, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(before) || !strings.Contains(string(before), `"CreateThingBody"`) {
		t.Fatalf("not the document: %s", before)
	}
	before[0] = 'X' // the slice is the caller's
	again, _ := app.OpenAPIDocument()
	if again[0] != '{' {
		t.Fatal("a caller changed the app's document")
	}
	srv := bitetest.New(t, app)
	if served := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text(); served != string(again) {
		t.Fatalf("the returned bytes and the served ones differ:\n%s\n%s", again, served)
	}
	after, _ := app.OpenAPIDocument()
	if string(after) != string(again) {
		t.Fatal("asking after serving gives another document")
	}
}

func TestOpenAPIDocumentWithNoInfoIsAnErrorNamingBothWaysToGiveIt(t *testing.T) {
	_, err := bites.New().OpenAPIDocument()
	if err == nil || !strings.Contains(err.Error(), "app.OpenAPIInfo(bites.Info{Title, Version})") || !strings.Contains(err.Error(), "r.OpenAPI(path, info)") {
		t.Fatalf("got %v", err)
	}
}

func TestOpenAPIInfoGivesTheDocumentItsInfoAndServesNoRoute(t *testing.T) {
	info := bites.Info{Title: "Shop", Version: "2", Servers: []bites.Server{{URL: "/api"}},
		SchemaName: func(_, name string) string { return "V2" + name }}
	served := bites.New()
	served.Public().OpenAPI("/openapi.json", info)
	served.Public().Post("/things", ok[CreateThing])
	want, err := served.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}

	app := bites.New()
	app.Public().Post("/things", ok[CreateThing]) // before the Info: the order of calls never matters
	app.OpenAPIInfo(info)
	info.Servers[0].URL = "/changed" // the app keeps its own
	got, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the document differs from the one r.OpenAPI serves:\n%s\n%s", got, want)
	}
	for _, r := range app.Routes() {
		if r.Builtin != "" || r.Pattern != "/things" {
			t.Errorf("a route was added: %+v", r)
		}
	}
	bitetest.New(t, app).Get("/openapi.json").Expect(404)
}

// The challenge's realm is the document's title, however the Info was given.
func TestTheTitleOfOpenAPIInfoIsTheRealmOfA401(t *testing.T) {
	app := bites.New()
	app.OpenAPIInfo(bites.Info{Title: "Shop", Version: "1"})
	app.Require(bites.BearerToken(bites.NewSecret("0123456789abcdef0123456789abcdef"))).Get("/x", ok[Empty])
	bitetest.New(t, app).Get("/x").Expect(401).ExpectHeader("WWW-Authenticate", `Bearer realm="Shop"`)
}

// ---- Created's Location is stated on every route that may answer one (ADR 0013) ----

func locationDocOf(t *testing.T, opts ...bites.RouteOption) map[string]any {
	t.Helper()
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/things", func(context.Context, Empty) (bites.Created[User], error) {
			return bites.Created[User]{Location: "/things/1"}, nil
		}, opts...)
	})
	var doc map[string]any
	if err := json.Unmarshal([]byte(srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()), &doc); err != nil {
		t.Fatal(err)
	}
	return dig(doc, "paths", "/things", "post", "responses", "201").(map[string]any)
}

func TestACreatedRouteStatesLocationAsAnOptionalHeaderWithNoOption(t *testing.T) {
	h := dig(locationDocOf(t), "headers", "Location")
	if h == nil || dig(h, "required") != nil || dig(h, "schema", "type") != "string" {
		t.Fatalf("Location is an optional string header: %v", h)
	}
}

func TestACreatedInsideAOneOfAndAReturnsStatesItsLocationAsOptional(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/a", func(context.Context, Empty) (docAnswer, error) { return docAnswer{}, nil })
		app.Public().Post("/b", func(context.Context, Empty) (docResult, error) { return nil, nil }, bites.Returns[bites.Created[docUser]](), bites.Returns[docUser]())
	})
	for _, p := range []string{"/a", "/b"} {
		if h := dig(doc, "paths", p, "post", "responses", "201", "headers", "Location"); h == nil || dig(h, "required") != nil {
			t.Errorf("%s: %s", p, jsonOf(dig(doc, "paths", p, "post", "responses")))
		}
	}
}

func TestAnAcceptedStatesItsLocationAndEveryBodyWrapperItsETagAsOptionalAndAGetOfAnOKA304(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/jobs", func(context.Context, Empty) (bites.Accepted[docUser], error) { return bites.Accepted[docUser]{}, nil })
		app.Public().Get("/users", func(context.Context, Empty) (bites.OK[docUser], error) { return bites.OK[docUser]{}, nil })
		app.Public().Post("/users", func(context.Context, Empty) (bites.OK[docUser], error) { return bites.OK[docUser]{}, nil })
	})
	acc := dig(doc, "paths", "/jobs", "post", "responses", "202", "headers")
	if dig(acc, "Location", "required") != nil || dig(acc, "Location", "schema", "type") != "string" || dig(acc, "ETag", "required") != nil || dig(acc, "ETag") == nil {
		t.Fatalf("202: %s", jsonOf(acc))
	}
	if dig(doc, "paths", "/users", "get", "responses", "304") == nil || dig(doc, "paths", "/users", "get", "responses", "200", "headers", "ETag") == nil {
		t.Fatalf("GET: %s", jsonOf(dig(doc, "paths", "/users", "get", "responses")))
	}
	if dig(doc, "paths", "/users", "post", "responses", "304") != nil {
		t.Fatalf("a POST answers no 304: %s", jsonOf(dig(doc, "paths", "/users", "post", "responses")))
	}
}

// parameterSchemas is the schema of each parameter of GET /x by name.
func parameterSchemas(t *testing.T, register func(*bites.App)) map[string]any {
	t.Helper()
	doc := docOf(t, func(a *bites.App) {
		a.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		register(a)
	})
	out := map[string]any{}
	for _, p := range dig(doc, "paths", "/x", "get", "parameters").([]any) {
		out[dig(p, "name").(string)] = p
	}
	return out
}

func TestTheDocumentStatesADefaultInTheParametersSchemaAndMarksTheParameterOptional(t *testing.T) {
	ps := parameterSchemas(t, func(a *bites.App) { a.Public().Get("/x", ok[dfltIn]) })
	for name, want := range map[string]string{
		"limit":    `{"default":50,"format":"int64","maximum":100,"minimum":1,"type":"integer"}`,
		"sort":     `{"default":"risk","enum":["risk","due","name"],"type":"string"}`,
		"archived": `{"default":false,"type":"boolean"}`,
	} {
		if got := jsonOf(dig(ps[name], "schema")); got != want {
			t.Errorf("%s: schema %s, want %s", name, got, want)
		}
		if dig(ps[name], "required") != false {
			t.Errorf("%s: a parameter with a default is not required", name)
		}
	}
	if dig(ps["owner"], "required") != true || dig(ps["owner"], "schema", "default") != nil {
		t.Errorf("owner has no default and stays required: %v", ps["owner"])
	}
}

func TestADefaultIsStatedInTheDocumentAsTheTypeOfItsSchema(t *testing.T) {
	ps := parameterSchemas(t, func(a *bites.App) { a.Public().Get("/x", ok[dfltKindsIn]) })
	for name, want := range map[string]string{"since": `"2026-01-01"`, "ratio": `0.5`, "id": `"6ba7b810-9dad-11d1-80b4-00c04fd430c8"`} {
		if got := jsonOf(dig(ps[name], "schema", "default")); got != want {
			t.Errorf("%s: default %s, want %s", name, got, want)
		}
	}
}

type dfltKinds struct {
	Since bites.Date `query:"since" default:"2026-01-01"`
	Ratio float64    `query:"ratio" default:"0.5"`
	ID    uuid.UUID  `query:"id" default:"6ba7b810-9dad-11d1-80b4-00c04fd430c8"`
}

type dfltKindsIn struct{ dfltKinds }

// A type that writes its own JSON is described by what its app declared for it (ADR 0076).
type (
	stampBody struct {
		At      stamp
		Maybe   bites.Opt[stamp]
		Nothing bites.Null[stamp]
		Many    []stamp
		ByName  map[string]stamp
		Free    json.RawMessage
		Config  stampFree
	}
	stampFree struct{ raw []byte }
)

func (s stampFree) MarshalJSON() ([]byte, error) { return s.raw, nil }

func (s *stampFree) UnmarshalJSON(b []byte) error { s.raw = append(s.raw[:0], b...); return nil }

func stampDoc(t *testing.T, s bites.JSONSchema, free bites.JSONSchema) map[string]any {
	t.Helper()
	srv := startWith(t, func(app *bites.App) {
		app.Public().Post("/stamps", func(context.Context, struct{ Body stampBody }) (stampBody, error) { return stampBody{}, nil })
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
	}, func(o *bites.Options) {
		o.Types = []bites.TypeInfo{bites.JSONSchemaOf[stamp](s), bites.JSONSchemaOf[stampFree](free)}
	})
	var doc map[string]any
	if err := json.Unmarshal(srv.Do(req("GET", "/openapi.json")).Body, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestARegisteredJSONTypeIsDescribedWhereverItAppearsInARequestAndAResponse(t *testing.T) {
	doc := stampDoc(t, bites.JSONSchema{Type: "string", Format: "date-time", Nullable: true}, bites.JSONSchema{Type: "any"})
	// A request cannot carry the null: the decoder refuses it for a field that is not a Null.
	for comp, want := range map[string]string{
		"stampBody.Request":  `{"format":"date-time","type":"string"}`,
		"stampBody.Response": `{"format":"date-time","type":["string","null"]}`,
	} {
		props := dig(doc, "components", "schemas", comp, "properties")
		if props == nil {
			t.Fatalf("no component %s in %s", comp, jsonOf(dig(doc, "components", "schemas")))
		}
		for _, f := range []string{"at", "maybe", "nothing"} {
			if got := jsonOf(dig(props, f)); got != want && !(f == "nothing" && comp == "stampBody.Request") {
				t.Errorf("%s.%s: %s, want %s", comp, f, got, want)
			}
		}
		if got := jsonOf(dig(props, "nothing")); strings.Contains(got, "anyOf") {
			t.Errorf("%s.nothing: %s", comp, got)
		}
		if got := jsonOf(dig(props, "many")); got != `{"items":`+want+`,"type":"array"}` {
			t.Errorf("%s.many: %s", comp, got)
		}
		if got := jsonOf(dig(props, "by_name")); got != `{"additionalProperties":`+want+`,"type":"object"}` {
			t.Errorf("%s.by_name: %s", comp, got)
		}
		if jsonOf(dig(props, "config")) != "{}" || jsonOf(dig(props, "free")) != "{}" {
			t.Errorf("%s: a free-form type is not {}: %s", comp, jsonOf(props))
		}
	}
}

func TestARegisteredJSONTypeThatIsNotNullableIsDescribedWithoutNull(t *testing.T) {
	doc := stampDoc(t, bites.JSONSchema{Type: "string", Format: "date-time"}, bites.JSONSchema{Type: "object"})
	if s := jsonOf(dig(doc, "components", "schemas")); !strings.Contains(s, `"at":{"format":"date-time","type":"string"}`) || !strings.Contains(s, `"config":{"type":"object"}`) {
		t.Errorf("components: %s", s)
	}
}

type rawBody struct{ Payload json.RawMessage }

func TestAJSONRawMessageIsFreeFormByNameAndNeedsNoRegistration(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().Post("/raw", func(context.Context, struct{ Body rawBody }) (rawBody, error) { return rawBody{}, nil })
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
	})
	if s := jsonOf(dig(doc, "components", "schemas")); !strings.Contains(s, `"payload":{}`) {
		t.Errorf("components: %s", s)
	}
}

type styleBits struct {
	Bold  bool   `json:"bold"`
	Color string `json:"color"`
}

type rawJSONBody struct {
	Style bites.RawJSON[styleBits]
	Tags  bites.Opt[bites.RawJSON[[]string]]
}

func TestARawJSONIsDocumentedAsItsTypeAllowingNullInARequestAndAResponse(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().Post("/raw", func(context.Context, struct{ Body rawJSONBody }) (rawJSONBody, error) { return rawJSONBody{}, nil })
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
	})
	s := jsonOf(dig(doc, "components", "schemas"))
	if !strings.Contains(s, `"style":{"anyOf":[{"$ref":"#/components/schemas/styleBits.Request"},{"type":"null"}]}`) {
		t.Errorf("style: %s", s)
	}
	if !strings.Contains(s, `"tags":{"items":{"type":"string"},"type":["array","null"]}`) {
		t.Errorf("tags: %s", s)
	}
	if !strings.Contains(s, `"styleBits.Request":{`) || !strings.Contains(s, `"bold":{"type":"boolean"}`) {
		t.Errorf("the named type is a component: %s", s)
	}
}

func TestARegisteredJSONTypeIsStillReadAndWrittenByItsOwnMethods(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Public().Post("/stamps", func(_ context.Context, in struct{ Body struct{ At stamp } }) (struct{ At stamp }, error) {
			return struct{ At stamp }(in.Body), nil
		})
		app.Public().Get("/none", func(context.Context, Empty) (struct{ At stamp }, error) { return struct{ At stamp }{}, nil })
	}, func(o *bites.Options) {
		o.Types = []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string", Format: "date-time", Nullable: true})}
	})
	if r := srv.Do(jsonReq("POST", "/stamps", `{"at":"2026-11-03T10:00:00Z"}`)); r.Status != 200 || r.Text() != `{"at":"2026-11-03T10:00:00Z"}` {
		t.Errorf("%d %s", r.Status, r.Text())
	}
	if r := srv.Do(req("GET", "/none")); r.Status != 200 || r.Text() != `{"at":null}` {
		t.Errorf("%d %s", r.Status, r.Text())
	}
}

func TestTheErrorStatusesARouteNamesAreProblemAnswersAddedToAGroupsAndTheFrameworksOwn(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		g := app.Public().Group("/rooms")
		g.Put("/{id}", func(context.Context, struct {
			ID int64 `path:"id"`
		}) (bites.NoContent, error) {
			return bites.NoContent{}, nil
		}, bites.ErrorStatuses(404), bites.ErrorStatuses(409, 412, 400))
	})
	rs := dig(doc, "paths", "/rooms/{id}", "put", "responses").(map[string]any)
	for _, st := range []string{"404", "409", "412"} {
		if dig(rs, st, "$ref") != "#/components/responses/Error" {
			t.Errorf("%s is a problem answer: %v", st, rs[st])
		}
	}
	if dig(rs, "400", "$ref") != "#/components/responses/InvalidInput" {
		t.Errorf("the framework's own 400 stays as it was: %v", rs["400"])
	}
}

func TestErrorStatuses429IsTheRateLimitsAnswerWithItsHeaders(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		g := app.Public().Group("/api")
		g.Get("/me", func(context.Context, struct{}) (bites.OK[docUser], error) { return bites.OK[docUser]{}, nil }, bites.ErrorStatuses(429))
	})
	if got := dig(doc, "paths", "/api/me", "get", "responses", "429", "$ref"); got != "#/components/responses/TooManyRequests" {
		t.Errorf("a 429 a Provider sends through Allow is the rate limit's answer: %v", got)
	}
	if dig(doc, "components", "responses", "TooManyRequests", "headers", "Retry-After") == nil {
		t.Error("the rate limit's answer is in the components, with Retry-After")
	}
}

func TestAFileAnswerStatesItsHeadersRangesAndRefusalsAndMediaTypeAndSendsHeaderStateWhatTheHandlerSets(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/files/{id}", func(context.Context, struct {
			ID int64 `path:"id"`
		}) (bites.File, error) {
			return bites.File{}, nil
		}, bites.MediaType("application/pdf"))
		app.Public().Get("/export", func(context.Context, struct{}) (bites.Stream, error) { return bites.Stream{}, nil },
			bites.MediaType("application/x-ndjson"))
		app.Public().Put("/notes/{id}", func(context.Context, struct {
			ID int64 `path:"id"`
		}) (bites.OK[docUser], error) {
			return bites.OK[docUser]{}, nil
		}, bites.SendsHeader[string]("ETag", "The version of the note."))
	})
	file := dig(doc, "paths", "/files/{id}", "get", "responses").(map[string]any)
	for _, h := range []string{"ETag", "Last-Modified", "Accept-Ranges", "Content-Disposition"} {
		if dig(file, "200", "headers", h) == nil {
			t.Errorf("a File's 200 states %s: %v", h, file["200"])
		}
	}
	if dig(file, "206", "headers", "Content-Range") == nil || dig(file, "304") == nil || dig(file, "412") == nil || dig(file, "416") == nil {
		t.Errorf("a File states 206, 304, 412 and 416: %v", file)
	}
	if dig(file, "200", "content", "application/pdf") == nil || dig(file, "206", "content", "application/pdf") == nil || dig(file, "200", "content", "*/*") != nil {
		t.Errorf("MediaType replaces any type on the 200 and the 206: %v", file)
	}
	if dig(doc, "paths", "/export", "get", "responses", "200", "content", "application/x-ndjson") == nil {
		t.Errorf("a Stream's media type: %v", dig(doc, "paths", "/export", "get", "responses"))
	}
	if dig(doc, "paths", "/notes/{id}", "put", "responses", "200", "headers", "ETag") == nil {
		t.Errorf("SendsHeader states the ETag: %v", dig(doc, "paths", "/notes/{id}", "put", "responses"))
	}
}

func TestAMultipartBodyIsMultipartFormDataWithFormatBinaryForAFileAnArrayForAListOfFilesAndAnEncodingContentTypeFromAccept(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Listings", Version: "1"})
		app.Public().Post("/listings", mpHandler(nil), bites.MaxBody(8<<20))
	})
	content := dig(doc, "paths", "/listings", "post", "requestBody", "content").(map[string]any)
	if len(content) != 1 {
		t.Fatalf("one media type expected: %s", jsonOf(content))
	}
	entry := dig(content, "multipart/form-data").(map[string]any)
	schema := entry["schema"].(map[string]any)
	if r, ok := schema["$ref"].(string); ok {
		schema = dig(doc, append([]string{"components", "schemas"}, strings.TrimPrefix(r, "#/components/schemas/"))...).(map[string]any)
	}
	props := schema["properties"].(map[string]any)
	if got := jsonOf(props["cover"]); !strings.Contains(got, `"format":"binary"`) || !strings.Contains(got, `"type":"string"`) || !strings.Contains(got, "At most 3145728 bytes.") {
		t.Errorf("a file: %s", got)
	}
	if got := jsonOf(props["gallery"]); !strings.Contains(got, `"type":"array"`) || !strings.Contains(got, `"format":"binary"`) {
		t.Errorf("a list of files: %s", got)
	}
	if got := jsonOf(props["floor"]); !strings.Contains(got, `"format":"binary"`) {
		t.Errorf("an optional file: %s", got)
	}
	if got := jsonOf(props["title"]); strings.Contains(got, "binary") {
		t.Errorf("a text field: %s", got)
	}
	required := jsonOf(schema["required"])
	if !strings.Contains(required, `"cover"`) || !strings.Contains(required, `"title"`) || strings.Contains(required, `"floor"`) || strings.Contains(required, `"gallery"`) {
		t.Errorf("required: %s", required)
	}
	enc := jsonOf(entry["encoding"])
	if want := `{"cover":{"contentType":"image/png, image/jpeg"},"floor":{"contentType":"image/png, image/jpeg"},"gallery":{"contentType":"image/png, image/jpeg"}}`; enc != want {
		t.Errorf("encoding\n got  %s\n want %s", enc, want)
	}
	if dig(doc, "paths", "/listings", "post", "responses", "413") == nil || dig(doc, "paths", "/listings", "post", "responses", "400") == nil {
		t.Error("a Multipart route can answer 400 and 413")
	}
}

// The types of the example, header and deprecated tests (ADR 0020).
type (
	exHandle    string
	exHeaderSeq int
	exAddress   struct {
		City string `example:"Bandung"`
		Zip  exZip  `pattern:"^[0-9]{5}$" example:"40115"`
	}
	exZip     string
	exAccount struct {
		Handle  exHandle `validate:"min=3,max=12" example:"ayu_k"`
		Address exAddress
		Legacy  string            `example:"old"`
		Nick    bites.Opt[string] `example:"ayu"`
	}
	exAccountOut struct {
		Handle exHandle `validate:"min=3,max=12"`
		Fax    string
		Notes  string `json:"notes,omitempty"`
	}
	exFilter struct {
		Handle exHandle `query:"handle" validate:"min=3,max=12" example:"ayu_k"`
		Sort   string   `query:"sort"`
		Order  string   `query:"order"`
	}
	exFilterQuery struct {
		exFilter
		Dir string `query:"dir"`
	}
	exFilterIn struct {
		exFilterQuery
		exOldHeader
	}
	exOldHeader struct {
		XOld string `header:"X-Old"`
	}
)

func (exAccount) DeprecatedFields() []string     { return []string{"Legacy"} }
func (exAccountOut) DeprecatedFields() []string  { return []string{"Fax"} }
func (exFilter) DeprecatedFields() []string      { return []string{"Sort"} }
func (exFilterQuery) DeprecatedFields() []string { return []string{"Dir"} }
func (exOldHeader) DeprecatedFields() []string   { return []string{"XOld"} }

func TestAFieldsExampleTagIsWrittenInItsSchemaAsAnExamplesArrayInTheCodecsForm(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/accounts", docEcho[struct{ Body exAccount }, bites.Created[exAccount]])
		app.Public().Get("/accounts", docEcho[struct {
			Handle exHandle `query:"handle" validate:"min=3,max=12" example:"ayu_k"`
		}, exAccountOut])
	})
	acc := dig(doc, "components", "schemas", "exAccount.Request")
	if acc == nil {
		acc = dig(doc, "components", "schemas", "exAccount")
	}
	for name, want := range map[string]string{"handle": `["ayu_k"]`, "legacy": `["old"]`, "nick": `["ayu"]`} {
		if got := jsonOf(dig(acc, "properties", name, "examples")); got != want {
			t.Errorf("the body member %s states its example as the wire writes it: %s", name, got)
		}
	}
	addr := dig(doc, "components", "schemas", "exAddress.Request")
	if addr == nil {
		addr = dig(doc, "components", "schemas", "exAddress")
	}
	if got := jsonOf(dig(addr, "properties", "zip", "examples")); got != `["40115"]` {
		t.Errorf("a nested struct's field states its own example: %s", got)
	}
	if got := jsonOf(dig(doc, "paths", "/accounts", "get", "parameters")); !strings.Contains(got, `"examples":["ayu_k"]`) {
		t.Errorf("a parameter states its example in the parameter's schema: %s", got)
	}
}

func TestAnExampleThatItsOwnRulesRefuseIsAPanicAtRegistrationNamingTheRule(t *testing.T) {
	for name, c := range map[string]struct {
		reg  func(*bites.App)
		want string
	}{
		"a body field": {func(app *bites.App) {
			app.Public().Post("/x", docEcho[struct {
				Body struct {
					H exHandle `validate:"min=3,max=12" example:"ab"`
				}
			}, bites.NoContent])
		}, `example:"ab" is refused by the field's own type or rules: must be between 3 and 12 characters`},
		"a query parameter": {func(app *bites.App) {
			app.Public().Get("/x", docEcho[struct {
				H exHandle `query:"h" validate:"min=3,max=12" example:"ab"`
			}, bites.NoContent])
		}, `has example:"ab", which its own type or rules refuse: must be between 3 and 12 characters`},
	} {
		msg := recoverMessage(func() {
			app := bites.New(bites.Options{Clock: bitetest.NewClock()})
			c.reg(app)
			checked(app)
		})
		if !strings.Contains(msg, c.want) {
			t.Errorf("%s: %q", name, msg)
		}
	}
}

func TestAResponseHeaderStatesItsDescriptionAndTheSchemaOfItsType(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		g := app.Public().Group("/v1")
		g.Get("/accounts", docEcho[struct{}, bites.OK[exAccountOut]],
			bites.SendsHeader[string]("X-Request-Cost", "Units of quota the call used."),
			bites.SendsHeader[int]("X-Total-Count", "How many accounts match, before paging."),
			bites.SendsHeader[exHeaderSeq]("X-Seq", "The sequence of the answer."))
	})
	h := dig(doc, "paths", "/v1/accounts", "get", "responses", "200", "headers")
	if got := jsonOf(dig(h, "X-Total-Count")); got != `{"description":"How many accounts match, before paging.","schema":{"format":"int64","type":"integer"}}` {
		t.Errorf("a header of an int: %s", got)
	}
	if got := jsonOf(dig(h, "X-Seq")); got != `{"description":"The sequence of the answer.","schema":{"format":"int64","type":"integer"}}` {
		t.Errorf("a header of a named type states its type's schema (a response header has no field, so no rule tag): %s", got)
	}
	if got := jsonOf(dig(h, "X-Request-Cost", "description")); got != `"Units of quota the call used."` {
		t.Errorf("a group's header reaches its routes: %s", got)
	}
}

func TestASendsHeaderReplacesTheHeaderTheFrameworkStatesOnAFile(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/f", docEcho[struct{}, bites.File], bites.SendsHeader[string]("ETag", "The hash of the file."))
	})
	if got := dig(doc, "paths", "/f", "get", "responses", "200", "headers", "ETag", "description"); got != "The hash of the file." {
		t.Errorf("the route's description wins: %v", got)
	}
}

func TestDeprecatedFieldsMarksAParameterAndABodyFieldAndAResponseFieldDeprecated(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/accounts", docEcho[struct{ Body exAccount }, bites.OK[exAccountOut]])
		app.Public().Get("/search", docEcho[exFilterIn, bites.NoContent])
	})
	props := func(name string) any {
		for _, k := range []string{name + ".Request", name} {
			if p := dig(doc, "components", "schemas", k, "properties"); p != nil {
				return p
			}
		}
		return nil
	}
	if dig(props("exAccount"), "legacy", "deprecated") != true || dig(props("exAccount"), "handle", "deprecated") != nil {
		t.Errorf("a body field named by DeprecatedFields is deprecated and its sibling is not: %v", props("exAccount"))
	}
	if dig(props("exAccountOut"), "fax", "deprecated") != true {
		t.Errorf("a response field can be deprecated: %v", props("exAccountOut"))
	}
	deprecated := map[string]bool{}
	for _, p := range dig(doc, "paths", "/search", "get", "parameters").([]any) {
		deprecated[dig(p, "in").(string)+"."+dig(p, "name").(string)] = dig(p, "deprecated") == true
	}
	if !deprecated["query.sort"] || !deprecated["query.dir"] || !deprecated["header.X-Old"] || deprecated["query.handle"] {
		t.Errorf("a parameter is deprecated when its section's struct or an embedded one names it: %v", deprecated)
	}
}

type (
	exStaleDeprecation struct{ Name string }
	exStaleSection     struct {
		Name string `query:"name"`
	}
)

func (exStaleDeprecation) DeprecatedFields() []string { return []string{"Nmae"} }
func (exStaleSection) DeprecatedFields() []string     { return []string{"Nmae"} }

func TestAnErrorStatusWithMembersIsAProblemAnswerWithTheFieldsOfItsTypeAddedInTheDocument(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		g := app.Public().Group("/docs")
		g.Post("/{id}/ops", func(context.Context, struct {
			ID int64 `path:"id"`
		}) (bites.NoContent, error) {
			return bites.NoContent{}, nil
		}, bites.ErrorStatuses(404), bites.ErrorStatus[staleBlocks](409), bites.ErrorStatuses(412))
	})
	rs := dig(doc, "paths", "/docs/{id}/ops", "post", "responses").(map[string]any)
	if dig(rs, "409", "$ref") != nil || dig(rs, "409", "content", "application/problem+json", "schema", "allOf") == nil {
		t.Fatalf("a 409 with members is its own response, not the shared Error: %s", jsonOf(rs["409"]))
	}
	all := dig(rs, "409", "content", "application/problem+json", "schema", "allOf").([]any)
	if len(all) != 2 || dig(all[0], "properties", "title") == nil || dig(all[0], "properties", "request_id") == nil {
		t.Fatalf("the first part is the problem's own members: %s", jsonOf(all))
	}
	if dig(all[1], "$ref") != "#/components/schemas/staleBlocks" {
		t.Fatalf("the second part is the type of the members: %s", jsonOf(all[1]))
	}
	st := dig(doc, "components", "schemas", "staleBlocks").(map[string]any)
	if dig(st, "properties", "conflicts", "items", "$ref") == nil || dig(st, "properties", "hint") == nil {
		t.Fatalf("the members' schema has the wire names of the fields: %s", jsonOf(st))
	}
	if dig(rs, "404", "$ref") != "#/components/responses/Error" || dig(rs, "412", "$ref") != "#/components/responses/Error" {
		t.Errorf("the other statuses are the shared Error: %s", jsonOf(rs))
	}
}

// A type of the app's own that keeps every member a client sent states its schema by a method on
// itself: named members the clients read, and the rest left open (ADR 0076).
type (
	node struct{ raw []byte }

	nodeBody struct {
		Head  node
		Nodes []node
		Opt   bites.Opt[node]
	}

	nodeNullable struct{ raw []byte }
	nodeNullBody struct{ N nodeNullable }
)

func (n node) MarshalJSON() ([]byte, error) { return n.raw, nil }

func (n *node) UnmarshalJSON(b []byte) error { n.raw = append(n.raw[:0], b...); return nil }

func (node) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{
		Type: "object",
		Open: true,
		Properties: []bites.JSONProperty{
			{Name: "id", Schema: bites.JSONSchema{Type: "string"}, Required: true},
			{Name: "x", Schema: bites.JSONSchema{Type: "number"}},
			{Name: "tags", Schema: bites.JSONSchema{Type: "array", Items: &bites.JSONSchema{Type: "string"}}},
		},
	}
}

func (n nodeNullable) MarshalJSON() ([]byte, error) { return n.raw, nil }

func (n *nodeNullable) UnmarshalJSON(b []byte) error { n.raw = append(n.raw[:0], b...); return nil }

func (*nodeNullable) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{Type: "object", Nullable: true, Properties: []bites.JSONProperty{{Name: "id", Schema: bites.JSONSchema{Type: "string"}, Required: true}}}
}

func TestATypeThatStatesItsSchemaWithAMethodIsDescribedByItsNamedMembersAndLeftOpen(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().Post("/nodes", func(context.Context, struct{ Body nodeBody }) (nodeBody, error) { return nodeBody{}, nil })
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
	})
	want := `{"additionalProperties":true,"properties":{"id":{"type":"string"},"tags":{"items":{"type":"string"},"type":"array"},"x":{"type":"number"}},"required":["id"],"type":"object"}`
	for _, comp := range []string{"nodeBody.Request", "nodeBody.Response"} {
		props := dig(doc, "components", "schemas", comp, "properties")
		if props == nil {
			t.Fatalf("no component %s in %s", comp, jsonOf(dig(doc, "components", "schemas")))
		}
		if got := jsonOf(dig(props, "head")); got != want {
			t.Errorf("%s.head: %s\nwant %s", comp, got, want)
		}
		if got := jsonOf(dig(props, "nodes")); got != `{"items":`+want+`,"type":"array"}` {
			t.Errorf("%s.nodes: %s", comp, got)
		}
	}
}

func TestAMethodSchemaThatIsNullableAddsNullToAResponseOnlyAndAMemberOfItIsStatedClosed(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().Post("/n", func(context.Context, struct{ Body nodeNullBody }) (nodeNullBody, error) { return nodeNullBody{}, nil })
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
	})
	if got := jsonOf(dig(doc, "components", "schemas", "nodeNullBody.Request", "properties", "n")); got != `{"additionalProperties":false,"properties":{"id":{"type":"string"}},"required":["id"],"type":"object"}` {
		t.Errorf("request: %s", got)
	}
	if got := jsonOf(dig(doc, "components", "schemas", "nodeNullBody.Response", "properties", "n")); !strings.Contains(got, `"type":["object","null"]`) {
		t.Errorf("response: %s", got)
	}
}

// DocAnonBodyIn describes the fields of its anonymous Body by dotted keys, and its Form of another
// Input likewise: an unnamed struct has no method of its own to say them.
type DocAnonBodyIn struct {
	ID   int `path:"id"`
	Body struct {
		Title string
		Inner struct{ N int }
		Tags  []struct{ Name string }
		Old   string
		Named docAnonNamed
	}
}

type docAnonNamed struct{ Own string }

func (docAnonNamed) Descriptions() map[string]string {
	return map[string]string{"Own": "The named struct says its own."}
}

func (DocAnonBodyIn) Descriptions() map[string]string {
	return map[string]string{
		"ID":             "The note's id.",
		"Body.Title":     "The title.",
		"Body.Inner.N":   "A number.",
		"Body.Tags.Name": "A tag's name.",
		"Body.Old":       "Use Title.",
	}
}
func (DocAnonBodyIn) DeprecatedFields() []string { return []string{"Body.Old"} }

type DocAnonFormIn struct {
	Form struct {
		Title string
		Count int
	}
}

func (DocAnonFormIn) Descriptions() map[string]string {
	return map[string]string{"Form.Title": "The form title."}
}

// DocAnonBodyOtherIn has the same anonymous struct as DocAnonBodyIn and says other words.
type DocAnonBodyOtherIn struct {
	ID   int `path:"id"`
	Body struct {
		Title string
		Inner struct{ N int }
		Tags  []struct{ Name string }
		Old   string
		Named docAnonNamed
	}
}

func (DocAnonBodyOtherIn) Descriptions() map[string]string {
	return map[string]string{"Body.Title": "The other title."}
}

func TestADottedKeyOfTheInputsDescriptionsDescribesAFieldOfItsAnonymousBodyAtAnyDepth(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/notes/{id}", docEcho[DocAnonBodyIn, bites.NoContent])
	})
	props := dig(doc, "components", "schemas", "DocAnonBodyInBody", "properties")
	if props == nil {
		t.Fatalf("the anonymous Body is a component named after the Input: %s", jsonOf(dig(doc, "components")))
	}
	if dig(props, "title", "description") != "The title." || dig(props, "old", "description") != "Use Title." || dig(props, "old", "deprecated") != true {
		t.Errorf("a field of the Body: %s", jsonOf(props))
	}
	if dig(props, "inner", "properties", "n", "description") != "A number." {
		t.Errorf("a field of an inner anonymous struct: %s", jsonOf(props))
	}
	if dig(props, "tags", "items", "properties", "name", "description") != "A tag's name." {
		t.Errorf("a field of the elements of a list: %s", jsonOf(props))
	}
	if dig(doc, "components", "schemas", "docAnonNamed", "properties", "own", "description") != "The named struct says its own." || dig(props, "named", "description") != nil {
		t.Errorf("a named struct inside keeps its own descriptions: %s", jsonOf(props))
	}
	params := dig(doc, "paths", "/notes/{id}", "post", "parameters").([]any)
	if dig(params[0], "description") != "The note's id." {
		t.Errorf("the path parameter keeps its description: %s", jsonOf(params))
	}
}

func TestADottedKeyDescribesAFieldOfTheAnonymousFormOfAMultipartOrUrlencodedBody(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/notes", docEcho[DocAnonFormIn, bites.NoContent])
	})
	props := dig(doc, "components", "schemas", "DocAnonFormInForm", "properties")
	if dig(props, "title", "description") != "The form title." || dig(props, "count", "description") != nil {
		t.Errorf("%s", jsonOf(doc["components"]))
	}
}

func TestTwoInputsOfOneAnonymousBodyTypeEachKeepTheirOwnWords(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/notes/{id}", docEcho[DocAnonBodyIn, bites.NoContent])
		app.Public().Put("/notes/{id}", docEcho[DocAnonBodyOtherIn, bites.NoContent])
	})
	if got := dig(doc, "paths", "/notes/{id}", "post", "requestBody", "content", "application/json", "schema", "$ref"); got != "#/components/schemas/DocAnonBodyInBody" {
		t.Fatalf("post ref = %v", got)
	}
	if got := dig(doc, "paths", "/notes/{id}", "put", "requestBody", "content", "application/json", "schema", "$ref"); got != "#/components/schemas/DocAnonBodyOtherInBody" {
		t.Fatalf("put ref = %v", got)
	}
	post := dig(doc, "components", "schemas", "DocAnonBodyInBody", "properties", "title", "description")
	put := dig(doc, "components", "schemas", "DocAnonBodyOtherInBody", "properties", "title", "description")
	if post != "The title." || put != "The other title." {
		t.Errorf("post %v, put %v\n%s", post, put, jsonOf(doc["components"]))
	}
}

func TestOneInputWithDottedKeysOnTwoRoutesRegistersAndDescribesBoth(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/notes/{id}", docEcho[DocAnonBodyIn, bites.NoContent])
		app.Public().Put("/notes/{id}", docEcho[DocAnonBodyIn, bites.NoContent])
	})
	for _, m := range []string{"post", "put"} {
		ref := dig(doc, "paths", "/notes/{id}", m, "requestBody", "content", "application/json", "schema", "$ref")
		if ref != "#/components/schemas/DocAnonBodyInBody" {
			t.Errorf("%s: %v", m, ref)
		}
	}
	if dig(doc, "components", "schemas", "DocAnonBodyInBody", "properties", "title", "description") != "The title." {
		t.Errorf("%s", jsonOf(doc["components"]))
	}
}

// The types of the regression tests of issues #21 and #22.
type (
	badMembers struct{ C chan int }

	formBase struct {
		Scan bites.FormFile `form:"scan_file" validate:"maxsize=1KiB"`
	}
	formUpload struct {
		formBase
		User   string           `form:"username"`
		Avatar bites.FormFile   `form:"avatar_file" validate:"accept=image/png,maxsize=1KiB"`
		Extra  []bites.FormFile `form:"extra" validate:"min=1,max=2,maxsize=1KiB"`
		Limit  int              `form:"limit" default:"10"`
		IDs    bites.Opt[[]int] `form:"ids" example:"1, 2"`
	}

	writeOnly struct{ n int }
	respOnly  struct {
		Name  *string   `example:"ada"`
		Age   *int      `example:"3"`
		Any   any       `example:"{\"a\":1}"`
		Stamp writeOnly `example:"abc"`
	}

	textExamples struct {
		Tags  []int            `query:"tags" example:"1,2"`
		Trace bites.Opt[[]int] `header:"X-Trace" example:"3"`
		Flag  bool             `query:"flag" example:"1"`
		Num   float32          `query:"num" example:".5"`
		Count int              `query:"count" example:"+5"`
		Level textInt          `query:"level" example:"7"`
	}
	textInt int

	boundsBody struct {
		Small  int8 `validate:"max=10"`
		Nested nullableProps
	}
	nullableProps struct{ raw []byte }

	mapQuery struct {
		Filter map[string]string `query:"filter" validate:"min=1"`
	}

	wordsA struct{ Title string }
	wordsB struct {
		Title string `json:"other"`
	}
	wordsBoth struct {
		wordsA
		wordsB
	}
)

func (w writeOnly) MarshalJSON() ([]byte, error) { return []byte(`"abc"`), nil }

func (writeOnly) JSONSchema() bites.JSONSchema { return bites.JSONSchema{Type: "string"} }

func (t *textInt) UnmarshalText(b []byte) error { *t = textInt(len(b)); return nil }

func (n nullableProps) MarshalJSON() ([]byte, error) { return n.raw, nil }

func (n *nullableProps) UnmarshalJSON(b []byte) error { n.raw = b; return nil }

func (nullableProps) JSONSchema() bites.JSONSchema {
	null := bites.JSONSchema{Type: "string", Nullable: true}
	return bites.JSONSchema{Type: "object", Nullable: true, Properties: []bites.JSONProperty{
		{Name: "a", Schema: null},
		{Name: "l", Schema: bites.JSONSchema{Type: "array", Items: &null}},
	}}
}

func (wordsA) Descriptions() map[string]string { return map[string]string{"Title": "of A"} }
func (wordsB) Descriptions() map[string]string { return map[string]string{"Title": "of B"} }

// component follows a $ref to the component it names.
func component(doc map[string]any, s any) map[string]any {
	m, _ := s.(map[string]any)
	if ref, ok := m["$ref"].(string); ok {
		m, _ = dig(doc, "components", "schemas", strings.TrimPrefix(ref, "#/components/schemas/")).(map[string]any)
	}
	return m
}

func documented(t *testing.T, register func(*bites.App)) map[string]any {
	t.Helper()
	return docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		register(app)
	})
}

func TestATypeErrorStatusCannotWriteIsRefusedOnEveryRouteThatNamesIt(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	for _, path := range []string{"/a", "/b"} {
		app.Public().Get(path, docEcho[struct{}, bites.NoContent], bites.ErrorStatus[badMembers](409))
	}
	err := app.Check()
	if err == nil || strings.Count(err.Error(), "ErrorStatus[badMembers](409): the type cannot be written as JSON") != 2 {
		t.Fatalf("both routes are refused: %v", err)
	}
}

func TestAFormIsDescribedByItsFormNamesDefaultsAndFileNotes(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		app.Public().Post("/f", docEcho[struct{ Form formUpload }, bites.NoContent])
	})
	entry := dig(doc, "paths", "/f", "post", "requestBody", "content", "multipart/form-data").(map[string]any)
	schema := component(doc, entry["schema"])
	props := schema["properties"].(map[string]any)
	for name := range entry["encoding"].(map[string]any) {
		if props[name] == nil {
			t.Errorf("encoding names %s, which is no property: %s", name, jsonOf(props))
		}
	}
	if got := jsonOf(schema["required"]); got != `["scan_file","username","avatar_file","extra"]` {
		t.Errorf("required: %s", got)
	}
	if got := jsonOf(dig(props, "limit", "default")); got != `10` {
		t.Errorf("default: %s", got)
	}
	if got := jsonOf(dig(props, "ids", "examples")); got != `[[1,2]]` {
		t.Errorf("a list's example: %s", got)
	}
	if got := jsonOf(dig(props, "scan_file", "description")); got != `"At most 1024 bytes."` {
		t.Errorf("an embedded file states its size: %s", got)
	}
}

func TestAFileNoteFollowsTheInputsWordsForAnAnonymousForm(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		app.Public().Post("/f", docEcho[dottedFormIn, bites.NoContent])
	})
	entry := dig(doc, "paths", "/f", "post", "requestBody", "content", "multipart/form-data", "schema")
	if got := jsonOf(dig(component(doc, entry), "properties", "scan", "description")); got != `"The scan. At most 1024 bytes."` {
		t.Errorf("%s", got)
	}
}

type dottedFormIn struct {
	Form struct {
		Scan bites.FormFile `form:"scan" validate:"maxsize=1KiB"`
	}
}

func (dottedFormIn) Descriptions() map[string]string {
	return map[string]string{"Form.Scan": "The scan."}
}

func TestAListExampleIsItsElementsSeparatedByCommasAndEveryExampleHasTheJSONTypeOfItsSchema(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		app.Public().Get("/x", docEcho[textExamples, bites.NoContent])
	})
	got := map[string]string{}
	for _, p := range dig(doc, "paths", "/x", "get", "parameters").([]any) {
		got[p.(map[string]any)["name"].(string)] = jsonOf(dig(p, "schema", "examples"))
	}
	for name, want := range map[string]string{"tags": `[[1,2]]`, "X-Trace": `[[3]]`, "flag": `[true]`, "num": `[0.5]`, "count": `[5]`, "level": `["7"]`} {
		if got[name] != want {
			t.Errorf("%s: %s, want %s", name, got[name], want)
		}
	}
}

func TestAnExampleOfAValueTheServerOnlyWritesNeedsNoDecoder(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		app.Public().Get("/x", docEcho[struct{}, respOnly])
	})
	props := dig(doc, "components", "schemas", "respOnly", "properties")
	for name, want := range map[string]string{"name": `["ada"]`, "age": `[3]`, "any": `[{"a":1}]`, "stamp": `["abc"]`} {
		if got := jsonOf(dig(props, name, "examples")); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

func TestARuleWithNoLowerBoundKeepsTheTypesAndANestedDeclaredNullStaysInARequest(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		app.Public().Post("/x", docEcho[struct{ Body boundsBody }, bites.NoContent])
	})
	s := component(doc, dig(doc, "paths", "/x", "post", "requestBody", "content", "application/json", "schema"))
	if got := jsonOf(dig(s, "properties", "small", "minimum")); got != `-128` {
		t.Errorf("int8 minimum: %s", got)
	}
	n := dig(s, "properties", "nested")
	if got := jsonOf(dig(n, "type")); got != `"object"` {
		t.Errorf("a request's value is never null: %s", got)
	}
	if got := jsonOf(dig(n, "properties", "a", "type")); got != `["string","null"]` {
		t.Errorf("a member may be: %s", got)
	}
	if got := jsonOf(dig(n, "properties", "l", "items", "type")); got != `["string","null"]` {
		t.Errorf("an element may be: %s", got)
	}
}

func TestAQueryMapWithNoMaximumStatesNone(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		app.Public().Get("/x", docEcho[mapQuery, bites.NoContent])
	})
	s := dig(doc, "paths", "/x", "get", "parameters").([]any)[0]
	if got := jsonOf(dig(s, "schema", "maxProperties")); got != `null` {
		t.Errorf("maxProperties: %s", got)
	}
}

func TestParametersThatDifferOnlyInCaseAreTwoUnlessTheyAreHeaders(t *testing.T) {
	type session struct{ ID string }
	doc := documented(t, func(app *bites.App) {
		app.Provide(func(_ context.Context, _ struct {
			SID bites.Opt[string] `cookie:"SID"`
		}) (session, error) {
			return session{}, nil
		})
		app.Public().Get("/orgs/{id}/items/{ID}", docEcho[struct {
			Org     string            `path:"id"`
			Item    string            `path:"ID"`
			Sid     bites.Opt[string] `cookie:"sid"`
			Session session
		}, bites.NoContent])
	})
	var names []string
	for _, p := range dig(doc, "paths", "/orgs/{id}/items/{ID}", "get", "parameters").([]any) {
		names = append(names, p.(map[string]any)["name"].(string))
	}
	if got := strings.Join(names, " "); got != "id ID sid SID" {
		t.Errorf("parameters: %s", got)
	}
}

func TestAHandlerThatReturnsAPointerIsNotDocumentedAsNullable(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		app.Public().Get("/x", docEcho[struct{}, *docAdmin])
	})
	s := dig(doc, "paths", "/x", "get", "responses", "200", "content", "application/json", "schema")
	if got := jsonOf(s); got != `{"$ref":"#/components/schemas/docAdmin"}` {
		t.Errorf("%s", got)
	}
}

func TestTwoEmbeddedStructsWithOneFieldNameEachDescribeTheirOwn(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		app.Public().Get("/x", docEcho[struct{}, wordsBoth])
	})
	props := dig(doc, "components", "schemas", "wordsBoth", "properties")
	if a, b := jsonOf(dig(props, "title", "description")), jsonOf(dig(props, "other", "description")); a != `"of A"` || b != `"of B"` {
		t.Errorf("%s %s", a, b)
	}
}

func TestABytesBodyCanBeA413AndARedirectAlwaysHasALocation(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		app.Public().Post("/b", docEcho[struct{ Body []byte }, bites.SeeOther])
	})
	rs := dig(doc, "paths", "/b", "post", "responses")
	if dig(rs, "413") == nil || dig(rs, "415") != nil {
		t.Errorf("%s", jsonOf(rs))
	}
	if dig(rs, "303", "headers", "Location", "required") != true {
		t.Errorf("%s", jsonOf(rs))
	}
}

func TestAConcurrencyLimitOfTheAppAndAnErrorStatusOf503AreRefused(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Public().Get("/x", docEcho[struct{}, bites.NoContent], bites.ErrorStatus[staleBlocks](503))
	app.Use(limit.NewConcurrency(limit.ConcurrencyOptions{Name: "app", Limit: 1}))
	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "ErrorStatus[staleBlocks](503): a limit.Concurrency") {
		t.Fatalf("%v", err)
	}
}

type commentedBodyIn struct {
	ID   string `path:"id"`
	Who  docAdmin
	Body struct{ N int }
}

func (commentedBodyIn) Descriptions() map[string]string {
	return map[string]string{"Body": "The new count.", "Who": "The signed-in user."}
}

func TestTheCommentOfABodyFieldDescribesTheRequestBodyAndThatOfAProvidedFieldStatesNothing(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Provide(func(context.Context, struct{}) (docAdmin, error) { return docAdmin{}, nil })
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Public().Post("/x/{id}", docEcho[commentedBodyIn, bites.NoContent])
	doc := bitetest.New(t, app).Get("/openapi.json").Expect(200).Body
	if !strings.Contains(string(doc), "The new count.") || strings.Contains(string(doc), "The signed-in user.") {
		t.Fatalf("%s", doc)
	}
}

type emptyBodyWords struct {
	Body struct{}
}

func (emptyBodyWords) Descriptions() map[string]string { return map[string]string{"Body.Nope": "x"} }

func TestAStaleKeyOnAnEmptyAnonymousBodyIsRefused(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Post("/x", docEcho[emptyBodyWords, bites.NoContent])
	if err := app.Check(); err == nil || !strings.Contains(err.Error(), "names Body.Nope") {
		t.Fatalf("%v", err)
	}
}

type xmlAnonWords struct {
	Body struct {
		XMLName xml.Name `xml:"Order"`
		Qty     int      `xml:"Qty"`
	}
}

func (xmlAnonWords) Descriptions() map[string]string {
	return map[string]string{"Body.Qty": "How many."}
}

func TestTheInputsWordsDescribeAnAnonymousXMLBody(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		app.Public().Post("/x", docEcho[xmlAnonWords, bites.NoContent])
	})
	got := dig(doc, "paths", "/x", "post", "requestBody", "content", "application/xml", "schema", "properties", "Qty", "description")
	if got != "How many." {
		t.Errorf("%v", got)
	}
}

type (
	routerDefaultConflictA struct{ Reason string }
	routerDefaultConflictB struct{ Field string }
)

func TestRouterDefaultsApplyToChildRoutesAndAllowOverrides(t *testing.T) {
	doc := documented(t, func(app *bites.App) {
		v1 := app.Public().Group("/v1")
		// Route added BEFORE Defaults still inherits Router defaults.
		v1.Get("/early", docEcho[struct{}, bites.NoContent])
		v1.Defaults(
			bites.ErrorStatuses(401, 403, 429),
			bites.ErrorStatus[routerDefaultConflictA](409),
			bites.Tag("v1"),
			bites.Timeout(2*time.Second),
		)
		sub := v1.Group("/admin")
		sub.Defaults(bites.Tag("admin"))
		sub.Get("/items", docEcho[struct{}, bites.NoContent], bites.ErrorStatuses(404))
		sub.Post("/override", docEcho[struct{}, bites.NoContent],
			bites.ErrorStatus[routerDefaultConflictB](409),
			bites.Timeout(5*time.Second),
		)
		sub.Get("/internal", docEcho[struct{}, bites.NoContent], bites.Undocumented())
	})
	for _, p := range []string{"/v1/early", "/v1/admin/items"} {
		resps := dig(doc, "paths", p, "get", "responses")
		for _, code := range []string{"401", "403", "409", "429"} {
			if dig(resps, code) == nil {
				t.Errorf("%s: missing response %s from Router.Defaults", p, code)
			}
		}
	}
	if dig(doc, "paths", "/v1/admin/items", "get", "responses", "404") == nil {
		t.Errorf("/v1/admin/items: missing route-level 404")
	}
	if got := jsonOf(dig(doc, "paths", "/v1/admin/items", "get", "tags")); got != `["v1","admin"]` {
		t.Errorf("/v1/admin/items tags = %s, want [\"v1\",\"admin\"]", got)
	}
	if got := jsonOf(dig(doc, "paths", "/v1/admin/override", "post", "responses", "409")); !strings.Contains(got, "routerDefaultConflictB") {
		t.Errorf("/v1/admin/override: inner ErrorStatus did not replace outer Router default: %s", got)
	}
	if dig(doc, "paths", "/v1/admin/internal") != nil {
		t.Errorf("/v1/admin/internal: Undocumented route should not appear in OpenAPI")
	}
}

func TestRouterDefaultsRefusesInvalidAndPerRouteOptions(t *testing.T) {
	cases := []struct {
		name string
		fn   func(a *bites.App)
		want string
	}{
		{"empty call", func(a *bites.App) { a.Public().Defaults() }, "Defaults is given no option"},
		{"nil option", func(a *bites.App) { a.Public().Defaults(nil) }, "an option is nil"},
		{"Summary", func(a *bites.App) { a.Public().Defaults(bites.Summary("x")) }, "Summary describes one route, not a Router"},
		{"Description", func(a *bites.App) { a.Public().Defaults(bites.Description("x")) }, "Description describes one route, not a Router"},
		{"OperationID", func(a *bites.App) { a.Public().Defaults(bites.OperationID("getX")) }, "OperationID must be unique per route"},
		{"Returns", func(a *bites.App) { a.Public().Defaults(bites.Returns[bites.NoContent]()) }, "states one route's response type, so it cannot be a Router default"},
		{"duplicate Timeout in same Defaults", func(a *bites.App) { a.Public().Defaults(bites.Timeout(time.Second), bites.Timeout(2*time.Second)) }, "Timeout is given twice"},
		{"called after Check", func(a *bites.App) {
			r := a.Public()
			_ = a.Check()
			r.Defaults(bites.Tag("late"))
		}, "Defaults is called after Check"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				v := recover()
				if v == nil {
					t.Fatalf("expected panic containing %q", tc.want)
				}
				if got := fmt.Sprint(v); !strings.Contains(got, tc.want) {
					t.Fatalf("panic = %q, want substring %q", got, tc.want)
				}
			}()
			tc.fn(bites.New(bites.Options{Clock: bitetest.NewClock()}))
		})
	}
}

type oauthTokenErr struct {
	Error    string `validate:"oneof=authorization_pending slow_down expired_token"`
	Interval int    `validate:"min=1"`
}

func TestErrorStatus400OnARouteWithInputAllowsBothValidation400AndTyped400(t *testing.T) {
	type tokenReq struct {
		Body struct {
			GrantType  string `validate:"min=1"`
			DeviceCode string `validate:"min=1"`
		}
	}
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "OAuth", Version: "1"})
		app.Public().Post("/oauth/token", func(ctx context.Context, in tokenReq) (bites.NoContent, error) {
			switch in.Body.DeviceCode {
			case "pending":
				return bites.NoContent{}, bites.BadRequest("authorization pending").WithMembers(oauthTokenErr{
					Error:    "authorization_pending",
					Interval: 5,
				})
			case "plain":
				return bites.NoContent{}, bites.BadRequest("bad request")
			default:
				return bites.NoContent{}, nil
			}
		}, bites.ErrorStatus[oauthTokenErr](400))
		app.Public().Get("/oauth/no-input", func(ctx context.Context, _ Empty) (bites.NoContent, error) {
			return bites.NoContent{}, bites.BadRequest("expired").WithMembers(oauthTokenErr{
				Error:    "expired_token",
				Interval: 1,
			})
		}, bites.AcceptUnknownQueryKeys(), bites.ErrorStatus[oauthTokenErr](400))
	})

	// 1. Check generated OpenAPI schemas for both routes.
	doc := map[string]any{}
	if err := json.Unmarshal(srv.Get("/openapi.json").Expect(200).Body, &doc); err != nil {
		t.Fatal(err)
	}
	r400 := dig(doc, "paths", "/oauth/token", "post", "responses", "400")
	alts, ok := dig(r400, "content", "application/problem+json", "schema", "anyOf").([]any)
	if !ok || len(alts) != 2 {
		t.Fatalf("400 on route with input should use anyOf with 2 branches: %s", jsonOf(r400))
	}
	if dig(alts[0], "additionalProperties") != false || dig(alts[0], "properties", "errors") == nil {
		t.Fatalf("first branch must be the closed validation 400 schema: %s", jsonOf(alts[0]))
	}
	all, ok := dig(alts[1], "allOf").([]any)
	if !ok || len(all) != 2 || dig(all[1], "$ref") != "#/components/schemas/oauthTokenErr" {
		t.Fatalf("second branch must be allOf [problem, oauthTokenErr]: %s", jsonOf(alts[1]))
	}
	noIn400 := dig(doc, "paths", "/oauth/no-input", "get", "responses", "400")
	if dig(noIn400, "content", "application/problem+json", "schema", "allOf") == nil {
		t.Fatalf("400 on route without input should use allOf directly: %s", jsonOf(noIn400))
	}

	// 2. End-to-end contract validation via bitetest for validation 400, typed 400, plain 400, and no-input typed 400.
	srv.Post("/oauth/token", map[string]any{"grant_type": "urn:ietf:params:oauth:grant-type:device_code"}).
		Expect(400).ExpectInvalid("body.device_code")

	r := srv.Post("/oauth/token", map[string]any{
		"grant_type":  "urn:ietf:params:oauth:grant-type:device_code",
		"device_code": "pending",
	}).Expect(400)
	wantProblem(t, r, 400, `{"title":"Bad Request","status":400,"detail":"authorization pending","error":"authorization_pending","interval":5,"errors":[]}`)

	rPlain := srv.Post("/oauth/token", map[string]any{
		"grant_type":  "urn:ietf:params:oauth:grant-type:device_code",
		"device_code": "plain",
	}).Expect(400)
	wantProblem(t, rPlain, 400, `{"title":"Bad Request","status":400,"detail":"bad request","errors":[]}`)

	rNoIn := srv.Get("/oauth/no-input").Expect(400)
	wantProblem(t, rNoIn, 400, `{"title":"Bad Request","status":400,"detail":"expired","error":"expired_token","interval":1,"errors":[]}`)

	if strings.Contains(lb.String(), "does not state") {
		t.Fatalf("typed 400 must not warn about undeclared members:\n%s", lb.String())
	}
}

type flexNumber struct{ raw []byte }

func (f flexNumber) MarshalJSON() ([]byte, error)  { return f.raw, nil }
func (f *flexNumber) UnmarshalJSON(b []byte) error { f.raw = append(f.raw[:0], b...); return nil }
func (flexNumber) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{Types: []string{"number", "string"}}
}

type flexTime struct{ raw []byte }

func (f flexTime) MarshalJSON() ([]byte, error)  { return f.raw, nil }
func (f *flexTime) UnmarshalJSON(b []byte) error { f.raw = append(f.raw[:0], b...); return nil }

func TestCustomJSONSchemaTypesAndOneOfEmitOpenAPI31Schemas(t *testing.T) {
	type payload struct {
		Amount   flexNumber
		OptAmt   bites.Null[flexNumber]
		When     flexTime
		Nullable flexTime
	}
	app := bites.New(bites.Options{
		Clock: bitetest.NewClock(),
		Types: []bites.TypeInfo{
			bites.JSONSchemaOf[flexTime](bites.JSONSchema{
				OneOf: []bites.JSONSchema{
					{Type: "string", Format: "date-time"},
					{Type: "integer"},
				},
			}),
		},
	})
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
	app.Public().Post("/flex", func(context.Context, struct{ Body payload }) (payload, error) {
		return payload{}, nil
	})
	raw, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	reqProps := dig(doc, "components", "schemas", "payload.Request", "properties")
	if got := jsonOf(dig(reqProps, "amount")); got != `{"type":["number","string"]}` {
		t.Fatalf("amount request schema = %s", got)
	}
	if got := jsonOf(dig(reqProps, "opt_amt")); got != `{"type":["number","string","null"]}` {
		t.Fatalf("opt_amt request schema = %s", got)
	}
	if got := jsonOf(dig(reqProps, "when")); got != `{"oneOf":[{"format":"date-time","type":"string"},{"type":"integer"}]}` {
		t.Fatalf("when request schema = %s", got)
	}
	// Cycle through OneOf is caught by JSONSchema.Check.
	cyc := bites.JSONSchema{OneOf: make([]bites.JSONSchema, 2)}
	cyc.OneOf[0] = bites.JSONSchema{Type: "string"}
	cyc.OneOf[1] = cyc
	if err := cyc.Check(); err == nil || !strings.Contains(err.Error(), "holds itself") {
		t.Fatalf("cycle in OneOf should be refused, got %v", err)
	}
}

type uiTheme string

const (
	uiThemeLight  uiTheme = "light"
	uiThemeDark   uiTheme = "dark"
	uiThemeSystem uiTheme = "system"
)

func (u *uiTheme) UnmarshalText(b []byte) error {
	switch uiTheme(b) {
	case uiThemeLight, uiThemeDark, uiThemeSystem:
		*u = uiTheme(b)
		return nil
	}
	return errors.New("must be light, dark or system")
}

func (uiTheme) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{Type: "string", Enum: []any{uiThemeLight, uiThemeDark, uiThemeSystem}}
}

type wirePriority int

func (p wirePriority) MarshalJSON() ([]byte, error) { return []byte(strconv.Itoa(int(p))), nil }
func (p *wirePriority) UnmarshalJSON(b []byte) error {
	n, err := strconv.Atoi(string(b))
	if err != nil {
		return err
	}
	*p = wirePriority(n)
	return nil
}

func TestNamedTypeWithUnmarshalTextAndJSONSchemaEnumEmitsOneSharedComponent(t *testing.T) {
	type prefsReq struct {
		Theme    uiTheme
		Fallback bites.Opt[uiTheme]
		Override bites.Null[uiTheme]
		Choices  []uiTheme
	}
	type prefsOut struct {
		Theme    uiTheme
		Override bites.Null[uiTheme]
		Priority wirePriority
	}
	app := bites.New(bites.Options{
		Clock: bitetest.NewClock(),
		Types: []bites.TypeInfo{
			bites.JSONSchemaOf[wirePriority](bites.JSONSchema{
				Type: "integer",
				Enum: []any{wirePriority(1), wirePriority(2), wirePriority(3)},
			}),
		},
	})
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
	app.Public().Post("/prefs", func(_ context.Context, in struct {
		Filter uiTheme `query:"filter" default:"light" example:"dark"`
		Body   prefsReq
	}) (prefsOut, error) {
		return prefsOut{Theme: in.Body.Theme, Override: in.Body.Override, Priority: 2}, nil
	})
	raw, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	// One shared component for uiTheme (even without MarshalText) and one for wirePriority.
	if got := jsonOf(dig(doc, "components", "schemas", "uiTheme")); got != `{"enum":["light","dark","system"],"type":"string"}` {
		t.Fatalf("uiTheme component = %s", got)
	}
	if dig(doc, "components", "schemas", "uiTheme.Request") != nil || dig(doc, "components", "schemas", "uiTheme.Response") != nil {
		t.Fatalf("uiTheme should be one shared component, not split by mode: %v", dig(doc, "components", "schemas"))
	}
	if got := jsonOf(dig(doc, "components", "schemas", "wirePriority")); got != `{"enum":[1,2,3],"type":"integer"}` {
		t.Fatalf("wirePriority component = %s", got)
	}
	// Query parameter, request body properties and response body properties all $ref the shared component.
	params, _ := dig(doc, "paths", "/prefs", "post", "parameters").([]any)
	if len(params) != 1 {
		t.Fatalf("expected 1 param, got %v", params)
	}
	if got := jsonOf(dig(params[0], "schema")); got != `{"$ref":"#/components/schemas/uiTheme","default":"light","examples":["dark"]}` {
		t.Fatalf("query param schema = %s", got)
	}
	reqProps := dig(doc, "components", "schemas", "prefsReq", "properties")
	if got := jsonOf(dig(reqProps, "theme")); got != `{"$ref":"#/components/schemas/uiTheme"}` {
		t.Fatalf("req theme = %s", got)
	}
	if got := jsonOf(dig(reqProps, "override")); got != `{"anyOf":[{"$ref":"#/components/schemas/uiTheme"},{"type":"null"}]}` {
		t.Fatalf("req override = %s", got)
	}
	if got := jsonOf(dig(reqProps, "choices")); got != `{"items":{"$ref":"#/components/schemas/uiTheme"},"type":"array"}` {
		t.Fatalf("req choices = %s", got)
	}
	resProps := dig(doc, "components", "schemas", "prefsOut", "properties")
	if got := jsonOf(dig(resProps, "theme")); got != `{"$ref":"#/components/schemas/uiTheme"}` {
		t.Fatalf("res theme = %s", got)
	}
	if got := jsonOf(dig(resProps, "priority")); got != `{"$ref":"#/components/schemas/wirePriority"}` {
		t.Fatalf("res priority = %s", got)
	}
	// Runtime decoding and bitetest contract validation agree with the schema.
	c := bitetest.New(t, app)
	c.Post("/prefs?filter=dark", map[string]any{"theme": "light", "override": nil, "choices": []string{"system"}}).Expect(200)
	bad := c.Post("/prefs?filter=neon", map[string]any{"theme": "light", "override": nil, "choices": []string{}})
	if bad.Status != 400 || !strings.Contains(bad.Text(), "query.filter") {
		t.Fatalf("invalid query enum: %d %s", bad.Status, bad.Text())
	}
	badBody := c.Post("/prefs", map[string]any{"theme": "neon", "override": nil, "choices": []string{}})
	if badBody.Status != 400 || !strings.Contains(badBody.Text(), "body.theme") {
		t.Fatalf("invalid body enum: %d %s", badBody.Status, badBody.Text())
	}
}

func TestJSONSchemaOfEnumCacheDistinguishesDifferentEnumLists(t *testing.T) {
	type out struct{ P wirePriority }
	build := func(vals ...any) string {
		app := bites.New(bites.Options{
			Clock: bitetest.NewClock(),
			Types: []bites.TypeInfo{
				bites.JSONSchemaOf[wirePriority](bites.JSONSchema{Type: "integer", Enum: vals}),
			},
		})
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
		app.Public().Get("/p", func(context.Context, struct{}) (out, error) { return out{P: 1}, nil })
		raw, err := app.OpenAPIDocument()
		if err != nil {
			t.Fatal(err)
		}
		doc := map[string]any{}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		return jsonOf(dig(doc, "components", "schemas", "wirePriority"))
	}
	if got := build(1, 2); got != `{"enum":[1,2],"type":"integer"}` {
		t.Fatalf("first app = %s", got)
	}
	if got := build(1, 2, 3); got != `{"enum":[1,2,3],"type":"integer"}` {
		t.Fatalf("second app = %s", got)
	}
}

// Two sets of one shape, because the component cache is the process's and each order of building
// needs types no other test has put in it.
type (
	cacheLeaf1  struct{ V int }
	cacheNode1  struct{ Y cacheLeaf1 }
	cacheNoted1 struct {
		Body struct {
			Foo   string
			Inner cacheLeaf1
		}
	}
	cacheLeaf2  struct{ V int }
	cacheNode2  struct{ Y cacheLeaf2 }
	cacheNoted2 struct {
		Body struct {
			Foo   string
			Inner cacheLeaf2
		}
	}
)

// Descriptions of an anonymous Body, as bites-doc writes them: nothing built under them is cached.
func (cacheNoted1) Descriptions() map[string]string { return map[string]string{"Body.Foo": "doc"} }
func (cacheNoted2) Descriptions() map[string]string { return map[string]string{"Body.Foo": "doc"} }

func TestTwoAppsInOneProcessBuiltInEitherOrderEachGiveADocumentWhoseEveryRefNamesAComponent(t *testing.T) {
	document := func(t *testing.T, routes ...func(*bites.Router)) {
		t.Helper()
		app := bites.New(bites.Options{Logger: quiet()})
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "x", Version: "1"})
		for _, add := range routes {
			add(app.Public())
		}
		b, err := app.OpenAPIDocument()
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		comps, _ := doc["components"].(map[string]any)["schemas"].(map[string]any)
		var walk func(any)
		walk = func(v any) {
			switch v := v.(type) {
			case map[string]any:
				if ref, ok := v["$ref"].(string); ok {
					if name, schema := strings.CutPrefix(ref, "#/components/schemas/"); schema && comps[name] == nil {
						t.Errorf("$ref %q names no component of %v", ref, reflect.ValueOf(comps).MapKeys())
					}
				}
				for _, e := range v {
					walk(e)
				}
			case []any:
				for _, e := range v {
					walk(e)
				}
			}
		}
		walk(doc)
	}
	noted1 := func(r *bites.Router) { r.Post("/one", noContent[cacheNoted1]) }
	node1 := func(r *bites.Router) { r.Post("/two", noContent[struct{ Body cacheNode1 }]) }
	noted2 := func(r *bites.Router) { r.Post("/one", noContent[cacheNoted2]) }
	node2 := func(r *bites.Router) { r.Post("/two", noContent[struct{ Body cacheNode2 }]) }
	t.Run("the app with both routes first", func(t *testing.T) {
		document(t, noted1, node1)
		document(t, node1)
	})
	t.Run("the app with one route first", func(t *testing.T) {
		document(t, node2)
		document(t, noted2, node2)
	})
}

func noContent[In any](context.Context, In) (bites.NoContent, error) { return bites.NoContent{}, nil }

// defaultsOfNoUse are the options a route with no Input, outside the API document, cannot use.
// Router.Defaults takes each of them.
func defaultsOfNoUse() map[string]bites.RouteOption {
	return map[string]bites.RouteOption{
		"Tag":                    bites.Tag("x"),
		"Deprecated":             bites.Deprecated(),
		"Undocumented":           bites.Undocumented(),
		"ErrorStatuses":          bites.ErrorStatuses(404),
		"ErrorStatus":            bites.ErrorStatus[routerDefaultConflictA](409),
		"MediaType":              bites.MediaType("text/csv"),
		"SendsHeader":            bites.SendsHeader[string]("X-A", "a"),
		"MaxBody":                bites.MaxBody(10),
		"BodyTimeout":            bites.BodyTimeout(time.Second),
		"MaxParts":               bites.MaxParts(1),
		"MaxInFlight":            bites.MaxInFlight(1),
		"Decompress":             bites.Decompress(bites.GzipDecoder()),
		"AcceptUnknownMembers":   bites.AcceptUnknownMembers(),
		"RejectUnknownQueryKeys": bites.RejectUnknownQueryKeys(),
		"AcceptUnknownQueryKeys": bites.AcceptUnknownQueryKeys(),
		"Timeout":                bites.Timeout(time.Second),
		"MaxMessage":             bites.MaxMessage(100),
		"AllowOrigins":           bites.AllowOrigins("https://a.example"),
		"AllowAnyOrigin":         bites.AllowAnyOrigin(),
	}
}

func TestARouterDefaultABuiltInRouteCannotUseIsSkippedThereAndRefusedOnTheRouteItself(t *testing.T) {
	info := bites.Info{Title: "t", Version: "1"}
	builtins := map[string]func(*bites.Router, ...bites.RouteOption){
		"OpenAPI /openapi.json": func(r *bites.Router, o ...bites.RouteOption) { r.OpenAPI("/openapi.json", info, o...) },
		"ServeMetrics /metrics": func(r *bites.Router, o ...bites.RouteOption) {
			observe.ServeMetrics(r, "/metrics", observe.NewMetrics(), o...)
		},
	}
	for label, add := range builtins {
		for name, opt := range defaultsOfNoUse() {
			t.Run(label+" "+name, func(t *testing.T) {
				inherited := bites.New(bites.Options{})
				outer := inherited.Public()
				outer.Defaults(opt)
				add(outer.Group("/g")) // from a Router above the route's own
				if err := inherited.Check(); err != nil {
					t.Errorf("inherited: %v", err)
				}

				own := bites.New(bites.Options{})
				r := own.Public()
				if name != "SendsHeader" { // a header stated by both is refused as given twice, first
					r.Defaults(opt) // the default does not excuse the option the route is given
				}
				add(r, opt)
				err := own.Check()
				if err == nil || !strings.HasPrefix(err.Error(), label+": ") || !strings.Contains(err.Error(), "is not an option of a route the app registers for itself") {
					t.Errorf("given to the route: %v", err)
				}
			})
		}
	}
}

// What a default does do to a built-in route (middleware and UseEach) still happens beside the
// options it skips, and a skipped Timeout sets no deadline there.
func TestARouterDefaultStillReachesABuiltInRouteWhereItDoesSomething(t *testing.T) {
	var mu sync.Mutex
	deadlines := map[string]bool{}
	var each []string
	app := bites.New(bites.Options{})
	r := app.Public()
	r.Defaults(
		bites.Timeout(time.Hour),
		bites.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			_, ok := ctx.Deadline()
			mu.Lock()
			deadlines[req.Path()] = ok
			mu.Unlock()
			return next.Call(ctx), nil
		})),
		bites.UseEach(func(info bites.RouteInfo) (bites.Middleware, error) {
			each = append(each, info.Pattern)
			return nil, nil
		}),
	)
	r.OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	r.Get("/typed", docEcho[struct{}, bites.NoContent])
	c := bitetest.New(t, app)
	c.Get("/openapi.json").Expect(200)
	c.Get("/typed").Expect(204)
	if want := map[string]bool{"/openapi.json": false, "/typed": true}; !reflect.DeepEqual(deadlines, want) {
		t.Errorf("a deadline on the request's context: %v, want %v", deadlines, want)
	}
	if want := []string{"/openapi.json", "/typed"}; !slices.Equal(each, want) {
		t.Errorf("UseEach reached %v, want %v", each, want)
	}
}

func TestARouterDefaultThatStatesAnswersIsSkippedOnAStaticRouteAndRefusedOnTheRouteItself(t *testing.T) {
	static := bites.Static{FS: fstest.MapFS{"a.txt": {Data: []byte("a")}}}
	for _, name := range []string{"ErrorStatuses", "ErrorStatus", "MediaType", "SendsHeader"} {
		t.Run(name, func(t *testing.T) {
			opt := defaultsOfNoUse()[name]
			inherited := bites.New(bites.Options{})
			r := inherited.Public()
			r.Defaults(opt)
			r.Static("/s", static)
			bitetest.New(t, inherited).Get("/s/a.txt").Expect(200)

			own := bites.New(bites.Options{})
			own.Public().Static("/s", static, opt)
			err := own.Check()
			if err == nil || !strings.Contains(err.Error(), "Static /s: "+name+" states answers in the API document, which leaves static files out") {
				t.Errorf("given to the route: %v", err)
			}
		})
	}
}

func TestARouterDefaultThatStatesASuccessAnswerIsSkippedOnAWebSocketRouteAndRefusedOnTheRouteItself(t *testing.T) {
	for _, name := range []string{"MediaType", "SendsHeader"} {
		t.Run(name, func(t *testing.T) {
			opt := defaultsOfNoUse()[name]
			doc := docOf(t, func(app *bites.App) {
				app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
				r := app.Public()
				r.Defaults(opt, bites.ErrorStatuses(409))
				r.WebSocket("/ws/{id}", newRoom().join)
			})
			responses := dig(doc, "paths", "/ws/{id}", "get", "responses")
			if got := jsonOf(responses); strings.Contains(got, "X-A") || strings.Contains(got, "text/csv") {
				t.Errorf("the handshake's answers hold the skipped default: %s", got)
			}
			if dig(responses, "409") == nil {
				t.Errorf("the handshake lost the ErrorStatuses default: %s", jsonOf(responses))
			}

			own := bites.New(bites.Options{})
			own.Public().WebSocket("/ws/{id}", newRoom().join, opt)
			err := own.Check()
			if err == nil || !strings.Contains(err.Error(), "WebSocket /ws/{id}: "+name+" states what a handler's answer sends") {
				t.Errorf("given to the route: %v", err)
			}
		})
	}
}

func TestTheTypesAPointerRuleRefusalSaysToDeclareKeepTheEnumOfTheAnswer(t *testing.T) {
	type row struct {
		Opt  bites.Opt[string]  `json:"opt" validate:"oneof=a b"`
		Null bites.Null[string] `json:"null" validate:"oneof=a b"`
	}
	doc := documented(t, func(app *bites.App) { app.Public().Get("/x", docEcho[struct{}, row]) })
	schema := component(doc, dig(doc, "paths", "/x", "get", "responses", "200", "content", "application/json", "schema"))
	for _, name := range []string{"opt", "null"} {
		if got := jsonOf(dig(schema, "properties", name)); !strings.Contains(got, `"a","b"`) {
			t.Errorf("%s has no enum: %s", name, got)
		}
	}
}

// errorResponsesOf is the content types of each status an operation of the document of app lists.
func errorResponsesOf(t *testing.T, app func(*bites.App), method, path string) map[string][]string {
	t.Helper()
	_, b := docBytes(t, app)
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for status, r := range dig(doc, "paths", path, method, "responses").(map[string]any) {
		if status[0] < '4' || status == "default" {
			continue
		}
		rm := r.(map[string]any)
		if ref, ok := rm["$ref"].(string); ok {
			rm = dig(doc, "components", "responses", strings.TrimPrefix(ref, "#/components/responses/")).(map[string]any)
		}
		content, _ := rm["content"].(map[string]any)
		out[status] = slices.Sorted(maps.Keys(content))
	}
	return out
}

func TestARoutersErrorBodyIsSkippedByTheRoutesThatCannotSendItAndReplacedByARoutesOwn(t *testing.T) {
	type invalid struct {
		Error string `json:"error"`
	}
	type device struct {
		Interval int `json:"interval"`
	}
	app := func(a *bites.App) {
		root := a.Public()
		root.Defaults(bites.ErrorBody[invalid](409))
		root.OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"}) // skips it too
		g := root.Group("/oauth")
		g.Get("/bytes", docEcho[struct{}, bites.Bytes])
		g.Get("/own", docEcho[struct{}, bites.Stream], bites.ErrorBody[device](409))
		g.Get("/plain", docEcho[struct{}, docEvent])
		g.Get("/hidden", docEcho[struct{}, bites.Bytes], bites.Undocumented())
		g.Get("/any", docEcho[struct{}, any], bites.Returns[docEvent](), bites.Returns[bites.Bytes]())
		g.WebSocket("/ws", wsHandler[struct{}, wsOut, wsMsg])
		g.Static("/assets", bites.Static{FS: fstest.MapFS{}})
	}
	for _, path := range []string{"/oauth/bytes", "/oauth/any"} {
		if got := errorResponsesOf(t, app, "get", path)["409"]; !slices.Equal(got, []string{"application/json"}) {
			t.Errorf("%s: a status nothing else answers holds %q", path, got)
		}
	}
	_, b := docBytes(t, app)
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	own := dig(doc, "paths", "/oauth/own", "get", "responses", "409", "content", "application/json", "schema", "$ref")
	if own != "#/components/schemas/device" {
		t.Errorf("the route's own body is %v", own)
	}
	if _, ok := errorResponsesOf(t, app, "get", "/oauth/plain")["409"]; ok {
		t.Error("a route that returns no Bytes or Stream states the body")
	}
}

func TestAnErrorBodyStandsBesideTheProblemOfItsStatusAndKeepsItsHeaders(t *testing.T) {
	for status, want := range map[string][]string{
		"400": {"application/json", "application/problem+json"},
		"401": {"application/json"},
		"429": {"application/json", "application/problem+json"},
	} {
		if got := errorResponsesOf(t, securedApp, "post", "/oauth/token")[status]; !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", status, got, want)
		}
	}
	_, b := docBytes(t, securedApp)
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if dig(doc, "paths", "/oauth/token", "post", "responses", "429", "headers", "Retry-After") == nil {
		t.Error("the rate limit's 429 lost its headers")
	}
}

// The handler writes the body of an ErrorBody with an encoder of its own, and encoding/json leaves
// out only a nil under omitempty, so the refusal of that tag in an answer does not hold for it.
func TestATypeGivenToErrorBodyKeepsAnOmitemptyPointerWhichAnAnswerMayNotHave(t *testing.T) {
	type body struct {
		Error string  `json:"error"`
		URI   *string `json:"error_uri,omitempty"`
	}
	returnsBytes := func(context.Context, struct{}) (bites.Bytes, error) { return bites.Bytes{}, nil }
	doc := documented(t, func(app *bites.App) { app.Public().Get("/x", returnsBytes, bites.ErrorBody[body](400)) })
	schema := component(doc, dig(doc, "paths", "/x", "get", "responses", "400", "content", "application/json", "schema"))
	if got := jsonOf(dig(schema, "required")); got != `["error"]` {
		t.Errorf("required: %s", got)
	}
	app := newQuietApp()
	app.Public().Get("/x", docEcho[struct{}, body])
	if err := app.Check(); err == nil || !strings.Contains(err.Error(), "URI is tagged ,omitempty on a *string") {
		t.Errorf("the same type as an answer: %v", err)
	}
}
