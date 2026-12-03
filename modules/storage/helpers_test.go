package storage_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nevindra/bites/modules/storage"
)

func errorsAs(err error, e **storage.Error) bool { return errors.As(err, e) }

func doURL(t *testing.T, s storage.Signed, body string) int {
	t.Helper()
	req, err := http.NewRequest(s.Method, s.URL, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range s.Header {
		if k != "Content-Length" {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func fetch(t *testing.T, s storage.Signed) (string, int, http.Header) {
	t.Helper()
	resp, err := http.Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), resp.StatusCode, resp.Header
}
