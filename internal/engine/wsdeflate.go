package engine

import (
	"bytes"
	"compress/flate"
	"errors"
	"io"
	"sync"

	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/ws"
)

// permessage-deflate (RFC 7692), in the one mode that keeps no state for a socket: every message
// is compressed and inflated on its own, with server_no_context_takeover and
// client_no_context_takeover agreed in the handshake, so a socket holds a bool and a message holds
// a pooled flate state only while it is being compressed or inflated (ADR 0040).

// WSDeflate configures the app's permessage-deflate. The zero value is off.
type WSDeflate struct {
	// On offers the extension to every client that asks for it.
	On bool
	// MinSize is the smallest message payload, in bytes, that is compressed: a smaller one is sent
	// as it is, which RFC 7692 allows on a compressed connection. At least 1 is the framework's.
	MinSize int
}

const (
	wsDeflateResponse          = "permessage-deflate; server_no_context_takeover; client_no_context_takeover"
	wsDeflateResponseMaxWindow = "permessage-deflate; server_no_context_takeover; client_no_context_takeover; server_max_window_bits=15"
)

// deflateTailFinal is the sync-flush tail RFC 7692 section 7.2.2 appends, followed by an empty
// final stored DEFLATE block (BFINAL=1, BTYPE=00, LEN=0, NLEN=0xffff). A valid sync-flushed
// message ends at a byte boundary right after the 4-byte tail, so flate.Reader reads the final
// block and returns clean io.EOF; a truncated or mid-block corrupted message fails with
// io.ErrUnexpectedEOF or flate.CorruptInputError instead of being silently accepted.
var deflateTailFinal = []byte{0x00, 0x00, 0xff, 0xff, 0x01, 0x00, 0x00, 0xff, 0xff}
var emptyDeflateReader = bytes.NewReader(nil)

// negotiateDeflate returns the Sec-WebSocket-Extensions response header value for the first
// permessage-deflate offer this server can accept, or "" if none is acceptable. It reads every
// offer in order and takes the first whose parameters it knows: client_no_context_takeover,
// server_no_context_takeover and client_max_window_bits (a value or none), which it need not
// answer, and server_max_window_bits only as 15, the window flate has (which RFC 7692 section
// 7.1.2.1 requires the response to echo when offered). An offer with another parameter, one given
// twice or with a value it cannot meet is declined (RFC 7692 section 5.1), and the next is tried.
func negotiateDeflate(head *h1.Request) string {
	for i := range head.Headers {
		h := &head.Headers[i]
		if !equalFoldASCII(h.Name, "sec-websocket-extensions") {
			continue
		}
		for _, offer := range bytes.Split(h.Value, []byte(",")) {
			if serverMaxWindow, ok := acceptableOffer(offer); ok {
				if serverMaxWindow {
					return wsDeflateResponseMaxWindow
				}
				return wsDeflateResponse
			}
		}
	}
	return ""
}

func acceptableOffer(offer []byte) (serverMaxWindow, ok bool) {
	parts := bytes.Split(offer, []byte(";"))
	if !equalFoldASCII(bytes.TrimSpace(parts[0]), "permessage-deflate") {
		return false, false
	}
	seen := map[string]bool{}
	for _, p := range parts[1:] {
		name, val, hasVal := bytes.Cut(bytes.TrimSpace(p), []byte("="))
		n := string(bytes.ToLower(bytes.TrimSpace(name)))
		if seen[n] {
			return false, false
		}
		seen[n] = true
		val = bytes.TrimSpace(val)
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			val = val[1 : len(val)-1]
		}
		switch n {
		case "client_no_context_takeover", "server_no_context_takeover":
			if hasVal {
				return false, false
			}
		case "client_max_window_bits":
			if hasVal && !validWindowBits(val) {
				return false, false
			}
		case "server_max_window_bits":
			if !hasVal || string(val) != "15" {
				return false, false
			}
			serverMaxWindow = true
		default:
			return false, false
		}
	}
	return serverMaxWindow, true
}

// validWindowBits reports whether v is a decimal integer in 8..15 (RFC 7692 section 7.1.2).
func validWindowBits(v []byte) bool {
	switch string(v) {
	case "8", "9", "10", "11", "12", "13", "14", "15":
		return true
	}
	return false
}

