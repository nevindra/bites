// Command redis-script-oom shows which Lua scripts a Redis or Valkey over its maxmemory with the
// policy noeviction still lets write: a script with no shebang, one with "#!lua" and no flag, and
// one with "#!lua flags=allow-oom". It fills the server until a SET is refused with OOM, then runs
// each script once and prints what the server answered.
//
//	docker run --rm -d --name oom -p 127.0.0.1:56396:6379 redis:7 --maxmemory 3mb --maxmemory-policy noeviction
//	go run . -addr 127.0.0.1:56396
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/redis/go-redis/v9"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:56396", "a Redis or Valkey with a small maxmemory and maxmemory-policy noeviction, which this program fills")
	flag.Parse()
	ctx := context.Background()
	c := redis.NewClient(&redis.Options{Addr: *addr})
	defer c.Close()
	info := c.Info(ctx, "server", "memory").Val()
	for _, l := range strings.Split(info, "\r\n") {
		if strings.HasPrefix(l, "redis_version:") || strings.HasPrefix(l, "valkey_version:") || strings.HasPrefix(l, "maxmemory:") || strings.HasPrefix(l, "maxmemory_policy:") {
			fmt.Println(l)
		}
	}
	big := strings.Repeat("x", 100_000)
	for i := 0; ; i++ {
		if err := c.Set(ctx, fmt.Sprint("fill", i), big, 0).Err(); err != nil {
			fmt.Printf("SET refused after %d values: %v\n", i, err)
			break
		}
		if i > 100_000 {
			fmt.Println("the server never refused a SET: give it a small maxmemory and maxmemory-policy noeviction")
			os.Exit(1)
		}
	}
	// The server may free memory once the refused SET is over and be back under its limit, so the
	// limit is lowered under what is used: every write is then over it.
	used := c.MemoryUsage(ctx, "fill0").Val()
	if err := c.ConfigSet(ctx, "maxmemory", fmt.Sprint(used)).Err(); err != nil {
		fmt.Println("CONFIG SET maxmemory:", err)
	}
	fmt.Printf("a plain SET with maxmemory lowered to %d: %v\n", used, c.Set(ctx, "probe:plain", "1", 0).Err())
	for _, s := range []struct{ name, src string }{
		{"no shebang", "redis.call('SET', KEYS[1], '1') return 1"},
		{"no shebang, DEL first", "redis.call('DEL', KEYS[1]) redis.call('SET', KEYS[1], '1') return 1"},
		{"#!lua", "#!lua\nredis.call('SET', KEYS[1], '1') return 1"},
		{"#!lua flags=allow-oom", "#!lua flags=allow-oom\nredis.call('SET', KEYS[1], '1') return 1"},
	} {
		err := redis.NewScript(s.src).Run(ctx, c, []string{"probe:" + s.name}).Err()
		if err == nil {
			fmt.Printf("%-24s wrote\n", s.name)
		} else {
			fmt.Printf("%-24s refused: %v\n", s.name, err)
		}
		fmt.Printf("%-24s then a plain SET: %v\n", "", c.Set(ctx, "probe:after "+s.name, "1", 0).Err())
	}
}
