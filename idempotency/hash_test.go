package idempotency

import (
	"bytes"
	"strings"
	"testing"
)

func TestAFieldIsItsLengthThenItsBytesWhateverThePrefixHolds(t *testing.T) {
	got := appendField([]byte("x"), strings.Repeat("a", 200))
	want := append([]byte{'x', 0xc8, 0x01}, strings.Repeat("a", 200)...)
	if !bytes.Equal(got, want) {
		t.Fatalf("appendField = %x, want %x", got, want)
	}
	if h := hexOf([]byte{0x00, 0xab, 0xff}); h != "00abff" {
		t.Fatalf("hexOf = %q, want 00abff", h)
	}
}
