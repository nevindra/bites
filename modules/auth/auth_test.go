package auth_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/auth"
	"github.com/nevindra/bites/modules/auth/password"
)

// account is the application's own row: the module never sees its fields.
type account struct {
	ID    int
	Email string
	Hash  string
}

// store is an in-memory accounts table with the calls Find and SetHash make counted.
type store struct {
	mu      sync.Mutex
	byEmail map[string]account
	finds   atomic.Int32
	sets    atomic.Int32
	setErr  error
	lastSet string
}

func (s *store) add(a account) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byEmail == nil {
		s.byEmail = map[string]account{}
	}
	s.byEmail[a.Email] = a
}

// noSuchAccount is a database module's "not found": an error that answers 404 through HasStatus,
// as pg.ErrNotFound does, so the module must not need to import it.
type noSuchAccount struct{}

func (noSuchAccount) Error() string                 { return "no such account" }
func (noSuchAccount) HTTPError() *bites.StatusError { return bites.NotFound("no such account") }

func (s *store) find(_ context.Context, email auth.Email) (account, string, error) {
	s.finds.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.byEmail[string(email)]
	if !ok {
		return account{}, "", fmt.Errorf("find %q: %w", email, noSuchAccount{})
	}
	return a, a.Hash, nil
}

// setHash is the compare-and-swap an application writes: the new hash only over the old one.
func (s *store) setHash(_ context.Context, a account, oldHash, newHash string) error {
	s.sets.Add(1)
	if s.setErr != nil {
		return s.setErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur := s.byEmail[a.Email]; cur.Hash == oldHash {
		cur.Hash = newHash
		s.byEmail[a.Email] = cur
		s.lastSet = newHash
	}
	return nil
}

// rate is a limit with its own Name and a generous count unless a test narrows it.
func rate(n int) *limit.Rate {
	return limit.NewRate(limit.RateOptions{Name: "login-email", Limit: n, Period: time.Minute})
}

// clientRate is the strict limit: n tries a minute for an email from one client address.
func clientRate(n int) *limit.Rate {
	return limit.NewRate(limit.RateOptions{Name: "login-client", Limit: n, Period: time.Minute})
}

// home is the client address the tests sign in from.
var home = netip.MustParseAddr("192.0.2.1")

const correct = "correct horse battery staple"

var (
	hashOnce sync.Once
	theHash  string
)

// hashOfCorrect is the hash of correct, made once for the whole run: each costs 70 ms and 64 MiB.
func hashOfCorrect(t testing.TB) string {
	t.Helper()
	hashOnce.Do(func() {
		h, err := new(password.Hasher).Hash(context.Background(), correct)
		if err != nil {
			t.Fatal(err)
		}
		theHash = h
	})
	return theHash
}

func newAccounts(t testing.TB, s *store, o auth.Options[account]) *auth.Accounts[account] {
	t.Helper()
	if o.Find == nil {
		o.Find = s.find
	}
	if o.SetHash == nil {
		o.SetHash = s.setHash
	}
	if o.PerClient == nil {
		o.PerClient = clientRate(1000)
	}
	if o.PerEmail == nil {
		o.PerEmail = rate(1000)
	}
	return auth.New(o)
}

type credentials struct {
	// Client stands for the Provider of the client address the application writes: the test sends it
	// as a header.
	Client string `header:"X-Client"`
	Body   struct {
		Email    auth.Email
		Password string
	}
}

type signedIn struct {
	ID int `json:"id"`
}

// loginApp serves POST /login on accounts, as the application's handler does: the call and its
// answer. The logger writes to buf, so a test reads what the module logged.
func loginApp(t *testing.T, accounts *auth.Accounts[account], buf *bytes.Buffer) *bitetest.Client {
	t.Helper()
	opts := bites.Options{}
	if buf != nil {
		opts.Logger = slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	app := bites.New(opts)
	app.Public().Post("/login", func(ctx context.Context, in credentials) (signedIn, error) {
		a, err := accounts.Attempt(ctx, netip.MustParseAddr(in.Client), in.Body.Email, in.Body.Password)
		if err != nil {
			return signedIn{}, err
		}
		return signedIn{ID: a.ID}, nil
	}, bites.ErrorStatuses(401, 429))
	return bitetest.New(t, app)
}

func login(c *bitetest.Client, email, pw string) *bitetest.Response {
	return loginFrom(c, "192.0.2.1", email, pw)
}

func loginFrom(c *bitetest.Client, addr, email, pw string) *bitetest.Response {
	return c.WithHeader("X-Client", addr).Post("/login", map[string]string{"email": email, "password": pw})
}

func TestAnAttemptWithTheRightPasswordReturnsTheAccount(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: hashOfCorrect(t)})
	got, err := newAccounts(t, s, auth.Options[account]{}).Attempt(context.Background(), home, "ada@example.com", correct)
	if err != nil || got.ID != 7 {
		t.Fatalf("Attempt = %+v, %v; want account 7", got, err)
	}
	if s.sets.Load() != 0 {
		t.Errorf("SetHash ran %d times for a hash with the current parameters; want 0", s.sets.Load())
	}
}

