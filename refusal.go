package bites

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// RegistrationError is the panic value of a route that cannot work (ADR 0007). Its text is the
// route, the reason, and where the route was registered:
//
//	GET /users/{id}: the pattern has {id}, but GetUser.Path has no field for it
//		registered at main.go:14
//
// It is an error so that a test can recover it and read the text with errors.As; it is not
// recovered by the framework, because a program with a refused route is meant to stop (ADR 0028).
type RegistrationError struct{ msg string }

func (e *RegistrationError) Error() string { return e.msg }

// NewRegistrationError returns a *RegistrationError with message msg, for a module that reports a
// Registration mistake with the same error type as the core (ADR 0007).
func NewRegistrationError(msg string) *RegistrationError { return &RegistrationError{msg: msg} }

// refusal is a reason a route was refused, before the route and where are known. Building it
// with refusalf keeps the compile functions free of the label.
type refusal struct{ reason string }

func (r *refusal) Error() string { return r.reason }

func refusalf(format string, args ...any) error {
	return &refusal{reason: fmt.Sprintf(format, args...)}
}

// registrationFailure builds the panic value: label ("GET /users/{id}"), reason, where.
func registrationFailure(label string, reason error, where string) *RegistrationError {
	return &RegistrationError{msg: label + ": " + reason.Error() + "\n\tregistered at " + where}
}

// pkgDir is this package's source directory, read once when the package is initialised; it is
// how callerWhere tells the framework's own frames from the application's.
var pkgDir = func() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(file)
}()

// firstPartyDirs are the directories of the first-party packages whose frames are the
// framework's too: the middleware that refuse through internal/mwhook, and stdhttp, whose Handle
// adds a route, so a conflict names the application's call to Handle.
var firstPartyDirs = []string{
	filepath.Join(pkgDir, "idempotency"), filepath.Join(pkgDir, "stdhttp"), filepath.Join(pkgDir, "session"), filepath.Join(pkgDir, "seal"),
	filepath.Join(pkgDir, "middleware"), filepath.Join(pkgDir, "job"), filepath.Join(pkgDir, "observe"),
}

// frameworkFile reports whether file is one of the framework's own non-test files.
func frameworkFile(file string) bool {
	if strings.HasSuffix(file, "_test.go") {
		return false
	}
	dir := filepath.Dir(file)
	return dir == pkgDir || slices.Contains(firstPartyDirs, dir)
}

// callerWhere is "file.go:line" of the first frame outside this package's own non-test files
// and those of the first-party middleware packages: the application's call to Get, Group or
// idempotency.New, however many generic wrappers sit between.
func callerWhere() string {
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if f.File != "" && !frameworkFile(f.File) {
			return fmt.Sprintf("%s:%d", filepath.Base(f.File), f.Line)
		}
		if !more {
			return "unknown"
		}
	}
}
