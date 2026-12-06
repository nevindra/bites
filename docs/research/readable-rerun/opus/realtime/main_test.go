package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

func TestAMessageOnASocketReachesItsRoomAndNoOther(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker(), bites.Options{}))
	ada := c.Dial("/rooms/lobby/ws?name=ada")
	bob := c.Dial("/rooms/lobby/ws?name=bob")
	other := c.Dial("/rooms/kitchen/ws?name=cy")

	ada.Send(Say{Text: "hello"})
	for _, ws := range []*bitetest.WS{ada, bob} {
		got := bitetest.Read[Line](ws)
		if got.From != "ada" || got.Text != "hello" || got.At.IsZero() {
			t.Fatalf("line = %+v, want hello from ada with a time", got)
		}
	}
	other.ExpectNothing()
}

func TestAMessageOf501CharactersClosesThatSocketWith1007(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker(), bites.Options{}))
	ada := c.Dial("/rooms/lobby/ws?name=ada")
	bob := c.Dial("/rooms/lobby/ws?name=bob")

	ada.Send(Say{Text: strings.Repeat("x", 501)})
	ada.ExpectClose(1007)
	bob.ExpectNothing()
}

func TestAPostReachesASocketAndAnEventStreamOfTheRoom(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker(), bites.Options{}))
	ws := c.Dial("/rooms/lobby/ws?name=ada")
	events := c.Events("/rooms/lobby/events")

	c.Post("/rooms/lobby/messages?name=cy", Say{Text: "hi all"}).Expect(204)

	got := bitetest.Read[Line](ws)
	if got.From != "cy" || got.Text != "hi all" {
		t.Fatalf("socket line = %+v", got)
	}
	ev := events.Next()
	if ev.Name != "" {
		t.Fatalf("event name = %q, want none", ev.Name)
	}
	var line struct {
		From, Text string
	}
	if err := json.Unmarshal([]byte(ev.Data), &line); err != nil || line.From != "cy" || line.Text != "hi all" {
		t.Fatalf("event data = %q (%v)", ev.Data, err)
	}
}

func TestALinePostedToASecondInstanceReachesASocketOnTheFirst(t *testing.T) {
	broker := bitetest.NewBroker()
	first := bitetest.New(t, newApp(broker, bites.Options{}))
	second := bitetest.New(t, newApp(broker.Peer(), bites.Options{}))

	ws := first.Dial("/rooms/lobby/ws?name=ada")
	second.Post("/rooms/lobby/messages?name=cy", Say{Text: "from afar"}).Expect(204)

	got := bitetest.Read[Line](ws)
	if got.From != "cy" || got.Text != "from afar" {
		t.Fatalf("line = %+v", got)
	}
}

func TestAPostWithoutANameIsA400NamingTheQueryField(t *testing.T) {
	c := bitetest.New(t, newApp(bitetest.NewBroker(), bites.Options{}))
	c.Post("/rooms/lobby/messages", Say{Text: "hi"}).ExpectInvalid("query.name")
}
