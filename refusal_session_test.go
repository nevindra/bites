package bites_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/migrate"
)

// The rows of the refusal table of ADR 0007 for NewSessions. The harness (here, at, the runner and
// the shared fixtures) is refusal_test.go.

// sessionChan is a named type JSON cannot encode.
type sessionChan chan int

// sessionIface is a named interface, which no cookie can be decoded into.
type sessionIface interface{ Name() string }

// migratingStore is a session store that, like pg/session's, brings the migrations of its table.
type migratingStore struct{ *memStore }

func (migratingStore) Name() string { return "fake/sessions" }
func (migratingStore) Migrations() migrate.Set {
	return migrate.Set{Name: "fake/sessions", Migrations: []migrate.Migration{{Version: 1, SQL: "CREATE TABLE fake_sessions ()"}}}
}

func TestEveryMistakeInSessionsIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_session_test.go", []refusal{
		{"NewSessions with a nil app is refused at construction", func(*bites.App) {
			bites.NewSessions[Cart](at((*bites.App)(nil)), bites.SessionOptions{Keys: []bites.Key{key(1)}})
		},
			"NewSessions[Cart]: the app is nil: give the *App the sessions are for, as bites.NewSessions[Cart](app, bites.SessionOptions{...})", false},
		{"NewSessions after Check is refused at construction", func(a *bites.App) {
			checked(a)
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[Cart]: called after Check, which has compiled every route already, so the routes that ask for Session[Cart] would not have it: call NewSessions before Check, ListenAndServe, Serve or bitetest.New", false},
		{"a session store that brings migrations and was never given to Manage is refused at Check", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, Store: migratingStore{newMemStore()}}))
		},
			"app: NewSessions[Cart]: Store: fake/sessions brings migrations (the set \"fake/sessions\") but was never given to app.Manage, so its table is not created and the first request that uses it fails with relation does not exist: give it to Manage beside the database pool, as app.Manage(db, store)\n\tregistered at refusal_session_test.go:%d", true},
		{"a second NewSessions on one app is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, atFirst(bites.SessionOptions{Keys: []bites.Key{key(1)}}))
			bites.NewSessions[Login](a, at(bites.SessionOptions{Keys: []bites.Key{key(2)}, Store: newMemStore()}))
		},
			"NewSessions[Login]: the app already has sessions, NewSessions[Cart] registered at refusal_session_test.go:%[2]d, and an answer carries one session cookie, so a second would lose the cookie of one of them: keep what both need in one session type\n\tregistered at refusal_session_test.go:%[1]d", true},
		{"NewSessions of a type that is not named is refused at construction", func(a *bites.App) {
			bites.NewSessions[string](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[string]: the session's type string is not a type of your own, and every untagged field of that type in an Input would ask for the session: give it a name, as type Login struct{ UserID string }", false},
		{"NewSessions of an unnamed struct is refused at construction", func(a *bites.App) {
			bites.NewSessions[struct{ ID string }](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[struct { ID string }]: the session's type struct { ID string } is not a type of your own, and every untagged field of that type in an Input would ask for the session: give it a name, as type Login struct{ UserID string }", false},
		{"NewSessions of an interface is refused at construction", func(a *bites.App) {
			bites.NewSessions[sessionIface](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[sessionIface]: the session's type sessionIface is an interface, which cannot be decoded from a cookie: give a struct of plain fields", false},
		{"NewSessions with no key is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{}))
		},
			"NewSessions[Cart]: Keys is empty: give at least one Key of 32 random bytes (crypto/rand), kept outside the source", false},
		{"NewSessions with a key of zeros is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{{}}}))
		},
			"NewSessions[Cart]: Keys[0] is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand, or read one from your settings with bites.ParseKey", false},
		{"NewSessions with a key given twice is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1), key(1)}}))
		},
			"NewSessions[Cart]: Keys[1] is the same key as Keys[0]", false},
		{"NewSessions with a cookie name that is not a token is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, Cookie: "my session"}))
		},
			`NewSessions[Cart]: Cookie "my session" is not a cookie name: use an HTTP token`, false},
		{"NewSessions with the __Host- prefix and a Domain is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, Cookie: "__Host-s", Domain: "example.com"}))
		},
			`NewSessions[Cart]: Cookie "__Host-s" has the __Host- prefix, which browsers accept only with Secure, Path=/ and no Domain: drop the prefix or those options`, false},
		{"NewSessions with the __Secure- prefix and NotSecure is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, Cookie: "__Secure-s", NotSecure: true}))
		},
			`NewSessions[Cart]: Cookie "__Secure-s" has the __Secure- prefix, which browsers accept only with Secure: drop the prefix or NotSecure`, false},
		{"NewSessions with SameSite None and NotSecure is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, SameSite: bites.NoSameSite, NotSecure: true}))
		},
			"NewSessions[Cart]: SameSite is None without Secure, which browsers reject: drop NotSecure", false},
		{"a state-changing route that reads a SameSite None session with no CSRF is refused at the route", func(a *bites.App) {
			bites.NewSessions[Cart](a, bites.SessionOptions{Keys: []bites.Key{key(1)}, SameSite: bites.NoSameSite})
			here()
			a.Public().Post("/cart", addToCart)
		},
			"POST /cart: the route reads a session whose cookie is SameSite=None, which a browser sends on a request another site makes, and no CSRF middleware is on the app or the route: give app.Use(bites.CSRF(bites.CSRFOptions{Origins: ...})) with the origins of your front end, or use the zero SameSite (Lax), which that request does not carry", false},
		{"NewSessions with Sockets for a type that states no owner is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, Sockets: noSockets{}}))
		},
			"NewSessions[Cart]: SessionOptions.Sockets is set but Cart states no owner (a SessionOwner method), so RevokeOwner, the only call that closes them, cannot be used: add func (Cart) SessionOwner() string and a Store that implements OwnerSessionStore, or drop Sockets", false},
		{"NewSessions with a negative MaxAge is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: -time.Second}))
		},
			"NewSessions[Cart]: MaxAge is -1s, which is not a whole number of seconds: give zero for 24 hours, or whole seconds", false},
		{"NewSessions with a RefreshAfter that is not under MaxAge is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: time.Hour, RefreshAfter: time.Hour}))
		},
			"NewSessions[Cart]: RefreshAfter is 1h0m0s, but it must be under MaxAge (1h0m0s) and not negative, or a session would expire before it is refreshed: give MaxAge/2, or zero for a session that does not slide", false},
		{"NewSessions with a negative MaxLifetime is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, RefreshAfter: time.Hour, MaxLifetime: -time.Second}))
		},
			"NewSessions[Cart]: MaxLifetime is -1s, which is not a whole number of seconds: give zero for the default, or whole seconds", false},
		{"NewSessions with a MaxLifetime and no RefreshAfter is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, MaxLifetime: 48 * time.Hour}))
		},
			"NewSessions[Cart]: MaxLifetime is set but RefreshAfter is not, and a session that does not slide already ends MaxAge (24h0m0s) after its Set: give RefreshAfter, or drop MaxLifetime", false},
		{"NewSessions with a MaxLifetime under MaxAge is refused at construction", func(a *bites.App) {
			bites.NewSessions[Cart](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour, MaxLifetime: time.Hour}))
		},
			"NewSessions[Cart]: MaxLifetime is 1h0m0s, under MaxAge (2h0m0s), so the absolute end would come before the sliding one: give at least MaxAge, or zero for the default", false},
		{"NewSessions of a type JSON cannot encode is refused at construction", func(a *bites.App) {
			bites.NewSessions[sessionChan](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[sessionChan]: the session's type sessionChan cannot be encoded as JSON, so it cannot be kept in a cookie or a store: give a type of plain fields", false},
		{"NewSessions of a type that states an owner with no Store is refused at construction", func(a *bites.App) {
			bites.NewSessions[Login](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}}))
		},
			"NewSessions[Login]: Login states an owner (a SessionOwner method) but SessionOptions has no Store, and a session sealed in a cookie cannot be revoked: give a Store that implements OwnerSessionStore, or drop the SessionOwner method", false},
		{"NewSessions of a type that states an owner with a Store that cannot keep owners is refused at construction", func(a *bites.App) {
			bites.NewSessions[Login](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, Store: plainStore{}}))
		},
			"NewSessions[Login]: Login states an owner (a SessionOwner method) but the Store bites_test.plainStore does not implement OwnerSessionStore (SaveOwned and DeleteOwner), so it cannot find the sessions of one owner: add those two methods to the store, or drop the SessionOwner method", false},
		{"NewSessions of a type whose SessionOwner is on the pointer receiver is refused at construction", func(a *bites.App) {
			bites.NewSessions[ptrOwner](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, Store: newMemStore()}))
		},
			"NewSessions[ptrOwner]: SessionOwner is declared on *ptrOwner but a Session holds a ptrOwner, so it would never be found: declare it on the value receiver, func (ptrOwner) SessionOwner() string", false},
		{"NewSessions of a type whose SessionOwner does not return a string is refused at construction", func(a *bites.App) {
			bites.NewSessions[intOwner](a, at(bites.SessionOptions{Keys: []bites.Key{key(1)}, Store: newMemStore()}))
		},
			"NewSessions[intOwner]: intOwner has a SessionOwner method of type func(bites_test.intOwner) int; it must be func() string, returning the owner of the session", false},
		{"a Provide of the session's own type next to NewSessions is refused at Check naming the line of the NewSessions call", func(a *bites.App) {
			bites.NewSessions[Cart](a, atFirst(bites.SessionOptions{Keys: []bites.Key{key(1)}}))
			a.Provide(at(func(context.Context, struct{}) (Cart, error) { return Cart{}, nil }))
		},
			"app: Provide[Cart]: this scope already has a Provider of Cart (at refusal_session_test.go:%[2]d); a scope has one Provider for a type\n\tregistered at refusal_session_test.go:%[1]d", true},
	})
}

