package main

// bites mcp (ADR 0115): a Model Context Protocol server over stdio that gives a coding agent the
// routes, the database schema and the readiness of the application in a directory, and the
// bites documentation of the exact version that application requires. It speaks JSON-RPC 2.0,
// one JSON message a line, and answers only what an agent needs: initialize, ping, tools/list
// and tools/call. Standard library only, as the rest of this command. Logs go to stderr, since
// stdout is the protocol.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nevindra/bites/internal/vet"
)

// protocolVersion is the MCP revision this server speaks.
const protocolVersion = "2025-06-18"

const mcpUsage = `usage: bites mcp [-dir path]

  -dir path  the application's directory (default: the current directory)

An MCP server over stdio for a coding agent: routes, the database schema, deployment readiness,
the findings of bites vet and the bites documentation of the version the application requires. Register it with a .mcp.json.
`

// runner runs a command in a directory, so a test answers for it. A command that cannot start or
// exits non-zero returns an error; stdout and stderr are returned either way.
type runner interface {
	Run(ctx context.Context, dir, name string, args ...string) (stdout, stderr string, err error)
}

// execRunner runs the real command with the environment this process has, so the application
// reads the same APP_* variables the agent's shell has.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, dir, name string, args ...string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	return out.String(), errOut.String(), err
}

// runMCP is the command: it serves in until it ends, answering on out.
func runMCP(args []string, in io.Reader, out, errOut io.Writer) int {
	fl := flag.NewFlagSet("bites mcp", flag.ContinueOnError)
	fl.SetOutput(errOut)
	fl.Usage = func() { fmt.Fprint(errOut, mcpUsage) }
	dir := fl.String("dir", ".", "the application's directory")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if fl.NArg() > 0 {
		fmt.Fprintf(errOut, "bites mcp: unexpected argument %q\n%s", fl.Arg(0), mcpUsage)
		return 2
	}
	abs, err := filepath.Abs(*dir)
	if err != nil {
		fmt.Fprintln(errOut, "bites mcp:", err)
		return 1
	}
	if st, err := os.Stat(filepath.Join(abs, "go.mod")); err != nil || st.IsDir() {
		fmt.Fprintf(errOut, "bites mcp: no go.mod in %s; run it in an application made by bites new, or pass -dir\n", abs)
		return 1
	}
	s := &mcpServer{dir: abs, run: execRunner{}, log: errOut}
	if err := s.serve(in, out); err != nil {
		fmt.Fprintln(errOut, "bites mcp:", err)
		return 1
	}
	return 0
}

// mcpServer holds what a request needs. Nothing is cached between calls: an agent edits the code
// between two of them.
type mcpServer struct {
	dir string
	run runner
	log io.Writer
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

const (
	errParse          = -32700
	errInvalidRequest = -32600
	errMethodNotFound = -32601
	errInvalidParams  = -32602
)

// serve reads one message a line until in ends.
func (s *mcpServer) serve(in io.Reader, out io.Writer) error {
	r := bufio.NewReaderSize(in, 1<<20)
	enc := json.NewEncoder(out) // Encode ends each message with the newline that frames it
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			if resp := s.handle(bytes.TrimSpace(line)); resp != nil {
				if err := enc.Encode(resp); err != nil {
					return err
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// handle answers one message, or nil for a notification.
func (s *mcpServer) handle(line []byte) *rpcResponse {
	null := json.RawMessage("null")
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return &rpcResponse{JSONRPC: "2.0", ID: null, Error: &rpcError{errParse, "parse error: " + err.Error() + "; send one JSON-RPC object a line"}}
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		id := req.ID
		if len(id) == 0 {
			id = null
		}
		return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{errInvalidRequest, `invalid request: a message is {"jsonrpc":"2.0","id":...,"method":"..."}`}}
	}
	if len(req.ID) == 0 {
		return nil // notifications/initialized and the others need no answer
	}
	reply := func(result any) *rpcResponse { return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result} }
	fail := func(code int, msg string) *rpcResponse {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{code, msg}}
	}
	switch req.Method {
	case "initialize":
		return reply(map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "bites", "version": mcpVersion()},
			"instructions":    "Tools for the bites application in the server's directory: routes and route (the API), schema (the database), sql_describe (what a SQL statement answers, before it is declared), check (deployment readiness), vet (static mistakes in the source), docs_search and docs_read (the bites documentation of the version the application requires). Search the docs before guessing an API.",
		})
	case "ping":
		return reply(map[string]any{})
	case "tools/list":
		return reply(map[string]any{"tools": mcpTools})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			return fail(errInvalidParams, `tools/call takes {"name": "<tool>", "arguments": {...}}`)
		}
		text, err := s.call(p.Name, p.Arguments)
		if err != nil {
			fmt.Fprintf(s.log, "bites mcp: %s: %v\n", p.Name, err)
			return reply(toolResult(err.Error(), true))
		}
		return reply(toolResult(text, false))
	}
	return fail(errMethodNotFound, fmt.Sprintf("method %q is not supported; this server answers initialize, ping, tools/list and tools/call", req.Method))
}

