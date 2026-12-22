package bites_test

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"maps"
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
// top-level declarations, joined with the page's other decls blocks into one file; "compiles:
// body" is statements, run inside a function that has app (*bites.App), ctx and err in scope and
// that sees the page's decls. "compiles: body returns (bites.NoContent, error)" gives that function
// the results the statements return. A name in parentheses, "compiles: decls(feed)", puts the
// block in a package of its own, which sees the page's unnamed decls and no other group, so that a
// page can show two ways to write one method. Imports are added for the packages a block names, and
// a block may write its own import declarations first.
//
// What a block names and does not declare (a pool, a mailer, a row type the page leaves out) is
// declared on a line of its own that no reader sees: <!-- compiles-with: var pool *pg.Pool -->,
// or <!-- compiles-with(feed): ... --> for one group.
type snippet struct {
	page    string
	line    int // the line of the block's first line of code
	mode    string
	group   string
	returns string
	code    string
}

var (
	compilesRe     = regexp.MustCompile(`^<!--\s*compiles(?::\s*(decls|body)(?:\(([a-z0-9]+)\))?(?:\s+returns\s+(.+?))?)?\s*-->$`)
	compilesWithRe = regexp.MustCompile(`^<!--\s*compiles-with(?:\(([a-z0-9]+)\))?:\s*(.+?)\s*-->$`)
)

// snippets reads the marked blocks and the stand-in lines, which are snippets of mode "with".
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
			trim := strings.TrimSpace(p.lines[i])
			if w := compilesWithRe.FindStringSubmatch(trim); w != nil {
				out = append(out, snippet{page: path, line: i + 1, mode: "with", group: w[1], code: w[2]})
				continue
			}
			m := compilesRe.FindStringSubmatch(trim)
			if m == nil {
				if strings.HasPrefix(trim, "<!-- compiles") {
					t.Errorf("%s:%d: a mark no test reads: %s", path, i+1, trim)
				}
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
			out = append(out, snippet{page: path, line: j + 2, mode: mode, group: m[2], returns: m[3], code: strings.Join(p.lines[j+1:k], "\n")})
			i = k
		}
	}
	return out
}

