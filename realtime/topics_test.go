package realtime_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/realtime"
)

func TestAKeyOfALocalFamilyReachesOnlyItsSocketsAndIsDroppedWithItsLastOne(t *testing.T) {
	rooms := local[wsOut]()
	srv := roomsApp(t, rooms)
	a, b := memWS(t, srv, "/room/1"), memWS(t, srv, "/room/2")
	waitFor(t, "both rooms to have their socket", func() bool { return rooms.Len("1") == 1 && rooms.Len("2") == 1 })
	if rooms.Keys() != 2 {
		t.Fatalf("Keys %d", rooms.Keys())
	}
	if err := rooms.Publish("1", wsOut{Text: "one"}); err != nil {
		t.Fatal(err)
	}
	rooms.Publish("2", wsOut{Text: "two"})
	rooms.Publish("3", wsOut{Text: "nobody"}) // a key with no socket is no error
	a.expectText(`{"text":"one"}`)
	b.expectText(`{"text":"two"}`)
	a.closeWith(1000, "")
	a.expectEOF()
	waitFor(t, "the room whose last socket left to be dropped", func() bool { return rooms.Keys() == 1 })
	if rooms.Len("1") != 0 {
		t.Fatal("a dropped key still counts a socket")
	}
}

func TestPublishToAKeyReachesItsSocketsOnAnotherInstanceWhenThisOneHasNone(t *testing.T) {
	bus := bitetest.NewBroker()
	here := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{})
	there := realtime.NewTopics[wsOut]("room.", bus.Peer(), realtime.TopicsOptions[wsOut]{})
	c := memWS(t, roomsApp(t, there), "/room/7")
	waitFor(t, "the socket to subscribe", func() bool { return there.Len("7") == 1 })
	if here.Keys() != 0 || bus.Subscriptions("room.7") != 1 {
		t.Fatalf("the publishing instance holds %d keys; the bus has %d subscriptions", here.Keys(), bus.Subscriptions("room.7"))
	}
	if err := here.Publish("7", wsOut{Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	c.expectText(`{"text":"hi"}`)
	c.closeWith(1000, "")
	c.expectEOF()
	waitFor(t, "the key to be dropped and stop listening", func() bool { return there.Keys() == 0 && bus.Subscriptions("room.7") == 0 })
}

func TestAKeyThatIsEmptyOrThatTheBrokerRefusesIsAnErrorAndSubscribesNothing(t *testing.T) {
	if err := local[wsOut]().Publish("", wsOut{}); err == nil || !strings.Contains(err.Error(), "the key is empty") {
		t.Fatalf("empty key: %v", err)
	}
	rooms := realtime.NewTopics[wsOut]("room.", refusalBroker{reject: "the name is over 63 bytes"}, realtime.TopicsOptions[wsOut]{})
	err := rooms.Publish("7", wsOut{})
	if err == nil || err.Error() != `realtime: Topics "room.": the broker does not carry the key "7": the name is over 63 bytes` {
		t.Fatalf("a refused key: %v", err)
	}
	if err := rooms.Subscribe("7", nil); err == nil || rooms.Keys() != 0 {
		t.Fatalf("Subscribe with a refused key: %v, %d keys", err, rooms.Keys())
	}
}

func TestSubscribeUnlessAndResolveWorkOnEveryKeyOfAFamily(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{
		Resolve: func(_ string, v wsOut) (wsOut, bool) { v.Text = strings.ToUpper(v.Text); return v, v.Text != "DROP" },
	})
	joined := make(chan struct{}, 2)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/room/{id}", func(_ context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			var err error
			if in.ID == 2 {
				err = rooms.SubscribeUnless("9", s, func(v wsOut) bool { return v.Text == "MUTED" })
			} else {
				err = rooms.Subscribe("9", s)
			}
			joined <- struct{}{}
			return bites.Inbox[wsMsg]{}, err
		})
	})
	c1, c2 := memWS(t, srv, "/room/1"), memWS(t, srv, "/room/2")
	<-joined
	<-joined
	for _, m := range []string{"muted", "drop", "end"} {
		if err := rooms.Publish("9", wsOut{Text: m}); err != nil {
			t.Fatal(err)
		}
	}
	c1.expectText(`{"text":"MUTED"}`)
	c1.expectText(`{"text":"END"}`)
	c2.expectText(`{"text":"END"}`)
}