func TestAWrongPasswordAndAnEmailWithNoAccountAreTheSameOne401(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: hashOfCorrect(t)})
	s.add(account{ID: 8, Email: "oauth@example.com"}) // an account with no password
	c := loginApp(t, newAccounts(t, s, auth.Options[account]{}), nil)

	var bodies []string
	for _, tc := range []struct{ email, pw string }{
		{"ada@example.com", "a wrong password"},
		{"nobody@example.com", correct},
		{"oauth@example.com", correct},
	} {
		r := login(c, tc.email, tc.pw).Expect(401)
		r.ExpectHeader("Content-Type", "application/problem+json")
		bodies = append(bodies, string(r.Body))
	}
	if !strings.Contains(bodies[0], "the email or the password is wrong") {
		t.Fatalf("the 401 does not say what the module promises: %s", bodies[0])
	}
	for i, b := range bodies[1:] {
		if stripID(b) != stripID(bodies[0]) {
			t.Errorf("answer %d differs from a wrong password's:\n%s\n%s", i+1, b, bodies[0])
		}
	}
}

// stripID removes the request id, the one part of a problem that differs between two answers.
func stripID(b string) string {
	i := strings.Index(b, `"request_id"`)
	if i < 0 {
		return b
	}
	return b[:i]
}

func TestErrInvalidCredentialsIsAHasStatus401ThatEveryAnswerBuildsAnew(t *testing.T) {
	var hs bites.HasStatus
	if !errors.As(auth.ErrInvalidCredentials, &hs) {
		t.Fatal("ErrInvalidCredentials is not a bites.HasStatus")
	}
	a, b := hs.HTTPError(), hs.HTTPError()
	if a.Status != 401 || a.Message != "the email or the password is wrong" {
		t.Errorf("answer = %d %q", a.Status, a.Message)
	}
	if a == b {
		t.Error("two answers are one value: a change to one would change the other")
	}
	s := &store{}
	_, err := newAccounts(t, s, auth.Options[account]{}).Attempt(context.Background(), home, "nobody@example.com", correct)
	if !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("an unknown email = %v; want errors.Is ErrInvalidCredentials", err)
	}
}

func TestAnyFindErrorThatIsA404IsAnUnknownEmail(t *testing.T) {
	for name, find := range map[string]func(context.Context, auth.Email) (account, string, error){
		"a StatusError": func(context.Context, auth.Email) (account, string, error) {
			return account{}, "", bites.NotFound("none")
		},
		"a HasStatus": func(context.Context, auth.Email) (account, string, error) { return account{}, "", noSuchAccount{} },
		"a wrapped one": func(context.Context, auth.Email) (account, string, error) {
			return account{}, "", fmt.Errorf("a: %w", fmt.Errorf("b: %w", noSuchAccount{}))
		},
		"a hash that is kept": func(context.Context, auth.Email) (account, string, error) {
			return account{ID: 1}, hashOfCorrect(t), bites.NotFound("none")
		},
	} {
		_, err := newAccounts(t, &store{}, auth.Options[account]{Find: find}).Attempt(context.Background(), home, "x@example.com", correct)
		if !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Errorf("%s: Attempt = %v; want ErrInvalidCredentials, and the hash a 404 returned is never read", name, err)
		}
	}
}

