#!/usr/bin/env python3
"""Compare the before and after runs of bench/result/readable/ (http-before, http-after, ws-before, ws-after).
usage: python3 -I compare.py <bench/result/readable>
Two sides are "unchanged" when the [min-max] ranges of their three runs overlap (CLAUDE.md, Measuring), or
differ by under 0.1% (a float that prints the same). "ranges apart" is a flag to look at, not a finding: with
three runs a side, two identical distributions fall apart about one time in ten. The % is the difference of the means."""
import glob, json, os, statistics as st, sys

R = sys.argv[1]


def runs(kind, side, exp):
    out = []
    for f in sorted(glob.glob(f"{R}/{kind}-{side}/{exp}-bites-[0-9]*.json")):
        d = json.load(open(f))
        if "error" not in d:
            out.append(d)
    return out


def hs(m):
    return m["heap_objects"] + m["stacks"]


def cell(v, fmt):
    return f"{fmt.format(st.mean(v))} [{fmt.format(min(v))}-{fmt.format(max(v))}]"


def verdict(b, a):
    mb, ma = st.mean(b), st.mean(a)
    pct = (ma - mb) / mb * 100 if mb else 0.0
    overlap = not (max(b) < min(a) or max(a) < min(b)) or abs(pct) < 0.1
    return f"{pct:+.1f}%", "unchanged" if overlap else "ranges apart"


def row(name, b, a, fmt="{:.0f}"):
    p, v = verdict(b, a)
    print(f"| {name} | {cell(b, fmt)} | {cell(a, fmt)} | {p} | {v} |")


def head(t):
    print(f"\n### {t}\n| metric | before (7f6480f) | after (HEAD) | delta of means | |\n|---|---|---|---|---|")


for kind, exps in (("http", [("get", "GET /users/{id}, 256 connections"), ("post", "POST /users/{id}?page&expand, JSON body, 256 connections"), ("block", "GET /block (10 ms sleep), 1,000 connections")]),
                   ("ws", [("wsraw32", "WS raw echo 32 B"), ("wsraw4k", "WS raw echo 4 KiB"), ("wsjson32", "WS JSON echo 32 B"), ("wsjson4k", "WS JSON echo 4 KiB")])):
    for exp, title in exps:
        b, a = runs(kind, "before", exp), runs(kind, "after", exp)
        head(title)
        row("req/s", [r["rps"] for r in b], [r["rps"] for r in a])
        row("p50 us", [r["p50_us"] for r in b], [r["p50_us"] for r in a])
        row("p99 us", [r["p99_us"] for r in b], [r["p99_us"] for r in a])
        row("p999 us", [r["p999_us"] for r in b], [r["p999_us"] for r in a])
        if exp != "block":
            row("server CPU ns/req", [r["cpu_ns_per_req"] for r in b], [r["cpu_ns_per_req"] for r in a])
        row("peak RSS MB (VmHWM)", [r["vmhwm"] / 1e6 for r in b], [r["vmhwm"] / 1e6 for r in a], "{:.1f}")

for kind, exp, title in (("http", "allocs", "allocations per request"), ("ws", "wsallocs", "allocations per WebSocket message")):
    b, a = runs(kind, "before", exp), runs(kind, "after", exp)
    head(title)
    row("allocs", [r["allocs_per_req"] for r in b], [r["allocs_per_req"] for r in a], "{:.3f}")
    row("bytes", [r["bytes_per_req"] for r in b], [r["bytes_per_req"] for r in a])

for kind, exp, title in (("http", "idle", "idle HTTP connection, marginal 10,000 to 20,000"), ("ws", "wsidle", "idle WebSocket, marginal 10,000 to 20,000")):
    b, a = runs(kind, "before", exp), runs(kind, "after", exp)
    head(title)
    for side, rs in (("b", b), ("a", a)):
        pass
    d = lambda rs, f: [f(r) for r in rs]
    n = lambda r: r["conns_n2"] - r["conns_n1"]
    row("heap+stack B/conn", d(b, lambda r: (hs(r["stats_n2"]) - hs(r["stats_n1"])) / n(r)), d(a, lambda r: (hs(r["stats_n2"]) - hs(r["stats_n1"])) / n(r)))
    row("RSS B/conn marginal", d(b, lambda r: (r["rss_n2"] - r["rss_n1"]) / n(r)), d(a, lambda r: (r["rss_n2"] - r["rss_n1"]) / n(r)))
    row("RSS at 10,000 MB", d(b, lambda r: r["rss_n1"] / 1e6), d(a, lambda r: r["rss_n1"] / 1e6), "{:.1f}")
    row("RSS at 20,000 MB", d(b, lambda r: r["rss_n2"] / 1e6), d(a, lambda r: r["rss_n2"] / 1e6), "{:.1f}")
    print("failed conns before/after:", sum(r.get("fails", 0) for r in b), sum(r.get("fails", 0) for r in a))
