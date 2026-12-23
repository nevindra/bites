package bitetest

import (
	"net"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/servehook"
)

// Listen serves app on a TCP port of 127.0.0.1 and returns its URL, such as
// "http://127.0.0.1:54321", with no trailing slash. It is for what a Client cannot be: a browser,
// a generated client, an http.Client with a cookie jar, a webhook sender, a WebSocket library
// (with "ws" for "http"). New is the default: its Client holds every answer to the app's API
// document and can move a fake Clock, and Listen does neither.
//
// As New does, it runs app.Check and fails t with every mistake, starts the Components and waits
// until they are ready, writes the log of an app with no Options.Logger into t.Log, fails t at its
// end for a framework mistake the app logged, and stops the app when the test ends. It stops at
// once, with no drain: keep-alive connections, event streams and WebSockets are closed. Each call
// has a port of its own, so parallel tests do not meet.
//
// The app must have no Options.Clock: a connection's deadlines are instants of the app's clock,
// which a socket reads on the machine's, so under a Clock of NewClock no request would be
// answered. Listen fails t for one. An app with Options.Hosts must list 127.0.0.1.
//
// An App that is already served, by New or Listen, is served beside the first: one app, one state
// and one log, and the end of the first one's test stops it. An App that has stopped is not
// served again: build one for each test.
func Listen(t testing.TB, app *bites.App) string {
	t.Helper()
	if servehook.Clock(app) != any(clock.Real()) {
		t.Fatalf("bitetest.Listen: the app has an Options.Clock, and a connection's deadlines are instants of that clock, which a real socket reads on the machine's: no request would be answered. Build the app without Options.Clock for Listen, or test with bitetest.New, which runs on the Clock")
	}
	ln, err := listenLoopback()
	if err != nil {
		t.Fatalf("bitetest.Listen: cannot listen on 127.0.0.1: %v", err)
	}
	serveTest(t, "bitetest.Listen", app, ln)
	waitReady(t, "bitetest.Listen", app)
	return "http://" + ln.Addr().String()
}

// listenLoopback listens on a free port of 127.0.0.1; a test of the failure replaces it.
var listenLoopback = func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }
