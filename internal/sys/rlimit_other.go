//go:build !unix

package sys

// FileLimit returns 0 on platforms without RLIMIT_NOFILE.
func FileLimit() int { return 0 }