func mcpVersion() string {
	if v := builtVersion(); v != "" {
		return v
	}
	return "devel"
}

func toolResult(text string, isError bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError}
}

// tool is one entry of tools/list.
type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func obj(required []string, props map[string]any) map[string]any {
	m := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

var mcpTools = []tool{
	{"routes", "List the application's routes as one line each: method, path, operationId, summary and the security schemes. Use it first to see what the API is, or to find the operationId of the route you are changing. The list comes from the app's own OpenAPI document (go run . openapi), so it shows what is registered now, not what the source says.",
		obj(nil, map[string]any{"filter": str("optional text; keeps the routes whose path or operationId contains it, case-insensitive")})},
	{"route", "Return one operation's full OpenAPI object (parameters, request body, every response) with the component schemas it references included. Use it after routes, with an operationId, to learn the exact shape of an Input or an answer before writing a client or a test.",
		obj([]string{"operationId"}, map[string]any{"operationId": str("the operationId, as routes prints it")})},
	{"schema", "Return the database schema as the application's own database sees it (go run . schema): tables, columns, keys, indexes and constraints. Use it before writing a migration or a SQL statement. It needs the app's settings (APP_DATABASE_URL), so a failure here names what is missing.",
		obj(nil, map[string]any{"table": str("optional table name; returns only that table")})},
	{"sql_describe", "Ask the application's database what a SQL statement answers, without running it (go run . describe): each column with its Postgres type, the Go type of the field that reads it and whether it may be NULL, the types of $1, $2 ..., and a struct that reads the rows. Use it before declaring a pg.NewQuery[T], pg.NewFeed[T] or pg.NewPage[T], and paste the struct as the row type (renamed), so pool.Check finds nothing to refuse. A statement Postgres refuses comes back in Postgres's words. It needs the app's settings (APP_DATABASE_URL) and a migrated database.",
		obj([]string{"sql"}, map[string]any{"sql": str("one SQL statement with $1, $2 ... placeholders, as it will be declared")})},
	{"check", "Run the deployment readiness check (go run . check): one finding a line, or one line saying ready. Use it before calling a change done, and after a change to settings, migrations or the Dockerfile. A finding says what to change.",
		obj(nil, map[string]any{})},
	{"vet", "Check the application's Go source for mistakes the compiler and app.Check do not find before the first request: a {name} that does not pair with a path field, a wrong InvalidAt location, a OneOf returned with no variant, an error status the route does not state for the API document, a File or Bytes built without what the answer needs. It returns one file:line:col: check: message line a finding, or says there are none. Use it after writing or changing a handler or route, before running the tests.",
		obj(nil, map[string]any{"packages": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "package patterns (default ./...)"}})},
	{"docs_search", "Search the bites documentation (guide, reference, design, ADRs and the glossary) of the exact bites version this application requires. Use it before writing code against a bites name, and when a Registration refusal says to change something. It returns the best sections, each with its file, heading and anchor; open one with docs_read.",
		obj([]string{"query"}, map[string]any{
			"query": str("words to look for, such as \"cursor pagination\" or \"Policy Public\""),
			"count": map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "how many sections to return (default 5)"},
			"layer": map[string]any{"type": "string", "enum": []string{"guide", "reference", "design", "adr", "glossary"}, "description": "optional documentation layer to search: guide, reference, design, adr, or glossary"},
		})},
	{"docs_read", "Read one documentation file of the version this application requires, or one heading's section of it. Use it on a path docs_search returned. A path is relative to the bites module, such as docs/guide/policies.md or GLOSSARY.md.",
		obj([]string{"path"}, map[string]any{
			"path":    str("file path as docs_search printed it, such as docs/guide/policies.md"),
			"heading": str("optional heading text or anchor; returns that section, with its subsections, instead of the whole file"),
		})},
}

