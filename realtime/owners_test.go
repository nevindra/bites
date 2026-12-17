package realtime_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/realtime"
)

// localOwners is a SocketOwners of this process, the way an application of one instance makes one.
func localOwners() *realtime.SocketOwners {
	return realtime.NewSocketOwners("signout", realtime.NewLocalBroker(), realtime.SocketOwnersOptions{})
}

// ownedRoutes registers /rooms/{id} (Out wsOut) and /feed/{id} (Out feedOut) whose sockets are added to
// owners under the path id, and reports each OnClose.
type feedOut struct {
	N int `json:"n"`
}

func ownedRoutes(owners *realtime.SocketOwners, closed chan bites.CloseInfo) func(*bites.App) {
	return func(app *bites.App) {
		app.Public().WebSocket("/rooms/{id}", func(_ context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			if err := owners.Add(fmt.Sprint(in.ID), s); err != nil {
				return bites.Inbox[wsMsg]{}, err
			}
			return bites.Inbox[wsMsg]{OnMessage: func(context.Context, wsMsg) error { return nil }, OnClose: func(i bites.CloseInfo) { closed <- i }}, nil
		})
		app.Public().WebSocket("/feed/{id}", func(_ context.Context, in wsIn, s *bites.Socket[feedOut]) (bites.Inbox[wsMsg], error) {
			if err := owners.Add(fmt.Sprint(in.ID), s); err != nil {
				return bites.Inbox[wsMsg]{}, err
			}
			return bites.Inbox[wsMsg]{OnMessage: func(context.Context, wsMsg) error { return nil }, OnClose: func(i bites.CloseInfo) { closed <- i }}, nil
		})
	}
}

func TestClosingAnOwnerClosesEverySocketOfThatOwnerWhateverItsRouteAndNoOthersAndLogsIt(t *testing.T) {
	owners := localOwners()
	closed := make(chan bites.CloseInfo, 8)
	srv, _, logs := startWS(t, ownedRoutes(owners, closed))
	a1, a2, a3 := memWS(t, srv, "/rooms/1"), memWS(t, srv, "/feed/1"), memWS(t, srv, "/rooms/1")
	b := memWS(t, srv, "/rooms/2")
	if owners.Len("1") != 3 || owners.Len("2") != 1 {
		t.Fatalf("Len %d %d", owners.Len("1"), owners.Len("2"))
	}
	n, err := owners.Close("1", 4401, "signed out")
	if err != nil || n != 3 {
		t.Fatalf("Close returned %d, %v; want 3", n, err)
	}
	for _, w := range []*wsc{a1, a2, a3} {
		if got := w.expectClose(4401); got != "signed out" {
			t.Fatalf("reason %q", got)
		}
		w.closeWith(4401, "")
	}
	for range 3 {
		select {
		case i := <-closed:
			if i.Status != 4401 || i.Reason != "signed out" || i.Remote {
				t.Fatalf("OnClose saw %+v", i)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("an OnClose did not run")
		}
	}
	for _, want := range []string{"closed the sockets of an owner", "owner=1", "closed=3", "status=4401"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("the log lacks %q: %s", want, logs.String())
		}
	}
	b.text(`{"text":"still open"}`)
	if n, err := owners.Close("2", 1000, ""); err != nil || n != 1 {
		t.Fatalf("closing the other owner: %d, %v", n, err)
	}
}

func TestAnOwnerIsForgottenWhenItsLastSocketEndsWhetherByCloseByTheClientOrByAHandlerError(t *testing.T) {
	owners := localOwners()
	closed := make(chan bites.CloseInfo, 8)
	srv, _, _ := startWS(t, func(app *bites.App) {
		ownedRoutes(owners, closed)(app)
		app.Public().WebSocket("/refused/{id}", func(_ context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			owners.Add("9", s)
			return bites.Inbox[wsMsg]{}, bites.Forbidden("no")
		})
	})
	w := memWS(t, srv, "/rooms/1")
	if w2 := handshake(t, srv.Conn("203.0.113.9:4001"), "/refused/9"); w2.status != 403 {
		t.Fatalf("%d", w2.status)
	}
	if owners.Len("9") != 0 {
		t.Fatal("a socket whose handshake was refused stayed in the index")
	}
	w.closeWith(1000, "")
	w.expectClose(1000)
	<-closed
	waitFor(t, "the owner to be forgotten", func() bool { return owners.Len("1") == 0 })
	if n, err := owners.Close("1", 1000, ""); n != 0 || err != nil {
		t.Fatalf("closing a forgotten owner returned %d, %v", n, err)
	}
	w = memWS(t, srv, "/rooms/1")
	srv.Conn("203.0.113.9:4002").Close() // an unrelated connection ends
	w.c.Close()
	waitFor(t, "the owner to be forgotten after the client dropped", func() bool { return owners.Len("1") == 0 })
}

