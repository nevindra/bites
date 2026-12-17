package engine

import (
	"os"
	"testing"
)

func TestAnUnlinkedTempFileHoldsBytesAndLeavesNoNameInItsDirectory(t *testing.T) {
	dir := t.TempDir()
	f, err := unlinkedTemp(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	t.Logf("file name %q", f.Name())
	if _, err := f.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 5)
	if _, err := f.ReadAt(b, 0); err != nil || string(b) != "hello" {
		t.Fatalf("read back %q, %v, want hello", b, err)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Fatalf("the directory holds %d entries, want none", len(es))
	}
}

func TestAnUnlinkedTempFileInADirectoryThatDoesNotExistIsTheStandardLibrarysError(t *testing.T) {
	if _, err := unlinkedTemp(t.TempDir() + "/missing"); err == nil {
		t.Fatal("want an error for a directory that does not exist")
	}
}

func TestSpillFileRemovesPathOnCloseWhenEarlyUnlinkFails(t *testing.T) {
	dir := t.TempDir()
	orig := removeTemp
	removeTemp = func(string) error { return os.ErrPermission }
	defer func() { removeTemp = orig }()

	f, err := createUnlinked(dir)
	if err != nil {
		t.Fatal(err)
	}
	if f.path == "" {
		f.Close()
		t.Fatal("expected fallback path to be recorded when early unlink fails")
	}
	if es, _ := os.ReadDir(dir); len(es) != 1 {
		f.Close()
		t.Fatalf("while open: dir holds %d entries, want 1", len(es))
	}
	if _, err := f.Write([]byte("spill")); err != nil {
		f.Close()
		t.Fatal(err)
	}
	b := make([]byte, 5)
	if _, err := f.ReadAt(b, 0); err != nil || string(b) != "spill" {
		f.Close()
		t.Fatalf("read back %q, %v", b, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Fatalf("after Close: dir still holds %d entries, want 0", len(es))
	}
}
