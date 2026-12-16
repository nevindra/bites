package sniff

import (
	"encoding/binary"
	"strings"
	"testing"
)

// box is an ftyp box as a file starts with it: size, "ftyp", major brand, minor version and the
// compatible brands.
func box(major string, compatible ...string) string {
	body := "ftyp" + major + "\x00\x00\x00\x00" + strings.Join(compatible, "")
	return string(binary.BigEndian.AppendUint32(nil, uint32(4+len(body)))) + body
}

// webm is the EBML header ffmpeg writes.
const webm = "\x1a\x45\xdf\xa3\x9f\x42\x86\x81\x01\x42\xf7\x81\x01\x42\xf2\x81\x04\x42\xf3\x81\x08\x42\x82\x84webm\x42\x87\x81\x04"

func TestTheFirstBytesOfAFileNameItsType(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"png", "\x89PNG\r\n\x1a\n\x00\x00", "image/png"},
		{"jpeg", "\xff\xd8\xff\xe0", "image/jpeg"},
		{"gif87", "GIF87a....", "image/gif"},
		{"gif89", "GIF89a....", "image/gif"},
		{"webp", "RIFF\x00\x00\x00\x00WEBPVP8 ", "image/webp"},
		{"wav", "RIFF\x00\x00\x00\x00WAVEfmt ", "audio/wav"},
		{"bmp", "BM\x00\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00", "image/bmp"},
		{"two letters of text are not a bitmap", "BM is a company", "text/plain"},
		{"ico", "\x00\x00\x01\x00\x01\x00", "image/x-icon"},
		{"pdf", "%PDF-1.7\n", "application/pdf"},
		{"zip, which a docx and an xlsx are", "PK\x03\x04\x14\x00", "application/zip"},
		{"gzip", "\x1f\x8b\x08\x00", "application/gzip"},
		{"ogg", "OggS\x00\x02", "application/ogg"},
		{"webm", webm, "video/webm"},
		{"mp3 with a tag", "ID3\x04\x00", "audio/mpeg"},
		{"mp4", box("mp42", "mp42", "isom"), "video/mp4"},
		{"avif", box("avif", "mif1", "miaf"), "image/avif"},
		{"heic", box("heic", "mif1", "heic"), "image/heic"},
		{"text", "name,price\nA,1\n", "text/plain"},
		{"html is text, never a type a browser would run", "<!doctype html><script>alert(1)</script>", "text/plain"},
		{"svg is text, never an image", "<svg xmlns='http://www.w3.org/2000/svg'/>", "text/plain"},
		{"a utf-8 byte order mark", "\xef\xbb\xbf\x00", "text/plain"},
		{"a binary byte", "abc\x00def", Binary},
		{"nothing", "", Binary},
	}
	for _, c := range cases {
		if got := Detect([]byte(c.in)); got != c.want {
			t.Errorf("%s: %q is %s, want %s", c.name, c.in, got, c.want)
		}
	}
}

func TestOnlyTheFirstWindowIsLookedAt(t *testing.T) {
	b := make([]byte, 0, 2*Window)
	for range Window {
		b = append(b, 'a')
	}
	b = append(b, 0)
	if got := Detect(b); got != "text/plain" {
		t.Fatalf("a binary byte past the window changed the answer: %s", got)
	}
}

func TestAnEntryMatchesATypeOrAMajor(t *testing.T) {
	for _, c := range []struct {
		entry, got string
		want       bool
	}{
		{"image/png", "image/png", true}, {"image/png", "image/jpeg", false},
		{"image/*", "image/webp", true}, {"image/*", "application/pdf", false}, {"image/*", "image", false},
	} {
		if Matches(c.entry, c.got) != c.want {
			t.Errorf("%s vs %s", c.entry, c.got)
		}
	}
}

func TestEveryTypeDetectCanReturnIsListed(t *testing.T) {
	for _, in := range []string{"\x89PNG\r\n\x1a\n", "\xff\xd8\xff", "GIF89a", "x", "\x00", "RIFF\x00\x00\x00\x00WEBPVP8 ", webm, box("avif"), box("isom"), "\xff\xfb\x90\x00"} {
		if got := Detect([]byte(in)); !Known(got) {
			t.Errorf("%s is returned and not listed", got)
		}
	}
	if got := Detect([]byte("\xff\xfb\x90\x00")); got != "audio/mpeg" {
		t.Errorf("MP3 sync frame sniffed as %s, want audio/mpeg", got)
	}
}

func TestTextWithFtypAfterFourBytesIsNotAnImageOrAVideo(t *testing.T) {
	for _, in := range []string{
		"<!--ftypavif--><script>alert(1)</script>",
		"/*  ftypavif*/alert(1)//                ",
		"<svgftypheic xmlns='http://www.w3.org/2000/svg'/>",
		"abcdftypisom and the rest of a text file",
		"    ftypmp42 and the rest of a text file",
	} {
		if got := Detect([]byte(in)); got != "text/plain" {
			t.Errorf("%q is %s, want text/plain", in, got)
		}
	}
}

