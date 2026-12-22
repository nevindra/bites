package realtime_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

func TestAMessagePublishedThroughABrokerReachesTheOwnSocketsOnceAndOtherInstancesToo(t *testing.T) {
	bus := bitetest.NewBroker()
	a := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{})
	b := realtime.NewTopics[wsOut]("room.", bus.Peer(), realtime.TopicsOptions[wsOut]{})
	ca, cb := feedApp(t, a, "1"), feedApp(t, b, "1")
	if err := a.Publish("1", wsOut{Text: "one"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish("1", wsOut{Text: "two"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*wsc{ca, cb} {
		c.expectText(`{"text":"one"}`)
		c.expectText(`{"text":"two"}`) // the next frame is two: the own publish was not delivered twice
	}
}

func TestAKeyListensToTheBrokerWhileItHasASocketAndOnlyThen(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{})
	if bus.Subscriptions("room.2") != 0 {
		t.Fatal("a key with no socket listens")
	}
	c := feedApp(t, rooms, "2")
	if bus.Subscriptions("room.2") != 1 {
		t.Fatalf("a key with a socket has %d subscriptions, want 1", bus.Subscriptions("room.2"))
	}
	c.closeWith(1000, "")
	c.expectEOF()
	waitFor(t, "the last socket to leave and the key to stop listening", func() bool { return bus.Subscriptions("room.2") == 0 })
}

func TestABrokerThatFailsMakesPublishReturnItsErrorAndDeliversNothingLocally(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{})
	c := feedApp(t, rooms, "3")
	boom := errors.New("connection refused")
	bus.Fail(boom)
	err := rooms.Publish("3", wsOut{Text: "lost"})
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), `"room.3"`) {
		t.Fatalf("Publish returned %v, want an error wrapping the broker's and naming the topic", err)
	}
	bus.Fail(nil)
	rooms.Publish("3", wsOut{Text: "next"})
	c.expectText(`{"text":"next"}`) // the failed one was not delivered locally either
}

func TestAMessageOverMaxPayloadIsAnErrorNamingBothSizesAndIsNeverSent(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{MaxPayload: 64})
	c := feedApp(t, rooms, "4")
	err := rooms.Publish("4", wsOut{Text: strings.Repeat("x", 100)})
	var pe *realtime.PayloadError
	if !errors.As(err, &pe) || pe.Name != "room.4" || pe.Size != 111 || pe.Limit != 64 {
		t.Fatalf("Publish returned %#v, want a *PayloadError of room.4, 111 bytes, limit 64", err)
	}
	if !strings.Contains(err.Error(), `"room.4"`) || !strings.Contains(err.Error(), "111 bytes, over the limit of 64") {
		t.Fatalf("the message of the error does not say the name, the size and the limit: %v", err)
	}
	rooms.Publish("4", wsOut{Text: "ok"})
	c.expectText(`{"text":"ok"}`)
}

func TestAMessageOverTheBrokersOwnLimitIsTheBrokersPayloadErrorAndAFailureIsNot(t *testing.T) {
	bus := bitetest.NewBroker()
	bus.Limit(50)
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{})
	err := rooms.Publish("8", wsOut{Text: strings.Repeat("x", 100)})
	var pe *realtime.PayloadError
	if !errors.As(err, &pe) || pe.Name != "room.8" || pe.Limit != 50 || pe.Size != 111 {
		t.Fatalf("Publish returned %#v, want the broker's *PayloadError with limit 50", err)
	}
	bus.Limit(0)
	bus.Fail(errors.New("down"))
	if err := rooms.Publish("8", wsOut{Text: "x"}); err == nil || errors.As(err, &pe) {
		t.Fatalf("a broker that is down returned %v, which must not be a *PayloadError", err)
	}
}

func TestAPayloadFromTheBrokerThatDoesNotDecodeIsDroppedAndLoggedAndTheNextOneArrives(t *testing.T) {
	bus := bitetest.NewBroker()
	var logs bytes.Buffer
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: slog.New(slog.NewTextHandler(&logs, nil))})
	c := feedApp(t, rooms, "5")
	other := bus.Peer()
	other.Publish(context.Background(), "room.5", []byte(`not json`))
	other.Publish(context.Background(), "room.5", []byte(`{"text":"after"}`))
	c.expectText(`{"text":"after"}`)
	if !strings.Contains(logs.String(), "did not decode") || !strings.Contains(logs.String(), "room.5") {
		t.Fatalf("the drop was not logged with the topic: %s", logs.String())
	}
}

