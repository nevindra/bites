// Package sqlitemigraterun checks modules/sqlite's Pool.Migrate against SqliteMigrateRun.tla
// (ADR 0096): it drives the real Migrate of several pools on one file, each pool a process, through
// every run the model gives for a planted bug and through seeded random orders, and checks that
// what the file went through is a behaviour of the spec.
//
// It reaches the code only through what sqlite exports. Each pool's Options.Observers holds a gate:
// the Observer is told of each statement of Migrate on the goroutine that ran it, inside the
// version's transaction, and blocks there until the test lets it go. So a process is held after
// each read of the check it makes before any lock (the model's Check: it stays at the last one
// until the model's Begin), after CREATE TABLE IF NOT EXISTS (its BEGIN has taken the write lock: the model's Begin), after the
// read of bites_migrations (Read) and after the record (Apply), and its COMMIT is the release of
// the last. A conversion to WAL is a step inside the driver's open that no Observer sees, so the
// model's OpenConvert is played by a connection the test holds on the new file with BEGIN
// EXCLUSIVE, the lock the conversion takes, and its ConvertDone is that connection's end and the
// pool's open that turns the file to WAL.
package sqlitemigraterun

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/specs/spectest"
)

const (
	versions = 2                     // Versions of the configurations
	busy     = 20 * time.Millisecond // each pool's BusyTimeout: far below how long the test holds a lock
	refused  = 300 * time.Millisecond
	patience = 10 * time.Second
)

var names = []string{"p1", "p2", "p3"} // Processes of SqliteMigrateRun.cfg; p3 is in Older

