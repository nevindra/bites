package realtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/realtimehook"
	"github.com/nevindra/bites/internal/ws"
	"github.com/nevindra/bites/session"
)

// SocketOwners holds the open Sockets of each owner, the User a socket belongs to, so that the
// application can close every Socket of one owner at once, on every instance, as when the User is
// signed out (ADR 0047). It is made by NewSocketOwners; the zero value is not usable and its
// methods return an error that says so. A handler records its Socket with Add when it opens, and
// Close ends them. A Socket leaves it when it ends, and an owner is forgotten with its last Socket,
// so it holds nothing for a closed socket. It must not be copied, and it is safe for concurrent
// use. It holds Sockets only: an event stream of Topics.Events has no owner and stays open after a
// Close. One per meaning of an owner: Users and tenants in one SocketOwners would mix their ids.
//
//	users := realtime.NewSocketOwners("signout", broker, realtime.SocketOwnersOptions{})
//	// in the handler:   users.Add(in.Me.ID, s)
//	// on sign-out:      n, err := users.Close(id, 4401, "signed out")
type SocketOwners struct {
	mu      sync.Mutex
	byOwner map[string]map[*engine.WS]struct{}
	ownerOf map[*engine.WS]string
	leaveFn func(*engine.WS)

	name   string
	broker Broker // nil for the zero value
	local  bool   // broker is a *LocalBroker: an order closes this process's sockets and goes nowhere
	onGap  func()
	log    *slog.Logger
	pc     *payloadCodec

	lmu    sync.Mutex // guards stop and failed: the SocketOwners listens while it has a socket
	stop   func()
	failed *atomic.Bool // set by the Fail of the subscription stop ends

	ownLog *slog.Logger // Options.Log as given, nil when it was not

	// used looks once, at the first Socket, for a broker app.Manage was not given (ADR 0079).
	used coreapi.FirstUse
}

// SocketOwners is a session.SocketCloser: given as SessionOptions.Sockets, Sessions.RevokeOwner closes
// the owner's sockets with it.
var _ session.SocketCloser = (*SocketOwners)(nil)

func init() {
	realtimehook.BrokerOf = func(s any) any {
		if x, ok := s.(*SocketOwners); ok && x != nil && !x.local {
			return x.broker
		}
		return nil
	}
}

// SocketOwnersOptions are the settings of a SocketOwners. The zero value is valid.
type SocketOwnersOptions struct {
	// OnGap replaces what happens when the broker reports that orders may have been lost (for
	// Postgres, the LISTEN connection dropped and came back). A missed sign-out cannot be told from
	// none, so the default fails closed: every Socket this SocketOwners holds on this instance is
	// closed with bites.CloseServiceRestart (1012), each after a random share of a window of 1 ms a
	// socket, at most the app's Options.WebSocketCloseSpread (3 s by default), so that the clients reconnect,
	// are authenticated again by the Provider and are Added again, and do not all arrive at once.
	// The default costs a reconnect of every Socket of the family for every gap, and a gap is every
	// reconnect of the broker's connection. Give OnGap to log instead, or to check each User in
	// your own database and call Close for those that were signed out: it replaces the default
	// entirely, so a missed sign-out is then yours to catch. It is called on the broker's
	// goroutine, must not block, and a panic in it is recovered and logged. Nil means the default.
	OnGap func()
	// Log receives what happens to an order in silence otherwise: one that did not decode or named
	// a status a server may not send, and a gap. Nil means slog.Default().
	Log *slog.Logger
}

// ownerOrder is what crosses the broker: close the sockets of Owner with Status and Reason.
type ownerOrder struct {
	Owner  string `json:"owner"`
	Status uint16 `json:"status"`
	Reason string `json:"reason"`
}

// NewSocketOwners returns a SocketOwners whose Close reaches every instance of the application
// through broker under name: an order {owner, status, reason} is published, and each instance
// closes its own Sockets of that owner. Every instance must use the same name. broker is
// NewLocalBroker() for an application of one process, where Close publishes nothing. It listens
// while it holds a Socket and stops when the last one leaves, as a Topics does, so one nobody is
// in costs the broker nothing and needs no Close. It panics with a *bites.RegistrationError,
// naming the line, when name is empty, broker is nil or does not accept the name (ADR 0007).
func NewSocketOwners(name string, broker Broker, o SocketOwnersOptions) *SocketOwners {
	label := "realtime.NewSocketOwners"
	if name != "" {
		label += fmt.Sprintf(" %q", name)
	}
	switch {
	case name == "":
		refuse(label, "the name is empty: give the name every instance uses for these orders, such as \"signout\"")
	case broker == nil:
		refuse(label, "the broker is nil: give the Broker the orders travel through, realtime.NewLocalBroker() for an application of one process")
	}
	if err := broker.Accepts(name); err != nil {
		refuse(label, "the broker does not carry this name: %v", err)
	}
	pc, err := payloadCodecOf(reflect.TypeFor[ownerOrder]())
	if err != nil {
		refuse(label, "%v", err)
	}
	x := &SocketOwners{name: name, broker: broker, onGap: o.OnGap, log: o.Log, ownLog: o.Log, pc: pc}
	_, x.local = broker.(*LocalBroker)
	if x.log == nil {
		x.log = slog.Default()
	}
	return x
}

// errZeroOwners is the error of every method of a SocketOwners that NewSocketOwners did not make.
var errZeroOwners = errors.New("realtime: this SocketOwners was not made by NewSocketOwners: make it with realtime.NewSocketOwners(name, broker, options), with realtime.NewLocalBroker() for an application of one process")

// deliver is what the broker hands every order to: close this instance's sockets of the owner.
func (x *SocketOwners) deliver(payload []byte) {
	var o ownerOrder
	if err := decodePayload(x.pc.dec, payload, unsafe.Pointer(&o)); err != nil {
		x.log.Warn("realtime: a sign-out order was dropped, it did not decode; every instance must use the same name for one SocketOwners only", "owners", x.name, "bytes", len(payload), "err", err)
		return
	}
	if _, err := x.closeLocal(o.Owner, o.Status, o.Reason); err != nil {
		x.log.Warn("realtime: a sign-out order was dropped, its close status or reason is not one a server may send", "owners", x.name, "owner", o.Owner, "err", err)
	}
}

// gap is the broker's word that orders may have been lost.
func (x *SocketOwners) gap() {
	if x.onGap == nil {
		x.closeAllSpread()
		return
	}
	defer func() {
		if r := recover(); r != nil {
			x.log.Error("realtime: SocketOwnersOptions.OnGap panicked", "owners", x.name, "panic", r)
		}
	}()
	x.onGap()
}

// sockets is every socket this SocketOwners holds, taken under its lock.
func (x *SocketOwners) sockets() []*engine.WS {
	x.mu.Lock()
	defer x.mu.Unlock()
	targets := make([]*engine.WS, 0, len(x.ownerOf))
	for w := range x.ownerOf {
		targets = append(targets, w)
	}
	return targets
}

// closeAllSpread closes every socket this SocketOwners holds with 1012, each after a random share
// of a window of 1 ms a socket (the app's go-away spread at most), as Shutdown spreads its 1001.
func (x *SocketOwners) closeAllSpread() {
	targets := x.sockets()
	if len(targets) == 0 {
		return
	}
	win := spreadClose(targets, bites.CloseServiceRestart, "service restart")
	x.log.Warn("realtime: the broker may have lost sign-out orders, so every socket of this SocketOwners is closed with 1012 to be authenticated again; set SocketOwnersOptions.OnGap to check your Users instead",
		"owners", x.name, "sockets", len(targets), "window", win)
}

// failSockets is the Fail of a SocketOwners' subscription: the orders can no longer arrive, which
// cannot be told from none, so every Socket it holds now is closed with 1011, the way a gap fails
// closed. failed is that subscription's mark, set before the sockets are listed, so a socket added
// and not listed finds it and subscribes anew.
func (x *SocketOwners) failSockets(failed *atomic.Bool, err error) {
	failed.Store(true)
	x.log.Error("realtime: the broker ended this SocketOwners' subscription for good, so every socket it holds is closed with 1011 and the next socket added subscribes again; check the broker's own log and its credentials", "owners", x.name, "err", err)
	if targets := x.sockets(); len(targets) > 0 {
		// Its own goroutine: Fail may run inside Subscribe, under lmu, which a leaving socket takes.
		go spreadClose(targets, bites.CloseInternalError, "the broker failed")
	}
}

// sync starts or ends the broker subscription to match whether a socket is held, under lmu so an
// Add and a leave that race end in the right state. joining is true for an Add, which replaces a
// subscription the broker ended for good. On a LocalBroker it subscribes to nothing.
func (x *SocketOwners) sync(joining bool) {
	if x.local {
		return
	}
	x.lmu.Lock()
	defer x.lmu.Unlock()
	x.mu.Lock()
	n := len(x.ownerOf)
	x.mu.Unlock()
	if x.stop != nil && (n == 0 || joining && x.failed.Load()) {
		x.stop()
		x.stop = nil
	}
	if n > 0 && x.stop == nil {
		failed := new(atomic.Bool)
		x.failed = failed
		x.stop = x.broker.Subscribe(x.name, Subscriber{Deliver: x.deliver, Gap: x.gap, Fail: func(err error) { x.failSockets(failed, err) }})
	}
}

func (x *SocketOwners) leave() func(*engine.WS) {
	if x.leaveFn == nil {
		x.leaveFn = func(w *engine.WS) {
			x.mu.Lock()
			if owner, ok := x.ownerOf[w]; ok {
				delete(x.ownerOf, w)
				if set := x.byOwner[owner]; set != nil {
					delete(set, w)
					if len(set) == 0 {
						delete(x.byOwner, owner)
					}
				}
			}
			x.mu.Unlock()
			x.sync(false)
		}
	}
	return x.leaveFn
}