func TestAGapSendsTheGapNoticeToThisInstancesSocketsOnlyAndPublishLocalDoesTheSame(t *testing.T) {
	bus := bitetest.NewBroker()
	var gaps atomic.Int32
	a := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{GapNotice: func(key string) wsOut {
		gaps.Add(1)
		return wsOut{Text: "reload " + key}
	}})
	b := realtime.NewTopics[wsOut]("room.", bus.Peer(), realtime.TopicsOptions[wsOut]{Log: quiet()})
	ca, cb := feedApp(t, a, "6"), feedApp(t, b, "6")
	bus.Gap()
	ca.expectText(`{"text":"reload 6"}`)
	b.Publish("6", wsOut{Text: "next"})
	cb.expectText(`{"text":"next"}`) // b has no GapNotice: its socket was sent nothing
	ca.expectText(`{"text":"next"}`)
	if gaps.Load() != 1 {
		t.Fatalf("GapNotice ran %d times, want 1", gaps.Load())
	}
	a.PublishLocal("6", wsOut{Text: "here only"})
	ca.expectText(`{"text":"here only"}`)
	b.Publish("6", wsOut{Text: "last"})
	cb.expectText(`{"text":"last"}`) // b's socket never got the local one
}

func TestAPanicInGapNoticeIsRecoveredAndLoggedAndNothingIsSent(t *testing.T) {
	bus := bitetest.NewBroker()
	var logs logBuf
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{
		GapNotice: func(string) wsOut { panic("bad") }, Log: logTo(&logs)})
	c := feedApp(t, rooms, "7")
	bus.Gap()
	if !strings.Contains(logs.String(), "GapNotice panicked") {
		t.Fatalf("the panic was not logged: %s", logs.String())
	}
	rooms.Publish("7", wsOut{Text: "next"})
	c.expectText(`{"text":"next"}`)
}

func TestAFamilyWithNoGapNoticeLogsTheGapAtWarnNamingTheOption(t *testing.T) {
	bus := bitetest.NewBroker()
	var logs logBuf
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: logTo(&logs)})
	feedApp(t, rooms, "8")
	bus.Gap()
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "GapNotice") {
		t.Fatalf("a gap with no notice is not logged: %s", logs.String())
	}
}

func TestAPublishOnALocalBrokerReachesTheSocketsAtOnceWithNoEncoding(t *testing.T) {
	rooms := local[wsOut]()
	c := feedApp(t, rooms, "1")
	rooms.Publish("1", wsOut{Text: "here"})
	c.expectText(`{"text":"here"}`)
	rooms.PublishLocal("1", wsOut{Text: "local"})
	c.expectText(`{"text":"local"}`)
}

type evict struct{ Key string }

