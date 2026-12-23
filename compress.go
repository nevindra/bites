package bites

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
)

// Encoder is one content coding the engine can compress an answer with (ADR 0061): gzip from the
// core (GzipEncoder), zstd and brotli from the modules github.com/nevindra/bites/modules/zstd
// and github.com/nevindra/bites/modules/brotli. An application rarely writes one.
//
// Coding is the token Accept-Encoding and Content-Encoding name it by ("gzip", "zstd", "br"), a
// lowercase token read once when New runs. Encode appends the compressed form of src to dst and
// returns it; it is called from many connections at once, and must keep neither src nor dst past
// its return, because both are the engine's pooled buffers (ADR 0008): the contract io.Writer
// states for its argument. A panic in Encode is recovered and the answer sent uncompressed.
type Encoder interface {
	Coding() string
	Encode(dst, src []byte) []byte
}

// GzipEncoder is the core's gzip Encoder: compress/gzip at BestSpeed, its writers pooled (ADR 0031).
func GzipEncoder() Encoder { return engine.Gzip() }

// Compression configures response compression with the encoders the app offers (ADR 0031,
// ADR 0061). The engine compresses a finished body of at least MinSize with the encoder the
// request's Accept-Encoding weighs highest; on a tie it takes the one listed first here. A
// middleware sees the uncompressed answer.
type Compression struct {
	// MinSize is the smallest body that is compressed, in bytes. Zero is the default of 1 KiB; a
	// value below 1 KiB makes New panic.
	MinSize int

	// Encoders are the codings offered, in the server's order of preference: list the one that
	// makes the smallest answer first, such as brotli.Encoder(), zstd.Encoder(),
	// bites.GzipEncoder(). Empty is gzip alone. Each coding is listed once.
	Encoders []Encoder
}

// MinCompressSize is the floor of Compression.MinSize, and its default.
const MinCompressSize = engine.CompressFloor

// withCompression is the option of Options.Compression: response compression with the encoders c
// lists (ADR 0061). New panics for a MinSize below 1 KiB, a nil Encoder, a Coding that is not a
// lowercase token (or is "identity" or "*"), and a coding listed twice.
func withCompression(c Compression, where string) option {
	return func(a *App) {
		fail := func(format string, args ...any) {
			panic(&RegistrationError{msg: "Options.Compression: " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where})
		}
		if c.MinSize != 0 && c.MinSize < engine.CompressFloor {
			fail("Compression.MinSize is %d, which is below the floor of %d bytes: under about 1.2 KiB an answer fits one TCP segment, so compressing it saves bytes and no packets; give %d or more, or zero for the default of 1 KiB", c.MinSize, engine.CompressFloor, engine.CompressFloor)
		}
		encs := append([]Encoder(nil), c.Encoders...)
		if len(encs) == 0 {
			encs = []Encoder{GzipEncoder()}
		}
		seen := map[string]int{}
		for i, e := range encs {
			if e == nil {
				fail("Encoders[%d] is nil", i)
			}
			cd := e.Coding()
			if !isToken(cd) || strings.ToLower(cd) != cd || cd == "identity" || cd == "*" {
				fail("Encoders[%d] has the coding %q, which is not a lowercase content coding token such as \"br\", \"zstd\" or \"gzip\"", i, cd)
			}
			if j, ok := seen[cd]; ok {
				fail("Encoders[%d] has the coding %q, as Encoders[%d] has: list each coding once, in the order the server prefers", i, cd, j)
			}
			seen[cd] = i
		}
		a.compressBy = "Options.Compression"
		a.compress = Compression{MinSize: c.MinSize, Encoders: encs}
	}
}

// compressConfig is what the engine is given: no encoder when compression is off.
func (a *App) compressConfig() engine.CompressConfig {
	if a.compressBy == "" {
		return engine.CompressConfig{}
	}
	cfg := engine.CompressConfig{MinSize: a.compress.MinSize}
	for _, e := range a.compress.Encoders {
		cfg.Encoders = append(cfg.Encoders, e)
	}
	return cfg
}

