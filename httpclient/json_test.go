package httpclient_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/httpclient"
)

type charge struct {
	ID     string `json:"id"`
	Amount int    `json:"amount"`
}

func jsonServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *httpclient.Client) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, httpclient.New(httpclient.Options{})
}

func TestJSONDecodesA2xxBodyIntoOutAndAsksForJSON(t *testing.T) {
	t.Parallel()
	var accept, ctype, got string
	srv, c := jsonServer(t, func(w http.ResponseWriter, r *http.Request) {
		accept, ctype = r.Header.Get("Accept"), r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"ch_1","amount":5}`))
	})
	req, err := httpclient.NewJSONRequest(context.Background(), "POST", srv.URL+"/charges", charge{Amount: 5})
	if err != nil {
		t.Fatal(err)
	}
	out, err := httpclient.JSON[charge](c, req)
	if err != nil {
		t.Fatal(err)
	}
	if out != (charge{ID: "ch_1", Amount: 5}) || accept != "application/json" || ctype != "application/json" || got != `{"id":"","amount":5}` {
		t.Errorf("out = %+v, accept %q, content type %q, body %q", out, accept, ctype, got)
	}
	if req.Header.Get("Accept") != "" {
		t.Error("JSON changed the request it was given")
	}
	if req.GetBody == nil {
		t.Error("NewJSONRequest left no GetBody, so the body could not be sent again")
	}
}

func TestJSONOfANoContentAnswerIsTheZeroOut(t *testing.T) {
	t.Parallel()
	srv, c := jsonServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	req, _ := http.NewRequestWithContext(context.Background(), "DELETE", srv.URL, nil)
	if _, err := httpclient.JSON[struct{}](c, req); err != nil {
		t.Fatal(err)
	}
}

func TestJSONOfAProblemAnswerIsAStatusErrorThatCarriesTheProblem(t *testing.T) {
	t.Parallel()
	srv, c := jsonServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"type":"about:blank","title":"Bad Request","status":400,"detail":"the input is invalid","request_id":"r-9","errors":[{"location":"body.amount","message":"must be positive"}],"code":"neg"}`))
	})
	req, _ := http.NewRequestWithContext(context.Background(), "GET", srv.URL+"/x?secret=1", nil)
	_, err := httpclient.JSON[charge](c, req)
	var se *httpclient.StatusError
	if !errors.As(err, &se) {
		t.Fatalf("error is %T: %v", err, err)
	}
	p := se.Problem
	if se.Status != 400 || p.Detail != "the input is invalid" || p.RequestID != "r-9" || len(p.Errors) != 1 || p.Errors[0].Location != "body.amount" || se.Header.Get("Retry-After") != "7" || !strings.Contains(string(p.Raw), `"code":"neg"`) {
		t.Errorf("StatusError = %+v", se)
	}
	for _, want := range []string{"400 Bad Request", "the input is invalid", "r-9", "GET"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the text %q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("the text %q carries the query", err)
	}
}

func TestJSONOfANonProblemErrorAnswerIsAStatusErrorWithNoProblem(t *testing.T) {
	t.Parallel()
	srv, c := jsonServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>bad gateway</html>", 502)
	})
	req, _ := http.NewRequestWithContext(context.Background(), "GET", srv.URL, nil)
	_, err := httpclient.JSON[charge](c, req)
	var se *httpclient.StatusError
	if !errors.As(err, &se) || se.Status != 502 || se.Problem.Raw != nil || se.Problem.Detail != "" {
		t.Fatalf("error = %#v", err)
	}
}

func TestJSONOfABodyThatIsNotOutNamesTheCallAndTheType(t *testing.T) {
	t.Parallel()
	srv, c := jsonServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`<html>`)) })
	req, _ := http.NewRequestWithContext(context.Background(), "GET", srv.URL, nil)
	_, err := httpclient.JSON[charge](c, req)
	if err == nil || !strings.Contains(err.Error(), "charge") || !strings.Contains(err.Error(), "GET") {
		t.Fatalf("error = %v", err)
	}
	var se *httpclient.StatusError
	if errors.As(err, &se) {
		t.Error("a decoding failure is a StatusError")
	}
}

func TestJSONOfACallThatGotNoResponseReturnsTheErrorOfDoWithItsSentField(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c := httpclient.New(httpclient.Options{})
	req, _ := http.NewRequestWithContext(context.Background(), "GET", url, nil)
	_, err := httpclient.JSON[charge](c, req)
	var e *httpclient.Error
	if !errors.As(err, &e) || e.Sent {
		t.Fatalf("error = %#v, want *httpclient.Error with Sent false", err)
	}
}

func TestJSONOfAResponseOverTheCapIsErrResponseTooLarge(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"` + strings.Repeat("a", 200) + `"}`))
	}))
	t.Cleanup(srv.Close)
	c := httpclient.New(httpclient.Options{MaxResponseBody: 50})
	req, _ := http.NewRequestWithContext(context.Background(), "GET", srv.URL, nil)
	_, err := httpclient.JSON[charge](c, req)
	if !errors.Is(err, httpclient.ErrResponseTooLarge) {
		t.Fatalf("error = %v", err)
	}
}

func TestJSONWithANilDoerPanicsNamingTheFix(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "httpclient.New") {
			t.Errorf("recovered %v", r)
		}
	}()
	httpclient.JSON[charge](nil, nil)
}

func TestNewJSONRequestWithAValueThatCannotBeMarshalledNamesTheType(t *testing.T) {
	t.Parallel()
	_, err := httpclient.NewJSONRequest(context.Background(), "POST", "http://x", make(chan int))
	if err == nil || !strings.Contains(err.Error(), "chan int") {
		t.Fatalf("error = %v", err)
	}
}

func TestNewJSONRequestWritesASetOptAsItsValueAndAnAbsentOneAsNullOrNotAtAllByOmitzero(t *testing.T) {
	t.Parallel()
	type body struct {
		Nick  bites.Opt[string]
		Age   bites.Null[int]
		Bio   bites.Opt[string] `json:",omitzero"`
		Plain bites.Opt[string]
	}
	for _, c := range []struct {
		in   body
		want string
	}{
		{body{Nick: bites.Some("ace"), Age: bites.NonNull(36), Bio: bites.Some("")}, `{"Nick":"ace","Age":36,"Bio":"","Plain":null}`},
		{body{}, `{"Nick":null,"Age":null,"Plain":null}`},
	} {
		req, err := httpclient.NewJSONRequest(context.Background(), "POST", "http://x", c.in)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(req.Body); string(b) != c.want {
			t.Errorf("body = %s, want %s", b, c.want)
		}
	}
}
