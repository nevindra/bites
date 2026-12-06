package bites_test

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The refusal table of ADR 0007: one row per mistake, each asserting the whole message, route and
// file:line included. The rows sit in one file per area, refusal_<area>_test.go, so agents that
// work on different areas edit different files; this file is the harness they share: here,
// hereFirst, at, atBoth and atFirst, which mark the line a row's message names, the runner, and
// the fixtures that more than one file uses. A row's registration and the call to here() sit on
// one line, so the line the message names is the line the row is on.

var hereLine, firstLine, thirdLine int

// hereFirst is here for the earlier of two places a row's message names.
func hereFirst() { firstLine = callLine() }

// here records the line of the statement it marks: its own line when it shares one with the
// statement (here(); a.Get(...)), and the next line when gofmt has put it on a line of its own,
// so the rows stay right whichever way the file is formatted.
func here() { hereLine = callLine() }

// callLine is the line of the statement marked by the here or hereFirst that called it.
func callLine() int {
	_, file, line, _ := runtime.Caller(2)
	src, err := os.ReadFile(file)
	if err != nil {
		return line
	}
	lines := strings.Split(string(src), "\n")
	if line-1 < len(lines) {
		if t := strings.TrimSpace(lines[line-1]); t == "here()" || t == "hereFirst()" {
			return line + 1
		}
	}
	return line
}

// at is here() for a row gofmt keeps on several lines: it records the line it is called from,
// which is the line of the constructor call that takes it as an argument.
func at[T any](v T) T {
	_, _, hereLine, _ = runtime.Caller(1)
	return v
}

// atBoth is at for a row whose message names two places that are the same line.
func atBoth[T any](v T) T {
	_, _, hereLine, _ = runtime.Caller(1)
	firstLine = hereLine
	return v
}

// atFirst is at for the earlier of two registrations a row compares.
func atFirst[T any](v T) T {
	_, _, firstLine, _ = runtime.Caller(1)
	return v
}

// atThird is at for a row whose message names a third place, which it formats as %[3]d.
func atThird[T any](v T) T {
	_, _, thirdLine, _ = runtime.Caller(1)
	return v
}

// refusal is one row of a refusal table: a registration that must panic or be refused by Check,
// and the message it must be refused with.
type refusal struct {
	name string
	reg  func(a *bites.App)
	want string // without the "\n\tregistered at file:line" tail, or the whole message when full
	full bool
}

// runRefusals runs rows, the refusal table of file, which is the file the rows sit in: a row's
// message ends with "registered at" file and the line its here() or at() marked, and a full
// row names file itself.
func runRefusals(t *testing.T, file string, rows []refusal) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			a := bites.New(bites.Options{Clock: bitetest.NewClock()})
			// A mistake that depends on nothing else panics at its call; every other is returned
			// by Check (ADR 0007).
			got := recoverMessage(func() { row.reg(a) })
			if got == "" {
				got = recoverMessage(func() {
					if err := a.Check(); err != nil {
						panic(err)
					}
				})
			}
			if got == "" {
				t.Fatal("registered and checked without a refusal")
			}
			want := row.want
			switch {
			case !row.full:
				want += fmt.Sprintf("\n\tregistered at %s:%d", file, hereLine)
			case strings.Contains(want, "%[3]d"):
				want = fmt.Sprintf(want, hereLine, firstLine, thirdLine)
			case strings.Count(want, "%d") == 2 || strings.Contains(want, "%[2]d"):
				want = fmt.Sprintf(want, hereLine, firstLine)
			default:
				want = fmt.Sprintf(want, hereLine)
			}
			if got != want {
				t.Errorf("\n got  %q\n want %q", got, want)
			}
		})
	}
}

// checked runs Check on an app a row made itself, panicking with its error as the harness does.
func checked(a *bites.App) {
	if err := a.Check(); err != nil {
		panic(err)
	}
}

func recoverMessage(f func()) (msg string) {
	defer func() {
		if v := recover(); v != nil {
			if err, ok := v.(error); ok {
				msg = err.Error()
			} else {
				msg = fmt.Sprint(v)
			}
		}
	}()
	f()
	return ""
}

// The fixtures below are used by rows of more than one area file, or by other test files.

// refuseAll is a UseEach function that refuses every route, naming its operation.
func refuseAll(r bites.RouteInfo) (bites.Middleware, error) {
	return nil, fmt.Errorf("no permission for %s", r.OperationID)
}

func streamOut(context.Context, Empty) (bites.Stream, error) { return bites.Stream{}, nil }

// The Inputs of the Upload rows.
type (
	UploadIn     struct{ Body bites.Upload }
	UploadInJSON struct {
		Body struct {
			Name string
			File bites.Upload
		}
	}
)

var passthru = bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
	return next.Call(ctx), nil
})

// The types of the Provider rows: PA needs PB in needsB, and PB needs PA in needsA.
type PA struct{}

func provA(context.Context, struct{}) (PA, error) { return PA{}, nil }

func ok[In any](context.Context, In) (struct{}, error) { return struct{}{}, nil }

// wsOK is the usual WebSocket handler of a row, short so gofmt keeps the row on one line.
var wsOK = wsHandler[Empty, wsOut, wsMsg]

// wsHandler is a WebSocket handler of the types a row names, for a refusal that never runs it.
func wsHandler[In, Out, Msg any](context.Context, In, *bites.Socket[Out]) (bites.Inbox[Msg], error) {
	return bites.Inbox[Msg]{}, nil
}

type (
	Empty     struct{}
	BodyOnGet struct{ Body struct{ Name string } }
	WithAuth  struct{ Auth string }
)

// The OneOf rows (ADR 0013): outOf is a handler that returns T.
func outOf[T any](context.Context, Empty) (T, error) {
	var v T
	return v, nil
}

type oneOfHolder struct{ Answer bites.OneOf2[User, Empty] }

// stamp stands for pgx's pgtype.Timestamptz: it writes and reads its own JSON, can write null, and
// has no text form, so the codec delegates to it and the API document cannot see inside it.
type stamp struct {
	at    time.Time
	valid bool
}

func (s stamp) MarshalJSON() ([]byte, error) {
	if !s.valid {
		return []byte("null"), nil
	}
	return s.at.MarshalJSON()
}

func (s *stamp) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*s = stamp{}
		return nil
	}
	s.valid = true
	return s.at.UnmarshalJSON(b)
}

func out[Out any](context.Context, Empty) (Out, error) { var o Out; return o, nil }

type idPathSection struct {
	ID int `path:"id"`
}
