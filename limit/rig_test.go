package limit

import (
	"context"
	"io"
	"log/slog"
	"net"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/internal/servehook"
)

// The rig of the allocation budget of ADR 0003, as the core's budget_test.go has it, for the
// routes behind a limiter: a typed JSON POST driven over and over on one in-memory connection
// through the engine path of ADR 0027.

type budgetIn struct {
	ID     int64           `path:"id"`
	Expand bites.Opt[bool] `query:"expand"`
	Page   int             `query:"page"`
	Body   struct {
		Name  string
		Email string
		Age   int
	}
}

type budgetOut struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Age   int    `json:"age"`
	Page  int    `json:"page"`
}

func budgetHandler(_ context.Context, in budgetIn) (budgetOut, error) {
	return budgetOut{ID: in.ID, Name: in.Body.Name, Email: in.Body.Email, Age: in.Body.Age, Page: in.Page}, nil
}

type budgetUser struct{ ID string }

type budgetAuthedIn struct {
	User   budgetUser
	ID     int64           `path:"id"`
	Expand bites.Opt[bool] `query:"expand"`
	Page   int             `query:"page"`
	Body   struct {
		Name  string
		Email string
		Age   int
	}
}

func budgetAuthedHandler(_ context.Context, in budgetAuthedIn) (budgetOut, error) {
	return budgetOut{ID: in.ID, Name: in.Body.Name, Email: in.Body.Email, Age: in.Body.Age, Page: in.Page}, nil
}

// GetPlain is a GET with one path parameter; GetPlainNoPath, one with none.
type GetPlain struct {
	ID int64 `path:"id"`
}

type GetPlainNoPath struct{}

const typedBody = `{"name":"Ada Lovelace","email":"ada@example.com","age":36}`

func post(target, body string) []byte {
	return postWith(target, "", body)
}

func postWith(target, extra, body string) []byte {
	return []byte("POST " + target + " HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\n" + extra + "Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body)
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// keepAlive drives one request over and over on one connection and returns the mallocs per
// request. The response must be the same length every time so the reader can take it exactly.
func keepAlive(t *testing.T, c net.Conn, request []byte, wantStatus string) float64 {
	t.Helper()
	buf := make([]byte, 16<<10)
	want := 0
	do := func() {
		c.Write(request)
		if want == 0 {
			want, _ = c.Read(buf)
			return
		}
		io.ReadFull(c, buf[:want])
	}
	do()
	if got := string(buf[:len(wantStatus)]); got != wantStatus {
		t.Fatalf("the first response is %q, want it to start with %q\n%s", got, wantStatus, buf[:want])
	}
	for range 100 {
		do()
	}
	return testing.AllocsPerRun(2000, do)
}

func memRig(t *testing.T, register func(*bites.App)) net.Conn {
	t.Helper()
	return memRigWith(t, nil, register)
}

func memRigWith(t *testing.T, opts []func(*bites.Options), register func(*bites.App)) net.Conn {
	t.Helper()
	app := bites.New(optionsOf(append([]func(*bites.Options){func(o *bites.Options) { o.Clock = clock.NewFake(time.Now()) }, func(o *bites.Options) { o.Logger = quiet() }}, opts...)...))

	register(app)
	ln := memconn.Listen(servehook.Clock(app).(bites.Clock))
	go app.Serve(context.Background(), ln)
	t.Cleanup(func() { servehook.Close(app) })
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func spin(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; !cond(); i++ {
		if i > 5_000_000 {
			t.Fatal("not reached")
		}
		runtime.Gosched()
	}
}

// optionsOf is the Options the functions fs set, in order.
func optionsOf(fs ...func(*bites.Options)) bites.Options {
	var o bites.Options
	for _, f := range fs {
		f(&o)
	}
	return o
}
