package bites_test

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/nevindra/bites"
)

// The documentation is held by these tests (ADR 0050, ADR 0033): every page of the guide, the
// reference and the design pages opens the same way, prose is one paragraph a line with no em
// dash, every relative link and anchor resolves, the map links every page, every ADR is joined to
// a design page, every exported name has its reference heading, and every Go block marked
// "compiles" is compiled. Run with -update to rewrite the reference's list of headings.

// layers are the three folders of the documentation, in the order line 5 of a page names them.
var layers = []struct{ dir, label string }{
	{"docs/guide", "Guide"},
	{"docs/reference", "Reference"},
	{"docs/design", "Design"},
}

// mdPage is a Markdown file read once.
type mdPage struct {
	path  string // relative to the repository root, with forward slashes
	lines []string
}

func readPage(t *testing.T, path string) mdPage {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	return mdPage{path: path, lines: strings.Split(strings.TrimRight(string(b), "\n"), "\n")}
}

// layerPages lists the pages of the three layers, README files excluded: a folder's README is
// its index, not a page of a topic.
func layerPages(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, l := range layers {
		files, _ := filepath.Glob(filepath.Join(filepath.FromSlash(l.dir), "*.md"))
		for _, f := range files {
			if filepath.Base(f) != "README.md" {
				out = append(out, filepath.ToSlash(f))
			}
		}
	}
	return out
}

// proseFiles are the Markdown files held to one paragraph a line, no em dash, and resolving links.
func proseFiles(t *testing.T) []string {
	t.Helper()
	out := []string{"README.md", "SECURITY.md", "GLOSSARY.md", "CLAUDE.md", "docs/README.md", "docs/roadmap.md"}
	for _, g := range []string{"docs/adr/*.md", "docs/guide/*.md", "docs/reference/*.md", "docs/design/*.md"} {
		files, _ := filepath.Glob(filepath.FromSlash(g))
		for _, f := range files {
			out = append(out, filepath.ToSlash(f))
		}
	}
	var have []string
	for _, f := range out {
		if _, err := os.Stat(filepath.FromSlash(f)); err == nil {
			have = append(have, f)
		}
	}
	return have
}

// eachProseLine calls fn for every line outside a fenced code block, with its 1-based number.
func eachProseLine(p mdPage, fn func(n int, line string)) {
	fence := ""
	for i, l := range p.lines {
		trim := strings.TrimLeft(l, " ")
		if fence == "" && (strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~")) {
			fence = trim[:3]
			continue
		}
		if fence != "" {
			if strings.HasPrefix(trim, fence) {
				fence = ""
			}
			continue
		}
		fn(i+1, l)
	}
}

func TestEveryDocPageOpensWithItsTitleWhatItIsAndItsOtherLayers(t *testing.T) {
	pages := layerPages(t)
	if len(pages) == 0 {
		t.Fatal("no pages under docs/guide, docs/reference or docs/design")
	}
	for _, path := range pages {
		t.Run(path, func(t *testing.T) {
			p := readPage(t, path)
			line := func(n int) string {
				if n <= len(p.lines) {
					return p.lines[n-1]
				}
				return ""
			}
			if !strings.HasPrefix(line(1), "# ") {
				t.Errorf("%s:1: the first line is the title, \"# ...\"; got %q", path, line(1))
			}
			if line(2) != "" || line(4) != "" {
				t.Errorf("%s: lines 2 and 4 are empty", path)
			}
			if l := line(3); !strings.HasPrefix(l, "**") || !strings.HasSuffix(l, "**") || strings.Count(l, "**") != 2 {
				t.Errorf("%s:3: line 3 is one bold sentence saying what the page is about; got %q", path, l)
			}
			own := ""
			for _, l := range layers {
				if strings.HasPrefix(path, l.dir+"/") {
					own = l.label
				}
			}
			l5 := line(5)
			var want []string
			for _, l := range layers {
				if l.label != own {
					want = append(want, "**"+l.label+":**")
				}
			}
			if !strings.HasPrefix(l5, want[0]) || !strings.Contains(l5, want[1]) {
				t.Errorf("%s:5: line 5 links the same topic in the other two layers, starting %s and naming %s (a link, or \"none\"); got %q", path, want[0], want[1], l5)
			}
		})
	}
}

