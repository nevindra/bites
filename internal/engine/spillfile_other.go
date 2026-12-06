//go:build !(linux && (amd64 || arm64))

package engine

import "os"

// unlinkedTemp makes a temporary file in dir and unlinks it at once, so a handler that panics or a
// crash leaves nothing in the directory and the descriptor is the only thing to release.
func unlinkedTemp(dir string) (*os.File, error) { return createUnlinked(dir) }
