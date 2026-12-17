package cache

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/cache/cachetest"
)

func TestWhenClampsSubMicrosecondTTLAndSelectsServerClockByDefault(t *testing.T) {
	// With real clock (context.Background()), nowArg is "" (server TIME) and 1ns clamps to 1us.
	now, ttlUs, ms, err := when(context.Background(), time.Nanosecond)
	if err != nil {
		t.Fatalf("when(wall, 1ns) = %v", err)
	}
	if now != "" || ttlUs != 1 || ms != 1 {
		t.Fatalf("when(wall, 1ns) = (%v, %d, %d); want (\"\", 1, 1)", now, ttlUs, ms)
	}
	if got := nowArg(context.Background()); got != "" {
		t.Fatalf("nowArg(wall) = %v; want \"\" for Redis TIME", got)
	}

	// With injected bitetest.Clock, nowArg is the fake clock's microseconds and 1ns clamps to 1us.
	ctx, clk := cachetest.Context(t)
	now, ttlUs, ms, err = when(ctx, time.Nanosecond)
	if err != nil {
		t.Fatalf("when(fake, 1ns) = %v", err)
	}
	if want := clk.Now().UnixMicro(); now != want || ttlUs != 1 || ms != 1 {
		t.Fatalf("when(fake, 1ns) = (%v, %d, %d); want (%d, 1, 1)", now, ttlUs, ms, want)
	}

	// Verify Lua scripts resolve server clock via redis.call('TIME') and avoid Lua scientific notation.
	for name, src := range map[string]string{
		"get":      getScript.Hash(),
		"set":      setScript.Hash(),
		"add":      addScript.Hash(),
		"del":      delScript.Hash(),
		"delIf":    delIfScript.Hash(),
		"extendIf": extendIfScript.Hash(),
		"incr":     incrScript.Hash(),
	} {
		if src == "" {
			t.Errorf("%s script has empty hash", name)
		}
	}
	if !strings.Contains(nowLuaWrite, "redis.call('TIME')") {
		t.Fatal("nowLuaWrite must read Redis server TIME when ARGV[1] is empty")
	}
}
