package realtime_test

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/realtime"
)

type watchIn struct {
	Room string `path:"room"`
}

// eventsApp serves GET /rooms/{room}/events, the event stream of the room's key in rooms, and
// /rooms/{room}/ws, a socket of it, with a fake clock and a log the test reads.
func eventsApp(t *testing.T, rooms *realtime.Topics[wsOut], opts ...func(*bites.Options)) (*bitetest.Client, *bitetest.Clock, *logBuf) {
	t.Helper()
	return startWS(t, func(app *bites.App) {
		app.Public().Get("/rooms/{room}/events", func(_ context.Context, in watchIn) (bites.Events[wsOut], error) {
			return rooms.Events(in.Room)
		})
		app.Public().WebSocket("/rooms/{room}/ws", func(_ context.Context, in watchIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{}, rooms.Subscribe(in.Room, s)
		})
	}, opts...)
}

// open opens the event stream of room and reads its opening comment, after which the reader is
// in the key and gets every message published.
func open(t *testing.T, srv *bitetest.Client, room string) *bitetest.EventStream {
	t.Helper()
	ev := srv.Events("/rooms/" + room + "/events")
	if first, err := ev.TryNext(0); err != nil || first.Comment != "open" {
		t.Fatalf("the stream opened with %+v %v, want the comment open", first, err)
	}
	return ev
}

func TestAnEventStreamOfAKeyOpensWithACommentAndGetsEachMessagePublishedAfterAsOneEventOfJSON(t *testing.T) {
	rooms := local[wsOut]()
	srv, _, _ := eventsApp(t, rooms)
	ev := open(t, srv, "7")
	if rooms.Keys() != 1 || rooms.Len("7") != 0 {
		t.Fatalf("an open stream holds %d keys and counts %d sockets, want 1 and 0", rooms.Keys(), rooms.Len("7"))
	}
	rooms.Publish("8", wsOut{Text: "another room"})
	rooms.Publish("7", wsOut{Text: "hi"})
	rooms.Publish("7", wsOut{Text: "two\nlines"})
	if got := ev.Next(); got.Data != `{"text":"hi"}` || got.Name != "" {
		t.Fatalf("the first event is %+v", got)
	}
	if got := ev.Next(); got.Data != `{"text":"two\nlines"}` {
		t.Fatalf("the second event is %+v: a message is one data field of JSON", got)
	}
}

func TestAMessageOfAKeyReachesItsSocketsAndItsEventReadersOnEveryInstanceAndSoDoesTheGapNotice(t *testing.T) {
	bus := bitetest.NewBroker()
	notice := realtime.TopicsOptions[wsOut]{GapNotice: func(key string) wsOut { return wsOut{Text: "reload " + key} }}
	a := realtime.NewTopics[wsOut]("room.", bus, notice)
	b := realtime.NewTopics[wsOut]("room.", bus.Peer(), notice)
	sa, _, _ := eventsApp(t, a)
	sb, _, _ := eventsApp(t, b)
	sock := memWS(t, sa, "/rooms/1/ws")
	waitFor(t, "the socket to subscribe", func() bool { return a.Len("1") == 1 })
	ra, rb := open(t, sa, "1"), open(t, sb, "1")
	if err := a.Publish("1", wsOut{Text: "all"}); err != nil {
		t.Fatal(err)
	}
	sock.expectText(`{"text":"all"}`)
	for _, r := range []*bitetest.EventStream{ra, rb} {
		if got := r.Next(); got.Data != `{"text":"all"}` {
			t.Fatalf("a reader got %+v", got)
		}
	}
	bus.Gap()
	sock.expectText(`{"text":"reload 1"}`)
	for _, r := range []*bitetest.EventStream{ra, rb} {
		if got := r.Next(); got.Data != `{"text":"reload 1"}` {
			t.Fatalf("a reader got %+v after a gap, want the notice", got)
		}
	}
}

