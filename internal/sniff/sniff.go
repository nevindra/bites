// Package sniff names the media type of a file from its first bytes (ADR 0044).
//
// It is a narrow form of the table in the WHATWG MIME Sniffing Standard
// (https://mimesniff.spec.whatwg.org/), the table net/http.DetectContentType follows, which the core
// cannot import (ADR 0019). Only the signatures of the types an upload commonly is are kept, each
// written from the standard's byte patterns; the standard's rules for HTML, XML, scripts and
// fonts are left out on purpose: a file that is text is text/plain, so a file a browser would run
// is never told apart from one it would show, and SVG is never an image here. The answer never
// carries a parameter (no charset).
//
// A container is named only when its own header says which one it is: a WebP has a VP8 chunk
// after "RIFF....WEBP", a WebM declares the DocType "webm" (any other EBML, a Matroska file
// included, is not one), and an ISO base media file has a well formed ftyp box with a brand this
// package knows. A container it cannot name is Binary.
package sniff

import (
	"encoding/binary"
	"math/bits"
	"strings"
)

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
	case hasPrefix(b, "RIFF") && len(b) >= 14 && string(b[8:14]) == "WEBPVP":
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
	case isWebM(b):
		return "video/webm"
	case hasPrefix(b, "ID3"), len(b) >= 2 && b[0] == 0xff && (b[1] == 0xfb || b[1] == 0xf3 || b[1] == 0xf2):
		return "audio/mpeg"
	}
	if t := ftyp(b); t != "" {
		return t
	}
	if isText(b) {
		return "text/plain"
	}
	return Binary
}

// ftyp names an ISO base media file (MP4, AVIF and HEIC share the container) by the brands of its
// first box, or "" when b does not start with a whole ftyp box or no brand of it is known. The box
// is checked as the standard's MP4 signature does (WHATWG MIME Sniffing, "matches the signature
// for MP4"): its size is a multiple of 4, at least the 16 bytes a major brand and a version take,
// and inside b, so that four letters of text before "ftyp" are not a file of that type.
//
// The major brand decides when it is known. When it is mif1 or msf1 (the HEIF image brands, which
// an AVIF also uses) or unknown, the compatible brands decide: AVIF first, then HEIC, then MP4.
func ftyp(b []byte) string {
	if len(b) < 16 || string(b[4:8]) != "ftyp" {
		return ""
	}
	size := binary.BigEndian.Uint32(b)
	if size < 16 || size%4 != 0 || size > uint32(len(b)) {
		return ""
	}
	major := brandType(b[8:12])
	heif := string(b[8:12]) == "mif1" || string(b[8:12]) == "msf1"
	if major != "" && !heif {
		return major
	}
	var heic, mp4 bool
	// b[12:16] is the minor version, not a brand.
	for i := 16; i < int(size); i += 4 {
		switch brandType(b[i : i+4]) {
		case "image/avif":
			return "image/avif"
		case "image/heic":
			heic = true
		case "video/mp4":
			mp4 = true
		}
	}
	switch {
	case heif || heic:
		return "image/heic"
	case mp4:
		return "video/mp4"
	}
	return ""
}

// brandType is the type a four byte brand of an ftyp box stands for, or "" for a brand that is not
// one of the three: QuickTime ("qt  "), JPEG 2000 ("jp2 ") and the rest are not MP4.
func brandType(brand []byte) string {
	switch string(brand) {
	case "avif", "avis":
		return "image/avif"
	case "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1":
		return "image/heic"
	case "isom", "iso2", "iso3", "iso4", "iso5", "iso6", "iso7", "iso8", "iso9",
		"avc1", "dash", "msdh", "msix", "cmfc", "cmf2", "MSNV",
		"M4V ", "M4VH", "M4VP", "M4A ", "M4B ", "M4P ", "F4V ", "f4v ":
		return "video/mp4"
	}
	if string(brand[:3]) == "mp4" {
		return "video/mp4"
	}
	return ""
}

// isWebM reports whether b is an EBML file whose DocType is "webm", as the standard's WebM
// signature does: the DocType element (0x42 0x82) is looked for in the first bytes of the header,
// and its value may be padded with zeros.
func isWebM(b []byte) bool {
	if !hasPrefix(b, "\x1a\x45\xdf\xa3") {
		return false
	}
	for i := 4; i < 38 && i+2 < len(b); i++ {
		if b[i] != 0x42 || b[i+1] != 0x82 {
			continue
		}
		// The element's size is a variable length integer: the zeros before the first set bit of
		// its first byte count the bytes that follow it.
		v := i + 2 + bits.LeadingZeros8(b[i+2]) + 1
		for v < len(b) && b[v] == 0 {
			v++
		}
		if v < len(b) && hasPrefix(b[v:], "webm") {
			return true
		}
	}
	return false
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
