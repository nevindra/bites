// The first-party stores and brokers of this module, given to their takers and not to app.Manage
// (ADR 0079). Nothing here connects: the addresses are closed ports.
package natsbroker_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/natsbroker"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/session"
)

type user struct{ ID string }

func (u user) SessionOwner() string { return u.ID }

func keys() []bites.Key { return []bites.Key{bites.Key(bytes.Repeat([]byte{1}, 32))} }

// socketsOn gives b to the sessions of app as the Broker of their SocketOwners. The session store
// is a wrapper of no lifetime method, so only the broker is asked for.
func socketsOn(app *bites.App, b realtime.Broker) {
	session.NewSessions[user](app, session.SessionOptions{Keys: keys(), Store: struct{ session.SessionStore }{},
		Sockets: realtime.NewSocketOwners("signout", b, realtime.SocketOwnersOptions{})})
}

func TestABrokerThatWasNotGivenToManageIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		take func(app *bites.App) bites.Component
	}{
		{"the broker", func(app *bites.App) bites.Component {
			b := natsbroker.New(natsbroker.Options{URL: bites.NewSecret("nats://127.0.0.1:1")})
			socketsOn(app, b)
			return b
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := bites.New()
			c := tc.take(app)
			err := app.Check()
			if err == nil || !strings.Contains(err.Error(), c.ComponentName()+" was never given to app.Manage") {
				t.Fatalf("want %s refused, got: %v", c.ComponentName(), err)
			}
			managed := bites.New()
			managed.Manage(tc.take(managed))
			if err := managed.Check(); err != nil {
				t.Errorf("given to Manage, it is still refused: %v", err)
			}
		})
	}
}
