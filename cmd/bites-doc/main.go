// Command bites-doc writes the Descriptions and DeprecatedFields methods of a package from its doc
// comments (ADR 0020, ADR 0072): a comment above a field, or after it, is its description in the
// API document, and a "Deprecated:" paragraph in it marks the field deprecated. The comment is
// public: a paragraph that starts with "Internal:" is left out, with everything after it but a
// "Deprecated:" paragraph.
//
//	//go:generate go run github.com/nevindra/bites/cmd/bites-doc
//
// run in the package that holds the Input and output types. It writes bites_descriptions_gen.go
// beside the sources. It reads the files the build compiles (a "//go:build ignore" script or
// another system's file is not read). A comment is read as go/doc/comment reads it, so a list is
// indented as Go writes one ("//   - one"): "// - one" at the margin is part of the paragraph.
// A type defined from a struct (`type B A`) gets its fields and no method: write
// `type B struct{ A }`. Flags:
//
//	-dir d      the package directory (the current one)
//	-types a,b  only these types
//	-check      write nothing and exit 1, saying what differs, when the file on disk is not what
//	            would be written; a test holds the generated file to this
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/nevindra/bites/internal/docgen"
)

func main() {
	dir := flag.String("dir", ".", "the package directory")
	types := flag.String("types", "", "comma-separated type names; every documented struct when empty")
	check := flag.Bool("check", false, "write nothing; exit 1 if the generated file is out of date")
	flag.Parse()
	var opt docgen.Options
	if *types != "" {
		opt.Types = strings.Split(*types, ",")
	}
	if *check {
		res, err := docgen.Check(*dir, opt)
		if res != nil {
			notes(res)
		}
		if err != nil {
			fatal(err)
		}
		return
	}
	res, changed, err := docgen.Write(*dir, opt)
	if err != nil {
		fatal(err)
	}
	notes(res)
	if changed {
		fmt.Fprintf(os.Stderr, "bites-doc: wrote %s for %s\n", docgen.FileName, strings.Join(res.Types, ", "))
	}
}

func notes(res *docgen.Result) {
	for _, n := range res.Notes {
		fmt.Fprintln(os.Stderr, "bites-doc: "+n)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "bites-doc:", err)
	os.Exit(1)
}
