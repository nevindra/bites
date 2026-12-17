//go:build linux

package bites

import (
	"io/fs"
	"os"
	"runtime"
	"syscall"
	"time"
)

// statOpenedFile reads the regular-file flag, size and modification time of an already-open file.
// On Linux an *os.File is checked with syscall.Fstat so the hot path avoids allocating an
// *os.fileStat.
func statOpenedFile(file fs.File) (regular bool, size int64, mod time.Time, err error) {
	if f, ok := file.(*os.File); ok {
		var st syscall.Stat_t
		err = syscall.Fstat(int(f.Fd()), &st)
		runtime.KeepAlive(f)
		if err != nil {
			return false, 0, time.Time{}, err
		}
		return st.Mode&syscall.S_IFMT == syscall.S_IFREG, st.Size, time.Unix(st.Mtim.Sec, st.Mtim.Nsec), nil
	}
	fi, err := file.Stat()
	if err != nil {
		return false, 0, time.Time{}, err
	}
	return fi.Mode().IsRegular(), fi.Size(), fi.ModTime(), nil
}
