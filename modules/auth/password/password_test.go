package password

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"
)

var bg = context.Background()

var passwords Hasher

// weak makes a hash with the given parameters, as an older release or another system would have.
func weak(plain string, m, t uint32, p uint8, saltLen, keyLen int) string {
	salt := make([]byte, saltLen)
	for i := range salt {
		salt[i] = byte(i + 1)
	}
	return encode(m, t, p, salt, argon2.IDKey([]byte(plain), salt, t, m, p, uint32(keyLen)))
}

func TestAHashedPasswordChecksOKAndIsEncodedAsAPHCString(t *testing.T) {
	h, err := passwords.Hash(bg, "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=1$") || strings.Count(h, "$") != 5 {
		t.Fatalf("hash = %q, want a $argon2id$v=19$m=65536,t=3,p=1$salt$key string", h)
	}
	res, err := passwords.Check(bg, "correct horse", h)
	if err != nil || res != (Result{OK: true}) {
		t.Fatalf("Check = %+v, %v; want OK without Rehash and no error", res, err)
	}
}

func TestAWrongPasswordIsNotOKAndNotAnError(t *testing.T) {
	h, _ := passwords.Hash(bg, "correct horse")
	res, err := passwords.Check(bg, "Correct horse", h)
	if err != nil || res != (Result{}) {
		t.Fatalf("Check = %+v, %v; want the zero Result and no error", res, err)
	}
	res, err = passwords.Check(bg, "", h)
	if err != nil || res.OK {
		t.Fatalf("an empty password: %+v, %v; want not OK and no error", res, err)
	}
}

func TestTwoHashesOfOnePasswordDiffer(t *testing.T) {
	a, _ := passwords.Hash(bg, "same")
	b, _ := passwords.Hash(bg, "same")
	if a == b {
		t.Fatal("two hashes of one password are equal: the salt is not random")
	}
}

func TestAHashMatchesTheArgon2ReferenceVector(t *testing.T) {
	// password "password", salt "somesalt", m=65536 t=2 p=1, 32 bytes: the argon2 reference
	// implementation's `argon2 somesalt -id -t 2 -m 16 -p 1 -l 32 -e`.
	const ref = "$argon2id$v=19$m=65536,t=2,p=1$c29tZXNhbHQ$CTFhFdXPJO1aFaMaO6Mm5c8y7cJHAph8ArZWb2GRPPc"
	res, err := passwords.Check(bg, "password", ref)
	if err != nil || !res.OK {
		t.Fatalf("Check of the reference vector = %+v, %v; want OK", res, err)
	}
	if res.NewHash == "" {
		t.Fatal("the vector has 2 passes and an 8 byte salt, weaker than the current parameters: want a NewHash")
	}
	if again, err := passwords.Check(bg, "password", res.NewHash); err != nil || again != (Result{OK: true}) {
		t.Fatalf("Check of the NewHash = %+v, %v; want OK and nothing to replace", again, err)
	}
	if res, _ := passwords.Check(bg, "passwore", ref); res.OK {
		t.Fatal("a wrong password matched the reference vector")
	}
}

func TestACorrectPasswordOnWeakerParametersHandsOverANewHash(t *testing.T) {
	for name, h := range map[string]string{
		"less memory":  weak("pw", 19*1024, 3, 1, 16, 32),
		"fewer passes": weak("pw", 64*1024, 2, 1, 16, 32),
		"shorter salt": weak("pw", 64*1024, 3, 1, 8, 32),
		"shorter key":  weak("pw", 64*1024, 3, 1, 16, 16),
	} {
		res, err := passwords.Check(bg, "pw", h)
		if err != nil || !res.OK || !strings.HasPrefix(res.NewHash, "$argon2id$v=19$m=65536,t=3,p=1$") {
			t.Errorf("%s: Check = %+v, %v; want OK and a NewHash with the current parameters", name, res, err)
		}
	}
}

func TestStrongerOrEqualParametersHandOverNoNewHash(t *testing.T) {
	for name, h := range map[string]string{
		"more memory and passes": weak("pw", 70*1024, 4, 1, 16, 32),
		"more lanes":             weak("pw", 64*1024, 3, 2, 16, 32),
	} {
		res, err := passwords.Check(bg, "pw", h)
		if err != nil || !res.OK || res.NewHash != "" {
			t.Errorf("%s: Check = %+v, %v; want OK without a NewHash", name, res, err)
		}
	}
}

