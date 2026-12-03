package sniff

import "testing"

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
		{"webm", "\x1a\x45\xdf\xa3\x01", "video/webm"},
		{"mp3 with a tag", "ID3\x04\x00", "audio/mpeg"},
		{"mp4", "\x00\x00\x00\x18ftypmp42", "video/mp4"},
		{"avif", "\x00\x00\x00\x18ftypavif", "image/avif"},
		{"heic", "\x00\x00\x00\x18ftypheic", "image/heic"},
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
	for _, in := range []string{"\x89PNG\r\n\x1a\n", "\xff\xd8\xff", "GIF89a", "x", "\x00", "RIFF\x00\x00\x00\x00WEBP", "\x00\x00\x00\x18ftypavif", "\x00\x00\x00\x18ftypisom"} {
		if got := Detect([]byte(in)); !Known(got) {
			t.Errorf("%s is returned and not listed", got)
		}
	}
}
