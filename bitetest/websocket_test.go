package bitetest_test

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

type in struct {
	ID int64 `path:"id"`
}
type msg struct{ Text string }
type out struct {
	Text string `json:"text"`
}

func startEcho(t *testing.T, closed chan bites.CloseInfo) (*bitetest.Client, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})

	app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ in, s *bites.Socket[out]) (bites.Inbox[msg], error) {
		return bites.Inbox[msg]{
			OnMessage: func(_ context.Context, m msg) error { return s.Send(out{Text: m.Text}) },
			OnClose: func(i bites.CloseInfo) {
				if closed != nil {
					closed <- i
				}
			},
		}, nil
	})
	return bitetest.New(t, app), clk
}

func TestAWebSocketClientSendsTextAndJSONAndReadsTheEchoAsTextAndJSON(t *testing.T) {
	srv, _ := startEcho(t, nil)
	w := srv.Dial("/rooms/7")
	if w.Response.Status != 101 || w.Response.Get("upgrade") != "websocket" {
		t.Fatalf("handshake answer %d %v", w.Response.Status, w.Response.Header)
	}
	w.SendText(`{"text":"hello"}`)
	if got := w.ReadText(); got != `{"text":"hello"}` {
		t.Fatalf("got %q", got)
	}
	w.Send(map[string]string{"text": "again"})
	if o := w.Read[out](); o.Text != "again" {
		t.Fatalf("got %+v", o)
	}
}

func TestAMessageSentInFragmentsIsOneMessageToTheServer(t *testing.T) {
	srv, _ := startEcho(t, nil)
	w := srv.Dial("/rooms/1")
	w.SendFragments(`{"te`, `xt":"in `, `parts"}`)
	if got := w.ReadText(); got != `{"text":"in parts"}` {
		t.Fatalf("got %q", got)
	}
}

func TestACloseWithAStatusIsAnsweredWithTheSameStatusAndThenTheConnectionEnds(t *testing.T) {
	closed := make(chan bites.CloseInfo, 1)
	srv, _ := startEcho(t, closed)
	w := srv.Dial("/rooms/1")
	w.Close(3001, "bye")
	w.ExpectClose(3001)
	w.ExpectEOF()
	if _, err := w.TryRead(0); !errors.Is(err, io.EOF) {
		t.Fatalf("after the end: %v", err)
	}
	select {
	case i := <-closed:
		if i.Status != 3001 || i.Reason != "bye" || !i.Remote {
			t.Fatalf("%+v", i)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnClose was not called")
	}
}

func TestAClientAnswersPingsUnlessToldNotToAndTheServerClosesAtTheSecondMissedPong(t *testing.T) {
	srv, clk := startEcho(t, nil)
	alive := srv.Dial("/rooms/1")
	for range 5 {
		clk.Advance(30 * time.Second)
		alive.ReadPing()
		// A message after the pong makes sure the server has read it before the clock moves.
		alive.SendText(`{"text":"alive"}`)
		alive.ReadText()
	}

	dead := srv.Dial("/rooms/2")
	dead.NoAutoPong()
	for range 2 {
		clk.Advance(30 * time.Second)
		dead.ReadPing()
	}
	clk.Advance(30 * time.Second)
	dead.ExpectClose(1008)
}

func TestAPingFromTheClientIsAnsweredWithAPongOfTheSamePayload(t *testing.T) {
	srv, _ := startEcho(t, nil)
	w := srv.Dial("/rooms/1")
	w.Ping("hello")
	if m, err := w.TryRead(0); err != nil || m.Kind != bitetest.Pong || m.Text() != "hello" {
		t.Fatalf("got a %s %q", m.Kind, m.Data)
	}
}

func TestARefusedHandshakeComesBackAsTheHTTPAnswerWithNoClient(t *testing.T) {
	srv, _ := startEcho(t, nil)
	w, resp := srv.TryDial("/rooms/abc")
	if w != nil || resp.Status != 400 {
		t.Fatalf("got a client %v and %d %s", w != nil, resp.Status, resp.Body)
	}
	w, resp = srv.TryDial("/nowhere")
	if w != nil || resp.Status != 404 {
		t.Fatalf("got a client %v and %d", w != nil, resp.Status)
	}
}

func TestBinaryMessagesAndTheLeaveOfAClientWithoutACloseAreSentAndSeen(t *testing.T) {
	closed := make(chan bites.CloseInfo, 1)
	srv, _ := startEcho(t, closed)
	w := srv.Dial("/rooms/1")
	w.SendBinary([]byte{1, 2, 3}) // a JSON route closes a binary message with 1003
	w.ExpectClose(1003)
	w.Leave()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("OnClose was not called")
	}
}

