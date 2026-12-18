// Package brotli is the br content coding for bites' response compression (ADR 0061), a module
// of its own so that the core takes no third-party dependency (ADR 0006, ADR 0070). It compresses
// with github.com/andybalholm/brotli's matchfinder writer at level 1:
//
//	app := bites.New(bites.Options{Compression: &bites.Compression{
//		Encoders: []bites.Encoder{brotli.Encoder(), zstd.Encoder(), bites.GzipEncoder()},
//	}})
package brotli

import (
	"bytes"
	"io"
	"math"
	"sync"

	abrotli "github.com/andybalholm/brotli"
	"github.com/andybalholm/brotli/matchfinder"
	"github.com/nevindra/bites"
)

// Level is the brotli level: 1, of the matchfinder writer (NewWriterV2). It took about the CPU of
// gzip at BestSpeed and made answers 14 to 42% smaller than gzip's on the JSON of
// docs/research/encoders at 4d6702c; level 4 took 4 to 8 times the CPU of gzip.
const Level = 1

// encoder is the module's Encoder: a pool of writers, each used by one answer at a time.
type encoder struct{ pool sync.Pool }

// state is one pooled writer and the sink its output is appended to.
type state struct {
	w   *matchfinder.Writer
	out sink
}

// sink is the io.Writer the compressor appends to: the caller's dst.
type sink struct{ b []byte }

func (s *sink) Write(p []byte) (int, error) { s.b = append(s.b, p...); return len(p), nil }

// the one encoder of the process, so that every app shares its pool.
var shared = &encoder{pool: sync.Pool{New: func() any {
	st := &state{}
	st.w = abrotli.NewWriterV2(&st.out, Level)
	return st
}}}

// Encoder is the brotli Encoder for bites.Compression: level 1 of the matchfinder writer, a
// whole answer per stream. Its writers are pooled and never reach user code (ADR 0008); about
// GOMAXPROCS of them are live at once, because compression never blocks, and the garbage
// collector drops the ones left idle.
func Encoder() bites.Encoder { return shared }

// Coding is "br".
func (*encoder) Coding() string { return "br" }

// Encode appends one brotli stream holding src to dst.
func (e *encoder) Encode(dst, src []byte) []byte {
	st := e.pool.Get().(*state)
	st.out.b = dst
	st.w.Reset(&st.out)
	st.w.Write(src)
	st.w.Close()
	dst = st.out.b
	st.out.b = nil // the pooled writer keeps no reference to the caller's buffer
	e.pool.Put(st)
	return dst
}

// Decode decodes a brotli stream so bitetest can contract-check br-compressed answers automatically.
func (*encoder) Decode(dst, src []byte, max int64) ([]byte, error) {
	return Decoder().Decode(dst, src, max)
}

// decoder is the module's Decoder: a pool of brotli readers, each used by one request at a time
// and never exposed to user code (ADR 0008).
type decoder struct{ pool sync.Pool }

type decState struct {
	r   *abrotli.Reader
	src bytes.Reader
}

var sharedDec = &decoder{pool: sync.Pool{New: func() any {
	st := &decState{}
	st.r = abrotli.NewReader(&st.src)
	return st
}}}

// Decoder is the brotli Decoder for bites.Decompress and bites.Options.Decompression: it decodes a
// request body sent with Content-Encoding: br, stopping at the route's MaxBody of decoded bytes.
func Decoder() bites.Decoder { return sharedDec }

// Coding is "br".
func (*decoder) Coding() string { return "br" }

// Decode appends the decoded form of the brotli stream src to dst, and returns
// bites.ErrDecodedTooLarge when it would hold more than max bytes.
func (d *decoder) Decode(dst, src []byte, max int64) ([]byte, error) {
	st := d.pool.Get().(*decState)
	st.src.Reset(src)
	if err := st.r.Reset(&st.src); err != nil {
		st.src.Reset(nil)
		d.pool.Put(st)
		return dst, err
	}
	start := len(dst)
	for {
		decoded := int64(len(dst) - start)
		allow := int64(math.MaxInt64)
		if max < math.MaxInt64 {
			// One byte more than max tells a body that is exactly max from one that is over it.
			allow = max - decoded + 1
		}
		if len(dst) == cap(dst) {
			grow := cap(dst)
			if grow < 512 {
				grow = 512
			}
			if int64(grow) > allow {
				grow = int(allow)
			}
			nb := make([]byte, len(dst), len(dst)+grow)
			copy(nb, dst)
			dst = nb
		}
		lim := cap(dst)
		if int64(lim-len(dst)) > allow {
			lim = len(dst) + int(allow)
		}
		n, err := st.r.Read(dst[len(dst):lim])
		dst = dst[:len(dst)+n]
		if int64(len(dst)-start) > max {
			st.src.Reset(nil)
			d.pool.Put(st)
			return dst[:start], bites.ErrDecodedTooLarge
		}
		if err == io.EOF {
			st.src.Reset(nil)
			d.pool.Put(st)
			return dst, nil
		}
		if err != nil {
			st.src.Reset(nil)
			d.pool.Put(st)
			return dst[:start], err
		}
	}
}
