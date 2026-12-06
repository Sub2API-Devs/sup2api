#!/bin/sh
# Golden-sample capture of the official Codex CLI (docs: README.md here).
#
#   capture.sh SCENARIO OUT_DIR
#
# Runs the official binary in a private user, mount and network namespace
# (unshare -rmn): chatgpt.com resolves to 127.0.0.1, where fpcapture
# terminates TLS and relays to mock-upstream; nothing leaves the machine.
# Writes OUT_DIR/SCENARIO.json (features, no secrets) and OUT_DIR/SCENARIO.log.
#
# Environment:
#   CODEX_BIN      official codex binary (required); for MODE=tui the
#                  entrypoint of the official standalone package
#                  (codex-package-<target>.tar.gz: bin/codex next to
#                  codex-package.json), which the TUI's background daemon
#                  installs from
#   FPCAPTURE_BIN  fpcapture binary (required)
#   MOCK_BIN       mock-upstream binary (required)
#   TRUST          system (default): the capture CA is added to the system
#                  bundle seen by the binary (no CA variable, so HTTP keeps
#                  its default native-tls stack); codex-ca: CODEX_CA_CERTIFICATE
#                  points at the CA (the official client then forces rustls
#                  for HTTP as well)
#   CODEX_TIMEOUT  seconds the client may run (default 60)
#   MODE           exec (default): `codex exec`, prompt on stdin; tui: the
#                  interactive TUI in a pseudo-terminal (tui-drive.py), the
#                  prompt pasted into the composer
#   SAVE_REQUESTS  1: also write OUT_DIR/SCENARIO.requests.json, the Codex
#                  backend requests mock-upstream received (headers and
#                  bodies; the capture's throwaway token, no real secret),
#                  the downstream input of a candidate capture (candidate.sh)
#   CODEX_INTERNAL_ORIGINATOR_OVERRIDE  passed through (the official
#                  client's process originator; codex exec defaults to
#                  codex_exec)
set -eu

if [ "${1:-}" != "--inner" ]; then
	[ $# -eq 2 ] || { echo "usage: $0 SCENARIO OUT_DIR" >&2; exit 2; }
	: "${CODEX_BIN:?}" "${FPCAPTURE_BIN:?}" "${MOCK_BIN:?}"
	mkdir -p "$2"
	out=$(cd "$2" && pwd)
	exec unshare -rmn sh "$0" --inner "$1" "$out"
fi
here=$(cd "$(dirname "$0")" && pwd)
scenario=$2
out=$3
# Not under TMPDIR: the client refuses to set up its helpers in a CODEX_HOME there.
mkdir -p "${FPCAP_WORK:-$HOME/.cache/fpcapture}"
work=$(mktemp -d "${FPCAP_WORK:-$HOME/.cache/fpcapture}/run.XXXXXX")
# pkill: the TUI's background daemon (MODE=tui) runs from CODEX_HOME in $work.
trap 'kill $(jobs -p) 2>/dev/null || true; pkill -f "$work/" 2>/dev/null || true; rm -rf "$work"' EXIT

"$FPCAPTURE_BIN" lo-up

# Name resolution: chatgpt.com (and every OpenAI host the client may try)
# is this machine.
{
	echo "127.0.0.1 localhost chatgpt.com ab.chatgpt.com auth.openai.com api.openai.com"
	echo "::1 localhost"
} >"$work/hosts"
mount --bind "$work/hosts" /etc/hosts

ca=$("$FPCAPTURE_BIN" ca -dir "$work/ca")
trust=${TRUST:-system}
if [ "$trust" = system ]; then
	bundle=/etc/ssl/certs/ca-certificates.crt
	{ cat "$bundle" 2>/dev/null || true; cat "$ca"; } >"$work/bundle.pem"
	mount --bind "$work/bundle.pem" "$bundle"
fi

b64url() { base64 -w0 | tr '+/' '-_' | tr -d '='; }
jwt() { printf '%s.%s.%s' "$(printf '{"alg":"RS256","typ":"JWT"}' | b64url)" "$(printf '%s' "$1" | b64url)" "c2ln"; }
exp=$(( $(date +%s) + 30 * 86400 ))
claims='"https://api.openai.com/auth":{"chatgpt_plan_type":"plus","chatgpt_user_id":"user-fpcapture","user_id":"user-fpcapture","chatgpt_account_id":"00000000-0000-4000-8000-000000000001"}'
id_token=$(jwt "{\"email\":\"fp@example.invalid\",\"exp\":$exp,$claims}")
access=$(jwt "{\"exp\":$exp,\"scp\":[\"openid\"],$claims}")
export CODEX_HOME="$work/codex-home"
mkdir -p "$CODEX_HOME"
cat >"$CODEX_HOME/auth.json" <<JSON
{"OPENAI_API_KEY":null,"auth_mode":"chatgpt","tokens":{"id_token":"$id_token","access_token":"$access","refresh_token":"rt-fpcapture","account_id":"00000000-0000-4000-8000-000000000001"},"last_refresh":"$(date -u +%Y-%m-%dT%H:%M:%SZ)"}
JSON
cat >"$CODEX_HOME/config.toml" <<'TOML'
model = "gpt-5.5"
check_for_update_on_startup = false
[analytics]
enabled = false
TOML
if [ "${MODE:-exec}" = tui ]; then
	# Skip the first-run screens a user has long dismissed: directory trust
	# and the "try the new model" prompt (answered "use existing model").
	printf '[projects."%s"]\ntrust_level = "trusted"\n[notice.model_migrations]\n"gpt-5.5" = "gpt-6-sol"\n' "$work" >>"$CODEX_HOME/config.toml"
fi

limit_ms=${MOCK_CODEX_WS_CONN_LIMIT_MS:-}
prompt="Reply with one word."
proxy=""
case "$scenario" in
ws-direct | http-direct | ws-ping) ;;
ws-connect | http-connect) proxy="http://127.0.0.1:3128" ;;
ws-socks5 | http-socks5) proxy="socks5h://127.0.0.1:1080" ;;
ws-large | http-large)
	# The longest user message the client accepts (1048576 characters) less a
	# little: with the instructions the request is over 1 MiB, so it is sent
	# in 1 MiB fragments.
	prompt=$(head -c 1045000 /dev/zero | tr "\0" a)
	;;