func TestAFunctionListeningToAKeyHearsWhatEveryInstancePublishesWithNoSocket(t *testing.T) {
	bus := bitetest.NewBroker()
	a := realtime.NewTopics[evict]("cache.", bus, realtime.TopicsOptions[evict]{})
	b := realtime.NewTopics[evict]("cache.", bus.Peer(), realtime.TopicsOptions[evict]{})
	var heardA, heardB []string
	stopA, _ := a.Listen("sessions", func(e evict) { heardA = append(heardA, e.Key) })
	stopB, _ := b.Listen("sessions", func(e evict) { heardB = append(heardB, e.Key) })
	defer stopB()
	if bus.Subscriptions("cache.sessions") != 2 {
		t.Fatalf("two families with a function each have %d subscriptions, want 2", bus.Subscriptions("cache.sessions"))
	}
	if err := a.Publish("sessions", evict{Key: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish("sessions", evict{Key: "s2"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(heardA, ",") != "s1,s2" || strings.Join(heardB, ",") != "s1,s2" {
		t.Fatalf("instance a heard %v and b heard %v, want s1,s2 each, the own publish once", heardA, heardB)
	}
	stopA()
	stopA() // a second stop does nothing
	b.Publish("sessions", evict{Key: "s3"})
	if len(heardA) != 2 || bus.Subscriptions("cache.sessions") != 1 {
		t.Fatalf("after stop, a heard %v and the bus has %d subscriptions", heardA, bus.Subscriptions("cache.sessions"))
	}
}

func TestAGapNoticeReachesTheFunctionsOfAKeyThatHasNoSocketSoACacheClearsItself(t *testing.T) {
	bus := bitetest.NewBroker()
	cache := map[string]bool{"s1": true, "s2": true}
	users := realtime.NewTopics[evict]("cache.", bus, realtime.TopicsOptions[evict]{GapNotice: func(string) evict { return evict{Key: "*"} }})
	stop, _ := users.Listen("users", func(e evict) {
		if e.Key == "*" {
			clear(cache)
			return
		}
		delete(cache, e.Key)
	})
	defer stop()
	users.Publish("users", evict{Key: "s1"})
	if cache["s1"] || !cache["s2"] {
		t.Fatalf("the evicted key is still cached, or the other is gone: %v", cache)
	}
	bus.Gap()
	if len(cache) != 0 {
		t.Fatalf("a gap did not clear the cache through the notice: %v", cache)
	}
}

func TestAFunctionListeningToALocalFamilyHearsPublishBesideItsSocketsAndAPanicIsLogged(t *testing.T) {
	rooms := local[wsOut]()
	c := feedApp(t, rooms, "1")
	var heard []string
	stop, _ := rooms.Listen("1", func(m wsOut) {
		if m.Text == "bad" {
			panic("listener broke")
		}
		heard = append(heard, m.Text)
	})
	defer stop()
	if rooms.Len("1") != 1 {
		t.Fatalf("Len counts the function: %d", rooms.Len("1"))
	}
	rooms.Publish("1", wsOut{Text: "bad"})
	rooms.Publish("1", wsOut{Text: "good"})
	c.expectText(`{"text":"bad"}`)
	c.expectText(`{"text":"good"}`)
	if strings.Join(heard, ",") != "good" {
		t.Fatalf("the function heard %v, want good after a panic on bad", heard)
	}
}

type presenceFrame struct {
	Kind  string
	Note  bites.Opt[string]
	Reply bites.Opt[bites.Null[int]]
	Gone  bites.Opt[int]
}

func TestAnOptAndANullCrossTheBrokerAsTheyReachASocketAndAnUnknownMemberIsReadPast(t *testing.T) {
	bus := bitetest.NewBroker()
	a := realtime.NewTopics[presenceFrame]("frames.", bus, realtime.TopicsOptions[presenceFrame]{})
	var heard []presenceFrame
	stop, _ := a.Listen("1", func(f presenceFrame) { heard = append(heard, f) })
	defer stop()
	if err := a.Publish("1", presenceFrame{Kind: "edit", Note: bites.Some("hi"), Reply: bites.Some(bites.Null[int]{})}); err != nil {
		t.Fatal(err)
	}
	if len(heard) != 1 {
		t.Fatalf("heard %d messages", len(heard))
	}
	f := heard[0]
	note, hasNote := f.Note.Get()
	reply, hasReply := f.Reply.Get()
	if f.Kind != "edit" || !hasNote || note != "hi" || !hasReply || !reply.IsNull() || f.Gone.IsSet() {
		t.Fatalf("the frame came back as %#v: an Opt or a Null was lost on the way", f)
	}
	// An instance of a later release that added a field: this one still reads the message.
	b := realtime.NewTopics[struct{ Kind, Added string }]("frames.", bus.Peer(), realtime.TopicsOptions[struct{ Kind, Added string }]{})
	if err := b.Publish("1", struct{ Kind, Added string }{"new", "x"}); err != nil {
		t.Fatal(err)
	}
	if len(heard) != 2 || heard[1].Kind != "new" {
		t.Fatalf("a message with a member this type has not was dropped: %#v", heard)
	}
}

type note struct {
	Ref  string
	Text string
}

func TestResolveTurnsTheReferenceEachInstanceIsDeliveredIntoTheMessageItsSocketsGet(t *testing.T) {
	bus := bitetest.NewBroker()
	stored := map[string]string{"n1": strings.Repeat("long ", 3000)} // what the database holds
	var logs logBuf
	a := realtime.NewTopics[note]("notes.", bus, realtime.TopicsOptions[note]{Log: logTo(&logs), Resolve: func(_ string, n note) (note, bool) {
		if n.Ref == "boom" {
			panic("the database is gone")
		}
		text, ok := stored[n.Ref]
		return note{Ref: n.Ref, Text: text}, ok
	}})
	var heard []note
	stop, _ := a.Listen("1", func(n note) { heard = append(heard, n) })
	defer stop()
	a.Publish("1", note{Ref: "n1"})
	a.Publish("1", note{Ref: "missing"})
	a.Publish("1", note{Ref: "boom"})
	a.PublishLocal("1", note{Ref: "local", Text: "as is"})
	if len(heard) != 2 || heard[0].Text != stored["n1"] || heard[1].Text != "as is" {
		t.Fatalf("heard %d messages: want the resolved n1, then the local one as published", len(heard))
	}
	if !strings.Contains(logs.String(), "TopicsOptions.Resolve panicked") || !strings.Contains(logs.String(), "topic=notes.1") {
		t.Fatalf("the panic in Resolve was not logged with the topic: %s", logs.String())
	}
}

func TestResolveRunsOnAPublishThroughALocalBrokerAndNotOnPublishLocal(t *testing.T) {
	rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{
		Resolve: func(key string, v wsOut) (wsOut, bool) { return wsOut{Text: key + ":" + v.Text}, v.Text != "drop" },
	})
	var heard []string
	stop, _ := rooms.Listen("1", func(v wsOut) { heard = append(heard, v.Text) })
	defer stop()
	rooms.Publish("1", wsOut{Text: "a"})
	rooms.Publish("1", wsOut{Text: "drop"})
	rooms.PublishLocal("1", wsOut{Text: "as is"})
	if strings.Join(heard, ",") != "1:a,as is" {
		t.Fatalf("heard %v, want 1:a then as is", heard)
	}
}

type framed struct {
	Kind  string `json:"kind"`
	Note  *note  `json:"note,omitempty"`
	Error string `json:"error,omitempty"`
}

func TestAPointerAndAnOmitemptyMemberOfASocketsTypeCrossTheBrokerAsTheyWereSent(t *testing.T) {
	rooms := realtime.NewTopics[framed]("framed.", bitetest.NewBroker(), realtime.TopicsOptions[framed]{})
	var heard []framed
	stop, _ := rooms.Listen("1", func(f framed) { heard = append(heard, f) })
	defer stop()
	rooms.Publish("1", framed{Kind: "message", Note: &note{Ref: "n1", Text: "hi"}})
	rooms.Publish("1", framed{Kind: "error", Error: "bad"})
	if len(heard) != 2 || heard[0].Note == nil || heard[0].Note.Text != "hi" || heard[0].Error != "" || heard[1].Note != nil || heard[1].Error != "bad" {
		t.Fatalf("the frames came back as %+v", heard)
	}
}

func TestTheBitetestBrokerKeepsTheContractOfEveryBroker(t *testing.T) {
	bitetest.TestBroker(t, bitetest.BrokerSuite{New: func(*testing.T) (realtime.Broker, realtime.Broker) {
		b := bitetest.NewBroker()
		return b, b.Peer()
	}})
}

func TestTheBitetestBrokerKeepsTheContractOfEveryBrokerWhenItDeliversAsync(t *testing.T) {
	bitetest.TestBroker(t, bitetest.BrokerSuite{New: func(*testing.T) (realtime.Broker, realtime.Broker) {
		b := bitetest.NewBroker()
		b.Async()
		return b, b.Peer()
	}})
}

func TestALocalBrokerDeliversAPublishedCopyToEachSubscriptionOfTheNameAndStopEndsIt(t *testing.T) {
	b := realtime.NewLocalBroker()
	if err := b.Accepts(""); err == nil {
		t.Fatal("a LocalBroker accepted an empty name")
	}
	var got []string
	stop := b.Subscribe("n", realtime.Subscriber{Deliver: func(p []byte) { got = append(got, string(p)) }})
	b.Subscribe("other", realtime.Subscriber{Deliver: func(p []byte) { got = append(got, "other:"+string(p)) }})
	p := []byte("one")
	b.Publish(context.Background(), "n", p)
	p[0] = 'X' // the publisher reuses its slice: what was delivered is a copy
	stop()
	stop()
	b.Publish(context.Background(), "n", []byte("two"))
	if strings.Join(got, ",") != "one" {
		t.Fatalf("delivered %v, want one alone", got)
	}
}

// relayWS serves a route whose Sockets subscribe to key of rooms, and returns a client of it.
func relayWS(t *testing.T, rooms *realtime.Topics[RelayFrame], key string) *bitetest.WS {
	t.Helper()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: quiet()})

	app.Public().WebSocket("/feed", func(_ context.Context, _ struct{}, s *bites.Socket[RelayFrame]) (bites.Inbox[RelayFrame], error) {
		return bites.Inbox[RelayFrame]{}, rooms.Subscribe(key, s)
	})
	w := bitetest.New(t, app).Dial("/feed")
	waitFor(t, "the socket to subscribe", func() bool { return rooms.Len(key) == 1 })
	return w
}

// RefOnly is the one variant of RelayFrame that only servers carry: the reference a family
// publishes when a message is too large for its broker.
type RefOnly struct{ ID string }

type Said struct{ Text, By string }

type RelayFrame struct {
	Said bites.Opt[Said]
	Ref  bites.Opt[RefOnly] `validate:"readonly"`
}

func (RelayFrame) Discriminator() string { return "type" }

func TestAFamilyWithAResolveDeliversTheResolvedValueWhenAServerOnlyReferenceWasPublished(t *testing.T) {
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[RelayFrame]("relay.", bus, realtime.TopicsOptions[RelayFrame]{Resolve: func(_ string, f RelayFrame) (RelayFrame, bool) {
		ref, ok := f.Ref.Get()
		if !ok {
			return f, true
		}
		var full RelayFrame
		full.Said.Set(Said{Text: "full " + ref.ID, By: "db"})
		return full, true
	}})
	var mu sync.Mutex
	var heard []RelayFrame
	stop, _ := rooms.Listen("1", func(f RelayFrame) { mu.Lock(); heard = append(heard, f); mu.Unlock() })
	defer stop()
	got := func() []RelayFrame { mu.Lock(); defer mu.Unlock(); return slices.Clone(heard) }
	w := relayWS(t, rooms, "1")
	var ref RelayFrame
	ref.Ref.Set(RefOnly{ID: "n1"})
	if err := rooms.Publish("1", ref); err != nil {
		t.Fatal(err)
	}
	if got := w.ReadText(); got != `{"type":"said","text":"full n1","by":"db"}` {
		t.Fatalf("the socket got %s", got)
	}
	waitFor(t, "Listen to hear the message", func() bool { return len(got()) == 1 })
	if s, ok := got()[0].Said.Get(); !ok || s.Text != "full n1" {
		t.Fatalf("Listen heard %+v: want the resolved value", got())
	}
}

func TestAFamilyWithoutAResolveDropsAServerOnlyVariantForItsSocketsWithAWarnAndListenStillGetsIt(t *testing.T) {
	bus := bitetest.NewBroker()
	var logs logBuf
	rooms := realtime.NewTopics[RelayFrame]("relay.", bus, realtime.TopicsOptions[RelayFrame]{Log: logTo(&logs)})
	var mu sync.Mutex
	var heard []RelayFrame
	stop, _ := rooms.Listen("2", func(f RelayFrame) { mu.Lock(); heard = append(heard, f); mu.Unlock() })
	defer stop()
	got := func() []RelayFrame { mu.Lock(); defer mu.Unlock(); return slices.Clone(heard) }
	w := relayWS(t, rooms, "2")
	var ref, ok RelayFrame
	ref.Ref.Set(RefOnly{ID: "n1"})
	ok.Said.Set(Said{Text: "next"})
	if err := rooms.Publish("2", ref); err != nil {
		t.Fatal(err)
	}
	if err := rooms.Publish("2", ok); err != nil {
		t.Fatal(err)
	}
	if got := w.ReadText(); got != `{"type":"said","text":"next","by":""}` {
		t.Fatalf("the first frame the socket got is %s: the reference must not reach it", got)
	}
	waitFor(t, "Listen to hear both messages", func() bool { return len(got()) == 2 })
	if r, has := got()[0].Ref.Get(); !has || r.ID != "n1" {
		t.Fatalf("Listen heard %+v: want the reference too", got())
	}
	for _, want := range []string{"level=WARN", "topic=relay.2", "variant=ref", "Resolve"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("the Warn lacks %q: %s", want, logs.String())
		}
	}
}

