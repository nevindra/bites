package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/nevindra/bites/internal/docgen"
)

// runDoc implements `bites doc [-dir path] [-types a,b] [-check]`, generating Descriptions and
// DeprecatedFields methods from struct field doc comments (ADR 0072).
func runDoc(args []string, _, stderr io.Writer) int {
	fs := flag.NewFlagSet("bites doc", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "the package directory")
	types := fs.String("types", "", "comma-separated type names; every documented struct when empty")
	check := fs.Bool("check", false, "write nothing; exit 1 if the generated file is out of date")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bites doc: unexpected argument %q; use -dir to name a package directory\n", fs.Arg(0))
		return 2
	}
	var opt docgen.Options
	if *types != "" {
		opt.Types = strings.Split(*types, ",")
	}
	printNotes := func(res *docgen.Result) {
		if res == nil {
			return
		}
		for _, n := range res.Notes {
			fmt.Fprintln(stderr, "bites doc: "+n)
		}
	}
	if *check {
		res, err := docgen.Check(*dir, opt)
		printNotes(res)
		if err != nil {
			fmt.Fprintln(stderr, "bites doc:", err)
			return 1
		}
		return 0
	}
	res, changed, err := docgen.Write(*dir, opt)
	if err != nil {
		fmt.Fprintln(stderr, "bites doc:", err)
		return 1
	}
	printNotes(res)
	if changed {
		fmt.Fprintf(stderr, "bites doc: wrote %s for %s\n", docgen.FileName, strings.Join(res.Types, ", "))
	}
	return 0
}
