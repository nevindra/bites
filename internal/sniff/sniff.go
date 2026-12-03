// Package sniff names the media type of a file from its first bytes (ADR 0044).
//
// It is a narrow form of the table in the WHATWG MIME Sniffing Standard
// (https://mimesniff.spec.whatwg.org/), the table net/http.DetectContentType follows, which the core
// cannot import (ADR 0019). Only the signatures of the types an upload commonly is are kept, each
// written from the standard's byte patterns; the standard's rules for HTML, XML, scripts and
// fonts are left out on purpose: a file that is text is text/plain, so a file a browser would run
// is never told apart from one it would show, and SVG is never an image here. The answer never
// carries a parameter (no charset).
package sniff

import "strings"

// Window is the bytes Detect looks at: the standard's 512.
const Window = 512

// Binary is the type of bytes that match no signature and are not text.
const Binary = "application/octet-stream"

// Types lists every type Detect can return, in the order a message lists them.
var Types = []string{
	"image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/x-icon", "image/avif", "image/heic",
	"application/pdf", "application/zip", "application/gzip",
	"audio/mpeg", "audio/wav", "application/ogg", "video/mp4", "video/webm",
	"text/plain", Binary,
}

// Known reports whether Detect can return t.
func Known(t string) bool {
	for _, k := range Types {
		if k == t {
			return true
		}
	}
	return false
}

// KnownMajor reports whether some type Detect returns has the major type m ("image").
func KnownMajor(m string) bool {
	for _, k := range Types {
		if strings.HasPrefix(k, m+"/") {
			return true
		}
	}
	return false
}

// Detect names the media type of the first bytes of a file, at most Window of them are read. An
// empty file is Binary: text/plain needs a byte to be text.
func Detect(b []byte) string {
	if len(b) > Window {
		b = b[:Window]
	}
	switch {
	case len(b) == 0:
		return Binary
	case hasPrefix(b, "\x89PNG\r\n\x1a\n"):
		return "image/png"
	case hasPrefix(b, "\xff\xd8\xff"):
		return "image/jpeg"
	case hasPrefix(b, "GIF87a"), hasPrefix(b, "GIF89a"):
		return "image/gif"
	case hasPrefix(b, "RIFF") && len(b) >= 12 && string(b[8:12]) == "WEBP":
		return "image/webp"
	case hasPrefix(b, "RIFF") && len(b) >= 12 && string(b[8:12]) == "WAVE":
		return "audio/wav"
	case hasPrefix(b, "BM") && len(b) >= 14 && b[6] == 0 && b[7] == 0 && b[8] == 0 && b[9] == 0:
		// The two reserved words of a bitmap header are zero; "BM" alone is two letters of text.
		return "image/bmp"
	case hasPrefix(b, "\x00\x00\x01\x00"):
		return "image/x-icon"
	case hasPrefix(b, "%PDF-"):
		return "application/pdf"
	case hasPrefix(b, "PK\x03\x04"):
		return "application/zip"
	case hasPrefix(b, "\x1f\x8b\x08"):
		return "application/gzip"
	case hasPrefix(b, "OggS\x00"):
		return "application/ogg"
	case hasPrefix(b, "\x1a\x45\xdf\xa3"):
		return "video/webm"
	case hasPrefix(b, "ID3"):
		return "audio/mpeg"
	case len(b) >= 12 && string(b[4:8]) == "ftyp":
		return ftyp(string(b[8:12]))
	}
	if isText(b) {
		return "text/plain"
	}
	return Binary
}

// ftyp names an ISO base media file by its major brand: AVIF and HEIC share the container of MP4.
func ftyp(brand string) string {
	switch brand {
	case "avif", "avis":
		return "image/avif"
	case "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1":
		return "image/heic"
	}
	return "video/mp4"
}

func hasPrefix(b []byte, p string) bool { return len(b) >= len(p) && string(b[:len(p)]) == p }

// isText reports whether b has none of the bytes the standard calls binary (0x00 to 0x08, 0x0B,
// 0x0E to 0x1A and 0x1C to 0x1F), or starts with a byte order mark.
func isText(b []byte) bool {
	if hasPrefix(b, "\xef\xbb\xbf") || hasPrefix(b, "\xfe\xff") || hasPrefix(b, "\xff\xfe") {
		return true
	}
	for _, c := range b {
		if c <= 0x08 || c == 0x0B || (0x0E <= c && c <= 0x1A) || (0x1C <= c && c <= 0x1F) {
			return false
		}
	}
	return true
}

// Matches reports whether the sniffed type got is allowed by entry, a type or a "major/*".
func Matches(entry, got string) bool {
	if strings.HasSuffix(entry, "/*") {
		return strings.HasPrefix(got, entry[:len(entry)-1])
	}
	return entry == got
}
