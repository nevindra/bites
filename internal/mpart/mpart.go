// Package mpart is the framework's own multipart/form-data parser (ADR 0044). It reads a body
// part by part over a window it is given, never holds the body whole, and refuses what
// mime/multipart would allow: a part header over 8 KiB or with more than 16 fields, more parts
// than the caller allows, a boundary over 70 bytes. What another reader could read two ways is
// refused and not guessed at: a repeated name or filename, parameters with no ';' between them, a
// header name that is not a token, a bare CR, LF or NUL in a header line. It imports the standard library and h1 (for
// the error type) only, never net/http.
package mpart

import (
	"bytes"
	"io"
	"strings"

	"github.com/nevindra/bites/internal/h1"
)

const (
	// MaxBoundary is the longest boundary RFC 2046 allows.
	MaxBoundary = 70
	// MaxHeaderBytes is the most bytes one part's header block may hold.
	MaxHeaderBytes = 8 << 10
	// MaxHeaderFields is the most header fields one part may have.
	MaxHeaderFields = 16
	// MaxPadding is the most spaces and tabs (RFC 2046 transport padding) between a delimiter and
	// the CRLF that ends its line.
	MaxPadding = 64
	// MinWindow is the smallest window the parser works in: a header block, its terminator and
	// the longest delimiter must fit with room to spare.
	MinWindow = MaxHeaderBytes + 2*MaxBoundary + 64
)

// The refusals. All are *h1.Error, so the framework answers them with errors.As, and all close
// the connection: after one the framing of the rest of the body is not trusted (ADR 0045).
var (
	ErrNotMultipart   = &h1.Error{Status: 415, Reason: "the body must be sent as multipart/form-data"}
	ErrBadBoundary    = &h1.Error{Status: 400, Reason: "the multipart boundary is missing, longer than 70 bytes, or has a character a boundary cannot have; or the Content-Type's parameters are not name=value separated by ';'"}
	ErrTooManyParts   = &h1.Error{Status: 413, Close: true, Reason: "the upload has more parts than this route allows"}
	ErrHeaderTooLarge = &h1.Error{Status: 431, Close: true, Reason: "a part's header block is over 8192 bytes"}
	ErrTooManyFields  = &h1.Error{Status: 431, Close: true, Reason: "a part has more than 16 header fields"}
	ErrMalformed      = &h1.Error{Status: 400, Close: true, Reason: "the multipart body is malformed"}
	ErrNoName         = &h1.Error{Status: 400, Close: true, Reason: "a part has no Content-Disposition of type form-data with a name"}
	ErrBadDisposition = &h1.Error{Status: 400, Close: true, Reason: "a part's Content-Disposition is malformed: send form-data; name=\"...\" with each parameter once, separated by ';', and quote a value that has a space"}
	ErrBadPartHeader  = &h1.Error{Status: 400, Close: true, Reason: "a part has a header line that is not name: value with a token name, or that holds a bare CR, LF or NUL"}
	ErrTruncated      = &h1.Error{Status: 400, Close: true, Reason: "the multipart body ended inside a part"}
	errNoProgress     = &h1.Error{Status: 400, Close: true, Reason: "the multipart body could not be read"}
)

// Source supplies the body's bytes. Fill writes up to len(dst) bytes into dst and returns how
// many; it returns io.EOF, with no bytes, only when the body has ended, and any other error is
// kept and returned by the parser as it is.
type Source interface {
	Fill(dst []byte) (int, error)
}

// Head is the header of a part. The slices are views of the parser's window: valid until the
// next call of Next or Read, so the caller copies what it keeps.
type Head struct {
	Name        []byte
	FileName    []byte
	HasFileName bool
	ContentType []byte
}

type state uint8

const (
	sPreamble state = iota // looking for the first delimiter
	sAfter                 // just past a delimiter: "--" ends the body, CRLF starts a part
	sBody                  // inside a part's body
	sEnd                   // the closing delimiter was read
)

// Parser reads one multipart body. It is not safe for concurrent use; the caller serializes.
type Parser struct {
	src      Source
	buf      []byte
	r, w     int
	eof      bool
	err      error // the source's error, kept
	delim    [4 + MaxBoundary]byte
	dlen     int
	st       state
	first    bool // at the start of the body: a delimiter may lack its CRLF
	parts    int
	maxParts int
}