// importPaths are the packages a snippet may name without importing them. A value of two words is
// an alias and a path. The modules under modules/ are here too: the snippets are built in a
// workspace that holds them.
var importPaths = map[string]string{
	"bites": "github.com/nevindra/bites", "bitetest": "github.com/nevindra/bites/bitetest", "idempotency": "github.com/nevindra/bites/idempotency", "stdhttp": "github.com/nevindra/bites/stdhttp", "limit": "github.com/nevindra/bites/limit", "realtime": "github.com/nevindra/bites/realtime", "http": "net/http",
	"session": "github.com/nevindra/bites/session", "seal": "github.com/nevindra/bites/seal", "middleware": "github.com/nevindra/bites/middleware", "job": "github.com/nevindra/bites/job", "observe": "github.com/nevindra/bites/observe",
	"cache": "github.com/nevindra/bites/cache", "storage": "github.com/nevindra/bites/storage", "docsui": "github.com/nevindra/bites/docsui", "jwt": "github.com/nevindra/bites/jwt", "jwttest": "github.com/nevindra/bites/jwt/jwttest",
	"httpclient": "github.com/nevindra/bites/httpclient", "httpclienttest": "github.com/nevindra/bites/httpclient/httpclienttest", "migrate": "github.com/nevindra/bites/migrate",

	"pg": "github.com/nevindra/bites/modules/pg", "pgtest": "github.com/nevindra/bites/modules/pg/pgtest", "notify": "github.com/nevindra/bites/modules/pg/notify",
	"jobs": "github.com/nevindra/bites/modules/pg/jobs", "jobstest": "github.com/nevindra/bites/modules/pg/jobs/jobstest", "pgjobs": "pgjobs github.com/nevindra/bites/modules/pg/jobs",
	"pgsession": "pgsession github.com/nevindra/bites/modules/pg/session", "pgcache": "pgcache github.com/nevindra/bites/modules/pg/cache", "pgmigrate": "pgmigrate github.com/nevindra/bites/modules/pg/migrate",
	"pgidempotency": "pgidempotency github.com/nevindra/bites/modules/pg/idempotency", "pgratelimit": "pgratelimit github.com/nevindra/bites/modules/pg/ratelimit",
	"sqlite": "github.com/nevindra/bites/modules/sqlite", "sqlitetest": "github.com/nevindra/bites/modules/sqlite/sqlitetest",
	"sqlitejobs": "sqlitejobs github.com/nevindra/bites/modules/sqlite/jobs", "sqlitesession": "sqlitesession github.com/nevindra/bites/modules/sqlite/session",
	"redis": "github.com/redis/go-redis/v9", "rediscache": "rediscache github.com/nevindra/bites/modules/redis/cache", "redisidempotency": "redisidempotency github.com/nevindra/bites/modules/redis/idempotency",
	"redissession": "redissession github.com/nevindra/bites/modules/redis/session", "redisratelimit": "redisratelimit github.com/nevindra/bites/modules/redis/ratelimit", "broker": "github.com/nevindra/bites/modules/redis/broker",
	"natsbroker": "github.com/nevindra/bites/modules/natsbroker", "config": "github.com/nevindra/bites/modules/config", "auth": "github.com/nevindra/bites/modules/auth", "password": "github.com/nevindra/bites/modules/auth/password",
	"otelbites": "otelbites github.com/nevindra/bites/modules/otel", "otelpg": "github.com/nevindra/bites/modules/otelpg", "grpcbites": "github.com/nevindra/bites/modules/grpcbites",
	"brotli": "github.com/nevindra/bites/modules/brotli", "zstd": "github.com/nevindra/bites/modules/zstd",
	"pgx": "github.com/jackc/pgx/v5", "pgconn": "github.com/jackc/pgx/v5/pgconn", "pgtype": "github.com/jackc/pgx/v5/pgtype", "pgxpool": "github.com/jackc/pgx/v5/pgxpool",

	"bytes": "bytes", "context": "context", "crypto/tls": "crypto/tls", "tls": "crypto/tls", "errors": "errors",
	"fmt": "fmt", "fs": "io/fs", "io": "io", "json": "encoding/json", "log": "log", "slog": "log/slog",
	"net": "net", "os": "os", "signal": "os/signal", "slices": "slices", "strconv": "strconv",
	"strings": "strings", "sync": "sync", "syscall": "syscall", "testing": "testing", "time": "time",
	"embed": "embed", "atomic": "sync/atomic", "rand": "math/rand/v2", "sql": "database/sql", "x509": "crypto/x509",
	"mime": "mime", "path": "path", "httptest": "net/http/httptest", "math": "math",
	"netip": "net/netip", "url": "net/url", "template": "html/template", "uuid": "uuid", "subtle": "crypto/subtle", "sha256": "crypto/sha256", "hex": "encoding/hex", "hmac": "crypto/hmac",
	"xml": "encoding/xml", "exec": "os/exec", "fstest": "testing/fstest",

	"autocert": "golang.org/x/crypto/acme/autocert", "acme": "golang.org/x/crypto/acme",
	"trace": "go.opentelemetry.io/otel/trace", "sdktrace": "sdktrace go.opentelemetry.io/otel/sdk/trace",
}

// selectorRe is a name before a dot that is not itself after one (h.cache.Get names no package).
var selectorRe = regexp.MustCompile(`(?:^|[^.A-Za-z0-9_])([a-z][a-z0-9]*)\.[A-Za-z_]`)

// quotedRe is an interpreted or raw string literal; a selector inside one ("path.id") names no
// package.
var quotedRe = regexp.MustCompile("\"(?:[^\"\\\\\\n]|\\\\.)*\"|`[^`]*`")

// commentRe is a line comment; a selector inside one names no package either.
var commentRe = regexp.MustCompile(`//[^\n]*`)

var embedRe = regexp.MustCompile(`(?m)^//go:embed (.+)$`)

// declaredRe is a name the code declares: a variable, a parameter of a type of this package or a
// short declaration.
var declaredRe = regexp.MustCompile(`\bvar ([a-z][a-zA-Z0-9]*)\b|\b([a-z][a-zA-Z0-9]*)(?:, [a-zA-Z0-9_]+)* :?= |[(,] *([a-z][a-zA-Z0-9]*) \*?(?:[a-z0-9]+\.)?[A-Z]`)

