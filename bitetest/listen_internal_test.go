package bitetest

import (
	"errors"
	"fmt"
	"net"
	"runtime"
	"strings"
	"testing"

	"github.com/nevindra/bites"
)

type stopTB struct {
	testing.TB
	msg string
}

func (s *stopTB) Helper() {}

func (s *stopTB) Fatalf(format string, args ...any) {
	s.msg = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestAPortThatCannotBeListenedOnFailsTheTestSayingWhy(t *testing.T) {
	old := listenLoopback
	t.Cleanup(func() { listenLoopback = old })
	listenLoopback = func() (net.Listener, error) { return nil, errors.New("too many open files") }
	s := &stopTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		Listen(s, bites.New())
	}()
	<-done
	if !strings.Contains(s.msg, "bitetest.Listen: cannot listen on 127.0.0.1: too many open files") {
		t.Errorf("%q", s.msg)
	}
}
