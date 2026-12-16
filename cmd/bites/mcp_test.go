package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// exitErr is a command that exited with a status, as a runner reports it.
type exitErr int

func (e exitErr) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitErr) ExitCode() int { return int(e) }

type fakeResult struct {
	out, errOut string
	err         error
}

// fakeRunner answers by command line and records the lines it was asked.
type fakeRunner struct {
	answers map[string]fakeResult
	asked   []string
}

func (f *fakeRunner) Run(_ context.Context, dir, name string, args ...string) (string, string, error) {
	line := name + " " + strings.Join(args, " ")
	f.asked = append(f.asked, line)
	r, ok := f.answers[line]
	if !ok {
		return "", "", fmt.Errorf("the fake has no answer for %q", line)
	}
	return r.out, r.errOut, r.err
}

const fakeOpenAPI = `{
 "openapi": "3.1.0",
 "security": [{"session": []}],
 "paths": {
  "/notes": {
   "get": {"operationId": "listNotes", "summary": "List notes", "security": [{"session": []}]},
   "post": {"operationId": "createNote", "summary": "Create a note",
     "requestBody": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/NoteBody"}}}},
     "responses": {"201": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Note"}}}}}}
  },
  "/openapi.json": {"get": {"operationId": "openapi", "summary": "The API document", "security": []}}
 },
 "components": {"schemas": {
   "NoteBody": {"type": "object", "properties": {"title": {"type": "string"}}},
   "Note": {"type": "object", "properties": {"id": {"type": "string"}, "body": {"$ref": "#/components/schemas/NoteBody"}}},
   "Unused": {"type": "object"}}}
}`

const fakeSchema = `{"tables":[{"name":"notes","columns":[{"name":"id","type":"uuid"}]},{"name":"users","columns":[]}]}`

// newTestServer is a server over the fake and this repository as the bites module.
func newTestServer(t *testing.T) (*mcpServer, *fakeRunner) {
	t.Helper()
	listJSON, _ := json.Marshal(map[string]string{"Path": core, "Version": "v0.0.0", "Dir": repoRoot(t)})
	f := &fakeRunner{answers: map[string]fakeResult{
		"go run . openapi":         {out: fakeOpenAPI},
		"go run . schema":          {out: fakeSchema},
		"go run . check":           {out: "ready\n"},
		"go list -m -json " + core: {out: string(listJSON)},
	}}
	return &mcpServer{dir: t.TempDir(), run: f, log: &bytes.Buffer{}}, f
}

// rpc sends the lines through the server and returns each answer decoded.
func rpc(t *testing.T, s *mcpServer, lines ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := s.serve(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var res []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("stdout holds a line that is not JSON: %q", l)
		}
		res = append(res, m)
	}
	return res
}

// callTool answers the text of a tool call and whether it is an error result.
func callTool(t *testing.T, s *mcpServer, name, args string) (string, bool) {
	t.Helper()
	res := rpc(t, s, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args))
	if len(res) != 1 || res[0]["error"] != nil {
		t.Fatalf("answers: %v", res)
	}
	r := res[0]["result"].(map[string]any)
	text := r["content"].([]any)[0].(map[string]any)["text"].(string)
	isErr, _ := r["isError"].(bool)
	return text, isErr
}

