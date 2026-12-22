// Package jobstest is how a test of an application reads and runs the jobs its handlers
// enqueued, on the real tables of a sqlite/jobs.Queue (ADR 0122), in the names of pg/jobs/jobstest. There
// is one way: the test gives the Queue a bitetest.Clock and a database of its own
// (sqlitetest.Open, a file in t.TempDir()), sends a request, reads what was enqueued with
// Enqueued, runs the due jobs with RunDue and looks at what they did. There is no in-memory queue
// to stand in for the tables, since a second implementation of the claim, the lease and the unique
// key would be a second thing to keep true.
//
//	pool := sqlitetest.Open(t)
//	queue := jobs.NewWith(pool, jobs.Options{Clock: clk})
//	sqlitetest.Migrate(t, pool, queue.Migrations())
//	welcome := queue.Kind("welcome-mail", sendWelcome)
//	// ... send POST /signup through bitetest ...
//	got := jobstest.Enqueued(t, queue, welcome) // one entry, with its typed Args
//	jobstest.RunDue(t, queue)                   // runs it; fails the test if it errored
package jobstest

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"uuid"

	"github.com/nevindra/bites/modules/sqlite/jobs"
)

// Entry is one job of a kind as the table holds it, with the arguments decoded to the kind's type.
type Entry[A any] struct {
	// Record is the job as List returns it: its state, attempt, run time, last error and the
	// arguments as the JSON stored.
	Record jobs.Record
	// Args is Record.Args decoded to the kind's argument type.
	Args A
}

// Enqueued returns every job of kind k that c's table holds, in the order they were enqueued
// (oldest first), whatever their state: a job that has run is still one the handler enqueued.
// Nothing enqueued is an empty slice, so a test that expects no job asserts len(...) == 0. It
// reads the committed rows, so a job enqueued in a transaction that has not committed is not seen
// yet. It fails the test, saying why, when the table cannot be read or a stored argument does not
// decode to A, which means the kind's arguments were changed since the job was stored. Give the
// Queue a database of the test's own (sqlitetest.Open), or the jobs of other tests are listed too.
func Enqueued[A any](t testing.TB, c *jobs.Queue, k *jobs.Kind[A]) []Entry[A] {
	t.Helper()
	var all []jobs.Record
	var before uuid.UUID
	for {
		page, err := c.List(t.Context(), jobs.ListOptions{Kind: k.Name(), Before: before, Limit: 1000})
		if err != nil {
			t.Fatalf("sqlite/jobs/jobstest: read the jobs of kind %q: %v; give the Queue the test's own database (sqlitetest.Open) and run its Migrations first (sqlitetest.Migrate)", k.Name(), err)
		}
		all = append(all, page...)
		if len(page) < 1000 {
			break
		}
		before = page[len(page)-1].ID
	}
	out := make([]Entry[A], 0, len(all))
	for i := len(all) - 1; i >= 0; i-- {
		var a A
		if err := json.Unmarshal(all[i].Args, &a); err != nil {
			t.Fatalf("sqlite/jobs/jobstest: the arguments of job %s of kind %q do not decode to %T: %v; the stored JSON is %s", all[i].ID, k.Name(), a, err, all[i].Args)
		}
		out = append(out, Entry[A]{Record: all[i], Args: a})
	}
	return out
}