func TestABrokerThatEndsASubscriptionForGoodClosesTheKeysSocketsWith1011AndLogsItAndTheNextSocketSubscribesAgain(t *testing.T) {
	bus := bitetest.NewBroker()
	var log logBuf
	rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{Log: logTo(&log)})
	c := feedApp(t, rooms, "fail")
	bus.FailSubscriptions(errors.New("authorization revoked"))
	c.expectClose(bites.CloseInternalError)
	c.closeWith(1011, "")
	waitFor(t, "the key to leave the broker", func() bool { return bus.Subscriptions("room.fail") == 0 && rooms.Len("fail") == 0 })
	if got := log.String(); !strings.Contains(got, "level=ERROR") || !strings.Contains(got, "room.fail") || !strings.Contains(got, "authorization revoked") {
		t.Fatalf("the failure was not logged at Error with the topic and the cause: %q", got)
	}
	c2 := feedApp(t, rooms, "fail")
	if bus.Subscriptions("room.fail") != 1 {
		t.Fatalf("the next socket did not subscribe again: %d subscriptions", bus.Subscriptions("room.fail"))
	}
	if err := rooms.Publish("fail", wsOut{Text: "back"}); err != nil {
		t.Fatal(err)
	}
	c2.expectText(`{"text":"back"}`)
}