type camelMsg struct{ ItemName string }

func TestSendWritesTheRoutesOwnTypeUnderTheAppsNamingPolicy(t *testing.T) {
	for name, opts := range map[string][]func(*bites.Options){"SnakeCase": nil, "CamelCase": {func(o *bites.Options) { o.Naming = bites.CamelCase }}} {
		app := bites.New(optionsOf(append([]func(*bites.Options){func(o *bites.Options) { o.Clock = bitetest.NewClock() }}, opts...)...))

		app.Public().WebSocket("/echo", func(_ context.Context, _ struct{}, s *bites.Socket[camelMsg]) (bites.Inbox[camelMsg], error) {
			return bites.Inbox[camelMsg]{OnMessage: func(_ context.Context, m camelMsg) error { return s.Send(m) }}, nil
		})
		w := bitetest.New(t, app).Dial("/echo")
		w.Send(camelMsg{ItemName: "lamp"})
		if got := w.Read[camelMsg](); got.ItemName != "lamp" {
			t.Errorf("%s: echoed %+v", name, got)
		}
	}
}

func TestExpectNothingPassesForASocketTheTopicDidNotReachAndFailsNamingAMessageThatArrived(t *testing.T) {
	members := realtime.NewTopics[out]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[out]{})
	f := &fakeTB{TB: t}
	app := bites.New()

	app.Public().WebSocket("/rooms/{id}", func(_ context.Context, r in, s *bites.Socket[out]) (bites.Inbox[msg], error) {
		if r.ID == 1 {
			members.Subscribe("k", s)
		}
		return bites.Inbox[msg]{}, nil
	})
	srv := bitetest.New(f, app)
	member := srv.Dial("/rooms/1")
	outsider := srv.Dial("/rooms/2")
	for members.Len("k") != 1 {
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	members.Publish("k", out{Text: "private"})
	outsider.ExpectNothing()
	if f.failed {
		t.Fatalf("ExpectNothing failed for a socket that was sent nothing: %s", f.msg)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("ExpectNothing took %v: it waited a real interval", d)
	}
	f.run(func(testing.TB) { member.ExpectNothing() })
	if !f.failed || !strings.Contains(f.msg, `the server sent a text frame, want nothing: "{\"text\":\"private\"}"`) {
		t.Fatalf("ExpectNothing on a socket with an unread message: failed %v, %q", f.failed, f.msg)
	}
}

func TestExpectNothingNamesAClosePastTheDataBeforeIt(t *testing.T) {
	sockets := make(chan *bites.Socket[out], 1)
	f := &fakeTB{TB: t}
	app := bites.New()

	app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ in, s *bites.Socket[out]) (bites.Inbox[msg], error) {
		sockets <- s
		return bites.Inbox[msg]{}, nil
	})
	w := bitetest.New(f, app).Dial("/rooms/1")
	s := <-sockets
	s.Close(4000, "done")
	f.run(func(testing.TB) { w.ExpectNothing() })
	if !f.failed || !strings.Contains(f.msg, `the server sent a Close (4000 "done"), want nothing`) {
		t.Fatalf("ExpectNothing on a socket the server closed: failed %v, %q", f.failed, f.msg)
	}
}

