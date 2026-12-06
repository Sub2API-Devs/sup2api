#!/bin/sh
# Candidate capture: the scenario of capture.sh, but the requests are the
# codex plugin's relays sent through the core's transport bridge
# (clitransport) to our helper sub2api-codex-cli instead of the official
# binary. Compare the result with the golden sample of the scenario
# (fpcapture compare -only /backend-api/codex/responses GOLDEN CANDIDATE).
#
#   candidate.sh SCENARIO OUT_DIR      SCENARIO: ws-direct | http-direct
#
# Environment:
#   HELPER_BIN     sub2api-codex-cli (required)
#   FPCAPTURE_BIN  fpcapture binary (required)
#   MOCK_BIN       mock-upstream binary (required)
#   RELAY_DIR      the plugin's dumped relays (required):
#                    cd next/plugins/codex && FPCAPTURE_CANDIDATE_DIR=$RELAY_DIR \
#                      go test -run TestDumpFingerprintCandidate ./internal/codex
#   DRIVER_BIN     the core's bridge driver (required):
#                    cd next/server && go test -c -o $DRIVER_BIN ./internal/clitransport
set -eu

if [ "${1:-}" != "--inner" ]; then
	[ $# -eq 2 ] || { echo "usage: $0 SCENARIO OUT_DIR" >&2; exit 2; }
	: "${HELPER_BIN:?}" "${FPCAPTURE_BIN:?}" "${MOCK_BIN:?}" "${RELAY_DIR:?}" "${DRIVER_BIN:?}"
	mkdir -p "$2"
	out=$(cd "$2" && pwd)
	exec unshare -rmn sh "$0" --inner "$1" "$out"
fi
scenario=$2
out=$3
case "$scenario" in
ws-direct | http-direct) ;;
*) echo "unknown scenario $scenario" >&2; exit 2 ;;
esac
mkdir -p "${FPCAP_WORK:-$HOME/.cache/fpcapture}"
work=$(mktemp -d "${FPCAP_WORK:-$HOME/.cache/fpcapture}/cand.XXXXXX")
trap 'kill $(jobs -p) 2>/dev/null || true; rm -rf "$work"' EXIT

"$FPCAPTURE_BIN" lo-up

# chatgpt.com is this machine; the capture CA is in the system bundle, as for
# the official binary (TRUST=system in capture.sh).
{
	echo "127.0.0.1 localhost chatgpt.com ab.chatgpt.com auth.openai.com api.openai.com"
	echo "::1 localhost"
} >"$work/hosts"
mount --bind "$work/hosts" /etc/hosts
ca=$("$FPCAPTURE_BIN" ca -dir "$work/ca")
bundle=/etc/ssl/certs/ca-certificates.crt
{ cat "$bundle" 2>/dev/null || true; cat "$ca"; } >"$work/bundle.pem"
mount --bind "$work/bundle.pem" "$bundle"

MOCK_ADDR=127.0.0.1:8080 "$MOCK_BIN" >"$work/mock.log" 2>&1 &
"$FPCAPTURE_BIN" capture -ca "$work/ca" -upstream http://127.0.0.1:8080 -out "$out/$scenario.json" \
	-tls 127.0.0.1:443 -connect 127.0.0.1:3128 -socks 127.0.0.1:1080 \
	-label "$scenario" -client "sub2api-codex-cli via clitransport" >"$work/fpcapture.log" 2>&1 &
fp=$!
for _ in $(seq 50); do
	[ -s "$out/$scenario.json" ] && break
	sleep 0.1
done

unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy NO_PROXY no_proxy SSL_CERT_FILE SSL_CERT_DIR
token=fpcapture-candidate-bridge-token
# The helper exits when its stdin closes (its parent is gone): keep it open.
sleep 600 | SUB2API_CODEX_BRIDGE_TOKEN=$token "$HELPER_BIN" serve --bind 127.0.0.1:7777 >"$work/helper.log" 2>&1 &
for _ in $(seq 100); do
	curl -s -o /dev/null --noproxy '*' http://127.0.0.1:7777/ && break
	sleep 0.1
done
set +e
FPCAPTURE_DRIVER_RELAY="$RELAY_DIR/$scenario.json" FPCAPTURE_DRIVER_HELPER=127.0.0.1:7777 FPCAPTURE_DRIVER_TOKEN=$token \
	"$DRIVER_BIN" -test.run '^TestFingerprintCandidateDriver$' -test.v -test.count=1 2>&1 | cut -c1-400 >"$out/$scenario.log"
set -e
sleep 0.5
kill -TERM "$fp"
wait "$fp" 2>/dev/null || true
{
	echo "--- helper"
	cut -c1-400 "$work/helper.log"
	echo "--- fpcapture"
	cat "$work/fpcapture.log"
	echo "--- mock (method path status; tokens left out)"
	curl -s --noproxy '*' http://127.0.0.1:8080/__requests | "$FPCAPTURE_BIN" mocklog
} >>"$out/$scenario.log"
