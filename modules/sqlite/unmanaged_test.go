// The first-party stores and brokers of this module, given to their takers and not to app.Manage
// (ADR 0079). Nothing here connects: the addresses are closed ports.
package sqlite_test

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/sqlite"
	sqlitesession "github.com/nevindra/bites/modules/sqlite/session"
	"github.com/nevindra/bites/session"
)

type user struct{ ID string }

func (u user) SessionOwner() string { return u.ID }

func keys() []bites.Key { return []bites.Key{bites.Key(bytes.Repeat([]byte{1}, 32))} }

func nothing(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil }

func sessionsOn(app *bites.App, s session.SessionStore) {
	session.NewSessions[user](app, session.SessionOptions{Keys: keys(), Store: s})
}

func TestAStoreThatWasNotGivenToManageIsRefused(t *testing.T) {
	db := sqlite.Open(filepath.Join(t.TempDir(), "a.db"), sqlite.Options{})
	t.Cleanup(func() { db.Close() })
	for _, tc := range []struct {
		name string
		take func(app *bites.App) bites.Component
	}{
		{"the session store", func(app *bites.App) bites.Component { s := sqlitesession.New(db); sessionsOn(app, s); return s }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := bites.New()
			c := tc.take(app)
			err := app.Check()
			if err == nil || !strings.Contains(err.Error(), c.ComponentName()+" was never given to app.Manage") {
				t.Fatalf("want %s refused, got: %v", c.ComponentName(), err)
			}
			managed := bites.New()
			managed.Manage(db, tc.take(managed))
			if err := managed.Check(); err != nil {
				t.Errorf("given to Manage, it is still refused: %v", err)
			}
		})
	}
}
