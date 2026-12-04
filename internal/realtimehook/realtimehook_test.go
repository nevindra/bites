package realtimehook

import (
	"testing"
	"unsafe"
)

func TestATextEventPutsEachLineOfTheTextInItsOwnDataField(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"hello", "data: hello\n\n"},
		{"", "data: \n\n"},
		{"a\nb", "data: a\ndata: b\n\n"},
		{"a\r\nb", "data: a\ndata: b\n\n"},
		{"a\rb\n", "data: a\ndata: b\ndata: \n\n"},
	} {
		e := &Events{Text: true}
		got, err := e.Frame(unsafe.Pointer(&tc.in))
		if err != nil || string(got) != tc.want {
			t.Errorf("%q framed as %q (%v), want %q", tc.in, got, err, tc.want)
		}
	}
}
