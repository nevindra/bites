package storage_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nevindra/bites/storage"
)

func serveS3List(t *testing.T, keys []string, useToken bool) *httptest.Server {
	t.Helper()
	sorted := slices.Clone(keys)
	slices.Sort(sorted)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("list-type") != "2" || q.Get("encoding-type") != "url" {
			http.Error(w, "unexpected list query", 400)
			return
		}
		maxKeys, _ := strconv.Atoi(q.Get("max-keys"))
		if maxKeys <= 0 {
			maxKeys = 1000
		}
		prefix := q.Get("prefix")
		start := 0
		if tok := q.Get("continuation-token"); tok != "" {
			idx, err := strconv.Atoi(tok)
			if err != nil {
				http.Error(w, "bad token", 400)
				return
			}
			start = idx
		} else if after := q.Get("start-after"); after != "" {
			for start < len(sorted) && sorted[start] <= after {
				start++
			}
		}
		var b strings.Builder
		b.WriteString(`<ListBucketResult>`)
		count := 0
		i := start
		for ; i < len(sorted) && count < maxKeys; i++ {
			k := sorted[i]
			if prefix != "" && !strings.HasPrefix(k, prefix) {
				continue
			}
			// AWS S3 encoding-type=url encodes space as "+" and literal "+" as "%2B".
			enc := url.QueryEscape(k)
			enc = strings.ReplaceAll(enc, "%2F", "/")
			fmt.Fprintf(&b, `<Contents><Key>%s</Key><Size>1</Size><LastModified>2026-01-01T00:00:00Z</LastModified><ETag>"e"</ETag></Contents>`, enc)
			count++
		}
		truncated := false
		for j := i; j < len(sorted); j++ {
			if prefix == "" || strings.HasPrefix(sorted[j], prefix) {
				truncated = true
				break
			}
		}
		if truncated {
			b.WriteString(`<IsTruncated>true</IsTruncated>`)
			if useToken {
				fmt.Fprintf(&b, `<NextContinuationToken>%d</NextContinuationToken>`, i)
			}
		} else {
			b.WriteString(`<IsTruncated>false</IsTruncated>`)
		}
		b.WriteString(`</ListBucketResult>`)
		w.Header().Set("Content-Type", "application/xml")
		w.Write([]byte(b.String()))
	}))
}

func TestS3ListDecodesSpacesAndLiteralPlusWithoutCorruption(t *testing.T) {
	srv := serveS3List(t, []string{"a b.txt", "a+b.txt", "a + b.txt", "dir/sub file+1.txt"}, true)
	defer srv.Close()
	s := storage.NewS3(storage.S3Options{
		Endpoint:    srv.URL,
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
	})
	page, err := s.List(context.Background(), storage.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range page.Objects {
		got = append(got, o.Key)
	}
	want := []string{"a + b.txt", "a b.txt", "a+b.txt", "dir/sub file+1.txt"}
	if !slices.Equal(got, want) {
		t.Fatalf("List keys = %q, want %q", got, want)
	}
}

func TestS3ListSkipsFolderMarkersAndInvalidKeysAcrossPageBoundaries(t *testing.T) {
	keys := []string{
		".DS_Store",
		"a.txt",
		"dir/",
		"dir/.hidden",
		"dir/b.txt",
		"empty/",
		"empty2/",
		"empty3/",
		"z.txt",
		"zz/",
	}
	want := []string{"a.txt", "dir/b.txt", "z.txt"}
	for _, useToken := range []bool{true, false} {
		for _, limit := range []int{1, 2, 3} {
			name := fmt.Sprintf("token=%v/limit=%d", useToken, limit)
			t.Run(name, func(t *testing.T) {
				srv := serveS3List(t, keys, useToken)
				defer srv.Close()
				s := storage.NewS3(storage.S3Options{
					Endpoint:    srv.URL,
					Region:      "us-east-1",
					Bucket:      "b",
					Credentials: storage.StaticCredentials("a", "s", ""),
				})
				var got []string
				after := ""
				for rounds := 0; rounds < 20; rounds++ {
					page, err := s.List(context.Background(), storage.ListOptions{After: after, Limit: limit})
					if err != nil {
						t.Fatalf("List(after=%q, limit=%d): %v", after, limit, err)
					}
					if len(page.Objects) > limit {
						t.Fatalf("page returned %d objects, over limit %d", len(page.Objects), limit)
					}
					for _, o := range page.Objects {
						got = append(got, o.Key)
					}
					if page.Next == "" {
						break
					}
					after = page.Next
				}
				if !slices.Equal(got, want) {
					t.Fatalf("paginated keys = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestS3ListReturnsEmptyPageWhenAllPagesContainOnlyInvalidKeys(t *testing.T) {
	srv := serveS3List(t, []string{".DS_Store", "a/", "b/", "c/"}, true)
	defer srv.Close()
	s := storage.NewS3(storage.S3Options{
		Endpoint:    srv.URL,
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
	})
	page, err := s.List(context.Background(), storage.ListOptions{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Objects) != 0 || page.Next != "" {
		t.Fatalf("List = %+v, want empty page with empty Next", page)
	}
}
