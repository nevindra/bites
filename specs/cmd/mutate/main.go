// Command mutate brings back, one at a time, each bug a spec folder plants, and runs the test that
// must then fail (ADR 0096, "Each plant has a mutation of the code"): it applies the edits of
// mutations.json, runs the named test in its package, and restores the code. A mutation the
// test survives is an error, and so is one whose text is no longer found exactly once.
//
//	cd specs && BITES_PG_URL=postgres://... go run ./cmd/mutate pgjobs-lease [more folders]
//
// It exits 1 when a mutation survives or cannot be applied, and restores every file it edited,
// on an interrupt too.
package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nevindra/bites/specs/spectest"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./cmd/mutate <spec folder> ... (such as pgjobs-lease)")
		os.Exit(2)
	}
	root := spectest.Root()
	failed := false
	for _, name := range os.Args[1:] {
		f, err := spectest.Load(filepath.Join(root, "specs", name))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			failed = true
			continue
		}
		if len(f.Mutations) == 0 {
			fmt.Fprintf(os.Stderr, "%s: no mutation in mutations.json\n", name)
			failed = true
		}
		for _, m := range f.Mutations {
			ok, out := run(root, m)
			switch {
			case ok:
				fmt.Printf("ok    %s %s: the test fails with the bug back\n", name, m.Plant)
			default:
				fmt.Printf("FAIL  %s %s: %s\n", name, m.Plant, out)
				failed = true
			}
		}
	}
	if failed {
		os.Exit(1)
	}
}

// run applies m, runs its test and restores the code; ok is true when the test failed.
func run(root string, m spectest.Mutation) (bool, string) {
	saved := map[string][]byte{}
	restore := func() {
		for p, b := range saved {
			os.WriteFile(p, b, 0o644)
		}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	go func() {
		if _, ok := <-sig; ok {
			restore()
			os.Exit(130)
		}
	}()
	defer restore()
	for _, e := range m.Edits {
		p := filepath.Join(root, e.File)
		b, ok := saved[p]
		if !ok {
			var err error
			if b, err = os.ReadFile(p); err != nil {
				return false, err.Error()
			}
			saved[p] = b
		}
		cur, _ := os.ReadFile(p)
		if n := bytes.Count(cur, []byte(e.Find)); n != 1 {
			return false, fmt.Sprintf("its text is found %d times in %s, want once: move the mutation with the code", n, e.File)
		}
		if err := os.WriteFile(p, bytes.Replace(cur, []byte(e.Find), []byte(e.Replace), 1), 0o644); err != nil {
			return false, err.Error()
		}
	}
	cmd := exec.Command("go", "test", "-count=1", "-run", "^"+m.Test.Run+"$", ".")
	cmd.Dir = filepath.Join(root, m.Test.Dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return false, "the test passed with the bug back, so it does not guard it:\n" + string(out)
	}
	if strings.Contains(string(out), "[build failed]") || strings.Contains(string(out), "SKIP") && !strings.Contains(string(out), "--- FAIL") {
		return false, "the test did not run against the mutation (a build failure or a skip):\n" + string(out)
	}
	return true, ""
}