func TestAFindThatFailsIsAnErrorTheCallerSeesAndNever401(t *testing.T) {
	boom := errors.New("connection refused")
	_, err := newAccounts(t, &store{}, auth.Options[account]{
		Find: func(context.Context, auth.Email) (account, string, error) { return account{}, "", boom },
	}).Attempt(context.Background(), home, "x@example.com", correct)
	if !errors.Is(err, boom) || errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("Attempt = %v; want the store's error, not the 401", err)
	}
	if !strings.Contains(err.Error(), "auth: Find failed") {
		t.Errorf("the error does not say where it came from: %v", err)
	}
}

func TestAPasswordOverTheHashersLimitIsTheSame401AndIsNeverHashed(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: hashOfCorrect(t)})
	_, err := newAccounts(t, s, auth.Options[account]{}).Attempt(context.Background(), home, "ada@example.com", strings.Repeat("x", password.MaxLen+1))
	if !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("Attempt = %v; want ErrInvalidCredentials", err)
	}
}

func TestAStoredHashThatCannotBeReadIsAnErrorNamingTheCauseAndNever401(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: "$2a$10$notargon"})
	_, err := newAccounts(t, s, auth.Options[account]{}).Attempt(context.Background(), home, "ada@example.com", correct)
	if !errors.Is(err, password.ErrUnsupported) || errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("Attempt = %v; want password.ErrUnsupported, wrapped, and not the 401", err)
	}
}

func TestATryPastTheLimitIsA429WithRetryAfterWhetherTheEmailHasAnAccountOrNot(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: hashOfCorrect(t)})
	c := loginApp(t, newAccounts(t, s, auth.Options[account]{PerClient: clientRate(2)}), nil)

	for _, email := range []string{"ada@example.com", "nobody@example.com"} {
		login(c, email, "wrong one").Expect(401)
		login(c, email, "wrong two").Expect(401)
		r := login(c, email, correct).Expect(429)
		if r.Get("Retry-After") == "" {
			t.Errorf("%s: the 429 has no Retry-After: %v", email, r.Header)
		}
	}
	// The limit is per email and client: another email is its own bucket.
	login(c, "another@example.com", "wrong").Expect(401)
}

func TestAGuesserAtOneAddressCannotLockTheOwnerOutFromAnother(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: hashOfCorrect(t)})
	c := loginApp(t, newAccounts(t, s, auth.Options[account]{PerClient: clientRate(2)}), nil)

	loginFrom(c, "198.51.100.9", "ada@example.com", "wrong one").Expect(401)
	loginFrom(c, "198.51.100.9", "ada@example.com", "wrong two").Expect(401)
	loginFrom(c, "198.51.100.9", "ada@example.com", "wrong three").Expect(429)
	// The owner's address is its own bucket, so the owner signs in.
	loginFrom(c, "203.0.113.5", "ada@example.com", correct).Expect(200)
	// An IPv6 client is counted as its /64: a second address of the same /64 shares the bucket.
	loginFrom(c, "2001:db8:1:2::1", "ada@example.com", "wrong").Expect(401)
	loginFrom(c, "2001:db8:1:2::2", "ada@example.com", "wrong").Expect(401)
	loginFrom(c, "2001:db8:1:2:ffff::3", "ada@example.com", "wrong").Expect(429)
}

func TestARightPasswordForgivesTheTriesThisAddressSpentOnTheEmailButNotThePerEmailCount(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: hashOfCorrect(t)})
	c := loginApp(t, newAccounts(t, s, auth.Options[account]{PerClient: clientRate(3), PerEmail: rate(5)}), nil)

	loginFrom(c, "198.51.100.9", "ada@example.com", "wrong one").Expect(401)
	loginFrom(c, "198.51.100.9", "ada@example.com", "wrong two").Expect(401)
	loginFrom(c, "198.51.100.9", "ada@example.com", correct).Expect(200) // the third try, forgiven now
	// The strict bucket is full again: three more tries, where without the reset the next would be a 429.
	loginFrom(c, "198.51.100.9", "ada@example.com", "wrong three").Expect(401)
	loginFrom(c, "198.51.100.9", "ada@example.com", "wrong four").Expect(401)
	// Five tries of the per-email limit are spent (1, 2, 3 above, then these two), so it is not reset.
	loginFrom(c, "203.0.113.5", "ada@example.com", "wrong five").Expect(429)
}

