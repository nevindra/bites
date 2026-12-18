package engine

import (
	"testing"
	"unsafe"
)

func TestStructSizesStayCompact(t *testing.T) {
	connSize := unsafe.Sizeof(conn{})
	wsSize := unsafe.Sizeof(WS{})
	exSize := unsafe.Sizeof(Exchange{})
	psSize := unsafe.Sizeof(parkState{})
	t.Logf("sizeof(conn)=%d sizeof(WS)=%d sizeof(Exchange)=%d sizeof(parkState)=%d",
		connSize, wsSize, exSize, psSize)
	// conn holds no Exchange or r0/r1 (moved to scratch), no time.Time idleUntil, and no serveFn
	// closure; conn stays in the 128 B size class and parkState in the 64 B size class.
	if connSize > 128 {
		t.Errorf("sizeof(conn) = %d, want <= 128", connSize)
	}
	if psSize > 64 {
		t.Errorf("sizeof(parkState) = %d, want <= 64", psSize)
	}
	if wsSize > 480 {
		t.Errorf("sizeof(WS) = %d, want <= 480", wsSize)
	}
}
