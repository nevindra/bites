//go:build !(linux && (amd64 || arm64))

package engine

// unlinkedTemp makes a temporary file in dir and unlinks it at once, so a handler that panics or a
// crash leaves nothing in the directory and the descriptor is the only thing to release.
func unlinkedTemp(dir string) (*spillFile, error) { return createUnlinked(dir) }
