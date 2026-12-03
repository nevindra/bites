// The bites WebSocket server of the harness: GET /ws echoes each message as bytes (an Inbox of
// []byte, answered as a binary frame), GET /wsjson decodes each text message into a struct and
// sends the struct back as JSON, the typed path a bites application takes. Any origin is allowed
// (the client sends Origin: http://x).
package main

import (
	"context"
	"flag"
	"io"
	"log/slog"

	"github.com/nevindra/bites"

	"github.com/nevindra/bites/bench/common"
)

func main() {
	flag.Parse()
	common.StartStats()
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), AnyWebSocketOrigin: true})

	app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[[]byte]) (bites.Inbox[[]byte, []byte], error) {
		return bites.Inbox[[]byte, []byte]{OnMessage: func(_ context.Context, _ *bites.Socket[[]byte], m []byte) error { return s.Send(m) }}, nil
	})
	app.Public().WebSocket("/wsjson", func(_ context.Context, _ struct{}, s *bites.Socket[common.Said]) (bites.Inbox[common.Said, common.Said], error) {
		return bites.Inbox[common.Said, common.Said]{OnMessage: func(_ context.Context, _ *bites.Socket[common.Said], m common.Said) error { return s.Send(m) }}, nil
	})
	if err := app.ListenAndServe(context.Background(), *common.Addr); err != nil {
		panic(err)
	}
}
