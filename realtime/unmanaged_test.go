package realtime_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/session"
)

// listening serves app on a loopback port for the length of the test and returns its address.
func listening(t *testing.T, app *bites.App) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Serve(ctx, ln) }()
	t.Cleanup(func() {
		stop()
		<-served
	})
	return ln.Addr().String()
}

// runningBroker is a Broker with a Run, as the brokers with a connection have.
type runningBroker struct{ *realtime.LocalBroker }

func (runningBroker) ComponentName() string { return "fake/broker" }
func (runningBroker) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// A LocalBroker has nothing to run, check or close, so no taker asks for it in Manage. A broker
// with a Run is asked for by the same three.
func TestALocalBrokerIsNotAskedForAndABrokerWithARunIs(t *testing.T) {
	for _, tc := range []struct {
		name string
		take func(app *bites.App, b realtime.Broker, used chan<- error)
		open func(t *testing.T, c net.Conn)
	}{
		{"a Topics", func(app *bites.App, b realtime.Broker, used chan<- error) {
			rooms := realtime.NewTopics[wsOut]("room.", b, realtime.TopicsOptions[wsOut]{})
			app.Public().WebSocket("/r", func(_ context.Context, _ struct{}, s *bites.Socket[wsOut]) (bites.SendOnly, error) {
				err := rooms.Subscribe("a", s)
				used <- err
				return bites.SendOnly{}, err
			})
		}, dialSocket},
		{"a SocketOwners", func(app *bites.App, b realtime.Broker, used chan<- error) {
			owners := realtime.NewSocketOwners("signout", b, realtime.SocketOwnersOptions{})
			app.Public().WebSocket("/r", func(_ context.Context, _ struct{}, s *bites.Socket[wsOut]) (bites.SendOnly, error) {
				err := owners.Add("u1", s)
				used <- err
				return bites.SendOnly{}, err
			})
		}, dialSocket},
		{"NewSessions with Sockets", func(app *bites.App, b realtime.Broker, used chan<- error) {
			session.NewSessions[member](app, session.SessionOptions{
				Keys:    []bites.Key{bites.Key(bytes.Repeat([]byte{1}, 32))},
				Store:   struct{ session.SessionStore }{}, // no method of a lifetime: only the broker is looked at
				Sockets: realtime.NewSocketOwners("signout", b, realtime.SocketOwnersOptions{}),
			})
		}, nil},
	} {
		t.Run(tc.name+" on a LocalBroker", func(t *testing.T) {
			log := &logBuf{}
			app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(log, nil))})
			used := make(chan error, 1)
			tc.take(app, realtime.NewLocalBroker(), used)
			if err := app.Check(); err != nil {
				t.Fatal(err)
			}
			if tc.open != nil {
				c, err := net.Dial("tcp", listening(t, app))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { c.Close() })
				tc.open(t, c)
				if err := <-used; err != nil {
					t.Fatal(err)
				}
			}
			if strings.Contains(log.String(), "never given to app.Manage") {
				t.Fatalf("want no warning:\n%s", log)
			}
		})
		t.Run(tc.name+" on a broker with a Run", func(t *testing.T) {
			log := &logBuf{}
			app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(log, nil))})
			used := make(chan error, 1)
			tc.take(app, runningBroker{realtime.NewLocalBroker()}, used)
			want := "it never runs, and nothing published by another instance arrives"
			if tc.open == nil { // refused by Check
				if err := app.Check(); err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("want the broker refused, got: %v", err)
				}
				return
			}
			c, err := net.Dial("tcp", listening(t, app))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { c.Close() })
			tc.open(t, c)
			if err := <-used; err != nil {
				t.Fatal(err)
			}
			if out := log.String(); strings.Count(out, "never given to app.Manage") != 1 || !strings.Contains(out, want) {
				t.Fatalf("want one warning:\n%s", out)
			}
		})
	}
}

type member struct{ ID string }

func (m member) SessionOwner() string { return m.ID }

// A Topics and a SocketOwners have no app until a route uses them, so a broker that app.Manage was
// not given is said at that first use, once.
func TestABrokerThatWasNotGivenToManageWarnsOnceAtTheFirstSocketOrReader(t *testing.T) {
	join := func(rooms *realtime.Topics[wsOut]) func(*bites.App) {
		return func(app *bites.App) {
			app.Public().WebSocket("/r", func(_ context.Context, _ struct{}, s *bites.Socket[wsOut]) (bites.SendOnly, error) {
				return bites.SendOnly{}, rooms.Subscribe("a", s)
			})
		}
	}
	for _, tc := range []struct {
		name    string
		managed bool
		route   func(broker realtime.Broker) func(*bites.App)
		open    func(t *testing.T, c net.Conn)
		takenBy string
	}{
		{"a Socket subscribes to a Topics", false, func(b realtime.Broker) func(*bites.App) {
			return join(realtime.NewTopics[wsOut]("room.", b, realtime.TopicsOptions[wsOut]{}))
		}, dialSocket, "realtime.NewTopics"},
		{"a Socket subscribes to a Topics whose broker is managed", true, func(b realtime.Broker) func(*bites.App) {
			return join(realtime.NewTopics[wsOut]("room.", b, realtime.TopicsOptions[wsOut]{}))
		}, dialSocket, ""},
		{"an event reader joins a Topics", false, func(b realtime.Broker) func(*bites.App) {
			rooms := realtime.NewTopics[wsOut]("room.", b, realtime.TopicsOptions[wsOut]{})
			return func(app *bites.App) {
				app.Public().Get("/r", func(context.Context, struct{}) (bites.Events[wsOut], error) { return rooms.Events("a") })
			}
		}, openEvents, "realtime.NewTopics"},
		{"a Socket is added to a SocketOwners", false, func(b realtime.Broker) func(*bites.App) {
			owners := realtime.NewSocketOwners("signout", b, realtime.SocketOwnersOptions{})
			return func(app *bites.App) {
				app.Public().WebSocket("/r", func(_ context.Context, _ struct{}, s *bites.Socket[wsOut]) (bites.SendOnly, error) {
					return bites.SendOnly{}, owners.Add("u1", s)
				})
			}
		}, dialSocket, "realtime.NewSocketOwners"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := runningBroker{realtime.NewLocalBroker()}
			log := &logBuf{}
			app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(log, nil))})
			if tc.managed {
				app.Manage(broker)
			}
			tc.route(broker)(app)
			addr := listening(t, app)
			for range 2 {
				c, err := net.Dial("tcp", addr)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { c.Close() })
				tc.open(t, c)
			}
			warned := func() int { return strings.Count(log.String(), "never given to app.Manage") }
			if tc.takenBy == "" {
				if warned() != 0 {
					t.Fatalf("want no warning:\n%s", log)
				}
				return
			}
			waitFor(t, "the warning", func() bool { return warned() > 0 })
			if warned() != 1 {
				t.Fatalf("want one warning:\n%s", log)
			}
			for _, w := range []string{"/readyz does not ask its Ready", "app.Manage(broker)", "component=fake/broker", tc.takenBy} {
				if !strings.Contains(log.String(), w) {
					t.Errorf("the warning does not say %q:\n%s", w, log)
				}
			}
		})
	}
}

func dialSocket(t *testing.T, c net.Conn) {
	handshake(t, c, "/r")
}

func openEvents(t *testing.T, c net.Conn) {
	fmt.Fprintf(c, "GET /r HTTP/1.1\r\nHost: x\r\n\r\n")
	br := bufio.NewReader(c)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("the stream ended before it opened: %v", err)
		}
		if strings.HasPrefix(line, ": open") {
			return
		}
	}
}
