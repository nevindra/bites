package docsui_test

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/docsui"
	"github.com/nevindra/bites/middleware"
)

type user struct {
	ID int64 `json:"id"`
}

func start(t *testing.T, cfg docsui.Config) *bitetest.Client {
	t.Helper()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/users", func(context.Context, struct{}) (user, error) { return user{1}, nil })
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Users", Version: "1"})
	docsui.Mount(app.Public(), "/docs", cfg)
	return bitetest.New(t, app)
}

func TestThePageUnderTheDefaultSecurityHeadersStillLoadsItsPinnedCDNAssets(t *testing.T) {
	// ADR 0053: the defaults send Cross-Origin-Resource-Policy: same-site and no opener or
	// embedder policy, so the page may load the CDN's scripts, styles and fonts and the images the
	// API document names. Under "Cross-Origin-Embedder-Policy: require-corp" it would need the
	// CDN's own Cross-Origin-Resource-Policy: cross-origin (jsdelivr sends it) and every https image.
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Use(middleware.SecurityHeaders())
	docsui.Mount(app.Public(), "/docs", docsui.Config{SpecURL: "/openapi.json"})
	r := bitetest.New(t, app).Do(bitetest.Request{Method: "GET", Target: "/docs"})
	for _, k := range []string{"cross-origin-embedder-policy", "cross-origin-opener-policy"} {
		if got := r.Get(k); got != "" {
			t.Errorf("%s = %q on the documentation page", k, got)
		}
	}
	if got := r.Get("cross-origin-resource-policy"); got != "same-site" {
		t.Errorf("cross-origin-resource-policy = %q", got)
	}
	// The page's own policy is the only one, so the CDN's script is allowed and the default
	// "default-src 'none'" does not intersect it into a blank page.
	if got := r.Header["content-security-policy"]; len(got) != 1 || !strings.Contains(got[0], "script-src 'self' https://cdn.jsdelivr.net;") {
		t.Errorf("content-security-policy = %v", got)
	}
}

