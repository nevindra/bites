package bitetest_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"bytes"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/session"
	"slices"
)

// fkStore is a session.SessionStore that behaves like a sessions table whose owner column refers to
// a users table: it refuses an owner that is not in users, and an empty one.
type fkStore struct {
	mu      sync.Mutex
	users   map[string]bool
	data    map[string][]byte
	expires map[string]time.Time
	owner   map[string]string
}

func newFKStore() *fkStore {
	return &fkStore{users: map[string]bool{}, data: map[string][]byte{}, expires: map[string]time.Time{}, owner: map[string]string{}}
}

func (f *fkStore) addUser(u string) { f.mu.Lock(); f.users[u] = true; f.mu.Unlock() }

func (f *fkStore) Load(ctx context.Context, id string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.data[id]
	if !ok || !f.expires[id].After(bites.Now(ctx)) {
		return nil, false, nil
	}
	return d, true, nil
}

func (f *fkStore) Touch(ctx context.Context, id string, expires time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.data[id]; !ok || !f.expires[id].After(bites.Now(ctx)) {
		return false, nil
	}
	f.expires[id] = expires
	return true, nil
}

func (f *fkStore) Delete(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.data, id)
	delete(f.owner, id)
	return nil
}

func (f *fkStore) Save(ctx context.Context, id, owner string, data []byte, expires time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.users[owner] {
		return errors.New("foreign key violation: no user " + owner)
	}
	f.data[id], f.expires[id], f.owner[id] = data, expires, owner
	return nil
}

func (f *fkStore) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.users[owner] {
		return false, errors.New("foreign key violation: no user " + owner)
	}
	if _, ok := f.data[old]; !ok || !f.expires[old].After(bites.Now(ctx)) {
		return false, nil
	}
	f.data[id], f.expires[id], f.owner[id] = data, expires, owner
	return true, nil
}

func (f *fkStore) DeleteOwner(ctx context.Context, owner, keep string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for id, o := range f.owner {
		if o == owner && id != keep {
			delete(f.data, id)
			delete(f.owner, id)
			n++
		}
	}
	return n, nil
}

func TestASessionStoreWhoseOwnersAreRealRowsPassesWhenTheSuiteCreatesThem(t *testing.T) {
	var asked sync.Map
	bitetest.TestSessionStore(t, func(t *testing.T) session.SessionStore { return newFKStore() }, bitetest.SessionSuite{
		Owner: func(t *testing.T, s session.SessionStore, name string) string {
			asked.Store(name, true)
			s.(*fkStore).addUser("user:" + name)
			return "user:" + name
		},
		NoEmptyOwner: true,
	})
	for _, name := range []string{"alice", "bob", "nobody", "Alice", "alice ", "ali", "alice@example.com", "café"} {
		if _, ok := asked.Load(name); !ok {
			t.Errorf("Owner was never asked for %q", name)
		}
	}
}

func TestAnEmptyOwnerSubtestIsSkippedWithItsReasonWhenNoEmptyOwnerIsSet(t *testing.T) {
	out := runChild(t, "TestChildFKStoreSuite")
	if !strings.Contains(out, "NoEmptyOwner is set") || !strings.Contains(out, "SKIP") {
		t.Fatalf("the skip did not say why in the output:\n%s", out)
	}
}

func TestChildFKStoreSuite(t *testing.T) {
	if os.Getenv("BITETEST_CHILD") == "" {
		t.Skip("run by its parent")
	}
	bitetest.TestSessionStore(t, func(t *testing.T) session.SessionStore { return newFKStore() }, bitetest.SessionSuite{
		Owner: func(t *testing.T, s session.SessionStore, name string) string {
			s.(*fkStore).addUser(name)
			return name
		},
		NoEmptyOwner: true,
	})
}

func TestASessionStoreThatRefusesOwnersFailsTheSuiteWithoutOwnerOrWithEmptyOwners(t *testing.T) {
	out := runChild(t, "TestChildFKStoreWithoutOwner")
	if !strings.Contains(out, "FAIL") || !strings.Contains(out, "foreign key violation") {
		t.Fatalf("a store that refuses unknown owners did not fail the default suite:\n%s", out)
	}
}

func TestChildFKStoreWithoutOwner(t *testing.T) {
	if os.Getenv("BITETEST_CHILD") == "" {
		t.Skip("run by its parent")
	}
	bitetest.TestSessionStore(t, func(t *testing.T) session.SessionStore { return newFKStore() })
}

func TestAnOwnerThatIsEmptyOrNotDistinctFailsTheSuiteSayingWhatToChange(t *testing.T) {
	for _, tc := range []struct{ child, want string }{
		{"TestChildEmptyOwner", `returned an empty owner for "alice": return the id of a real owner`},
		{"TestChildSameOwner", `returned "x" for both "alice" and "bob": return a different owner for each name`},
		{"TestChildTwoSuites", `2 SessionSuite values given: give one`},
	} {
		out := runChild(t, tc.child)
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s: the output lacks %q:\n%s", tc.child, tc.want, out)
		}
	}
}

