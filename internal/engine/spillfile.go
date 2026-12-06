package engine

import "os"

// createUnlinked is the portable way to an unnamed temporary file: create it, then unlink it.
func createUnlinked(dir string) (*os.File, error) {
	f, err := os.CreateTemp(dir, "bites-upload-*")
	if err != nil {
		return nil, err
	}
	os.Remove(f.Name())
	return f, nil
}
