// Package pgjobstest is how a test of an application reads and runs the jobs its handlers
// enqueued, on the real tables of a pgjobs.Client (ADR 0095). There is one way: the test gives the
// Client a bitetest.Clock and a table of its own, sends a request, reads what was enqueued with
// Enqueued, runs the due jobs with RunDue and looks at what they did. There is no in-memory queue
// to stand in for the tables, since a second implementation of the claim, the lease and the unique
// key would be a second thing to keep true.
//
//	jobs := pgjobs.New(pgjobs.Options{Pool: pool, Table: "t_signup_jobs", Clock: clk})
//	welcome := pgjobs.Register(jobs, "welcome-mail", sendWelcome)
//	// ... send POST /signup through bitetest ...
//	got := pgjobstest.Enqueued(t, jobs, welcome) // one entry, with its typed Args
//	pgjobstest.RunDue(t, jobs)                   // runs it; fails the test if it errored
package pgjobstest

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/nevindra/bites/modules/pgjobs"
)

// Entry is one job of a kind as the table holds it, with the arguments decoded to the kind's type.
type Entry[A any] struct {
	// Record is the job as List returns it: its state, attempt, run time, last error and the
	// arguments as the JSON stored.
	Record pgjobs.Record
	// Args is Record.Args decoded to the kind's argument type.
	Args A
}

// Enqueued returns every job of kind k that c's table holds, in the order they were enqueued
// (oldest first), whatever their state: a job that has run is still one the handler enqueued.
// Nothing enqueued is an empty slice, so a test that expects no job asserts len(...) == 0. It
// reads the committed rows, so a job enqueued in a transaction that has not committed is not seen
// yet. It fails the test, saying why, when the table cannot be read or a stored argument does not
// decode to A, which means the kind's arguments were changed since the job was stored. Give the
// Client a table of the test's own (Options.Table), or the jobs of other tests are listed too.
func Enqueued[A any](t testing.TB, c *pgjobs.Client, k *pgjobs.Kind[A]) []Entry[A] {
	t.Helper()
	var all []pgjobs.Record
	var before pgjobs.ID
	for {
		page, err := c.List(t.Context(), pgjobs.ListOptions{Kind: k.Name(), Before: before, Limit: 1000})
		if err != nil {
			t.Fatalf("pgjobstest: read the jobs of kind %q: %v; give the Client the test's own table and run its Migrations first", k.Name(), err)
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
			t.Fatalf("pgjobstest: the arguments of job %s of kind %q do not decode to %T: %v; the stored JSON is %s", all[i].ID, k.Name(), a, err, all[i].Args)
		}
		out = append(out, Entry[A]{Record: all[i], Args: a})
	}
	return out
}

// RunDue runs every job of c that is due on its clock, on the test's goroutine, as Client.Work
// does, and returns how many attempts ran. Unlike Work it fails the test when an attempt it ran
// ended in an error (a handler that returned one, panicked, or timed out), naming the job and the
// error, since the Client would otherwise only retry the job later and the test would pass without
// the job having done its work. A test that expects a job to fail calls Client.Work and reads the
// job with Client.Get. Give the Client a bitetest.Clock and Advance it to reach a delay or a
// back-off.
func RunDue(t testing.TB, c *pgjobs.Client) int {
	t.Helper()
	before := snapshot(t, c)
	n, err := c.Work(t.Context())
	if err != nil {
		t.Fatalf("pgjobstest: run the due jobs: %v", err)
	}
	var bad []string
	for id, r := range snapshot(t, c) {
		if old, ok := before[id]; ok && old.Attempt == r.Attempt {
			continue
		}
		if r.State == pgjobs.StateFailed || (r.State == pgjobs.StateAvailable && r.LastError != "") {
			bad = append(bad, "job "+id.String()+" of kind "+r.Kind+" (attempt "+strconv.Itoa(r.Attempt)+", "+string(r.State)+"): "+r.LastError)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("pgjobstest: %d job(s) ended an attempt in an error:\n%s\nfix the handler, or call Client.Work and read the job with Client.Get when the test expects a failure", len(bad), strings.Join(bad, "\n"))
	}
	return n
}

// snapshot reads every job of c's table by id.
func snapshot(t testing.TB, c *pgjobs.Client) map[pgjobs.ID]pgjobs.Record {
	t.Helper()
	out := map[pgjobs.ID]pgjobs.Record{}
	var before pgjobs.ID
	for {
		page, err := c.List(t.Context(), pgjobs.ListOptions{Before: before, Limit: 1000})
		if err != nil {
			t.Fatalf("pgjobstest: read the jobs: %v; give the Client the test's own table and run its Migrations first", err)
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
