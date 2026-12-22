package main

// The driver of specs/password-reset, run inside an application that bites new -auth wrote: it
// takes the three requests of PasswordReset.tla through the steps of an order and records the rows
// after each. A request is held after the statement that ends a step, by an observer of the app's
// pool.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/auth"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

type step struct {
	Action string         `json:"action"`
	State  map[string]any `json:"state"`
}

// request is one of the three: where it is and its answer.
type request struct {
	pc      string
	send    func() *bitetest.Response
	at      chan struct{}
	goOn    chan struct{}
	answer  chan *bitetest.Response
	running bool
	waiting string // the step it took that waits for a lock in the database
}

type world struct {
	t       *testing.T
	db      *pg.Pool // the driver's own, which the app's observer does not see
	name    string   // the application_name of the app's connections
	mu      sync.Mutex
	armed   map[string]*request // the statement to stop after, and whose it is
	lines   map[string]string   // where each statement is declared, as an Event says it
	s, c, r *request
	oldHash []byte
	epoch0  int
	run     []step
}

// statement is the name of the step's statement that e ran, or "".
func (w *world) statement(e pg.Event) string {
	for name, at := range w.lines {
		if strings.HasPrefix(e.Where, at) {
			return name
		}
	}
	return ""
}

func (w *world) observe(_ context.Context, e pg.Event) {
	name := w.statement(e)
	w.mu.Lock()
	q := w.armed[name]
	delete(w.armed, name)
	w.mu.Unlock()
	if q != nil {
		q.at <- struct{}{}
		<-q.goOn
	}
}