// call runs one tool and returns its text, or an error whose text the agent reads.
func (s *mcpServer) call(name string, raw json.RawMessage) (string, error) {
	var a struct {
		Filter      string   `json:"filter"`
		OperationID string   `json:"operationId"`
		Table       string   `json:"table"`
		Query       string   `json:"query"`
		Count       int      `json:"count"`
		Layer       string   `json:"layer"`
		Path        string   `json:"path"`
		Heading     string   `json:"heading"`
		SQL         string   `json:"sql"`
		Packages    []string `json:"packages"`
	}
	known := false
	for _, t := range mcpTools {
		known = known || t.Name == name
	}
	if !known {
		names := make([]string, len(mcpTools))
		for i, t := range mcpTools {
			names[i] = t.Name
		}
		return "", fmt.Errorf("there is no tool %q; the tools are %s", name, strings.Join(names, ", "))
	}
	if len(raw) > 0 && string(raw) != "null" {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return "", fmt.Errorf("the arguments of %s are wrong: %v; see tools/list for its input schema", name, err)
		}
	}
	ctx := context.Background()
	switch name {
	case "routes":
		doc, err := s.openapi(ctx)
		if err != nil {
			return "", err
		}
		return routesList(doc, a.Filter)
	case "route":
		if a.OperationID == "" {
			return "", errors.New("route needs operationId; call routes to list them")
		}
		doc, err := s.openapi(ctx)
		if err != nil {
			return "", err
		}
		return routeDetail(doc, a.OperationID)
	case "schema":
		out, err := s.appCommand(ctx, "schema")
		if err != nil {
			return "", err
		}
		return schemaTable(out, a.Table)
	case "sql_describe":
		if strings.TrimSpace(a.SQL) == "" {
			return "", errors.New("sql_describe needs sql, the statement to describe")
		}
		return s.describeCommand(ctx, a.SQL)
	case "check":
		return s.checkCommand(ctx)
	case "vet":
		return s.vetCommand(ctx, a.Packages)
	case "docs_search":
		if strings.TrimSpace(a.Query) == "" {
			return "", errors.New("docs_search needs a query")
		}
		root, err := s.docsRoot(ctx)
		if err != nil {
			return "", err
		}
		return docsSearch(root, a.Query, a.Count, a.Layer)
	default: // docs_read
		if a.Path == "" {
			return "", errors.New("docs_read needs a path; docs_search prints them")
		}
		root, err := s.docsRoot(ctx)
		if err != nil {
			return "", err
		}
		return docsRead(root, a.Path, a.Heading)
	}
}