// useAll is a line "_ = name" for every variable the statements declare at their top, so that a
// block may show a value it leaves to the reader's next line without the compiler refusing it.
func useAll(stmts string) string {
	f, err := parser.ParseFile(token.NewFileSet(), "", "package p\nfunc _() {\n"+stmts+"\n}", 0)
	if err != nil {
		return "" // the build reports it, at the page's line
	}
	var b strings.Builder
	use := func(e ast.Expr) {
		if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
			fmt.Fprintf(&b, "_ = %s\n", id.Name)
		}
	}
	for _, st := range f.Decls[0].(*ast.FuncDecl).Body.List {
		switch st := st.(type) {
		case *ast.AssignStmt:
			if st.Tok == token.DEFINE {
				for _, e := range st.Lhs {
					use(e)
				}
			}
		case *ast.DeclStmt:
			for _, spec := range st.Decl.(*ast.GenDecl).Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					for _, id := range v.Names {
						use(id)
					}
				}
			}
		}
	}
	return b.String()
}

// importDeclRe is an import declaration a block writes itself.
var importDeclRe = regexp.MustCompile(`(?m)^import (?:\(\n(?:.*\n)*?\)|[^\n(]+)$`)

// splitImports takes a block's own import declarations out, leaving as many empty lines, so that
// the lines of what is left still name the page's.
func splitImports(code string) (specs []string, rest string) {
	rest = importDeclRe.ReplaceAllStringFunc(code, func(decl string) string {
		body := strings.TrimPrefix(decl, "import ")
		body = strings.TrimSuffix(strings.TrimPrefix(body, "("), ")")
		for _, l := range strings.Split(body, "\n") {
			if l, _, _ = strings.Cut(l, "//"); strings.TrimSpace(l) != "" {
				specs = append(specs, strings.TrimSpace(l))
			}
		}
		return strings.Repeat("\n", strings.Count(decl, "\n"))
	})
	return specs, rest
}

// importsFor is the import declaration of code: the specs it wrote itself, and one for every
// other package it names.
func importsFor(code string, own ...string) string {
	specs := map[string]bool{}
	names, paths := map[string]bool{}, map[string]bool{}
	for _, s := range own {
		specs[s] = true
		f := strings.Fields(s)
		p, _ := strconv.Unquote(f[len(f)-1])
		paths[p] = true
		if len(f) == 2 {
			names[f[0]] = true
		}
	}
	bare := commentRe.ReplaceAllString(quotedRe.ReplaceAllString(code, `""`), "")
	// A name the code declares itself is its own, as a variable called cache is not the package.
	for _, m := range declaredRe.FindAllStringSubmatch(bare, -1) {
		names[m[1]+m[2]+m[3]] = true
	}
	for _, m := range selectorRe.FindAllStringSubmatch(bare, -1) {
		v, ok := importPaths[m[1]]
		if !ok || names[m[1]] {
			continue
		}
		alias, p, two := strings.Cut(v, " ")
		if !two {
			alias, p = "", v
		}
		if paths[p] {
			continue
		}
		specs[strings.TrimSpace(alias+" "+strconv.Quote(p))] = true
	}
	if len(specs) == 0 {
		return ""
	}
	return "import (\n" + strings.Join(slices.Sorted(maps.Keys(specs)), "\n") + "\n)\n"
}

