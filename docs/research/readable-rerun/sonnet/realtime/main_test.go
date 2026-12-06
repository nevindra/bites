package main

import (
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
)

func TestASaidLineReachesItsRoomAndNoOther(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker()))
	ada := c.Dial("/rooms/a/ws?name=ada")
	bob := c.Dial("/rooms/a/ws?name=bob")
	other := c.Dial("/rooms/b/ws?name=eve")

	ada.Send(Say{Text: "hi"})
	for _, ws := range []*bitetest.WS{ada, bob} {
		line := bitetest.Read[Line](ws)
		if line.From != "ada" || line.Text != "hi" || line.At.IsZero() {
			t.Fatalf("line = %+v", line)
		}
	}
	other.ExpectNothing()
}

func TestAMessageOf501CharactersClosesThatSocketWith1007Only(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker()))
	ada := c.Dial("/rooms/a/ws?name=ada")
	bob := c.Dial("/rooms/a/ws?name=bob")

	ada.Send(Say{Text: strings.Repeat("x", 501)})
	ada.ExpectClose(1007)
	bob.ExpectNothing()
}

func TestAnHTTPPostReachesASocketAndAnEventStream(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker()))
	ws := c.Dial("/rooms/a/ws?name=ada")
	events := c.Events("/rooms/a/events")

	c.Post("/rooms/a/messages?name=cy", map[string]any{"text": "from http"}).Expect(204)

	if line := bitetest.Read[Line](ws); line.From != "cy" || line.Text != "from http" {
		t.Fatalf("socket line = %+v", line)
	}
	ev := events.Next()
	if ev.Name != "" || !strings.Contains(ev.Data, `"text":"from http"`) || !strings.Contains(ev.Data, `"from":"cy"`) {
		t.Fatalf("event = %+v", ev)
	}
}

func TestALinePostedToAnotherInstanceReachesASocketOfThisOne(t *testing.T) {
	bus := bitetest.NewBroker()
	first := bitetest.New(t, newApp(bus))
	second := bitetest.New(t, newApp(bus.Peer()))
	ws := first.Dial("/rooms/a/ws?name=ada")

	second.Post("/rooms/a/messages?name=cy", map[string]any{"text": "across"}).Expect(204)

	if line := bitetest.Read[Line](ws); line.From != "cy" || line.Text != "across" {
		t.Fatalf("line = %+v", line)
	}
}

func TestAPostWithoutANameIsA400NamingTheQueryField(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker()))
	c.Post("/rooms/a/messages", map[string]any{"text": "x"}).Expect(400).ExpectInvalid("query.name")
}

func TestAGapTellsEveryRoomMessagesMayHaveBeenMissed(t *testing.T) {
	bus := bitetest.NewBroker()
	c := bitetest.New(t, newApp(bus))
	ws := c.Dial("/rooms/a/ws?name=ada")
	bus.Gap()
	if line := bitetest.Read[Line](ws); line.From != "server" || line.Text != "messages may have been missed" {
		t.Fatalf("line = %+v", line)
	}
}
