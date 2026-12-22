package realtime_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/ws"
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

// stalled opens the event stream of room on a connection that reads nothing, so the server's
// write of a frame larger than the connection holds (64 KiB) blocks, and returns the function
// that reads at last: everything the server sends until the stream ends.
func stalled(t *testing.T, srv *bitetest.Client, rooms *realtime.Topics[wsOut], room string) (read func() string) {
	t.Helper()
	keys := rooms.Keys()
	c := srv.Conn("203.0.113.9:4000")
	fmt.Fprintf(c, "GET /rooms/%s/events HTTP/1.1\r\nHost: test\r\n\r\n", room)
	waitFor(t, "the reader to join its key", func() bool { return rooms.Keys() == keys+1 })
	return func() string {
		t.Helper()
		got := make(chan string, 1)
		go func() {
			var all strings.Builder
			b := make([]byte, 32<<10)
			for !strings.HasSuffix(all.String(), "\r\n0\r\n\r\n") {
				n, err := c.Read(b)
				all.Write(b[:n])
				if err != nil {
					break
				}
			}
			got <- all.String()
		}()
		select {
		case s := <-got:
			return s
		case <-time.After(5 * time.Second):
			t.Fatal("the stream did not end in 5 s")
			return ""
		}
	}
}

func TestTheBatchAReaderIsStillWritingCountsAgainstItsSendQueue(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{Log: quiet()})
	srv, _, _ := eventsApp(t, rooms, func(o *bites.Options) { o.Limits = bites.Limits{SendQueue: 100 << 10} })
	read := stalled(t, srv, rooms, "1")
	big := wsOut{Text: strings.Repeat("x", 90<<10)}
	rooms.Publish("1", big)
	time.Sleep(100 * time.Millisecond) // the stream takes the frame and blocks inside its write
	rooms.Publish("1", big)            // 180 KiB waiting on this reader, over its 100 KiB
	got := read()
	if n := strings.Count(got, "data: "); n != 1 || !strings.Contains(got, ": closed: this reader fell more than") {
		t.Fatalf("got %d events, ending %q, want one event and the comment that it fell behind", n, got[max(len(got)-200, 0):])
	}
}

func TestTheReaderHoldingTheMostIsEndedWhenAnotherSendWouldPassSendBudget(t *testing.T) {
	var logs logBuf
	rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{Log: logTo(&logs)})
	srv, _, _ := eventsApp(t, rooms, func(o *bites.Options) { o.Limits = bites.Limits{SendBudget: 300 << 10} })
	read := stalled(t, srv, rooms, "1")
	part := wsOut{Text: strings.Repeat("x", 90<<10)}
	rooms.Publish("1", part)
	time.Sleep(100 * time.Millisecond) // taken by the stream, which blocks writing it
	for range 2 {
		rooms.Publish("1", part) // queued: 270 KiB of the 300 KiB budget is this reader's
	}
	little := open(t, srv, "2")
	rooms.Publish("2", part) // refused by the budget: the reader of "1" holds the most
	if got, err := little.TryNext(0); err != nil || got.Data == "" {
		t.Fatalf("the reader that held little got %+v %v, want its message", got, err)
	}
	got := read()
	if n := strings.Count(got, "data: "); n != 1 || !strings.Contains(got, "send budget") {
		t.Fatalf("got %d events, ending %q, want the one in flight and the comment that names the send budget", n, got[max(len(got)-200, 0):])
	}
	if !strings.Contains(logs.String(), "send budget") {
		t.Fatalf("the log does not say the budget ended a reader: %s", logs.String())
	}
}

func TestAWebSocketSendThatTheBudgetRefusesEndsTheReaderHoldingTheMostAndGoesThrough(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{Log: quiet()})
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().Get("/rooms/{room}/events", func(_ context.Context, in watchIn) (bites.Events[wsOut], error) { return rooms.Events(in.Room) })
		app.Public().WebSocket("/s/{id}", e.join)
	}, func(o *bites.Options) { o.Limits = bites.Limits{SendBudget: 300 << 10} })
	read := stalled(t, srv, rooms, "1")
	part := wsOut{Text: strings.Repeat("x", 90<<10)}
	rooms.Publish("1", part)
	time.Sleep(100 * time.Millisecond)
	for range 2 {
		rooms.Publish("1", part)
	}
	w := memWS(t, srv, "/s/1")
	s := e.sock(t)
	if err := s.Send(part); err != nil {
		t.Fatalf("a socket with nothing queued was refused: %v", err)
	}
	if op, p := w.next(); op != ws.OpText || len(p) < 90<<10 {
		t.Fatalf("opcode %d, %d bytes", op, len(p))
	}
	if got := read(); !strings.Contains(got, "send budget") {
		t.Fatalf("the reader ended %q", got[max(len(got)-200, 0):])
	}
}