func TestResolveOfAFamilyIsGivenTheKeyTheMessageWasPublishedTo(t *testing.T) {
	bus := bitetest.NewBroker()
	var seen []string
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Resolve: func(key string, v wsOut) (wsOut, bool) {
		seen = append(seen, key)
		v.Text = key + ":" + v.Text
		return v, true
	}})
	srv := roomsApp(t, rooms)
	c1, c2 := memWS(t, srv, "/room/1"), memWS(t, srv, "/room/2")
	waitFor(t, "both rooms subscribed", func() bool { return rooms.Keys() == 2 })
	rooms.Publish("2", wsOut{Text: "hi"})
	rooms.Publish("1", wsOut{Text: "yo"})
	c2.expectText(`{"text":"2:hi"}`)
	c1.expectText(`{"text":"1:yo"}`)
	if len(seen) != 2 || seen[0] != "2" || seen[1] != "1" {
		t.Fatalf("the resolver was given the keys %q, want [2 1]", seen)
	}
}

func TestAPublishToAKeyOverMaxPayloadIsAPayloadErrorNamingTheNameTheSizeAndTheLimit(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("room.", bitetest.NewBroker(), realtime.TopicsOptions[wsOut]{MaxPayload: 64})
	err := rooms.Publish("7", wsOut{Text: strings.Repeat("x", 100)})
	var pe *realtime.PayloadError
	if !errors.As(err, &pe) || pe.Name != "room.7" || pe.Size != 111 || pe.Limit != 64 {
		t.Fatalf("Publish returned %#v, want a *PayloadError of room.7, 111 bytes, limit 64", err)
	}
}

func TestAGapSendsTheGapNoticeOfEachKeyThatHasASocketToItsSockets(t *testing.T) {
	bus := bitetest.NewBroker()
	var mu sync.Mutex
	var gaps []string
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{GapNotice: func(key string) wsOut {
		mu.Lock()
		gaps = append(gaps, key)
		mu.Unlock()
		return wsOut{Text: "reload"}
	}})
	srv := roomsApp(t, rooms)
	c := memWS(t, srv, "/room/4")
	waitFor(t, "the socket to subscribe", func() bool { return rooms.Len("4") == 1 })
	bus.Gap()
	c.expectText(`{"text":"reload"}`)
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(gaps, ",") != "4" {
		t.Fatalf("gaps %v", gaps)
	}
}

func TestSocketsJoiningAndLeavingOneKeyAtOnceLeaveNoKeyBehind(t *testing.T) {
	rooms := local[wsOut]()
	srv := roomsApp(t, rooms)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			c := memWS(t, srv, "/room/1")
			c.closeWith(1000, "")
			c.expectEOF()
		})
	}
	wg.Wait()
	waitFor(t, "every socket to leave and the key to be dropped", func() bool { return rooms.Keys() == 0 })
	if err := rooms.Publish("1", wsOut{Text: "after"}); err != nil {
		t.Fatal(err)
	}
}

func TestAZeroTopicsReturnsAnErrorThatSaysToMakeItWithNewTopicsFromEveryMethodThatCanFail(t *testing.T) {
	var zero realtime.Topics[wsOut]
	_, listenErr := zero.Listen("1", func(wsOut) {})
	_, eventsErr := zero.Events("1")
	for i, err := range []error{zero.Publish("1", wsOut{}), zero.PublishLocal("1", wsOut{}), zero.Subscribe("1", nil), listenErr, eventsErr} {
		if err == nil || !strings.Contains(err.Error(), "make it with realtime.NewTopics") || !strings.Contains(err.Error(), "NewLocalBroker") {
			t.Errorf("call %d on a zero Topics: %v, want an error naming NewTopics and NewLocalBroker", i, err)
		}
	}
	if zero.Len("1") != 0 || zero.Keys() != 0 {
		t.Fatal("a zero Topics counts something")
	}
	zero.Unsubscribe("1", nil) // does nothing
}

