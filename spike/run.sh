#!/usr/bin/env bash
# usage: run.sh TAG OUT [feeder args...]  -- runs feeder with GPU/CPU sampling, fully detached
cd ~/spike
TAG=$1; OUT=$2; shift 2
rm -f "$OUT" cpu_$TAG.log gpu_$TAG.log run_$TAG.log
touch run_$TAG.log
nvidia-smi --query-gpu=utilization.gpu,utilization.encoder,memory.used --format=csv,noheader -l 2 > gpu_$TAG.log 2>&1 &
GPU=$!
( while [ -e run_$TAG.log ] && ! grep -q "encoder exit" run_$TAG.log; do ps -C ffmpeg -o pid=,%cpu=,rss=,args= | cut -c1-80 >> cpu_$TAG.log; echo --- >> cpu_$TAG.log; sleep 2; done ) &
SAMPLER=$!
timeout 130 python3 feeder.py playlist.json "$OUT" "$@" > run_$TAG.log 2>&1
kill $GPU $SAMPLER 2>/dev/null
pkill -x ffmpeg 2>/dev/null
echo done >> run_$TAG.log