func TestSwaggerUIIsServedWithAPinnedCDNVersionAndNoInlineScript(t *testing.T) {
	srv := start(t, docsui.Config{SpecURL: "/openapi.json", Title: "Users <API>"})
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/docs"})
	body := r.Text()
	if r.Status != 200 || !strings.HasPrefix(r.Get("content-type"), "text/html") {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	for _, want := range []string{
		"https://cdn.jsdelivr.net/npm/swagger-ui-dist@" + docsui.SwaggerVersion + "/swagger-ui-bundle.js",
		"<title>Users &lt;API&gt;</title>", `src="./docs/init.js"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	for _, bad := range []string{"@latest", "@5\"", "<script>", "onload=", "onclick="} {
		if strings.Contains(body, bad) {
			t.Errorf("the page has %q", bad)
		}
	}
	js := srv.Do(bitetest.Request{Method: "GET", Target: "/docs/init.js"})
	if js.Status != 200 || !strings.Contains(js.Text(), `url: "/openapi.json"`) || !strings.HasPrefix(js.Get("content-type"), "text/javascript") {
		t.Fatalf("%d %v %s", js.Status, js.Header, js.Body)
	}
	csp := r.Get("content-security-policy")
	if !strings.Contains(csp, "script-src 'self' https://cdn.jsdelivr.net;") || strings.Contains(csp, "script-src 'self' 'unsafe-inline'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("the policy is %q", csp)
	}
	if r.Get("x-content-type-options") != "nosniff" {
		t.Fatalf("%v", r.Header)
	}
}

func TestScalarIsServedFromAttributesAloneAndTheVersionAndIntegrityAreWhatWasGiven(t *testing.T) {
	srv := start(t, docsui.Config{SpecURL: "/openapi.json", UI: docsui.Scalar, Version: "1.2.3", ScriptIntegrity: "sha384-abc", CDN: "https://cdn.example.com/npm/"})
	body := srv.Do(bitetest.Request{Method: "GET", Target: "/docs"}).Text()
	want := `<script id="api-reference" data-url="/openapi.json" src="https://cdn.example.com/npm/@scalar/api-reference@1.2.3" integrity="sha384-abc" crossorigin="anonymous"></script>`
	if !strings.Contains(body, want) {
		t.Fatalf("got:\n%s", body)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/docs/init.js"}); r.Status != 404 {
		t.Fatalf("Scalar has no init script, got %d", r.Status)
	}
	if csp := srv.Do(bitetest.Request{Method: "GET", Target: "/docs"}).Get("content-security-policy"); !strings.Contains(csp, "script-src 'self' https://cdn.example.com;") {
		t.Fatalf("the policy is %q", csp)
	}
}

func TestTheDocumentTheUIPointsAtIsServedByTheSameApp(t *testing.T) {
	srv := start(t, docsui.Config{SpecURL: "/openapi.json"})
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"})
	if r.Status != 200 || !strings.Contains(r.Text(), `"openapi"`) {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}

func TestASameOriginCDNPathServesAssetsFromSelfAndListsNoExternalOriginInCSP(t *testing.T) {
	srv := start(t, docsui.Config{SpecURL: "/openapi.json", CDN: "/docs/assets/"})
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/docs"})
	body := r.Text()
	for _, want := range []string{
		`href="/docs/assets/swagger-ui-dist@` + docsui.SwaggerVersion + `/swagger-ui.css"`,
		`src="/docs/assets/swagger-ui-dist@` + docsui.SwaggerVersion + `/swagger-ui-bundle.js"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	csp := r.Get("content-security-policy")
	if !strings.Contains(csp, "script-src 'self';") || !strings.Contains(csp, "style-src 'self' 'unsafe-inline';") || !strings.Contains(csp, "font-src 'self' data:;") {
		t.Fatalf("the policy is %q", csp)
	}
	if strings.Contains(csp, "jsdelivr") || strings.Contains(csp, "://") {
		t.Fatalf("same-origin CDN listed an external origin in CSP: %q", csp)
	}

	page, _ := docsui.Page("/docs", docsui.Config{SpecURL: "/openapi.json", UI: docsui.Scalar, Version: "1.2.3", CDN: "/"})
	if !strings.Contains(string(page), `src="/@scalar/api-reference@1.2.3"`) {
		t.Fatalf("root path Scalar page:\n%s", page)
	}
}

func TestAMistakeInTheConfigurationIsAPanicNamingTheLine(t *testing.T) {
	for name, tc := range map[string]struct {
		path string
		cfg  docsui.Config
	}{
		"no spec":                          {"/docs", docsui.Config{}},
		"relative path":                    {"docs", docsui.Config{SpecURL: "/o"}},
		"a wildcard":                       {"/d/{x}", docsui.Config{SpecURL: "/o"}},
		"a trailing /":                     {"/docs/", docsui.Config{SpecURL: "/o"}},
		"a version break":                  {"/docs", docsui.Config{SpecURL: "/o", Version: `1"></script><script>x`}},
		"an http CDN":                      {"/docs", docsui.Config{SpecURL: "/o", CDN: "http://cdn.example.com"}},
		"a scheme-rel CDN":                 {"/docs", docsui.Config{SpecURL: "/o", CDN: "//evil.example/npm"}},
		"a backslash CDN":                  {"/docs", docsui.Config{SpecURL: "/o", CDN: `/\evil.example`}},
		"a query CDN":                      {"/docs", docsui.Config{SpecURL: "/o", CDN: "/docs/assets?x=1"}},
		"a whitespace CDN":                 {"/docs", docsui.Config{SpecURL: "/o", CDN: "/docs assets"}},
		"a double-slash CDN":               {"/docs", docsui.Config{SpecURL: "/o", CDN: "/docs//assets"}},
		"a bad UI":                         {"/docs", docsui.Config{SpecURL: "/o", UI: 9}},
		"a bad integrity":                  {"/docs", docsui.Config{SpecURL: "/o", ScriptIntegrity: `x" onload="y`}},
		"a javascript: spec":               {"/docs", docsui.Config{SpecURL: "javascript:alert(1)"}},
		"a spec with a host and no scheme": {"/docs", docsui.Config{SpecURL: "//api.example.com/openapi.json"}},
		"a spec whose host holds a ;":      {"/docs", docsui.Config{SpecURL: "https://a.example;script-src/x"}},
		"a spec whose host holds a ,":      {"/docs", docsui.Config{SpecURL: "https://a.example,x/openapi.json"}},
	} {
		func() {
			defer func() {
				v := recover()
				s, _ := v.(string)
				if !strings.Contains(s, "docsui.Mount") || !strings.Contains(s, "registered at") || !strings.Contains(s, "docsui_test.go") {
					t.Errorf("%s: %v", name, v)
				}
			}()
			docsui.Mount(bites.New().Public(), tc.path, tc.cfg)
		}()
	}
}

func TestASpecURLWithQuotesIsEscapedInTheAttributeAndInTheScript(t *testing.T) {
	page, script := docsui.Page("/docs", docsui.Config{SpecURL: `/o?a="b"&c=<d>`})
	if strings.Contains(string(page), `"b"`) || strings.Contains(string(page), "<d>") {
		t.Fatalf("%s", page)
	}
	if !strings.Contains(string(script), `\"b\"`) {
		t.Fatalf("%s", script)
	}
	page, _ = docsui.Page("/docs", docsui.Config{SpecURL: `/o?a="b"&c=<d>`, UI: docsui.Scalar})
	if strings.Contains(string(page), `"b"`) || !strings.Contains(string(page), "&#34;b&#34;") {
		t.Fatalf("%s", page)
	}
}

func TestTheModuleImportsOnlyTheCoresExportedAPI(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, ".").Output()
	if err != nil {
		t.Skip(err)
	}
	for _, p := range strings.Fields(string(out)) {
		if strings.Contains(p, "bites/internal") {
			t.Errorf("the module imports %s", p)
		}
	}
}

func TestThePageAndItsScriptAreLeftOutOfTheAPIDocument(t *testing.T) {
	srv := start(t, docsui.Config{SpecURL: "/openapi.json"})
	doc := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
	if !strings.Contains(doc, `"/users"`) || strings.Contains(doc, "/docs") {
		t.Fatalf("%s", doc)
	}
}

func TestThePageLinksItsScriptByAPathThatHoldsUnderAPrefixAProxyStrips(t *testing.T) {
	for _, tc := range []struct{ group, path, page string }{
		{"", "/docs", "/docs"},
		{"", "/api/docs", "/api/docs"},
		{"/api", "/docs", "/api/docs"},
		{"/docs", "/", "/docs/"},
		{"", "/", "/"},
	} {
		app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		r := app.Public()
		if tc.group != "" {
			r = r.Group(tc.group)
		}
		docsui.Mount(r, tc.path, docsui.Config{SpecURL: "openapi.json"})
		c := bitetest.New(t, app)
		page := c.Do(bitetest.Request{Method: "GET", Target: tc.page})
		src := regexp.MustCompile(`<script src="([^"]*init\.js)">`).FindStringSubmatch(page.Text())
		if page.Status != 200 || src == nil {
			t.Fatalf("%s: %d %s", tc.page, page.Status, page.Text())
		}
		// What a browser asks for when the app is served under /v1 and the proxy strips it.
		base, _ := url.Parse("https://host/v1" + tc.page)
		ref, err := url.Parse(src[1])
		if err != nil {
			t.Fatal(err)
		}
		asked, under := strings.CutPrefix(base.ResolveReference(ref).Path, "/v1")
		if js := c.Do(bitetest.Request{Method: "GET", Target: asked}); !under || js.Status != 200 || !strings.Contains(js.Text(), "SwaggerUIBundle") {
			t.Errorf("%s: src %q asks for %q, which answers %d", tc.page, src[1], base.ResolveReference(ref).Path, js.Status)
		}
	}
}

func TestADocsPageAcceptsQueryKeysItDidNotAskFor(t *testing.T) {
	c := start(t, docsui.Config{SpecURL: "/openapi.json"})
	for _, target := range []string{"/docs?url=/other.json", "/docs/init.js?v=2"} {
		if r := c.Do(bitetest.Request{Method: "GET", Target: target}); r.Status != 200 {
			t.Errorf("%s: %d %s", target, r.Status, r.Text())
		}
	}
}
