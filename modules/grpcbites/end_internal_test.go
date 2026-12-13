package grpcbites

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/nevindra/bites/observe"
)

// levelHandler enables the levels from min up and records what it was asked and what it handled.
type levelHandler struct {
	min     slog.Level
	handled *[]slog.Level
}

func (h levelHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.min }
func (h levelHandler) Handle(_ context.Context, r slog.Record) error {
	*h.handled = append(*h.handled, r.Level)
	return nil
}
func (h levelHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h levelHandler) WithGroup(string) slog.Handler      { return h }

func tracedCall(cause error) *call {
	return &call{
		method: "/echo.Echo/Say",
		begin:  time.Now(),
		peer:   netip.MustParseAddrPort("203.0.113.7:50051"),
		reqID:  "req-1",
		trace:  observe.Trace{ID: [16]byte{1}, Span: [8]byte{2}},
		traced: true,
		policy: "Authenticated",
		cause:  cause,
	}
}

func TestACallWhoseRecordTheLoggerDropsBuildsNoAttribute(t *testing.T) {
	var handled []slog.Level
	s := &Server{log: slog.New(levelHandler{min: slog.LevelWarn, handled: &handled})}
	c := tracedCall(nil)
	ctx := context.Background()
	allocs := testing.AllocsPerRun(100, func() { s.end(ctx, c, nil) })
	if allocs != 0 {
		t.Errorf("end with the Info record dropped allocates %v times, want 0", allocs)
	}
	if len(handled) != 0 {
		t.Errorf("a dropped Info record was handled: %v", handled)
	}
}

func TestAnInternalCallIsStillLoggedAtErrorWhenInfoIsOff(t *testing.T) {
	var handled []slog.Level
	s := &Server{log: slog.New(levelHandler{min: slog.LevelWarn, handled: &handled})}
	s.end(context.Background(), tracedCall(errors.New("boom")), errors.New("boom"))
	if len(handled) != 1 || handled[0] != slog.LevelError {
		t.Errorf("handled %v, want one record at Error", handled)
	}
}

func TestACallIsLoggedAtInfoWhenInfoIsOn(t *testing.T) {
	var handled []slog.Level
	s := &Server{log: slog.New(levelHandler{min: slog.LevelInfo, handled: &handled})}
	s.end(context.Background(), tracedCall(nil), nil)
	if len(handled) != 1 || handled[0] != slog.LevelInfo {
		t.Errorf("handled %v, want one record at Info", handled)
	}
}
