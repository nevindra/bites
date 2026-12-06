// Package sqlitejobstest is how a test of an application reads and runs the jobs its handlers
// enqueued, on the real tables of a sqlitejobs.Queue (ADR 0122), in the names of pgjobstest. There
// is one way: the test gives the Queue a bitetest.Clock and a database of its own
// (sqlitetest.Open, a file in t.TempDir()), sends a request, reads what was enqueued with
// Enqueued, runs the due jobs with RunDue and looks at what they did. There is no in-memory queue
// to stand in for the tables, since a second implementation of the claim, the lease and the unique
// key would be a second thing to keep true.
//
//	pool := sqlitetest.Open(t)
//	jobs := sqlitejobs.NewWith(pool, sqlitejobs.Options{Clock: clk})
//	sqlitetest.Migrate(t, pool, jobs.Migrations())
//	welcome := jobs.Kind("welcome-mail", sendWelcome)
//	// ... send POST /signup through bitetest ...
//	got := sqlitejobstest.Enqueued(t, jobs, welcome) // one entry, with its typed Args
//	sqlitejobstest.RunDue(t, jobs)                   // runs it; fails the test if it errored
package sqlitejobstest

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"uuid"

	"github.com/nevindra/bites/modules/sqlitejobs"
)

// Entry is one job of a kind as the table holds it, with the arguments decoded to the kind's type.
type Entry[A any] struct {
	// Record is the job as List returns it: its state, attempt, run time, last error and the
	// arguments as the JSON stored.
	Record sqlitejobs.Record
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
func Enqueued[A any](t testing.TB, c *sqlitejobs.Queue, k *sqlitejobs.Kind[A]) []Entry[A] {
	t.Helper()
	var all []sqlitejobs.Record
	var before uuid.UUID
	for {
		page, err := c.List(t.Context(), sqlitejobs.ListOptions{Kind: k.Name(), Before: before, Limit: 1000})
		if err != nil {
			t.Fatalf("sqlitejobstest: read the jobs of kind %q: %v; give the Queue the test's own database (sqlitetest.Open) and run its Migrations first (sqlitetest.Migrate)", k.Name(), err)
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
			t.Fatalf("sqlitejobstest: the arguments of job %s of kind %q do not decode to %T: %v; the stored JSON is %s", all[i].ID, k.Name(), a, err, all[i].Args)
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
func RunDue(t testing.TB, c *sqlitejobs.Queue) int {
	t.Helper()
	before := snapshot(t, c)
	n, err := c.Work(t.Context())
	if err != nil {
		t.Fatalf("sqlitejobstest: run the due jobs: %v", err)
	}
	var bad []string
	for id, r := range snapshot(t, c) {
		if old, ok := before[id]; ok && old.Attempt == r.Attempt {
			continue
		}
		if r.State == sqlitejobs.StateFailed || (r.State == sqlitejobs.StateAvailable && r.LastError != "") {
			bad = append(bad, "job "+id.String()+" of kind "+r.Kind+" (attempt "+strconv.Itoa(r.Attempt)+", "+string(r.State)+"): "+r.LastError)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("sqlitejobstest: %d job(s) ended an attempt in an error:\n%s\nfix the handler, or call Queue.Work and read the job with Queue.Get when the test expects a failure", len(bad), strings.Join(bad, "\n"))
	}
	return n
}

// snapshot reads every job of c's table by id.
func snapshot(t testing.TB, c *sqlitejobs.Queue) map[uuid.UUID]sqlitejobs.Record {
	t.Helper()
	out := map[uuid.UUID]sqlitejobs.Record{}
	var before uuid.UUID
	for {
		page, err := c.List(t.Context(), sqlitejobs.ListOptions{Before: before, Limit: 1000})
		if err != nil {
			t.Fatalf("sqlitejobstest: read the jobs: %v; give the Queue the test's own database (sqlitetest.Open) and run its Migrations first (sqlitetest.Migrate)", err)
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
