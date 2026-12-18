#!/bin/sh
# Candidate captures of every scenario against a golden directory captured
# with SAVE_REQUESTS=1 (run-all.sh MODE=tui: codex-tui/), and their
# comparisons (README.md here).
#
#   candidate-all.sh GOLDEN_DIR OUT_DIR [SCENARIO...]
#
# For each scenario: the plugin's relays of the golden requests
# (TestDumpFingerprintCandidate), candidate.sh, then
# fpcapture compare -only /backend-api/codex/responses and
# -only /backend-api/wham/accounts/check, into OUT_DIR/compare.txt.
# Environment: HELPER_BIN, FPCAPTURE_BIN, MOCK_BIN, DRIVER_BIN, STATE_BIN
# (candidate.sh; STATE_BIN is built from the plugin here when unset).
set -eu
golden=$(cd "${1:?usage: candidate-all.sh GOLDEN_DIR OUT_DIR [SCENARIO...]}" && pwd)
mkdir -p "${2:?}"
out=$(cd "$2" && pwd)
shift 2
[ $# -gt 0 ] || set -- ws-direct ws-connect ws-socks5 ws-large ws-tool ws-ping ws-limit http-direct http-connect http-socks5 http-large
here=$(cd "$(dirname "$0")" && pwd)
plugin=$(cd "$here/../../../plugins/codex" && pwd)
if [ -z "${STATE_BIN:-}" ]; then
	(cd "$plugin" && go test -c -o "$out/codex-plugin.test" ./internal/codex)
	export STATE_BIN="$out/codex-plugin.test"
fi
export RELAY_DIR="$out/relays"
mkdir -p "$RELAY_DIR"
: >"$out/compare.txt"
for s in "$@"; do
	echo "== $s"
	(cd "$plugin" && FPCAPTURE_CANDIDATE_REQUESTS="$golden/$s.requests.json" FPCAPTURE_CANDIDATE_OUT="$RELAY_DIR/$s.json" \
		go test -count=1 -run '^TestDumpFingerprintCandidate$' ./internal/codex >/dev/null)
	sh "$here/candidate.sh" "$s" "$out" || echo "candidate $s failed: $?"
	"$FPCAPTURE_BIN" annotate "$out/$s.json" >/dev/null 2>&1 || true
	for only in /backend-api/codex/responses /backend-api/wham/accounts/check; do
		{
			echo "=== $s $only"
			"$FPCAPTURE_BIN" compare -socks-http-proxy -only "$only" "$golden/$s.json" "$out/$s.json" 2>&1 || true
		} >>"$out/compare.txt"
	done
done
# The relays carry the capture's throwaway token only; drop them anyway.
rm -rf "$RELAY_DIR"
