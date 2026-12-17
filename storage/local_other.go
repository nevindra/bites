//go:build !unix

package storage

import (
	"io/fs"
	"os"
)

func fileIno(fs.FileInfo) (uint64, bool) { return 0, false }

func syncDir(*os.Root, string) error { return nil }
