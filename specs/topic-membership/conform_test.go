// Package topicmembership checks a topic's joins, leaves and broker subscription against
// TopicMembership.tla (ADR 0096): it drives the real app, over bitetest's in-memory connections and
// its broker, through two runs, one in which the broker ends the subscription and a second socket
// joins while the first is still closing, and one in which it ends the subscription of a key that
// only a function of Listen holds, and checks that what the sockets, the function and the broker
// went through is a behaviour of the spec.
package topicmembership

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/specs/spectest"
)

type (
	in struct {
		ID int `path:"id"`
	}
	out struct {
		Text string `json:"text"`
	}
	msg struct{ Text string }
)

func TestASocketThatJoinsWhileTheFirstIsClosedForABrokerFailureSubscribesAgain(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	bus := bitetest.NewBroker()
	rooms := realtime.NewTopics[out]("room.", bus, realtime.TopicsOptions[out]{Log: slog.New(slog.DiscardHandler)})
	ended := make(chan string, 2)
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Public().WebSocket("/ws/{id}", func(_ context.Context, i in, s *bites.Socket[out]) (bites.Inbox[msg], error) {
		id := []string{"s1", "s2"}[i.ID]
		return bites.Inbox[msg]{OnClose: func(bites.CloseInfo) { ended <- id }}, rooms.Subscribe("1", s)
	})
	srv := bitetest.New(t, app)

	rec := &spectest.Recorder{}
	st := map[string]string{"s1": "open", "s2": "open"}
	// observe reads the subscription from the broker and the topic: with no subscription on the
	// broker, a key that still has sockets is one whose subscription failed.
	observe := func() {
		sub := "none"
		switch {
		case bus.Subscriptions("room.1") > 0:
			sub = "live"
		case rooms.Len("1") > 0:
			sub = "failed"
		}
		states := map[string]any{}
		for k, v := range st {
			states[k] = v
		}
		rec.Observe("", map[string]any{"st": states, "sub": sub, "heard": false})
	}
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("waiting for %s", what)
			}
		}
	}
	end := func() {
		t.Helper()
		select {
		case id := <-ended:
			st[id] = "ended"
			observe()
		case <-time.After(5 * time.Second):
			t.Fatal("no OnClose in 5 s")
		}
	}

	observe()
	first := srv.Dial("/ws/0")
	waitFor("the first socket", func() bool { return bus.Subscriptions("room.1") == 1 })
	observe()
	bus.FailSubscriptions(nil)
	observe()
	second := srv.Dial("/ws/1")
	waitFor("the second socket to subscribe", func() bool { return rooms.Len("1") == 2 && bus.Subscriptions("room.1") == 1 })
	observe()
	first.ExpectClose(1011)
	first.Close(1011, "") // the client's answer, which ends the socket
	end()
	second.Close(1000, "")
	end()
	waitFor("the key to be left", func() bool { return rooms.Keys() == 0 && bus.Subscriptions("room.1") == 0 })
	observe()

	conform(t, f, f.ConfigNamed(t, "TopicMembership.cfg"), rec)
}

func TestAKeyThatOnlyAFunctionHoldsSubscribesAgainAfterTheBrokerEndsItForAReasonItMayOutlive(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	bus := bitetest.NewBroker()
	gaps := make(chan struct{}, 1)
	rooms := realtime.NewTopics[out]("room.", bus, realtime.TopicsOptions[out]{Log: slog.New(slog.DiscardHandler),
		GapNotice: func(string) out { gaps <- struct{}{}; return out{} }})
	rec := &spectest.Recorder{}
	heard := false
	observe := func() {
		sub := "none"
		switch {
		case bus.Subscriptions("room.1") > 0:
			sub = "live"
		case heard:
			sub = "failed"
		}
		rec.Observe("", map[string]any{"st": map[string]any{"s1": "open", "s2": "open"}, "sub": sub, "heard": heard})
	}
	observe()
	stop, err := rooms.Listen("1", func(out) {})
	if err != nil {
		t.Fatal(err)
	}
	heard = true
	observe()
	bus.FailSubscriptions(errors.New("authorization revoked"))
	observe()
	select {
	case <-gaps: // told once the key is subscribed again
	case <-time.After(5 * time.Second):
		t.Fatal("the key was not subscribed again in 5 s")
	}
	observe()
	bus.FailSubscriptions(nil) // the broker is closed: no retry
	observe()
	stop()
	heard = false
	observe()
	if rooms.Keys() != 0 {
		t.Fatalf("%d keys held after the function stopped", rooms.Keys())
	}

	conform(t, f, f.ConfigNamed(t, "TopicMembership.cfg"), rec)
}

// conform checks the recorded run against cfg with its plants TRUE. Between two observations the
// model takes steps that no state shows (a call's two halves, the failure's two), so the checker
// is told how many.
func conform(t *testing.T, f spectest.Folder, cfg spectest.Config, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "8", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if outp, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, outp, rec)
	}
	t.Logf("the recorded run, %d observations, is a behaviour of %s under %s:\n%s", rec.Len(), f.Name, cfg.Base(), rec)
}