func equalFoldASCII(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	for i := range b {
		c := b[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != s[i] {
			return false
		}
	}
	return true
}

var flateWriters sync.Pool // *flateWriter

type flateWriter struct {
	w   *flate.Writer
	out bytes.Buffer
}

// deflateFrame returns the frame as a compressed message frame, and whether it did: frame is one
// complete unfragmented text or binary frame as Socket.Send builds them, whose payload is at least
// min bytes and which compressing makes smaller. The frame it returns is the caller's and
// separate from frame, which is unchanged. A frame it cannot read, or that does not shrink, is
// not compressed, and is sent as it is.
func deflateFrame(frame []byte, min int) ([]byte, bool) {
	if len(frame) < 2 || frame[0]&0xf0 != 0x80 {
		return nil, false
	}
	op := frame[0] & 0x0f
	if op != byte(ws.OpText) && op != byte(ws.OpBinary) {
		return nil, false
	}
	hl := 2 // a server frame is never masked: the length is in the second byte, or after it
	switch frame[1] & 0x7f {
	case 126:
		hl = 4
	case 127:
		hl = 10
	}
	if len(frame) < hl {
		return nil, false
	}
	payload := frame[hl:]
	if len(payload) == 0 || len(payload) < min {
		return nil, false
	}
	fw, _ := flateWriters.Get().(*flateWriter)
	if fw == nil {
		w, _ := flate.NewWriter(io.Discard, flate.BestSpeed) // the level is a constant it accepts
		fw = &flateWriter{w: w}
	}
	defer func() {
		fw.w.Reset(io.Discard)
		if fw.out.Cap() > maxPooled {
			fw.out = bytes.Buffer{}
		} else {
			fw.out.Reset()
		}
		flateWriters.Put(fw)
	}()
	fw.out.Reset()
	fw.w.Reset(&fw.out)
	fw.w.Write(payload)
	if fw.w.Flush() != nil {
		return nil, false
	}
	c := fw.out.Bytes()
	if !bytes.HasSuffix(c, deflateTailFinal[:4]) {
		return nil, false
	}
	c = c[:len(c)-4]
	if len(c) >= len(payload) {
		return nil, false
	}
	out := make([]byte, 0, ws.HeaderLen(len(c))+len(c))
	out = ws.AppendHeader(out, true, ws.Opcode(op), len(c))
	out[0] |= 0x40 // RSV1: the message is compressed
	return append(out, c...), true
}

// inflateSrc streams data followed by deflateTailFinal while implementing io.ByteReader so
// compress/flate reads directly without allocating a 4 KiB bufio.Reader or io.MultiReader.
type inflateSrc struct {
	data []byte
	pos  int
}

func (s *inflateSrc) Read(p []byte) (int, error) {
	if s.pos < len(s.data) {
		n := copy(p, s.data[s.pos:])
		s.pos += n
		return n, nil
	}
	tpos := s.pos - len(s.data)
	if tpos < len(deflateTailFinal) {
		n := copy(p, deflateTailFinal[tpos:])
		s.pos += n
		return n, nil
	}
	return 0, io.EOF
}

func (s *inflateSrc) ReadByte() (byte, error) {
	if s.pos < len(s.data) {
		b := s.data[s.pos]
		s.pos++
		return b, nil
	}
	tpos := s.pos - len(s.data)
	if tpos < len(deflateTailFinal) {
		b := deflateTailFinal[tpos]
		s.pos++
		return b, nil
	}
	return 0, io.EOF
}

type inflateState struct {
	src inflateSrc
	fr  io.ReadCloser
}

var inflateStates sync.Pool // *inflateState

var (
	errInflateTooBig = errors.New("ws: the inflated message is over the limit")
	errInflateBudget = errors.New("ws: the reassembly budget is spent")
)

// inflate returns the message that the deflate data of a compressed message holds, at most max
// bytes of it. When s is non-nil, any output buffer capacity over firstClass is charged against
// s.o.WS.ReassemblyBudget while inflating and released before inflate returns. errInflateBudget
// says the budget was spent, errInflateTooBig says the message would be over max, and any other
// error that data is not valid deflate.
func inflate(data []byte, max int, s *Server) ([]byte, error) {
	is, _ := inflateStates.Get().(*inflateState)
	if is == nil {
		is = &inflateState{}
		is.src = inflateSrc{data: data}
		is.fr = flate.NewReader(&is.src)
	} else {
		is.src = inflateSrc{data: data}
		if err := is.fr.(flate.Resetter).Reset(&is.src, nil); err != nil {
			is.src = inflateSrc{}
			_ = is.fr.(flate.Resetter).Reset(emptyDeflateReader, nil)
			inflateStates.Put(is)
			return nil, err
		}
	}
	var charged int64
	defer func() {
		if charged > 0 && s != nil {
			s.asmUsed.Add(-charged)
		}
		is.src = inflateSrc{}
		_ = is.fr.(flate.Resetter).Reset(emptyDeflateReader, nil)
		inflateStates.Put(is)
	}()
	initCap := min(max, len(data)*4+64)
	if initCap < 64 {
		initCap = min(max, 64)
	}
	if initCap > firstClass && s != nil {
		if !s.charge(&s.asmUsed, int64(initCap), s.o.WS.ReassemblyBudget) {
			return nil, errInflateBudget
		}
		charged = int64(initCap)
	}
	out := make([]byte, 0, initCap)
	for {
		if len(out) == cap(out) {
			if len(out) >= max {
				// Probe one more byte to tell a message of exactly max from one over it
				// without growing out past max (and past ReassemblyBudget).
				var probe [1]byte
				n, err := is.fr.Read(probe[:])
				if n > 0 {
					return nil, errInflateTooBig
				}
				if err == io.EOF {
					return out, nil
				}
				if err != nil {
					return nil, err
				}
				continue
			}
			newCap := min(max, cap(out)*2)
			if newCap > firstClass && s != nil {
				if d := int64(newCap) - charged; d > 0 {
					if !s.charge(&s.asmUsed, d, s.o.WS.ReassemblyBudget) {
						return nil, errInflateBudget
					}
					charged = int64(newCap)
				}
			}
			grown := make([]byte, len(out), newCap)
			copy(grown, out)
			out = grown
		}
		n, err := is.fr.Read(out[len(out):cap(out)])
		out = out[:len(out)+n]
		if err != nil {
			if err == io.EOF {
				return out, nil
			}
			return nil, err
		}
	}
}