// startsBlock reports whether a line starts something of its own (a heading, a list item, a
// table row, a quote, a comment, a fence, a glossary term or its _Avoid_ line) rather than
// continuing the paragraph above it.
var startsBlock = regexp.MustCompile(`^\s*(#|[-*+] |\d+[.)] |\||>|<!--|<|` + "```" + `|~~~|\[\^|\*\*[^*]+:\*\*|\*\*[^*]+\*\*:\s*$|_[A-Za-z]+_:)`)

func TestProseIsOneParagraphALineWithNoEmDash(t *testing.T) {
	for _, path := range proseFiles(t) {
		t.Run(path, func(t *testing.T) {
			p := readPage(t, path)
			prev, prevN := "", 0
			eachProseLine(p, func(n int, l string) {
				if strings.ContainsRune(l, '—') {
					t.Errorf("%s:%d: an em dash; use a comma, a colon, a full stop or parentheses", path, n)
				}
				if prevN == n-1 && strings.TrimSpace(prev) != "" && strings.TrimSpace(l) != "" &&
					!startsBlock.MatchString(prev) && !startsBlock.MatchString(l) &&
					!strings.HasPrefix(l, " ") && !strings.HasSuffix(prev, "  ") {
					t.Errorf("%s:%d: a paragraph continues on a second line; prose is one paragraph a line", path, n)
				}
				prev, prevN = l, n
			})
		})
	}
}

// guideParagraphMaxWords is the longest a paragraph or list item of the guide may be (ADR 0050):
// about twice the p90 of the Bun and FastAPI pages measured in docs/research/docs-prose.
const guideParagraphMaxWords = 80

var (
	mdLinkRe        = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	guideADRRe      = regexp.MustCompile(`\(\.\./adr/|\bADR \d{4}\b`)
	guideThesisLead = regexp.MustCompile(`^\*\*([^*]+[.!?])\*\*\s+\S`)
)

// The guide is written in one style (ADR 0050): the why lives in the design pages, so a guide page
// cites no ADR; a paragraph is short; and a paragraph does not open with a bold sentence that the
// rest of it explains (a bold label of a few words, such as "**Health checks:**" or "**Order.**", is allowed).
func TestTheGuideIsWrittenInItsStyle(t *testing.T) {
	files, _ := filepath.Glob(filepath.FromSlash("docs/guide/*.md"))
	if len(files) == 0 {
		t.Fatal("no pages under docs/guide")
	}
	for _, f := range files {
		path := filepath.ToSlash(f)
		t.Run(path, func(t *testing.T) {
			p := readPage(t, path)
			eachProseLine(p, func(n int, l string) {
				if n <= 5 || strings.HasPrefix(l, "#") || strings.HasPrefix(strings.TrimSpace(l), "|") || strings.HasPrefix(l, "<!--") {
					return
				}
				if guideADRRe.MatchString(l) {
					t.Errorf("%s:%d: a guide page cites no ADR; the design page on line 5 holds the why, and one plain sentence is enough where a reader would ask", path, n)
				}
				if w := len(strings.Fields(mdLinkRe.ReplaceAllString(l, "$1"))); w > guideParagraphMaxWords {
					t.Errorf("%s:%d: a paragraph of %d words; the guide keeps each under %d: split it, or make its list a table or bullets", path, n, w, guideParagraphMaxWords)
				}
				if m := guideThesisLead.FindStringSubmatch(l); m != nil && len(strings.Fields(m[1])) >= 5 {
					t.Errorf("%s:%d: a paragraph opens with a bold sentence; write it plain, or use a bold label of a few words (\"**Name:** ...\")", path, n)
				}
			})
		})
	}
}

// slug is the anchor a heading gets on GitHub: lower case, punctuation other than '-' and '_'
// dropped, spaces turned into '-'.
func slug(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

var headingRe = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)

// anchors are the anchors a Markdown file's headings produce, duplicates numbered as GitHub does.
func anchors(t *testing.T, path string) map[string]bool {
	p := readPage(t, path)
	out := map[string]bool{}
	seen := map[string]int{}
	eachProseLine(p, func(_ int, l string) {
		m := headingRe.FindStringSubmatch(l)
		if m == nil {
			return
		}
		s := slug(m[2])
		if k := seen[s]; k > 0 {
			out[s+"-"+strconv.Itoa(k)] = true
		} else {
			out[s] = true
		}
		seen[s]++
	})
	return out
}

