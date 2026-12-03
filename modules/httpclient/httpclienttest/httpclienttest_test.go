package httpclienttest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/httpclient"
)

// rec is a test as the fake sees it, so a test of the fake can read the failures it reports.
type rec struct {
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (r *rec) Helper() {}
func (r *rec) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}
func (r *rec) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }

// end runs the cleanups, as the end of a test does, and returns what was reported.
func (r *rec) end() string {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
	r.cleanups = nil
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.errs, "\n")
}

func get(t *testing.T, c *httpclient.Client, url string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.Do(req)
}

func post(t *testing.T, c *httpclient.Client, url, body string, header ...string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	return c.Do(req)
}

func fast(f *Fake, attempts int) *httpclient.Client {
	r := httpclient.Retry{MaxAttempts: attempts}
	if attempts > 1 {
		r.BaseDelay, r.MaxDelay = time.Millisecond, 2*time.Millisecond
	}
	return httpclient.New(httpclient.Options{Transport: f, Retry: r})
}

func asError(t *testing.T, err error) *httpclient.Error {
	t.Helper()
	var e *httpclient.Error
	if !errors.As(err, &e) {
		t.Fatalf("the error is %T, want *httpclient.Error: %v", err, err)
	}
	return e
}

func TestADeclaredRouteAnswersTheRealClientAndTheCallIsRecordedWithItsBodyAndHeaders(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("POST api.example.com/charges", JSON(201, map[string]string{"id": "ch_1"}).With("X-Request-Id", "r1"))
	resp, err := post(t, httpclient.New(httpclient.Options{Transport: f}), "https://api.example.com/charges?amount=5", `{"a":1}`, "Idempotency-Key", "k1")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 201 || string(b) != `{"id":"ch_1"}` || resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("X-Request-Id") != "r1" {
		t.Errorf("response = %d %q %v", resp.StatusCode, b, resp.Header)
	}
	calls := f.CallsTo("POST api.example.com/charges")
	if len(calls) != 1 {
		t.Fatalf("%d calls recorded, want 1", len(calls))
	}
	c := calls[0]
	if c.Method != "POST" || string(c.Body) != `{"a":1}` || c.Header.Get("Idempotency-Key") != "k1" || c.URL.Query().Get("amount") != "5" {
		t.Errorf("call = %+v", c)
	}
	if msg := r.end(); msg != "" {
		t.Errorf("the test was failed: %s", msg)
	}
}

