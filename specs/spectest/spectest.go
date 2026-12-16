// Package spectest checks the specs of bites (ADR 0096): it reads a spec folder, runs its
// configurations with the model checker, gives the model's shortest run to each planted bug, and
// checks that a run recorded from the real code is a behaviour of the spec.
//
// A spec folder under specs/ holds one <Name>.tla, one or more .cfg files, a README.md and a
// mutations.json. Each .cfg starts with its header:
//
//	\* expect: ok | violation <Property>
//	\* tier: quick | full | manual
//	\* why: <required for a violation and for manual>
//	\* plant: <Constant> ...   (constants TRUE in the code; FALSE brings a bug back)
//
// The README names the commit the spec was last read against the code at, and the files and
// functions it follows:
//
//	Last verified against the code: <commit> (<date>)
//	Sources: `modules/pg/jobs/service.go` (Client.record, Client.rescue), `modules/pg/jobs/kind.go` (Job.Fence)
//
// The model checker is tlz (https://github.com/nevindra/tlz); install it in PATH or set BITES_TLZ.
package spectest

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Root is the repository's root: the folder that holds specs/.
func Root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(filepath.Dir(filepath.Dir(file)))
}

// Folder is one spec folder, read by Load.
type Folder struct {
	Dir       string // absolute
	Name      string // the module, <Name>.tla
	Configs   []Config
	README    Readme
	Mutations []Mutation
}

// Config is one .cfg file of a folder and what its header says.
type Config struct {
	Path      string   // absolute
	Expect    string   // "ok" or "violation"
	Violation string   // the property a violation config expects to fail
	Tier      string   // "quick", "full" or "manual"
	Why       string   // why a violation is expected, or why the config is manual
	Plants    []string // constants TRUE in the code whose FALSE brings a bug back
}

// Base is the file name of the config.
func (c Config) Base() string { return filepath.Base(c.Path) }

// Readme is what the runner reads of a folder's README.md.
type Readme struct {
	Verified string   // the commit of "Last verified against the code"
	Sources  []Source // the files the spec follows
	Behind   string   // "Behind its code: <why>", when the spec is known to be behind
}

// Source is one file a spec follows, with the functions it models; none means the whole file.
type Source struct {
	File  string   // relative to the repository's root
	Funcs []string // "Func" or "Type.Method"
}

// Mutation is a bug brought back on purpose: the edits that undo a plant's guard in the code, and
// the test that must then fail.
type Mutation struct {
	Plant string `json:"plant"`
	Test  struct {
		Dir string `json:"dir"` // the package's folder, from the repository's root: "specs/pgjobs-lease", "modules/pg/jobs"
		Run string `json:"run"` // the -run pattern
	} `json:"test"`
	Edits []Edit `json:"edits"`
}

// Edit replaces Find, which must occur exactly once in File, with Replace.
type Edit struct {
	File    string `json:"file"` // relative to the repository's root
	Find    string `json:"find"`
	Replace string `json:"replace"`
}

var (
	verifiedRe = regexp.MustCompile(`(?m)^Last verified against the code: ([0-9a-f]{7,40}) \((\d{4}-\d{2}-\d{2})\)\s*$`)
	sourcesRe  = regexp.MustCompile(`(?m)^Sources: (.+)$`)
	sourceRe   = regexp.MustCompile("`([^`]+)`(?: \\(([^)]*)\\))?")
	behindRe   = regexp.MustCompile(`(?m)^Behind its code: (.+)$`)
	headerRe   = regexp.MustCompile(`^\\\* (expect|tier|why|plant): ?(.*)$`)
)