// Reset readies p for a body with boundary, read through win from src, allowing maxParts parts.
func (p *Parser) Reset(boundary []byte, win []byte, src Source, maxParts int) error {
	if !validBoundary(boundary) || len(win) < MinWindow {
		return ErrBadBoundary
	}
	*p = Parser{src: src, buf: win, first: true, maxParts: maxParts}
	p.dlen = copy(p.delim[:], "\r\n--") + copy(p.delim[4:], boundary)
	return nil
}

// Release drops the window and the source. The parser is unusable until Reset.
func (p *Parser) Release() { p.buf, p.src, p.r, p.w = nil, nil, 0, 0 }

// Buffered is how many bytes the window holds that are not yet read: with the bytes the source
// still owes, an upper bound of what remains of the body.
func (p *Parser) Buffered() int { return p.w - p.r }

// Ended reports whether the closing delimiter was read: the body holds nothing more of parts.
func (p *Parser) Ended() bool { return p.st == sEnd }

// Drain reads the source to its end and discards it, using the window.
func (p *Parser) Drain() error {
	p.r, p.w = 0, 0
	for {
		if p.eof {
			return nil
		}
		if p.err != nil {
			return p.err
		}
		if err := p.fill(); err != nil && err != io.EOF {
			return err
		}
		p.r, p.w = 0, 0
	}
}

func validBoundary(b []byte) bool {
	if len(b) == 0 || len(b) > MaxBoundary {
		return false
	}
	for i, c := range b {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case bytes.IndexByte([]byte("'()+_,-./:=?"), c) >= 0:
		case c == ' ' && i < len(b)-1:
		default:
			return false
		}
	}
	return true
}

// fill reads more into the window, moving what is unread to the front first. It returns io.EOF
// when the source has ended and nothing was added, and the source's error when it failed.
func (p *Parser) fill() error {
	if p.r > 0 {
		p.w = copy(p.buf, p.buf[p.r:p.w])
		p.r = 0
	}
	if p.eof {
		return io.EOF
	}
	if p.err != nil {
		return p.err
	}
	for range 8 {
		if p.w == len(p.buf) {
			return errNoProgress
		}
		n, err := p.src.Fill(p.buf[p.w:])
		p.w += n
		if err != nil {
			if err == io.EOF {
				p.eof = true
				if n == 0 {
					return io.EOF
				}
				return nil
			}
			p.err = err
			if n == 0 {
				return err
			}
			return nil
		}
		if n > 0 {
			return nil
		}
	}
	return errNoProgress
}

// need makes sure the window holds at least n unread bytes, or says why it cannot.
func (p *Parser) need(n int) error {
	for p.w-p.r < n {
		if err := p.fill(); err != nil {
			if err == io.EOF {
				return ErrTruncated
			}
			return err
		}
	}
	return nil
}

// Next moves to the next part, discarding what is left of the current one, and returns its
// header. It returns io.EOF after the closing delimiter.
func (p *Parser) Next() (Head, error) {
	var h Head
	for {
		switch p.st {
		case sEnd:
			return h, io.EOF
		case sBody:
			if err := p.skipBody(); err != nil {
				return h, err
			}
		case sPreamble:
			if err := p.findFirst(); err != nil {
				return h, err
			}
		case sAfter:
			if err := p.need(2); err != nil {
				return h, err
			}
			two := p.buf[p.r : p.r+2]
			switch {
			case two[0] == '-' && two[1] == '-':
				p.r += 2
				p.st = sEnd
				return h, io.EOF
			case two[0] == '\r' && two[1] == '\n':
				p.r += 2
				if p.parts >= p.maxParts {
					return h, ErrTooManyParts
				}
				p.parts++
				return p.header()
			}
			return h, ErrMalformed
		}
	}
}

type tail uint8

const (
	tailData  tail = iota // not a delimiter: the bytes only start like one
	tailShort             // more bytes are needed to tell
	tailDelim             // a delimiter: "--", or the CRLF after any padding, follows
	tailOver              // more than MaxPadding bytes of padding
)

// delimTail looks at what follows "--boundary" and says whether it was a delimiter. For one, pad
// is the transport padding to skip to reach its "--" or CRLF.
func delimTail(b []byte) (t tail, pad int) {
	if len(b) >= 2 && b[0] == '-' && b[1] == '-' {
		return tailDelim, 0
	}
	if len(b) == 1 && b[0] == '-' {
		return tailShort, 0
	}
	i := 0
	for i < len(b) && (b[i] == ' ' || b[i] == '\t') {
		i++
		if i > MaxPadding {
			return tailOver, 0
		}
	}
	switch {
	case i == len(b):
		return tailShort, 0
	case b[i] != '\r':
		return tailData, 0
	case i+1 == len(b):
		return tailShort, 0
	case b[i+1] == '\n':
		return tailDelim, i
	}
	return tailData, 0
}

