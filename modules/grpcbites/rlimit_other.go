//go:build !unix

package grpcbites

// fileLimit returns 0 on platforms without RLIMIT_NOFILE.
func fileLimit() int { return 0 }
