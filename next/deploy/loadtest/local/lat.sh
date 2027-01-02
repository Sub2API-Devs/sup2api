#!/bin/sh
# Sets the one-way latency of the toxiproxy proxy "pg" in both directions
# (RTT = 2 × ms); 0 removes it. TOXI defaults to the API of compose.yml.
#   sh lat.sh 3     # server-like, RTT ≈ 6ms
#   sh lat.sh 15    # remote-node-like, RTT ≈ 30ms
set -eu
T="${TOXI:-http://127.0.0.1:8474}/proxies/${PROXY:-pg}/toxics"
curl -sf -X DELETE "$T/up" >/dev/null 2>&1 || true
curl -sf -X DELETE "$T/down" >/dev/null 2>&1 || true
[ "${1:?one-way ms}" = 0 ] && exit 0
for d in up:upstream down:downstream; do
  curl -sf -X POST "$T" -H 'content-type: application/json' \
    -d "{\"name\":\"${d%%:*}\",\"type\":\"latency\",\"stream\":\"${d#*:}\",\"attributes\":{\"latency\":$1}}" >/dev/null
done
curl -sf "$T"; echo