// findFirst skips the preamble up to and including the first delimiter. A preamble line that only
// starts like the delimiter ("--abcdef" for the boundary "abc") is preamble.
func (p *Parser) findFirst() error {
	dash := p.delim[2:p.dlen]
	for {
		avail := p.buf[p.r:p.w]
		i, n := -1, 0 // where a candidate starts in avail, and its length
		if p.first && len(avail) >= len(dash) {
			if bytes.HasPrefix(avail, dash) {
				i, n = 0, len(dash)
			} else {
				p.first = false
			}
		}
		if i < 0 {
			if i = bytes.Index(avail, p.delim[:p.dlen]); i >= 0 {
				p.first = false
				n = p.dlen
			}
		}
		if i >= 0 {
			switch t, pad := delimTail(avail[i+n:]); t {
			case tailDelim:
				p.first = false
				p.r += i + n + pad
				p.st = sAfter
				return nil
			case tailOver:
				return ErrMalformed
			case tailData:
				p.first = false
				p.r += i + 1
				continue
			}
			p.r += i // keep the candidate and read on
		} else if !p.first && len(avail) > p.dlen-1 {
			p.r += len(avail) - (p.dlen - 1)
		}
		if err := p.fill(); err != nil {
			if err == io.EOF {
				return ErrTruncated
			}
			return err
		}
	}
}

// header parses the header block that starts at p.r, after the delimiter line.
func (p *Parser) header() (Head, error) {
	var h Head
	// An empty header block is a bare CRLF.
	if err := p.need(2); err != nil {
		return h, err
	}
	if p.buf[p.r] == '\r' && p.buf[p.r+1] == '\n' {
		p.r += 2
		p.st = sBody
		return h, ErrNoName
	}
	for {
		avail := p.buf[p.r:p.w]
		if i := bytes.Index(avail, []byte("\r\n\r\n")); i >= 0 {
			if i > MaxHeaderBytes {
				return h, ErrHeaderTooLarge
			}
			block := p.buf[p.r : p.r+i]
			p.r += i + 4
			p.st = sBody
			return parseHeader(block)
		}
		// A block of MaxHeaderBytes and its terminator fit in MaxHeaderBytes+4: with that much
		// read and no terminator, the block is over the limit.
		if len(avail) >= MaxHeaderBytes+4 {
			return h, ErrHeaderTooLarge
		}
		if err := p.fill(); err != nil {
			if err == io.EOF {
				return h, ErrTruncated
			}
			return h, err
		}
	}
}

func parseHeader(block []byte) (Head, error) {
	var h Head
	var haveDisp, haveType bool
	fields := 0
	for len(block) > 0 {
		line := block
		if i := bytes.Index(block, []byte("\r\n")); i >= 0 {
			line, block = block[:i], block[i+2:]
		} else {
			block = nil
		}
		fields++
		if fields > MaxHeaderFields {
			return h, ErrTooManyFields
		}
		c := bytes.IndexByte(line, ':')
		// A line with a leading space (a folded header) has no token before its ':' either.
		if c <= 0 || !isToken(line[:c]) || hasCtl(line[c+1:]) {
			return h, ErrBadPartHeader
		}
		name, val := line[:c], trimOWS(line[c+1:])
		switch {
		case equalFold(name, "content-disposition"):
			if haveDisp {
				return h, ErrMalformed
			}
			haveDisp = true
			if err := parseDisposition(val, &h); err != nil {
				return h, err
			}
		case equalFold(name, "content-type"):
			if haveType {
				return h, ErrMalformed
			}
			haveType = true
			h.ContentType = val
		}
	}
	if !haveDisp || h.Name == nil {
		return h, ErrNoName
	}
	return h, nil
}