func TestAddingASocketUnderAnEmptyOwnerRefusesTheHandshakeAndNamesWhatToPass(t *testing.T) {
	owners2 := localOwners()
	srv2, _, _ := startWS(t, func(a *bites.App) {
		a.Public().WebSocket("/x", func(_ context.Context, _ struct{}, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			if err := owners2.Add("", s); err != nil {
				return bites.Inbox[wsMsg]{}, err
			}
			return bites.Inbox[wsMsg]{}, nil
		})
	})
	w := handshake(t, srv2.Conn("203.0.113.9:4000"), "/x")
	if w.status != 500 || owners2.Len("") != 0 {
		t.Fatalf("an empty owner answered %d, not a refusal", w.status)
	}
	if err := owners2.Add("", (*bites.Socket[wsOut])(nil)); err == nil || !strings.Contains(err.Error(), "empty owner") || !strings.Contains(err.Error(), "pass the id of the authenticated User") {
		t.Fatalf("err %v", err)
	}
}

func TestASocketHasOneOwnerAddingItAgainUnderTheSameOwnerIsFineAndUnderAnotherIsAnError(t *testing.T) {
	owners := localOwners()
	errs := make(chan [2]error, 1)
	srv, _, _ := startWS(t, func(a *bites.App) {
		a.Public().WebSocket("/x", func(_ context.Context, _ struct{}, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			e1 := owners.Add("ana", s)
			e2 := owners.Add("ana", s)
			e3 := owners.Add("budi", s)
			errs <- [2]error{errors.Join(e1, e2), e3}
			return bites.Inbox[wsMsg]{}, nil
		})
	})
	memWS(t, srv, "/x")
	e := <-errs
	if e[0] != nil || e[1] == nil || !strings.Contains(e[1].Error(), "already has a different owner") {
		t.Fatalf("%v", e)
	}
	if owners.Len("ana") != 1 || owners.Len("budi") != 0 {
		t.Fatalf("Len %d %d", owners.Len("ana"), owners.Len("budi"))
	}
}

func TestClosingAnOwnerWithAStatusAServerMayNotSendClosesNothingAndSaysSo(t *testing.T) {
	owners := localOwners()
	srv, _, _ := startWS(t, ownedRoutes(owners, make(chan bites.CloseInfo, 1)))
	w := memWS(t, srv, "/rooms/1")
	for _, c := range []struct {
		status uint16
		reason string
	}{{1005, ""}, {1006, ""}, {2000, ""}, {1000, strings.Repeat("x", 124)}, {1000, "\xff"}} {
		if n, err := owners.Close("1", c.status, c.reason); n != 0 || err == nil {
			t.Fatalf("Close(%d, %.5q) returned %d, %v", c.status, c.reason, n, err)
		}
	}
	w.text(`{"text":"open"}`)
	if owners.Len("1") != 1 {
		t.Fatal("the socket left")
	}
}

func TestASecondCloseOfTheSameOwnerCountsNoSocketThatIsAlreadyClosing(t *testing.T) {
	owners := localOwners()
	srv, _, _ := startWS(t, ownedRoutes(owners, make(chan bites.CloseInfo, 1)))
	memWS(t, srv, "/rooms/1")
	if n, _ := owners.Close("1", 4401, "x"); n != 1 {
		t.Fatalf("first %d", n)
	}
	if n, _ := owners.Close("1", 4401, "x"); n != 0 {
		t.Fatalf("a socket already closing was counted again: %d", n)
	}
}