func TestExpectNothingConsumesTheFramesItFailedOnSoTheNextReadStartsAfterThem(t *testing.T) {
	all := realtime.NewTopics[out]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[out]{})
	f := &fakeTB{TB: t}
	app := bites.New()

	app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ in, s *bites.Socket[out]) (bites.Inbox[msg], error) {
		all.Subscribe("k", s)
		return bites.Inbox[msg]{}, nil
	})
	w := bitetest.New(f, app).Dial("/rooms/1")
	for all.Len("k") != 1 {
		time.Sleep(time.Millisecond)
	}
	all.Publish("k", out{Text: "one"})
	f.run(func(testing.TB) { w.ExpectNothing() })
	if !f.failed {
		t.Fatal("ExpectNothing did not fail for a frame that arrived")
	}
	all.Publish("k", out{Text: "two"})
	if m := w.Read[out](); m.Text != "two" {
		t.Fatalf("the next read was %q, want two", m.Text)
	}
}

func TestExpectNothingPassesTooEarlyForAFrameAnAsyncBrokerHasNotDeliveredAndAReadOfTheExpectedFrameFixesIt(t *testing.T) {
	gate := make(chan struct{})
	bus := &gatedBroker{Broker: bitetest.NewBroker(), gate: gate}
	bus.Async()
	topic := realtime.NewTopics[out]("room.", bus, realtime.TopicsOptions[out]{})
	app := bites.New()

	app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ in, s *bites.Socket[out]) (bites.Inbox[msg], error) {
		topic.Subscribe("1", s)
		return bites.Inbox[msg]{}, nil
	})
	w := bitetest.New(t, app).Dial("/rooms/1")
	for topic.Len("1") != 1 {
		time.Sleep(time.Millisecond)
	}
	if err := topic.Publish("1", out{Text: "late"}); err != nil {
		t.Fatal(err)
	}
	w.ExpectNothing() // passes: the broker has not handed the frame to the Topic, so the server has queued nothing
	close(gate)
	if m := w.Read[out](); m.Text != "late" { // the fix: read the frame the test expects, and assert absence only after it
		t.Fatalf("read %q, want the frame ExpectNothing passed too early for", m.Text)
	}
	w.ExpectNothing()
}

// gatedBroker holds each delivery until gate is closed, so a test chooses when the broker's
// goroutine hands a payload over.
type gatedBroker struct {
	*bitetest.Broker
	gate chan struct{}
}

func (g *gatedBroker) Subscribe(name string, s realtime.Subscriber) func() {
	deliver := s.Deliver
	s.Deliver = func(p []byte) { <-g.gate; deliver(p) }
	return g.Broker.Subscribe(name, s)
}

type clientFrame struct {
	Join  bites.Opt[joinMsg]
	Leave bites.Opt[joinMsg]
}

func (clientFrame) Discriminator() string { return "type" }

type joinMsg struct{ RoomID int64 }
type joinedMsg struct{ RoomID int64 }
type leftMsg struct{ RoomID int64 }

type serverFrame struct {
	Joined bites.Opt[joinedMsg]
	Left   bites.Opt[leftMsg]
}

func (serverFrame) Discriminator() string { return "type" }

func TestAWebSocketMessageReadsIntoATaggedUnionWithTheAppsCodecWhateverVariantArrives(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})

	app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[serverFrame]) (bites.Inbox[clientFrame], error) {
		return bites.Inbox[clientFrame]{OnMessage: func(_ context.Context, f clientFrame) error {
			j, _ := f.Join.Get()
			var out serverFrame
			if j.RoomID == 0 {
				out.Left.Set(leftMsg{RoomID: 9})
			} else {
				out.Joined.Set(joinedMsg{RoomID: j.RoomID})
			}
			return s.Send(out)
		}}, nil
	})
	w := bitetest.New(t, app).Dial("/ws")
	w.Send(clientFrame{Join: bites.Some(joinMsg{RoomID: 7})})
	f := w.Read[serverFrame]()
	if j, ok := f.Joined.Get(); !ok || j.RoomID != 7 {
		t.Errorf("joined: %+v", f)
	}
	if _, ok := f.Left.Get(); ok {
		t.Errorf("the other variant is set: %+v", f)
	}
	w.SendText(`{"type":"join","room_id":0}`)
	g := w.Read[serverFrame]()
	if l, ok := g.Left.Get(); !ok || l.RoomID != 9 {
		t.Errorf("left: %+v", g)
	}
	w.SendText(`{"type":"join","room_id":3}`)
	m := w.Read[map[string]any]()
	if m["type"] != "joined" || m["room_id"] != float64(3) {
		t.Errorf("map: %v", m)
	}
}