func TestTheLooserLimitPerEmailStopsGuessesSpreadOverManyAddresses(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: hashOfCorrect(t)})
	c := loginApp(t, newAccounts(t, s, auth.Options[account]{PerEmail: rate(3)}), nil)

	for _, addr := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		loginFrom(c, addr, "ada@example.com", "wrong").Expect(401)
	}
	loginFrom(c, "198.51.100.4", "ada@example.com", "wrong").Expect(429)
	// Another email is not touched.
	loginFrom(c, "198.51.100.4", "grace@example.com", "wrong").Expect(401)
}

func TestAStrictRefusalSpendsNothingOfThePerEmailLimit(t *testing.T) {
	s := &store{}
	a := newAccounts(t, s, auth.Options[account]{PerClient: clientRate(1), PerEmail: rate(2)})
	ctx := context.Background()
	for range 5 {
		a.Attempt(ctx, home, "x@example.com", "a")
	}
	// Five tries from one address spent one of the email's 2: another address still has the second.
	if _, err := a.Attempt(ctx, netip.MustParseAddr("198.51.100.1"), "x@example.com", "a"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("a second address = %v; want a 401, the email's limit not spent by the refusals of the first", err)
	}
}

func TestTheLimitIsTakenBeforeTheLookupSoALimitedTryCostsNoQuery(t *testing.T) {
	s := &store{}
	a := newAccounts(t, s, auth.Options[account]{PerClient: clientRate(1)})
	ctx := context.Background()
	if _, err := a.Attempt(ctx, home, "x@example.com", "a"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatal(err)
	}
	finds := s.finds.Load()
	_, err := a.Attempt(ctx, home, "x@example.com", "a")
	var se *bites.StatusError
	if !errors.As(err, &se) || se.Status != 429 {
		t.Fatalf("second try = %v; want a 429", err)
	}
	if s.finds.Load() != finds {
		t.Errorf("a limited try ran Find (%d calls, was %d)", s.finds.Load(), finds)
	}
}

func TestAnEmailMadeByConversionIsLimitedAndLookedUpInItsCanonicalForm(t *testing.T) {
	s := &store{}
	var seen []auth.Email
	a := newAccounts(t, s, auth.Options[account]{
		PerClient: clientRate(1),
		Find: func(_ context.Context, e auth.Email) (account, string, error) {
			seen = append(seen, e)
			return account{}, "", noSuchAccount{}
		},
	})
	ctx := context.Background()
	if _, err := a.Attempt(ctx, home, " Ada@Example.COM ", "x"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatal(err)
	}
	// The same address in another spelling is the same bucket: the limit cannot be got round.
	_, err := a.Attempt(ctx, home, "ADA@example.com", "x")
	var se *bites.StatusError
	if !errors.As(err, &se) || se.Status != 429 {
		t.Fatalf("a second spelling = %v; want a 429", err)
	}
	if !slices.Equal(seen, []auth.Email{"ada@example.com"}) {
		t.Errorf("Find saw %q; want the canonical form once", seen)
	}
}

func TestAnEmailOver254BytesIsNoAccountsAndIsAnsweredWithoutALimitOrALookup(t *testing.T) {
	s := &store{}
	a := newAccounts(t, s, auth.Options[account]{PerClient: clientRate(1)})
	long := auth.Email(strings.Repeat("a", 250) + "@b.co")
	for range 3 {
		if _, err := a.Attempt(context.Background(), home, long, correct); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("Attempt = %v; want ErrInvalidCredentials, never a 429 or a store key of 255 bytes", err)
		}
	}
	if s.finds.Load() != 0 {
		t.Errorf("Find ran %d times for an address no account has", s.finds.Load())
	}
}

// failingStore is a limit.Store that cannot be reached.
type failingStore struct{}

func (failingStore) Take(context.Context, limit.Take) (limit.Decision, error) {
	return limit.Decision{}, errors.New("the limit store is down")
}

func (failingStore) Reset(context.Context, string, string) error {
	return errors.New("the limit store is down")
}

