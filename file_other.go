//go:build !linux

package bites

import (
	"io/fs"
	"time"
)

// statOpenedFile reads the regular-file flag, size and modification time of an already-open file.
func statOpenedFile(file fs.File) (regular bool, size int64, mod time.Time, err error) {
	fi, err := file.Stat()
	if err != nil {
		return false, 0, time.Time{}, err
	}
	return fi.Mode().IsRegular(), fi.Size(), fi.ModTime(), nil
}