var linkRe = regexp.MustCompile(`\]\(([^)\s]+)\)`)

func TestEveryRelativeLinkAndAnchorInTheDocsResolves(t *testing.T) {
	cache := map[string]map[string]bool{}
	anchorsOf := func(path string) map[string]bool {
		if a, ok := cache[path]; ok {
			return a
		}
		a := anchors(t, path)
		cache[path] = a
		return a
	}
	for _, path := range proseFiles(t) {
		t.Run(path, func(t *testing.T) {
			p := readPage(t, path)
			eachProseLine(p, func(n int, l string) {
				l = regexp.MustCompile("`[^`]*`").ReplaceAllString(l, "")
				for _, m := range linkRe.FindAllStringSubmatch(l, -1) {
					target := m[1]
					if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
						continue
					}
					file, frag, _ := strings.Cut(target, "#")
					dest := path
					if file != "" {
						dest = filepath.ToSlash(filepath.Clean(filepath.Join(filepath.Dir(path), file)))
						st, err := os.Stat(filepath.FromSlash(dest))
						if err != nil {
							t.Errorf("%s:%d: a link to %s, which does not exist", path, n, target)
							continue
						}
						if st.IsDir() {
							continue
						}
					}
					if frag != "" && strings.HasSuffix(dest, ".md") && !anchorsOf(dest)[frag] {
						t.Errorf("%s:%d: a link to %s, but no heading of %s makes the anchor #%s", path, n, target, dest, frag)
					}
				}
			})
		})
	}
}

func TestTheDocsMapLinksEveryPageOfTheThreeLayers(t *testing.T) {
	b, err := os.ReadFile(filepath.FromSlash("docs/README.md"))
	if err != nil {
		t.Fatal(err)
	}
	linked := map[string]bool{}
	for _, m := range linkRe.FindAllStringSubmatch(string(b), -1) {
		file, _, _ := strings.Cut(m[1], "#")
		linked[filepath.ToSlash(filepath.Clean(filepath.Join("docs", file)))] = true
	}
	for _, path := range layerPages(t) {
		if !linked[path] {
			t.Errorf("docs/README.md does not link %s", path)
		}
	}
}

func TestEveryADRIsJoinedToADesignPage(t *testing.T) {
	adrs, _ := filepath.Glob(filepath.FromSlash("docs/adr/*.md"))
	design, _ := filepath.Glob(filepath.FromSlash("docs/design/*.md"))
	joined := map[string]string{}
	for _, d := range design {
		if filepath.Base(d) == "README.md" {
			continue
		}
		p := readPage(t, filepath.ToSlash(d))
		for _, h := range []string{"## Overview", "## Rules", "## Decisions", "## Open questions"} {
			if !slices.Contains(p.lines, h) {
				t.Errorf("%s: a design page has the sections Overview, Rules, Decisions and Open questions; %q is missing", p.path, h)
			}
		}
		for _, m := range linkRe.FindAllStringSubmatch(strings.Join(p.lines, "\n"), -1) {
			file, _, _ := strings.Cut(m[1], "#")
			if strings.HasPrefix(file, "../adr/") {
				joined[filepath.Base(file)] = filepath.Base(d)
			}
		}
	}
	for _, a := range adrs {
		if _, ok := joined[filepath.Base(a)]; !ok {
			t.Errorf("%s is linked from no page in docs/design", filepath.ToSlash(a))
		}
	}
}

// exported lists the names the reference must have a heading for: every exported top-level
// type, function, constant and variable of a package as `Name`, and every exported method of an
// exported type declared in it as `Type.Method`.
func exported(t *testing.T, dir string) []string {
	t.Helper()
	fset := token.NewFileSet()
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	var names []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if !d.Name.IsExported() {
					continue
				}
				if d.Recv == nil {
					names = append(names, d.Name.Name)
					continue
				}
				typ := d.Recv.List[0].Type
				for {
					switch x := typ.(type) {
					case *ast.StarExpr:
						typ = x.X
						continue
					case *ast.IndexExpr:
						typ = x.X
						continue
					case *ast.IndexListExpr:
						typ = x.X
						continue
					}
					break
				}
				if id, ok := typ.(*ast.Ident); ok && id.IsExported() {
					names = append(names, id.Name+"."+d.Name.Name)
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() {
							names = append(names, s.Name.Name)
						}
					case *ast.ValueSpec:
						for _, n := range s.Names {
							if n.IsExported() {
								names = append(names, n.Name)
							}
						}
					}
				}
			}
		}
	}
	sort.Strings(names)
	return slices.Compact(names)
}

