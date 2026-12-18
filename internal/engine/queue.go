package engine

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites/internal/clock"
)

// EventQueue is the frames waiting on one stream that is fed from outside its connection's
// goroutine (an event reader of a topic). It is held to what a WebSocket's send queue is held to
// (ADR 0037): at most its own limit of bytes, the batch being written included, all of it charged
// to the app's SendBudget, and among the queues the budget's scan looks at, so that the one holding
// the most is the one that pays when a frame is refused. An EventQueue that ends and whose stream
// has not returned CloseTimeout later has its connection dropped, which gives back the batch a
// client that does not read holds.
type EventQueue struct {
	s     *Server
	c     *conn
	limit int64
	wake  chan struct{} // capacity 1: a Push never blocks on it

	mu              sync.Mutex // guards what follows
	q, spare        [][]byte
	queued, writing int64        // bytes in q, and in the batch Take handed out and Done has not had back
	heldBytes       atomic.Int64 // bytes charged to SendBudget and still evictable; updated under mu
	end             QueueEnd
	closed          bool
	inActive        bool // present in s.queues
	cut             clock.Timer
}

// QueueEnd says why an EventQueue takes no more frames.
type QueueEnd uint8

// The ends of an EventQueue. The first one stands.
const (
	// QueueOpen: it takes frames.
	QueueOpen QueueEnd = iota
	// QueueBehind: a frame would have passed its limit; what was queued is dropped.
	QueueBehind
	// QueueOverBudget: the app's SendBudget was full and this queue held the most, or had a frame
	// refused that it could not get in; what was queued is dropped.
	QueueOverBudget
	// QueueFailed: what feeds it failed; what is queued is still written.
	QueueFailed
)

// NewEventQueue is the queue of w's stream, holding at most limit bytes, or nil when the stream's
// function has returned. It is called while that function runs, which calls Close before it
// returns. It is a function, not a method, since a StreamWriter is what an application holds.
func NewEventQueue(w *StreamWriter, limit int64) *EventQueue {
	w.mu.Lock()
	c := w.c
	w.mu.Unlock()
	if c == nil {
		return nil
	}
	s := c.srv
	q := &EventQueue{s: s, c: c, limit: limit, wake: make(chan struct{}, 1)}
	return q
}

// syncBudgetLocked updates heldBytes and tracks q in s.queues only while it holds SendBudget bytes.
// Caller holds q.mu; lock order is always q.mu -> s.budgetMu.
func (q *EventQueue) syncBudgetLocked() {
	var h int64
	if !q.closed {
		if q.end == QueueOpen {
			h = q.queued + q.writing
		} else if q.writing > 0 {
			h = q.writing
		}
	}
	q.heldBytes.Store(h)
	want := h > 0
	if want == q.inActive {
		return
	}
	s := q.s
	s.budgetMu.Lock()
	if want {
		if s.queues == nil {
			s.queues = map[*EventQueue]struct{}{}
		}
		s.queues[q] = struct{}{}
	} else {
		delete(s.queues, q)
		if len(s.queues) == 0 {
			s.queues = nil // a map does not shrink
		}
	}
	s.budgetMu.Unlock()
	q.inActive = want
}

// Wake receives when there is something to Take.
func (q *EventQueue) Wake() <-chan struct{} { return q.wake }

// Push queues f, which is shared and immutable from here on, and never blocks. A frame that would
// pass the queue's limit, or that the SendBudget refuses when no other queue holds more, ends the
// queue. A queue that has ended drops it.
func (q *EventQueue) Push(f []byte) {
	q.push(f, false)
	q.signal()
}