func TestAReaderThatFallsMoreThanSendQueueBehindGetsTheGapNoticeACommentAndItsStreamEndsWithAWarn(t *testing.T) {
	var logs logBuf
	rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{
		GapNotice: func(string) wsOut { return wsOut{Text: "missed"} },
		Log:       logTo(&logs),
	})
	srv, _, _ := eventsApp(t, rooms, func(o *bites.Options) { o.Limits = bites.Limits{SendQueue: 1024} })
	ev := open(t, srv, "1")
	line := wsOut{Text: strings.Repeat("x", 200)}
	for range 3000 { // 600 KB that the client does not read: the connection fills and the queue overflows
		rooms.Publish("1", line)
	}
	var got []bitetest.Event
	for {
		e, err := ev.TryNext(0)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("after %d events: %v", len(got), err)
		}
		got = append(got, e)
	}
	if len(got) < 2 || len(got) > 3000 {
		t.Fatalf("the stream sent %d things before it ended", len(got))
	}
	notice, last := got[len(got)-2], got[len(got)-1]
	if notice.Data != `{"text":"missed"}` || !strings.Contains(last.Comment, "fell more than 1024 bytes behind") {
		t.Fatalf("the stream ended with %+v and %+v, want the gap notice and a comment that says why", notice, last)
	}
	for _, want := range []string{"level=WARN", "fell behind", "topic=t.1"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("the log lacks %q: %s", want, logs.String())
		}
	}
	waitFor(t, "the reader to leave its key", func() bool { return rooms.Keys() == 0 })
}

func TestAnIdleEventStreamIsSentAKeepAliveCommentEachHeartbeatIntervalOnTheAppsClock(t *testing.T) {
	rooms := local[wsOut]()
	srv, clk, _ := eventsApp(t, rooms, func(o *bites.Options) { o.Limits = bites.Limits{HeartbeatInterval: 10 * time.Second} })
	ev := open(t, srv, "1")
	if _, err := ev.TryNext(50 * time.Millisecond); err == nil {
		t.Fatal("something was sent before the interval passed")
	}
	for range 2 {
		clk.Advance(10 * time.Second)
		if got, err := ev.TryNext(0); err != nil || got.Comment != "keep-alive" {
			t.Fatalf("got %+v %v, want the keep-alive comment", got, err)
		}
	}
}

func TestAnEventStreamHoldsItsKeyAndItsBrokerSubscriptionUntilTheClientLeaves(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{})
	srv, _, _ := eventsApp(t, rooms)
	ev := open(t, srv, "3")
	if rooms.Keys() != 1 || bus.Subscriptions("room.3") != 1 {
		t.Fatalf("an open stream holds %d keys and %d subscriptions, want 1 and 1", rooms.Keys(), bus.Subscriptions("room.3"))
	}
	ev.Close()
	waitFor(t, "the key to be dropped and its subscription stopped", func() bool { return rooms.Keys() == 0 && bus.Subscriptions("room.3") == 0 })
}

func TestABrokerThatEndsASubscriptionForGoodEndsTheEventStreamsOfTheKeyWithAComment(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: quiet()})
	srv, _, _ := eventsApp(t, rooms)
	ev := open(t, srv, "4")
	bus.FailSubscriptions(nil)
	if got, err := ev.TryNext(0); err != nil || !strings.Contains(got.Comment, "the broker ended") {
		t.Fatalf("got %+v %v, want a comment that the broker ended the subscription", got, err)
	}
	if _, err := ev.TryNext(0); !errors.Is(err, io.EOF) {
		t.Fatalf("the stream did not end: %v", err)
	}
}

func TestEventsOfAKeyThatIsEmptyOrThatTheBrokerRefusesIsAnErrorTheHandlerAnswersWith(t *testing.T) {
	if _, err := local[wsOut]().Events(""); err == nil || !strings.Contains(err.Error(), "the key is empty") {
		t.Fatalf("an empty key: %v", err)
	}
	rooms := realtime.NewTopics[wsOut]("room.", refusalBroker{reject: "too long"}, realtime.TopicsOptions[wsOut]{})
	srv, _, _ := eventsApp(t, rooms)
	if rp := srv.Do(bitetest.Request{Method: "GET", Target: "/rooms/7/events"}); rp.Status != 500 {
		t.Fatalf("a key the broker refuses answered %d %s, want the handler's error as a 500", rp.Status, rp.Text())
	}
}

func TestAMessagePublishedRightAfterBitetestsEventsReturnsReachesTheStreamWithNoWaitForTheOpenComment(t *testing.T) {
	rooms := local[wsOut]()
	srv, _, _ := eventsApp(t, rooms)
	for i := range 50 { // the head goes out with the comment open, written after the stream joined its key
		room := strconv.Itoa(100 + i)
		ev := srv.Events("/rooms/" + room + "/events")
		rooms.Publish(room, wsOut{Text: "now"})
		if got := ev.Next(); got.Data != `{"text":"now"}` {
			t.Fatalf("round %d: the first event is %+v", i, got)
		}
		ev.Close()
	}
}