func TestSubscribeUnlessWithNilPanicsSayingWhatToGive(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "skip is nil") {
			t.Errorf("recovered %v, want skip is nil", r)
		}
	}()
	local[wsOut]().SubscribeUnless("1", nil, nil)
}

func TestAFunctionListeningToOneKeyOfAFamilyHearsThatKeyOnlyAndHoldsTheKeyWithNoSocket(t *testing.T) {
	bus := bitetest.NewBroker()
	here := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{})
	there := realtime.NewTopics[wsOut]("room.", bus.Peer(), realtime.TopicsOptions[wsOut]{})
	var heard []string
	stop, err := here.Listen("7", func(m wsOut) { heard = append(heard, m.Text) })
	if err != nil {
		t.Fatal(err)
	}
	if here.Keys() != 1 || here.Len("7") != 0 || bus.Subscriptions("room.7") != 1 {
		t.Fatalf("a listening function holds %d keys, %d sockets and %d subscriptions, want 1, 0 and 1", here.Keys(), here.Len("7"), bus.Subscriptions("room.7"))
	}
	there.Publish("7", wsOut{Text: "seven"})
	there.Publish("8", wsOut{Text: "eight"})
	if strings.Join(heard, ",") != "seven" {
		t.Fatalf("the function heard %v, want only the key it listens to", heard)
	}
	stop()
	stop() // a second stop does nothing
	there.Publish("7", wsOut{Text: "after"})
	if len(heard) != 1 || here.Keys() != 0 || bus.Subscriptions("room.7") != 0 {
		t.Fatalf("after stop, heard %v, %d keys, %d subscriptions: the key is not dropped", heard, here.Keys(), bus.Subscriptions("room.7"))
	}
}

func TestAFunctionListeningToAKeyHearsTheFrameResolveExpandedWithNoSocket(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{
		Resolve: func(key string, v wsOut) (wsOut, bool) { return wsOut{Text: key + ":" + v.Text}, true },
	})
	var heard []string
	stop, _ := rooms.Listen("7", func(m wsOut) { heard = append(heard, m.Text) })
	defer stop()
	rooms.Publish("7", wsOut{Text: "ref"})
	if strings.Join(heard, ",") != "7:ref" {
		t.Fatalf("the function heard %v, want the resolved frame 7:ref", heard)
	}
}

func TestAListenerAndASocketKeepAKeyTogetherAndALocalFamilyHearsItsOwnPublish(t *testing.T) {
	rooms := local[wsOut]()
	srv := roomsApp(t, rooms)
	var heard []string
	stop, err := rooms.Listen("1", func(m wsOut) { heard = append(heard, m.Text) })
	if err != nil {
		t.Fatal(err)
	}
	c := memWS(t, srv, "/room/1")
	waitFor(t, "the socket to subscribe", func() bool { return rooms.Len("1") == 1 })
	rooms.Publish("1", wsOut{Text: "hi"})
	c.expectText(`{"text":"hi"}`)
	c.closeWith(1000, "")
	c.expectEOF()
	waitFor(t, "the socket to leave", func() bool { return rooms.Len("1") == 0 })
	if rooms.Keys() != 1 {
		t.Fatalf("the key was dropped with its last socket while a function still listens: %d keys", rooms.Keys())
	}
	stop()
	if strings.Join(heard, ",") != "hi" || rooms.Keys() != 0 {
		t.Fatalf("heard %v with %d keys left, want hi and none", heard, rooms.Keys())
	}
}

func TestListenOnAFamilyWithAnEmptyKeyIsAnErrorAndANilFunctionPanicsSayingWhatToGive(t *testing.T) {
	rooms := local[wsOut]()
	if _, err := rooms.Listen("", func(wsOut) {}); err == nil || !strings.Contains(err.Error(), "the key is empty") {
		t.Fatalf("an empty key: %v", err)
	}
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "fn is nil") {
			t.Fatalf("Listen(key, nil) recovered %v", r)
		}
	}()
	rooms.Listen("7", nil)
}