var codeSpans = regexp.MustCompile("`([^`]+)`")

// referenceHeadings maps each code-span heading of the reference ("### `App.Get`") to its page
// and anchor.
func referenceHeadings(t *testing.T) (map[string]string, []string) {
	files, _ := filepath.Glob(filepath.FromSlash("docs/reference/*.md"))
	sort.Strings(files)
	where := map[string]string{}
	var index []string
	for _, f := range files {
		if filepath.Base(f) == "README.md" {
			continue
		}
		p := readPage(t, filepath.ToSlash(f))
		seen := map[string]int{}
		eachProseLine(p, func(_ int, l string) {
			m := headingRe.FindStringSubmatch(l)
			if m == nil || len(m[1]) < 2 {
				return
			}
			s := slug(m[2])
			anchor := s
			if k := seen[s]; k > 0 {
				anchor = s + "-" + strconv.Itoa(k)
			}
			seen[s]++
			index = append(index, fmt.Sprintf("- [%s](./%s#%s)", m[2], filepath.Base(f), anchor))
			// A heading is one code span, or several joined by commas: "### `a.X.Put`, `b.Y.Put`".
			if spans := codeSpans.FindAllStringSubmatch(m[2], -1); len(spans) > 0 && codeSpans.ReplaceAllString(m[2], "") == strings.Repeat(", ", len(spans)-1) {
				for _, sp := range spans {
					where[sp[1]] = filepath.Base(f)
				}
			}
		})
	}
	return where, index
}

func TestEveryExportedNameHasItsReferenceHeading(t *testing.T) {
	where, _ := referenceHeadings(t)
	for _, pkg := range []struct{ dir, prefix string }{{".", ""}, {"bitetest", "bitetest."}, {"stdhttp", "stdhttp."}, {"migrate", "migrate."}, {"idempotency", "idempotency."}, {"limit", "limit."}, {"realtime", "realtime."}, {"cache", "cache."}, {"cache/cachetest", "cachetest."}, {"docsui", "docsui."}, {"httpclient", "httpclient."}, {"httpclient/httpclienttest", "httpclienttest."}, {"jwt", "jwt."}, {"jwt/jwttest", "jwttest."}, {"storage", "storage."}, {"storage/storagetest", "storagetest."}, {"session", "session."}, {"seal", "seal."}, {"middleware", "middleware."}, {"job", "job."}, {"observe", "observe."}} {
		for _, name := range exported(t, pkg.dir) {
			if where[pkg.prefix+name] == "" {
				t.Errorf("no heading \"### `%s`\" in docs/reference for the exported %s%s", pkg.prefix+name, pkg.prefix, name)
			}
		}
	}
}

// Every package of every module under modules/ is held the same way, its headings named after the
// package ("pg.Pool.Exec", "pgtest.Open", "password.Hasher"). A package under modules/pg,
// modules/redis or modules/sqlite shares its name with a package of another backend or of the core
// (session, cache, jobs), so its headings carry its path under modules/ ("pg/session.Store"); the
// test packages, whose names already say the backend, keep their names.
func TestEveryExportedNameOfEveryModuleHasItsReferenceHeading(t *testing.T) {
	where, _ := referenceHeadings(t)
	n := 0
	for _, dir := range surfacePackages(t) {
		if !strings.HasPrefix(dir, "modules/") {
			continue
		}
		p, err := surfaceContext().ImportDir(dir, 0)
		if err != nil {
			t.Fatal(err)
		}
		n++
		prefix := p.Name
		family, rest, nested := strings.Cut(strings.TrimPrefix(dir, "modules/"), "/")
		if nested && rest != "" && family != "auth" && !strings.HasPrefix(p.Name, family) {
			prefix = family + "/" + rest
		}
		for _, name := range exported(t, dir) {
			if where[prefix+"."+name] == "" {
				t.Errorf("no heading \"### `%s.%s`\" in docs/reference for the exported %s.%s of %s", prefix, name, p.Name, name, dir)
			}
		}
	}
	if n < 20 {
		t.Fatalf("found %d module packages: the walk is wrong", n)
	}
}

