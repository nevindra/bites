package engine

import "os"

// spillFile holds a spilled temporary upload file. When early unlinking fails (for example on
// Windows, where an open file cannot be removed), path is kept and removed on Close.
type spillFile struct {
	*os.File
	path string
}

func (s *spillFile) Close() error {
	err := s.File.Close()
	if s.path != "" {
		if rerr := os.Remove(s.path); err == nil && !os.IsNotExist(rerr) {
			err = rerr
		}
		s.path = ""
	}
	return err
}

// removeTemp is os.Remove, replaceable in tests to simulate filesystems that refuse unlinking an
// open file.
var removeTemp = os.Remove

// createUnlinked is the portable way to an unnamed temporary file: create it, then unlink it.
// If unlinking while open fails, the path is kept on the returned handle and removed on Close.
func createUnlinked(dir string) (*spillFile, error) {
	f, err := os.CreateTemp(dir, "bites-upload-*")
	if err != nil {
		return nil, err
	}
	sf := &spillFile{File: f}
	if removeTemp(f.Name()) != nil {
		sf.path = f.Name()
	}
	return sf, nil
}