func TestAPublishReachesEverySubscriberWithOneFrameAndAClosedSocketLeavesTheTopic(t *testing.T) {
	topic := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
	socks := make(chan *bites.Socket[wsOut], 3)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/feed", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			topic.Subscribe("1", s)
			socks <- s
			return bites.Inbox[wsMsg]{}, nil
		})
	})
	var ws3 [3]*wsc
	for i := range ws3 {
		ws3[i] = memWS(t, srv, "/feed")
	}
	for range 3 {
		<-socks
	}
	if topic.Len("1") != 3 {
		t.Fatalf("Len %d", topic.Len("1"))
	}
	if err := topic.Publish("1", wsOut{Text: "all"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range ws3 {
		c.expectText(`{"text":"all"}`)
	}
	ws3[0].closeWith(1000, "")
	ws3[0].expectEOF()
	waitFor(t, "the closed socket to leave the topic", func() bool { return topic.Len("1") == 2 })
	topic.Publish("1", wsOut{Text: "two"})
	ws3[1].expectText(`{"text":"two"}`)
	ws3[2].expectText(`{"text":"two"}`)
	empty := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
	if err := empty.Publish("1", wsOut{}); err != nil {
		t.Fatal(err)
	}
}

func TestUnsubscribingStopsMessagesAndSubscribingASocketThatClosedDoesNothing(t *testing.T) {
	topic := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	s := e.sock(t)
	topic.Subscribe("1", s)
	topic.Subscribe("1", s)
	if topic.Len("1") != 1 {
		t.Fatalf("Len %d", topic.Len("1"))
	}
	topic.Unsubscribe("1", s)
	topic.Publish("1", wsOut{Text: "nobody"})
	w.text(`{"text":"marker"}`)
	w.expectText(`{"text":"marker"}`) // the first frame the client gets is not the publish
	w.closeWith(1000, "")
	w.expectEOF()
	e.waitClosed(t)
	topic.Subscribe("1", s)
	waitFor(t, "a closed socket to leave at once", func() bool { return topic.Len("1") == 0 })
}

func TestSubscribeUnlessLeavesOneSocketOutOfTheMessagesItsFunctionSkipsAndAPanicLeavesItOut(t *testing.T) {
	topic := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
	var muted atomic.Bool
	joined := make(chan struct{}, 3)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/feed/{id}", func(_ context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			switch in.ID {
			case 1:
				topic.Subscribe("1", s)
			case 2:
				topic.SubscribeUnless("1", s, func(wsOut) bool { return muted.Load() })
			case 3:
				topic.SubscribeUnless("1", s, func(v wsOut) bool {
					if v.Text == "boom" {
						panic("a filter that fails")
					}
					return false
				})
			}
			joined <- struct{}{}
			return bites.Inbox[wsMsg]{}, nil
		})
	})
	c1, c2, c3 := memWS(t, srv, "/feed/1"), memWS(t, srv, "/feed/2"), memWS(t, srv, "/feed/3")
	for range 3 {
		<-joined
	}
	topic.Publish("1", wsOut{Text: "a"})
	muted.Store(true)
	topic.Publish("1", wsOut{Text: "b"})
	topic.Publish("1", wsOut{Text: "boom"})
	muted.Store(false)
	topic.Publish("1", wsOut{Text: "c"})
	for _, f := range []string{"a", "b", "boom", "c"} {
		c1.expectText(`{"text":"` + f + `"}`)
	}
	for _, f := range []string{"a", "c"} {
		c2.expectText(`{"text":"` + f + `"}`) // b and boom were skipped while muted
	}
	for _, f := range []string{"a", "b", "c"} {
		c3.expectText(`{"text":"` + f + `"}`) // the panic left it out of boom only
	}
	if topic.Len("1") != 3 {
		t.Fatalf("Len %d: a socket with a function is a subscriber", topic.Len("1"))
	}
}

func TestAMessageEverySocketSkipsIsNotEncodedAndSubscribeUnlessWithNilPanics(t *testing.T) {
	topic := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
	joined := make(chan struct{}, 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/feed", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			topic.SubscribeUnless("1", s, func(v wsOut) bool { return v.Text == "skip" })
			joined <- struct{}{}
			return bites.Inbox[wsMsg]{}, nil
		})
	})
	c := memWS(t, srv, "/feed")
	<-joined
	if err := topic.Publish("1", wsOut{Text: "skip"}); err != nil {
		t.Fatal(err)
	}
	topic.Publish("1", wsOut{Text: "next"})
	c.expectText(`{"text":"next"}`)
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "skip is nil") {
			t.Fatalf("recovered %v", r)
		}
	}()
	topic.SubscribeUnless("1", nil, nil)
}

