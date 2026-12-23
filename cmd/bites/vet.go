package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/nevindra/bites/internal/vet"
)

const vetUsage = `usage: bites vet [-json] [-dir path] [packages...]

  -json      print the findings as a JSON array of {file, line, column, check, message}
  -dir path  the module or workspace to read (default: the current directory)

Reads the packages (default ./...) and reports, one a line as file:line:col: check: message, the
mistakes of a bites application the compiler and app.Check do not find before the first request:

  path-params               a {name} of a route's pattern and a path:"name" field that do not pair up
  invalid-at                an InvalidAt location the route's Input does not have
  invalid-outside-validate  bites.Invalid in a function no Validate method reaches (pointer into a copy is a 500)
  context-cause             context.Cause called instead of bites.Cause (hides bites.ErrClientGone)
  oneof-zero                a OneOf returned with no variant chosen and no error
  error-status              an error status a handler returns that its route does not state for the API document
  content-type              a File made without a constructor, or a Bytes with no ContentType
  retired-method            a retired pre-v0.1.0 constraint or config method (Length, Range, ServerOnly, Defaults, ...)
  dropped-task              a job.Every, job.Cron or job.Worker made and dropped, so it never runs

Not found, so a run with no finding is not a proof: an error held in a local variable
(err := bites.Conflict("x"); return v, err), an InvalidAt location built by a helper the handler
calls, and an error from a helper whose status depends on an argument that is not a constant.

Test files are not read. Exit 0 with no finding, 1 with findings, 2 when the packages cannot be read.
`

// runVet is bites vet.
func runVet(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("bites vet", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() { fmt.Fprint(stderr, vetUsage) }
	asJSON := fl.Bool("json", false, "print the findings as JSON")
	dir := fl.String("dir", ".", "the module or workspace to read")
	var patterns []string
	// Flags may come before or after the patterns.
	for {
		if err := fl.Parse(args); err != nil {
			return 2
		}
		args = fl.Args()
		if len(args) == 0 {
			break
		}
		patterns = append(patterns, args[0])
		args = args[1:]
	}
	findings, err := vet.Run(context.Background(), *dir, patterns)
	if err != nil {
		fmt.Fprintln(stderr, "bites vet:", err)
		return 2
	}
	if *asJSON {
		if findings == nil {
			findings = []vet.Finding{}
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(findings); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			fmt.Fprintln(stderr, "bites vet:", err)
			return 2
		}
	} else {
		for _, f := range findings {
			fmt.Fprintln(stdout, f)
		}
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}
