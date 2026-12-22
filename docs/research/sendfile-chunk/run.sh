#!/bin/sh
# Builds the server with 64 KiB sendfile chunks (the tree as it is) and with 256 KiB ones (an
# overlay of internal/engine/stream.go), then runs them interleaved. Linux, from this folder.
set -eu
tmp=$(mktemp -d)
trap 'kill "${pid:-}" 2>/dev/null || true; rm -rf "$tmp"' EXIT
src=$(cd ../../.. && pwd)/internal/engine/stream.go
sed 's/min(left, int64(StreamChunk))/min(left, int64(4*StreamChunk))/' "$src" >"$tmp/stream.go"
if cmp -s "$src" "$tmp/stream.go"; then echo "the chunk to replace is gone" >&2; exit 1; fi
printf '{"Replace":{"%s":"%s"}}' "$src" "$tmp/stream.go" >"$tmp/overlay.json"
GOWORK=off go build -o "$tmp/c64" .
GOWORK=off go build -overlay "$tmp/overlay.json" -o "$tmp/c256" .
head -c 16777216 /dev/urandom >"$tmp/f.bin"
for conns in 1 8; do
	for run in 1 2 3 4 5; do
		for v in c64 c256; do
			taskset -c 2,3,10,11 "$tmp/$v" server "$tmp/f.bin" >"$tmp/addr" 2>/dev/null &
			pid=$!
			while [ ! -s "$tmp/addr" ]; do sleep 0.05; done
			echo "$v conns=$conns run=$run $(taskset -c 4-7,12-15 "$tmp/c64" -c "$conns" client "$(cat "$tmp/addr")" "$pid")"
			kill "$pid"
			wait "$pid" 2>/dev/null || true
			rm "$tmp/addr"
		done
	done
done