func TestAFamilyThatHoldsMaxKeysRefusesAnotherKeyButStillJoinsOneItHolds(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{MaxKeys: 2})
	stops := make([]func(), 0, 3)
	for _, k := range []string{"a", "b"} {
		stop, err := rooms.Listen(k, func(wsOut) {})
		if err != nil {
			t.Fatalf("Listen %q: %v", k, err)
		}
		stops = append(stops, stop)
	}
	if _, err := rooms.Listen("c", func(wsOut) {}); !errors.Is(err, realtime.ErrTooManyKeys) || !strings.Contains(err.Error(), "TopicsOptions.MaxKeys") {
		t.Fatalf("a third key: %v, want an error wrapping ErrTooManyKeys that names MaxKeys", err)
	}
	if _, err := rooms.Listen("a", func(wsOut) {}); err != nil {
		t.Fatalf("a key already held is refused: %v", err)
	}
	if rooms.Keys() != 2 {
		t.Fatalf("Keys %d, want 2", rooms.Keys())
	}
	stops[0]()
}

func TestASocketPastMaxKeysPerSocketIsRefusedItsNextKeyAndNotOneItIsInAlready(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{MaxKeysPerSocket: 2})
	errs := make(chan []error, 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/room/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			errs <- []error{rooms.Subscribe("a", s), rooms.Subscribe("b", s), rooms.Subscribe("c", s), rooms.Subscribe("a", s)}
			return bites.Inbox[wsMsg]{}, nil
		})
	})
	memWS(t, srv, "/room/1")
	got := <-errs
	if got[0] != nil || got[1] != nil || !errors.Is(got[2], realtime.ErrTooManyKeys) || got[3] != nil {
		t.Fatalf("Subscribe errors %v, want nil, nil, ErrTooManyKeys, nil", got)
	}
	if rooms.Keys() != 2 {
		t.Fatalf("Keys %d: the refused key was made", rooms.Keys())
	}
}

// openSocket opens one socket on /s of a fresh app, subscribed to nothing, and returns it.
func openSocket(t *testing.T) *bites.Socket[wsOut] {
	t.Helper()
	got := make(chan *bites.Socket[wsOut], 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/s", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			got <- s
			return bites.Inbox[wsMsg]{}, nil
		})
	})
	memWS(t, srv, "/s")
	select {
	case s := <-got:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the handler was not called")
		return nil
	}
}

func TestSubscribeAndUnsubscribeOfOneSocketOnManyGoroutinesLeaveNothingBehindInTheSocket(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{MaxKeysPerSocket: 8})
	s := openSocket(t)
	for round := range 300 {
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 50 {
					if g%2 == 0 {
						rooms.Subscribe("k", s)
					} else {
						rooms.Unsubscribe("k", s)
					}
				}
			}()
		}
		wg.Wait()
		rooms.Unsubscribe("k", s)
		for i := range 8 { // the socket is in nothing, so it has room for all eight
			if err := rooms.Subscribe("free-"+strconv.Itoa(i), s); err != nil {
				t.Fatalf("round %d: after unsubscribing everything, subscription %d: %v", round, i+1, err)
			}
		}
		for i := range 8 {
			rooms.Unsubscribe("free-"+strconv.Itoa(i), s)
		}
	}
	if n := rooms.Keys(); n != 0 {
		t.Fatalf("%d keys are still held", n)
	}
}

func TestASocketKeptByCloseAtOrByASocketOwnersTakesNoneOfMaxKeysPerSocket(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{MaxKeysPerSocket: 1})
	s := openSocket(t)
	if err := s.CloseAt(time.Now().Add(24*time.Hour), bites.CloseUnauthorized, "expired"); err != nil {
		t.Fatal(err)
	}
	if err := localOwners().Add("u1", s); err != nil {
		t.Fatal(err)
	}
	if err := rooms.Subscribe("a", s); err != nil {
		t.Fatalf("the first topic of a socket with a CloseAt and an owner: %v", err)
	}
	if err := rooms.Subscribe("b", s); !errors.Is(err, realtime.ErrTooManyKeys) {
		t.Fatalf("the second topic: %v, want ErrTooManyKeys", err)
	}
}

