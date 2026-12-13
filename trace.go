package bites

import (
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/traceparent"
)

// TraceContext is Options.TraceContext: how the app takes part in W3C Trace Context (ADR 0059).
// The zero value reads none. The trace it reads is what observe.TraceFrom returns.
type TraceContext struct {
	// On reads every request's traceparent and tracestate headers before any Observer's Start and
	// any middleware: a request with a valid traceparent gets a trace with a new span id of its
	// own, which observe.TraceFrom returns. Nothing is added to the answer. observe.AccessLog
	// writes trace_id and span_id when the request has a trace. It costs a scan of the header
	// lines for the two names and, when a trace is found or begun, its encoding in the request's
	// slab (66 bytes and the tracestate), which allocates nothing. False, the zero value, reads
	// none.
	On bool

	// Begin makes a request that arrives with no valid traceparent begin a trace here: a new trace
	// id, a span id, no parent, and the flags 0 (not sampled), so every request has a trace id for
	// its log lines and its outgoing calls. Without it such a request has no trace and an
	// outgoing call carries none, which leaves beginning a trace to the next service. Begin
	// implies On.
	Begin bool
}

// withTraceContext is the option of Options.TraceContext.
func withTraceContext(tc TraceContext, where string) option {
	return func(a *App) {
		a.traceOn, a.traceBegin, a.traceWhere = true, tc.Begin, where
		a.custom["trace context"] = true
	}
}

// beginTrace reads the request's trace context into its context (ADR 0059). The slab is made
// here when it is not yet, so callers size it first with AddSlab.
func (a *App) beginTrace(ex *engine.Exchange) {
	h := ex.Head()
	var tp []byte
	parents, stateLen, states := 0, 0, 0
	for i := range h.Headers {
		hd := &h.Headers[i]
		switch {
		case len(hd.Name) == 11 && foldBytes(hd.Name, "traceparent"):
			tp = hd.Value
			parents++
		case len(hd.Name) == 10 && foldBytes(hd.Name, "tracestate"):
			if len(hd.Value) > 0 {
				stateLen += len(hd.Value)
				states++
			}
		}
	}
	t, ok := traceparent.Fields{}, false
	if parents == 1 {
		t, ok = traceparent.Parse(tp)
	}
	if !ok {
		if !a.traceBegin {
			return
		}
		t = traceparent.Fields{ID: traceparent.NewID()}
		stateLen, states = 0, 0 // a tracestate without a valid traceparent is not carried
	}
	t.Span = traceparent.NewSpan()
	n := traceparent.Len + stateLen
	if states > 1 {
		n += states - 1
	}
	ex.AddSlab(n)
	b := ex.Slab().Reserve(n)
	traceparent.Encode(b, &t)
	if states > 0 {
		w := traceparent.Len
		for i := range h.Headers {
			hd := &h.Headers[i]
			if len(hd.Name) == 10 && len(hd.Value) > 0 && foldBytes(hd.Name, "tracestate") {
				if w > traceparent.Len {
					b[w] = ','
					w++
				}
				w += copy(b[w:], hd.Value)
			}
		}
	}
	ex.Context().SetTrace(unsafe.String(&b[0], len(b)))
}

func foldBytes(b []byte, lower string) bool {
	for i := range len(lower) {
		c := b[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}