// vetCommand runs the analyzer in this process, on the application's directory: it needs no
// built command and no settings. A finding is an answer, not a failed tool.
func (s *mcpServer) vetCommand(ctx context.Context, packages []string) (string, error) {
	for _, p := range packages {
		if strings.HasPrefix(p, "-") {
			return "", fmt.Errorf("%q is a flag, not a package pattern: give patterns such as ./... or ./orders", p)
		}
	}
	findings, err := vet.Run(ctx, s.dir, packages)
	if err != nil {
		return "", fmt.Errorf("vet could not read the packages: %v", err)
	}
	if len(findings) == 0 {
		return "no findings", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d findings (fix each, then run vet again):\n", len(findings))
	for _, f := range findings {
		fmt.Fprintln(&b, f)
	}
	return strings.TrimSpace(b.String()), nil
}

// appCommand runs a built-in command of the application, `go run . <cmd>`, and returns its
// stdout. A failure carries the command line, the exit status and stderr.
func (s *mcpServer) appCommand(ctx context.Context, cmd string) ([]byte, error) {
	out, errOut, err := s.run.Run(ctx, s.dir, "go", "run", ".", cmd)
	if err != nil {
		return nil, commandFailure(s.dir, "go run . "+cmd, out, errOut, err)
	}
	return []byte(out), nil
}

// describeCommand runs describe, whose exit 1 for a statement Postgres refuses is an answer: the
// agent gets Postgres's words alone, as a tool error, not a failed command.
func (s *mcpServer) describeCommand(ctx context.Context, sql string) (string, error) {
	out, errOut, err := s.run.Run(ctx, s.dir, "go", "run", ".", "describe", sql)
	if err == nil {
		return describeText([]byte(out))
	}
	var ee interface{ ExitCode() int }
	const refused = "Postgres refuses the statement: "
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		if _, words, ok := strings.Cut(errOut, refused); ok {
			words = strings.TrimSpace(strings.SplitN(words, "\n", 2)[0])
			return "", errors.New(refused + words + "\nFix the SQL and describe it again; schema lists the tables and their columns.")
		}
	}
	if strings.Contains(errOut, "unknown command \"describe\"") {
		return "", errors.New("this application has no describe command: it was made by an older bites new. Add the command to cli.go as a current bites new writes it (a line in commands, a case in run, and a function that prints pg.Describe as JSON), or update bites")
	}
	return "", commandFailure(s.dir, "go run . describe", out, errOut, err)
}

// checkCommand runs check, whose exit 1 is an answer: its stdout holds the findings.
func (s *mcpServer) checkCommand(ctx context.Context) (string, error) {
	out, errOut, err := s.run.Run(ctx, s.dir, "go", "run", ".", "check")
	if err == nil {
		return strings.TrimSpace(out), nil
	}
	var ee interface{ ExitCode() int } // *exec.ExitError, or a runner's own
	if errors.As(err, &ee) && ee.ExitCode() == 1 && strings.TrimSpace(out) != "" {
		return strings.TrimSpace(out), nil
	}
	return "", commandFailure(s.dir, "go run . check", out, errOut, err)
}

func commandFailure(dir, line, stdout, stderr string, err error) error {
	var b strings.Builder
	fmt.Fprintf(&b, "the command failed: %s (in %s): %v\n", line, dir, err)
	if s := strings.TrimSpace(stderr); s != "" {
		fmt.Fprintf(&b, "stderr:\n%s\n", s)
	}
	if s := strings.TrimSpace(stdout); s != "" {
		fmt.Fprintf(&b, "stdout:\n%s\n", s)
	}
	b.WriteString("Run the command in a shell to see it as the agent's environment does; an application that needs APP_* settings reads them from the environment the MCP server was started in.")
	return errors.New(b.String())
}