ws-tool) prompt="MOCK-TOOL-CALL: update the plan, then answer." ;;
ws-limit)
	# The connection limit hits at the tool call's follow-up (the third
	# request after the prewarm and the turn): the client opens a new
	# connection and sends the request again in full.
	prompt="MOCK-TOOL-CALL: update the plan, then answer."
	;;
probe) ;;
*) echo "unknown scenario $scenario" >&2; exit 2 ;;
esac
record_max=""
[ "${SAVE_REQUESTS:-}" = 1 ] && record_max=$((16 << 20))
MOCK_ADDR=127.0.0.1:8080 MOCK_CODEX_WS_CONN_LIMIT_MS="$limit_ms" MOCK_MAX_RECORDED_BODY="$record_max" \
	"$MOCK_BIN" >"$work/mock.log" 2>&1 &
"$FPCAPTURE_BIN" capture -ca "$work/ca" -upstream http://127.0.0.1:8080 -out "$out/$scenario.json" \
	-tls 127.0.0.1:443 -connect 127.0.0.1:3128 -socks 127.0.0.1:1080 \
	-label "$scenario" -client "$("$CODEX_BIN" --version 2>/dev/null)" >"$work/fpcapture.log" 2>&1 &
fp=$!
for _ in $(seq 50); do
	[ -s "$out/$scenario.json" ] && break
	sleep 0.1
done

unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy NO_PROXY no_proxy SSL_CERT_FILE SSL_CERT_DIR
[ "$trust" = codex-ca ] && export CODEX_CA_CERTIFICATE="$ca"

# mock_rule KEY JSON: a /__control rule for the fake access token.
mock_rule() { curl -s -o /dev/null --noproxy '*' -X POST http://127.0.0.1:8080/__control -d "$1"; }

case "$scenario" in
http-*) mock_rule "{\"api_key\":\"$access\",\"codex_ws\":{\"handshake_status\":426}}" ;;
ws-ping) mock_rule "{\"api_key\":\"$access\",\"codex_ws\":{\"ping\":true}}" ;;
ws-limit) mock_rule "{\"api_key\":\"$access\",\"codex_ws\":{\"conn_limit_turns\":2}}" ;;
esac
[ -n "$proxy" ] && export HTTPS_PROXY="$proxy"

cd "$work"
printf '%s' "$prompt" >"$work/prompt.txt"
set +e
if [ "${MODE:-exec}" = tui ]; then
	{ python3 -I "$here/tui-drive.py" "$work/prompt.txt" http://127.0.0.1:8080 "${CODEX_TIMEOUT:-60}" -- \
		"$CODEX_BIN" --dangerously-bypass-approvals-and-sandbox 2>&1; echo $? >"$work/status"; } | tail -c 6000 >"$out/$scenario.log"
	# The TUI starts the shared background app-server daemon (the default
	# for a packaged install) and leaves it running; stop it.
	"$CODEX_BIN" app-server daemon stop >/dev/null 2>&1 || true
else
	{ timeout "${CODEX_TIMEOUT:-60}" "$CODEX_BIN" exec --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox \
		--color never - <"$work/prompt.txt" 2>&1; echo $? >"$work/status"; } | cut -c1-400 >"$out/$scenario.log"
fi
echo "codex exit status $(cat "$work/status" 2>/dev/null || echo ?)" >>"$out/$scenario.log"
set -e
sleep 0.5
if [ "${SAVE_REQUESTS:-}" = 1 ]; then
	curl -s --noproxy '*' http://127.0.0.1:8080/__requests >"$out/$scenario.requests.json"
fi
kill -TERM "$fp"
wait "$fp" 2>/dev/null || true
{
	echo "--- fpcapture"; cat "$work/fpcapture.log"
	echo "--- mock (method path status; tokens left out)"
	curl -s --noproxy '*' http://127.0.0.1:8080/__requests |
		"$FPCAPTURE_BIN" mocklog
} >>"$out/$scenario.log"
