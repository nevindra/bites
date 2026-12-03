#!/usr/bin/env python3
"""Collect every allocation number the tests log, from the -v output files given.
A log line (file_test.go:N: text) belongs to the test whose '--- PASS' line follows it."""
import re, sys
pend = []
for f in sys.argv[1:]:
    pkg = None
    for line in open(f, errors="replace"):
        m = re.match(r"\s+(\w+_test\.go:\d+): (.*)", line)
        if m and re.search(r"alloc|bytes a request|Seal:|Sign:", m.group(2)):
            pend.append((m.group(1), m.group(2)))
        m = re.match(r"--- (PASS|FAIL): (\w+)", line)
        if m:
            for loc, txt in pend:
                print(f"{f.split('tests-')[1].replace('-v.txt','')}\t{m.group(2)}\t{loc}\t{txt}")
            pend = []
