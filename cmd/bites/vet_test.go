package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nevindra/bites/internal/vet"
)

func TestBitesVetPrintsOneLineAFindingAndExitsOne(t *testing.T) {
	bad := filepath.Join(repoRoot(t), "internal", "vet", "testdata", "bad")
	var out, errOut bytes.Buffer
	if code := run([]string{"vet", "-dir", bad, "."}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	first, _, _ := strings.Cut(out.String(), "\n")
	if !strings.HasPrefix(first, "invalidat.go:") || !strings.Contains(first, ": invalid-at: ") {
		t.Errorf("a line is file:line:col: check: message, got %q", first)
	}

	out.Reset()
	if code := run([]string{"vet", ".", "-json", "-dir", bad}, &out, &errOut); code != 1 {
		t.Fatalf("flags after the patterns: exit %d: %s", code, errOut.String())
	}
	var fs []vet.Finding
	if err := json.Unmarshal(out.Bytes(), &fs); err != nil || len(fs) == 0 || fs[0].Line == 0 || fs[0].Check == "" {
		t.Errorf("-json: %v: %s", err, out.String())
	}
}

func TestBitesVetExitsZeroOnCleanCodeAndTwoWhenItCannotRead(t *testing.T) {
	clean := filepath.Join(repoRoot(t), "internal", "vet", "testdata", "clean")
	var out, errOut bytes.Buffer
	if code := run([]string{"vet", "-dir", clean, "."}, &out, &errOut); code != 0 || out.Len() != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errOut.String())
	}
	out.Reset()
	if code := run([]string{"vet", "-json", "-dir", clean, "."}, &out, &errOut); code != 0 || strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if code := run([]string{"vet", "-dir", clean, "./nothing"}, &out, &errOut); code != 2 {
		t.Fatalf("exit %d, want 2 for a pattern that matches nothing", code)
	}
}