func (s *mcpServer) openapi(ctx context.Context) (map[string]any, error) {
	out, err := s.appCommand(ctx, "openapi")
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("go run . openapi did not print a JSON document: %v", err)
	}
	return doc, nil
}

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// operations calls f for each operation of the document in path order.
func operations(doc map[string]any, f func(method, p string, op map[string]any)) {
	paths, _ := doc["paths"].(map[string]any)
	keys := make([]string, 0, len(paths))
	for p := range paths {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	for _, p := range keys {
		item, _ := paths[p].(map[string]any)
		for _, m := range methods {
			if op, ok := item[m].(map[string]any); ok {
				f(m, p, op)
			}
		}
	}
}

// securityOf names the schemes an operation requires: its own list, else the document's, and
// "none" for an empty one.
func securityOf(doc, op map[string]any) string {
	sec, ok := op["security"]
	if !ok {
		sec = doc["security"]
	}
	list, _ := sec.([]any)
	var names []string
	for _, r := range list {
		req, _ := r.(map[string]any)
		for n := range req {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return "none"
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func routesList(doc map[string]any, filter string) (string, error) {
	var b strings.Builder
	n := 0
	f := strings.ToLower(filter)
	operations(doc, func(m, p string, op map[string]any) {
		id, _ := op["operationId"].(string)
		if f != "" && !strings.Contains(strings.ToLower(p), f) && !strings.Contains(strings.ToLower(id), f) {
			return
		}
		sum, _ := op["summary"].(string)
		fmt.Fprintf(&b, "%s %s | %s | %s | security: %s\n", strings.ToUpper(m), p, id, sum, securityOf(doc, op))
		n++
	})
	if n == 0 {
		if filter != "" {
			return "", fmt.Errorf("no route has %q in its path or operationId; call routes without a filter to list them all", filter)
		}
		return "", errors.New("the OpenAPI document has no operations")
	}
	return fmt.Sprintf("%d routes (method path | operationId | summary | security):\n%s", n, b.String()), nil
}

func routeDetail(doc map[string]any, id string) (string, error) {
	var found map[string]any
	var ids []string
	operations(doc, func(m, p string, op map[string]any) {
		oid, _ := op["operationId"].(string)
		ids = append(ids, oid)
		if oid == id && found == nil {
			found = map[string]any{"method": strings.ToUpper(m), "path": p, "operation": op}
		}
	})
	if found == nil {
		return "", fmt.Errorf("no operation has operationId %q; the operationIds are %s", id, strings.Join(ids, ", "))
	}
	// Resolve the references of the operation transitively, with a cycle guard so self- or
	// mutually-referential component schemas terminate.
	comps, _ := doc["components"].(map[string]any)
	refs := map[string]any{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if r, ok := x["$ref"].(string); ok && strings.HasPrefix(r, "#/components/") {
				if _, seen := refs[r]; !seen {
					kind, name, _ := strings.Cut(strings.TrimPrefix(r, "#/components/"), "/")
					if group, ok := comps[kind].(map[string]any); ok && group[name] != nil {
						refs[r] = group[name]
						walk(group[name])
					}
				}
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(found["operation"])
	if len(refs) > 0 {
		found["referenced"] = refs
	}
	out, err := json.MarshalIndent(found, "", "  ")
	return string(out), err
}

// describeText writes the description the describe command printed as JSON for an agent to read:
// a line per column, the parameters, the notes and the struct.
func describeText(out []byte) (string, error) {
	var d struct {
		Columns []struct {
			Name, Type, Nullable, Table, Column string
			GoType                              string `json:"go_type"`
		}
		Params []string
		Struct string
		Notes  []string
	}
	if err := json.Unmarshal(out, &d); err != nil {
		return "", fmt.Errorf("go run . describe did not print a JSON description: %v", err)
	}
	var b strings.Builder
	if len(d.Columns) == 0 {
		b.WriteString("The statement answers no rows: declare it with pg.NewStatement.\n")
	} else {
		b.WriteString("Columns:\n")
		for _, c := range d.Columns {
			from := "an expression"
			if c.Table != "" {
				from = c.Table + "." + c.Column
			}
			fmt.Fprintf(&b, "  %s  %s  go %s  null %s  from %s\n", c.Name, c.Type, c.GoType, c.Nullable, from)
		}
	}
	if len(d.Params) == 0 {
		b.WriteString("Parameters: none\n")
	} else {
		b.WriteString("Parameters:\n")
		for i, p := range d.Params {
			fmt.Fprintf(&b, "  $%d  %s\n", i+1, p)
		}
	}
	for _, n := range d.Notes {
		fmt.Fprintf(&b, "Note: %s\n", n)
	}
	if d.Struct != "" {
		fmt.Fprintf(&b, "Row type (rename Row):\n%s\n", d.Struct)
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// schemaTable narrows the schema document to one table. The document holds its tables as an
// array of objects with a name, or as an object keyed by name; both are read.
func schemaTable(out []byte, table string) (string, error) {
	if table == "" {
		return strings.TrimSpace(string(out)), nil
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		return "", fmt.Errorf("go run . schema did not print a JSON document: %v", err)
	}
	var names []string
	switch t := doc["tables"].(type) {
	case []any:
		for _, e := range t {
			m, _ := e.(map[string]any)
			n, _ := m["name"].(string)
			names = append(names, n)
			if strings.EqualFold(n, table) || strings.HasSuffix(strings.ToLower(n), "."+strings.ToLower(table)) {
				b, err := json.MarshalIndent(m, "", "  ")
				return string(b), err
			}
		}
	case map[string]any:
		for n, e := range t {
			names = append(names, n)
			if strings.EqualFold(n, table) {
				b, err := json.MarshalIndent(map[string]any{n: e}, "", "  ")
				return string(b), err
			}
		}
		sort.Strings(names)
	default:
		return "", errors.New("the schema document has no \"tables\"; call schema without a table to read it whole")
	}
	return "", fmt.Errorf("there is no table %q; the tables are %s", table, strings.Join(names, ", "))
}

// docsRoot finds the directory of the bites module the application requires: its Dir works for a
// copy in the module cache and for a replace to a local checkout.
func (s *mcpServer) docsRoot(ctx context.Context) (string, error) {
	out, errOut, err := s.run.Run(ctx, s.dir, "go", "list", "-m", "-json", core)
	if err != nil {
		return "", commandFailure(s.dir, "go list -m -json "+core, out, errOut, err)
	}
	var m struct{ Dir, Version string }
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		return "", fmt.Errorf("go list -m -json %s printed no JSON: %v", core, err)
	}
	if m.Dir == "" {
		return "", fmt.Errorf("the module %s is not downloaded (go list gave no Dir): run go mod download in %s", core, s.dir)
	}
	return m.Dir, nil
}

// docSources are what docs_search reads, relative to the module.
var docSources = []string{"docs/guide", "docs/reference", "docs/design", "docs/adr", "GLOSSARY.md"}

// section is one heading of a document and the text up to the next heading.
type section struct {
	file    string
	level   int
	heading string
	anchor  string
	body    string
	start   int // index of the heading line in the file
}

var headingRe = regexp.MustCompile("^(#{1,6}) +(.+?) *$")

// anchorOf is GitHub's anchor for a heading: lower case, punctuation dropped, spaces hyphens.
func anchorOf(h string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(h) {
		switch {
		case r == ' ' || r == '-':
			b.WriteByte('-')
		case r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || r > 127:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sections splits a document at its headings, ignoring # lines inside code fences.
func sections(file string, lines []string) []section {
	var out []section
	fence := false
	var cur *section
	var body []string
	flush := func() {
		if cur != nil {
			cur.body = strings.Join(body, "\n")
			out = append(out, *cur)
		}
		body = nil
	}
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
		}
		if m := headingRe.FindStringSubmatch(l); m != nil && !fence {
			flush()
			cur = &section{file: file, level: len(m[1]), heading: m[2], anchor: anchorOf(m[2]), start: i}
			continue
		}
		body = append(body, l)
	}
	flush()
	return out
}

func docFiles(root string) ([]string, error) {
	var files []string
	for _, src := range docSources {
		p := filepath.Join(root, filepath.FromSlash(src))
		err := filepath.WalkDir(p, func(f string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasSuffix(f, ".md") {
				rel, _ := filepath.Rel(root, f)
				files = append(files, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s holds no documentation (docs/guide, docs/reference, docs/design, docs/adr, GLOSSARY.md); is it a bites module?", root)
	}
	sort.Strings(files)
	return files, nil
}

type hit struct {
	section
	score int
}

func docLayer(rel string) string {
	switch {
	case rel == "GLOSSARY.md":
		return "glossary"
	case strings.HasPrefix(rel, "docs/guide/"):
		return "guide"
	case strings.HasPrefix(rel, "docs/reference/"):
		return "reference"
	case strings.HasPrefix(rel, "docs/design/"):
		return "design"
	case strings.HasPrefix(rel, "docs/adr/"):
		return "adr"
	default:
		return ""
	}
}

func docsSearch(root, query string, count int, layer string) (string, error) {
	if count <= 0 {
		count = 5
	}
	count = min(count, 20)
	layer = strings.ToLower(strings.TrimSpace(layer))
	switch layer {
	case "", "guide", "reference", "design", "adr", "glossary":
	default:
		return "", fmt.Errorf("unknown layer %q; valid layers are guide, reference, design, adr, glossary", layer)
	}
	terms := strings.Fields(strings.ToLower(query))
	files, err := docFiles(root)
	if err != nil {
		return "", err
	}
	var hits []hit
	for _, f := range files {
		fl := docLayer(f)
		if layer != "" && fl != layer {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			return "", err
		}
		layerBonus := 0
		if layer == "" {
			switch fl {
			case "guide", "reference":
				layerBonus = 4
			case "glossary", "design":
				layerBonus = 2
			}
		}
		for _, sec := range sections(f, strings.Split(string(b), "\n")) {
			h, body := strings.ToLower(sec.heading), strings.ToLower(sec.body)
			score, matched := 0, 0
			for _, t := range terms {
				hc := strings.Count(h, t)
				bc := strings.Count(body, t)
				if hc > 0 || bc > 0 {
					matched++
					score += 8*min(hc, 3) + min(bc, 6)
				}
			}
			if score > 0 {
				score += matched*12 + layerBonus
				hits = append(hits, hit{sec, score})
			}
		}
	}
	if len(hits) == 0 {
		if layer != "" {
			return "", fmt.Errorf("nothing in the %s documentation matches %q; try searching without a layer filter or with different words", layer, query)
		}
		return "", fmt.Errorf("nothing in the documentation matches %q; try fewer or different words (a name such as Policy, or a task such as migration)", query)
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	var b strings.Builder
	for i, h := range hits {
		if i == count {
			break
		}
		fmt.Fprintf(&b, "%s#%s | %s | score %d\n  %s\n", h.file, h.anchor, h.heading, h.score, excerpt(h.body, terms))
	}
	fmt.Fprintf(&b, "\n%d sections matched; docs_read takes the file and, to read one section, its heading or anchor.", len(hits))
	return b.String(), nil
}

// excerpt is the first line of the body with a search term, cut to 200 runes.
func excerpt(body string, terms []string) string {
	for _, l := range strings.Split(body, "\n") {
		ll := strings.ToLower(l)
		for _, t := range terms {
			if strings.Contains(ll, t) {
				return clip(strings.TrimSpace(l))
			}
		}
	}
	return clip(strings.TrimSpace(strings.SplitN(strings.TrimSpace(body), "\n", 2)[0]))
}

func clip(s string) string {
	r := []rune(s)
	if len(r) > 200 {
		return string(r[:200]) + "..."
	}
	return s
}

func docsRead(root, p, heading string) (string, error) {
	clean := path.Clean(filepath.ToSlash(p))
	files, err := docFiles(root)
	if err != nil {
		return "", err
	}
	found := false
	for _, f := range files {
		if f == clean {
			found = true
		}
	}
	if !found {
		return "", fmt.Errorf("%q is not a documentation file of this version; paths are as docs_search prints them, such as docs/guide/policies.md or GLOSSARY.md", p)
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(clean)))
	if err != nil {
		return "", err
	}
	if heading == "" {
		return string(b), nil
	}
	lines := strings.Split(string(b), "\n")
	secs := sections(clean, lines)
	want := strings.TrimPrefix(strings.ToLower(heading), "#")
	var heads []string
	for i, s := range secs {
		heads = append(heads, s.heading)
		if strings.ToLower(s.heading) != want && s.anchor != want {
			continue
		}
		end := len(lines)
		for _, n := range secs[i+1:] {
			if n.level <= s.level {
				end = n.start
				break
			}
		}
		return strings.Join(lines[s.start:end], "\n"), nil
	}
	return "", fmt.Errorf("%s has no heading %q; its headings are: %s", clean, heading, strings.Join(heads, "; "))
}