func TestOnCloseOfAClosedOwnersSocketMayUseTheOwnersWithoutADeadlockAndConcurrentUseIsSafe(t *testing.T) {
	owners := localOwners()
	lens := make(chan int, 64)
	srv, _, _ := startWS(t, func(a *bites.App) {
		a.Public().WebSocket("/rooms/{id}", func(_ context.Context, in wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			if err := owners.Add("u", s); err != nil {
				return bites.Inbox[wsMsg]{}, err
			}
			return bites.Inbox[wsMsg]{OnMessage: func(context.Context, wsMsg) error { return nil }, OnClose: func(bites.CloseInfo) { lens <- owners.Len("u") }}, nil
		})
	})
	var conns []*wsc
	for range 8 {
		conns = append(conns, memWS(t, srv, "/rooms/1"))
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 20 {
			owners.Close("u", 4401, "x")
			owners.Len("u")
		}
	}()
	extra := memWS(t, srv, "/rooms/1")
	<-done
	owners.Close("u", 4401, "x")
	for _, w := range append(conns, extra) {
		w.expectClose(4401)
		w.closeWith(4401, "")
	}
	for range 9 {
		select {
		case <-lens:
		case <-time.After(5 * time.Second):
			t.Fatal("an OnClose blocked")
		}
	}
	waitFor(t, "the owner to be forgotten", func() bool { return owners.Len("u") == 0 })
}

// twoInstances makes two apps with their own SocketOwners over one bus, each with one open socket
// of owner "1" and one of owner "2" on the route /rooms/{id}.
func twoInstances(t *testing.T, bus *bitetest.Broker, oa, ob realtime.SocketOwnersOptions) (a, b *realtime.SocketOwners, sa, sb *bitetest.Client) {
	t.Helper()
	a = realtime.NewSocketOwners("signout", bus, oa)
	b = realtime.NewSocketOwners("signout", bus.Peer(), ob)
	closed := make(chan bites.CloseInfo, 16)
	sa, _, _ = startWS(t, ownedRoutes(a, closed))
	sb, _, _ = startWS(t, ownedRoutes(b, closed))
	return a, b, sa, sb
}

func TestSignOutOnOneInstanceClosesTheOwnersSocketsOnTheOtherAndTheCountIsThisInstances(t *testing.T) {
	bus := bitetest.NewBroker()
	a, b, sa, sb := twoInstances(t, bus, realtime.SocketOwnersOptions{}, realtime.SocketOwnersOptions{})
	a1, a2 := memWS(t, sa, "/rooms/1"), memWS(t, sa, "/rooms/2")
	b1, b1b, b2 := memWS(t, sb, "/rooms/1"), memWS(t, sb, "/rooms/1"), memWS(t, sb, "/rooms/2")
	n, err := a.Close("1", 4401, "signed out")
	if err != nil || n != 1 {
		t.Fatalf("Close returned %d, %v; want this instance's 1, not the 3 of both", n, err)
	}
	for _, w := range []*wsc{a1, b1, b1b} {
		if got := w.expectClose(4401); got != "signed out" {
			t.Fatalf("reason %q", got)
		}
	}
	if a.Len("2") != 1 || b.Len("2") != 1 {
		t.Fatal("a socket of another owner was closed")
	}
	a2.text(`{"text":"still open"}`)
	b2.text(`{"text":"still open"}`)
}

func TestASocketOwnersListensWhileItHoldsASocketAndOnlyThen(t *testing.T) {
	bus := bitetest.NewBroker()
	o := realtime.NewSocketOwners("signout", bus, realtime.SocketOwnersOptions{})
	srv, _, _ := startWS(t, ownedRoutes(o, make(chan bites.CloseInfo, 4)))
	if bus.Subscriptions("signout") != 0 {
		t.Fatal("a SocketOwners with no socket listens")
	}
	w := memWS(t, srv, "/rooms/1")
	if bus.Subscriptions("signout") != 1 {
		t.Fatalf("%d subscriptions, want 1", bus.Subscriptions("signout"))
	}
	w.closeWith(1000, "")
	w.expectClose(1000)
	waitFor(t, "the last socket to leave and the listener to stop", func() bool { return bus.Subscriptions("signout") == 0 })
}

func TestAFailedPublishOfASignOutStillClosesThisInstancesSocketsAndReturnsTheCountAndTheError(t *testing.T) {
	bus := bitetest.NewBroker()
	a, _, sa, _ := twoInstances(t, bus, realtime.SocketOwnersOptions{}, realtime.SocketOwnersOptions{})
	w := memWS(t, sa, "/rooms/1")
	boom := errors.New("connection refused")
	bus.Fail(boom)
	n, err := a.Close("1", 4401, "signed out")
	if n != 1 || !errors.Is(err, boom) || !strings.Contains(err.Error(), `SocketOwners "signout"`) || !strings.Contains(err.Error(), "other instances") {
		t.Fatalf("Close returned %d, %v; want 1 and an error wrapping the broker's, saying the others were not told", n, err)
	}
	w.expectClose(4401)
}

