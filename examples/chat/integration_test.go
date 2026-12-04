package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pgnotify"
)

// This test runs against a real Postgres, and only when BITES_PG_URL names one (the tests that
// need one are skipped, saying so, without it):
//
//	docker run -d --name bites-pg -e POSTGRES_PASSWORD=pg -p 127.0.0.1:55433:5432 postgres:18
//	BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres go test ./...
//
// Two instances share one database and talk through LISTEN/NOTIFY. A channel is shared by the
// whole database, not by a schema, so the test names one of its own and can run twice at once.
func TestAMessagePostedOnOneInstanceReachesTheSocketsOfBothThroughTheBroker(t *testing.T) {
	db := database(t)
	channel := fmt.Sprintf("chat_it_%d", time.Now().UnixNano())
	instance := func() *bitetest.Client {
		// The broker is a Component: bitetest.New starts it, and stops it with the app.
		broker := pgnotify.New(pgnotify.Options{Config: db.ConnConfig(), Channel: channel, Pool: db})
		app := newApp(settings(t), db, broker)
		app.Manage(broker)
		c := bitetest.New(t, app)
		// A socket that joins before the connection is listening is told to read the history
		// again, so a test that wants the first frame waits for it.
		for deadline := time.Now().Add(10 * time.Second); !broker.Ready(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the LISTEN connection did not come up")
			}
		}
		return c
	}
	one, other := instance(), instance()

	created := newRoom(t, one, "integration")
	as(one, "ada").Post("/rooms", room("integration")).Expect(409)

	target := fmt.Sprintf("/rooms/%d/ws", created.ID)
	ada, grace := as(one, "ada").Dial(target), as(other, "grace").Dial(target)

	ada.Send(Say{Text: "over the socket"})
	for _, ws := range []*bitetest.WS{ada, grace} {
		f := bitetest.Read[Frame](ws)
		if f.Message == nil || f.Message.Text != "over the socket" || f.Message.Author != "ada" || f.Message.RoomID != created.ID || f.Message.ID == 0 {
			t.Fatalf("%+v", f)
		}
	}

	as(other, "grace").Post(fmt.Sprintf("/rooms/%d/messages", created.ID), Say{Text: "over http, with \"quotes\" and é"}).Expect(201)
	for _, ws := range []*bitetest.WS{ada, grace} {
		f := bitetest.Read[Frame](ws)
		if f.Message == nil || f.Message.Text != `over http, with "quotes" and é` || f.Message.Author != "grace" {
			t.Fatalf("%+v", f)
		}
	}

	page := bitetest.JSON[pg.FeedPage[Message]](one.Get(fmt.Sprintf("/rooms/%d/messages", created.ID)).Expect(200))
	if len(page.Items) != 2 || page.Items[0].Author != "grace" {
		t.Fatalf("%+v", page)
	}
	as(one, "ada").Post("/rooms/9223372036854775807/messages", Say{Text: "x"}).Expect(404)
	pgtest.Check(t, db)
}