func TestACallNoRouteMatchesFailsTheTestNamesTheDeclaredRoutesAndIsNotSentNorRetried(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("GET api.example.com/users/{id}", Status(200))
	c := fast(f, 3)
	_, err := get(t, c, "https://billing.example.com/invoices?token=SECRET")
	e := asError(t, err)
	if e.Sent || e.Attempts != 1 || e.Reason != httpclient.ReasonPermanent {
		t.Errorf("Sent=%v Attempts=%d Reason=%q; want not sent, 1 attempt, permanent: a stray call is a mistake of the test and is not repeated", e.Sent, e.Attempts, e.Reason)
	}
	msg := r.errs[0]
	for _, want := range []string{"a stray call", "GET https://billing.example.com/invoices (query: token)", "GET api.example.com/users/{id}", "0 of 1 replies used", `f.Handle("GET billing.example.com/invoices"`} {
		if !strings.Contains(msg, want) {
			t.Errorf("the failure lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "SECRET") {
		t.Errorf("the failure carries a query value:\n%s", msg)
	}
	if got := f.Calls(); len(got) != 1 || got[0].Pattern != "" {
		t.Errorf("the stray call is recorded with an empty Pattern: %+v", got)
	}
	r.end()
}

func TestAMethodThatNoRouteHasIsAStrayCallEvenOnADeclaredPath(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("GET api.example.com/charges", Status(200))
	_, err := post(t, fast(f, 1), "https://api.example.com/charges", "x")
	asError(t, err)
	if len(r.errs) != 1 || !strings.Contains(r.errs[0], "a stray call") {
		t.Errorf("errors = %q", r.errs)
	}
}

func TestAReplyThatWasNeverUsedFailsTheTestAtItsEndNamingTheLineOfTheRoute(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("GET api.example.com/a", Status(200))
	f.Handle("GET api.example.com/b", Status(503), Status(200))
	if _, err := get(t, fast(f, 1), "https://api.example.com/b"); err != nil {
		t.Fatal(err)
	}
	msg := r.end()
	if strings.Contains(msg, "/b") && !strings.Contains(msg, `"GET api.example.com/a"`) {
		t.Errorf("the failure names the wrong route:\n%s", msg)
	}
	for _, want := range []string{`the route "GET api.example.com/a"`, "httpclienttest_test.go:", "has 1 replies and was called 0 times", `the route "GET api.example.com/b"`, "has 2 replies and was called 1 times"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the failure lacks %q:\n%s", want, msg)
		}
	}
}

func TestACallAfterTheLastReplyOfARouteFailsTheTestAndSaysHowToAllowIt(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("GET api.example.com/a", Status(200))
	c := fast(f, 1)
	if _, err := get(t, c, "https://api.example.com/a"); err != nil {
		t.Fatal(err)
	}
	_, err := get(t, c, "https://api.example.com/a")
	asError(t, err)
	if len(r.errs) != 1 || !strings.Contains(r.errs[0], "after the last reply") || !strings.Contains(r.errs[0], "Times(n)") {
		t.Errorf("errors = %q", r.errs)
	}
	if n := len(f.CallsTo("GET api.example.com/a")); n != 2 {
		t.Errorf("%d calls recorded for the route, want 2: the extra call is recorded too", n)
	}
}

func TestASequenceIsAnsweredInOrderAndTheClientRetriesAThatSaysNotNow(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("GET api.example.com/a", Status(503).Times(2), Text(200, "ok"))
	resp, err := get(t, fast(f, 3), "https://api.example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "ok" {
		t.Errorf("response = %d %q", resp.StatusCode, b)
	}
	if n := len(f.Calls()); n != 3 {
		t.Errorf("%d calls, want 3", n)
	}
	if msg := r.end(); msg != "" {
		t.Errorf("the test was failed: %s", msg)
	}
}

func TestARefusedCallIsNotSentAndIsRepeatedWhateverTheMethod(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("POST api.example.com/pay", Refused().Times(2), Status(200))
	resp, err := post(t, fast(f, 3), "https://api.example.com/pay", "x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if n := len(f.Calls()); n != 3 {
		t.Errorf("%d calls, want 3", n)
	}
	r.end()

	r2 := &rec{}
	f2 := newFake(r2)
	f2.Handle("POST api.example.com/pay", Refused())
	_, err = post(t, fast(f2, 1), "https://api.example.com/pay", "x")
	if e := asError(t, err); e.Sent || e.Reason != httpclient.ReasonRetriesOff || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("Sent=%v Reason=%q: %v", e.Sent, e.Reason, err)
	}
}

func TestALostCallIsSentAndIsRepeatedOnlyWhenTheRequestIsIdempotent(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("POST api.example.com/pay", Lost())
	_, err := post(t, fast(f, 3), "https://api.example.com/pay", "x")
	e := asError(t, err)
	if !e.Sent || e.Reason != httpclient.ReasonSentNotIdempotent || e.Attempts != 1 {
		t.Errorf("Sent=%v Reason=%q Attempts=%d; want sent, sent_not_idempotent, 1", e.Sent, e.Reason, e.Attempts)
	}
	if msg := r.end(); msg != "" {
		t.Errorf("the test was failed: %s", msg)
	}

	r2 := &rec{}
	f2 := newFake(r2)
	f2.Handle("POST api.example.com/pay", Lost(), JSON(201, "done"))
	resp, err := post(t, fast(f2, 3), "https://api.example.com/pay", "x", "Idempotency-Key", "k")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if n := len(f2.Calls()); n != 2 {
		t.Errorf("%d calls, want 2", n)
	}
}

func TestAHungCallIsCutAtTheClientsTimeoutAndIsSent(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("GET api.example.com/slow", Hang())
	c := httpclient.New(httpclient.Options{Transport: f, Timeout: 20 * time.Millisecond})
	_, err := get(t, c, "https://api.example.com/slow")
	e := asError(t, err)
	if !e.Sent || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Sent=%v err=%v; want sent and a deadline", e.Sent, err)
	}
	if msg := r.end(); msg != "" {
		t.Errorf("the test was failed: %s", msg)
	}
}