// readyBroker is a Broker with the BrokerReadiness capability whose Publish fails with err.
type readyBroker struct {
	*bitetest.Broker
	listening bool
	err       error
}

func (r readyBroker) Listening() bool                               { return r.listening }
func (r readyBroker) Publish(context.Context, string, []byte) error { return r.err }

func TestAPublishThatFailsOnABrokerThatIsNotListeningIsErrBrokerDownAndAnswers503(t *testing.T) {
	cause := errors.New("connection refused")
	rooms := realtime.NewTopics[wsOut]("down.", readyBroker{Broker: bitetest.NewBroker(), err: cause}, realtime.TopicsOptions[wsOut]{})
	err := rooms.Publish("1", wsOut{Text: "x"})
	if !errors.Is(err, realtime.ErrBrokerDown) || !errors.Is(err, cause) {
		t.Fatalf("a failed Publish on a broker that is not listening is %v, want ErrBrokerDown wrapping the cause", err)
	}
	var hs bites.HasStatus
	if !errors.As(err, &hs) {
		t.Fatal("ErrBrokerDown states no HTTP answer")
	}
	if se := hs.HTTPError(); se.Status != 503 || strings.Contains(se.Message, "refused") {
		t.Fatalf("the answer is %d %q, want a 503 that names no cause", se.Status, se.Message)
	}
}

