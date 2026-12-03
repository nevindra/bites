//go:build ignore

package main

import (
	"strings"
	"testing"

	"bites.dev/bites/bitetest"
	"bites.dev/bites/realtime"
)

func start(t *testing.T) *bitetest.Client {
	return bitetest.New(t, newApp(realtime.Memory()))
}

func TestAMessageOnTheSocketReachesAnotherSocketInTheRoom(t *testing.T) {
	c := start(t)
	ada := bitetest.Dial[Say, Line](c, "/rooms/lobby/ws?name=ada")
	bob := bitetest.Dial[Say, Line](c, "/rooms/lobby/ws?name=bob")
	ada.Send(Say{Text: "hi"})
	if got := bob.Recv(); got.From != "ada" || got.Text != "hi" {
		t.Fatalf("bob got %+v", got)
	}
	if got := ada.Recv(); got.Text != "hi" { // the sender hears itself
		t.Fatalf("ada got %+v", got)
	}
}

func TestARoomDoesNotHearAnotherRoom(t *testing.T) {
	c := start(t)
	other := bitetest.Dial[Say, Line](c, "/rooms/other/ws")
	c.Post("/rooms/lobby/messages", map[string]string{"from": "x", "text": "hi"}).Expect(204)
	other.RecvNothing()
}

func TestAnHTTPPostReachesSSEAndSocketSubscribers(t *testing.T) {
	c := start(t)
	events := bitetest.Events[Line](c, "/rooms/lobby/events") // comments are skipped
	sock := bitetest.Dial[Say, Line](c, "/rooms/lobby/ws")
	c.Post("/rooms/lobby/messages", map[string]string{"from": "ada", "text": "hello"}).Expect(204)
	if got := events.Next(); got.From != "ada" || got.Text != "hello" {
		t.Fatalf("sse got %+v", got)
	}
	if got := sock.Recv(); got.Text != "hello" {
		t.Fatalf("socket got %+v", got)
	}
}

func TestAMessageOver500CharactersClosesTheSocketWith1007NamingText(t *testing.T) {
	c := start(t)
	ws := bitetest.Dial[Say, Line](c, "/rooms/lobby/ws")
	ws.Send(Say{Text: strings.Repeat("a", 501)})
	code, reason := ws.Closed()
	if code != 1007 || !strings.Contains(reason, "text") {
		t.Fatalf("closed with %d %q", code, reason)
	}
}

func TestABadRoomIsA400BeforeTheUpgrade(t *testing.T) {
	c := start(t)
	c.Get("/rooms/BAD ROOM/events").Problem(400).HasLocation("path.room")
	c.Post("/rooms/lobby/messages", map[string]string{"from": "x", "text": ""}).
		Problem(400).HasLocation("body.text")
}

func TestShutdownClosesSocketsWith1001(t *testing.T) {
	c := start(t)
	ws := bitetest.Dial[Say, Line](c, "/rooms/lobby/ws")
	c.Shutdown()
	if code, _ := ws.Closed(); code != 1001 {
		t.Fatalf("closed with %d", code)
	}
}