func TestFrameFromTryReadDecodesTaggedUnionOptAndNullWithTheAppsCodec(t *testing.T) {
	type detail struct {
		Note   bites.Opt[string]
		Label  bites.Null[string]
		Author bites.Null[string]
	}
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})

	app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[serverFrame]) (bites.Inbox[clientFrame], error) {
		return bites.Inbox[clientFrame]{OnMessage: func(_ context.Context, f clientFrame) error {
			j, _ := f.Join.Get()
			return s.Send(serverFrame{Joined: bites.Some(joinedMsg{RoomID: j.RoomID})})
		}}, nil
	})
	app.Public().WebSocket("/detail", func(_ context.Context, _ struct{}, s *bites.Socket[detail]) (bites.Inbox[struct{}], error) {
		return bites.Inbox[struct{}]{OnMessage: func(_ context.Context, _ struct{}) error {
			return s.Send(detail{Note: bites.Some("hi"), Author: bites.NonNull("ada")})
		}}, nil
	})

	c := bitetest.New(t, app)
	w := c.Dial("/ws")
	w.Send(clientFrame{Join: bites.Some(joinMsg{RoomID: 42})})
	fr, err := w.TryRead(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if fr.Kind != bitetest.Text {
		t.Fatalf("kind = %v, want text", fr.Kind)
	}
	decoded := fr.JSON[serverFrame]()
	if j, ok := decoded.Joined.Get(); !ok || j.RoomID != 42 {
		t.Fatalf("Frame.JSON[serverFrame] = %+v, want joined room 42", decoded)
	}

	wd := c.Dial("/detail")
	wd.SendText(`{}`)
	fd, err := wd.TryRead(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got := fd.JSON[detail]()
	if n, ok := got.Note.Get(); !ok || n != "hi" || !got.Label.IsNull() {
		t.Fatalf("Frame.JSON[detail] = %+v, want Note=hi and Label=null", got)
	}
	if a, ok := got.Author.Get(); !ok || a != "ada" {
		t.Fatalf("Frame.JSON[detail].Author = %+v, want ada", got.Author)
	}

	// A Frame built by hand panics on JSON, as Response.JSON does.
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("hand-built Frame.JSON did not panic")
			}
		}()
		(bitetest.Frame{Kind: bitetest.Text, Data: []byte(`{}`)}).JSON[detail]()
	}()
}

func flood(t *testing.T, n int) *bitetest.WS {
	t.Helper()
	app := bites.New()
	app.Public().WebSocket("/flood", func(_ context.Context, _ struct{}, s *bites.Socket[int]) (bites.Inbox[msg], error) {
		return bites.Inbox[msg]{OnMessage: func(context.Context, msg) error {
			for i := range n {
				if err := s.Send(i); err != nil {
					return err
				}
			}
			return nil
		}}, nil
	})
	return bitetest.New(t, app).Dial("/flood")
}

func TestTheReaderOfAWebSocketTheClientLeftEndsWithFramesNotRead(t *testing.T) {
	const read = "bitetest.(*WS).read"
	before := readers(read)
	w := flood(t, 200)
	w.SendText(`{"text":"go"}`)
	w.ReadText()
	w.Leave()
	endsAt(t, read, before)
}

func TestAWebSocketClientReadsTheManyFramesItFellBehindOnInOrder(t *testing.T) {
	w := flood(t, 200)
	w.SendText(`{"text":"go"}`)
	for i := range 200 {
		if got := w.ReadText(); got != strconv.Itoa(i) {
			t.Fatalf("frame %d reads %q", i, got)
		}
	}
}