func TestAnFtypBoxThatIsNotWellFormedNamesNoType(t *testing.T) {
	whole := box("avif", "mif1", "miaf")
	for name, in := range map[string]string{
		"cut before the minor version": "\x00\x00\x00\x10ftypavif",
		"size under 16":                "\x00\x00\x00\x0cftypavif\x00\x00\x00\x00",
		"size not a multiple of 4":     "\x00\x00\x00\x12ftypavif\x00\x00\x00\x00\x00\x00",
		"size past the bytes":          whole[:len(whole)-1],
		"size 0, to the end of file":   "\x00\x00\x00\x00ftypavif\x00\x00\x00\x00",
		"size 1, a 64 bit size":        "\x00\x00\x00\x01ftypavif\x00\x00\x00\x00",
		"size past the sniffed window": box("avif", strings.Repeat("miaf", Window/4)),
		"size with the top bit set":    "\x80\x00\x00\x10ftypavif\x00\x00\x00\x00",
		"ftyp not at offset 4":         "\x00" + whole,
		"a box of another type":        "\x00\x00\x00\x10moovavif\x00\x00\x00\x00",
	} {
		if got := Detect([]byte(in)); got != Binary {
			t.Errorf("%s: %q is %s, want %s", name, in, got, Binary)
		}
	}
}

func TestTheBrandsOfAnFtypBoxNameItsType(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"mif1 compatible with avif", box("mif1", "mif1", "avif", "miaf"), "image/avif"},
		{"msf1 compatible with avis", box("msf1", "msf1", "avis"), "image/avif"},
		{"mif1 compatible with heic and avif", box("mif1", "heic", "avif"), "image/avif"},
		{"mif1 compatible with heic", box("mif1", "mif1", "heic"), "image/heic"},
		{"mif1 alone", box("mif1"), "image/heic"},
		{"heic major beats a compatible avif", box("heic", "avif"), "image/heic"},
		{"isom as ffmpeg writes it", box("isom", "isom", "iso2", "avc1", "mp41"), "video/mp4"},
		{"m4v", box("M4V "), "video/mp4"},
		{"dash", box("dash"), "video/mp4"},
		{"an unknown major compatible with mp4", box("XAVC", "XAVC", "mp42", "iso2"), "video/mp4"},
		{"an unknown major compatible with avif", box("abcd", "avif"), "image/avif"},
		{"quicktime", box("qt  ", "qt  "), Binary},
		{"jpeg 2000", box("jp2 ", "jp2 "), Binary},
		{"an unknown brand", box("XXXX"), Binary},
		{"the minor version is not a brand", "\x00\x00\x00\x10ftypXXXXmp42", Binary},
		{"a brand past the box is not read", box("XXXX") + "mp42", Binary},
	} {
		if got := Detect([]byte(c.in)); got != c.want {
			t.Errorf("%s: %q is %s, want %s", c.name, c.in, got, c.want)
		}
	}
}

func TestAContainerIsNamedByWhatItsHeaderDeclares(t *testing.T) {
	ebml := "\x1a\x45\xdf\xa3\x9f"
	for _, c := range []struct{ name, in, want string }{
		{"matroska is not webm", ebml + "\x42\x82\x88matroska\x42\x87\x81\x04", Binary},
		{"the EBML magic alone", "\x1a\x45\xdf\xa3\x01", Binary},
		{"webm outside the DocType", ebml + "\x00\x00webm", Binary},
		{"a DocType with a size of two bytes", ebml + "\x42\x82\x40\x04webm", "video/webm"},
		{"a padded DocType", ebml + "\x42\x82\x86\x00\x00webm", "video/webm"},
		{"a DocType cut short", ebml + "\x42\x82\x84web", Binary},
		{"lossless webp", "RIFF\x00\x00\x00\x00WEBPVP8L", "image/webp"},
		{"extended webp", "RIFF\x00\x00\x00\x00WEBPVP8X", "image/webp"},
		{"RIFF WEBP with no VP8 chunk", "RIFF\x00\x00\x00\x00WEBPxxxx\x00", Binary},
	} {
		if got := Detect([]byte(c.in)); got != c.want {
			t.Errorf("%s: %q is %s, want %s", c.name, c.in, got, c.want)
		}
	}
}

func FuzzDetectNeverPanics(f *testing.F) {
	f.Add([]byte(box("mif1", "avif")))
	f.Add([]byte(webm))
	f.Add([]byte("\x1a\x45\xdf\xa3\x42\x82\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if got := Detect(b); !Known(got) {
			t.Fatalf("%q is %s, which is not listed", b, got)
		}
	})
}