func TestALimitStoreThatFailsRefusesTheSignInAndNeverLetsItThroughUnlimited(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: hashOfCorrect(t)})
	a := newAccounts(t, s, auth.Options[account]{
		PerClient: limit.NewRate(limit.RateOptions{Name: "login-client", Limit: 5, Period: time.Minute, Store: failingStore{}, OnStoreError: limit.FailClosed}),
	})
	got, err := a.Attempt(context.Background(), home, "ada@example.com", correct)
	if err == nil || errors.Is(err, auth.ErrInvalidCredentials) || got.ID != 0 {
		t.Fatalf("Attempt = %+v, %v; want the store's error and no account", got, err)
	}
	if s.finds.Load() != 0 {
		t.Error("Find ran although the limit could not be taken")
	}
}

// legacy reads the hash "legacy:<password>", which stands for any hash of another algorithm.
func legacyHasher() *password.Hasher {
	return &password.Hasher{Legacy: func(hash string) (password.Verifier, bool) {
		if !strings.HasPrefix(hash, "legacy:") {
			return nil, false
		}
		return func(_ context.Context, plain, hash string) (bool, error) { return hash == "legacy:"+plain, nil }, true
	}}
}

func TestASignInWithAWeakerStoredHashStoresTheStrongerOneAndTheNextSignInNeedsNone(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: "legacy:" + correct})
	h := legacyHasher()
	a := newAccounts(t, s, auth.Options[account]{Hasher: h})

	got, err := a.Attempt(context.Background(), home, "ada@example.com", correct)
	if err != nil || got.ID != 7 {
		t.Fatalf("Attempt = %+v, %v", got, err)
	}
	if s.sets.Load() != 1 || !strings.HasPrefix(s.lastSet, "$argon2id$") {
		t.Fatalf("SetHash ran %d times with %q; want once with an argon2id hash", s.sets.Load(), s.lastSet)
	}
	if res, err := h.Check(context.Background(), correct, s.lastSet); err != nil || !res.OK {
		t.Errorf("the stored hash does not check: %+v %v", res, err)
	}
	if _, err := a.Attempt(context.Background(), home, "ada@example.com", correct); err != nil || s.sets.Load() != 1 {
		t.Errorf("second sign-in = %v with %d SetHash calls; want a sign-in that stores nothing", err, s.sets.Load())
	}
}

func TestAWrongPasswordNeverStoresAHash(t *testing.T) {
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: "legacy:" + correct})
	a := newAccounts(t, s, auth.Options[account]{Hasher: legacyHasher()})
	if _, err := a.Attempt(context.Background(), home, "ada@example.com", "not it"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatal(err)
	}
	if s.sets.Load() != 0 {
		t.Errorf("SetHash ran %d times after a wrong password", s.sets.Load())
	}
}

func TestAStrongerHashThatCannotBeStoredIsLoggedAsAWarningAndTheSignInSucceeds(t *testing.T) {
	s := &store{setErr: errors.New("the users table is read-only")}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: "legacy:" + correct})
	var buf bytes.Buffer
	c := loginApp(t, newAccounts(t, s, auth.Options[account]{Hasher: legacyHasher()}), &buf)

	r := login(c, "ada@example.com", correct).Expect(200)
	if got := r.JSON[signedIn](); got.ID != 7 {
		t.Fatalf("answer = %+v; want account 7", got)
	}
	log := buf.String()
	var line string
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, "a stronger password hash was not stored") {
			line = l
		}
	}
	switch {
	case line == "":
		t.Fatalf("no warning in the log:\n%s", log)
	case !strings.Contains(line, "level=WARN"):
		t.Errorf("the line is not a warning: %s", line)
	case !strings.Contains(line, "the users table is read-only"):
		t.Errorf("the line does not carry the cause: %s", line)
	case !strings.Contains(line, "method=POST") || !strings.Contains(line, "route=/login"):
		t.Errorf("the line does not name the request's method and route: %s", line)
	}
	if strings.Contains(log, correct) || strings.Contains(log, "legacy:") || strings.Contains(log, "$argon2id") {
		t.Errorf("the log holds the password or a hash:\n%s", log)
	}
}