// fakeMigrator is the Component that runs the sets of the app, as a database pool does.
type fakeMigrator struct{ sets []migrate.Set }

func (m *fakeMigrator) Migrate(_ context.Context, sets ...migrate.Set) error {
	m.sets = append(m.sets, sets...)
	return nil
}

func TestASessionStoreWithMigrationsGivenToManageStartsAndItsSetIsMigrated(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	store := migratingStore{newMemStore()}
	db := &fakeMigrator{}
	bites.NewSessions[Cart](app, bites.SessionOptions{Keys: []bites.Key{key(1)}, Store: store})
	app.Manage(db, store)
	bitetest.New(t, app)
	if len(db.sets) != 1 || db.sets[0].Name != "fake/sessions" {
		t.Fatalf("the store's set was not migrated: %+v", db.sets)
	}
}

func TestAStoreWhoseTablesATestMadeByHandStartsUnderBitetestNewButNotUnderCheck(t *testing.T) {
	store := migratingStore{newMemStore()}
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	bites.NewSessions[Cart](app, bites.SessionOptions{Keys: []bites.Key{key(1)}, Store: store})
	bitetest.New(t, app) // the idiom of pgtest.Migrate(t, db, store.Migrations()) and no Manage
	if err := app.Check(); err != nil {
		t.Fatalf("a second Check of the started app: %v", err)
	}

	other := bites.New(bites.Options{Clock: bitetest.NewClock()})
	bites.NewSessions[Cart](other, bites.SessionOptions{Keys: []bites.Key{key(1)}, Store: store})
	err := other.Check()
	if err == nil || !strings.Contains(err.Error(), "was never given to app.Manage") {
		t.Fatalf("Check of an app a deployment would start: %v", err)
	}
}

// noSockets is a SocketCloser that closes nothing, for a row that only needs one.
type noSockets struct{}

func (noSockets) Close(string, uint16, string) (int, error) { return 0, nil }
