#!/bin/sh
# Captures every golden scenario of the official Codex CLI into OUT_DIR and
# marks the TLS stacks whose extension order is random (README.md). Same
# environment as capture.sh.
set -eu
out=${1:?usage: run-all.sh OUT_DIR}
here=$(dirname "$0")
run() { # run SUBDIR SCENARIO...
	dir=$1
	shift
	for s in "$@"; do
		echo "== $dir/$s"
		sh "$here/capture.sh" "$s" "$out/$dir" || echo "capture $s failed: $?"
		tail -n 1 "$out/$dir/$s.log" 2>/dev/null || true
	done
}
if [ "${MODE:-exec}" = tui ]; then
	# The interactive TUI (capture.sh MODE=tui; CODEX_BIN from the standalone
	# package): every scenario into codex-tui/, with the requests candidate.sh
	# replays.
	SAVE_REQUESTS=1 run codex-tui ws-direct ws-connect ws-socks5 ws-large ws-tool ws-ping ws-limit http-direct http-connect http-socks5 http-large
	"$FPCAPTURE_BIN" annotate $(find "$out/codex-tui" -name '*.json' ! -name '*.requests.json' | sort)
	exit 0
fi
run . ws-direct ws-connect ws-socks5 ws-large ws-tool ws-ping ws-limit http-direct http-connect http-socks5 http-large
TRUST=codex-ca run codex-ca ws-direct http-direct
CODEX_INTERNAL_ORIGINATOR_OVERRIDE=codex_cli_rs run originator-codex_cli_rs ws-direct http-direct
"$FPCAPTURE_BIN" annotate $(find "$out" -name '*.json' | sort)