func TestASocketThatJoinsAfterABrokerEndedASubscriptionForGoodSubscribesAgainThoughListenKeptTheKey(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: quiet()})
	heard := make(chan wsOut, 8)
	stop, err := rooms.Listen("1", func(v wsOut) { heard <- v })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	srv := roomsApp(t, rooms)
	first := memWS(t, srv, "/room/1")
	waitFor(t, "the first socket to subscribe", func() bool { return rooms.Len("1") == 1 })
	bus.FailSubscriptions(nil)
	if n := bus.Subscriptions("room.1"); n != 0 {
		t.Fatalf("%d subscriptions right after the failure", n)
	}
	second := memWS(t, srv, "/room/1") // joins while the first is still closing
	waitFor(t, "the key to subscribe again", func() bool { return bus.Subscriptions("room.1") == 1 })
	first.expectClose(1011)
	if err := rooms.Publish("1", wsOut{Text: "back"}); err != nil {
		t.Fatal(err)
	}
	second.expectText(`{"text":"back"}`)
	select {
	case v := <-heard:
		if v.Text != "back" {
			t.Fatalf("Listen heard %+v", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Listen heard nothing once the key subscribed again")
	}
}

func TestPublishLocalOfAnEmptyKeyOrOneTheBrokerRefusesIsTheErrorPublishGives(t *testing.T) {
	if err := local[wsOut]().PublishLocal("", wsOut{}); err == nil || !strings.Contains(err.Error(), "the key is empty") {
		t.Fatalf("an empty key: %v", err)
	}
	rooms := realtime.NewTopics[wsOut]("room.", refusalBroker{reject: "too long"}, realtime.TopicsOptions[wsOut]{})
	if err := rooms.PublishLocal("7", wsOut{}); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("a key the broker refuses: %v", err)
	}
}

// heldBroker keeps the Subscriber of the one subscription, for a test that delivers by hand.
type heldBroker struct {
	refusalBroker
	sub chan realtime.Subscriber
}

func (b heldBroker) Subscribe(_ string, s realtime.Subscriber) func() {
	b.sub <- s
	return func() {}
}

func TestADeliveredPayloadIsReadWithoutWritingPastItsLength(t *testing.T) {
	bus := heldBroker{sub: make(chan realtime.Subscriber, 1)}
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: quiet()})
	heard := make(chan string, 1)
	stop, err := rooms.Listen("1", func(v wsOut) { heard <- v.Text })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	payload := `{"text":"a\nb\tc\"d"}`
	buf := []byte(payload + strings.Repeat("#", 64))
	(<-bus.sub).Deliver(buf[:len(payload)])
	if got := <-heard; got != "a\nb\tc\"d" {
		t.Fatalf("heard %q", got)
	}
	if tail := string(buf[len(payload):]); tail != strings.Repeat("#", 64) {
		t.Fatalf("the bytes past the payload were written: %q", tail)
	}
}

func TestAKeyThatOnlyListenHoldsIsSubscribedAgainAfterTheBrokerEndedItAndIsToldOfAGap(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: quiet(),
		GapNotice: func(key string) wsOut { return wsOut{Text: "gap " + key} }})
	heard := make(chan wsOut, 8)
	stop, err := rooms.Listen("1", func(v wsOut) { heard <- v })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	hear := func(want string) {
		t.Helper()
		select {
		case v := <-heard:
			if v.Text != want {
				t.Fatalf("Listen heard %+v, want %q", v, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("Listen heard nothing, want %q", want)
		}
	}
	for range 2 { // a later failure is retried too
		bus.FailSubscriptions(errors.New("authorization revoked"))
		hear("gap 1")
		if n := bus.Subscriptions("room.1"); n != 1 {
			t.Fatalf("%d subscriptions after the gap notice", n)
		}
		if err := rooms.Publish("1", wsOut{Text: "back"}); err != nil {
			t.Fatal(err)
		}
		hear("back")
	}
}

func TestAKeyThatOnlyListenHoldsStaysUnsubscribedWhenTheBrokerWasClosedOrTheListenerStopped(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		stop bool
	}{
		{"the broker was closed", nil, false}, // FailSubscriptions(nil) is ErrBrokerClosed
		{"the listener stopped during the wait", errors.New("revoked"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := bitetest.NewBroker()
			rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: quiet()})
			stop, err := rooms.Listen("1", func(wsOut) {})
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			bus.FailSubscriptions(tc.err)
			if tc.stop {
				stop()
			}
			time.Sleep(300 * time.Millisecond) // past the first wait of 100 to 120 ms
			if n := bus.Subscriptions("room.1"); n != 0 {
				t.Fatalf("%d subscriptions, want none", n)
			}
		})
	}
}