// codings is the start-up log's list of the codings offered, in the server's order.
func (a *App) codings() string {
	var b strings.Builder
	for i, e := range a.compress.Encoders {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(e.Coding())
	}
	return b.String()
}

// Decoder is one content coding the framework can decode a request body from, the counterpart of
// Encoder: gzip from the core (GzipDecoder), zstd and brotli from the modules
// github.com/nevindra/bites/modules/zstd and github.com/nevindra/bites/modules/brotli. A route
// reads it from its Content-Encoding header when the route, a group or the app opts in with
// Decompress or Options.Decompression (ADR 0044). An application rarely writes one.
//
// Coding is the token Content-Encoding names it by ("gzip", "zstd", "br"), a lowercase token read
// once at Registration. Decode appends the decoded form of src to dst and returns it, and must
// stop as soon as the decoded body would be over max bytes, returning ErrDecodedTooLarge: the
// framework counts the decoded size against MaxBody and never the compressed one, so that a small
// body that expands a thousandfold is a 413 at the limit and not an allocation of its own size.
// Any other error means src is not valid in this coding, and is a 400. It is called from many
// connections at once, and must keep neither src nor dst past its return, because src is the
// request's own buffer (ADR 0008). A panic in Decode is recovered and answered as a 400.
type Decoder interface {
	Coding() string
	Decode(dst, src []byte, max int64) ([]byte, error)
}

// ErrDecodedTooLarge is what a Decoder returns when the decoded body would be over the max it was
// given. The framework answers it with a 413 naming MaxBody.
var ErrDecodedTooLarge = errors.New("bites: the decoded body is over the limit")

// GzipDecoder is the core's gzip Decoder: compress/gzip, its readers pooled. A body of several
// gzip members is decoded as one, as RFC 1952 says.
func GzipDecoder() Decoder { return gzipDec{} }

type gzipDec struct{}

type gzReader struct {
	zr *gzip.Reader
	br bytes.Reader
}

var gzipReaders sync.Pool // *gzReader

func (gzipDec) Coding() string { return "gzip" }

func (gzipDec) Decode(dst, src []byte, max int64) ([]byte, error) {
	g, _ := gzipReaders.Get().(*gzReader)
	if g == nil {
		g = &gzReader{}
	}
	g.br.Reset(src)
	if g.zr == nil {
		zr, err := gzip.NewReader(&g.br)
		if err != nil {
			g.br.Reset(nil)
			return dst, err
		}
		g.zr = zr
	} else if err := g.zr.Reset(&g.br); err != nil {
		g.br.Reset(nil)
		gzipReaders.Put(g)
		return dst, err
	}
	defer func() {
		g.br.Reset(nil) // never pin src in the pool
		gzipReaders.Put(g)
	}()
	buf := bytes.NewBuffer(dst)
	const maxPreGrow = 64 << 10
	grow := min(max, min(int64(len(src))*4, maxPreGrow))
	if grow > 0 {
		buf.Grow(int(grow))
	}
	// One byte more than max tells a body that is exactly max from one that is over it. A max of
	// MaxInt64, "no limit", has no byte more: the sum would be negative and read nothing.
	allow := int64(math.MaxInt64)
	if max < math.MaxInt64 {
		allow = max + 1
	}
	if _, err := buf.ReadFrom(io.LimitReader(g.zr, allow)); err != nil {
		return dst, err
	}
	if int64(buf.Len()-len(dst)) > max {
		return dst, ErrDecodedTooLarge
	}
	return buf.Bytes(), nil
}

