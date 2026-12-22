// Package topicorder checks the queueing of one key's messages against TopicOrder.tla (ADR 0096):
// it drives the real app over bitetest's in-memory connections, publishes three messages at once to
// a key of a LocalBroker with two Sockets and an event reader, and checks that what each of them
// was sent is a behaviour of the spec.
package topicorder

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/specs/spectest"
)

type (
	empty struct{}
	out   struct {
		Text string `json:"text"`
	}
)

func TestThreePublishersAtOnceQueueTheirMessagesInOneOrderOnEverySubscriber(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	rooms := realtime.NewTopics[out]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[out]{})
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Public().WebSocket("/ws", func(_ context.Context, _ empty, s *bites.Socket[out]) (bites.SendOnly, error) {
		return bites.SendOnly{}, rooms.Subscribe("1", s)
	})
	app.Public().Get("/events", func(context.Context, empty) (bites.Events[out], error) { return rooms.Events("1") })
	srv := bitetest.New(t, app)
	socks := map[string]*bitetest.WS{"s1": srv.Dial("/ws"), "s2": srv.Dial("/ws")}
	events := srv.Events("/events")
	for deadline := time.Now().Add(5 * time.Second); rooms.Len("1") < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the sockets did not subscribe in 5 s")
		}
	}

	got := map[string]any{"s1": []any{}, "s2": []any{}, "s3": []any{}}
	rec := &spectest.Recorder{}
	rec.Observe("", map[string]any{"got": got})
	names := []string{"p1", "p2", "p3"}
	var pubs sync.WaitGroup
	start := make(chan struct{})
	for _, p := range names {
		pubs.Go(func() {
			<-start
			if err := rooms.Publish("1", out{Text: p}); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	pubs.Wait()
	end := map[string]any{}
	for id, c := range socks {
		var seen []any
		for range names {
			seen = append(seen, c.Read[out]().Text)
		}
		end[id] = seen
	}
	var seen []any
	for range names {
		var v out
		if err := json.Unmarshal([]byte(events.Next().Data), &v); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, v.Text)
	}
	end["s3"] = seen
	rec.Observe("", map[string]any{"got": end})

	bin := spectest.Checker(t)
	cfg := f.ConfigNamed(t, "TopicOrder.cfg")
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	// Fifteen steps no observation shows: each publisher's lock, its three queues and its unlock.
	cmd := exec.Command(bin, "conform", "-hidden", "15", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if o, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, o, rec)
	}
	t.Logf("the recorded run is a behaviour of %s:\n%s", f.Name, rec)
}