func TestHashReturnsAHashAttemptAcceptsAndRefusesWhatThePasswordModuleRefuses(t *testing.T) {
	s := &store{}
	a := newAccounts(t, s, auth.Options[account]{})
	hash, err := a.Hash(context.Background(), correct)
	if err != nil || !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Fatalf("Hash = %q, %v", hash, err)
	}
	s.add(account{ID: 3, Email: "new@example.com", Hash: hash})
	if got, err := a.Attempt(context.Background(), home, "new@example.com", correct); err != nil || got.ID != 3 {
		t.Errorf("the account signed up with Hash does not sign in: %+v %v", got, err)
	}
	if _, err := a.Hash(context.Background(), ""); !errors.Is(err, password.ErrEmpty) {
		t.Errorf("Hash(\"\") = %v; want password.ErrEmpty", err)
	}
	if _, err := a.Hash(context.Background(), strings.Repeat("x", password.MaxLen+1)); !errors.Is(err, password.ErrTooLong) {
		t.Errorf("a password over MaxLen = %v; want password.ErrTooLong", err)
	}
}

func TestAHasherInTheOptionsIsTheOneHashAndAttemptUse(t *testing.T) {
	s := &store{}
	h := legacyHasher()
	a := newAccounts(t, s, auth.Options[account]{Hasher: h})
	hash, err := a.Hash(context.Background(), correct)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := h.Check(context.Background(), correct, hash); err != nil || !res.OK {
		t.Errorf("the Hasher given does not accept what Accounts.Hash made: %+v %v", res, err)
	}
}

// busyHasher is a Hasher whose slots and queue are all taken until the test ends.
func busyHasher(t *testing.T) *password.Hasher {
	t.Helper()
	release := make(chan struct{})
	h := &password.Hasher{Legacy: func(string) (password.Verifier, bool) {
		return func(context.Context, string, string) (bool, error) { <-release; return false, nil }, true
	}}
	var wg sync.WaitGroup
	t.Cleanup(func() { close(release); wg.Wait() })
	full := make(chan struct{})
	var once sync.Once
	// More than 4 slots and 16 waiting for each: one of these is refused once all are taken.
	for range 100 {
		wg.Go(func() {
			if _, err := h.Check(context.Background(), correct, "$legacy$"); errors.Is(err, password.ErrBusy) {
				once.Do(func() { close(full) })
			}
		})
	}
	<-full
	return h
}