// Folders lists the spec folders under specs/: each folder with a .tla file.
func Folders() ([]string, error) {
	tlas, err := filepath.Glob(filepath.Join(Root(), "specs", "*", "*.tla"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range tlas {
		if d := filepath.Dir(f); !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Load reads a spec folder. Its errors name the file and what is missing or malformed.
func Load(dir string) (Folder, error) {
	f := Folder{Dir: dir}
	tlas, _ := filepath.Glob(filepath.Join(dir, "*.tla"))
	if len(tlas) != 1 {
		return f, fmt.Errorf("%s: a spec folder holds one .tla file, found %d", rel(dir), len(tlas))
	}
	f.Name = strings.TrimSuffix(filepath.Base(tlas[0]), ".tla")
	cfgs, _ := filepath.Glob(filepath.Join(dir, "*.cfg"))
	if len(cfgs) == 0 {
		return f, fmt.Errorf("%s: no .cfg file", rel(dir))
	}
	var errs []error
	for _, p := range cfgs {
		c, err := readConfig(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		f.Configs = append(f.Configs, c)
	}
	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		errs = append(errs, fmt.Errorf("%s: no README.md: say what the spec models, what it leaves out, its configurations and calibration, and give the lines \"Last verified against the code\" and \"Sources\"", rel(dir)))
	} else if f.README, err = readReadme(dir, string(readme)); err != nil {
		errs = append(errs, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "mutations.json")); err == nil {
		if err := json.Unmarshal(b, &f.Mutations); err != nil {
			errs = append(errs, fmt.Errorf("%s: %v", rel(filepath.Join(dir, "mutations.json")), err))
		}
	}
	return f, errors.Join(errs...)
}

func readConfig(p string) (Config, error) {
	c := Config{Path: p}
	b, err := os.ReadFile(p)
	if err != nil {
		return c, err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		m := headerRe.FindStringSubmatch(sc.Text())
		if m == nil {
			if strings.HasPrefix(sc.Text(), `\*`) {
				continue // a comment after the header
			}
			break
		}
		switch v := strings.TrimSpace(m[2]); m[1] {
		case "expect":
			if v == "ok" {
				c.Expect = "ok"
			} else if p, ok := strings.CutPrefix(v, "violation "); ok && p != "" {
				c.Expect, c.Violation = "violation", p
			}
		case "tier":
			c.Tier = v
		case "why":
			c.Why = strings.TrimSpace(c.Why + " " + v)
		case "plant":
			c.Plants = append(c.Plants, strings.Fields(v)...)
		}
	}
	var errs []string
	if c.Expect == "" {
		errs = append(errs, `"\* expect: ok" or "\* expect: violation <Property>"`)
	}
	if !slices.Contains([]string{"quick", "full", "manual"}, c.Tier) {
		errs = append(errs, `"\* tier: quick | full | manual"`)
	}
	if (c.Expect == "violation" || c.Tier == "manual") && c.Why == "" {
		errs = append(errs, `"\* why:" (a violation and a manual configuration say why)`)
	}
	if c.Expect == "violation" && len(c.Plants) > 0 {
		errs = append(errs, "no plant line: a plant is planted in a configuration that expects ok")
	}
	if len(errs) > 0 {
		return c, fmt.Errorf("%s: the header lacks %s", rel(p), strings.Join(errs, ", "))
	}
	return c, nil
}

func readReadme(dir, s string) (Readme, error) {
	var r Readme
	var errs []string
	if m := verifiedRe.FindStringSubmatch(s); m != nil {
		r.Verified = m[1]
	} else {
		errs = append(errs, `"Last verified against the code: <commit> (<YYYY-MM-DD>)"`)
	}
	if m := sourcesRe.FindStringSubmatch(s); m != nil {
		for _, sm := range sourceRe.FindAllStringSubmatch(m[1], -1) {
			src := Source{File: sm[1]}
			for _, fn := range strings.Split(sm[2], ",") {
				if fn = strings.TrimSpace(fn); fn != "" {
					src.Funcs = append(src.Funcs, fn)
				}
			}
			r.Sources = append(r.Sources, src)
		}
	}
	if len(r.Sources) == 0 {
		errs = append(errs, "\"Sources: `path` (Func, Type.Method), ...\"")
	}
	if m := behindRe.FindStringSubmatch(s); m != nil {
		r.Behind = m[1]
	}
	if len(errs) > 0 {
		return r, fmt.Errorf("%s: the README lacks %s", rel(filepath.Join(dir, "README.md")), strings.Join(errs, " and "))
	}
	return r, nil
}

// rel is p relative to the repository's root, for a message.
func rel(p string) string {
	if r, err := filepath.Rel(Root(), p); err == nil {
		return filepath.ToSlash(r)
	}
	return p
}

// Checker is the path of tlz, from BITES_TLZ or PATH. In CI a missing checker fails the test;
// locally it skips, saying how to install tlz.
func Checker(t testing.TB) string {
	t.Helper()
	if p := os.Getenv("BITES_TLZ"); p != "" {
		return p
	}
	if p, err := exec.LookPath("tlz"); err == nil {
		return p
	}
	const msg = "tlz is not installed, so the model is not checked; install it with `curl -fsSL https://raw.githubusercontent.com/nevindra/tlz/main/install.sh | sh` (https://github.com/nevindra/tlz), or set BITES_TLZ to its path"
	if os.Getenv("CI") != "" {
		t.Fatal(msg)
	}
	t.Skip(msg)
	return ""
}

// Step is one state of a model's run: the action that led to it (empty for the first) and the
// value of every variable, as TLA+ writes it (tlz schema 2 writes TLA+ text under stateText).
type Step struct {
	Action string            `json:"action"`
	State  map[string]string `json:"stateText"`
}

// Result is what one run of the model checker found.
type Result struct {
	Status   string `json:"status"` // "ok", "invariant", "liveness", "deadlock", ...
	Name     string `json:"name"`   // the property that failed
	Distinct int    `json:"distinct"`
	Trace    []Step `json:"trace"`
	Output   string `json:"-"`
}

// Violated says whether the run failed on a property.
func (r Result) Violated() bool { return r.Status != "ok" }

// Check runs one configuration of f and returns what the checker found, from the cache when the
// spec, the configuration and the checker are unchanged and the result was kept. keep says
// whether a result may be kept: only one that matched what the caller expected.
func Check(t testing.TB, f Folder, cfgPath, cfgText string, keep func(Result) bool) Result {
	t.Helper()
	bin := Checker(t)
	tla, err := os.ReadFile(filepath.Join(f.Dir, f.Name+".tla"))
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	h.Write(tla)
	h.Write([]byte{0})
	h.Write([]byte(cfgText))
	h.Write([]byte{0})
	h.Write([]byte(version(t, bin)))
	key := hex.EncodeToString(h.Sum(nil))
	cache := cacheDir()
	if cache != "" && os.Getenv("BITES_SPECS_NO_CACHE") == "" {
		if b, err := os.ReadFile(filepath.Join(cache, key+".json")); err == nil {
			var r Result
			if json.Unmarshal(b, &r) == nil {
				return r
			}
		}
	}
	tmp := filepath.Join(t.TempDir(), filepath.Base(cfgPath))
	if err := os.WriteFile(tmp, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-json", "-workers", "auto", "-config", tmp, f.Name+".tla")
	cmd.Dir = f.Dir
	out, _ := cmd.CombinedOutput()
	var r Result
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &r); err != nil || r.Status == "" {
		t.Fatalf("%s with %s: the checker gave no result:\n%s", rel(filepath.Join(f.Dir, f.Name+".tla")), rel(cfgPath), out)
	}
	r.Output = string(out)
	if cache != "" && keep(r) {
		if b, err := json.Marshal(r); err == nil {
			os.MkdirAll(cache, 0o755)
			os.WriteFile(filepath.Join(cache, key+".json"), b, 0o644)
		}
	}
	return r
}

func cacheDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "bites-specs")
}

func version(t testing.TB, bin string) string {
	out, _ := exec.Command(bin, "-version").Output()
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return first
}

// Planted is the text of cfg with plant set to FALSE.
func Planted(t testing.TB, cfg Config, plant string) string {
	t.Helper()
	b, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^(\s*` + regexp.QuoteMeta(plant) + `\s*=\s*)TRUE\s*$`)
	if !re.Match(b) {
		t.Fatalf("%s plants %s, which it does not set to TRUE", rel(cfg.Path), plant)
	}
	return string(re.ReplaceAll(b, []byte("${1}FALSE")))
}

// PlantedRun is the model's shortest run to the property the bug planted by setting plant FALSE
// in cfg breaks. It fails the test when the planted bug breaks nothing: the plant guards nothing
// at these bounds, and the list of plants is wrong.
func PlantedRun(t testing.TB, f Folder, cfg Config, plant string) []Step {
	t.Helper()
	r := Check(t, f, cfg.Path, Planted(t, cfg, plant), Result.Violated)
	if !r.Violated() {
		t.Fatalf("%s with %s = FALSE breaks no property: the plant guards nothing here; take it off the plant line", rel(cfg.Path), plant)
	}
	return r.Trace
}

// ConfigNamed is the configuration of f whose file is name.
func (f Folder) ConfigNamed(t testing.TB, name string) Config {
	t.Helper()
	for _, c := range f.Configs {
		if c.Base() == name {
			return c
		}
	}
	t.Fatalf("%s has no configuration %s", rel(f.Dir), name)
	return Config{}
}

// Recorder holds a run of the real code, one observation per step of the model, for Conform.
type Recorder struct {
	lines []observation
}

type observation struct {
	Action string         `json:"action,omitempty"`
	State  map[string]any `json:"state"`
}

// Observe records one step: the model's action that happened (empty for the initial state) and
// the values of some of the spec's variables after it, read from the code's own state (the
// database, the object), never from the test's bookkeeping.
func (r *Recorder) Observe(action string, state map[string]any) {
	r.lines = append(r.lines, observation{Action: action, State: state})
}

// Len is how many observations were recorded.
func (r *Recorder) Len() int { return len(r.lines) }

// String is the recorded run, one observation a line.
func (r *Recorder) String() string {
	var b strings.Builder
	for _, l := range r.lines {
		j, _ := json.Marshal(l)
		b.Write(j)
		b.WriteByte('\n')
	}
	return b.String()
}

// Conform checks that the recorded run is a behaviour of f under cfg (with its plants TRUE),
// and fails the test with the checker's report when it is not.
func Conform(t testing.TB, f Folder, cfg Config, rec *Recorder) {
	t.Helper()
	bin := Checker(t)
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the recorded run of the code is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, out, rec)
	}
}
