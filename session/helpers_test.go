package session_test

import (
	"fmt"
	"strings"
	"sync"

	"github.com/nevindra/bites/bitetest"
)

// The helpers the external tests of this package share, as the root package's tests have them.

type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func jsonReq(method, target, body string) bitetest.Request {
	return bitetest.Request{Method: method, Target: target, Body: []byte(body), Header: map[string][]string{"Content-Type": {"application/json"}}}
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
