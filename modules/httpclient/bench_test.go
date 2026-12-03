package httpclient_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nevindra/bites/modules/httpclient"
)

// BenchmarkDo is a GET through Client.Do; BenchmarkTransport is the same GET straight through the
// same kind of http.Transport, so the difference is what the client adds to a call (ADR 0097).
func BenchmarkDo(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	c := httpclient.New(httpclient.Options{})
	req, _ := http.NewRequestWithContext(context.Background(), "GET", srv.URL, nil)
	b.ReportAllocs()
	for b.Loop() {
		resp, err := c.Do(req)
		if err != nil {
			b.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

func BenchmarkTransport(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	t := http.DefaultTransport.(*http.Transport).Clone()
	req, _ := http.NewRequestWithContext(context.Background(), "GET", srv.URL, nil)
	b.ReportAllocs()
	for b.Loop() {
		resp, err := t.RoundTrip(req)
		if err != nil {
			b.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}