func TestRetryListenersUsesAppClockAndCancelsTimerWhenListenerStops(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: quiet()})
	srv, clk, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/feed", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{}, rooms.Subscribe("1", s)
		})
	})
	c := memWS(t, srv, "/feed")
	waitFor(t, "socket joined", func() bool { return rooms.Len("1") == 1 })
	stop, err := rooms.Listen("1", func(wsOut) {})
	if err != nil {
		t.Fatal(err)
	}
	bus.FailSubscriptions(errors.New("revoked"))
	c.expectClose(bites.CloseInternalError)
	c.closeWith(1011, "")
	// Without advancing the app clock, retryListeners must not have resubscribed yet.
	time.Sleep(150 * time.Millisecond)
	if n := bus.Subscriptions("room.1"); n != 0 {
		t.Fatalf("resubscribed before app clock advanced: %d", n)
	}
	// Stopping the listener cancels the pending retry timer.
	stop()
	clk.Advance(time.Second)
	time.Sleep(20 * time.Millisecond)
	if n := bus.Subscriptions("room.1"); n != 0 {
		t.Fatalf("resubscribed after listener stopped: %d", n)
	}
}

// deadBroker ends every subscription as it is made, with a failure that is not ErrBrokerClosed.
type deadBroker struct {
	refusalBroker
	made *atomic.Int32
}

func (b deadBroker) Subscribe(_ string, s realtime.Subscriber) func() {
	b.made.Add(1)
	s.Fail(errors.New("permission denied"))
	return func() {}
}

func TestAKeyThatOnlyListenHoldsOnABrokerThatKeepsRefusingIsRetriedEachTimeLaterAndSaysSoSparingly(t *testing.T) {
	bus := deadBroker{made: new(atomic.Int32)}
	var log logBuf
	var notices atomic.Int32
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: logTo(&log),
		GapNotice: func(string) wsOut { notices.Add(1); return wsOut{} }})
	stop, err := rooms.Listen("1", func(wsOut) {})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "two retries", func() bool { return bus.made.Load() >= 3 })
	time.Sleep(200 * time.Millisecond)
	// The waits double from 100 ms: the third retry is at least 700 ms after Listen.
	if n := bus.made.Load(); n > 4 {
		t.Fatalf("%d subscriptions in half a second, want the waits to grow", n)
	}
	stop()
	if n := notices.Load(); n != 0 {
		t.Fatalf("%d gap notices for subscriptions that were ended as they were made", n)
	}
	// The first failure, and the retries at one line a second.
	if n := strings.Count(log.String(), "level=ERROR"); n > 2 {
		t.Fatalf("%d Error lines:\n%s", n, log.String())
	}
	made := bus.made.Load()
	time.Sleep(time.Second)
	if n := bus.made.Load(); n != made {
		t.Fatalf("still retried after the listener stopped: %d subscriptions, then %d", made, n)
	}
}

func BenchmarkTopicsPublishParallel(b *testing.B) {
	rooms := realtime.NewTopics[wsOut]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
	keys := make([]string, 256)
	stops := make([]func(), len(keys))
	for i := range keys {
		keys[i] = strconv.Itoa(i)
		stop, err := rooms.Listen(keys[i], func(wsOut) {})
		if err != nil {
			b.Fatal(err)
		}
		stops[i] = stop
	}
	b.Cleanup(func() {
		for _, s := range stops {
			s()
		}
	})
	msg := wsOut{Text: "hi"}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_ = rooms.Publish(keys[i&255], msg)
			i++
		}
	})
}

