package bites

import (
	"iter"
	"strings"
	"unsafe"

	"github.com/nevindra/bites/internal/h1"
)

// Headers yields every header field of the request as received, in order: the name with the
// capitalisation the client used, and the value with the whitespace around it trimmed. A field
// sent twice is yielded twice. The strings are the copies the view holds (ADR 0008), so keeping
// one is safe; the iteration allocates nothing.
//
// It exists for code that must hand the whole head to something else, such as the
// bites/stdhttp package building an http.Request (ADR 0019); a middleware that wants one field
// uses Header.
func (r Request) Headers() iter.Seq2[string, string] {
	return func(yield func(name, value string) bool) {
		if r.guardHeaders != nil {
			for _, p := range r.guardHeaders {
				if !yield(p.name, trimOWS(p.value)) {
					return
				}
			}
			return
		}
		b := r.headers
		for len(b) > 0 {
			i := strings.IndexByte(b, '\n')
			if i < 0 {
				return
			}
			line := b[:i]
			b = b[i+1:]
			if len(line) <= 1 { // the blank line that ends the block
				return
			}
			c := strings.IndexByte(line, ':')
			if c <= 0 {
				continue
			}
			if !yield(line[:c], trimOWS(line[c+1:])) {
				return
			}
		}
	}
}

// revHeaders walks a request's header fields in reverse order without allocating, whether they
// come from an HTTP Request's raw head, a Guard's pairs, or a parsed h1.Header slice.
type revHeaders struct {
	raw   string
	pairs []headerPair
	h1    []h1.Header
	idx   int
}

func (r Request) revHeaders() revHeaders {
	if r.guardHeaders != nil {
		return revHeaders{pairs: r.guardHeaders, idx: len(r.guardHeaders)}
	}
	return revHeaders{raw: r.headers}
}

func h1RevHeaders(hs []h1.Header) revHeaders {
	return revHeaders{h1: hs, idx: len(hs)}
}

func (h *revHeaders) next() (name, value string, ok bool) {
	if h.pairs != nil {
		if h.idx <= 0 {
			return "", "", false
		}
		h.idx--
		p := h.pairs[h.idx]
		return p.name, trimOWS(p.value), true
	}
	if h.h1 != nil {
		if h.idx <= 0 {
			return "", "", false
		}
		h.idx--
		f := &h.h1[h.idx]
		return unsafe.String(unsafe.SliceData(f.Name), len(f.Name)), trimOWS(unsafe.String(unsafe.SliceData(f.Value), len(f.Value))), true
	}
	for len(h.raw) > 0 {
		var line string
		line, h.raw = lastLine(h.raw)
		c := strings.IndexByte(line, ':')
		if c <= 0 {
			continue
		}
		return line[:c], trimOWS(line[c+1:]), true
	}
	return "", "", false
}