const indexStart, indexEnd = "<!-- every heading: written by go test -run TestTheReferenceListsEveryHeadingOnce -update -->", "<!-- end of every heading -->"

func TestTheReferenceListsEveryHeadingOnce(t *testing.T) {
	path := filepath.FromSlash("docs/reference/README.md")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i, j := strings.Index(s, indexStart), strings.Index(s, indexEnd)
	if i < 0 || j < i {
		t.Fatalf("docs/reference/README.md has no %q ... %q markers", indexStart, indexEnd)
	}
	_, index := referenceHeadings(t)
	want := indexStart + "\n\n" + strings.Join(index, "\n") + "\n\n"
	if s[i:j] == want {
		return
	}
	if *update {
		if err := os.WriteFile(path, []byte(s[:i]+want+s[j:]), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Error("docs/reference/README.md's list of headings is stale; run go test -run TestTheReferenceListsEveryHeadingOnce -update")
}

// A Go block marked to compile, and how: "compiles" is a whole file; "compiles: decls" is
// top-level declarations, joined with the page's earlier decls blocks into one file; "compiles:
// body" is statements, run inside a function that has app (*bites.App) and ctx in scope and that
// sees the page's decls. Imports are added for the packages a block names.
type snippet struct {
	page string
	line int // the line of the block's first line of code
	mode string
	code string
}

var compilesRe = regexp.MustCompile(`^<!--\s*compiles(?::\s*(decls|body))?\s*-->$`)

func snippets(t *testing.T) []snippet {
	var out []snippet
	files := []string{"README.md", "docs/README.md"}
	for _, g := range []string{"docs/guide/*.md", "docs/reference/*.md", "docs/design/*.md"} {
		f, _ := filepath.Glob(filepath.FromSlash(g))
		for _, x := range f {
			files = append(files, filepath.ToSlash(x))
		}
	}
	for _, path := range files {
		if _, err := os.Stat(filepath.FromSlash(path)); err != nil {
			continue
		}
		p := readPage(t, path)
		for i := 0; i < len(p.lines); i++ {
			m := compilesRe.FindStringSubmatch(strings.TrimSpace(p.lines[i]))
			if m == nil {
				continue
			}
			j := i + 1
			for j < len(p.lines) && strings.TrimSpace(p.lines[j]) == "" {
				j++
			}
			if j >= len(p.lines) || strings.TrimSpace(p.lines[j]) != "```go" {
				t.Errorf("%s:%d: a compiles mark is followed by a ```go block", path, i+1)
				continue
			}
			k := j + 1
			for k < len(p.lines) && strings.TrimSpace(p.lines[k]) != "```" {
				k++
			}
			mode := m[1]
			if mode == "" {
				mode = "file"
			}
			out = append(out, snippet{page: path, line: j + 2, mode: mode, code: strings.Join(p.lines[j+1:k], "\n")})
			i = k
		}
	}
	return out
}

// importPaths are the packages a snippet may name without importing them.
var importPaths = map[string]string{
	"bites": "github.com/nevindra/bites", "bitetest": "github.com/nevindra/bites/bitetest", "idempotency": "github.com/nevindra/bites/idempotency", "stdhttp": "github.com/nevindra/bites/stdhttp", "limit": "github.com/nevindra/bites/limit", "realtime": "github.com/nevindra/bites/realtime", "http": "net/http",
	"session": "github.com/nevindra/bites/session", "seal": "github.com/nevindra/bites/seal", "middleware": "github.com/nevindra/bites/middleware", "job": "github.com/nevindra/bites/job", "observe": "github.com/nevindra/bites/observe",
	"bytes": "bytes", "context": "context", "crypto/tls": "crypto/tls", "tls": "crypto/tls", "errors": "errors",
	"fmt": "fmt", "fs": "io/fs", "io": "io", "json": "encoding/json", "log": "log", "slog": "log/slog",
	"net": "net", "os": "os", "signal": "os/signal", "slices": "slices", "strconv": "strconv",
	"strings": "strings", "sync": "sync", "syscall": "syscall", "testing": "testing", "time": "time",
	"embed": "embed", "atomic": "sync/atomic", "rand": "math/rand/v2", "sql": "database/sql", "x509": "crypto/x509",
	"mime": "mime", "path": "path", "httptest": "net/http/httptest", "math": "math",
	"netip": "net/netip", "url": "net/url", "template": "html/template", "uuid": "uuid", "subtle": "crypto/subtle", "sha256": "crypto/sha256", "hex": "encoding/hex", "hmac": "crypto/hmac",
	"xml": "encoding/xml",
}

var selectorRe = regexp.MustCompile(`\b([a-z][a-z0-9]*)\.[A-Za-z_]`)

// quotedRe is an interpreted string literal; a selector inside one ("path.id") names no package.
var quotedRe = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"`)

// commentRe is a line comment; a selector inside one names no package either.
var commentRe = regexp.MustCompile(`//[^\n]*`)

func importsFor(code string) string {
	used := map[string]bool{}
	for _, m := range selectorRe.FindAllStringSubmatch(commentRe.ReplaceAllString(quotedRe.ReplaceAllString(code, `""`), ""), -1) {
		if p, ok := importPaths[m[1]]; ok && m[1] != "crypto/tls" {
			used[p] = true
		}
	}
	paths := make([]string, 0, len(used))
	for p := range used {
		paths = append(paths, strconv.Quote(p))
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return ""
	}
	return "import (\n" + strings.Join(paths, "\n") + "\n)\n"
}

func TestEveryGoBlockMarkedCompilesCompiles(t *testing.T) {
	all := snippets(t)
	if len(all) == 0 {
		t.Skip("no block is marked compiles")
	}
	if testing.Short() {
		t.Skip("compiling the guide's blocks runs the go command")
	}
	root, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, s string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module snippets\n\ngo 1.27\n\nrequire github.com/nevindra/bites v0.0.0\n\nreplace github.com/nevindra/bites => "+root+"\n")
	// A page's decls and bodies are one package; each whole-file block is a package of its own.
	type pkg struct {
		decls, bodies strings.Builder
	}
	pages := map[string]*pkg{}
	var order []string
	pkgName := func(page string, i int) string {
		s := strings.NewReplacer("/", "_", ".", "_", "-", "_").Replace(strings.TrimSuffix(page, ".md"))
		if i >= 0 {
			s += "_" + strconv.Itoa(i)
		}
		return strings.ToLower(s)
	}
	for i, s := range all {
		lineDir := "//line " + filepath.Join(root, filepath.FromSlash(s.page)) + ":" + strconv.Itoa(s.line) + "\n"
		switch s.mode {
		case "file":
			code := s.code
			if !strings.HasPrefix(strings.TrimSpace(code), "package ") {
				t.Errorf("%s:%d: a block marked compiles is a whole file with its package clause; mark statements \"compiles: body\" and declarations \"compiles: decls\"", s.page, s.line)
				continue
			}
			pkgLine, rest, _ := strings.Cut(code, "\n")
			hasImports := strings.Contains(rest, "import ")
			imp := ""
			if !hasImports {
				imp = importsFor(rest)
			}
			// The package clause stays first; the line directive maps what follows to the page. A test
			// package is written as a test file, so that it is run as well as compiled (ADR 0050).
			file := "main.go"
			if strings.HasSuffix(strings.TrimSpace(strings.TrimPrefix(pkgLine, "package ")), "_test") {
				file = "main_test.go"
			}
			write(filepath.Join(pkgName(s.page, i), file), pkgLine+"\n"+imp+"//line "+filepath.Join(root, filepath.FromSlash(s.page))+":"+strconv.Itoa(s.line+1)+"\n"+rest+"\n")
		case "decls", "body":
			p := pages[s.page]
			if p == nil {
				p = &pkg{}
				pages[s.page] = p
				order = append(order, s.page)
			}
			if s.mode == "decls" {
				p.decls.WriteString(lineDir + s.code + "\n")
			} else {
				fmt.Fprintf(&p.bodies, "func _(app *bites.App, ctx context.Context) {\n_, _ = app, ctx\n{\n%s%s\n}\n}\n", lineDir, s.code)
			}
		}
	}
	for _, page := range order {
		p := pages[page]
		body := p.decls.String() + p.bodies.String()
		src := "package " + pkgName(page, -1) + "\n\n" + importsFor(body+" bites.X context.X") +
			"var _ = bites.New\nvar _ context.Context\n\n" + body
		write(filepath.Join(pkgName(page, -1), "page.go"), src)
	}
	// go test vets each package before it runs it, and runs the blocks that are test packages, so
	// an example test in a page that compiles but fails is caught too.
	cmd := exec.Command("go", "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	out, err := cmd.CombinedOutput()
	if err == nil {
		return
	}
	// Report each problem against its page, so a page's author can run only their own.
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	reported := false
	for sc.Scan() {
		l := strings.TrimPrefix(strings.ReplaceAll(sc.Text(), root+string(filepath.Separator), ""), "vet: ")
		if strings.Contains(l, ".md:") {
			t.Error(filepath.ToSlash(l))
			reported = true
		}
	}
	if !reported {
		t.Errorf("go test of the docs' blocks failed:\n%s", out)
	}
}

// aliasTypes is every alias the root package declares. The value types an application holds (Opt,
// Null, RawJSON, Date, ULID, the constraint types, Clock, NamingPolicy, JSONSchema) are types of
// the root package, whose methods go doc lists; what is left is the realtime engine's types and
// the codec's error, and Timer, which names an interface literal go doc prints whole.
var aliasTypes = map[string]reflect.Type{
	"Timer":           reflect.TypeFor[bites.Timer](),
	"ServerOnlyError": reflect.TypeFor[bites.ServerOnlyError](),
	"CloseCause":      reflect.TypeFor[bites.CloseCause](),
	"SendOnly":        reflect.TypeFor[bites.SendOnly](),
}

// go doc shows an alias with its own doc comment only, never the methods and fields of the type
// it names, so an agent reading go doc bites.Date would not learn Date.Sub exists. The comment
// names each of them instead, and this holds it to the type.
func TestTheDocCommentOfEveryAliasNamesEachMethodAndFieldOfItsType(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	seen := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.TYPE {
				continue
			}
			for _, sp := range g.Specs {
				ts := sp.(*ast.TypeSpec)
				if !ts.Assign.IsValid() || !ts.Name.IsExported() {
					continue
				}
				name := ts.Name.Name
				seen[name] = true
				typ, ok := aliasTypes[name]
				if !ok {
					t.Errorf("%s: the alias %s is not in aliasTypes: add it, so its doc comment is checked", f, name)
					continue
				}
				doc := ts.Doc.Text()
				if doc == "" {
					doc = g.Doc.Text()
				}
				for _, m := range members(typ) {
					if !regexp.MustCompile(`\b` + m + `\b`).MatchString(doc) {
						t.Errorf("%s: the doc comment of %s does not name %s, which go doc will not show through the alias", f, name, m)
					}
				}
			}
		}
	}
	for name := range aliasTypes {
		if !seen[name] {
			t.Errorf("aliasTypes names %s, which is no longer an alias of the package", name)
		}
	}
}

// go doc shows a declaration with the comment attached to it. A declaration put between a comment and
// the one it was written for takes the comment away, and the name is then documented by nothing.
func TestEveryExportedDeclarationHasItsOwnDocCommentThatStartsWithItsName(t *testing.T) {
	checked := 0
	for _, dir := range surfacePackages(t) {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			for _, bad := range undocumented(t, f, nil, &checked) {
				t.Error(bad)
			}
		}
	}
	if checked < 1000 {
		t.Errorf("checked %d declarations, which is not the exported surface", checked)
	}
}

