package engine

import (
	"testing"
	"unsafe"
)

func TestStructSizesStayCompact(t *testing.T) {
	connSize := unsafe.Sizeof(conn{})
	wsSize := unsafe.Sizeof(WS{})
	exSize := unsafe.Sizeof(Exchange{})
	t.Logf("sizeof(conn)=%d sizeof(WS)=%d sizeof(Exchange)=%d sizeof(parkState)=%d",
		connSize, wsSize, exSize, unsafe.Sizeof(parkState{}))
	// conn holds no Exchange (moved to scratch), no time.Time idleUntil, and no serveFn closure.
	if connSize > 144 {
		t.Errorf("sizeof(conn) = %d, want <= 144", connSize)
	}
	if wsSize > 480 {
		t.Errorf("sizeof(WS) = %d, want <= 480", wsSize)
	}
}