func TestTheServerAnswersTheInitializeHandshakeAndIgnoresTheNotification(t *testing.T) {
	s, _ := newTestServer(t)
	res := rpc(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if len(res) != 2 {
		t.Fatalf("a notification is answered with nothing, so two answers are expected: %v", res)
	}
	r := res[0]["result"].(map[string]any)
	if r["protocolVersion"] != "2025-06-18" || r["serverInfo"].(map[string]any)["name"] != "bites" {
		t.Fatalf("initialize: %v", r)
	}
	if _, ok := r["capabilities"].(map[string]any)["tools"]; !ok {
		t.Fatalf("capabilities: %v", r["capabilities"])
	}
	if res[1]["id"].(float64) != 2 || res[1]["result"] == nil {
		t.Fatalf("ping: %v", res[1])
	}
}

func TestEveryToolIsListedWithAnInputSchemaThatIsAJSONSchemaObject(t *testing.T) {
	s, _ := newTestServer(t)
	res := rpc(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := res[0]["result"].(map[string]any)["tools"].([]any)
	var names []string
	for _, x := range tools {
		tl := x.(map[string]any)
		names = append(names, tl["name"].(string))
		if d, _ := tl["description"].(string); !strings.Contains(d, "Use ") {
			t.Errorf("%v: the description says when to use the tool: %q", tl["name"], d)
		}
		sch := tl["inputSchema"].(map[string]any)
		props, _ := sch["properties"].(map[string]any)
		if sch["type"] != "object" || props == nil {
			t.Errorf("%v: input schema is not an object with properties: %v", tl["name"], sch)
		}
		if req, ok := sch["required"].([]any); ok {
			for _, r := range req {
				if _, ok := props[r.(string)]; !ok {
					t.Errorf("%v: required %v is not a property", tl["name"], r)
				}
			}
		}
		for p, v := range props {
			if v.(map[string]any)["type"] == nil || v.(map[string]any)["description"] == nil {
				t.Errorf("%v.%s has no type or description", tl["name"], p)
			}
		}
	}
	if got, want := strings.Join(names, ","), "routes,route,schema,sql_describe,check,vet,docs_search,docs_read"; got != want {
		t.Fatalf("tools %s, want %s", got, want)
	}
}

func TestRoutesListsOneLinePerRouteAndFiltersByPathOrOperationID(t *testing.T) {
	s, _ := newTestServer(t)
	text, isErr := callTool(t, s, "routes", `{}`)
	if isErr || !strings.Contains(text, "3 routes") ||
		!strings.Contains(text, "GET /notes | listNotes | List notes | security: session") ||
		!strings.Contains(text, "GET /openapi.json | openapi | The API document | security: none") {
		t.Fatalf("%v: %s", isErr, text)
	}
	text, _ = callTool(t, s, "routes", `{"filter":"CREATE"}`)
	if !strings.Contains(text, "1 routes") || !strings.Contains(text, "POST /notes | createNote") || strings.Contains(text, "listNotes") {
		t.Fatalf("filter on operationId: %s", text)
	}
	text, isErr = callTool(t, s, "routes", `{"filter":"nothing"}`)
	if !isErr || !strings.Contains(text, "call routes without a filter") {
		t.Fatalf("%v: %s", isErr, text)
	}
}

func TestRouteReturnsTheOperationWithItsReferencedSchemasResolvedOneLevel(t *testing.T) {
	s, _ := newTestServer(t)
	text, isErr := callTool(t, s, "route", `{"operationId":"createNote"}`)
	if isErr {
		t.Fatal(text)
	}
	var m struct {
		Method, Path string
		Referenced   map[string]any
	}
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	if m.Method != "POST" || m.Path != "/notes" || m.Referenced["#/components/schemas/NoteBody"] == nil || m.Referenced["#/components/schemas/Note"] == nil {
		t.Fatalf("%s", text)
	}
	if m.Referenced["#/components/schemas/Unused"] != nil || len(m.Referenced) != 2 {
		t.Fatalf("only what the operation references is added, one level: %v", m.Referenced)
	}
	text, isErr = callTool(t, s, "route", `{"operationId":"nope"}`)
	if !isErr || !strings.Contains(text, "listNotes, createNote") {
		t.Fatalf("an unknown operationId names the ones that exist: %s", text)
	}
	if text, isErr = callTool(t, s, "route", `{}`); !isErr || !strings.Contains(text, "needs operationId") {
		t.Fatalf("%s", text)
	}
}

func TestSchemaReturnsTheDocumentOrOneTableAndNamesTheTablesWhenOneIsUnknown(t *testing.T) {
	s, _ := newTestServer(t)
	text, isErr := callTool(t, s, "schema", `{}`)
	if isErr || text != fakeSchema {
		t.Fatalf("%v: %s", isErr, text)
	}
	text, isErr = callTool(t, s, "schema", `{"table":"Notes"}`)
	if isErr || !strings.Contains(text, `"uuid"`) || strings.Contains(text, "users") {
		t.Fatalf("%v: %s", isErr, text)
	}
	text, isErr = callTool(t, s, "schema", `{"table":"orders"}`)
	if !isErr || !strings.Contains(text, "the tables are notes, users") {
		t.Fatalf("%v: %s", isErr, text)
	}
}

func TestSQLDescribePassesTheStatementAsOneArgumentAndWritesTheColumnsNotesAndStruct(t *testing.T) {
	s, f := newTestServer(t)
	sql := "SELECT id, title, n FROM notes WHERE id = $1"
	f.answers["go run . describe "+sql] = fakeResult{out: `{"columns":[
		{"name":"id","type":"uuid","go_type":"string","nullable":"no","table":"public.notes","column":"id"},
		{"name":"n","type":"bigint","go_type":"bites.Opt[int64]","nullable":"unknown","table":"","column":""}],
		"params":["uuid"],"struct":"type Row struct {\n\tID string\n\tN bites.Opt[int64]\n}",
		"notes":["the column \"n\" may or may not be NULL (it is an expression), so its field is a bites.Opt; make it int64 if it never is"]}`}
	text, isErr := callTool(t, s, "sql_describe", `{"sql":"`+sql+`"}`)
	if isErr {
		t.Fatal(text)
	}
	for _, want := range []string{"id  uuid  go string  null no  from public.notes.id", "n  bigint  go bites.Opt[int64]  null unknown  from an expression", "$1  uuid", "Note: the column \"n\" may or may not be NULL", "Row type (rename Row):\ntype Row struct {"} {
		if !strings.Contains(text, want) {
			t.Errorf("the answer lacks %q:\n%s", want, text)
		}
	}
	if last := f.asked[len(f.asked)-1]; last != "go run . describe "+sql {
		t.Errorf("asked %q", last)
	}
	if text, isErr := callTool(t, s, "sql_describe", `{"sql":" "}`); !isErr || !strings.Contains(text, "needs sql") {
		t.Errorf("an empty statement: %v %s", isErr, text)
	}
	f.answers["go run . describe SELECT 1"] = fakeResult{errOut: "app: unknown command \"describe\"; the commands are:\n", err: exitErr(2)}
	if text, isErr := callTool(t, s, "sql_describe", `{"sql":"SELECT 1"}`); !isErr || !strings.Contains(text, "made by an older bites new") {
		t.Errorf("an app with no describe command: %v %s", isErr, text)
	}
	f.answers["go run . describe SELECT nope FROM notes"] = fakeResult{errOut: "demo describe: pg: Describe: Postgres refuses the statement: column \"nope\" does not exist (SQLSTATE 42703)\n", err: exitErr(1)}
	text, isErr = callTool(t, s, "sql_describe", `{"sql":"SELECT nope FROM notes"}`)
	if !isErr || !strings.HasPrefix(text, `Postgres refuses the statement: column "nope" does not exist (SQLSTATE 42703)`) || strings.Contains(text, "the command failed") {
		t.Errorf("a statement Postgres refuses is its words alone: %v %s", isErr, text)
	}
	f.answers["go run . describe SELECT 3"] = fakeResult{errOut: "./app.go:3: undefined: x\n", err: exitErr(1)}
	if text, isErr := callTool(t, s, "sql_describe", `{"sql":"SELECT 3"}`); !isErr || !strings.Contains(text, "the command failed") || !strings.Contains(text, "undefined: x") {
		t.Errorf("a build failure is a failed command: %v %s", isErr, text)
	}
	f.answers["go run . describe SELECT 2"] = fakeResult{out: `{"columns":[],"params":[],"struct":"","notes":[]}`}
	if text, _ := callTool(t, s, "sql_describe", `{"sql":"SELECT 2"}`); !strings.Contains(text, "declare it with pg.NewStatement") || !strings.Contains(text, "Parameters: none") {
		t.Errorf("a statement with no rows: %s", text)
	}
}

func TestCheckReturnsReadyOrItsFindingsAndAFailureCarriesStderrAndTheCommandLine(t *testing.T) {
	s, f := newTestServer(t)
	if text, isErr := callTool(t, s, "check", `{}`); isErr || text != "ready" {
		t.Fatalf("%v: %s", isErr, text)
	}
	f.answers["go run . check"] = fakeResult{out: "APP_SESSION_KEY is not set\nno Dockerfile healthcheck\n", err: exitErr(1)}
	text, isErr := callTool(t, s, "check", `{}`)
	if isErr || !strings.Contains(text, "APP_SESSION_KEY is not set") {
		t.Fatalf("exit 1 with findings is the answer, not a failure: %v %s", isErr, text)
	}
	f.answers["go run . check"] = fakeResult{errOut: "# example.com/notes\n./app.go:12: undefined: x\n", err: exitErr(2)}
	text, isErr = callTool(t, s, "check", `{}`)
	if !isErr || !strings.Contains(text, "go run . check") || !strings.Contains(text, "undefined: x") || !strings.Contains(text, "exit status 2") {
		t.Fatalf("%v: %s", isErr, text)
	}
}

func TestAFailingOpenAPICommandIsAnErrorResultNamingTheCommandAndItsStderr(t *testing.T) {
	s, f := newTestServer(t)
	f.answers["go run . openapi"] = fakeResult{errOut: "app: APP_DATABASE_URL is required\n", err: errors.New("exit status 1")}
	text, isErr := callTool(t, s, "routes", `{}`)
	if !isErr || !strings.Contains(text, "go run . openapi") || !strings.Contains(text, "APP_DATABASE_URL is required") {
		t.Fatalf("%v: %s", isErr, text)
	}
}

func TestNothingIsCachedBetweenCalls(t *testing.T) {
	s, f := newTestServer(t)
	callTool(t, s, "routes", `{}`)
	callTool(t, s, "routes", `{}`)
	n := 0
	for _, l := range f.asked {
		if l == "go run . openapi" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("openapi ran %d times for two calls", n)
	}
}

func TestDocsSearchRanksTheSectionsOfThisRepositorysDocsAndLimitsTheirNumber(t *testing.T) {
	s, _ := newTestServer(t)
	text, isErr := callTool(t, s, "docs_search", `{"query":"Public Policy route","count":3}`)
	if isErr {
		t.Fatal(text)
	}
	hits := 0
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "docs/") || strings.HasPrefix(l, "GLOSSARY.md#") {
			hits++
			if !strings.Contains(l, "#") || strings.Count(l, "|") != 2 {
				t.Errorf("a hit is file#anchor | heading | score: %q", l)
			}
		}
	}
	if hits != 3 {
		t.Fatalf("count 3 gave %d hits:\n%s", hits, text)
	}
	text, _ = callTool(t, s, "docs_search", `{"query":"bites mcp"}`)
	if !strings.Contains(text, "docs/adr/0115-") {
		t.Fatalf("the ADR of this command is found by its name:\n%s", text)
	}
	text, isErr = callTool(t, s, "docs_search", `{"query":"zzzqqqxxx"}`)
	if !isErr || !strings.Contains(text, "nothing in the documentation") {
		t.Fatalf("%v: %s", isErr, text)
	}
}