func TestAWrongPasswordNeverHandsOverANewHash(t *testing.T) {
	res, _ := passwords.Check(bg, "other", weak("pw", 19*1024, 2, 1, 16, 32))
	if res != (Result{}) {
		t.Fatalf("Check = %+v, want the zero Result", res)
	}
}

func TestAMalformedStoredHashIsErrMalformed(t *testing.T) {
	good := weak("pw", 8*1024, 1, 1, 16, 32)
	salt := base64.RawStdEncoding.EncodeToString(make([]byte, 16))
	for name, h := range map[string]string{
		"no dollars":           "hunter2",
		"a plaintext password": "correct horse battery staple",
		"no leading dollar":    strings.TrimPrefix(good, "$"),
		"too few parts":        "$argon2id$v=19$m=8192,t=1,p=1$" + salt,
		"too many parts":       good + "$x",
		"no version":           "$argon2id$m=8192,t=1,p=1$" + salt + "$" + salt + salt,
		"parameters swapped":   "$argon2id$v=19$t=1,m=8192,p=1$" + salt + "$" + salt + salt,
		"a parameter missing":  "$argon2id$v=19$m=8192,t=1$" + salt + "$" + salt + salt,
		"m not a number":       "$argon2id$v=19$m=lots,t=1,p=1$" + salt + "$" + salt + salt,
		"m negative":           "$argon2id$v=19$m=-8,t=1,p=1$" + salt + "$" + salt + salt,
		"m overflows":          "$argon2id$v=19$m=99999999999,t=1,p=1$" + salt + "$" + salt + salt,
		"salt padded":          "$argon2id$v=19$m=8192,t=1,p=1$" + salt + "==$" + salt + salt,
		"key not base64":       "$argon2id$v=19$m=8192,t=1,p=1$" + salt + "$!!!!",
		"over 512 bytes":       good + strings.Repeat("A", 600),
	} {
		_, err := passwords.Check(bg, "pw", h)
		if !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v, want ErrMalformed", name, err)
		}
	}
}

func TestAStoredHashOfAnotherAlgorithmOrVersionIsErrUnsupported(t *testing.T) {
	for name, h := range map[string]string{
		"bcrypt":     "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy",
		"argon2i":    "$argon2i$v=19$m=65536,t=2,p=1$c29tZXNhbHQ$9sTbSlTio3Biev89thdrlKKiCaYsjjYVJxGAL3swxpQ",
		"scrypt":     "$scrypt$ln=15,r=8,p=1$c29tZXNhbHQ$abc",
		"version 16": "$argon2id$v=16$m=8192,t=1,p=1$c29tZXNhbHQ$CTFhFdXPJO1aFaMaO6Mm5c8y7cJHAph8ArZWb2GRPPc",
	} {
		_, err := passwords.Check(bg, "pw", h)
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: err = %v, want ErrUnsupported", name, err)
		}
	}
}

func TestAStoredHashThatAsksForTooMuchIsRefusedBeforeAnyMemoryIsAllocated(t *testing.T) {
	salt := "c29tZXNhbHQ"
	key := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	for name, params := range map[string]string{
		"4 GiB of memory":  "m=4194304,t=1,p=1",
		"129 MiB":          "m=" + strconv.Itoa(129*1024) + ",t=1,p=1",
		"9 passes":         "m=8192,t=9,p=1",
		"4 billion passes": "m=8192,t=4294967295,p=1",
		"17 lanes":         "m=8192,t=1,p=17",
		"255 lanes":        "m=8192,t=1,p=255",
		"zero passes":      "m=8192,t=0,p=1",
		"zero lanes":       "m=8192,t=1,p=0",
		"under 8 per lane": "m=8,t=1,p=2",
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := passwords.Check(bg, "pw", "$argon2id$v=19$"+params+"$"+salt+"$"+key)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: err = %v, want ErrUnsupported", name, err)
		}
		if after.TotalAlloc-before.TotalAlloc > 1<<20 {
			t.Errorf("%s: refusing allocated %d bytes", name, after.TotalAlloc-before.TotalAlloc)
		}
	}
	if _, err := passwords.Check(bg, "pw", weak("pw", 128*1024, 1, 16, 16, 32)); err != nil {
		t.Errorf("the largest allowed parameters: %v, want none", err)
	}
}