// The set of the newest code, and of the code before it (Older), which holds version 1 alone.
// Version 1's CREATE TABLE fails if it runs twice, as most migrations do; fx counts each version's
// commits, which is the model's applied.
var (
	newest = migrate.Set{Name: "app", Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE fx (v INTEGER NOT NULL) STRICT; INSERT INTO fx VALUES (1)`},
		{Version: 2, SQL: `INSERT INTO fx VALUES (2)`},
	}}
	older = migrate.Set{Name: "app", Migrations: newest.Migrations[:1]}
)

func TestMain(m *testing.M) {
	// Migrate logs each version it applies at Info on the default logger.
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

type gateKey struct{}

// arrival is a statement of Migrate a process's Observer was told of, holding the process there.
type arrival struct {
	p    int
	verb string
	err  error
}

// proc is one process: its pool on the shared file, and where its Migrate is.
type proc struct {
	name    string
	target  int
	pool    *sqlite.Pool
	release chan struct{}
	ret     chan error // Migrate's result, once started
	started bool
	passed  bool   // its check is done, so what its Observer is told of now are a step's statements
	parked  bool   // held at the last read of its check, not yet at BEGIN
	events  int    // statements of a step its Observer was told of
	at      int    // the ordinal (events-1)%4 of the statement it is held at, or -1
	pc      string // the model's pc, "" when the code does not tell it yet
}

type rig struct {
	t        *testing.T
	ctx      context.Context
	mctx     context.Context // Migrate's: carries the gate, ends with the test
	path     string
	procs    []*proc
	arrivals chan arrival
	stash    []arrival // arrivals taken while waiting for something else, in order
	stop     chan struct{}
	conv     *sql.DB // the connection that plays a conversion, while it holds the file
	convBy   int
	reader   *sql.DB
	rec      spectest.Recorder
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, ctx: context.Background(), path: filepath.Join(t.TempDir(), "app.db"), arrivals: make(chan arrival), stop: make(chan struct{}), convBy: -1}
	for i, n := range names {
		p := &proc{name: n, target: versions, release: make(chan struct{}), at: -1, pc: "open"}
		if n == "p3" {
			p.target = versions - 1
		}
		p.pool = sqlite.Open(r.path, sqlite.Options{BusyTimeout: busy, SlowQuery: -1, Observers: []sqlite.Observer{r.gate(i)}})
		r.procs = append(r.procs, p)
	}
	mctx, cancel := context.WithCancel(context.WithValue(r.ctx, gateKey{}, true))
	r.mctx = mctx
	t.Cleanup(func() {
		close(r.stop)
		cancel()
		if r.conv != nil {
			r.conv.Close()
		}
		for _, p := range r.procs {
			if p.started {
				select {
				case <-p.ret:
				case <-time.After(patience):
					t.Errorf("%s: Migrate did not return after the test", p.name)
				}
			}
			p.pool.Close()
		}
		if r.reader != nil {
			r.reader.Close()
		}
	})
	r.observe("")
	return r
}

// gate is process i's Observer: a statement of Migrate holds the process until the test lets it go.
func (r *rig) gate(i int) sqlite.Observer {
	return func(ctx context.Context, e sqlite.Event) {
		if ctx.Value(gateKey{}) == nil {
			return // a statement of the test's own, not of Migrate
		}
		select {
		case r.arrivals <- arrival{p: i, verb: e.Verb, err: e.Err}:
		case <-r.stop:
			return
		}
		select {
		case <-r.procs[i].release:
		case <-r.stop:
		}
	}
}

// start runs process i's Migrate on a goroutine of its own.
func (r *rig) start(i int) {
	p := r.procs[i]
	if p.started {
		return
	}
	p.started = true
	p.ret = make(chan error, 1)
	set := newest
	if p.target < versions {
		set = older
	}
	ret := p.ret
	go func() { ret <- p.pool.Migrate(r.mctx, set) }()
}

// ---- what the file says

// wal reads the file's header: bytes 18 and 19 are 2 in a WAL database.
func (r *rig) wal() bool {
	b, err := os.ReadFile(r.path)
	return err == nil && len(b) >= 20 && b[18] == 2 && b[19] == 2
}

// read is the spec's variables the file holds: wal, table, recorded and applied, read on a
// connection of the test's own (a WAL reader sees what is committed, beside the writer). Before
// the file is a WAL database it is empty, or held by the conversion, and holds no table.
func (r *rig) read() map[string]any {
	st := map[string]any{"wal": r.wal(), "table": false, "recorded": 0, "applied": []int{0, 0}}
	if !st["wal"].(bool) {
		if fi, err := os.Stat(r.path); err == nil && fi.Size() > 0 && r.conv == nil {
			r.t.Fatalf("the file holds data and is not a WAL database")
		}
		return st
	}
	if r.reader == nil {
		db, err := sql.Open("sqlite", "file:"+r.path+"?mode=ro&_pragma=busy_timeout(5000)")
		if err != nil {
			r.t.Fatal(err)
		}
		r.reader = db
	}
	var n int
	if err := r.reader.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name = ?`, migrate.Table).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	if n == 0 {
		return st
	}
	st["table"] = true
	var rec int
	if err := r.reader.QueryRow(`SELECT coalesce(max(version), 0) FROM ` + migrate.Table + ` WHERE set_name = 'app'`).Scan(&rec); err != nil {
		r.t.Fatal(err)
	}
	st["recorded"] = rec
	if err := r.reader.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name = 'fx'`).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	if n > 0 {
		applied := make([]int, versions)
		for v := 1; v <= versions; v++ {
			if err := r.reader.QueryRow(`SELECT count(*) FROM fx WHERE v = ?`, v).Scan(&applied[v-1]); err != nil {
				r.t.Fatal(err)
			}
		}
		st["applied"] = applied
	}
	return st
}

// observe records a step: what the file holds, and the pc of each process as its code told it (its
// Observer's statement, its Migrate's return); a pc the code has not told yet is left out.
func (r *rig) observe(action string) {
	st := r.read()
	pc := map[string]any{}
	partial := false
	for _, p := range r.procs {
		if p.pc == "" {
			partial = true
			continue
		}
		pc[p.name] = p.pc
	}
	if partial {
		pc["..."] = 0
	}
	st["pc"] = pc
	r.rec.Observe(action, st)
}

// ---- the steps

// arrive takes the next statement process i's Observer is told of, checking it is the one its
// transaction runs at that point: CREATE TABLE IF NOT EXISTS, the read, the version's SQL, the
// record.
func (r *rig) arrive(a arrival) {
	p := r.procs[a.p]
	p.events++
	p.at = (p.events - 1) % 4
	if a.err != nil {
		r.t.Fatalf("%s: a statement of Migrate failed: %v; the run so far:\n%s", p.name, a.err, r.rec.String())
	}
	if want := []string{"CREATE", "SELECT", "", "INSERT"}[p.at]; want != "" && a.verb != want {
		r.t.Fatalf("%s: statement %d of a step of Migrate is %s, want %s", p.name, p.at, a.verb, want)
	}
}

// returned takes process i's Migrate result: a failure is the bug the spec is about.
func (r *rig) returned(i int, err error) {
	p := r.procs[i]
	p.at, p.started, p.ret = -1, false, nil
	if err != nil {
		r.t.Fatalf("%s: Migrate failed: %v; the run so far:\n%s", p.name, err, r.rec.String())
	}
	p.pc = "done"
}

// next waits for the next thing a process's code does: a statement its Observer holds, or its
// Migrate's return. A Migrate that returns nil after its last commit was recorded, while another
// process went on (its pc not yet told), is taken here, and next answers an arrival of p -1.
func (r *rig) next(what string) (arrival, int, error, bool) {
	if len(r.stash) > 0 {
		a := r.stash[0]
		r.stash = r.stash[1:]
		return a, -1, nil, false
	}
	deadline := time.After(patience)
	for {
		for i, p := range r.procs {
			if p.ret != nil {
				select {
				case err := <-p.ret:
					if p.pc == "" && err == nil {
						r.returned(i, nil)
						return arrival{p: -1}, -1, nil, false
					}
					return arrival{}, i, err, true
				default:
				}
			}
		}
		select {
		case a := <-r.arrivals:
			return a, -1, nil, false
		case <-time.After(5 * time.Millisecond):
		case <-deadline:
			r.t.Fatalf("waiting for %s, no process did anything; the run so far:\n%s", what, r.rec.String())
		}
	}
}

// held is next, past the returns next takes itself.
func (r *rig) held(what string) (arrival, int, error, bool) {
	for {
		a, i, err, ret := r.next(what)
		if ret || a.p >= 0 {
			return a, i, err, ret
		}
	}
}

// holder is the process held inside its transaction (it holds the write lock), or -1.
func (r *rig) holder() int {
	for i, p := range r.procs {
		if p.at >= 0 {
			return i
		}
	}
	return -1
}

// waiting is whether a process's Migrate runs and can go on: it is not held at its check, none
// holds the write lock, and no conversion holds the file.
func (r *rig) waiting() bool {
	if r.holder() >= 0 {
		return false
	}
	for _, p := range r.procs {
		if p.started && !p.parked && (r.conv == nil || p.pc != "open") {
			return true
		}
	}
	return false
}

// settle records what the code does on its own once a step lets it: a process whose open was
// waiting for a conversion and now checks, a waiting process that takes the write lock (Begin),
// and a Migrate that returns.
func (r *rig) settle() {
	for r.waiting() {
		a, i, err, ret := r.next("a waiting process to check or take the write lock")
		if ret {
			r.returned(i, err)
			r.observe("")
			r.t.Fatalf("%s: Migrate returned while waiting for the lock", r.procs[i].name)
		}
		switch {
		case a.p < 0:
		case r.procs[a.p].passed:
			r.begun(a)
		default:
			r.checking(a)
		}
	}
}

// from waits for the next statement process i's Observer holds, keeping the other processes' for
// later.
func (r *rig) from(i int, what string) arrival {
	var earlier, later []arrival
	earlier, r.stash = r.stash, nil
	for k, a := range earlier {
		if a.p == i {
			r.stash = append(earlier[:k:k], earlier[k+1:]...)
			return a
		}
	}
	for {
		a, j, err, ret := r.held(what)
		if ret {
			r.returned(j, err)
			r.t.Fatalf("%s: Migrate returned while the test waited for %s", r.procs[j].name, what)
		}
		if a.p == i {
			r.stash = append(earlier, later...)
			return a
		}
		later = append(later, a)
	}
}

// finishes waits for process i's Migrate to return, keeping other processes' statements for later.
func (r *rig) finishes(i int) {
	var earlier, later []arrival
	earlier, r.stash = r.stash, nil
	for {
		a, j, err, ret := r.held(r.procs[i].name + "'s return")
		if ret && j == i {
			r.returned(i, err)
			break
		}
		if ret {
			r.returned(j, err)
			r.t.Fatalf("%s: Migrate returned while waiting", r.procs[j].name)
		}
		later = append(later, a)
	}
	r.stash = append(earlier, later...)
}

// checking takes a process through the check Migrate makes before it takes the write lock, from
// its first read: the read of sqlite_schema and, with the table there, of the versions. A process
// with every version of its code recorded returns; any other is held at its last read, parked,
// until the model's Begin lets it go on to BEGIN.
func (r *rig) checking(a arrival) {
	i := a.p
	p := r.procs[i]
	if p.pc == "open" {
		p.pc = "check"
		r.observe("OpenWal")
	}
	read := func(a arrival) {
		if a.err != nil || a.verb != "SELECT" {
			r.t.Fatalf("%s: the check ran %s, answering %v; want its reads", p.name, a.verb, a.err)
		}
	}
	read(a)
	st := r.read()
	if st["table"].(bool) {
		r.let(i)
		read(r.from(i, p.name+"'s read of the versions"))
		if st["recorded"].(int) >= p.target {
			r.let(i)
			r.finishes(i)
			r.observe("Check")
			return
		}
	}
	p.passed, p.parked, p.pc = true, true, "begin"
	r.observe("Check")
}

// begun records a process's first statement of a step: its BEGIN took the write lock.
func (r *rig) begun(a arrival) {
	r.arrive(a)
	p := r.procs[a.p]
	if p.at != 0 {
		r.t.Fatalf("%s: arrived at statement %d with no step begun", p.name, p.at)
	}
	p.pc = "read"
	r.observe("Begin")
}

func (r *rig) let(i int) { r.procs[i].release <- struct{}{} }

// unpark lets a process held at its check go on to BEGIN.
func (r *rig) unpark(i int) {
	if p := r.procs[i]; p.parked {
		p.parked = false
		r.let(i)
	}
}

// step drives the code through the model's action for process i.
func (r *rig) step(action string, i int) {
	p := r.procs[i]
	switch action {
	case "OpenConvert":
		// The pool's first connection would turn the new file to WAL under its exclusive lock:
		// played by a connection of the test's own that holds that lock.
		db, err := sql.Open("sqlite", r.path)
		if err != nil {
			r.t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(`BEGIN EXCLUSIVE`); err != nil {
			r.t.Fatal(err)
		}
		r.conv, r.convBy = db, i
		p.pc = "converting"
		r.observe("OpenConvert")
	case "ConvertDone":
		if _, err := r.conv.Exec(`COMMIT`); err != nil {
			r.t.Fatal(err)
		}
		r.conv.Close()
		r.conv, r.convBy = nil, -1
		// The pool's open sets journal_mode WAL; an open waiting on the lock may have done it first
		// and race this open on SQLite's SHARED->EXCLUSIVE upgrade for PRAGMA journal_mode=WAL,
		// which returns SQLITE_BUSY immediately without waiting for busy_timeout.
		deadline := time.Now().Add(patience)
		for {
			_, err := p.pool.ExecContext(r.ctx, `SELECT 1`)
			if err == nil {
				break
			}
			if !strings.Contains(err.Error(), "SQLITE_BUSY") || time.Now().After(deadline) {
				r.t.Fatalf("%s: opening the file: %v", p.name, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !r.wal() {
			r.t.Fatal("the pool's open did not turn the file to WAL")
		}
		p.pc = "check"
		r.observe("ConvertDone")
		r.settle()
	case "OpenWal":
		if _, err := p.pool.ExecContext(r.ctx, `SELECT 1`); err != nil {
			r.t.Fatalf("%s: opening the WAL file: %v", p.name, err)
		}
		p.pc = "check"
		r.observe("OpenWal")
	case "Check":
		r.start(i)
		r.checking(r.from(i, p.name+"'s check"))
		r.settle()
	case "OpenBusy", "BeginBusy":
		// The planted model fails this process on the lock another holds; the code waits for it.
		r.start(i)
		r.unpark(i)
		select {
		case err := <-p.ret:
			r.returned(i, err)
			r.t.Fatalf("%s: Migrate returned while another held the lock", p.name)
		case a := <-r.arrivals:
			r.t.Fatalf("%s: a statement of Migrate ran (%s) while another held the lock, answering %v", r.procs[a.p].name, a.verb, a.err)
		case <-time.After(refused):
		}
	case "Begin":
		r.unpark(i)
		r.settle()
		if r.holder() < 0 {
			r.t.Fatalf("%s: the model begins here and the code took no write lock", p.name)
		}
	case "Read":
		var earlier []arrival
		r.let(i)
		a, j, err, ret := r.held(p.name + "'s read")
		if ret {
			r.returned(j, err)
			r.t.Fatalf("%s: Migrate returned before its read", r.procs[j].name)
		}
		if a.p != i {
			r.t.Fatalf("%s ran a statement while %s held the write lock", r.procs[a.p].name, p.name)
		}
		r.arrive(a)
		if st := r.read(); st["recorded"].(int) < p.target {
			p.pc = "apply"
			r.observe("Read")
			return
		}
		// Every version of its code is recorded: it commits and returns. A process waiting for the
		// lock can take it before the return is seen; its BEGIN is recorded after this Read.
		r.let(i)
		earlier, r.stash = r.stash, nil
		var later []arrival
		for {
			a, j, err, ret = r.held(p.name + "'s return")
			if ret && j == i {
				r.returned(i, err)
				break
			}
			if ret {
				r.returned(j, err)
				r.t.Fatalf("%s: Migrate returned while waiting", r.procs[j].name)
			}
			later = append(later, a)
		}
		r.stash = append(earlier, later...)
		r.observe("Read")
		r.settle()
	case "Apply":
		r.let(i)      // the read
		for range 2 { // the version's SQL, then the record
			a, j, err, ret := r.held(p.name + "'s version")
			if ret {
				r.returned(j, err)
				r.t.Fatalf("%s: Migrate returned while applying a version", r.procs[j].name)
			}
			if a.p != i {
				r.t.Fatalf("%s ran a statement while %s held the write lock", r.procs[a.p].name, p.name)
			}
			r.arrive(a)
			if p.at == 2 {
				r.let(i)
			}
		}
		p.pc = "commit"
		r.observe("Apply")
	case "Commit":
		r.let(i) // the record: the transaction commits
		p.at = -1
		a, j, err, ret := r.held(p.name + "'s commit")
		switch {
		case ret && j == i:
			r.returned(i, err)
			r.observe("Commit")
		case ret:
			r.returned(j, err)
			r.t.Fatalf("%s: Migrate returned while waiting", r.procs[j].name)
		case a.p == i:
			p.pc = "begin"
			r.observe("Commit")
			r.begun(a)
		default:
			// Another process took the lock. This one either returns (that was its last version)
			// or waits at its next BEGIN; the code tells which when it returns.
			p.pc = ""
			r.observe("Commit")
			r.begun(a)
		}
		r.settle()
	default:
		r.t.Fatalf("the model took %q, which this test does not drive", action)
	}
}

// finish lets every process go on until each Migrate has returned, recording each step.
func (r *rig) finish() {
	for range 100 {
		r.collect()
		if h := r.holder(); h >= 0 {
			r.step(map[int]string{0: "Read", 1: "Apply", 3: "Commit"}[r.procs[h].at], h)
			continue
		}
		if r.convBy >= 0 {
			r.step("ConvertDone", r.convBy)
			continue
		}
		if r.waiting() {
			r.settle()
			continue
		}
		moved := false
		for i, p := range r.procs {
			if p.parked {
				r.step("Begin", i)
				moved = true
				break
			}
			if !p.started && p.pc != "done" {
				switch {
				case p.pc == "check":
					r.step("Check", i)
				case r.wal():
					r.step("OpenWal", i)
				default:
					r.step("OpenConvert", i)
				}
				moved = true
				break
			}
		}
		if !moved {
			for _, p := range r.procs {
				if p.pc != "done" {
					r.t.Fatalf("%s did not finish; the run so far:\n%s", p.name, r.rec.String())
				}
			}
			return
		}
	}
	r.t.Fatalf("the run did not end; so far:\n%s", r.rec.String())
}

// collect takes the return of a process whose last commit was recorded before it returned.
func (r *rig) collect() {
	for i, p := range r.procs {
		if p.pc == "" && p.ret != nil {
			select {
			case err := <-p.ret:
				r.returned(i, err)
			default:
			}
		}
	}
}

// check holds the end of a run to the promise: each version recorded once and applied once.
func (r *rig) check() {
	st := r.read()
	if st["recorded"] != versions || !slices.Equal(st["applied"].([]int), []int{1, 1}) {
		r.t.Fatalf("the file holds %v, want both versions recorded and each applied once", st)
	}
}

var pcRe = regexp.MustCompile(`(p\d) :> "(\w+)"`)

func pcs(s spectest.Step) map[string]string {
	out := map[string]string{}
	for _, m := range pcRe.FindAllStringSubmatch(s.State["pc"], -1) {
		out[m[1]] = m[2]
	}
	return out
}

// actor is the process whose pc the model's step from a to b changed.
func actor(t *testing.T, a, b spectest.Step) int {
	pa, pb := pcs(a), pcs(b)
	for i, n := range names {
		if pa[n] != pb[n] {
			return i
		}
	}
	t.Fatalf("the model's step %s changed no process's pc", b.Action)
	return -1
}

func TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	c := f.ConfigNamed(t, "SqliteMigrateRun.cfg")
	for _, plant := range c.Plants {
		t.Run(c.Base()+"/"+plant, func(t *testing.T) {
			trace := spectest.PlantedRun(t, f, c, plant)
			r := newRig(t)
			for k := 1; k < len(trace); k++ {
				r.step(trace[k].Action, actor(t, trace[k-1], trace[k]))
			}
			r.finish()
			r.check()
			spectest.Conform(t, f, c, &r.rec)
		})
	}
}

func TestTheCodeFollowsTheModelInSeededRandomOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	c := f.ConfigNamed(t, "SqliteMigrateRun.cfg")
	for seed := uint64(1); seed <= 10; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 122))
			r := newRig(t)
			for range 16 {
				r.randomStep(rnd)
			}
			r.finish()
			r.check()
			spectest.Conform(t, f, c, &r.rec)
		})
	}
}

// randomStep takes one step the code can take now, chosen by rnd: a process opens (converting the
// new file, or waiting on its conversion), checks, begins (taking the write lock, or waiting for
// it), or the holder of the lock goes on.
func (r *rig) randomStep(rnd *rand.Rand) {
	r.collect()
	type choice struct {
		action string
		p      int
	}
	var cs []choice
	if h := r.holder(); h >= 0 {
		cs = append(cs, choice{map[int]string{0: "Read", 1: "Apply", 3: "Commit"}[r.procs[h].at], h})
	}
	for i, p := range r.procs {
		switch {
		case p.pc == "converting":
			cs = append(cs, choice{"ConvertDone", i})
		case p.pc == "open" && !p.started && r.wal():
			cs = append(cs, choice{"OpenWal", i}, choice{"Check", i})
		case p.pc == "open" && !p.started && r.conv == nil:
			cs = append(cs, choice{"OpenConvert", i})
		case p.pc == "open" && !p.started:
			cs = append(cs, choice{"OpenWaits", i}) // its open waits for the conversion
		case p.pc == "check" && !p.started:
			cs = append(cs, choice{"Check", i})
		case p.parked:
			cs = append(cs, choice{"Begin", i})
		}
	}
	if len(cs) == 0 {
		return
	}
	ch := cs[rnd.IntN(len(cs))]
	switch {
	case ch.action == "OpenWaits":
		r.step("OpenBusy", ch.p) // the code waits on the lock; no step of the model
	case ch.action == "Begin" && r.holder() >= 0:
		r.unpark(ch.p) // it waits for the holder's commit; no step of the model yet
	default:
		r.step(ch.action, ch.p)
	}
}
