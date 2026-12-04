#!/bin/bash
# usage: drive.sh http|ws   ; interleaves before/after per experiment per round
set -u
S=/tmp/claude-0/-root-development-bites/d4f9a79b-0f9a-4e8e-b2b5-05f3837413e4/scratchpad/6a
export PATH=/root/sdk/go1.27.4/bin:$PATH GOCACHE=$S/gocache
cd /root/development/bites/bench
ulimit -n 524288
R=/root/development/bites/bench/result/readable
kind=$1
export SRV_CPUS=0,1 CLI_CPUS=2,3 SKIP_BUILD=1 SERVERS=bites ROUNDS=1
if [ $kind = http ]; then EXPS_ALL="allocs get post block idle"; SCRIPT=./run.sh; else EXPS_ALL="wsallocs wsraw32 wsraw4k wsjson32 wsjson4k wsidle"; SCRIPT=./ws-run.sh; fi
mkdir -p $R
( while true; do echo "$(date +%T) $(cat /proc/loadavg)" >> $R/load-$kind.log; sleep 10; done ) &
LP=$!
for r in 1 2 3; do
  if (( r % 2 == 1 )); then ORDER="before after"; else ORDER="after before"; fi
  for exp in $EXPS_ALL; do
    for t in $ORDER; do
      echo "== round $r $exp $t $(date +%T)" >&2
      d=$R/$kind-$t; mkdir -p $d
      tmp=$S/tmp-$kind-$t; rm -rf $tmp; mkdir -p $tmp
      BENCH_CACHE=$S/cache-$t OUT=$tmp EXPS=$exp $SCRIPT >/dev/null 2>>$R/$kind.log
      for f in $tmp/$exp-bites-1.json; do cp $f $d/$exp-bites-$r.json; done
      cp $tmp/versions.json $d/versions.json; cp $tmp/sizes.json $d/sizes.json
    done
  done
done
kill $LP
echo ALLDONE >&2
