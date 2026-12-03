package wire

import (
	"crypto/rand"
	"strings"
	"testing"
	"unsafe"
	"uuid"
)

func TestTheReferenceULIDReadsAsTheMillisecondItNamesAndWritesBackAsItWasRead(t *testing.T) {
	const ref = "01ARZ3NDEKTSV4RRFFQ69G5FAV" // the example of the ULID specification: 1469922850259 ms
	u, err := ParseULID(ref)
	if err != nil {
		t.Fatal(err)
	}
	ms := int64(u[0])<<40 | int64(u[1])<<32 | int64(u[2])<<24 | int64(u[3])<<16 | int64(u[4])<<8 | int64(u[5])
	if ms != 1469922850259 {
		t.Fatalf("%s holds %d ms, want 1469922850259", ref, ms)
	}
	if got := u.String(); got != ref {
		t.Fatalf("String() = %s, want %s", got, ref)
	}
	if lower, err := ParseULID(strings.ToLower(ref)); err != nil || lower != u {
		t.Fatalf("the lower case text read as %v, %v, want the same ULID", lower, err)
	}
}

func TestAnyULIDWritesAndReadsBackToItself(t *testing.T) {
	for range 2000 {
		var u ULID
		rand.Read(u[:])
		s := u.String()
		got, err := ParseULID(s)
		if err != nil || got != u || len(s) != ULIDLen {
			t.Fatalf("%x wrote %q and read back %x, %v", u[:], s, got[:], err)
		}
	}
	if (ULID{}).String() != strings.Repeat("0", 26) || !(ULID{}).IsZero() {
		t.Fatal("the zero ULID is not 26 zeros")
	}
	var max ULID
	for i := range max {
		max[i] = 0xff
	}
	if max.String() != "7ZZZZZZZZZZZZZZZZZZZZZZZZZ" {
		t.Fatalf("the greatest ULID is %s, want 7ZZZZZZZZZZZZZZZZZZZZZZZZZ", max)
	}
}

func TestATextThatIsNotAULIDIsRefused(t *testing.T) {
	for name, s := range map[string]string{
		"empty":                  "",
		"25 characters":          "01ARZ3NDEKTSV4RRFFQ69G5FA",
		"27 characters":          "01ARZ3NDEKTSV4RRFFQ69G5FAVV",
		"an I":                   "01ARZ3NDEKTSV4RRFFQ69G5FAI",
		"an L":                   "01ARZ3NDEKTSV4RRFFQ69G5FAL",
		"an O":                   "01ARZ3NDEKTSV4RRFFQ69G5FAO",
		"a U":                    "01ARZ3NDEKTSV4RRFFQ69G5FAU",
		"a first character of 8": "81ARZ3NDEKTSV4RRFFQ69G5FAV",
		"a hyphen":               "01ARZ3NDEKTSV4RR-FQ69G5FAV",
		"a uuid":                 "0194f5a2-7c3e-7b1d-9a4e-5c6d7e8f9a0b",
		"a multibyte character":  "01ARZ3NDEKTSV4RRFFQ69G5FAé",
	} {
		if _, err := ParseULID(s); err != ErrInvalidULID {
			t.Errorf("%s (%q) read as a ULID: %v", name, s, err)
		}
		var u ULID
		if err := decodeULID(unsafe.Pointer(&u), s); err != errULID {
			t.Errorf("%s: decodeULID = %v, want the text decoder's sentence", name, err)
		}
	}
}

func TestAULIDIsStoredAsUUIDTextAndReadFromBytesAndFromEitherText(t *testing.T) {
	u, _ := ParseULID("01ARZ3NDEKTSV4RRFFQ69G5FAV")
	v, err := u.Value()
	if err != nil || v != uuid.UUID(u).String() {
		t.Fatalf("Value() = %v, %v", v, err)
	}
	for name, src := range map[string]any{
		"16 bytes":           u[:],
		"an array":           [16]byte(u),
		"uuid text":          uuid.UUID(u).String(),
		"ULID text":          u.String(),
		"bytes of uuid text": []byte(uuid.UUID(u).String()),
	} {
		var got ULID
		if err := got.Scan(src); err != nil || got != u {
			t.Errorf("Scan of %s = %v, %v", name, got, err)
		}
	}
	var got ULID
	for name, src := range map[string]any{"NULL": nil, "an int": 7, "bad text": "nope"} {
		if err := got.Scan(src); err == nil {
			t.Errorf("Scan of %s succeeded", name)
		}
	}
}

func TestDecodingAULIDFromTextAllocatesNothing(t *testing.T) {
	var u ULID
	s := string([]byte("01ARZ3NDEKTSV4RRFFQ69G5FAV"))
	if got := testing.AllocsPerRun(1000, func() { decodeULID(unsafe.Pointer(&u), s) }); got != 0 {
		t.Fatalf("allocs = %v, want 0", got)
	}
}