func declared(t *testing.T, file, name string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^\s*` + name + `\s*=\s*pg\.`)
	for i, line := range strings.Split(string(b), "\n") {
		if re.MatchString(line) {
			return fmt.Sprintf("%s:%d ", file, i+1)
		}
	}
	t.Fatalf("%s declares no statement %s", file, name)
	return ""
}

func (w *world) query(sql string, into any, args ...any) {
	w.t.Helper()
	if err := w.db.QueryRow(context.Background(), sql, args...).Scan(into); err != nil {
		w.t.Fatal(err)
	}
}

func start(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, db: pgtest.Open(t), name: fmt.Sprintf("reset_%d", rand.Uint32()), armed: map[string]*request{}}
	w.lines = map[string]string{
		"accountByEmail": declared(t, "auth.go", "accountByEmail"),
		"userByID":       declared(t, "auth.go", "userByID"),
		"lockAccount":    declared(t, "auth.go", "lockAccount"),
		"lockEpoch":      declared(t, "tokens.go", "lockEpoch"),
	}
	url := w.db.ConnConfig().ConnString() + "&application_name=" + w.name
	app := pg.Open(bites.NewSecret(url), pg.Options{Observers: []pg.Observer{w.observe}})
	d := newDeps(app, Settings{
		SessionKey: bitetest.Key(),
		SignKey:    bites.Key{2},
		Origins:    []string{"http://localhost:3000"},
		Hosts:      []string{"test"},
		ResetPage:  "http://localhost:3000/reset-password",
		VerifyPage: "http://localhost:3000/verify-email",
	}, bitetest.NewClock())
	srv := bitetest.New(t, newApp(d))
	const password = "the old password"
	old := signUp(t, srv, adaEmail, password)
	w.query(`SELECT id_hash FROM bites_sessions`, &w.oldHash)
	w.query(`SELECT auth_epoch FROM users`, &w.epoch0)
	srv.Fresh().Post("/auth/password-reset", map[string]string{"email": adaEmail})
	query := (&outbox{db: w.db}).last(t, adaEmail)

	req := func(send func() *bitetest.Response) *request {
		return &request{pc: "start", send: send, at: make(chan struct{}), goOn: make(chan struct{}), answer: make(chan *bitetest.Response, 1)}
	}
	stranger := srv.Fresh()
	w.s = req(func() *bitetest.Response {
		return stranger.Post("/auth/sign-in", Credentials{Email: auth.Email(adaEmail), Password: password})
	})
	w.c = req(func() *bitetest.Response {
		return old.Post("/auth/tokens", map[string]any{"name": "ci", "abilities": []string{"notes:read"}})
	})
	w.r = req(func() *bitetest.Response {
		return srv.Fresh().Post("/auth/password-reset/confirm?"+query, map[string]string{"password": "the new password"})
	})
	t.Cleanup(func() { w.finish(stranger, old, srv) })
	w.record("")
	return w
}

// record observes the rows, and where each request is.
func (w *world) record(action string) {
	w.t.Helper()
	var epoch int
	var old, late, token bool
	w.query(`SELECT auth_epoch FROM users`, &epoch)
	w.query(`SELECT EXISTS (SELECT 1 FROM bites_sessions WHERE id_hash = $1)`, &old, w.oldHash)
	w.query(`SELECT EXISTS (SELECT 1 FROM bites_sessions WHERE id_hash <> $1)`, &late, w.oldHash)
	w.query(`SELECT EXISTS (SELECT 1 FROM api_tokens)`, &token)
	w.run = append(w.run, step{action, map[string]any{
		"epoch": epoch - w.epoch0, "old": old, "late": late, "token": token,
		"spc": w.s.pc, "cpc": w.c.pc, "rpc": w.r.pc,
	}})
}

func (w *world) blocked() int {
	w.t.Helper()
	var n int
	w.query(`SELECT count(*) FROM pg_stat_activity WHERE application_name = $1 AND cardinality(pg_blocking_pids(pid)) > 0`, &n, w.name)
	return n
}

// move lets q run to its next stop or its answer. It answers false when q waits for a lock
// instead; others is how many requests wait already.
func (w *world) move(q *request, others int) (stopped bool, res *bitetest.Response, ok bool) {
	w.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		select {
		case <-q.at:
			return true, nil, true
		case res := <-q.answer:
			return false, res, true
		case <-time.After(2 * time.Millisecond):
			if w.blocked() > others {
				return false, nil, false
			}
		}
	}
	w.t.Fatal("a request neither stopped, answered nor waited for a lock")
	return
}

// took records the step action that q has made: it stopped, or answered res.
func (w *world) took(q *request, action string, stopped bool, res *bitetest.Response) {
	w.t.Helper()
	status := 0
	if res != nil {
		status = res.Status
		q.running = false
		// A stop it answered without reaching is disarmed, so no other request stops there.
		w.mu.Lock()
		maps.DeleteFunc(w.armed, func(_ string, of *request) bool { return of == q })
		w.mu.Unlock()
	}
	switch {
	case action == "SFind" && stopped:
		q.pc = "found"
	case action == "SSave" && status == 401, action == "CAuth" && status == 401, action == "CInsert" && status == 401:
		q.pc = "refused"
	case action == "SSave" && status == 200:
		q.pc = "signed"
	case action == "CAuth" && stopped:
		q.pc = "authed"
	case action == "CCheck" && stopped:
		q.pc = "checked"
	case action == "CInsert" && status == 201:
		q.pc = "made"
	case action == "RLock" && stopped:
		q.pc = "locked"
	case action == "RCommit" && status == 204:
		q.pc = "done"
	default:
		w.t.Fatalf("%s: stopped %v, status %d", action, stopped, status)
	}
	w.record(action)
}

func (w *world) of(action string) *request {
	switch action[0] {
	case 'S':
		return w.s
	case 'C':
		return w.c
	default:
		return w.r
	}
}

// from is where a request must be for the step action to be its next one.
var from = map[string]string{"SFind": "start", "SSave": "found", "CAuth": "start", "CCheck": "authed", "CInsert": "checked", "RLock": "start", "RCommit": "locked"}

// stops is the statement that ends a step; a step with none ends with the answer.
var stops = map[string]string{"SFind": "accountByEmail", "CAuth": "userByID", "CCheck": "lockEpoch", "RLock": "lockAccount"}

// do takes the step action of the model, if the code is where it can.
func (w *world) do(action string) {
	w.t.Helper()
	q := w.of(action)
	if q.pc != from[action] || q.waiting != "" {
		return // the code refused what the planted model let through, or waits where it did not
	}
	waiting := 0
	for _, other := range []*request{w.s, w.c, w.r} {
		if other.waiting != "" {
			waiting++
		}
	}
	// The next stop is armed before the request runs on to it.
	if stop, ok := stops[action]; ok {
		w.mu.Lock()
		w.armed[stop] = q
		w.mu.Unlock()
	}
	if q.running {
		q.goOn <- struct{}{}
	} else {
		q.running = true
		go func() { q.answer <- q.send() }()
	}
	stopped, res, ok := w.move(q, waiting)
	if !ok {
		q.waiting = action
		return
	}
	w.took(q, action, stopped, res)
	// A commit or a rollback may have let a waiting request go on.
	for _, other := range []*request{w.s, w.c, w.r} {
		if other == q || other.waiting == "" || w.blocked() > 0 {
			continue
		}
		stopped, res, _ := w.move(other, 0)
		waited := other.waiting
		other.waiting = ""
		w.took(other, waited, stopped, res)
	}
}

// next is every step some request can take.
func (w *world) next() []string {
	var can []string
	for _, action := range []string{"SFind", "SSave", "CAuth", "CCheck", "CInsert", "RLock", "RCommit"} {
		if q := w.of(action); q.pc == from[action] && q.waiting == "" {
			can = append(can, action)
		}
	}
	return can
}

// finish checks what the reset promises of the code, then lets the requests still held end.
func (w *world) finish(stranger, old, srv *bitetest.Client) {
	t := w.t
	if w.r.pc == "done" {
		for name, client := range map[string]*bitetest.Client{"the session from before the reset": old, "the session signed in beside it": stranger} {
			if w.s.running && client == stranger || w.c.running && client == old {
				continue // its own request is still held
			}
			if r := client.Get("/auth/me"); r.Status != 401 {
				t.Errorf("after the reset, %s: %d %s\n%v", name, r.Status, r.Text(), w.run)
			}
		}
		var tokens int
		w.query(`SELECT count(*) FROM api_tokens`, &tokens)
		if tokens != 0 {
			t.Errorf("after the reset, %d tokens are left\n%v", tokens, w.run)
		}
	}
	w.mu.Lock()
	clear(w.armed)
	w.mu.Unlock()
	for _, q := range []*request{w.r, w.c, w.s} {
		if !q.running {
			continue
		}
		if q.waiting == "" {
			q.goOn <- struct{}{}
		}
		for done := false; !done; {
			select {
			case <-q.answer:
				done = true
			case <-q.at:
				q.goOn <- struct{}{}
			case <-time.After(10 * time.Second):
				t.Error("a request did not end")
				done = true
			}
		}
	}
}

func TestDrive(t *testing.T) {
	out := os.Getenv("SPEC_OUT")
	if out == "" {
		t.Skip("run by specs/password-reset")
	}
	var orders [][]string
	if err := json.Unmarshal([]byte(os.Getenv("SPEC_ORDERS")), &orders); err != nil {
		t.Fatal(err)
	}
	var runs [][]step
	for i, order := range orders {
		t.Run(fmt.Sprintf("order %d", i), func(t *testing.T) {
			w := start(t)
			for _, action := range order {
				w.do(action)
			}
			runs = append(runs, w.run)
		})
	}
	for seed := range uint64(len(os.Getenv("SPEC_RANDOM"))) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 42))
			w := start(t)
			for can := w.next(); len(can) > 0; can = w.next() {
				w.do(can[rng.IntN(len(can))])
			}
			runs = append(runs, w.run)
		})
	}
	b, err := json.Marshal(runs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