// snippetWorkspace writes a go.work of the snippets' module, the core and every module under
// modules/, so that a block may import any of them at the versions this tree builds.
func snippetWorkspace(t *testing.T, root, dir string) string {
	t.Helper()
	work, err := os.ReadFile(filepath.Join(root, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	version := regexp.MustCompile(`(?m)^go .*$`).Find(work)
	mods, err := filepath.Glob(filepath.Join(root, "modules", "*", "go.mod"))
	if err != nil || len(mods) == 0 {
		t.Fatalf("no modules under modules/: %v", err)
	}
	s := string(version) + "\n\nuse (\n\t.\n\t" + strconv.Quote(root) + "\n"
	for _, m := range mods {
		s += "\t" + strconv.Quote(filepath.Dir(m)) + "\n"
	}
	return s + ")\n"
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
	write("go.mod", "module snippets\n\ngo 1.27\n")
	write("go.work", snippetWorkspace(t, root, dir))
	// A page's decls and bodies are one package, and so are those of each group of it; each
	// whole-file block is a package of its own.
	type pkg struct {
		decls, bodies strings.Builder
		// The imports the two wrote themselves: a group takes the declarations' and not the bodies'.
		declImports, bodyImports []string
	}
	type key struct{ page, group string }
	pages := map[key]*pkg{}
	var order []key
	at := func(page, group string) *pkg {
		k := key{page, group}
		if pages[k] == nil {
			pages[k] = &pkg{}
			order = append(order, k)
		}
		return pages[k]
	}
	pkgName := func(page, suffix string) string {
		s := strings.NewReplacer("/", "_", ".", "_", "-", "_").Replace(strings.TrimSuffix(page, ".md"))
		if suffix != "" {
			s += "_" + suffix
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
			imp := ""
			if !strings.Contains(rest, "import ") {
				imp = importsFor(rest)
			}
			// The package clause stays first; the line directive maps what follows to the page. A test
			// package is written as a test file, so that it is run as well as compiled (ADR 0050).
			file := "main.go"
			if strings.HasSuffix(strings.TrimSpace(strings.TrimPrefix(pkgLine, "package ")), "_test") {
				file = "main_test.go"
			}
			write(filepath.Join(pkgName(s.page, strconv.Itoa(i)), file), pkgLine+"\n"+imp+"//line "+filepath.Join(root, filepath.FromSlash(s.page))+":"+strconv.Itoa(s.line+1)+"\n"+rest+"\n")
		case "decls", "with":
			p := at(s.page, s.group)
			specs, rest := splitImports(s.code)
			p.declImports = append(p.declImports, specs...)
			p.decls.WriteString(lineDir + rest + "\n")
		case "body":
			p := at(s.page, s.group)
			specs, rest := splitImports(s.code)
			p.bodyImports = append(p.bodyImports, specs...)
			results, end := "(err error)", "\nreturn\n"
			if s.returns != "" {
				results, end = s.returns, "\npanic(0)\n"
			}
			fmt.Fprintf(&p.bodies, "func _(app *bites.App, ctx context.Context) %s {\n_, _ = app, ctx\n{\n%s%s\n%s}%s}\n", results, lineDir, rest, useAll(rest), end)
		}
	}
	for _, k := range order {
		p := pages[k]
		decls, bodies, imports := p.decls.String(), p.bodies.String(), slices.Concat(p.declImports, p.bodyImports)
		if base := pages[key{k.page, ""}]; k.group != "" && base != nil {
			decls, imports = base.decls.String()+decls, append(imports, base.declImports...)
		}
		name := pkgName(k.page, k.group)
		body := decls + bodies
		// A //go:embed line needs a file to embed, so one is written for each of its patterns.
		for _, m := range embedRe.FindAllStringSubmatch(body, -1) {
			for _, pattern := range strings.Fields(m[1]) {
				file := strings.ReplaceAll(pattern, "*", "x")
				if file == pattern {
					file = pattern + "/x.txt"
				}
				write(filepath.Join(name, filepath.FromSlash(file)), "")
			}
		}
		src := "package " + name + "\n\n" + importsFor(body+"\nbites.X context.X", imports...) +
			"var _ = bites.New\nvar _ context.Context\n\n" + body
		write(filepath.Join(name, "page.go"), src)
	}
	// go test vets each package before it runs it, and runs the blocks that are test packages, so
	// an example test in a page that compiles but fails is caught too.
	cmd := exec.Command("go", "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK="+filepath.Join(dir, "go.work"), "GOFLAGS=")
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

var testFileRe = regexp.MustCompile(`[A-Za-z0-9_./-]*[A-Za-z0-9]_test\.go`)

// A page that says a number or a rule is held by a test names the file it is in, and a reader has
// to find it there. The guide is left out, since its test files are the reader's own; so are the
// files `bites new` writes into an application, and a probe named under docs/research.
func TestEveryTestFileTheDocsNameExists(t *testing.T) {
	have := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			have[strings.TrimSuffix(d.Name(), ".tmpl")] = true
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range proseFiles(t) {
		if strings.HasPrefix(path, "docs/guide/") {
			continue
		}
		for i, l := range readPage(t, path).lines {
			for _, name := range testFileRe.FindAllString(l, -1) {
				if !have[filepath.Base(name)] && !strings.Contains(name, "docs/research/") {
					t.Errorf("%s:%d: %s is no file of this repository: name the file that holds the test now", path, i+1, name)
				}
			}
		}
	}
}

// quotedMessageRe is a code span of a module's page that quotes a message: "pg/jobs: ...",
// "config.Load[Config]: ...".
var quotedMessageRe = regexp.MustCompile(`^[a-z][a-z0-9/.]*(\.[A-Z]\w*)?(\[\w+\])?: `)

var (
	verbRe = regexp.MustCompile(`%[-+# 0-9.*\[\]]*[a-zA-Z]`)
	holeRe = regexp.MustCompile(`<[^<>]*>|\.\.\.`)
)

// A message a module's page quotes is one the module can say. A quote holds values of its example,
// so it is matched against the string literals of the module and of the core with their verbs as
// holes, and it fails when they hold under 35% of its text: a message that was removed or reworded
// is far under that. A wording this is too coarse for is held by a test in the module itself.
func TestEveryMessageTheModulePagesQuoteIsInTheModuleSource(t *testing.T) {
	goFiles := func(root string, skip ...string) (out []string) {
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				t.Fatal(err)
			}
			p = filepath.ToSlash(p)
			if d.IsDir() && slices.Contains(skip, p) {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
				out = append(out, p)
			}
			return nil
		})
		return out
	}
	// internal/vet names the rules that are no longer read, which no module says.
	core := templates(t, goFiles(".", "modules", "cmd", "examples", "specs", "bench", "docs", "testdata", "internal/vet", "internal/site"))
	where, _ := referenceHeadings(t)
	pages := map[string]string{} // page to the module that documents it
	for _, dir := range surfacePackages(t) {
		if !strings.HasPrefix(dir, "modules/") {
			continue
		}
		p, err := surfaceContext().ImportDir(dir, 0)
		if err != nil {
			t.Fatal(err)
		}
		prefix := p.Name
		family, rest, nested := strings.Cut(strings.TrimPrefix(dir, "modules/"), "/")
		if nested && rest != "" && family != "auth" && !strings.HasPrefix(p.Name, family) {
			prefix = family + "/" + rest
		}
		for _, n := range exported(t, dir) {
			if page := where[prefix+"."+n]; page != "" {
				pages[page] = "modules/" + family
				break
			}
		}
	}
	checked := 0
	for page, module := range pages {
		said := append(templates(t, goFiles(module)), core...)
		eachProseLine(readPage(t, "docs/reference/"+page), func(n int, l string) {
			for _, m := range codeSpans.FindAllStringSubmatch(l, -1) {
				if s := m[1]; quotedMessageRe.MatchString(s) && len(strings.Fields(s)) >= 7 {
					checked++
					if c := coverage(s, said); c < 0.35 {
						t.Errorf("docs/reference/%s:%d: %s says no such message (%.0f%% of it is in a string literal): copy it from the code\n%s", page, n, module, 100*c, s)
					}
				}
			}
		})
	}
	if checked < 50 {
		t.Errorf("checked %d quoted messages: the walk is wrong", checked)
	}
}