func TestAFuncReplyWorksTheAnswerOutFromTheBodyAndThePathValues(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("POST api.example.com/users/{id}/notes", Func(func(c Call) Reply {
		if string(c.Body) == "bad" {
			return Status(422)
		}
		return JSON(201, map[string]string{"user": c.PathValue("id")})
	}).Times(2))
	c := fast(f, 1)
	resp, err := post(t, c, "https://api.example.com/users/u7/notes", "bad")
	if err != nil || resp.StatusCode != 422 {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
	resp.Body.Close()
	resp, err = post(t, c, "https://api.example.com/users/u7/notes", "good")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != `{"user":"u7"}` {
		t.Errorf("body = %s", b)
	}
	if got := f.Calls()[1].PathValue("id"); got != "u7" {
		t.Errorf("PathValue on a recorded call = %q", got)
	}
	if msg := r.end(); msg != "" {
		t.Errorf("the test was failed: %s", msg)
	}
}

func TestAFuncThatReturnsTheZeroReplyFailsTheTest(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("GET api.example.com/a", Func(func(Call) Reply { return Reply{} }))
	if _, err := get(t, fast(f, 1), "https://api.example.com/a"); err == nil {
		t.Fatal("no error")
	}
	if len(r.errs) != 1 || !strings.Contains(r.errs[0], "returned the zero Reply") {
		t.Errorf("errors = %q", r.errs)
	}
}

func TestOneRouteAnswersHttpAndHttpsCalls(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("GET api.example.com/a", Status(200).Times(2))
	c := fast(f, 1)
	for _, u := range []string{"http://api.example.com/a", "https://api.example.com/a"} {
		resp, err := get(t, c, u)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		resp.Body.Close()
	}
	if len(r.errs) != 0 {
		t.Errorf("errors = %q", r.errs)
	}
	r.end()
}

func TestHandleRefusesAMistakeNamingTheLine(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		do   func(f *Fake)
		want string
	}{
		{"a scheme", func(f *Fake) { f.Handle("GET https://api.example.com/a", Status(200)) }, "has a scheme"},
		{"no method", func(f *Fake) { f.Handle("api.example.com/a", Status(200)) }, "has no method"},
		{"no method, a path", func(f *Fake) { f.Handle("/a", Status(200)) }, "has no method"},
		{"no path", func(f *Fake) { f.Handle("GET ", Status(200)) }, "has no path"},
		{"no reply", func(f *Fake) { f.Handle("GET api.example.com/a") }, "has no reply"},
		{"the zero reply", func(f *Fake) { f.Handle("GET api.example.com/a", Status(200), Reply{}) }, "reply 2 of the route"},
		{"a pattern the mux refuses", func(f *Fake) { f.Handle("GET api.example.com/{", Status(200)) }, "is refused"},
		{"the same pattern twice", func(f *Fake) {
			f.Handle("GET api.example.com/a", Status(200))
			f.Handle("GET api.example.com/a", Status(200))
		}, "one Handle with all its replies"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg := panicOf(t, func() { tc.do(newFake(&rec{})) })
			if !strings.Contains(msg, "httpclienttest.Handle: ") || !strings.Contains(msg, tc.want) || !strings.Contains(msg, "registered at httpclienttest_test.go:") {
				t.Errorf("the panic is %q, want it to say %q and name this file", msg, tc.want)
			}
		})
	}
}

func TestTheConstructorsRefuseAMistakeNamingTheLine(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		do   func()
		want string
	}{
		{"a status below 100", func() { Status(99) }, "is not an HTTP status"},
		{"a status over 599", func() { Text(600, "") }, "is not an HTTP status"},
		{"JSON of a channel", func() { JSON(200, make(chan int)) }, "httpclienttest.JSON"},
		{"Func of nil", func() { Func(nil) }, "f is nil"},
		{"Times of zero", func() { Status(200).Times(0) }, "n is 0"},
		{"With on a Refused", func() { Refused().With("A", "b") }, "only a Status, Text or JSON"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg := panicOf(t, tc.do)
			if !strings.Contains(msg, tc.want) || !strings.Contains(msg, "registered at httpclienttest_test.go:") {
				t.Errorf("the panic is %q, want it to say %q and name this file", msg, tc.want)
			}
		})
	}
}

func TestACallerThatIsConcurrentIsRecordedWholeAndCountedOnce(t *testing.T) {
	t.Parallel()
	r := &rec{}
	f := newFake(r)
	f.Handle("GET api.example.com/a", Status(200).Times(50))
	c := fast(f, 1)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := get(t, c, "https://api.example.com/a")
			if err == nil {
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
	if n := len(f.CallsTo("GET api.example.com/a")); n != 50 {
		t.Errorf("%d calls, want 50", n)
	}
	if msg := r.end(); msg != "" {
		t.Errorf("the test was failed: %s", msg)
	}
}

func TestAModuleImportsOnlyTheExportedCore(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("httpclienttest.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "bites/internal") {
		t.Error("httpclienttest.go imports the core's internal packages (ADR 0070)")
	}
}

// A real *testing.T is what New takes.
func TestItWorksWithARealTestingT(t *testing.T) {
	f := New(t)
	f.Handle("GET api.example.com/a", Status(204))
	resp, err := get(t, fast(f, 1), "https://api.example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func panicOf(t *testing.T, f func()) (msg string) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Error("no panic")
			return
		}
		msg = fmt.Sprint(r)
	}()
	f()
	return ""
}