// Add records s as a Socket of owner. Call it in the handler, with the owner taken from the
// authenticated Input (the Provider's User), never from a message. It returns an error for an
// empty owner, because a Socket under no owner could never be closed by owner and the handler
// must not go on as if it were (return the error and the upgrade is refused), for a Socket that
// already has a different owner (a Socket has one), and on a SocketOwners NewSocketOwners did not
// make. Adding it again under the same owner does nothing, and so does adding a Socket that has
// ended. The owner is a string the application chooses, and Close logs it, so it is not a secret.
func (x *SocketOwners) Add[Out any](owner string, s *bites.Socket[Out]) error {
	if x == nil || x.broker == nil {
		return errZeroOwners
	}
	if owner == "" {
		return errors.New("realtime: SocketOwners.Add was given an empty owner, so this socket could not be closed by owner: pass the id of the authenticated User, and return this error from the handler so the socket is not opened")
	}
	c := realtimehook.SocketOf(s)
	if c == nil {
		return bites.ErrSocketClosed
	}
	if !x.local { // a LocalBroker has nothing to run, check or close (ADR 0079)
		x.used.Check(s.Context(), x.broker, "realtime.NewSocketOwners: Broker")
	}
	x.mu.Lock()
	if had, ok := x.ownerOf[c.W]; ok {
		x.mu.Unlock()
		if had != owner {
			return errors.New("realtime: SocketOwners.Add was given a Socket that already has a different owner: a Socket has one owner, so add it once, with the id of the authenticated User")
		}
		return nil
	}
	if x.byOwner == nil {
		x.byOwner = map[string]map[*engine.WS]struct{}{}
		x.ownerOf = map[*engine.WS]string{}
	}
	set := x.byOwner[owner]
	if set == nil {
		set = map[*engine.WS]struct{}{}
		x.byOwner[owner] = set
	}
	set[c.W] = struct{}{}
	x.ownerOf[c.W] = owner
	fn := x.leave()
	x.mu.Unlock()
	x.sync(true)
	c.W.AtEnd(x, fn) // a socket that has ended leaves again at once
	return nil
}

// Close closes every open Socket of owner as Socket.Close does, with status and reason, on this
// instance at once, then publishes the order through the broker so every other instance closes its
// own, and returns how many it closed here; a Socket that was already closing is not counted, and
// an owner with none is (0, nil). The count is this instance's alone, since the others answer
// nobody. Each Socket's OnClose sees the status and reason given, with Remote false. A status a
// server may not send (see Socket.Close) or a reason over 123 bytes of UTF-8 closes nothing and
// returns the error. When it closed any, it logs one Info line with the owner, the count, the
// status and the reason. A Socket added after Close has copied the list is not closed: disable the
// User in the application first, so a handshake that begins later is refused. When the publish
// fails, Close returns the count and the error: the sockets of this instance are closed already,
// and the error says the other instances were not told, so the caller retries or reports it. On a
// LocalBroker nothing is published.
func (x *SocketOwners) Close(owner string, status uint16, reason string) (int, error) {
	if x == nil || x.broker == nil {
		return 0, errZeroOwners
	}
	n, err := x.closeLocal(owner, status, reason)
	if err != nil || x.local {
		return n, err
	}
	b, err := x.pc.enc.Append(nil, noescapeP(unsafe.Pointer(&ownerOrder{Owner: owner, Status: status, Reason: reason})))
	if err != nil {
		return n, fmt.Errorf("realtime: SocketOwners %q: the order does not encode: %w", x.name, err)
	}
	if err := x.broker.Publish(context.Background(), x.name, b); err != nil {
		var pe *PayloadError
		if errors.As(err, &pe) {
			return n, pe
		}
		return n, fmt.Errorf("realtime: SocketOwners %q: the sockets of this instance are closed but the order did not reach the other instances: publish through the broker: %w", x.name, downIfNotLive(x.broker, err))
	}
	return n, nil
}

// closeLocal is Close for this process: it validates and closes the sockets held here.
func (x *SocketOwners) closeLocal(owner string, status uint16, reason string) (int, error) {
	if !ws.ServerCloseCode(status) {
		return 0, ws.ErrCloseStatus
	}
	if len(reason) > 123 {
		return 0, ws.ErrControlTooLong
	}
	if !utf8.ValidString(reason) {
		return 0, errors.New("realtime: a close reason must be valid UTF-8")
	}
	x.mu.Lock()
	targets := make([]*engine.WS, 0, len(x.byOwner[owner]))
	for w := range x.byOwner[owner] {
		targets = append(targets, w)
	}
	x.mu.Unlock()
	n := 0
	for _, w := range targets {
		if w.Close(status, reason) == nil {
			n++
		}
	}
	if n > 0 {
		log := x.ownLog
		if log == nil {
			log = targets[0].Logger() // the app's, when the options name none
		}
		log.Info("realtime: closed the sockets of an owner", "owner", owner, "closed", n, "status", status, "reason", reason)
	}
	return n, nil
}

// Len is the number of open Sockets of owner on this instance, those closing included until they
// end.
func (x *SocketOwners) Len(owner string) int {
	if x == nil {
		return 0
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.byOwner[owner])
}
