package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBitesDocWritesAndChecksDescriptions(t *testing.T) {
	dir := t.TempDir()
	src := `package p

type Page[T any] struct {
	// Items are the page entries.
	Items []T
	// Next is the cursor for the next page.
	Next string
}
`
	if err := os.WriteFile(filepath.Join(dir, "page.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"doc", "-dir", dir, "-check"}, &out, &errOut); code != 1 {
		t.Fatalf("-check before write: exit %d, stderr %q; want 1", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"doc", "-dir", dir}, &out, &errOut); code != 0 {
		t.Fatalf("write: exit %d, stderr %q", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "wrote bites_descriptions_gen.go for Page") {
		t.Errorf("stderr %q", errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"doc", "-dir", dir, "-check"}, &out, &errOut); code != 0 {
		t.Fatalf("-check after write: exit %d, stderr %q", code, errOut.String())
	}
}
