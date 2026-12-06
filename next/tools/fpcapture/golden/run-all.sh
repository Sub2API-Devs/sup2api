#!/bin/sh
# Captures every golden scenario of the official Codex CLI into OUT_DIR
# (README.md). Same environment as capture.sh.
set -eu
out=${1:?usage: run-all.sh OUT_DIR}
here=$(dirname "$0")
for s in ws-direct ws-connect ws-socks5 ws-large ws-tool ws-ping ws-limit http-direct http-connect http-socks5 http-large; do
	echo "== $s"
	sh "$here/capture.sh" "$s" "$out" || echo "capture $s failed: $?"
	tail -n 1 "$out/$s.log" 2>/dev/null || true
done
for s in ws-direct http-direct; do
	echo "== $s (CODEX_CA_CERTIFICATE)"
	TRUST=codex-ca sh "$here/capture.sh" "$s" "$out/codex-ca" || echo "capture $s failed: $?"
done