func TestASaltOrKeyOutsideTheLimitsIsErrUnsupported(t *testing.T) {
	for name, h := range map[string]string{
		"4 byte salt":  weak("pw", 8192, 1, 1, 4, 32),
		"65 byte salt": weak("pw", 8192, 1, 1, 65, 32),
		"8 byte key":   weak("pw", 8192, 1, 1, 16, 8),
	} {
		if _, err := passwords.Check(bg, "pw", h); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: err = %v, want ErrUnsupported", name, err)
		}
	}
}

func TestAnErrorNamesWhatToChangeAndNeverHoldsThePassword(t *testing.T) {
	_, err := passwords.Check(bg, "s3cret-pw", "$argon2id$v=19$m=4194304,t=1,p=1$c29tZXNhbHQ$AAAAAAAAAAAAAAAAAAAAAA")
	if err == nil || !strings.Contains(err.Error(), "m=4194304") || !strings.Contains(err.Error(), "131072") || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v, want the value and the limit and no password", err)
	}
}

func TestAPasswordOverMaxLenIsErrTooLongForHashAndCheck(t *testing.T) {
	long := strings.Repeat("a", MaxLen+1)
	if _, err := passwords.Hash(bg, long); !errors.Is(err, ErrTooLong) {
		t.Errorf("Hash err = %v, want ErrTooLong", err)
	}
	h := weak("pw", 8192, 1, 1, 16, 32)
	if _, err := passwords.Check(bg, long, h); !errors.Is(err, ErrTooLong) {
		t.Errorf("Check err = %v, want ErrTooLong", err)
	}
	if _, err := passwords.Check(bg, long, "garbage"); !errors.Is(err, ErrTooLong) {
		t.Errorf("Check of garbage err = %v, want ErrTooLong first, without parsing", err)
	}
	if _, err := passwords.Hash(bg, strings.Repeat("a", MaxLen)); err != nil {
		t.Errorf("a password of exactly MaxLen bytes: %v, want none", err)
	}
}

func TestAnEmptyPasswordIsErrEmptyForHash(t *testing.T) {
	if _, err := passwords.Hash(bg, ""); !errors.Is(err, ErrEmpty) {
		t.Fatalf("err = %v, want ErrEmpty", err)
	}
}

func TestThePasswordIsUsedAsItsBytesWithoutTrimmingOrNormalising(t *testing.T) {
	h, _ := passwords.Hash(bg, "pass word ")
	for _, other := range []string{"pass word", " pass word ", "pass\x00word "} {
		if res, _ := passwords.Check(bg, other, h); res.OK {
			t.Errorf("%q matched", other)
		}
	}
	h2, _ := passwords.Hash(bg, "pa\x00ss")
	if res, _ := passwords.Check(bg, "pa\x00ss", h2); !res.OK {
		t.Error("a password holding a NUL byte did not round trip")
	}
	nfc, nfd := "éclair", "éclair"
	h3, _ := passwords.Hash(bg, nfc)
	if res, _ := passwords.Check(bg, nfd, h3); res.OK {
		t.Error("the decomposed form matched: the module must not normalise")
	}
}

func oneSlot() *Hasher {
	h := &Hasher{}
	h.slotsOnce.Do(func() { h.slots = make(chan struct{}, 1) })
	return h
}

func TestAHashWaitsForASlotAndGivesUpWhenItsContextIsDone(t *testing.T) {
	h := oneSlot()
	h.slots <- struct{}{} // the only slot is taken
	ctx, cancel := context.WithTimeout(bg, 30*time.Millisecond)
	defer cancel()
	_, err := h.Hash(ctx, "pw")
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "1 hashing slots") {
		t.Fatalf("Hash err = %v, want a wrapped DeadlineExceeded naming the slots", err)
	}
	_, err = h.Check(ctx, "pw", weak("pw", 8192, 1, 1, 16, 32))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Check err = %v, want a wrapped DeadlineExceeded", err)
	}
	<-h.slots
	if _, err := h.Hash(bg, "pw"); err != nil {
		t.Fatalf("after the slot is free: %v", err)
	}
}

