package idempotency

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"testing"

	"github.com/nevindra/bites/idempotency"
	"github.com/redis/go-redis/v9"
)

func TestCheckLoadsTheThreeScriptsSoAServerThatCannotReadThemStopsTheStart(t *testing.T) {
	u := os.Getenv("BITES_REDIS_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_REDIS_URL names no Redis or Valkey, so this test that needs one is skipped; for example BITES_REDIS_URL=redis://127.0.0.1:56379/0")
		}
		t.Skip("BITES_REDIS_URL names no Redis or Valkey, so this test that needs one is skipped; for example BITES_REDIS_URL=redis://127.0.0.1:56379/0")
	}
	o, err := redis.ParseURL(u)
	if err != nil {
		t.Fatal(err)
	}
	c := redis.NewClient(o)
	defer c.Close()
	ctx := context.Background()
	if err := c.ScriptFlush(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	st := NewWith(c, Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := st.Check(ctx); err != nil {
		t.Fatalf("Check = %v", err)
	}
	loaded, err := c.ScriptExists(ctx, claimScript.Hash(), completeScript.Hash(), releaseScript.Hash()).Result()
	if err != nil || len(loaded) != 3 || !loaded[0] || !loaded[1] || !loaded[2] {
		t.Fatalf("SCRIPT EXISTS after Check = %v, %v; want the three scripts loaded", loaded, err)
	}
}

func TestAServerMayEvictAClaimOnlyWithAMaxmemoryAndAPolicyOtherThanNoeviction(t *testing.T) {
	info := func(max, policy string) string {
		return "# Memory\r\nused_memory:1024\r\nmaxmemory:" + max + "\r\nmaxmemory_human:100.00M\r\nmaxmemory_policy:" + policy + "\r\n"
	}
	for _, c := range []struct {
		max, policy string
		evicts      bool
	}{
		{"104857600", "allkeys-lru", true},
		{"104857600", "volatile-lru", true},
		{"104857600", "noeviction", false},
		{"0", "allkeys-lru", false},
	} {
		limit, policy, evicts := memoryPolicy(info(c.max, c.policy))
		if limit != c.max || policy != c.policy || evicts != c.evicts {
			t.Errorf("memoryPolicy(maxmemory %s, %s) = (%q, %q, %v); want evicts %v", c.max, c.policy, limit, policy, evicts, c.evicts)
		}
	}
	if _, _, evicts := memoryPolicy(""); evicts {
		t.Error("an INFO with neither field was taken for a server that evicts")
	}
}

func TestAServerOutOfMemoryIsAStoreThatIsFullAndAnyOtherErrorIsNot(t *testing.T) {
	for _, text := range []string{
		"OOM command not allowed when used memory > 'maxmemory'.",
		"ERR Error running script (call to f_abc): @user_script:1: OOM command not allowed when used memory > 'maxmemory'.",
	} {
		oom := errors.New(text)
		if err := full(oom); !errors.Is(err, idempotency.ErrStoreFull) || !errors.Is(err, oom) {
			t.Fatalf("full(%q) = %v; want it to match ErrStoreFull and keep Redis's error", text, err)
		}
	}
	if err := full(errors.New("READONLY You can't write against a read only replica.")); errors.Is(err, idempotency.ErrStoreFull) {
		t.Fatalf("full(READONLY) = %v; want an error that is not ErrStoreFull, which is a 500", err)
	}
}

func TestAnAnswerIsDecodedAsItWasEncodedAndATruncatedOneIsRefused(t *testing.T) {
	a := idempotency.Answer{Status: 201, ContentType: "application/json", Headers: []idempotency.Header{{Name: "Location", Value: "/p/1"}, {Name: "Set-Cookie", Value: "a=1"}}, Body: []byte(`{"id":1}`)}
	b := encode(a)
	got, err := decode(b)
	if err != nil || fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", a) {
		t.Fatalf("decode(encode(a)) = %#v, %v", got, err)
	}
	for i := range len(b) {
		if _, err := decode(b[:i]); err == nil {
			t.Fatalf("decode of the first %d of %d bytes passed; want an error", i, len(b))
		}
	}
	if _, err := decode(append(b, 'x')); err == nil {
		t.Fatal("decode with a byte after the body passed; want an error")
	}
}