// Decompress makes this route (or every route of this group) decode a request body that arrives
// with Content-Encoding, with the Decoders it lists, or gzip alone when it lists none (ADR 0044).
// The decoded body is what the Input's Body field reads, and its size is counted against
// MaxBody, never the compressed size, so a body that expands past the limit is a 413 at the limit.
// A body sent in a coding the route does not list is a 415 naming the coding it may use, and an
// invalid one is a 400. Without Decompress, Options.Decompression or a group's, a request with a
// Content-Encoding other than identity is a 415 that says the route does not decode it: the
// bytes are never handed to a JSON decoder compressed. It covers a JSON, Raw and []byte Body
// and a urlencoded Form; a multipart Form, an Upload or a BodyReader body is a stream the framework does not decode, and
// Decompress on its route is refused at Registration (app.Check returns it). The innermost option
// wins, so a route can list other codings than its group. A nil Decoder, a Coding that is not a
// lowercase token (or is "identity" or "*") and one listed twice are refused the same way, and so
// is Decompress given to a route whose Input has no Body or Form.
func Decompress(decoders ...Decoder) RouteOption {
	return func(c *routeConfig) {
		list, err := checkDecoders(decoders)
		if err != nil {
			c.refuse("Decompress: %v", err)
			return
		}
		c.decoders, c.decodersSet = list, true
		c.gave(optDecompress)
	}
}

// withDecompression is the option of Options.Decompression: Decompress for every route of the app
// that reads a JSON, Raw or []byte Body or a urlencoded Form; a route may give its own Decompress
// to list other codings. It panics at New for what Decompress refuses. A route with a streamed body
// (a multipart Form, an Upload, a BodyReader) is not decoded and is not refused.
func withDecompression(decoders []Decoder, where string) option {
	return func(a *App) {
		list, err := checkDecoders(decoders)
		if err != nil {
			panic(&RegistrationError{msg: "Options.Decompression: " + err.Error() + "\n\tregistered at " + where})
		}
		a.decoders = list
	}
}

func checkDecoders(decoders []Decoder) ([]Decoder, error) {
	list := append([]Decoder(nil), decoders...)
	if len(list) == 0 {
		list = []Decoder{GzipDecoder()}
	}
	seen := map[string]int{}
	for i, d := range list {
		if d == nil {
			return nil, fmt.Errorf("Decoders[%d] is nil", i)
		}
		cd := d.Coding()
		if !isToken(cd) || strings.ToLower(cd) != cd || cd == "identity" || cd == "*" {
			return nil, fmt.Errorf("Decoders[%d] has the coding %q, which is not a lowercase content coding token such as \"gzip\", \"zstd\" or \"br\"", i, cd)
		}
		if j, ok := seen[cd]; ok {
			return nil, fmt.Errorf("Decoders[%d] has the coding %q, as Decoders[%d] has: list each coding once", i, cd, j)
		}
		seen[cd] = i
	}
	return list, nil
}

// codings is the Content-Encoding of head as a list in the order it was applied, without
// identity, and whether the header is present at all.
func codings(head *h1.Request) (list []string, present bool) {
	if head.ContentEncodings == 0 { // counted as the head was parsed: no header to scan for
		return nil, false
	}
	for i := range head.Headers {
		h := &head.Headers[i]
		if !equalFold(h.Name, "content-encoding") {
			continue
		}
		present = true
		for _, tok := range strings.Split(string(h.Value), ",") {
			if tok = strings.ToLower(strings.TrimSpace(tok)); tok != "" && tok != "identity" {
				list = append(list, tok)
			}
		}
	}
	return list, present
}

// maxContentEncodings caps chained Content-Encoding layers to prevent decompression amplification.
const maxContentEncodings = 4

