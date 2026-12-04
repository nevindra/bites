#!/bin/bash
# usage: tests.sh <tree-dir> <outdir>
set -u
S=/tmp/claude-0/-root-development-bites/d4f9a79b-0f9a-4e8e-b2b5-05f3837413e4/scratchpad/6a
export PATH=/root/sdk/go1.27.4/bin:$PATH GOCACHE=/root/.cache/bites-6a-gocache
export BITES_PG_URL=${BITES_PG_URL:?set} BITES_REDIS_URL=${BITES_REDIS_URL:?set}
T=$1; O=$2; mkdir -p $O
cd $T
echo "root $(date +%T)" >&2
go test -count=1 -v ./... > $O/tests-root-v.txt 2>&1; echo "root exit $?" >&2
for m in modules/*; do
  n=$(basename $m)
  echo "$n $(date +%T)" >&2
  (cd $m && go test -count=1 -v ./... > $O/tests-module-$n-v.txt 2>&1; echo "$n exit $?" >&2)
done
echo TESTSDONE >&2
