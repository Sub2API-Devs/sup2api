#!/bin/sh
# Candidate capture: replays pre-shaped Codex upstream relay JSON records
# (`RELAY_DIR/SCENARIO.json`) through the transport bridge driver
# (`clitransport` `TestFingerprintCandidateDriver`) to our helper
# `sub2api-codex-cli` instead of the official binary. Comparing against a
# golden capture (`fpcapture compare -only /backend-api/codex/responses GOLDEN
# CANDIDATE`) verifies TLS ClientHello (JA3/JA4), header ordering, compression,
# and WebSocket framing.
#
# Note: since `codex` 0.9.0+, wire shaping and `sub2api-codex-cli` supervision
# live in `next/hubs/codex` (`codex-hub`), while `next/plugins/codex` is a thin
# Hub adapter without an embedded CLI or relay-dump test.
#
#   candidate.sh SCENARIO OUT_DIR      SCENARIO: any of capture.sh's
#
# Environment:
#   HELPER_BIN     sub2api-codex-cli (required)
#   FPCAPTURE_BIN  fpcapture binary (required)
#   MOCK_BIN       mock-upstream binary (required)
#   RELAY_DIR      pre-shaped relay JSON files, RELAY_DIR/SCENARIO.json
#                  (`{"connections":[{"method","url","headers","messages"}]}`)
#   DRIVER_BIN     the bridge driver test binary (required):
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
proxy=""
mock_ctl=""
case "$scenario" in
ws-direct | http-direct | ws-large | http-large | ws-tool) ;;
ws-connect | http-connect) proxy="http://127.0.0.1:3128" ;;
ws-socks5 | http-socks5) proxy="socks5h://127.0.0.1:1080" ;;
ws-ping) mock_ctl='"codex_ws":{"ping":true}' ;;
ws-limit) mock_ctl='"codex_ws":{"conn_limit_turns":2}' ;;
*) echo "unknown scenario $scenario" >&2; exit 2 ;;
esac
case "$scenario" in
http-*) mock_ctl='"codex_ws":{"handshake_status":426}' ;;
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
# The helper exits when its stdin closes (its parent is gone): keep it open
# on a fifo this shell holds, and stop it at the end.
mkfifo "$work/helper.stdin"
SUB2API_CODEX_BRIDGE_TOKEN=$token "$HELPER_BIN" serve --bind 127.0.0.1:7777 <"$work/helper.stdin" >"$work/helper.log" 2>&1 &
helper=$!
exec 3>"$work/helper.stdin"
for _ in $(seq 100); do
	curl -s -o /dev/null --noproxy '*' http://127.0.0.1:7777/ && break
	sleep 0.1
done
# The mock's per-token rules of capture.sh, for the token in the relays.
if [ -n "$mock_ctl" ]; then
	access=$(sed -n 's/.*"authorization": "Bearer \([^"]*\)".*/\1/p' "$RELAY_DIR/$scenario.json" | head -n 1)
	curl -s -o /dev/null --noproxy '*' -X POST http://127.0.0.1:8080/__control -d "{\"api_key\":\"$access\",$mock_ctl}"
fi
set +e
FPCAPTURE_DRIVER_PROXY=$proxy FPCAPTURE_DRIVER_RELAY="$RELAY_DIR/$scenario.json" FPCAPTURE_DRIVER_HELPER=127.0.0.1:7777 FPCAPTURE_DRIVER_TOKEN=$token \
	"$DRIVER_BIN" -test.run '^TestFingerprintCandidateDriver$' -test.v -test.count=1 2>&1 | cut -c1-400 >"$out/$scenario.log"
set -e
sleep 0.5
kill -TERM "$helper" 2>/dev/null || true
exec 3>&-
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