func TestABusyHasherIsA503WithRetryAfterFromHashAsFromAttempt(t *testing.T) {
	s := &store{}
	a := newAccounts(t, s, auth.Options[account]{Hasher: busyHasher(t)})
	_, hashErr := a.Hash(context.Background(), correct)
	_, attemptErr := a.Attempt(context.Background(), home, "new@example.com", correct)
	for call, err := range map[string]error{"Hash": hashErr, "Attempt": attemptErr} {
		if !errors.Is(err, password.ErrBusy) {
			t.Errorf("%s = %v; want it to be password.ErrBusy", call, err)
		}
		var st bites.HasStatus
		if !errors.As(err, &st) || st.HTTPError().Status != 503 {
			t.Errorf("%s = %v; want a 503", call, err)
		}
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public().Post("/signup", func(ctx context.Context, _ struct{}) (bites.NoContent, error) {
		_, err := a.Hash(ctx, correct)
		return bites.NoContent{}, err
	})
	r := bitetest.New(t, app).Do(bitetest.Request{Method: "POST", Target: "/signup"})
	if r.Status != 503 || r.Get("retry-after") != "1" {
		t.Errorf("sign-up on a busy Hasher answered %d, Retry-After %q: %s", r.Status, r.Get("retry-after"), r.Text())
	}
}

// panicOf is what f panics with, and "" when it does not.
func panicOf(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}

func TestNewRefusesAMissingFindSetHashPerClientOrPerEmailNamingTheLineThatCalledIt(t *testing.T) {
	ok := auth.Options[account]{
		Find:      func(context.Context, auth.Email) (account, string, error) { return account{}, "", nil },
		SetHash:   func(context.Context, account, string, string) error { return nil },
		PerClient: clientRate(5),
		PerEmail:  rate(5),
	}
	for _, tc := range []struct {
		name string
		mod  func(*auth.Options[account])
		want string
	}{
		{"Find", func(o *auth.Options[account]) { o.Find = nil },
			"auth.New: Find is nil: give the function that returns the account with the email and its stored hash (a 404 error when there is none), such as func(ctx context.Context, email auth.Email) (Account, string, error)"},
		{"SetHash", func(o *auth.Options[account]) { o.SetHash = nil },
			"auth.New: SetHash is nil: give the function that stores a stronger hash for an account after a sign-in, such as func(ctx context.Context, a Account, oldHash, newHash string) error that updates the password column only where it still holds oldHash"},
		{"PerClient", func(o *auth.Options[account]) { o.PerClient = nil },
			"auth.New: PerClient is nil: a sign-in without a limit of tries per email and client address can be guessed at without end, and there is no switch to turn it off: give limit.NewRate(limit.RateOptions{Name: \"login-client\", Limit: 5, Period: time.Minute})"},
		{"PerEmail", func(o *auth.Options[account]) { o.PerEmail = nil },
			"auth.New: PerEmail is nil: a sign-in without a limit of tries per email can be guessed at from many addresses without end, and there is no switch to turn it off: give limit.NewRate(limit.RateOptions{Name: \"login-email\", Limit: 50, Period: time.Minute})"},
	} {
		o := ok
		tc.mod(&o)
		var line int
		got := panicOf(func() { _, _, line, _ = runtime.Caller(0); auth.New(o) }) // one line: the call is the line named
		if want := tc.want + fmt.Sprintf("\n\tregistered at auth_test.go:%d", line); got != want {
			t.Errorf("%s nil:\n got %q\nwant %q", tc.name, got, want)
		}
	}
	if got := panicOf(func() { auth.New(ok) }); got != "" {
		t.Errorf("a complete Options panicked: %v", got)
	}
}

// TestTheDecoyAnswersAsSlowlyAsARealAccount is the timing of ADR 0104's rule: an email with no
// account is checked against a decoy hash, so it is not answered faster than a wrong password for an
// account, which would say which emails are registered. It interleaves the two so that load on the
// machine falls on both, warms the decoy (the first check that needs it costs a second hash), and
// compares medians within a wide band: without the decoy the unknown email is answered in microseconds
// and the ratio is about 0.0001, and with it both are one argon2id hash and the ratio is about 1.
func TestTheDecoyAnswersAsSlowlyAsARealAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("each of its 24 checks is an argon2id hash of 70 ms")
	}
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: hashOfCorrect(t)})
	a := newAccounts(t, s, auth.Options[account]{PerClient: clientRate(100000), PerEmail: rate(100000)})
	ctx := context.Background()
	attempt := func(email auth.Email) time.Duration {
		start := time.Now()
		_, err := a.Attempt(ctx, home, email, "a wrong password")
		d := time.Since(start)
		if !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("Attempt(%q) = %v; a timed call must be a 401, or a 429 would be timed", email, err)
		}
		return d
	}
	attempt("warm@example.com") // the decoy is made by this call
	attempt("ada@example.com")

	var known, unknown []time.Duration
	for range 12 {
		known = append(known, attempt("ada@example.com"))
		unknown = append(unknown, attempt("nobody@example.com"))
	}
	km, um := median(known), median(unknown)
	t.Logf("a wrong password for an account: median %v, spread %v to %v", km, slices.Min(known), slices.Max(known))
	t.Logf("an email with no account:        median %v, spread %v to %v", um, slices.Min(unknown), slices.Max(unknown))
	if ratio := float64(um) / float64(km); ratio < 0.5 || ratio > 2 {
		t.Errorf("an unknown email took %v against %v for a wrong password (ratio %.2f): outside 0.5 to 2, so the answer says which emails exist", um, km, ratio)
	}
}

func median(ds []time.Duration) time.Duration {
	c := slices.Clone(ds)
	slices.Sort(c)
	return c[len(c)/2]
}

func TestAnAnswerToAnAttemptIsPlain401JSONAProblemThatNamesNoEmail(t *testing.T) {
	s := &store{}
	c := loginApp(t, newAccounts(t, s, auth.Options[account]{}), nil)
	r := login(c, "nobody@example.com", correct).Expect(http.StatusUnauthorized)
	if strings.Contains(string(r.Body), "nobody@example.com") {
		t.Errorf("the 401 names the email: %s", r.Body)
	}
}

