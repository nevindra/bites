// Command release tags the core and every module of the repository for one version, in dependency
// order (ADR 0070).
//
//	go run ./cmd/release v0.1.0            print the plan; change nothing (the default)
//	go run ./cmd/release -pin v0.1.0       rewrite each module's go.mod to require that version
//	go run ./cmd/release -create v0.1.0    create the tags
//
// The core is tagged first as vX.Y.Z, then each module as modules/<name>/vX.Y.Z, a module after
// every module it requires. Every tag is on HEAD. The command refuses a tree with uncommitted
// changes, a version that is not vMAJOR.MINOR.PATCH (a prerelease suffix is allowed), a version
// for which any of the tags already exists, and a module whose go.mod does not require the
// core and the modules beside it at exactly that version or still replaces one of them: -pin
// writes those lines, and the change is committed by hand before -create. A module under examples/
// is pinned and checked the same way, is never tagged and keeps its replace lines. -pin changes go.mod
// files and nothing else; -create changes the tags and nothing else; neither commits or pushes.
// -create states the version and the commit before it tags and prints the push command after.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var versionRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)

// module is a go.mod of the repository that is tagged.
type module struct {
	Path string   // import path of the module
	Dir  string   // relative to the repository root, "." for the core
	Tag  string   // the tag prefix: "" for the core, "modules/<name>/" for a module
	Deps []string // module paths of the repository it requires
	// Replaced holds the repository modules that its go.mod replaces.
	Replaced []string
	// Pinned maps each repository module it requires to the version it requires.
	Pinned map[string]string
}