func TestAPublishThatFailsOnABrokerThatIsListeningOrHasNoReadinessIsNotErrBrokerDown(t *testing.T) {
	cause := errors.New("rejected")
	listening := readyBroker{Broker: bitetest.NewBroker(), listening: true, err: cause}
	if err := realtime.NewTopics[wsOut]("up.", listening, realtime.TopicsOptions[wsOut]{}).Publish("1", wsOut{}); errors.Is(err, realtime.ErrBrokerDown) || !errors.Is(err, cause) {
		t.Fatalf("a listening broker: %v", err)
	}
	bus := bitetest.NewBroker()
	bus.Fail(cause)
	if err := realtime.NewTopics[wsOut]("plain.", bus, realtime.TopicsOptions[wsOut]{}).Publish("1", wsOut{}); errors.Is(err, realtime.ErrBrokerDown) || !errors.Is(err, cause) {
		t.Fatalf("a broker with no readiness: %v", err)
	}
	bus.Fail(nil)
	bus.Limit(1)
	var pe *realtime.PayloadError
	if err := realtime.NewTopics[wsOut]("big.", bus, realtime.TopicsOptions[wsOut]{}).Publish("1", wsOut{Text: "too long"}); !errors.As(err, &pe) || errors.Is(err, realtime.ErrBrokerDown) {
		t.Fatalf("a too large message is %v, want a *PayloadError that is not ErrBrokerDown", err)
	}
}

// componentBroker is a Broker that is a Component: it has Ready and no Listening, as a broker
// module does once it feeds /readyz through Manage.
type componentBroker struct {
	*bitetest.Broker
	ready bool
	err   error
}

func (c componentBroker) Ready() bool                                   { return c.ready }
func (c componentBroker) Publish(context.Context, string, []byte) error { return c.err }

func TestAPublishThatFailsOnABrokerThatIsNotReadyIsErrBrokerDownWhenItHasReadyAndNoListening(t *testing.T) {
	cause := errors.New("connection refused")
	down := componentBroker{Broker: bitetest.NewBroker(), err: cause}
	if err := realtime.NewTopics[wsOut]("down.", down, realtime.TopicsOptions[wsOut]{}).Publish("1", wsOut{}); !errors.Is(err, realtime.ErrBrokerDown) || !errors.Is(err, cause) {
		t.Fatalf("a failed Publish on a broker whose Ready is false is %v, want ErrBrokerDown wrapping the cause", err)
	}
	up := componentBroker{Broker: bitetest.NewBroker(), ready: true, err: cause}
	if err := realtime.NewTopics[wsOut]("up.", up, realtime.TopicsOptions[wsOut]{}).Publish("1", wsOut{}); errors.Is(err, realtime.ErrBrokerDown) || !errors.Is(err, cause) {
		t.Fatalf("a failed Publish on a broker whose Ready is true is %v, want the cause and not ErrBrokerDown", err)
	}
}

func TestALocalBrokerGivenToManageIsAComponentThatIsReadyAtOnce(t *testing.T) {
	app := bites.New()
	broker := realtime.NewLocalBroker()
	app.Manage(broker) // refused as a value with no facet if the LocalBroker had none
	if !broker.Ready() {
		t.Fatal("a LocalBroker has no connection to wait for, so it is ready from the start")
	}
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestALocalBrokerCallsDeliverOfOneSubscriptionOneAtATimeInTheOrderItAccepted(t *testing.T) {
	b := realtime.NewLocalBroker()
	var in, most, total atomic.Int32
	stop := b.Subscribe("n", realtime.Subscriber{Deliver: func([]byte) {
		if n := in.Add(1); n > most.Load() {
			most.Store(n)
		}
		time.Sleep(100 * time.Microsecond)
		total.Add(1)
		in.Add(-1)
	}})
	defer stop()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				b.Publish(context.Background(), "n", []byte("x"))
			}
		}()
	}
	wg.Wait()
	waitFor(t, "every payload", func() bool { return total.Load() == 160 })
	if most.Load() != 1 {
		t.Fatalf("Deliver ran %d at once", most.Load())
	}
}

func TestADeliverThatPublishesToItsOwnNameIsGivenThePayloadAfterItReturns(t *testing.T) {
	b := realtime.NewLocalBroker()
	var got []string
	inside := false
	b.Subscribe("n", realtime.Subscriber{Deliver: func(p []byte) {
		if inside {
			t.Error("Deliver was called while it was running")
		}
		inside = true
		got = append(got, string(p))
		if string(p) == "a" {
			b.Publish(context.Background(), "n", []byte("b"))
		}
		inside = false
	}})
	b.Publish(context.Background(), "n", []byte("a"))
	if strings.Join(got, "") != "ab" {
		t.Fatalf("delivered %q", got)
	}
}

func TestALocalBrokerStartsNoDeliveryOnceStopHasReturned(t *testing.T) {
	b := realtime.NewLocalBroker()
	entered, release := make(chan struct{}), make(chan struct{})
	var n atomic.Int32
	stop := b.Subscribe("n", realtime.Subscriber{Deliver: func([]byte) {
		if n.Add(1) == 1 {
			close(entered)
			<-release
		}
	}})
	done := make(chan struct{})
	go func() { b.Publish(context.Background(), "n", []byte("1")); close(done) }()
	<-entered
	second := make(chan struct{})
	go func() { b.Publish(context.Background(), "n", []byte("2")); close(second) }()
	time.Sleep(20 * time.Millisecond) // the second publish has chosen its subscriptions
	stop()
	close(release)
	<-done
	<-second
	if got := n.Load(); got != 1 {
		t.Fatalf("%d deliveries, want only the one that was running when stop was called", got)
	}
}

