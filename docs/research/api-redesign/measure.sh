#!/usr/bin/env bash
# Prints, for each program under current/ and target/, its lines of code (non-blank, non-comment,
# test files excluded), distinct imports, and distinct exported framework names it spells.
set -eu
cd "$(dirname "$0")"
mods='bites|pg|pgmigrate|pgsession|pgratelimit|password|storage|pgnotify|pgjobs|cache|pgcache|config|migrate'
printf '%-10s %-8s %5s %8s %6s\n' app side code imports names
for a in hello crud auth upload realtime jobs; do
  for side in current target; do
    src=$(ls $side/$a/*.go | grep -v _test)
    code=$(cat $src | grep -v '^//go:build' | grep -v '^\s*$' | grep -cvE '^\s*//')
    imp=$(cat $src | awk '/^import \(/{f=1;next} f&&/^\)/{f=0} f' | grep -oE '"[^"]+"' | sort -u | wc -l)
    one=$(cat $src | grep -oE '^import "[^"]+"' | sort -u | wc -l)
    names=$(cat $src | grep -oE "\b($mods)\.[A-Z][A-Za-z0-9]*" | sort -u | wc -l)
    printf '%-10s %-8s %5s %8s %6s\n' $a $side $code $((imp+one)) $names
  done
done