func main() {
	pin := flag.Bool("pin", false, "write the version into each module's go.mod and drop the replace lines of repository modules")
	create := flag.Bool("create", false, "create the tags (the default prints the plan and creates nothing)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: release [-pin | -create] vX.Y.Z")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 || (*pin && *create) {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(".", flag.Arg(0), *pin, *create, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func run(root, version string, pin, create bool, out io.Writer) error {
	if !versionRE.MatchString(version) {
		return fmt.Errorf("%q is not a version: write it as vMAJOR.MINOR.PATCH, v0.1.0 for example", version)
	}
	mods, examples, err := discover(root)
	if err != nil {
		return err
	}
	order, err := dependencyOrder(mods)
	if err != nil {
		return err
	}
	if pin {
		return writePins(root, append(order, examples...), version, out)
	}
	var problems []error
	for _, check := range []func() error{
		func() error { return cleanTree(root) },
		func() error { return freeTags(root, order, version) },
		func() error { return checkPins(append(order, examples...), version) },
	} {
		if err := check(); err != nil {
			problems = append(problems, err)
		}
	}
	head, err := git(root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	head = strings.TrimSpace(head)
	if !create {
		fmt.Fprintf(out, "dry run: nothing is created. Version %s at commit %s, in this order:\n", version, head)
		for _, m := range order {
			fmt.Fprintf(out, "  git tag %s\n", m.Tag+version)
		}
		if len(problems) > 0 {
			fmt.Fprintln(out, "not ready to create:")
			return errors.Join(problems...)
		}
		fmt.Fprintf(out, "ready: go run ./cmd/release -create %s\n", version)
		return nil
	}
	if len(problems) > 0 {
		return errors.Join(problems...)
	}
	fmt.Fprintf(out, "tagging version %s at commit %s\n", version, head)
	for _, m := range order {
		if _, err := git(root, "tag", m.Tag+version, head); err != nil {
			return fmt.Errorf("%w (tags created before this one stay: delete them with git tag -d before trying again)", err)
		}
		fmt.Fprintf(out, "  created %s\n", m.Tag+version)
	}
	fmt.Fprintf(out, "nothing is pushed. To publish, in this order: git push origin")
	for _, m := range order {
		fmt.Fprintf(out, " %s", m.Tag+version)
	}
	fmt.Fprintln(out)
	return nil
}

// discover reads the core's go.mod, that of every folder under modules/, and that of every folder
// under examples/. An example is returned apart: it is built against the modules beside it, so its
// requires follow the release, and it is never tagged.
func discover(root string) (mods, examples []*module, err error) {
	core, err := readModule(root, ".")
	if err != nil {
		return nil, nil, err
	}
	mods = []*module{core}
	for _, folder := range []string{"modules", "examples"} {
		files, err := filepath.Glob(filepath.Join(root, folder, "*", "go.mod"))
		if err != nil {
			return nil, nil, err
		}
		sort.Strings(files)
		for _, gm := range files {
			rel, _ := filepath.Rel(root, filepath.Dir(gm))
			m, err := readModule(root, filepath.ToSlash(rel))
			if err != nil {
				return nil, nil, err
			}
			if folder == "examples" {
				examples = append(examples, m)
				continue
			}
			m.Tag = filepath.ToSlash(rel) + "/"
			mods = append(mods, m)
		}
	}
	for _, m := range mods {
		m.keepOnly(core.Path)
	}
	for _, m := range examples {
		m.keepOnly(core.Path)
		m.Replaced = nil // an example builds against the checkout, so its replace lines stay
	}
	return mods, examples, nil
}

// keepOnly drops from m the requires and replaces of modules outside the repository repo.
func (m *module) keepOnly(repo string) {
	inRepo := func(p string) bool { return p == repo || strings.HasPrefix(p, repo+"/") }
	var deps, rep []string
	for p := range m.Pinned {
		if inRepo(p) {
			deps = append(deps, p)
		} else {
			delete(m.Pinned, p)
		}
	}
	for _, p := range m.Replaced {
		if inRepo(p) {
			rep = append(rep, p)
		}
	}
	sort.Strings(deps)
	sort.Strings(rep)
	m.Deps, m.Replaced = deps, rep
}

func readModule(root, dir string) (*module, error) {
	cmd := exec.Command("go", "mod", "edit", "-json")
	cmd.Dir = filepath.Join(root, filepath.FromSlash(dir))
	cmd.Env = append(os.Environ(), "GOWORK=off")
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("reading %s/go.mod: %w", dir, err)
	}
	var j struct {
		Module  struct{ Path string }
		Require []struct{ Path, Version string }
		Replace []struct{ Old struct{ Path string } }
	}
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, err
	}
	m := &module{Path: j.Module.Path, Dir: dir, Pinned: map[string]string{}}
	for _, r := range j.Require {
		m.Pinned[r.Path] = r.Version
	}
	for _, r := range j.Replace {
		m.Replaced = append(m.Replaced, r.Old.Path)
	}
	return m, nil
}

// dependencyOrder puts the core first and every module after the modules it requires, the rest
// by name, and refuses a cycle.
func dependencyOrder(mods []*module) ([]*module, error) {
	byPath := map[string]*module{}
	for _, m := range mods {
		byPath[m.Path] = m
	}
	var out []*module
	state := map[string]int{} // 1 visiting, 2 done
	var visit func(m *module, via []string) error
	visit = func(m *module, via []string) error {
		switch state[m.Path] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("modules require each other in a cycle: %s", strings.Join(append(via, m.Path), " -> "))
		}
		state[m.Path] = 1
		for _, d := range m.Deps {
			dm, ok := byPath[d]
			if !ok {
				return fmt.Errorf("%s requires %s, which is not a folder of this repository", m.Path, d)
			}
			if err := visit(dm, append(via, m.Path)); err != nil {
				return err
			}
		}
		state[m.Path] = 2
		out = append(out, m)
		return nil
	}
	for _, m := range mods { // the core has no repository deps, so it comes out first
		if err := visit(m, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func cleanTree(root string) error {
	s, err := git(root, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if lines := strings.Split(strings.TrimSpace(s), "\n"); lines[0] != "" {
		more := ""
		if len(lines) > 8 {
			more = fmt.Sprintf("\n(and %d more)", len(lines)-8)
			lines = lines[:8]
		}
		return fmt.Errorf("the working tree has uncommitted changes, so the tags would name a commit that is not what is on disk: commit or discard them first:\n%s%s", strings.Join(lines, "\n"), more)
	}
	return nil
}

func freeTags(root string, order []*module, version string) error {
	var taken []string
	for _, m := range order {
		s, err := git(root, "tag", "-l", m.Tag+version)
		if err != nil {
			return err
		}
		if strings.TrimSpace(s) != "" {
			taken = append(taken, m.Tag+version)
		}
	}
	if len(taken) > 0 {
		return fmt.Errorf("version %s already exists (%s): a published version is never moved, so choose the next one", version, strings.Join(taken, ", "))
	}
	return nil
}

// checkPins refuses a module whose go.mod would release a different core than the tag it gets.
func checkPins(order []*module, version string) error {
	var bad []string
	for _, m := range order {
		for _, d := range m.Deps {
			if m.Pinned[d] != version {
				bad = append(bad, fmt.Sprintf("%s requires %s at %s, not %s", m.Dir, d, m.Pinned[d], version))
			}
		}
		for _, r := range m.Replaced {
			bad = append(bad, fmt.Sprintf("%s still replaces %s", m.Dir, r))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("go.mod files that do not name the version being released (run go run ./cmd/release -pin <version>, then commit):\n  %s", strings.Join(bad, "\n  "))
	}
	return nil
}

// writePins rewrites the requires and drops the replaces that checkPins would refuse.
func writePins(root string, order []*module, version string, out io.Writer) error {
	for _, m := range order {
		var args []string
		for _, d := range m.Deps {
			args = append(args, "-require="+d+"@"+version)
		}
		for _, r := range m.Replaced {
			args = append(args, "-dropreplace="+r)
		}
		if len(args) == 0 {
			continue
		}
		cmd := exec.Command("go", append([]string{"mod", "edit"}, args...)...)
		cmd.Dir = filepath.Join(root, filepath.FromSlash(m.Dir))
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if b, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go mod edit in %s: %v: %s", m.Dir, err, b)
		}
		fmt.Fprintf(out, "pinned %s to %s\n", m.Dir, version)
	}
	fmt.Fprintln(out, "go.mod files are changed and nothing is committed: review the diff, commit it, then run the dry run")
	return nil
}

func git(root string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	b, err := cmd.CombinedOutput()
	if err != nil {
		return string(b), fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(b)))
	}
	return string(b), nil
}
