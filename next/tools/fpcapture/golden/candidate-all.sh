#!/bin/sh
# Candidate captures of every scenario against a golden directory, and their
# comparisons (README.md here).
#
#   candidate-all.sh GOLDEN_DIR OUT_DIR [SCENARIO...]
#
# Since codex 0.9.0+, wire shaping lives in standalone codex-hub
# (next/hubs/codex) rather than the thin next/plugins/codex adapter. Pass
# RELAY_DIR pointing to pre-shaped relay JSON files (RELAY_DIR/SCENARIO.json),
# then for each scenario this script runs candidate.sh followed by
# fpcapture compare -only /backend-api/codex/responses and
# -only /backend-api/wham/accounts/check into OUT_DIR/compare.txt.
#
# Environment: HELPER_BIN, FPCAPTURE_BIN, MOCK_BIN, DRIVER_BIN, RELAY_DIR
# (see candidate.sh).
set -eu
golden=$(cd "${1:?usage: candidate-all.sh GOLDEN_DIR OUT_DIR [SCENARIO...]}" && pwd)
mkdir -p "${2:?}"
out=$(cd "$2" && pwd)
: "${RELAY_DIR:?RELAY_DIR must point to pre-shaped RELAY_DIR/SCENARIO.json files}"
RELAY_DIR=$(cd "$RELAY_DIR" && pwd)
export RELAY_DIR
shift 2
[ $# -gt 0 ] || set -- ws-direct ws-connect ws-socks5 ws-large ws-tool ws-ping ws-limit http-direct http-connect http-socks5 http-large
here=$(cd "$(dirname "$0")" && pwd)
: >"$out/compare.txt"
for s in "$@"; do
	echo "== $s"
	if [ ! -f "$RELAY_DIR/$s.json" ]; then
		echo "missing relay file: $RELAY_DIR/$s.json" >&2
		exit 2
	fi
	sh "$here/candidate.sh" "$s" "$out" || echo "candidate $s failed: $?"
	"$FPCAPTURE_BIN" annotate "$out/$s.json" >/dev/null 2>&1 || true
	for only in /backend-api/codex/responses /backend-api/wham/accounts/check; do
		{
			echo "=== $s $only"
			"$FPCAPTURE_BIN" compare -socks-http-proxy -only "$only" "$golden/$s.json" "$out/$s.json" 2>&1 || true
		} >>"$out/compare.txt"
	done
done
