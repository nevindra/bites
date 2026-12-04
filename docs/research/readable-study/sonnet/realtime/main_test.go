package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/realtime"
)

func TestALineReachesItsRoomOnly(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker()))
	ada := c.Dial("/rooms/lobby/ws?name=ada")
	bob := c.Dial("/rooms/lobby/ws?name=bob")
	other := c.Dial("/rooms/other/ws?name=eve")

	ada.Send(Say{Text: "hi"})
	for _, ws := range []*bitetest.WS{ada, bob} {
		line := bitetest.Read[Line](ws)
		if line.From != "ada" || line.Text != "hi" || line.At.IsZero() {
			t.Fatalf("line = %+v", line)
		}
	}
	other.ExpectNothing()
}

func TestAMessageOver500CharactersClosesThatSocketOnly(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker()))
	ada := c.Dial("/rooms/lobby/ws?name=ada")
	bob := c.Dial("/rooms/lobby/ws?name=bob")

	ada.Send(Say{Text: strings.Repeat("x", 501)})
	ada.ExpectClose(1007)
	bob.ExpectNothing()

	bob.Send(Say{Text: "still here"})
	if line := bitetest.Read[Line](bob); line.Text != "still here" {
		t.Fatalf("line = %+v", line)
	}
}

func TestAnHTTPPostReachesSocketsAndEventStreams(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker()))
	ws := c.Dial("/rooms/lobby/ws?name=ada")
	events := c.Events("/rooms/lobby/events")
	if _, err := events.TryNext(0); err != nil { // the "open" comment: the stream has joined the room
		t.Fatal(err)
	}

	c.Post("/rooms/lobby/messages?name=cy", Say{Text: "hello"}).Expect(204)

	frame := ws.ReadText()
	for _, key := range []string{`"from":"cy"`, `"text":"hello"`, `"at":`} {
		if !strings.Contains(frame, key) {
			t.Fatalf("the socket line has no %s: %s", key, frame)
		}
	}
	ev := events.Next()
	if ev.Name != "" {
		t.Fatalf("the event has a name: %q", ev.Name)
	}
	if ev.Data != frame {
		t.Fatalf("the event data %s is not the socket's line %s", ev.Data, frame)
	}
	var line Line
	if err := json.Unmarshal([]byte(ev.Data), &line); err != nil {
		t.Fatal(err)
	}
	if line.From != "cy" || line.Text != "hello" || line.At.IsZero() {
		t.Fatalf("event line = %+v (data %s)", line, ev.Data)
	}
}

func TestALinePostedToAnotherInstanceReachesThisOne(t *testing.T) {
	carrier := bitetest.NewBroker()
	first := bitetest.New(t, newApp(carrier))
	second := bitetest.New(t, newApp(carrier.Peer()))
	ws := first.Dial("/rooms/lobby/ws?name=ada")

	second.Post("/rooms/lobby/messages?name=cy", Say{Text: "across"}).Expect(204)

	if line := bitetest.Read[Line](ws); line.From != "cy" || line.Text != "across" {
		t.Fatalf("line = %+v", line)
	}
}

func TestAPostWithoutANameIsA400NamingQueryName(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker()))
	c.Post("/rooms/lobby/messages", Say{Text: "hello"}).ExpectInvalid("query.name")
	c.Post("/rooms/lobby/messages?name=cy", Say{Text: ""}).ExpectInvalid("body.text")
}

func TestAPostWhileTheCarrierIsDownIsA503(t *testing.T) {
	carrier := bitetest.NewBroker()
	c := bitetest.New(t, newApp(carrier))
	carrier.Fail(realtime.ErrBrokerDown)
	resp := c.Post("/rooms/lobby/messages?name=cy", Say{Text: "hello"}).Expect(503)
	if !strings.Contains(resp.Text(), "Postgres") {
		t.Fatalf("the 503 does not say why: %s", resp.Text())
	}
}

func TestEveryRoomHearsAGapNotice(t *testing.T) {
	carrier := bitetest.NewBroker()
	c := bitetest.New(t, newApp(carrier))
	ws := c.Dial("/rooms/lobby/ws?name=ada")
	carrier.Gap()
	line := bitetest.Read[Line](ws)
	if line.From != "server" || line.Text != "messages may have been missed" {
		t.Fatalf("line = %+v", line)
	}
}

func TestReadyWhileTheCarrierIs(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker()))
	c.Get("/readyz").Expect(200)
}
