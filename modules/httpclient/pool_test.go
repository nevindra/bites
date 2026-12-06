package httpclient_test

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/httpclient"
)

func TestConcurrentCallsToOneHostReuseConnectionsInsteadOfDialingEachTime(t *testing.T) {
	var accepted atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.WriteHeader(200)
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			accepted.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	c := httpclient.New(httpclient.Options{})
	defer c.CloseIdleConnections()
	const n = 8
	round := func() {
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req, _ := http.NewRequest("GET", srv.URL, nil)
				resp, err := c.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}()
		}
		wg.Wait()
	}
	round()
	first := accepted.Load()
	for range 5 {
		round()
	}
	if got := accepted.Load(); got != first {
		t.Fatalf("6 rounds of %d concurrent calls opened %d connections, want the %d of the first round (an idle pool of 2 redials)", n, got, first)
	}
}
