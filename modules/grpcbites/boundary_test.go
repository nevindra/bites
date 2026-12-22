package grpcbites_test

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/grpcbites"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The rows of the boundary table (issue #215) for the limits of grpcbites.Options. MaxConns at it
// and one past it is in TestMaxSendMsgSizeAndMaxConnsAreEnforced. ConnectionTimeout,
// KeepaliveMinTime and MaxConnectionIdle are grpc-go's own timers, on the machine's clock.

// sized is a text whose google.protobuf.StringValue is n bytes: a tag, the length and the text.
func sized(n int) string {
	for length := n - 2; ; length-- {
		varint := 1
		for v := length; v >= 0x80; v >>= 7 {
			varint++
		}
		if 1+varint+length == n {
			return strings.Repeat("x", length)
		}
	}
}

func echoing(t *testing.T, o grpcbites.Options) echoClient {
	t.Helper()
	s := serve(t, o, func(srv *grpcbites.Server, e *echo) { srv.Public().RegisterService(&echoDesc, e) })
	return echoClient{s.conn}
}

// Options.MaxRecvMsgSize: "the bytes of one message a call receives; 0 is DefaultMaxRecvMsgSize
// (4 MiB). A larger message is codes.ResourceExhausted." MaxSendMsgSize, the same for one sent.
func TestOptionsMaxRecvAndSendMsgSizeHoldAtThemAndOnePastThem(t *testing.T) {
	for _, m := range []struct {
		name        string
		set, stated int
	}{{"1 KiB", 1 << 10, 1 << 10}, {"the default", 0, grpcbites.DefaultMaxRecvMsgSize}} {
		t.Run("MaxRecvMsgSize of "+m.name, func(t *testing.T) {
			c := echoing(t, grpcbites.Options{MaxRecvMsgSize: m.set})
			if _, err := c.Echo(context.Background(), sized(m.stated)); err != nil {
				t.Fatalf("a message of %d bytes, at MaxRecvMsgSize: %v", m.stated, err)
			}
			if _, err := c.Echo(context.Background(), sized(m.stated+1)); status.Code(err) != codes.ResourceExhausted {
				t.Fatalf("a message of %d bytes, one past MaxRecvMsgSize: %v", m.stated+1, err)
			}
		})
		t.Run("MaxSendMsgSize of "+m.name, func(t *testing.T) {
			c := echoing(t, grpcbites.Options{MaxSendMsgSize: m.set, MaxRecvMsgSize: 8 << 20})
			if _, err := c.Echo(context.Background(), sized(m.stated)); err != nil {
				t.Fatalf("an answer of %d bytes, at MaxSendMsgSize: %v", m.stated, err)
			}
			if _, err := c.Echo(context.Background(), sized(m.stated+1)); status.Code(err) != codes.ResourceExhausted {
				t.Fatalf("an answer of %d bytes, one past MaxSendMsgSize: %v", m.stated+1, err)
			}
		})
	}
	t.Run("the longest MaxRecvMsgSize and MaxSendMsgSize take a message", func(t *testing.T) {
		c := echoing(t, grpcbites.Options{MaxRecvMsgSize: math.MaxInt32, MaxSendMsgSize: math.MaxInt32})
		if _, err := c.Echo(context.Background(), sized(1<<20)); err != nil {
			t.Fatalf("a message of 1 MiB: %v", err)
		}
	})
}

// Options.MaxHeaderListSize: "the bytes of a call's metadata; 0 is DefaultMaxHeaderListSize
// (8 KiB)". HTTP/2 counts the call's own headers in it too, so the row stands 512 bytes off.
func TestOptionsMaxHeaderListSizeHoldsNearIt(t *testing.T) {
	for _, m := range []struct{ set, stated int }{{2 << 10, 2 << 10}, {0, 8 << 10}, {64 << 10, 64 << 10}} {
		c := echoing(t, grpcbites.Options{MaxHeaderListSize: m.set})
		call := func(n int) error {
			_, err := c.Echo(metadata.AppendToOutgoingContext(context.Background(), "x-big", strings.Repeat("y", n)), "hi")
			return err
		}
		if err := call(m.stated - 512); err != nil {
			t.Errorf("metadata of MaxHeaderListSize %d less 512 bytes: %v", m.stated, err)
		}
		if err := call(m.stated); err == nil {
			t.Errorf("metadata past MaxHeaderListSize %d was served", m.stated)
		}
	}
}

// Options.MaxConcurrentStreams: "the calls one connection may have in flight". The client holds a
// call past it until one ends.
func TestOptionsMaxConcurrentStreamsHoldsAtItAndOnePastIt(t *testing.T) {
	for _, n := range []int{1, 3} {
		wedged := &counted{entered: make(chan struct{}, n+1), unblock: make(chan struct{})}
		s := serve(t, grpcbites.Options{MaxConcurrentStreams: n}, func(srv *grpcbites.Server, _ *echo) {
			srv.Public().RegisterService(&echoDesc, wedged)
		})
		c := echoClient{s.conn}
		// The first call makes the connection, so the client has read the server's setting.
		done := make(chan error, n+1)
		for range n {
			go func() { _, err := c.Echo(context.Background(), "hi"); done <- err }()
			select {
			case <-wedged.entered:
			case <-time.After(5 * time.Second):
				t.Fatalf("a call within MaxConcurrentStreams %d did not run", n)
			}
		}
		go func() { _, err := c.Echo(context.Background(), "one more"); done <- err }()
		select {
		case <-wedged.entered:
			t.Errorf("call %d, one past MaxConcurrentStreams %d, ran beside the others", n+1, n)
		case <-time.After(50 * time.Millisecond):
		}
		close(wedged.unblock)
		for range n + 1 {
			if err := <-done; err != nil {
				t.Errorf("a call with MaxConcurrentStreams %d: %v", n, err)
			}
		}
	}
	t.Run("a number HTTP/2 cannot state is refused", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("MaxConcurrentStreams 1<<32 was accepted")
			}
		}()
		grpcbites.New(bites.New(bites.Options{}), grpcbites.Options{Addr: ":0", MaxConcurrentStreams: 1 << 32})
	})
}

// counted is an echo.Echo service whose calls say they run and wait to be let go.
type counted struct {
	wedgedEcho
	entered, unblock chan struct{}
}

func (c *counted) Echo(_ context.Context, in *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	c.entered <- struct{}{}
	<-c.unblock
	return in, nil
}