// RunDue runs every job of c that is due on its clock, on the test's goroutine, as Queue.Work
// does, and returns how many attempts ran. Unlike Work it fails the test when an attempt it ran
// ended in an error (a handler that returned one, panicked, or timed out), naming the job and the
// error, since the Queue would otherwise only retry the job later and the test would pass without
// the job having done its work. A test that expects a job to fail calls Queue.Work and reads the
// job with Queue.Get. Give the Queue a bitetest.Clock and Advance it to reach a delay or a
// back-off.
func RunDue(t testing.TB, c *jobs.Queue) int {
	t.Helper()
	before := snapshot(t, c)
	n, err := c.Work(t.Context())
	if err != nil {
		t.Fatalf("sqlite/jobs/jobstest: run the due jobs: %v", err)
	}
	var bad []string
	for id, r := range snapshot(t, c) {
		if old, ok := before[id]; ok && old.Attempt == r.Attempt {
			continue
		}
		if r.State == jobs.StateFailed || (r.State == jobs.StateAvailable && r.LastError != "") {
			bad = append(bad, "job "+id.String()+" of kind "+r.Kind+" (attempt "+strconv.Itoa(r.Attempt)+", "+string(r.State)+"): "+r.LastError)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("sqlite/jobs/jobstest: %d job(s) ended an attempt in an error:\n%s\nfix the handler, or call Queue.Work and read the job with Queue.Get when the test expects a failure", len(bad), strings.Join(bad, "\n"))
	}
	return n
}

// Rescue takes back every job of c whose lease has run out on c's clock, without claiming or
// running any due jobs, and returns how many were rescued. Use it with bitetest.Clock and Pause to
// test lost-lease fencing and terminal rescue transitions directly against SQLite. It fails the
// test if the database query fails.
func Rescue(t testing.TB, c *jobs.Queue) int {
	t.Helper()
	n, err := c.Rescue(t.Context())
	if err != nil {
		t.Fatalf("sqlite/jobs/jobstest: rescue expired leases: %v; give the Queue the test's own database (sqlitetest.Open) and run its Migrations first (sqlitetest.Migrate)", err)
	}
	return n
}

// Pause is a jobs.Observer that holds one matching attempt right after SQLite claims the job and
// before the handler runs, so a test can advance the clock, rescue the lease and run a second
// attempt without modifying or mocking the production handler. Make one with NewPause and pass it
// in jobs.Options.Observers. It fires at most once; subsequent attempts run unimpeded.
type Pause struct {
	kind    string
	attempt int

	mu      sync.Mutex
	tripped bool
	paused  chan jobs.Record
	release chan struct{}
	once    sync.Once
}

var _ jobs.Observer = (*Pause)(nil)

// NewPause returns a Pause observer that holds the first attempt matching kind (empty matches any
// kind) and attempt (0 matches any attempt, positive matches that exact attempt number). It panics,
// naming the line that called it, when attempt is negative.
//
//	pause := jobstest.NewPause("send-invoice", 1)
//	t.Cleanup(pause.Release)
//	queue := jobs.NewWith(pool, jobs.Options{Clock: clk, Lease: time.Second, Observers: []jobs.Observer{pause}})
//	// start run A in a goroutine calling queue.Work(ctx), then:
//	rec := pause.Wait(t)          // run A holds claim 1 and is paused before the handler runs
//	clk.Advance(2 * time.Second)  // lease expires
//	jobstest.Rescue(t, queue)     // job returns to available
//	jobstest.RunDue(t, queue)     // run B claims attempt 2, fences and completes
//	pause.Release()               // run A resumes with its stale claim and hits jobs.ErrLost
func NewPause(kind string, attempt int) *Pause {
	if attempt < 0 {
		_, file, line, _ := runtime.Caller(1)
		panic(fmt.Sprintf("sqlite/jobs/jobstest.NewPause: attempt is %d: give 0 for any attempt, or a positive attempt number such as 1\n\tregistered at %s:%d", attempt, filepath.Base(file), line))
	}
	return &Pause{
		kind:    kind,
		attempt: attempt,
		paused:  make(chan jobs.Record, 1),
		release: make(chan struct{}),
	}
}

// Start implements jobs.Observer: if job matches kind and attempt and Pause has not fired yet, it
// delivers job to Wait and blocks until Release is called or ctx is cancelled.
func (p *Pause) Start(ctx context.Context, job jobs.Record) context.Context {
	if p.kind != "" && job.Kind != p.kind {
		return ctx
	}
	if p.attempt > 0 && job.Attempt != p.attempt {
		return ctx
	}
	p.mu.Lock()
	if p.tripped {
		p.mu.Unlock()
		return ctx
	}
	p.tripped = true
	p.mu.Unlock()
	p.paused <- job
	select {
	case <-p.release:
	case <-ctx.Done():
	}
	return ctx
}

// End implements jobs.Observer.
func (p *Pause) End(context.Context, jobs.Record, jobs.Outcome) {}

// Wait blocks until the matching attempt is claimed and paused, returning its claimed Record. It
// fails the test if t.Context() ends before the attempt arrives.
func (p *Pause) Wait(t testing.TB) jobs.Record {
	t.Helper()
	select {
	case rec := <-p.paused:
		return rec
	case <-t.Context().Done():
		t.Fatalf("sqlite/jobs/jobstest: Pause.Wait(%q, %d) timed out waiting for a matching attempt: %v", p.kind, p.attempt, t.Context().Err())
		return jobs.Record{}
	}
}

// Release resumes the paused attempt. Calling Release more than once (or before Wait) is harmless,
// so it is safe to register with t.Cleanup(pause.Release).
func (p *Pause) Release() {
	p.once.Do(func() { close(p.release) })
}

// snapshot reads every job of c's table by id.
func snapshot(t testing.TB, c *jobs.Queue) map[uuid.UUID]jobs.Record {
	t.Helper()
	out := map[uuid.UUID]jobs.Record{}
	var before uuid.UUID
	for {
		page, err := c.List(t.Context(), jobs.ListOptions{Before: before, Limit: 1000})
		if err != nil {
			t.Fatalf("sqlite/jobs/jobstest: read the jobs: %v; give the Queue the test's own database (sqlitetest.Open) and run its Migrations first (sqlitetest.Migrate)", err)
		}
		for _, r := range page {
			out[r.ID] = r
		}
		if len(page) < 1000 {
			return out
		}
		before = page[len(page)-1].ID
	}
}
