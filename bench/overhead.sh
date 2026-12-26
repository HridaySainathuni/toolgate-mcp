#!/bin/sh
# Proxy overhead by load level: direct vs through-proxy p50/p95/p99
# against the same fixture upstream, raw JSON out.
#
# Usage:
#   bench/overhead.sh [output.json]
#   GO=/path/to/go bench/overhead.sh
#   RATES=100,1000 DURATION=10s bench/overhead.sh
#
# Defaults: 100/500/1000/2000 req/s offered, 3 s per arm per level,
# 1 KiB arguments, 4 KiB result (DESIGN.md sizes). This is the
# stdio in-process version; the DESIGN.md target run (1,000 req/s
# sustained 60 s over streamable HTTP, proxy CPU/RSS) waits for the
# HTTP transport. See bench/loadgen/main.go for the exact method.
set -eu
cd "$(dirname "$0")/.."

GO="${GO:-go}"
RATES="${RATES:-100,500,1000,2000}"
DURATION="${DURATION:-3s}"
OUT="${1:-bench/results/$(date +%F)-proxy-overhead-load.json}"

mkdir -p "$(dirname "$OUT")"
"$GO" run ./bench/loadgen \
    -rates "$RATES" \
    -duration "$DURATION" \
    -out "$OUT"
