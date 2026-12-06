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

// A field of Socket is a field of every idle WebSocket (ADR 0003): Slot, the app's count of the
// client address (ADR 0037), lands in the padding after Bin, so the struct did not grow.
func TestTheSlotOfASocketAddsNoBytesToAnIdleWebSocket(t *testing.T) {
	if got, want := unsafe.Sizeof(Socket{}), uintptr(32); got != want {
		t.Fatalf("sizeof(Socket) = %d, want %d: a new field costs every idle socket", got, want)
	}
}
