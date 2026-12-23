package limit_test

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
)

// livedStore is a limit.Store with a Check, as redis/ratelimit has.
type livedStore struct{ name string }

func (*livedStore) ComponentName() string       { return "fake/buckets" }
func (*livedStore) Check(context.Context) error { return nil }
func (*livedStore) Take(context.Context, limit.Take) (limit.Decision, error) {
	return limit.Decision{Allowed: true}, nil
}
func (*livedStore) Reset(context.Context, string, string) error { return nil }

func TestARateUsedOnlyByAllowWarnsOnceWhenItsStoreWasNotGivenToManage(t *testing.T) {
	store := &livedStore{}
	rate := func(name string) *limit.Rate {
		return limit.NewRate(limit.RateOptions{Name: name, Limit: 5, Period: time.Minute, Store: store, OnStoreError: limit.FailClosed})
	}
	for _, tc := range []struct {
		name    string
		managed bool
		want    int
	}{{"not managed", false, 1}, {"managed", true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			l, reset := rate("login"), rate("reset")
			log := &logBuf{}
			app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(log, nil))})
			if tc.managed {
				app.Manage(store)
			}
			ran := make(chan struct{})
			app.Manage(bites.Service{Name: "probe", Start: func(ctx context.Context) error {
				defer close(ran)
				for _, err := range []error{l.Allow(ctx, "a"), l.Allow(ctx, "b"), reset.Reset(ctx, "a")} {
					if err != nil {
						return err
					}
				}
				return nil
			}})
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Skip(err)
			}
			ctx, stop := context.WithCancel(context.Background())
			served := make(chan error, 1)
			go func() { served <- app.Serve(ctx, ln) }()
			<-ran
			stop()
			<-served
			if got := strings.Count(log.String(), "never given to app.Manage"); got != 2*tc.want {
				t.Fatalf("want %d warnings, one for each Rate, got %d:\n%s", 2*tc.want, got, log)
			}
			if tc.want > 0 && !strings.Contains(log.String(), `taken_by="limit.NewRate \"login\": Store"`) {
				t.Errorf("the warning does not name the Rate:\n%s", log)
			}
		})
	}
}