// parseDisposition reads `form-data; name="x"; filename="y"`. Quoted values are unescaped in
// place (the header block is ours and parsed once). It returns ErrNoName when the type is not
// form-data or there is no name, and ErrBadDisposition when the parameters cannot be read one way.
func parseDisposition(v []byte, h *Head) error {
	typ, rest := splitType(v)
	if !equalFold(typ, "form-data") {
		return ErrNoName
	}
	var seenFileName, seenExtFileName bool
	var extFileName []byte
	for {
		key, val, escaped, tail, ok := nextParam(rest)
		if !ok {
			return ErrBadDisposition
		}
		if key == nil {
			break
		}
		rest = tail
		if escaped {
			val = unescape(val[:0], val)
		}
		switch {
		case equalFold(key, "name"):
			if h.Name != nil {
				return ErrBadDisposition
			}
			h.Name = val // never nil: it is a view of the block, empty or not
		case equalFold(key, "filename"):
			if seenFileName {
				return ErrBadDisposition
			}
			seenFileName = true
			if !seenExtFileName {
				h.FileName, h.HasFileName = val, true
			}
		case equalFold(key, "filename*"):
			if seenExtFileName {
				return ErrBadDisposition
			}
			dec, ok := decodeRFC5987(val)
			if !ok {
				return ErrBadDisposition
			}
			seenExtFileName = true
			extFileName = dec
			h.FileName, h.HasFileName = extFileName, true
		}
	}
	if h.Name == nil {
		return ErrNoName
	}
	return nil
}

// decodeRFC5987 decodes an RFC 5987 / RFC 8187 ext-value (charset'language'value-chars) in place.
// Only UTF-8 is accepted (RFC 8187 §3.2).
func decodeRFC5987(v []byte) ([]byte, bool) {
	q1 := bytes.IndexByte(v, '\'')
	if q1 < 0 {
		return nil, false
	}
	charset := v[:q1]
	if !equalFold(charset, "utf-8") && !equalFold(charset, "utf8") {
		return nil, false
	}
	rest := v[q1+1:]
	q2 := bytes.IndexByte(rest, '\'')
	if q2 < 0 {
		return nil, false
	}
	enc := rest[q2+1:]
	out := enc[:0]
	for i := 0; i < len(enc); i++ {
		if enc[i] == '%' {
			if i+2 >= len(enc) {
				return nil, false
			}
			hi, ok1 := unhex(enc[i+1])
			lo, ok2 := unhex(enc[i+2])
			if !ok1 || !ok2 {
				return nil, false
			}
			out = append(out, hi<<4|lo)
			i += 2
			continue
		}
		out = append(out, enc[i])
	}
	return out, true
}

func unhex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// splitType splits a header value into what is before its first ';', trimmed, and the parameters
// from that ';' on.
func splitType(v []byte) (typ, params []byte) {
	i := bytes.IndexByte(v, ';')
	if i < 0 {
		i = len(v)
	}
	return trimOWS(v[:i]), v[i:]
}

// nextParam reads the next `; key=value` of s, which is "" or starts at a ';' (empty parameters,
// as in ";;" or a trailing ';', are skipped). A nil key with ok means there are no more. val is a
// view of s; when escaped, it is what stands between the quotes and still holds its backslashes.
// rest is "" or starts at a ';'. ok is false for anything else: no ';' before a parameter, a key
// that is not a token, no '=', an unterminated quoted string, or an unquoted value with a space,
// a tab or a quote in it. s is never written.
func nextParam(s []byte) (key, val []byte, escaped bool, rest []byte, ok bool) {
	s = trimOWS(s)
	if len(s) == 0 {
		return nil, nil, false, nil, true
	}
	if s[0] != ';' {
		return nil, nil, false, nil, false
	}
	for len(s) > 0 && (s[0] == ';' || s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	if len(s) == 0 {
		return nil, nil, false, nil, true
	}
	eq := bytes.IndexByte(s, '=')
	if eq <= 0 {
		return nil, nil, false, nil, false
	}
	key = trimOWS(s[:eq])
	if !isToken(key) {
		return nil, nil, false, nil, false
	}
	s = trimOWS(s[eq+1:])
	if len(s) > 0 && s[0] == '"' {
		for i := 1; i < len(s); i++ {
			switch s[i] {
			case '"':
				rest = trimOWS(s[i+1:])
				if len(rest) > 0 && rest[0] != ';' {
					return nil, nil, false, nil, false
				}
				return key, s[1:i], escaped, rest, true
			case '\\':
				escaped = true
				i++
			}
		}
		return nil, nil, false, nil, false
	}
	end := bytes.IndexByte(s, ';')
	if end < 0 {
		end = len(s)
	}
	val = trimOWS(s[:end])
	if bytes.ContainsAny(val, " \t\"") {
		return nil, nil, false, nil, false
	}
	return key, val, false, s[end:], true
}

// unescape appends to dst the inside of a quoted string with each backslash escape resolved. dst
// may be src[:0]: the result is never longer than what was read.
func unescape(dst, src []byte) []byte {
	for i := 0; i < len(src); i++ {
		if src[i] == '\\' && i+1 < len(src) {
			i++
		}
		dst = append(dst, src[i])
	}
	return dst
}

// trimOWS trims the whitespace of HTTP, which is the space and the tab only.
func trimOWS(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\t') {
		b = b[1:]
	}
	for len(b) > 0 && (b[len(b)-1] == ' ' || b[len(b)-1] == '\t') {
		b = b[:len(b)-1]
	}
	return b
}