func TestAnEventTheBudgetRefusesClosesTheSocketHoldingTheMostAndReachesItsReader(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{Log: quiet()})
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().Get("/rooms/{room}/events", func(_ context.Context, in watchIn) (bites.Events[wsOut], error) { return rooms.Events(in.Room) })
		app.Public().WebSocket("/s/{id}", e.join)
	}, func(o *bites.Options) { o.Limits = bites.Limits{SendBudget: 300 << 10} })
	hog := memWS(t, srv, "/s/1") // reads nothing until the end
	s := e.sock(t)
	part := wsOut{Text: strings.Repeat("x", 90<<10)}
	if err := s.Send(part); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	for range 2 {
		if err := s.Send(part); err != nil {
			t.Fatal(err)
		}
	}
	ev := open(t, srv, "2")
	rooms.Publish("2", part)
	if got, err := ev.TryNext(0); err != nil || got.Data == "" {
		t.Fatalf("the reader got %+v %v, want its message", got, err)
	}
	op, p := hog.next()
	for op == ws.OpText {
		op, p = hog.next()
	}
	if op != ws.OpClose || binary.BigEndian.Uint16(p) != 1013 {
		t.Fatalf("the hog ended with opcode %d %q, want a Close 1013", op, p)
	}
}

func TestABrokerThatEndsASubscriptionStillSendsAReaderWhatWasQueuedForIt(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: quiet()})
	srv, _, _ := eventsApp(t, rooms)
	read := stalled(t, srv, rooms, "4")
	rooms.Publish("4", wsOut{Text: strings.Repeat("x", 90<<10)})
	time.Sleep(100 * time.Millisecond) // the stream blocks writing the first
	rooms.Publish("4", wsOut{Text: "queued"})
	bus.FailSubscriptions(nil)
	got := read()
	if !strings.Contains(got, `data: {"text":"queued"}`) || !strings.Contains(got, "the broker ended") {
		t.Fatalf("the stream ended %q, want the queued event and then the comment", got[max(len(got)-200, 0):])
	}
}

type ratio struct {
	R float64 `json:"r"`
}

func TestAGapNoticeThatCannotBeEncodedForAReaderThatFellBehindIsLogged(t *testing.T) {
	var logs logBuf
	rooms := realtime.NewTopics[ratio]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[ratio]{
		GapNotice: func(string) ratio { return ratio{math.NaN()} },
		Log:       logTo(&logs),
	})
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().Get("/events", func(context.Context, Empty) (bites.Events[ratio], error) { return rooms.Events("1") })
	}, func(o *bites.Options) { o.Limits = bites.Limits{SendQueue: 16} }) // one event is 15 bytes
	ev := srv.Events("/events")
	waitFor(t, "the reader to join", func() bool { return rooms.Keys() == 1 })
	waitFor(t, "a second event to find the first still waiting", func() bool {
		rooms.Publish("1", ratio{1})
		rooms.Publish("1", ratio{1})
		return rooms.Keys() == 0
	})
	for {
		if _, err := ev.TryNext(0); err != nil {
			break
		}
	}
	if !strings.Contains(logs.String(), "gap notice could not be encoded") {
		t.Fatalf("the log does not say the notice was lost: %s", logs.String())
	}
}

// streamResult serves the event stream of key "1" at /events, running before first, and reports
// what the stream's function returned.
func streamResult(t *testing.T, rooms *realtime.Topics[wsOut], before func(context.Context)) (*bitetest.Client, chan error) {
	t.Helper()
	res := make(chan error, 1)
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().Get("/events", func(context.Context, Empty) (bites.Events[wsOut], error) {
			ev, err := rooms.Events("1")
			run := ev.Run
			ev.Run = func(ctx context.Context, e bites.EventSender[wsOut]) error {
				before(ctx)
				err := run(ctx, e)
				res <- err
				return err
			}
			return ev, err
		})
	})
	return srv, res
}

func TestAnEventStreamThatShutdownCancelsReturnsTheContextsErrorAndEndsCleanly(t *testing.T) {
	rooms := local[wsOut]()
	srv, res := streamResult(t, rooms, func(context.Context) {})
	ev := srv.Events("/events")
	if got, err := ev.TryNext(0); err != nil || got.Comment != "open" {
		t.Fatalf("the stream opened with %+v %v", got, err)
	}
	go srv.Shutdown()
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("the stream's function returned %v, want context.Canceled", err)
	}
	if _, err := ev.TryNext(0); !errors.Is(err, io.EOF) {
		t.Fatalf("the stream did not end cleanly: %v", err)
	}
}

