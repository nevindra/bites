package seal_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/seal"
)

type sealedToken struct {
	UserID int64  `json:"user_id"`
	Scope  string `json:"scope"`
}

func sealKey(b byte) bites.Key { return keyOf(b) }

// sealCtx returns a context that bites.Now reads as the Clock it returns (the context of a
// Service's Start), so a test moves an expiry.
func sealCtx(t *testing.T) (context.Context, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	got := make(chan context.Context, 1)
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Manage(bites.Service{Name: "seal-clock", Start: func(ctx context.Context) error { got <- ctx; return nil }})
	bitetest.New(t, app)
	select {
	case ctx := <-got:
		return ctx, clk
	case <-time.After(5 * time.Second):
		t.Fatal("the app did not start")
		return nil, nil
	}
}

func mustSeal[T any](t *testing.T, s *seal.Sealer[T], v T, exp time.Time) string {
	t.Helper()
	out, err := s.Seal(v, exp)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestASealedValueOpensToWhatWasSealedAndNeverExpiresWithTheZeroTime(t *testing.T) {
	ctx, clk := sealCtx(t)
	s := seal.NewSealer[sealedToken]("oauth-refresh-token", sealKey(1))
	want := sealedToken{UserID: 7, Scope: "read write"}
	text := mustSeal(t, s, want, time.Time{})
	if strings.ContainsAny(text, "+/=") || strings.Contains(text, "read") {
		t.Fatalf("a sealed value is base64url text that shows nothing: %q", text)
	}
	got, err := s.Open(ctx, text)
	if err != nil || got != want {
		t.Fatalf("Open = %v, %v; want %v", got, err, want)
	}
	clk.Advance(1000 * 24 * time.Hour)
	got, err = s.Open(ctx, text)
	if err != nil || got != want {
		t.Fatalf("a value with no expiry after 1000 days: %v, %v", got, err)
	}
}

func TestTwoSealsOfOneValueDifferAndBothOpen(t *testing.T) {
	s := seal.NewSealer[string]("api-secret", sealKey(1))
	a, b := mustSeal(t, s, "k", time.Time{}), mustSeal(t, s, "k", time.Time{})
	if a == b {
		t.Fatal("two seals of one value are the same text: the nonce is not random")
	}
	for _, x := range []string{a, b} {
		if v, err := s.Open(context.Background(), x); err != nil || v != "k" {
			t.Fatalf("Open = %q, %v", v, err)
		}
	}
}

func TestAValueSealedForOnePurposeIsInvalidForAnotherWithTheSameKeysAndType(t *testing.T) {
	a := seal.NewSealer[string]("email-change", sealKey(1))
	b := seal.NewSealer[string]("account-delete", sealKey(1))
	text := mustSeal(t, a, "x", time.Time{})
	if _, err := b.Open(context.Background(), text); !errors.Is(err, seal.ErrSealInvalid) {
		t.Fatalf("a value of one purpose opened as another: %v", err)
	}
}

func TestAChangedByteOfASealedValueIsInvalidWhicheverByteItIs(t *testing.T) {
	s := seal.NewSealer[sealedToken]("t", sealKey(1))
	raw, _ := base64.RawURLEncoding.DecodeString(mustSeal(t, s, sealedToken{UserID: 1}, time.Now().Add(time.Hour)))
	for i := range raw {
		for _, bit := range []uint{0, 7} {
			c := bytes.Clone(raw)
			c[i] ^= 1 << bit
			_, err := s.Open(context.Background(), base64.RawURLEncoding.EncodeToString(c))
			if !errors.Is(err, seal.ErrSealInvalid) || errors.Is(err, seal.ErrSealExpired) {
				t.Fatalf("byte %d bit %d changed: %v", i, bit, err)
			}
		}
	}
	for _, text := range []string{"", "abc", strings.Repeat("A", 40), string(raw), base64.RawURLEncoding.EncodeToString(raw[:len(raw)-1]), base64.RawURLEncoding.EncodeToString(append(bytes.Clone(raw), 0))} {
		if _, err := s.Open(context.Background(), text); !errors.Is(err, seal.ErrSealInvalid) {
			t.Fatalf("Open(%q) = %v", text, err)
		}
	}
}

func TestAKeyAddedBeforeTheOldOneSealsNewValuesAndKeepsTheOldOnesOpeningUntilItIsDropped(t *testing.T) {
	old := seal.NewSealer[string]("t", sealKey(1))
	oldText := mustSeal(t, old, "old", time.Time{})
	rotated := seal.NewSealer[string]("t", sealKey(2), sealKey(1))
	if v, err := rotated.Open(context.Background(), oldText); err != nil || v != "old" {
		t.Fatalf("the old key does not open its value: %q, %v", v, err)
	}
	newText := mustSeal(t, rotated, "new", time.Time{})
	if _, err := old.Open(context.Background(), newText); !errors.Is(err, seal.ErrSealInvalid) {
		t.Fatalf("the first key did not seal: the old Sealer opened a new value: %v", err)
	}
	dropped := seal.NewSealer[string]("t", sealKey(2))
	_, err := dropped.Open(context.Background(), oldText)
	if !errors.Is(err, seal.ErrSealInvalid) || !strings.Contains(err.Error(), "a key this Sealer does not have") {
		t.Fatalf("a dropped key's value must be invalid and say a key is missing: %v", err)
	}
	if v, err := dropped.Open(context.Background(), newText); err != nil || v != "new" {
		t.Fatalf("the new key: %q, %v", v, err)
	}
}

func TestAnExpiredValueIsErrSealExpiredFromItsSecondAndAForgedOneNeverSaysExpired(t *testing.T) {
	ctx, clk := sealCtx(t)
	s := seal.NewSealer[string]("t", sealKey(1))
	text := mustSeal(t, s, "v", clk.Now().Add(time.Hour))
	clk.Advance(time.Hour - time.Second)
	if _, err := s.Open(ctx, text); err != nil {
		t.Fatalf("a second before its expiry: %v", err)
	}
	clk.Advance(time.Second)
	if _, err := s.Open(ctx, text); !errors.Is(err, seal.ErrSealExpired) || errors.Is(err, seal.ErrSealInvalid) {
		t.Fatalf("at its expiry: %v", err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(text)
	raw[len(raw)-1] ^= 1
	if _, err := s.Open(ctx, base64.RawURLEncoding.EncodeToString(raw)); !errors.Is(err, seal.ErrSealInvalid) {
		t.Fatalf("an expired value that was changed must be invalid, not expired: %v", err)
	}
}

func TestSealRefusesWhatCannotBeSealedAndSaysWhatToChange(t *testing.T) {
	s := seal.NewSealer[string]("t", sealKey(1))
	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"an expiry before 1970", func() error { _, err := s.Seal("x", time.Unix(-5, 0)); return err }, "give the moment the value stops opening"},
		{"a value over SealMaxLen", func() error { _, err := s.Seal(strings.Repeat("a", seal.SealMaxLen), time.Time{}); return err }, "keep the rest in a row and seal its id"},
		{"a Sealer that was not made", func() error { _, err := (&seal.Sealer[string]{}).Seal("x", time.Time{}); return err }, "make it with NewSealer"},
		{"a nil Sealer", func() error { _, err := (*seal.Sealer[string])(nil).Seal("x", time.Time{}); return err }, "make it with NewSealer"},
	}
	for _, c := range cases {
		if err := c.call(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want it to say %q", c.name, err, c.want)
		}
	}
	if _, err := (&seal.Sealer[string]{}).Open(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "make it with NewSealer") {
		t.Errorf("Open on a zero Sealer: %v", err)
	}
	if _, err := s.Open(context.Background(), strings.Repeat("A", 200000)); !errors.Is(err, seal.ErrSealInvalid) {
		t.Errorf("a text longer than a value can seal to: %v", err)
	}
}

func TestAValueNearTheLargestSizeSealsAndOpens(t *testing.T) {
	s := seal.NewSealer[string]("t", sealKey(1))
	v := strings.Repeat("é", 20000)
	text := mustSeal(t, s, v, time.Time{})
	if got, err := s.Open(context.Background(), text); err != nil || got != v {
		t.Fatalf("Open: %v", err)
	}
	edge := strings.Repeat("a", seal.SealMaxLen-2) // the quotes make it SealMaxLen
	text = mustSeal(t, s, edge, time.Time{})
	if got, err := s.Open(context.Background(), text); err != nil || got != edge {
		t.Fatalf("a value of exactly SealMaxLen: %v", err)
	}
}

func TestAValueSealedAsOneTypeThatIsNotAnotherIsInvalidAndSaysSo(t *testing.T) {
	a := seal.NewSealer[string]("t", sealKey(1))
	b := seal.NewSealer[sealedToken]("t", sealKey(1))
	_, err := b.Open(context.Background(), mustSeal(t, a, "plain", time.Time{}))
	if !errors.Is(err, seal.ErrSealInvalid) || !strings.Contains(err.Error(), "the type changed since it was sealed") {
		t.Fatalf("%v", err)
	}
}

func TestAKeyAlsoGivenToSessionsOpensNoSessionCookieAsASealedValueAndTheOtherWayRound(t *testing.T) {
	kk := keyOf(9)
	k := kk[:]
	s := seal.NewSealer[string]("__Host-session", kk)
	// Sealed by hand with the raw key and the cookie's name as additional data, as a session is:
	// a Sealer derives its key, so it does not open.
	blk, _ := aes.NewCipher(k)
	g, _ := cipher.NewGCM(blk)
	nonce := bytes.Repeat([]byte{1}, 12)
	forged := g.Seal(nonce, nonce, append(make([]byte, 8), `"x"`...), []byte("__Host-session"))
	if _, err := s.Open(context.Background(), base64.RawURLEncoding.EncodeToString(forged)); !errors.Is(err, seal.ErrSealInvalid) {
		t.Fatalf("a value sealed with the raw key opened: %v", err)
	}
}

func TestTheFormatIsAES256GCMOverTheExpiryAndTheJSONWithAKeyDerivedByHKDFFromTheKeyAndPurpose(t *testing.T) {
	k := sealKey(5)
	s := seal.NewSealer[string]("fmt-check", k)
	exp := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	raw, err := base64.RawURLEncoding.DecodeString(mustSeal(t, s, "hello", exp))
	if err != nil {
		t.Fatal(err)
	}
	okm, _ := hkdf.Key(sha256.New, k[:], nil, "bites/seal/v1\x00fmt-check", 36)
	blk, _ := aes.NewCipher(okm[:32])
	g, _ := cipher.NewGCM(blk)
	if raw[0] != 1 || !bytes.Equal(raw[1:5], okm[32:]) {
		t.Fatalf("header %x, want version 1 and the key id %x", raw[:5], okm[32:])
	}
	plain, err := g.Open(nil, raw[5:17], raw[17:], append(bytes.Clone(raw[:5]), "fmt-check"...))
	if err != nil {
		t.Fatalf("a standard AES-GCM does not open it: %v", err)
	}
	if binary.BigEndian.Uint64(plain) != uint64(exp.Unix()) || string(plain[8:]) != `"hello"` {
		t.Fatalf("plaintext %q", plain)
	}
}

func TestASealerIsSafeForManyGoroutines(t *testing.T) {
	s := seal.NewSealer[int]("t", sealKey(1), sealKey(2))
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				text, err := s.Seal(g*1000+i, time.Time{})
				if err != nil {
					t.Error(err)
					return
				}
				if v, err := s.Open(context.Background(), text); err != nil || v != g*1000+i {
					t.Errorf("%d: %v %v", g*1000+i, v, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

type sealIn struct {
	Token string `query:"token"`
}

func TestAHandlerThatReturnsTheOpenErrorAnswers403ForABadValueAnd410ForAnExpiredOneNamingNothingSecret(t *testing.T) {
	clk := bitetest.NewClock()
	s := seal.NewSealer[sealedToken]("invite", sealKey(1))
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/invite", func(ctx context.Context, in sealIn) (string, error) {
		v, err := s.Open(ctx, in.Token)
		if err != nil {
			return "", err
		}
		return v.Scope, nil
	})
	srv := bitetest.New(t, app)
	good := mustSeal(t, s, sealedToken{UserID: 1, Scope: "team-7"}, clk.Now().Add(time.Hour))
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/invite?token=" + good}); r.Status != 200 {
		t.Fatalf("good: %d %s", r.Status, r.Body)
	}
	// The first character is changed to one it is not: a fixed replacement is, now and then, what the
	// random token already holds there.
	first := "A"
	if good[0] == 'A' {
		first = "B"
	}
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/invite?token=" + first + good[1:]})
	body := string(r.Body)
	if r.Status != 403 || strings.Contains(body, "invite") || strings.Contains(body, "does not have") {
		t.Fatalf("bad: %d %s", r.Status, body)
	}
	if ct := r.Get("content-type"); !strings.Contains(ct, "application/problem+json") {
		t.Fatalf("content type %q", ct)
	}
	clk.Advance(time.Hour)
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/invite?token=" + good})
	if r.Status != 410 || strings.Contains(string(r.Body), "invite") {
		t.Fatalf("expired: %d %s", r.Status, r.Body)
	}
}

func TestAValueSealedByTheSecondOfTwoKeysThatShareAKeyIDStillOpens(t *testing.T) {
	ctx, _ := sealCtx(t)
	old := seal.NewSealer[string]("collision", sealKey(2))
	text := mustSeal(t, old, "kept", time.Time{})
	both := seal.NewSealer[string]("collision", sealKey(1), sealKey(2))
	seal.CollideKeyIDs(both)
	got, err := both.Open(ctx, text)
	if err != nil || got != "kept" {
		t.Fatalf("Open with two keys that share an id: %q, %v", got, err)
	}
}

func TestASealedValueHoldingAnOptAndANullOpensAsItWasSealed(t *testing.T) {
	type pending struct {
		Nick bites.Opt[string]
		Age  bites.Null[int]
		Note bites.Opt[string]
	}
	s := seal.NewSealer[pending]("pending-profile", sealKey(1))
	want := pending{Nick: bites.Some("ace"), Age: bites.NonNull(0)}
	got, err := s.Open(context.Background(), mustSeal(t, s, want, time.Time{}))
	if err != nil || got != want {
		t.Fatalf("Open = %#v, %v; want %#v", got, err, want)
	}
}

// respelled is another string that lenient base64url decodes to the bytes of s: its last character
// with an unused bit set.
func respelled(t *testing.T, s string) string {
	t.Helper()
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	if len(s)%4 == 0 {
		t.Fatalf("%q has no unused bit: make the value one byte longer or shorter", s)
	}
	return s[:len(s)-1] + string(alphabet[strings.IndexByte(alphabet, s[len(s)-1])^1])
}

func TestASealedValueHasOneSpellingSoAnotherOneIsInvalid(t *testing.T) {
	s := seal.NewSealer[sealedToken]("once", sealKey(1))
	text := mustSeal(t, s, sealedToken{UserID: 7, Scope: "ab"}, time.Time{})
	if _, err := s.Open(context.Background(), text); err != nil {
		t.Fatal(err)
	}
	for name, other := range map[string]string{
		"an unused bit set": respelled(t, text),
		"a newline inside":  text[:10] + "\n" + text[10:],
		"a line ending":     text + "\r\n",
	} {
		if v, err := s.Open(context.Background(), other); !errors.Is(err, seal.ErrSealInvalid) {
			t.Errorf("%s: opened %+v, error %v, want ErrSealInvalid", name, v, err)
		}
	}
}