// An account with an address the decoder refuses, such as one an operator made, signs in when the
// caller converts the text itself, and is limited like any other (issue 48).
func TestAnEmailMadeByAConversionThatIsNotAnAddressTheDecoderTakesStillSignsInAndIsLimited(t *testing.T) {
	s := &store{}
	s.add(account{ID: 1, Email: "admin@localhost", Hash: hashOfCorrect(t)})
	a := newAccounts(t, s, auth.Options[account]{PerClient: clientRate(2)})
	var decoded auth.Email
	if err := decoded.UnmarshalText([]byte("admin@localhost")); err == nil {
		t.Fatal("decoding takes admin@localhost, so this test shows nothing")
	}
	ctx := context.Background()
	if got, err := a.Attempt(ctx, home, auth.Email(" Admin@LocalHost "), correct); err != nil || got.ID != 1 {
		t.Fatalf("Attempt = %+v, %v; want account 1", got, err)
	}
	for range 2 {
		if _, err := a.Attempt(ctx, home, "admin@localhost", "not it"); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("a wrong password = %v", err)
		}
	}
	var se *bites.StatusError
	if _, err := a.Attempt(ctx, home, "admin@localhost", correct); !errors.As(err, &se) || se.Status != 429 {
		t.Fatalf("the third try = %v; want a 429", err)
	}
}

// With no client address the key is <email>|unknown: one email's tries are shared by every such
// caller, and another email has its own.
func TestRequestsWithNoClientAddressShareTheTriesOfOneEmailAndNotOfTheOthers(t *testing.T) {
	s := &store{}
	a := newAccounts(t, s, auth.Options[account]{PerClient: clientRate(1)})
	ctx := context.Background()
	try := func(email auth.Email) int {
		_, err := a.Attempt(ctx, netip.Addr{}, email, "not it")
		if errors.Is(err, auth.ErrInvalidCredentials) {
			return 401
		}
		var se *bites.StatusError
		if errors.As(err, &se) {
			return se.Status
		}
		t.Fatalf("Attempt: %v", err)
		return 0
	}
	if got := try("ada@example.com"); got != 401 {
		t.Fatalf("the first try = %d", got)
	}
	if got := try("ada@example.com"); got != 429 {
		t.Fatalf("the second try of one email = %d; want 429", got)
	}
	if got := try("grace@example.com"); got != 401 {
		t.Fatalf("the first try of another email = %d; want 401", got)
	}
}

// SetHash is given the hash Find returned as the old one, so its write can compare: a password
// changed while Attempt hashed the new one is kept (issue 43, issue 48).
func TestASetHashThatComparesTheOldHashItIsGivenKeepsAPasswordChangedMeanwhile(t *testing.T) {
	const changed = "$argon2id$v=19$m=65536,t=3,p=1$the-password-set-meanwhile"
	weak := "$argon2id$v=19$m=65536,t=2,p=1$c29tZXNhbHQ$CTFhFdXPJO1aFaMaO6Mm5c8y7cJHAph8ArZWb2GRPPc" // "password"
	s := &store{}
	s.add(account{ID: 7, Email: "ada@example.com", Hash: weak})
	var calls int
	var old string
	accounts := newAccounts(t, s, auth.Options[account]{
		Find: func(ctx context.Context, email auth.Email) (account, string, error) {
			a, hash, err := s.find(ctx, email)
			s.add(account{ID: 7, Email: "ada@example.com", Hash: changed}) // a reset, after the row was read
			a.Hash = ""                                                    // the account type need not keep the hash
			return a, hash, err
		},
		SetHash: func(ctx context.Context, a account, oldHash, newHash string) error {
			calls++
			old = oldHash
			return s.setHash(ctx, a, oldHash, newHash)
		},
	})
	got, err := accounts.Attempt(context.Background(), home, "ada@example.com", "password")
	if err != nil || got.ID != 7 || calls != 1 || old != weak {
		t.Fatalf("Attempt = %+v, %v with %d SetHash calls of old hash %q; want account 7 and one call with the hash Find returned", got, err, calls, old)
	}
	if got := s.byEmail["ada@example.com"].Hash; got != changed {
		t.Fatalf("stored hash = %q, want the password set meanwhile", got)
	}
}