func TestACallPastTheWaitingBoundIsErrBusyAtOnceAndOneWithinItStillWaits(t *testing.T) {
	h := oneSlot()
	h.slots <- struct{}{} // the only slot is taken
	ctx, cancel := context.WithCancel(bg)
	var wg sync.WaitGroup
	for range waitersPerSlot {
		wg.Go(func() { _, _ = h.Hash(ctx, "pw") })
	}
	for h.waiting.Load() < waitersPerSlot {
		time.Sleep(time.Millisecond)
	}
	if _, err := h.Hash(bg, "pw"); !errors.Is(err, ErrBusy) {
		t.Fatalf("a call past the bound: err = %v, want ErrBusy", err)
	}
	if _, err := h.Check(bg, "pw", weak("pw", 8192, 1, 1, 16, 32)); !errors.Is(err, ErrBusy) {
		t.Fatalf("a Check past the bound: err = %v, want ErrBusy", err)
	}
	cancel()
	wg.Wait()
	if n := h.waiting.Load(); n != 0 {
		t.Fatalf("%d calls still counted as waiting after they gave up", n)
	}
	<-h.slots
	if _, err := h.Hash(bg, "pw"); err != nil {
		t.Fatalf("after the queue is gone: %v", err)
	}
}

func TestNoMoreHoldersOfASlotRunAtOnceThanThereAreSlots(t *testing.T) {
	h := &Hasher{}
	h.slotsOnce.Do(func() { h.slots = make(chan struct{}, 2) })
	var running, peak atomic.Int32
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			rel, err := h.acquire(bg)
			if err != nil {
				t.Error(err)
				return
			}
			n := running.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			running.Add(-1)
			rel()
		})
	}
	wg.Wait()
	if peak.Load() > 2 {
		t.Fatalf("peak = %d holders of a slot, want at most 2", peak.Load())
	}
}

func TestTheZeroHasherHasFourSlotsOrGOMAXPROCS(t *testing.T) {
	var h Hasher
	rel, err := h.acquire(bg)
	if err != nil {
		t.Fatal(err)
	}
	rel()
	if want := min(4, runtime.GOMAXPROCS(0)); cap(h.slots) != want {
		t.Fatalf("slots = %d, want %d", cap(h.slots), want)
	}
}

func TestTwoHashersBoundTheirOwnHashes(t *testing.T) {
	a, b := oneSlot(), oneSlot()
	a.slots <- struct{}{}
	if _, err := b.Hash(bg, "pw"); err != nil {
		t.Fatalf("a full Hasher blocked another one: %v", err)
	}
}

func TestAnEmptyStoredHashIsNeverOKAndTakesAsLongAsACheck(t *testing.T) {
	var h Hasher
	if res, err := h.Check(bg, "pw", ""); err != nil || res != (Result{}) {
		t.Fatalf("Check against an empty hash = %+v, %v; want the zero Result and no error", res, err)
	}
	stored, _ := h.Hash(bg, "pw")
	median := func(f func()) time.Duration {
		d := make([]time.Duration, 5)
		for i := range d {
			s := time.Now()
			f()
			d[i] = time.Since(s)
		}
		slices.Sort(d)
		return d[2]
	}
	check := median(func() { h.Check(bg, "wrong", stored) })
	none := median(func() { h.Check(bg, "wrong", "") })
	if none < check/2 || none > check*2 {
		t.Fatalf("a check against an empty hash took %v and a check %v (medians of 5); want within a factor of 2", none, check)
	}
	for _, p := range []string{"", "pw", "a", "password"} {
		if res, _ := h.Check(bg, p, ""); res.OK {
			t.Fatalf("Check(%q, \"\") reported OK", p)
		}
	}
}

func TestAnEmptyStoredHashRefusesALongPasswordAndAnEndedContext(t *testing.T) {
	var h Hasher
	if _, err := h.Check(bg, strings.Repeat("a", MaxLen+1), ""); !errors.Is(err, ErrTooLong) {
		t.Errorf("err = %v, want ErrTooLong", err)
	}
	g := oneSlot()
	g.slots <- struct{}{}
	ctx, cancel := context.WithTimeout(bg, 20*time.Millisecond)
	defer cancel()
	if _, err := g.Check(ctx, "pw", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want a wrapped DeadlineExceeded", err)
	}
}

// legacySum is a stand-in for a stored hash of another algorithm: "legacy$" and the SHA-256 of the
// password in hex. A real application writes the Verifier over bcrypt.
func legacySum(pw string) string {
	s := sha256.Sum256([]byte(pw))
	return "legacy$" + hex.EncodeToString(s[:])
}