// isToken reports whether b is a token of RFC 9110 section 5.6.2.
func isToken(b []byte) bool {
	for _, c := range b {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return len(b) > 0
}

// hasCtl reports whether a header line's value holds a CR, an LF or a NUL.
func hasCtl(b []byte) bool {
	return bytes.IndexByte(b, '\r') >= 0 || bytes.IndexByte(b, '\n') >= 0 || bytes.IndexByte(b, 0) >= 0
}

func equalFold(b []byte, lower string) bool {
	if len(b) != len(lower) {
		return false
	}
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

// skipBody discards the rest of the current part without copying bytes out of the window.
func (p *Parser) skipBody() error {
	d := p.delim[:p.dlen]
	for p.st == sBody {
		avail := p.buf[p.r:p.w]
		i := bytes.Index(avail, d)
		switch {
		case i > 0:
			p.r += i
			continue
		case i == 0:
			switch t, pad := delimTail(avail[p.dlen:]); t {
			case tailShort:
				if err := p.need(len(avail) + 1); err != nil {
					return err
				}
				continue
			case tailDelim:
				p.r += p.dlen + pad
				p.st = sAfter
				return nil
			case tailOver:
				return ErrMalformed
			}
			// "\r\n--boundary" followed by more boundary characters is data.
			p.r++
			continue
		}
		if safe := len(avail) - (p.dlen - 1); safe > 0 {
			p.r += safe
			continue
		}
		if err := p.fill(); err != nil {
			if err == io.EOF {
				return ErrTruncated
			}
			return err
		}
	}
	return nil
}

// Read reads the current part's body into b. It returns io.EOF at the part's end, and
// ErrTruncated when the body ends before the next delimiter.
func (p *Parser) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	d := p.delim[:p.dlen]
	for {
		if p.st != sBody {
			return 0, io.EOF
		}
		avail := p.buf[p.r:p.w]
		// Only scan far enough to decide up to len(b) bytes: any delimiter starting at or past
		// len(b) cannot shorten this Read.
		scan := avail
		if lim := len(b) + p.dlen - 1; len(scan) > lim {
			scan = scan[:lim]
		}
		i := bytes.Index(scan, d)
		switch {
		case i > 0:
			n := copy(b, avail[:i])
			p.r += n
			return n, nil
		case i == 0:
			switch t, pad := delimTail(avail[p.dlen:]); t {
			case tailShort:
				if err := p.need(len(avail) + 1); err != nil {
					return 0, err
				}
				continue
			case tailDelim:
				p.r += p.dlen + pad
				p.st = sAfter
				return 0, io.EOF
			case tailOver:
				return 0, ErrMalformed
			}
			// "\r\n--boundary" followed by more boundary characters is data.
			b[0] = '\r'
			p.r++
			return 1, nil
		}
		if safe := len(scan) - (p.dlen - 1); safe > 0 {
			n := copy(b, avail[:safe])
			p.r += n
			return n, nil
		}
		if err := p.fill(); err != nil {
			if err == io.EOF {
				return 0, ErrTruncated
			}
			return 0, err
		}
	}
}

// ParseContentType reads a Content-Type value for a multipart/form-data body and returns its
// boundary. It returns ErrNotMultipart when the type is another one, and ErrBadBoundary when the
// boundary is missing or cannot be one, or the parameters cannot be read one way. v is the live
// header of a request and is never written: the boundary is a view of v, or a copy when it was
// quoted with a backslash.
func ParseContentType(v []byte) ([]byte, error) {
	typ, rest := splitType(v)
	if !equalFold(typ, "multipart/form-data") {
		return nil, ErrNotMultipart
	}
	var boundary []byte
	for {
		key, val, escaped, tail, ok := nextParam(rest)
		if !ok {
			return nil, ErrBadBoundary
		}
		if key == nil {
			break
		}
		rest = tail
		if equalFold(key, "boundary") {
			if boundary != nil {
				return nil, ErrBadBoundary
			}
			if escaped {
				val = unescape(make([]byte, 0, len(val)), val)
			}
			boundary = val
		}
	}
	if !validBoundary(boundary) {
		return nil, ErrBadBoundary
	}
	return boundary, nil
}