func TestAnEventStreamWhoseContextHasEndedJoinsNothingAndSendsNoOpenComment(t *testing.T) {
	rooms := local[wsOut]()
	cancelled := make(chan struct{})
	srv, res := streamResult(t, rooms, func(ctx context.Context) { <-ctx.Done(); close(cancelled) })
	conn := srv.Conn("203.0.113.9:4000")
	fmt.Fprintf(conn, "GET /events HTTP/1.1\r\nHost: test\r\n\r\n")
	time.Sleep(50 * time.Millisecond)
	go srv.Shutdown()
	body, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	<-cancelled
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("the stream's function returned %v, want context.Canceled", err)
	}
	if strings.Contains(string(body), ": open") || !strings.HasSuffix(string(body), "0\r\n\r\n") {
		t.Fatalf("the answer was %q, want an empty stream that ended cleanly", body)
	}
}

func TestAReaderThatNeverReadsItsEndIsDroppedCloseTimeoutLaterAndGivesItsBytesBack(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{Log: quiet()})
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) {
		app.Public().Get("/rooms/{room}/events", func(_ context.Context, in watchIn) (bites.Events[wsOut], error) { return rooms.Events(in.Room) })
		app.Public().WebSocket("/s/{id}", e.join)
	}, func(o *bites.Options) { o.Limits = bites.Limits{SendQueue: 100 << 10, SendBudget: 120 << 10} })
	stalled(t, srv, rooms, "1") // never read
	part := wsOut{Text: strings.Repeat("x", 90<<10)}
	rooms.Publish("1", part)
	time.Sleep(100 * time.Millisecond) // the stream blocks writing it
	rooms.Publish("1", part)           // behind
	if rooms.Keys() != 1 {
		t.Fatal("the reader left before its write ended")
	}
	for range 6 { // CloseTimeout is 5 s; the write timeout is 30 s
		clk.Advance(time.Second)
	}
	waitFor(t, "the reader to be dropped", func() bool { return rooms.Keys() == 0 })
	w := memWS(t, srv, "/s/1")
	if err := e.sock(t).Send(part); err != nil {
		t.Fatalf("the dropped reader's bytes are still charged: %v", err)
	}
	w.next()
}

// The streaming guide, "Ending a stream at sign-out": nothing of the framework's ends an event stream
// when its User is signed out, and a Run wrapped with a context that a sign-out cancels ends there.
func TestAnEventStreamStaysOpenWhenItsOwnersSocketsAreClosedAndEndsWhenTheContextItsRunWasWrappedWithIsCancelled(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("t.", bus, realtime.TopicsOptions[wsOut]{Log: quiet()})
	signouts := realtime.NewTopics[Empty]("signedout.", bus, realtime.TopicsOptions[Empty]{GapNotice: func(string) Empty { return Empty{} }})
	owners := realtime.NewSocketOwners("signout", bus, realtime.SocketOwnersOptions{Log: quiet()})
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().Get("/plain", func(context.Context, Empty) (bites.Events[wsOut], error) { return rooms.Events("ada") })
		app.Public().Get("/wrapped", func(context.Context, Empty) (bites.Events[wsOut], error) {
			events, err := rooms.Events("ada")
			run := events.Run
			events.Run = func(ctx context.Context, e bites.EventSender[wsOut]) error {
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				stop, err := signouts.Listen("ada", func(Empty) { cancel() })
				if err != nil {
					return err
				}
				defer stop()
				return run(ctx, e)
			}
			return events, err
		})
	})
	opened := func(target string) *bitetest.EventStream {
		ev := srv.Events(target)
		if first, err := ev.TryNext(0); err != nil || first.Comment != "open" {
			t.Fatalf("the stream opened with %+v %v", first, err)
		}
		return ev
	}
	plain := opened("/plain")
	for _, end := range []func(){func() { signouts.Publish("ada", Empty{}) }, bus.Gap} {
		wrapped := opened("/wrapped")
		if _, err := owners.Close("ada", bites.CloseUnauthorized, "signed out"); err != nil {
			t.Fatal(err)
		}
		rooms.Publish("ada", wsOut{Text: "after"})
		for _, ev := range []*bitetest.EventStream{plain, wrapped} {
			if got := ev.Next(); got.Data != `{"text":"after"}` {
				t.Fatalf("after SocketOwners.Close the stream got %+v: it stays open", got)
			}
		}
		end()
		if got, err := wrapped.TryNext(0); !errors.Is(err, io.EOF) {
			t.Fatalf("after the sign-out the wrapped stream got %+v %v, want its end", got, err)
		}
	}
}