func legacyHasher() *Hasher {
	return &Hasher{Legacy: func(hash string) (Verifier, bool) {
		if !strings.HasPrefix(hash, "legacy$") {
			return nil, false
		}
		return func(_ context.Context, plain, hash string) (bool, error) {
			return subtle.ConstantTimeCompare([]byte(legacySum(plain)), []byte(hash)) == 1, nil
		}, true
	}}
}

func TestALegacyHashThatMatchesIsOKWithANewArgon2idHash(t *testing.T) {
	h := legacyHasher()
	res, err := h.Check(bg, "pw", legacySum("pw"))
	if err != nil || !res.OK || !strings.HasPrefix(res.NewHash, "$argon2id$v=19$m=65536,t=3,p=1$") {
		t.Fatalf("Check = %+v, %v; want OK and an argon2id NewHash", res, err)
	}
	if again, err := h.Check(bg, "pw", res.NewHash); err != nil || again != (Result{OK: true}) {
		t.Fatalf("Check of the NewHash = %+v, %v", again, err)
	}
	if res, err := h.Check(bg, "other", legacySum("pw")); err != nil || res != (Result{}) {
		t.Fatalf("a wrong password against a legacy hash = %+v, %v; want the zero Result", res, err)
	}
}

func TestAHashOfAnotherAlgorithmNoVerifierKnowsIsErrUnsupportedNamingTheField(t *testing.T) {
	for name, h := range map[string]*Hasher{"an unknown legacy hash": legacyHasher(), "no Legacy": {}} {
		if _, err := h.Check(bg, "pw", "$2a$10$abc"); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "Hasher.Legacy") {
			t.Errorf("%s: %v, want ErrUnsupported naming Hasher.Legacy", name, err)
		}
	}
}

func TestALegacyVerifierRunsInsideAHashingSlotAndItsErrorIsReturned(t *testing.T) {
	boom := errors.New("unreadable")
	g := oneSlot()
	g.Legacy = func(string) (Verifier, bool) {
		return func(context.Context, string, string) (bool, error) { return false, boom }, true
	}
	if _, err := g.Check(bg, "pw", "legacy$x"); !errors.Is(err, boom) {
		t.Errorf("err = %v, want the verifier's error", err)
	}
	g.slots <- struct{}{}
	ctx, cancel := context.WithTimeout(bg, 20*time.Millisecond)
	defer cancel()
	if _, err := g.Check(ctx, "pw", "legacy$x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a full Hasher: err = %v, want the wait to end with the context", err)
	}
}

func BenchmarkHash(b *testing.B) {
	b.ReportAllocs()
	for range b.N {
		if _, err := passwords.Hash(bg, "correct horse battery staple"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCheck(b *testing.B) {
	h, _ := passwords.Hash(bg, "correct horse battery staple")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := passwords.Check(bg, "correct horse battery staple", h); err != nil {
			b.Fatal(err)
		}
	}
}

func TestADecoyCheckRefusedWithErrBusyLeavesNothingBehindForTheNextOne(t *testing.T) {
	h := oneSlot()
	h.slots <- struct{}{} // the only slot is taken
	ctx, cancel := context.WithCancel(bg)
	var wg sync.WaitGroup
	for range waitersPerSlot {
		wg.Go(func() { _, _ = h.Hash(ctx, "pw") })
	}
	for h.waiting.Load() < waitersPerSlot {
		time.Sleep(time.Millisecond)
	}
	if _, err := h.Check(bg, "pw", ""); !errors.Is(err, ErrBusy) {
		t.Fatalf("an empty stored hash past the bound: err = %v, want ErrBusy", err)
	}
	cancel()
	wg.Wait()
	<-h.slots
	for range 2 {
		if res, err := h.Check(bg, "pw", ""); err != nil || res != (Result{}) {
			t.Fatalf("an empty stored hash once the queue is gone = %+v, %v; want the zero Result and no error", res, err)
		}
	}
}

func TestALegacyVerifierThatPanicsGivesItsSlotBack(t *testing.T) {
	h := oneSlot()
	h.Legacy = func(string) (Verifier, bool) {
		return func(context.Context, string, string) (bool, error) { panic("a broken verifier") }, true
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the verifier's panic was swallowed")
			}
		}()
		_, _ = h.Check(bg, "pw", "legacy$x")
	}()
	if n := len(h.slots); n != 0 {
		t.Fatalf("%d slots still taken after the panic", n)
	}
}