func TestASignOutWithAStatusAServerMayNotSendIsRefusedWithoutPublishing(t *testing.T) {
	bus := bitetest.NewBroker()
	a, _, _, sb := twoInstances(t, bus, realtime.SocketOwnersOptions{}, realtime.SocketOwnersOptions{})
	w := memWS(t, sb, "/rooms/1")
	if n, err := a.Close("1", 1005, ""); n != 0 || err == nil {
		t.Fatalf("Close returned %d, %v; want an error", n, err)
	}
	w.text(`{"text":"still open"}`)
}

func TestAGapClosesEverySocketOfASocketOwnersWith1012ByDefault(t *testing.T) {
	bus := bitetest.NewBroker()
	oa := realtime.NewSocketOwners("signout", bus, realtime.SocketOwnersOptions{})
	ob := realtime.NewSocketOwners("signout", bus.Peer(), realtime.SocketOwnersOptions{})
	closed := make(chan bites.CloseInfo, 16)
	sa, clkA, _ := startWS(t, ownedRoutes(oa, closed))
	sb, clkB, _ := startWS(t, ownedRoutes(ob, closed))
	a1, a2 := memWS(t, sa, "/rooms/1"), memWS(t, sa, "/rooms/2")
	b1 := memWS(t, sb, "/rooms/1")
	bus.Gap()
	// spreadClose schedules timers on each app's clock; advance clkA past the 2 ms spread window.
	clkA.Advance(10 * time.Millisecond)
	clkB.Advance(10 * time.Millisecond)
	for _, w := range []*wsc{a1, a2, b1} {
		w.expectClose(bites.CloseServiceRestart)
	}
}

func TestSpreadCloseCancelsItsTimerWhenASocketClosesEarly(t *testing.T) {
	bus := bitetest.NewBroker()
	oa := realtime.NewSocketOwners("signout", bus, realtime.SocketOwnersOptions{})
	closed := make(chan bites.CloseInfo, 8)
	sa, clk, _ := startWS(t, ownedRoutes(oa, closed))
	// Open 20 sockets so the spread window is 20 ms (> 0).
	socks := make([]*wsc, 20)
	for i := range socks {
		socks[i] = memWS(t, sa, fmt.Sprintf("/rooms/%d", i))
	}
	bus.Gap()
	// Close every socket from the client side before advancing clk: each spreadClose CloseAt timer
	// must be stopped automatically when the socket ends instead of pinning the closed *engine.WS.
	for _, w := range socks {
		w.closeWith(1000, "client left")
	}
	for range socks {
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("socket did not close")
		}
	}
	// Advancing the clock after all sockets ended must not panic or hang.
	clk.Advance(5 * time.Second)
}

func TestOnGapReplacesTheDefaultCloseOfEverySocket(t *testing.T) {
	bus := bitetest.NewBroker()
	var gaps atomic.Int32
	_, _, sa, _ := twoInstances(t, bus, realtime.SocketOwnersOptions{OnGap: func() { gaps.Add(1) }}, realtime.SocketOwnersOptions{})
	w := memWS(t, sa, "/rooms/1")
	bus.Gap()
	if gaps.Load() != 1 {
		t.Fatalf("OnGap ran %d times, want 1", gaps.Load())
	}
	w.text(`{"text":"still open"}`)
}

func TestAPanicInASocketOwnersOnGapIsRecoveredAndLogged(t *testing.T) {
	bus := bitetest.NewBroker()
	var logs logBuf
	o := realtime.NewSocketOwners("signout", bus, realtime.SocketOwnersOptions{OnGap: func() { panic("boom") }, Log: logTo(&logs)})
	srv, _, _ := startWS(t, ownedRoutes(o, make(chan bites.CloseInfo, 4)))
	w := memWS(t, srv, "/rooms/1")
	bus.Gap()
	if !strings.Contains(logs.String(), "SocketOwnersOptions.OnGap panicked") {
		t.Fatalf("the panic was not logged: %s", logs.String())
	}
	w.text(`{"text":"still open"}`)
}