// decoded turns the body ReadBody returned into what the client meant, by the route's Decoders,
// and reports false when it has answered. A body with no Content-Encoding, or identity, is
// returned as it is.
func decoded(ex *engine.Exchange, body []byte, cfg *routeConfig) ([]byte, bool) {
	list, _ := codings(ex.Head())
	if len(list) == 0 {
		return body, true
	}
	if len(list) > maxContentEncodings {
		problem(ex, 400, fmt.Sprintf("Content-Encoding lists %d codings, more than the %d this server decodes", len(list), maxContentEncodings))
		return nil, false
	}
	// The codings are listed in the order they were applied, so they are undone last first.
	for i := len(list) - 1; i >= 0; i-- {
		name := list[i]
		lookup := name
		if lookup == "x-gzip" {
			lookup = "gzip"
		}
		var d Decoder
		for _, c := range cfg.decoders {
			if c.Coding() == lookup {
				d = c
				break
			}
		}
		if d == nil {
			offered := make([]string, len(cfg.decoders))
			for j, c := range cfg.decoders {
				offered[j] = c.Coding()
			}
			if len(offered) == 0 {
				problem(ex, 415, "this route does not decode a body sent with Content-Encoding: "+name+"; send it uncompressed")
			} else {
				problem(ex, 415, "this route does not decode Content-Encoding: "+name+"; it accepts "+strings.Join(offered, ", ")+", or an uncompressed body").Header("Accept-Encoding", strings.Join(offered, ", "))
			}
			return nil, false
		}
		if len(body) == 0 {
			continue
		}
		out, err := runDecoder(d, body, cfg.maxBody)
		switch {
		case errors.Is(err, ErrDecodedTooLarge):
			problem(ex, 413, fmt.Sprintf("the body is over the %d bytes this route reads once decoded from %s", cfg.maxBody, name))
			return nil, false
		case err != nil:
			problem(ex, 400, "the body is not valid "+name)
			return nil, false
		}
		body = out
	}
	return body, true
}

// runDecoder calls d with a recovered panic as an error, so a Decoder that fails is a 400 and
// not a dead connection.
func runDecoder(d Decoder, src []byte, max int64) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("the %s Decoder panicked: %v", d.Coding(), r)
		}
	}()
	return d.Decode(nil, src, max)
}

// WebSocketCompression configures permessage-deflate for the app's WebSockets (RFC 7692, ADR 0040).
type WebSocketCompression struct {
	// MinSize is the smallest message payload, in bytes, that is compressed: a smaller message is
	// sent as it is, because compressing a few dozen bytes costs more CPU than it saves bytes.
	// Zero is the default of 256 bytes. It must not be negative.
	MinSize int
}

// DefaultWebSocketCompressionMinSize is the MinSize of a WebSocketCompression that leaves it zero.
const DefaultWebSocketCompressionMinSize = 256

// withWebSocketCompression, the option of Options.WebSocketCompression, offers permessage-deflate to every client that asks for it (browsers
// do), so that the JSON frames of a chatty protocol (presence, collaborative operations, streamed
// text) go compressed (ADR 0040). It is off without this option. It negotiates the one mode that
// keeps no memory for a socket: server_no_context_takeover and client_no_context_takeover, so
// every message is compressed and inflated on its own, with a pooled state held only while it
// runs, and an idle socket costs what it cost before. A message of a Topic is compressed once for
// all its Sockets. A message under MinSize, and one that compressing does not make smaller, is
// sent as it is, which the RFC allows.
//
// What a client sends is held to the same limits as a plain message: the route's MaxMessage is
// counted on the inflated message, so a message that inflates past it closes the socket with 1009,
// data that is not valid deflate and a text message that is not valid UTF-8 close it with 1007.
// A client that does not offer the extension, or offers it with a window it cannot meet
// (server_max_window_bits other than 15), gets plain frames. It panics at New for a negative
// MinSize.
func withWebSocketCompression(c WebSocketCompression, where string) option {
	return func(a *App) {
		fail := func(format string, args ...any) {
			panic(&RegistrationError{msg: "Options.WebSocketCompression: " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where})
		}
		switch {
		case c.MinSize < 0:
			fail("MinSize is %d, which is not a size: give a number of bytes, or zero for the default of %d", c.MinSize, DefaultWebSocketCompressionMinSize)
		}
		if c.MinSize == 0 {
			c.MinSize = DefaultWebSocketCompressionMinSize
		}
		a.wsDeflate = engine.WSDeflate{On: true, MinSize: c.MinSize}
	}
}
