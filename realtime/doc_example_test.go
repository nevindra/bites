package realtime_test

import (
	"context"
	"fmt"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/realtime"
)

// DocLine is the message of the package documentation's example (named Line there).
type DocLine struct{ Text string }

// The routes of the package documentation, compiled here so that what `go doc` teaches is held by
// `go test`.
func Example() {
	rooms := realtime.NewTopics[DocLine]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[DocLine]{})

	join := func(ctx context.Context, in struct {
		Room string `path:"room"`
	}, s *bites.Socket[DocLine]) (bites.SendOnly, error) {
		return bites.SendOnly{}, rooms.Subscribe(in.Room, s) // s now receives what is published to the key
	}
	watch := func(ctx context.Context, in struct {
		Room string `path:"room"`
	}) (bites.Events[DocLine], error) {
		return rooms.Events(in.Room)
	}

	app := bites.New(bites.Options{})
	app.Public().WebSocket("/rooms/{room}", join)
	app.Public().Get("/rooms/{room}/events", watch)
	fmt.Println(app.Check())
	fmt.Println(rooms.Publish("42", DocLine{Text: "hello"})) // anywhere, reaching every instance of the Broker
	// Output:
	// <nil>
	// <nil>
}