func TestDocsReadReturnsAFileOrOneHeadingsSectionAndRefusesWhatIsNotDocumentation(t *testing.T) {
	s, _ := newTestServer(t)
	whole, isErr := callTool(t, s, "docs_read", `{"path":"docs/guide/new-application.md"}`)
	if isErr || !strings.HasPrefix(whole, "# A new application") {
		t.Fatalf("%v: %.80s", isErr, whole)
	}
	for _, h := range []string{"Asking the application: `bites mcp`", "asking-the-application-bites-mcp"} {
		sec, isErr := callTool(t, s, "docs_read", fmt.Sprintf(`{"path":"docs/guide/new-application.md","heading":%q}`, h))
		if isErr || !strings.HasPrefix(sec, "## Asking the application") || strings.Contains(sec, "## What it does not write") || len(sec) >= len(whole) {
			t.Fatalf("heading %q: %v %.120s", h, isErr, sec)
		}
	}
	text, isErr := callTool(t, s, "docs_read", `{"path":"docs/guide/new-application.md","heading":"No such"}`)
	if !isErr || !strings.Contains(text, "its headings are") {
		t.Fatalf("%v: %s", isErr, text)
	}
	for _, p := range []string{"go.mod", "../../etc/passwd", "docs/guide/missing.md", "cmd/bites/main.go"} {
		text, isErr := callTool(t, s, "docs_read", fmt.Sprintf(`{"path":%q}`, p))
		if !isErr || !strings.Contains(text, "not a documentation file") {
			t.Fatalf("%s: %v %s", p, isErr, text)
		}
	}
}

func TestTheDocsFollowAReplaceThatGoListReportsAsTheModuleDir(t *testing.T) {
	s, f := newTestServer(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs", "guide"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "guide", "x.md"), []byte("# X\n\n## Hatching\n\nan egg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	listJSON, _ := json.Marshal(map[string]string{"Dir": root})
	f.answers["go list -m -json "+core] = fakeResult{out: string(listJSON)}
	text, isErr := callTool(t, s, "docs_search", `{"query":"egg"}`)
	if isErr || !strings.Contains(text, "docs/guide/x.md#hatching") {
		t.Fatalf("%v: %s", isErr, text)
	}
	f.answers["go list -m -json "+core] = fakeResult{out: `{"Dir":""}`}
	text, isErr = callTool(t, s, "docs_search", `{"query":"egg"}`)
	if !isErr || !strings.Contains(text, "go mod download") {
		t.Fatalf("%v: %s", isErr, text)
	}
}

func TestAnUnknownToolAndWrongArgumentsAreErrorResultsThatSayWhatToDo(t *testing.T) {
	s, _ := newTestServer(t)
	text, isErr := callTool(t, s, "logs", `{}`)
	if !isErr || !strings.Contains(text, `no tool "logs"`) || !strings.Contains(text, "docs_read") {
		t.Fatalf("%v: %s", isErr, text)
	}
	text, isErr = callTool(t, s, "routes", `{"filtre":"x"}`)
	if !isErr || !strings.Contains(text, "filtre") || !strings.Contains(text, "tools/list") {
		t.Fatalf("%v: %s", isErr, text)
	}
}

func TestMalformedJSONIsAParseErrorAndAnUnknownMethodIsMethodNotFound(t *testing.T) {
	s, _ := newTestServer(t)
	res := rpc(t, s, `{not json`, `{"jsonrpc":"2.0","id":7,"method":"resources/list"}`, `{"jsonrpc":"2.0","id":8}`, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{}}`)
	code := func(i int) float64 { return res[i]["error"].(map[string]any)["code"].(float64) }
	if len(res) != 4 || code(0) != -32700 || res[0]["id"] != nil {
		t.Fatalf("parse error: %v", res)
	}
	if code(1) != -32601 || res[1]["id"].(float64) != 7 {
		t.Fatalf("method not found: %v", res[1])
	}
	if code(2) != -32600 || code(3) != -32602 {
		t.Fatalf("invalid request and params: %v", res[2:])
	}
}

func TestBitesNewWritesAnMCPJSONThatRegistersBitesMCPAndAGENTSMDSaysWhatItGives(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "notes")
	if code, _, errOut := newApp(t, "-local", repoRoot(t), "example.com/notes", dir); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &m); err != nil || m.MCPServers["bites"].Command != "bites" || strings.Join(m.MCPServers["bites"].Args, " ") != "mcp" {
		t.Fatalf("%v: %s", err, b)
	}
	agents, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if !strings.Contains(string(agents), "go run . openapi") || !strings.Contains(string(agents), "docs_search") {
		t.Fatal("AGENTS.md names the tools and the plain commands")
	}
}

func TestBitesMCPRefusesADirectoryThatIsNotAnApplicationAndWritesNothingToStdout(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"mcp", "-dir", t.TempDir()}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "no go.mod") || out.Len() != 0 {
		t.Fatalf("exit %d: %q %q", code, out.String(), errOut.String())
	}
	if code := runMCP([]string{"-bogus"}, strings.NewReader(""), &out, &errOut); code != 2 {
		t.Fatalf("exit %d", code)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n")
	if code := runMCP([]string{"-dir", dir}, in, &out, &errOut); code != 0 || strings.TrimSpace(out.String()) != `{"jsonrpc":"2.0","id":1,"result":{}}` {
		t.Fatalf("exit %d: %q", code, out.String())
	}
}

func TestTheVetToolAnswersTheFindingsOfTheApplicationsSourceAndSaysWhenThereAreNone(t *testing.T) {
	s, _ := newTestServer(t)
	s.dir = filepath.Join(repoRoot(t), "internal", "vet", "testdata", "bad")
	text, isErr := callTool(t, s, "vet", `{"packages":["."]}`)
	if isErr || !strings.Contains(text, "findings") || !strings.Contains(text, "returns.go:") || !strings.Contains(text, "content-type: ") {
		t.Fatalf("%v: %s", isErr, text)
	}
	s.dir = filepath.Join(repoRoot(t), "internal", "vet", "testdata", "clean")
	if text, isErr := callTool(t, s, "vet", `{"packages":["."]}`); isErr || text != "no findings" {
		t.Fatalf("%v: %s", isErr, text)
	}
	if text, isErr := callTool(t, s, "vet", `{"packages":["-overlay=x"]}`); !isErr || !strings.Contains(text, "is a flag") {
		t.Fatalf("%v: %s", isErr, text)
	}
	if text, isErr := callTool(t, s, "vet", `{"packages":["./nothing"]}`); !isErr || !strings.Contains(text, "could not read") {
		t.Fatalf("%v: %s", isErr, text)
	}
}

func TestRouteResolvesNestedAndCyclicRefsTransitively(t *testing.T) {
	s, f := newTestServer(t)
	f.answers["go run . openapi"] = fakeResult{out: `{
		"openapi": "3.1.0",
		"paths": {"/nodes": {"get": {"operationId": "getNode",
			"responses": {"200": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Node"}}}}}}}},
		"components": {"schemas": {
			"Node": {"type": "object", "properties": {"meta": {"$ref": "#/components/schemas/Meta"}, "parent": {"$ref": "#/components/schemas/Node"}}},
			"Meta": {"type": "object", "properties": {"tag": {"$ref": "#/components/schemas/Tag"}}},
			"Tag": {"type": "object", "properties": {"owner": {"$ref": "#/components/schemas/Node"}}},
			"Unused": {"type": "object"}
		}}
	}`}
	text, isErr := callTool(t, s, "route", `{"operationId":"getNode"}`)
	if isErr {
		t.Fatal(text)
	}
	var m struct {
		Referenced map[string]any
	}
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#/components/schemas/Node", "#/components/schemas/Meta", "#/components/schemas/Tag"} {
		if m.Referenced[want] == nil {
			t.Errorf("transitive ref %s missing: %v", want, m.Referenced)
		}
	}
	if m.Referenced["#/components/schemas/Unused"] != nil || len(m.Referenced) != 3 {
		t.Errorf("unexpected referenced schemas: %v", m.Referenced)
	}
}

func TestDocsSearchFiltersByLayerAndRefusesUnknownLayers(t *testing.T) {
	s, _ := newTestServer(t)
	text, isErr := callTool(t, s, "docs_search", `{"query":"Policy","layer":"guide","count":3}`)
	if isErr {
		t.Fatal(text)
	}
	found := 0
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, "| score ") {
			found++
			if !strings.HasPrefix(l, "docs/guide/") {
				t.Errorf("layer=guide returned non-guide hit: %q", l)
			}
		}
	}
	if found == 0 {
		t.Fatalf("expected guide hits, got:\n%s", text)
	}
	text, isErr = callTool(t, s, "docs_search", `{"query":"Policy","layer":"bogus"}`)
	if !isErr || !strings.Contains(text, "valid layers are guide, reference, design, adr, glossary") {
		t.Fatalf("unknown layer: %v %s", isErr, text)
	}
}