func (q *EventQueue) push(f []byte, retried bool) {
	s := q.s
	q.mu.Lock()
	if q.end != QueueOpen || q.closed {
		q.mu.Unlock()
		return
	}
	n := int64(len(f))
	if q.queued+q.writing+n > q.limit {
		q.endLocked(QueueBehind)
		q.mu.Unlock()
		return
	}
	if s.charge(&s.sendUsed, n, s.o.WS.SendBudget) {
		q.q = append(q.q, f)
		q.queued += n
		q.syncBudgetLocked()
		q.mu.Unlock()
		return
	}
	own := q.queued + q.writing
	q.mu.Unlock()
	if !retried {
		if v := s.largest(q, own); v != nil {
			v.evict(n)
			q.push(f, true)
			return
		}
	}
	q.mu.Lock()
	q.endLocked(QueueOverBudget)
	q.mu.Unlock()
}

// End ends the queue for why, when it is still open.
func (q *EventQueue) End(why QueueEnd) {
	q.mu.Lock()
	q.endLocked(why)
	q.mu.Unlock()
	q.signal()
}

// endLocked ends the queue, drops what is queued unless the source failed, and arms the drop of
// the connection. The caller holds mu.
func (q *EventQueue) endLocked(why QueueEnd) {
	if q.end != QueueOpen || q.closed {
		return
	}
	q.end = why
	if why != QueueFailed {
		q.s.sendUsed.Add(-q.queued)
		q.q, q.queued = nil, 0
	}
	q.syncBudgetLocked()
	q.cut = q.s.o.Clock.AfterFunc(q.s.o.WS.CloseTimeout, q.drop)
}

// drop closes the connection of a queue whose stream did not end in time. It holds mu while it
// does, so Close, after which the connection may serve another request, waits for it.
func (q *EventQueue) drop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.c.closeFromOutside(q.c.raw())
	}
}

// Ended is why the queue ended, or QueueOpen.
func (q *EventQueue) Ended() QueueEnd {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.end
}

// Take returns what is queued, to be written and then given back with Done, and why the queue
// ended. The batch still counts against the limit and the budget until Done. It starts the next
// queue in the spare slice, so a reader that keeps up reuses two and allocates nothing a frame.
func (q *EventQueue) Take() (batch [][]byte, end QueueEnd) {
	q.mu.Lock()
	defer q.mu.Unlock()
	batch = q.q
	q.q, q.spare = q.spare, nil
	q.writing += q.queued
	q.queued = 0
	q.syncBudgetLocked()
	return batch, q.end
}

// maxSpare is the most frames a slice kept for the next batch has room for.
const maxSpare = 64

// Done gives back a batch that was written.
func (q *EventQueue) Done(batch [][]byte) {
	clear(batch)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.writing > 0 {
		q.s.sendUsed.Add(-q.writing)
		q.writing = 0
		q.syncBudgetLocked()
	}
	if q.spare == nil && q.end == QueueOpen && cap(batch) <= maxSpare {
		q.spare = batch[:0]
	}
}

// Close gives back everything the queue holds and takes it out of the budget's scan.
func (q *EventQueue) Close() {
	q.mu.Lock()
	q.closed = true
	q.s.sendUsed.Add(-(q.queued + q.writing))
	q.q, q.spare, q.queued, q.writing = nil, nil, 0, 0
	q.syncBudgetLocked()
	if q.cut != nil {
		q.cut.Stop()
	}
	q.mu.Unlock()
}

func (q *EventQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *EventQueue) held() (int64, bool) {
	h := q.heldBytes.Load()
	return h, h > 0
}

func (q *EventQueue) evict(need int64) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	if q.end == QueueOpen {
		q.end = QueueOverBudget
		q.s.sendUsed.Add(-q.queued)
		q.q, q.queued = nil, 0
	}
	if need > 0 && q.writing > 0 && q.s.sendUsed.Load()+need > q.s.o.WS.SendBudget {
		q.s.sendUsed.Add(-q.writing)
		q.writing = 0
		if q.cut != nil {
			q.cut.Stop()
			q.cut = nil
		}
		q.c.raw().SetWriteDeadline(time.Unix(1, 0))
		q.c.closeFromOutside(q.c.raw())
	} else if q.cut == nil {
		q.cut = q.s.o.Clock.AfterFunc(q.s.o.WS.CloseTimeout, q.drop)
	}
	q.syncBudgetLocked()
	q.mu.Unlock()
	q.signal()
}