func TestADeclarationThatTookAnotherOnesCommentIsReported(t *testing.T) {
	n := 0
	got := undocumented(t, "x.go", "package x\n\n// Serve answers.\ntype hook interface{}\n\nfunc Serve() {}\n\n// Name is wrong.\nfunc Route() {}\n\n// A Store keeps.\ntype Store int\n", &n)
	want := []string{
		"x.go:4: the comment above hook is about Serve: a declaration was put between them, move it",
		"x.go:6: Serve has no doc comment",
		`x.go:9: the doc comment of Route starts with "Name": start it with Route`,
	}
	if n != 3 || !slices.Equal(got, want) {
		t.Fatalf("checked %d:\n%s\nwant 3:\n%s", n, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// undocumented lists the exported declarations of one file with no comment of their own or one that
// starts with another word, and the unexported ones that hold the comment of an exported name. A
// constant or variable of a group may have its comment on the group.
func undocumented(t *testing.T, name string, src any, checked *int) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	exportedHere := map[string]bool{}
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Recv == nil && f.Name.IsExported() {
			exportedHere[f.Name.Name] = true
		} else if g, ok := d.(*ast.GenDecl); ok {
			for _, sp := range g.Specs {
				if ts, ok := sp.(*ast.TypeSpec); ok && ts.Name.IsExported() {
					exportedHere[ts.Name.Name] = true
				}
			}
		}
	}
	var out []string
	check := func(id *ast.Ident, doc string) {
		at := fmt.Sprintf("%s:%d", name, fset.Position(id.Pos()).Line)
		words := strings.Fields(doc)
		if len(words) > 1 && words[0] != id.Name && slices.Contains([]string{"A", "An", "The"}, words[0]) {
			words = words[1:]
		}
		first := ""
		if len(words) > 0 {
			first = strings.TrimRight(words[0], ",.:;'s")
			if words[0] == id.Name || strings.TrimRight(words[0], ",.:;") == id.Name {
				first = id.Name
			}
		}
		if !id.IsExported() {
			if exportedHere[first] && first != id.Name {
				out = append(out, fmt.Sprintf("%s: the comment above %s is about %s: a declaration was put between them, move it", at, id.Name, first))
			}
			return
		}
		*checked++
		switch {
		case first == "" && slices.Contains([]string{"Error", "String", "Is", "Unwrap"}, id.Name):
			// The method of a standard interface, which says what it does.
		case first == "":
			out = append(out, fmt.Sprintf("%s: %s has no doc comment", at, id.Name))
		case first != id.Name:
			out = append(out, fmt.Sprintf("%s: the doc comment of %s starts with %q: start it with %s", at, id.Name, words[0], id.Name))
		}
	}
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv != nil && !ast.IsExported(receiverName(d.Recv.List[0].Type)) {
				continue
			}
			check(d.Name, d.Doc.Text())
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				switch sp := sp.(type) {
				case *ast.TypeSpec:
					doc := sp.Doc.Text()
					if doc == "" {
						doc = d.Doc.Text()
					}
					check(sp.Name, doc)
				case *ast.ValueSpec:
					if len(sp.Names) == 1 && sp.Doc != nil {
						check(sp.Names[0], sp.Doc.Text())
					} else if !d.Lparen.IsValid() && len(sp.Names) == 1 {
						check(sp.Names[0], d.Doc.Text())
					} else if d.Doc == nil && sp.Doc == nil && sp.Comment == nil && sp.Names[0].IsExported() {
						out = append(out, fmt.Sprintf("%s:%d: %s has no doc comment, and neither has its group", name, fset.Position(sp.Pos()).Line, sp.Names[0].Name))
					}
				}
			}
		}
	}
	return out
}

// members is the exported methods of t and *t and the exported fields of a struct t.
func members(t reflect.Type) []string {
	var out []string
	mt := t
	if t.Kind() != reflect.Interface {
		mt = reflect.PointerTo(t)
	}
	for i := range mt.NumMethod() {
		out = append(out, mt.Method(i).Name)
	}
	if t.Kind() == reflect.Struct {
		for i := range t.NumField() {
			if f := t.Field(i); f.IsExported() {
				out = append(out, f.Name)
			}
		}
	}
	return out
}

// ADR 0006 and ADR 0019: the core never imports net/http, and nothing outside the standard library.
func TestTheCoreNeverImportsNetHTTPOrAnythingOutsideTheStandardLibrary(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Skip(err)
	}
	for _, p := range strings.Fields(string(out)) {
		if !strings.HasPrefix(p, "github.com/nevindra/bites") {
			t.Errorf("the core depends on %s", p)
		}
	}
	std, _ := exec.Command("go", "list", "-deps", ".").Output()
	for _, p := range strings.Fields(string(std)) {
		if p == "net/http" {
			t.Error("the core depends on net/http")
		}
	}
}