// templates is the literal parts of each string literal of the files, split at its verbs and lines.
func templates(t *testing.T, files []string) (out [][]string) {
	t.Helper()
	fset := token.NewFileSet()
	for _, f := range files {
		file, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
				s, _ := strconv.Unquote(l.Value)
				out = append(out, verbRe.Split(strings.ReplaceAll(s, "\n", "%s"), -1))
			}
			return true
		})
	}
	return out
}

// coverage is the share of s, its holes left out, that the templates hold: the parts of a template
// found in s in their order count when they are 16 bytes or more together.
func coverage(s string, templates [][]string) float64 {
	held := make([]bool, len(s))
	for _, parts := range templates {
		at, total := 0, 0
		var spans [][2]int
		for _, p := range parts {
			p = strings.Trim(strings.ReplaceAll(p, "%%", "%"), " :;,.()")
			if p == "" {
				continue
			}
			i := strings.Index(s[at:], p)
			if i < 0 {
				// A quote cut off with "..." holds only the start of a part.
				for k := len(p); k >= 8; k-- {
					if j := strings.Index(s[at:], p[:k]+" ..."); j >= 0 {
						spans, total = append(spans, [2]int{at + j, at + j + k}), total+k
						break
					}
				}
				break
			}
			spans, total = append(spans, [2]int{at + i, at + i + len(p)}), total+len(p)
			at += i + len(p)
		}
		if total >= 16 {
			for _, sp := range spans {
				for i := sp[0]; i < sp[1]; i++ {
					held[i] = true
				}
			}
		}
	}
	for _, h := range holeRe.FindAllStringIndex(s, -1) {
		for i := h[0]; i < h[1]; i++ {
			held[i] = false
		}
		s = s[:h[0]] + strings.Repeat("\x00", h[1]-h[0]) + s[h[1]:]
	}
	n, m := 0, 0
	for i := range len(s) {
		if s[i] != 0 {
			m++
			if held[i] {
				n++
			}
		}
	}
	return float64(n) / float64(max(m, 1))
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

// gofmtLines is a block's lines and the lines gofmt writes for it. A block that writes imports
// before statements is no file gofmt reads, so its imports are held apart and only what follows
// them is compared.
func gofmtLines(code string) (have, want []string, err error) {
	out, err := format.Source([]byte(code))
	if err != nil {
		if specs, rest := splitImports(code); len(specs) > 0 {
			code = strings.TrimLeft(rest, "\n")
			out, err = format.Source([]byte(code))
		}
	}
	if err != nil {
		return nil, nil, err
	}
	return strings.Split(code, "\n"), strings.Split(strings.TrimRight(string(out), "\n"), "\n"), nil
}

// A marked block is code a reader pastes, so it is written as gofmt writes it (ADR 0050).
func TestEveryGoBlockMarkedCompilesIsGofmtClean(t *testing.T) {
	for _, s := range snippets(t) {
		if s.mode == "with" {
			continue
		}
		have, want, err := gofmtLines(s.code)
		if err != nil {
			t.Errorf("%s:%d: gofmt cannot read the block: %v", s.page, s.line, err)
			continue
		}
		for i := range have {
			if i >= len(want) || have[i] != want[i] {
				w := ""
				if i < len(want) {
					w = want[i]
				}
				t.Errorf("%s:%d: the block is not gofmt-clean; gofmt writes %q", s.page, s.line+i, w)
				break
			}
		}
	}
}

var tableRuleRe = regexp.MustCompile(`^\|( *:?-{3,}:? *\|)+$`)

// tableCells counts the cells of one row of a Markdown table: a pipe written \| is a character.
func tableCells(row string) int {
	return strings.Count(strings.ReplaceAll(row, `\|`, ""), "|") - 1
}

func TestEveryRowOfADocsTableHasAsManyCellsAsItsHeader(t *testing.T) {
	p := readPage(t, "docs/README.md")
	want := 0
	for i, l := range p.lines {
		if !strings.HasPrefix(l, "|") {
			want = 0
			continue
		}
		if want == 0 {
			if i+1 >= len(p.lines) || !tableRuleRe.MatchString(p.lines[i+1]) {
				t.Errorf("%s:%d: a table has no rule under its header", p.path, i+1)
			}
			want = tableCells(l)
			continue
		}
		if got := tableCells(l); got != want {
			t.Errorf("%s:%d: a row of %d cells in a table of %d columns", p.path, i+1, got, want)
		}
	}
}

func TestTheGuideIndexListsEveryGuidePage(t *testing.T) {
	linked := map[string]bool{}
	for _, l := range readPage(t, "docs/guide/README.md").lines {
		for _, m := range linkRe.FindAllStringSubmatch(l, -1) {
			linked[m[1]] = true
		}
	}
	files, _ := filepath.Glob(filepath.FromSlash("docs/guide/*.md"))
	for _, f := range files {
		if name := filepath.Base(f); name != "README.md" && !linked["./"+name] {
			t.Errorf("docs/guide/README.md does not list %s", name)
		}
	}
}

var (
	// quotedRouteRe is the route label a refusal opens with.
	quotedRouteRe = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE|HEAD|WS|WebSocket) /\S*?: `)
	// quotedGoPathRe is a refusal that opens with a Go path instead of a route.
	quotedGoPathRe = regexp.MustCompile(`^\w+(\.\w+)+:? [a-z]|^\w+\.\w+\[[\w.]+\]: |^\w+ (is|holds|has) .{30,}`)
	formatVerbRe   = regexp.MustCompile(`%[-+# 0-9.*\[\]]*[a-zA-Z]`)
	// variableWordRe marks a word of a quoted message that is the reader's code and not the
	// framework's: a literal, a Go path, a name with a capital, a route.
	variableWordRe = regexp.MustCompile(`["\[\]{}()=*<>` + "`" + `0-9/]|\w\.\w|^[A-Z]`)
	clauseRe       = regexp.MustCompile(`[:;,?] |\.\.\.`)
)

// quotedMessages calls fn for every refusal a page quotes: a code span, or a line of a text
// block, that opens with a route label or a Go path.
func quotedMessages(p mdPage, fn func(n int, message string)) {
	fence := ""
	for i, l := range p.lines {
		trim := strings.TrimSpace(l)
		if strings.HasPrefix(trim, "```") {
			if fence == "" {
				fence = "block " + strings.TrimPrefix(trim, "```")
			} else {
				fence = ""
			}
			continue
		}
		if fence != "" {
			if fence == "block text" && quotedRouteRe.MatchString(l) {
				fn(i+1, trim)
			}
			continue
		}
		for rest := l; ; {
			open := strings.IndexByte(rest, '`')
			if open < 0 {
				break
			}
			n := 1
			for open+n < len(rest) && rest[open+n] == '`' {
				n++
			}
			rest = rest[open+n:]
			end := strings.Index(rest, strings.Repeat("`", n))
			if end < 0 {
				break
			}
			if span := strings.TrimSpace(rest[:end]); quotedRouteRe.MatchString(span) || quotedGoPathRe.MatchString(span) {
				fn(i+1, span)
			}
			rest = rest[end+n:]
		}
	}
}

// sourceText is every string literal of the Go files that are not tests, the pieces of a
// concatenation joined and each format verb written as \x01.
func sourceText(t *testing.T) string {
	t.Helper()
	var out strings.Builder
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "testdata" || n == "docs" || (n != "." && strings.HasPrefix(n, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var s scanner.Scanner
		fset := token.NewFileSet()
		s.Init(fset.AddFile(path, -1, len(src)), src, nil, 0)
		joined := false
		for {
			_, tok, lit := s.Scan()
			switch tok {
			case token.EOF:
				return nil
			case token.STRING:
				v, err := strconv.Unquote(lit)
				if err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
				if !joined {
					out.WriteByte(0)
				}
				out.WriteString(v)
				joined = false
			case token.ADD:
				joined = true
			default:
				joined = false
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return formatVerbRe.ReplaceAllString(out.String(), "\x01")
}

// saidBy reports whether source holds the words in a row, where one or two short stretches of
// them may be what a format verb fills in.
func saidBy(source string, words []string) bool {
	type span struct{ from, to int }
	var spans []span
	for i := range words {
		for j := i + 1; j <= min(len(words), i+3); j++ {
			spans = append(spans, span{i, j})
		}
	}
	try := func(filled ...span) bool {
		n := 0
		for _, f := range filled {
			n += f.to - f.from
		}
		if n >= len(words)-1 {
			return false
		}
		w := slices.Clone(words)
		for _, f := range slices.Backward(filled) {
			w = slices.Replace(w, f.from, f.to, "\x01")
		}
		return strings.Contains(source, strings.Join(w, " "))
	}
	if try() {
		return true
	}
	for _, a := range spans {
		if try(a) {
			return true
		}
		for _, b := range spans {
			if a.to < b.from && try(a, b) {
				return true
			}
		}
	}
	return false
}

// A page that quotes a refusal no code produces teaches a fix for a mistake that is no longer
// refused. Each message is cut into clauses, and every run of four words or more that is not the
// reader's own code must be in a string of the source.
func TestNoDocNamesAMessageNoSourceProduces(t *testing.T) {
	source := sourceText(t)
	for _, path := range layerPages(t) {
		quotedMessages(readPage(t, path), func(n int, message string) {
			body := quotedRouteRe.ReplaceAllString(message, "")
			// What follows is the text of the application's own function.
			body, _, _ = strings.Cut(body, "refused the route: ")
			for _, clause := range clauseRe.Split(body, -1) {
				var run []string
				for _, w := range append(strings.Fields(clause), "=") {
					if !variableWordRe.MatchString(w) {
						run = append(run, w)
						continue
					}
					if len(run) >= 4 && !saidBy(source, run) {
						t.Errorf("%s:%d: no source says %q, quoted as part of a refusal: quote what the code says, or drop the row", path, n, strings.Join(run, " "))
					}
					run = nil
				}
			}
		})
	}
}