func TestALocalBrokerRefusesAPublishToAnEmptyName(t *testing.T) {
	if err := realtime.NewLocalBroker().Publish(context.Background(), "", nil); err == nil {
		t.Fatal("Publish to an empty name returned nil")
	}
}

func TestALocalBrokerDropsWhatIsPublishedPast1024WaitingAndCallsGapAfterWhatWasAlreadyWaiting(t *testing.T) {
	b := realtime.NewLocalBroker()
	var events []string
	entered, release := make(chan struct{}), make(chan struct{})
	b.Subscribe("n", realtime.Subscriber{
		Deliver: func(p []byte) {
			if len(events) == 0 {
				close(entered)
				<-release
			}
			events = append(events, string(p))
		},
		Gap: func() { events = append(events, "gap") },
	})
	publish := func(v string) {
		if err := b.Publish(context.Background(), "n", []byte(v)); err != nil {
			t.Error(err)
		}
	}
	done := make(chan struct{})
	go func() { publish("first"); close(done) }()
	<-entered
	for i := range 1100 {
		publish(strconv.Itoa(i))
	}
	close(release)
	<-done
	publish("after")
	want := []string{"first"}
	for i := range 1024 {
		want = append(want, strconv.Itoa(i))
	}
	want = append(want, "gap", "after")
	if !slices.Equal(events, want) {
		t.Fatalf("%d events, the last %v: want first, 0 to 1023, one gap, after", len(events), events[max(0, len(events)-5):])
	}
}

func TestALocalBrokerCallsGapBeforeWhatWasPublishedAfterTheLossAndAgainForALaterLoss(t *testing.T) {
	b := realtime.NewLocalBroker()
	var events []string
	publish := func(v string) { b.Publish(context.Background(), "n", []byte(v)) }
	full := func(prefix string) {
		for i := range 1025 { // one more than may wait
			publish(prefix + strconv.Itoa(i))
		}
	}
	b.Subscribe("n", realtime.Subscriber{
		Deliver: func(p []byte) {
			events = append(events, string(p))
			switch string(p) {
			case "a": // publishing from Deliver only queues, so this fills the queue
				full("x")
			case "x0": // one has left the queue: this one is published after the loss
				publish("late")
			case "late":
				full("y")
			}
		},
		Gap: func() { events = append(events, "gap") },
	})
	publish("a")
	var gaps []int
	for i, e := range events {
		if e == "gap" {
			gaps = append(gaps, i)
		}
	}
	if len(gaps) != 2 || events[gaps[0]-1] != "x1023" || events[gaps[0]+1] != "late" || events[len(events)-1] != "gap" {
		t.Fatalf("gaps at %v of %d events: want one after x1023 and before late, and one last", gaps, len(events))
	}
}

func TestALocalFamilyAnswersNilForAServerOnlyVariantAsEveryOtherBrokerDoesWithAWarnAndListenGetsIt(t *testing.T) {
	var logs logBuf
	rooms := realtime.NewTopics[RelayFrame]("relay.", realtime.NewLocalBroker(), realtime.TopicsOptions[RelayFrame]{Log: logTo(&logs)})
	var heard []RelayFrame
	stop, _ := rooms.Listen("2", func(f RelayFrame) { heard = append(heard, f) })
	defer stop()
	w := relayWS(t, rooms, "2")
	var ref, ok RelayFrame
	ref.Ref.Set(RefOnly{ID: "n1"})
	ok.Said.Set(Said{Text: "next"})
	if err := rooms.Publish("2", ref); err != nil {
		t.Fatalf("Publish: %v, want nil as on a remote broker", err)
	}
	if err := rooms.Publish("2", ok); err != nil {
		t.Fatal(err)
	}
	if got := w.ReadText(); got != `{"type":"said","text":"next","by":""}` {
		t.Fatalf("the first frame the socket got is %s: the reference must not reach it", got)
	}
	if _, held := heard[0].Ref.Get(); len(heard) != 2 || !held {
		t.Fatalf("Listen heard %+v: want the reference too", heard)
	}
	for _, want := range []string{"level=WARN", "topic=relay.2", "variant=ref", "Resolve"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("the Warn lacks %q: %s", want, logs.String())
		}
	}
	var so *bites.ServerOnlyError
	if err := rooms.PublishLocal("2", ref); !errors.As(err, &so) {
		t.Fatalf("PublishLocal: %v, want a *bites.ServerOnlyError", err)
	}
}

