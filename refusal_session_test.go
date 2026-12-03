package bites_test

import (
	"testing"
	"time"

	"github.com/nevindra/bites"
)

// The rows of the refusal table of ADR 0007 for NewSessions. The harness (here, at, the runner and
// the shared fixtures) is refusal_test.go.

func TestEveryMistakeInSessionsIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_session_test.go", []refusal{
		{"NewSessions with no key is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at(bites.SessionOptions{}))
		},
			"NewSessions: Keys is empty: give at least one key of 32 random bytes (crypto/rand), kept outside the source", false},
		{"NewSessions with a key that is not 32 bytes is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at(bites.SessionOptions{Keys: [][]byte{key(1)[:16]}}))
		},
			"NewSessions: Keys[0] is 16 bytes; a session key is 32 random bytes, for AES-256-GCM", false},
		{"NewSessions with a key of zeros is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at(bites.SessionOptions{Keys: [][]byte{make([]byte, 32)}}))
		},
			"NewSessions: Keys[0] is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand", false},
		{"NewSessions with a key given twice is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at(bites.SessionOptions{Keys: [][]byte{key(1), key(1)}}))
		},
			"NewSessions: Keys[1] is the same key as Keys[0]", false},
		{"NewSessions with a cookie name that is not a token is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at(bites.SessionOptions{Keys: [][]byte{key(1)}, Cookie: "my session"}))
		},
			`NewSessions: Cookie "my session" is not a cookie name: use an HTTP token`, false},
		{"NewSessions with the __Host- prefix and a Domain is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at(bites.SessionOptions{Keys: [][]byte{key(1)}, Cookie: "__Host-s", Domain: "example.com"}))
		},
			`NewSessions: Cookie "__Host-s" has the __Host- prefix, which browsers accept only with Secure, Path=/ and no Domain: drop the prefix or those options`, false},
		{"NewSessions with the __Secure- prefix and NotSecure is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at(bites.SessionOptions{Keys: [][]byte{key(1)}, Cookie: "__Secure-s", NotSecure: true}))
		},
			`NewSessions: Cookie "__Secure-s" has the __Secure- prefix, which browsers accept only with Secure: drop the prefix or NotSecure`, false},
		{"NewSessions with SameSite None and NotSecure is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at(bites.SessionOptions{Keys: [][]byte{key(1)}, SameSite: bites.NoSameSite, NotSecure: true}))
		},
			"NewSessions: SameSite is None without Secure, which browsers reject: drop NotSecure", false},
		{"NewSessions with a negative MaxAge is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at(bites.SessionOptions{Keys: [][]byte{key(1)}, MaxAge: -time.Second}))
		},
			"NewSessions: MaxAge is -1s, which is not a whole number of seconds: give zero for 24 hours, or whole seconds", false},
		{"NewSessions with a RefreshAfter that is not under MaxAge is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at(bites.SessionOptions{Keys: [][]byte{key(1)}, MaxAge: time.Hour, RefreshAfter: time.Hour}))
		},
			"NewSessions: RefreshAfter is 1h0m0s, but it must be under MaxAge (1h0m0s) and not negative, or a session would expire before it is refreshed: give MaxAge/2, or zero for a session that does not slide", false},
		{"NewSessions of a type JSON cannot encode is refused at construction", func(*bites.App) {
			bites.NewSessions[func()](at(bites.SessionOptions{Keys: [][]byte{key(1)}}))
		},
			"NewSessions: the session's type func() cannot be encoded as JSON, so it cannot be kept in a cookie or a store: give a type of plain fields", false},
		{"NewSessions of a type that states an owner with no Store is refused at construction", func(*bites.App) {
			bites.NewSessions[Login](at(bites.SessionOptions{Keys: [][]byte{key(1)}}))
		},
			"NewSessions: Login states an owner (a SessionOwner method) but SessionOptions has no Store, and a session sealed in a cookie cannot be revoked: give a Store that implements OwnerSessionStore, or drop the SessionOwner method", false},
		{"NewSessions of a type that states an owner with a Store that cannot keep owners is refused at construction", func(*bites.App) {
			bites.NewSessions[Login](at(bites.SessionOptions{Keys: [][]byte{key(1)}, Store: plainStore{}}))
		},
			"NewSessions: Login states an owner (a SessionOwner method) but the Store bites_test.plainStore does not implement OwnerSessionStore (SaveOwned and DeleteOwner), so it cannot find the sessions of one owner: add those two methods to the store, or drop the SessionOwner method", false},
		{"NewSessions of a type whose SessionOwner is on the pointer receiver is refused at construction", func(*bites.App) {
			bites.NewSessions[ptrOwner](at(bites.SessionOptions{Keys: [][]byte{key(1)}, Store: newMemStore()}))
		},
			"NewSessions: SessionOwner is declared on *ptrOwner but a Session holds a ptrOwner, so it would never be found: declare it on the value receiver, func (ptrOwner) SessionOwner() string", false},
		{"NewSessions of a type whose SessionOwner does not return a string is refused at construction", func(*bites.App) {
			bites.NewSessions[intOwner](at(bites.SessionOptions{Keys: [][]byte{key(1)}, Store: newMemStore()}))
		},
			"NewSessions: intOwner has a SessionOwner method of type func(bites_test.intOwner) int; it must be func() string, returning the owner of the session", false},
	})
}