func TestTwoSocketsAndAnEventReaderOfAKeySeeOneOrderUnderFourConcurrentPublishers(t *testing.T) {
	const publishers, each = 4, 5000 // enough that two of them meet on a busy machine of two cores
	rooms := local[wsOut]()
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/feed", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{}, rooms.Subscribe("1", s)
		})
		app.Public().Get("/events", func(context.Context, Empty) (bites.Events[wsOut], error) { return rooms.Events("1") })
	})
	socks := []*wsc{memWS(t, srv, "/feed"), memWS(t, srv, "/feed")}
	events := srv.Events("/events")
	waitFor(t, "both sockets", func() bool { return rooms.Len("1") == 2 })

	var seen [3][]string
	var readers sync.WaitGroup
	for i, c := range socks {
		readers.Go(func() {
			for range publishers * each {
				r := readFrame(c.br)
				if r.err != nil {
					return
				}
				seen[i] = append(seen[i], string(r.p))
			}
		})
	}
	readers.Go(func() {
		for range publishers * each {
			seen[2] = append(seen[2], events.Next().Data)
		}
	})
	var pubs sync.WaitGroup
	for p := range publishers {
		pubs.Go(func() {
			for i := range each {
				if err := rooms.Publish("1", wsOut{Text: fmt.Sprintf("%d-%d", p, i)}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	pubs.Wait()
	readers.Wait()
	for i, what := range []string{"the first socket", "the second socket", "the event reader"} {
		if len(seen[i]) != publishers*each {
			t.Fatalf("%s got %d messages, want %d", what, len(seen[i]), publishers*each)
		}
	}
	for i := range seen[0] {
		if seen[1][i] != seen[0][i] || seen[2][i] != seen[0][i] {
			t.Fatalf("message %d is %s on the first socket, %s on the second and %s on the event reader", i, seen[0][i], seen[1][i], seen[2][i])
		}
	}
}

// Run with -race: the handshake settles compression before the handler, so a socket another
// goroutine can already send to is never written to again.
func TestJoiningATopicWhileAnotherGoroutinePublishesIsRaceFreeWithCompressionOn(t *testing.T) {
	rooms := local[wsOut]()
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/feed", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			if err := rooms.Subscribe("1", s); err != nil {
				return bites.Inbox[wsMsg]{}, err
			}
			time.Sleep(100 * time.Microsecond) // the rest of a join: what was published meanwhile is queued
			return bites.Inbox[wsMsg]{}, nil
		})
	}, func(o *bites.Options) { o.WebSocketCompression = &bites.WebSocketCompression{} })
	stop := make(chan struct{})
	var pub sync.WaitGroup
	pub.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				rooms.Publish("1", wsOut{Text: strings.Repeat("compress me ", 100)})
				time.Sleep(20 * time.Microsecond)
			}
		}
	})
	for range 50 {
		c := memWS(t, srv, "/feed", "Sec-WebSocket-Extensions: permessage-deflate")
		if c.hdr["sec-websocket-extensions"] == "" {
			t.Fatal("compression was not negotiated")
		}
		c.next()
		c.c.Close()
	}
	close(stop)
	pub.Wait()
}

func TestAKeyPastMaxKeysAnswersA503WhereTheErrorIsReturned(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{MaxKeys: 1})
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/room/{id}", func(_ context.Context, in struct {
			ID string `path:"id"`
		}, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{}, rooms.Subscribe(in.ID, s)
		})
		app.Public().Get("/events/{id}", func(_ context.Context, in struct {
			ID string `path:"id"`
		}) (bites.Events[wsOut], error) {
			return rooms.Events(in.ID)
		})
	})
	memWS(t, srv, "/room/1")
	if w := handshake(t, srv.Conn("203.0.113.9:4000"), "/room/2"); w.status != 503 || w.hdr["content-type"] != "application/problem+json" {
		t.Fatalf("a Subscribe past MaxKeys: %d %v %s, want a 503 problem", w.status, w.hdr, w.body)
	}
	if r := srv.Get("/events/2"); r.Status != 503 || r.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("an Events past MaxKeys: %d %v %s, want a 503 problem", r.Status, r.Header, r.Body)
	}
}