func TestAFamilyWhosePrefixBeginsOrIsBegunByAnotherOnTheSameBrokerIsRefused(t *testing.T) {
	refused := func(t *testing.T, b realtime.Broker, prefix string) (message string) {
		t.Helper()
		defer func() {
			if r := recover(); r != nil {
				message = r.(*bites.RegistrationError).Error()
			}
		}()
		realtime.NewTopics[wsOut](prefix, b, realtime.TopicsOptions[wsOut]{})
		return ""
	}
	b := realtime.NewLocalBroker()
	realtime.NewTopics[wsOut]("room.lobby.", b, realtime.TopicsOptions[wsOut]{})
	for _, prefix := range []string{"room.", "room.lobby.", "room.lobby.a.", "r"} {
		if m := refused(t, b, prefix); !strings.Contains(m, fmt.Sprintf("%q and the prefix %q", prefix, "room.lobby.")) {
			t.Errorf("prefix %q: %q, want a refusal naming both prefixes", prefix, m)
		}
	}
	for _, prefix := range []string{"room.hall.", "chat.", "lobby."} {
		if m := refused(t, b, prefix); m != "" {
			t.Errorf("prefix %q overlaps none and was refused: %s", prefix, m)
		}
	}
	if m := refused(t, realtime.NewLocalBroker(), "room."); m != "" {
		t.Errorf("another Broker value holds none of the first one's prefixes: %s", m)
	}
	// A family refused for another reason holds no prefix.
	func() {
		defer func() { recover() }()
		realtime.NewTopics[wsOut]("kept.", b, realtime.TopicsOptions[wsOut]{MaxKeys: -1})
	}()
	if m := refused(t, b, "kept."); m != "" {
		t.Errorf("the prefix of a refused family was held: %s", m)
	}
}

func TestLocalBrokerRingPreservesOrderAndPostPanicRespectsBacklogAndDeliversGapBeforeNext(t *testing.T) {
	t.Run("ring buffer wrap-around preserves strict FIFO order", func(t *testing.T) {
		b := realtime.NewLocalBroker()
		entered := make(chan struct{})
		release := make(chan struct{})
		var mu sync.Mutex
		var got []string
		var first atomic.Bool
		stop := b.Subscribe("ring", realtime.Subscriber{
			Deliver: func(p []byte) {
				if first.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
				mu.Lock()
				got = append(got, string(p))
				mu.Unlock()
			},
		})
		defer stop()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = b.Publish(context.Background(), "ring", []byte("0"))
		}()
		<-entered
		// Fill half the backlog while blocked, then drain and wrap around several times.
		for i := 1; i <= 500; i++ {
			_ = b.Publish(context.Background(), "ring", []byte(fmt.Sprintf("%d", i)))
		}
		close(release)
		<-done
		for i := 501; i <= 1500; i++ {
			_ = b.Publish(context.Background(), "ring", []byte(fmt.Sprintf("%d", i)))
		}
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 1501 {
			t.Fatalf("got %d messages, want 1501", len(got))
		}
		for i, s := range got {
			if want := fmt.Sprintf("%d", i); s != want {
				t.Fatalf("got[%d] = %q, want %q", i, s, want)
			}
		}
	})

	t.Run("post-panic calls pending Gap before delivering next message", func(t *testing.T) {
		b := realtime.NewLocalBroker()
		entered := make(chan struct{})
		release := make(chan struct{})
		var events []string
		var calls atomic.Int32
		stop := b.Subscribe("panicgap", realtime.Subscriber{
			Deliver: func(p []byte) {
				c := calls.Add(1)
				if c == 1 {
					close(entered)
					<-release
					events = append(events, "deliver:"+string(p))
					return
				}
				if c == 1025 {
					// Panic on the very last pre-drop queued message so ls.lost=true and ls.ahead=0
					// when the panic unwinds before Gap runs.
					panic("boom on last pre-drop")
				}
				events = append(events, "deliver:"+string(p))
			},
			Gap: func() {
				events = append(events, "gap")
			},
		})
		defer stop()
		panicked := make(chan any, 1)
		go func() {
			defer func() { panicked <- recover() }()
			_ = b.Publish(context.Background(), "panicgap", []byte("first"))
		}()
		<-entered
		// Queue 1024 items (fills localBacklog) + 1 dropped item (sets ls.lost=true, ls.ahead=1024).
		for i := range 1025 {
			_ = b.Publish(context.Background(), "panicgap", []byte(fmt.Sprintf("q%d", i)))
		}
		close(release)
		if r := <-panicked; r == nil {
			t.Fatal("expected Deliver panic")
		}
		// Now ls.lost == true and ls.ahead == 0; next Publish must invoke Gap BEFORE delivering "after".
		_ = b.Publish(context.Background(), "panicgap", []byte("after"))
		n := len(events)
		if n < 2 || events[n-2] != "gap" || events[n-1] != "deliver:after" {
			t.Fatalf("tail events = %v, want [gap deliver:after]", events[max(0, n-4):])
		}
	})
}

func TestATopicsRefusalNamesTheDirectoryAndFileOfTheCall(t *testing.T) {
	got := func() (msg string) {
		defer func() { msg = recover().(error).Error() }()
		realtime.NewTopics[wsOut]("", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
		return ""
	}()
	if !strings.Contains(got, "registered at realtime/broker_test.go:") {
		t.Errorf("%q, want it to name realtime/broker_test.go", got)
	}
}
