//go:build linux && (amd64 || arm64)

package engine

import (
	"os"
	"syscall"
)

// oTmpfile is Linux's O_TMPFILE (__O_TMPFILE | O_DIRECTORY): the standard library's syscall package
// has no name for it. The value of __O_TMPFILE is the generic one, which amd64 and arm64 share;
// the other architectures use the portable path in spillfile_other.go.
const oTmpfile = 0o20000000 | syscall.O_DIRECTORY

// unlinkedTemp makes a temporary file in dir that has no name in it: one open, where os.CreateTemp
// and os.Remove are an open, a generated name and an unlink. A file system without O_TMPFILE
// (some network and overlay mounts), or a dir that cannot be opened that way, falls back to the
// portable path, which also reports the real error.
func unlinkedTemp(dir string) (*spillFile, error) {
	if dir == "" {
		dir = os.TempDir()
	}
	if fd, err := syscall.Open(dir, syscall.O_RDWR|syscall.O_CLOEXEC|oTmpfile, 0o600); err == nil {
		return &spillFile{File: os.NewFile(uintptr(fd), "bites-upload")}, nil
	}
	return createUnlinked(dir)
}
