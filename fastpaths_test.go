package bites

import "testing"

func TestTheTwoSwitchesOnAMethodAgreeForEveryStandardMethodAndAnExtension(t *testing.T) {
	for i, m := range stdMethods {
		if got := methodIndex(m); got != i {
			t.Fatalf("methodIndex(%q) = %d, want %d", m, got, i)
		}
		if got := methodIndexOf([]byte(m)); got != i {
			t.Fatalf("methodIndexOf(%q) = %d, want %d", m, got, i)
		}
	}
	for _, m := range []string{"", "get", "PROPFIND"} {
		if methodIndex(m) != -1 || methodIndexOf([]byte(m)) != -1 {
			t.Fatalf("%q is no standard method, want -1 from both", m)
		}
	}
}

func TestAFileHeaderIsClassedByItsNameInAnyCaseTheWayTheEngineOwnsIt(t *testing.T) {
	for want, names := range map[int][]string{
		hdrOwned:   {"Content-Length", "transfer-ENCODING", "CONNECTION", "Date", "content-range"},
		hdrKeep:    {"Cache-Control", "content-LOCATION", "Expires", "VARY", "ETag", "last-modified"},
		hdrContent: {"Content-Type", "CONTENT-TYPE"},
		hdrWrite:   {"X-Custom", "Content-Disposition", "Accept-Ranges", "Content-Typ", "Datee", ""},
	} {
		for _, n := range names {
			if got := fileHeaderClass(n); got != want {
				t.Errorf("fileHeaderClass(%q) = %d, want %d", n, got, want)
			}
		}
	}
}