func okStore(t *testing.T) session.SessionStore { return newFKStore() }

func TestChildEmptyOwner(t *testing.T) {
	if os.Getenv("BITETEST_CHILD") == "" {
		t.Skip("run by its parent")
	}
	bitetest.TestSessionStore(t, okStore, bitetest.SessionSuite{
		Owner: func(*testing.T, session.SessionStore, string) string { return "" },
	})
}

func TestChildSameOwner(t *testing.T) {
	if os.Getenv("BITETEST_CHILD") == "" {
		t.Skip("run by its parent")
	}
	bitetest.TestSessionStore(t, okStore, bitetest.SessionSuite{
		Owner: func(_ *testing.T, s session.SessionStore, _ string) string {
			s.(*fkStore).addUser("x")
			return "x"
		},
	})
}

func TestChildTwoSuites(t *testing.T) {
	if os.Getenv("BITETEST_CHILD") == "" {
		t.Skip("run by its parent")
	}
	bitetest.TestSessionStore(t, okStore, bitetest.SessionSuite{}, bitetest.SessionSuite{})
}

// runChild runs one test of this package in a new process, whose failure or skip is the thing
// under test, and returns its combined verbose output.
func runChild(t *testing.T, name string, env ...string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.v")
	cmd.Env = append(append(os.Environ(), "BITETEST_CHILD=1"), env...)
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// plantedRates is a limit.Store that keeps the contract, except for the one flaw it is planted
// with.
type plantedRates struct {
	flaw  string
	mu    sync.Mutex
	tat   map[[2]string]time.Time
	first map[[2]string]limit.Take
}

func newPlantedRates(flaw string) *plantedRates {
	return &plantedRates{flaw: flaw, tat: map[[2]string]time.Time{}, first: map[[2]string]limit.Take{}}
}

func (s *plantedRates) key(limiter, key string) [2]string {
	if s.flaw == "a key is cut at 256 bytes" && len(key) > 256 {
		key = key[:256]
	}
	if s.flaw == "limiters share a bucket" {
		limiter = ""
	}
	return [2]string{limiter, key}
}

func (s *plantedRates) Take(ctx context.Context, t limit.Take) (limit.Decision, error) {
	if t.Cost < 0 || t.Cost > t.Burst {
		return limit.Decision{}, errors.New("a cost that can never be allowed")
	}
	k, now := s.key(t.Limiter, t.Key), bites.Now(ctx)
	cost := time.Duration(max(t.Cost, 1))
	if s.flaw == "the cost is ignored" {
		cost = 1
	}
	if s.flaw == "the machine's clock is read" {
		now = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flaw == "the first limit of a key is kept" {
		if was, ok := s.first[k]; ok {
			t.Burst, t.Interval = was.Burst, was.Interval
		} else {
			s.first[k] = t
		}
	}
	tat := s.tat[k]
	if tat.Before(now) {
		tat = now
	}
	if s.flaw == "two takes are not atomic" {
		s.mu.Unlock()
		time.Sleep(100 * time.Microsecond)
		s.mu.Lock()
	}
	next, length := tat.Add(cost*t.Interval), time.Duration(t.Burst)*t.Interval
	if next.Sub(now) > length {
		if s.flaw == "a refusal is charged" {
			s.tat[k] = next
		}
		return limit.Decision{RetryAfter: next.Sub(now) - length, Reset: tat.Sub(now)}, nil
	}
	s.tat[k] = next
	return limit.Decision{Allowed: true, Remaining: int((length - next.Sub(now)) / t.Interval), Reset: next.Sub(now)}, nil
}

func (s *plantedRates) Reset(_ context.Context, limiter, key string) error {
	if s.flaw != "Reset forgets nothing" {
		s.mu.Lock()
		delete(s.tat, s.key(limiter, key))
		s.mu.Unlock()
	}
	return nil
}

func TestChildPlantedRateStore(t *testing.T) {
	if os.Getenv("BITETEST_CHILD") == "" {
		t.Skip("run by its parent")
	}
	bitetest.TestRateLimitStore(t, func(*testing.T) limit.Store { return newPlantedRates(os.Getenv("BITETEST_PLANT")) })
}

// The calibration of the suite (ADR 0096): a store with one bug planted fails the subtest of the
// promise it breaks.
func TestEachPlantedRateLimitStoreFailsTheSubtestOfItsPromise(t *testing.T) {
	for flaw, subtest := range map[string]string{
		"two takes are not atomic":         "two callers never both get the last request of a key",
		"a refusal is charged":             "a refused request spends nothing",
		"limiters share a bucket":          "two limiters never share the bucket of one key",
		"Reset forgets nothing":            "Reset gives its key a full bucket and touches no other key or limiter",
		"the cost is ignored":              "a Cost spends that many requests and a Cost of 0 spends one",
		"the machine's clock is read":      "a key earns one request back every interval",
		"a key is cut at 256 bytes":        "long keys that differ only at their end do not share a bucket",
		"the first limit of a key is kept": "a bucket that filled again is held to the Burst and Interval of the call",
	} {
		t.Run(flaw, func(t *testing.T) {
			t.Parallel()
			out := runChild(t, "TestChildPlantedRateStore", "BITETEST_PLANT="+flaw)
			if want := "--- FAIL: TestChildPlantedRateStore/" + strings.ReplaceAll(subtest, " ", "_"); !strings.Contains(out, want) {
				t.Errorf("the suite passes a store in which %s: no %q in\n%s", flaw, want, out)
			}
		})
	}
	t.Run("no flaw", func(t *testing.T) {
		t.Parallel()
		if out := runChild(t, "TestChildPlantedRateStore"); strings.Contains(out, "--- FAIL") {
			t.Errorf("the suite fails the planted store with no flaw, so the flaws prove nothing:\n%s", out)
		}
	})
}

// plantedBroker delivers from one goroutine in the order of the Publish calls, as a broker over a
// server does, and hands over late what its flaw says it should not deliver at all.
type plantedBroker struct {
	flaw string
	mu   sync.Mutex
	subs []*plantedSub
	jobs chan func()
}

type plantedSub struct {
	name    string
	deliver func([]byte)
	stopped bool
}

const (
	plantedLimit = 64
	plantedDelay = 100 * time.Millisecond // past the suite's listening window of Wait/50
)

func newPlantedBroker(t *testing.T, flaw string) *plantedBroker {
	b := &plantedBroker{flaw: flaw, jobs: make(chan func(), 1024)}
	go func() {
		for job := range b.jobs {
			job()
		}
	}()
	t.Cleanup(func() { close(b.jobs) })
	return b
}

func (b *plantedBroker) Accepts(string) error { return nil }

func (b *plantedBroker) Subscribe(name string, s realtime.Subscriber) func() {
	sub := &plantedSub{name: name, deliver: s.Deliver}
	if sub.deliver == nil {
		sub.deliver = func([]byte) {}
	}
	b.mu.Lock()
	b.subs = append(b.subs, sub)
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		sub.stopped = true
		b.mu.Unlock()
	}
}

func (b *plantedBroker) Publish(_ context.Context, name string, payload []byte) error {
	var refused error
	if len(payload) > plantedLimit {
		refused = &realtime.PayloadError{Name: name, Size: len(payload), Limit: plantedLimit}
		if b.flaw != "a refused payload is delivered" {
			return refused
		}
	}
	p := bytes.Clone(payload)
	b.mu.Lock()
	subs := slices.Clone(b.subs)
	b.mu.Unlock()
	b.jobs <- func() {
		var late []*plantedSub
		for _, s := range subs {
			b.mu.Lock()
			stopped := s.stopped
			b.mu.Unlock()
			mine := s.name == name
			switch {
			case mine && !stopped && refused == nil:
				s.deliver(bytes.Clone(p))
			case mine && !stopped,
				mine && stopped && b.flaw == "a stopped subscription is delivered",
				!mine && !stopped && b.flaw == "a payload reaches other names":
				late = append(late, s)
			}
		}
		if len(late) > 0 {
			time.Sleep(plantedDelay)
			for _, s := range late {
				s.deliver(bytes.Clone(p))
			}
		}
	}
	return refused
}

func TestChildPlantedBroker(t *testing.T) {
	if os.Getenv("BITETEST_CHILD") == "" {
		t.Skip("run by its parent")
	}
	bitetest.TestBroker(t, bitetest.BrokerSuite{
		New: func(t *testing.T) (realtime.Broker, realtime.Broker) {
			b := newPlantedBroker(t, os.Getenv("BITETEST_PLANT"))
			return b, b
		},
		MaxPayload: plantedLimit,
		Wait:       time.Second,
	})
}

// A slow broker delivers what it must not after any short silence. The suite waits for a payload
// published afterwards, which arrives after it, so the lateness hides nothing.
func TestASlowBrokerThatDeliversWhatItMustNotFailsTheSuite(t *testing.T) {
	for flaw, subtest := range map[string]string{
		"a stopped subscription is delivered": "stop ends delivery to its subscription and to no other",
		"a payload reaches other names":       "a payload goes only to subscriptions of its name",
		"a refused payload is delivered":      "a payload over the limit is a *PayloadError naming the name, the size and the limit left to the payload, and nothing is sent",
	} {
		t.Run(flaw, func(t *testing.T) {
			t.Parallel()
			out := runChild(t, "TestChildPlantedBroker", "BITETEST_PLANT="+flaw)
			if want := "--- FAIL: TestChildPlantedBroker/" + strings.ReplaceAll(subtest, " ", "_"); !strings.Contains(out, want) {
				t.Errorf("the suite passes a broker in which %s: no %q in\n%s", flaw, want, out)
			}
		})
	}
	t.Run("no flaw", func(t *testing.T) {
		t.Parallel()
		if out := runChild(t, "TestChildPlantedBroker"); strings.Contains(out, "--- FAIL") {
			t.Errorf("the suite fails the planted broker with no flaw:\n%s", out)
		}
	})
}
