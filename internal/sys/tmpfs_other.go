//go:build !linux

package sys

// OnTmpfs is false where the framework cannot tell: the start-up warning is a Linux one.
func OnTmpfs(string) bool { return false }
