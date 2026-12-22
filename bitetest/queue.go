package bitetest

import (
	"sync"
	"time"
)

// queue passes what a reader goroutine read of a connection to the test, without bound. A put
// never waits, so the reader keeps reading (and a WebSocket reader keeps answering pings) however
// little the test reads, and ends when its connection does.
type queue[T any] struct {
	mu    sync.Mutex
	items []T
	ready chan struct{} // holds a token once items was added to
}

func newQueue[T any]() *queue[T] { return &queue[T]{ready: make(chan struct{}, 1)} }

func (q *queue[T]) put(v T) {
	q.mu.Lock()
	q.items = append(q.items, v)
	q.mu.Unlock()
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// take returns the oldest value, waiting at most d for one, and false when none came.
func (q *queue[T]) take(d time.Duration) (T, bool) {
	var none T
	timeout := time.After(d)
	for {
		q.mu.Lock()
		if len(q.items) > 0 {
			v := q.items[0]
			q.items[0] = none
			q.items = q.items[1:]
			q.mu.Unlock()
			return v, true
		}
		q.mu.Unlock()
		select {
		case <-q.ready:
		case <-timeout:
			return none, false
		}
	}
}