func TestASocketOwnersOnALocalBrokerClosesOnItsOwnAndListensToNothing(t *testing.T) {
	b := realtime.NewLocalBroker()
	o := realtime.NewSocketOwners("signout", b, realtime.SocketOwnersOptions{})
	var heard atomic.Int32
	b.Subscribe("signout", realtime.Subscriber{Deliver: func([]byte) { heard.Add(1) }})
	srv, _, _ := startWS(t, ownedRoutes(o, make(chan bites.CloseInfo, 4)))
	w := memWS(t, srv, "/rooms/1")
	if n, err := o.Close("1", 4401, "signed out"); n != 1 || err != nil {
		t.Fatalf("Close returned %d, %v", n, err)
	}
	w.expectClose(4401)
	if heard.Load() != 0 {
		t.Fatal("a SocketOwners on a LocalBroker published its order")
	}
}

func TestAZeroSocketOwnersReturnsAnErrorThatSaysToMakeItWithNewSocketOwners(t *testing.T) {
	var zero realtime.SocketOwners
	_, closeErr := zero.Close("1", 4401, "x")
	for i, err := range []error{zero.Add("1", (*bites.Socket[wsOut])(nil)), closeErr} {
		if err == nil || !strings.Contains(err.Error(), "make it with realtime.NewSocketOwners") {
			t.Errorf("call %d on a zero SocketOwners: %v, want an error naming NewSocketOwners", i, err)
		}
	}
	if zero.Len("1") != 0 {
		t.Fatal("a zero SocketOwners counts a socket")
	}
}

func TestAnIdleSocketOwnersHoldsNoBrokerSubscription(t *testing.T) {
	t.Logf("sizeof SocketOwners %d bytes", unsafe.Sizeof(realtime.SocketOwners{}))
	bus := bitetest.NewBroker()
	_ = realtime.NewSocketOwners("signout", bus, realtime.SocketOwnersOptions{})
	if bus.Subscriptions("signout") != 0 {
		t.Fatal("a SocketOwners with no socket holds a subscription")
	}
}

func TestASocketAddedAfterABrokerEndedASocketOwnersSubscriptionForGoodIsClosedByAnOrderFromAPeer(t *testing.T) {
	bus := bitetest.NewBroker()
	here := realtime.NewSocketOwners("signout", bus, realtime.SocketOwnersOptions{Log: quiet()})
	peer := realtime.NewSocketOwners("signout", bus.Peer(), realtime.SocketOwnersOptions{Log: quiet()})
	closed := make(chan bites.CloseInfo, 8)
	srv, _, _ := startWS(t, ownedRoutes(here, closed))
	first := memWS(t, srv, "/rooms/1")
	waitFor(t, "the first socket", func() bool { return here.Len("1") == 1 && bus.Subscriptions("signout") == 1 })
	bus.FailSubscriptions(nil)
	second := memWS(t, srv, "/rooms/1") // added while the first is still closing
	waitFor(t, "the orders to be listened to again", func() bool { return bus.Subscriptions("signout") == 1 })
	first.expectClose(1011)
	if _, err := peer.Close("1", 4401, "signed out"); err != nil {
		t.Fatal(err)
	}
	second.expectClose(4401)
}

func TestACloseOfAnOwnerThatCannotReachABrokerThatIsNotListeningIsErrBrokerDown(t *testing.T) {
	cause := errors.New("connection refused")
	owners := realtime.NewSocketOwners("signout", readyBroker{Broker: bitetest.NewBroker(), err: cause}, realtime.SocketOwnersOptions{})
	if _, err := owners.Close("1", 4401, "signed out"); !errors.Is(err, realtime.ErrBrokerDown) || !errors.Is(err, cause) {
		t.Fatalf("Close on a broker that is not listening is %v, want ErrBrokerDown wrapping the cause", err)
	}
}

func TestTheLineThatClosedTheSocketsOfAnOwnerGoesToTheOptionsLog(t *testing.T) {
	var logs logBuf
	owners := realtime.NewSocketOwners("signout", realtime.NewLocalBroker(), realtime.SocketOwnersOptions{Log: logTo(&logs)})
	srv, _, app := startWS(t, ownedRoutes(owners, make(chan bites.CloseInfo, 1)))
	memWS(t, srv, "/rooms/1")
	if n, err := owners.Close("1", 4401, "signed out"); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if !strings.Contains(logs.String(), "closed the sockets of an owner") || strings.Contains(app.String(), "closed the sockets of an owner") {
		t.Fatalf("the options' log has %q, the app's %q", logs.String(), app.String())
	}
}
