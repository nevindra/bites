// Package place writes the file and line a refusal names (ADR 0007).
package place

import (
	"strconv"
	"strings"
)

// Of is "dir/file.go:line" for file, a path as package runtime gives it (slashes on every system):
// the last directory and the file. The file name alone points nowhere in an application whose
// feature packages each have a routes.go, and more than the last directory is the machine's.
func Of(file string, line int) string {
	if i := strings.LastIndexByte(file, '/'); i > 0 {
		file = file[strings.LastIndexByte(file[:i], '/')+1:]
	}
	return file + ":" + strconv.Itoa(line)
}
