//! Help text definitions and topic router for `sub2api-codex-cli`.

pub const TOP_HELP: &str = concat!(
    "sub2api-codex-cli — Official OpenAI Codex CLI (",
    env!("CARGO_PKG_VERSION"),
    ") compatible HTTP client & transport\n\n\
USAGE:
  sub2api-codex-cli <subcommand> [options]
  sub2api-codex-cli help [subcommand]

SUBCOMMANDS:
  help            Show general help or detailed help for a subcommand
  version         Print version (use --verbose for detected host OS / User-Agent)
  login           Authorize ChatGPT account (browser PKCE or --device-auth) and save locally
  status          Show saved local account status, installation_id, and User-Agent
  logout          Remove saved local credentials (optionally --revoke upstream)
  test            Run official Codex ",
    env!("CARGO_PKG_VERSION"),
    " account test ('ping') with saved/passed credentials
  quota           Query account quota / rate-limit usage windows (alias: usage)
  reset-credits   List or consume rate-limit reset cards (aliases: resets, reset-cards)
  responses       Send a direct /responses request over identity-matched HTTP/2 (rustls) or HTTP/1.1 (Linux OpenSSL) zstd
  gateway         Start local HTTP API gateway (/v1/responses, /v1/chat/completions, /v1/quota, /v1/reset-credits)
  serve           Run internal loopback transport bridge for sub2api Core
  request         Execute a raw HTTP request with identity-matched HTTP/2 (rustls) or HTTP/1.1 (Linux OpenSSL) TLS/zstd transport

COMMON ACCOUNT OPTIONS (supported by login, status, logout, test, quota, reset-credits, responses, gateway):
  --auth-file <PATH>          Explicit credentials JSON path (default: ~/.sub2api-codex/auth.json; reads ~/.codex/auth.json if present)
  --profile <NAME>            Named profile under ~/.sub2api-codex/accounts/<NAME>.json
  --credentials-json <JSON>   Inline credentials JSON string (in-memory, does not write disk)
  --proxy, -x <URL>           Outbound proxy URL (http://, https://, socks5://)
  --user-agent <UA>           Custom User-Agent header override
  --originator <NAME>         Custom originator header override (default: codex_cli_rs)
  --base-url <URL>            Custom ChatGPT backend root URL (default: https://chatgpt.com)
  --issuer <URL>              Custom OAuth issuer URL (default: https://auth.openai.com)
  --allow-private             Allow loopback/private upstream IPs (for local testing)

ENVIRONMENT VARIABLES:
  SUB2API_CODEX_AUTH_FILE     Default credentials file path when --auth-file / --profile is omitted
  CODEX_CA_CERTIFICATE        Custom PEM CA bundle file for TLS verification (also SSL_CERT_FILE / SSL_CERT_DIR)

EXAMPLES:
  sub2api-codex-cli login
  sub2api-codex-cli login --device-auth --profile team-seat-2 --proxy socks5://127.0.0.1:1080
  sub2api-codex-cli quota
  sub2api-codex-cli reset-credits list
  sub2api-codex-cli reset-credits use
  sub2api-codex-cli test
  sub2api-codex-cli responses \"Explain Rust ownership in one paragraph\"
  sub2api-codex-cli gateway --bind 127.0.0.1:8787 --api-key sk-local

Run `sub2api-codex-cli help <subcommand>` or `sub2api-codex-cli <subcommand> --help` for subcommand details."
);

pub const HELP_VERSION: &str = "\
sub2api-codex-cli version — Print CLI version and host environment details

USAGE:
  sub2api-codex-cli version [--verbose | -v]

OPTIONS:
  -v, --verbose   Show detected host OS version, CPU arch, terminal token, sandbox, and default User-Agent
  -h, --help      Show this help message";

pub const HELP_LOGIN: &str = "\
sub2api-codex-cli login — Authorize a ChatGPT account and persist credentials + installation_id locally

USAGE:
  sub2api-codex-cli login [options]

OPTIONS:
  --device-auth               Use Codex device-code login instead of local browser PKCE callback
  --no-browser                Print authorize URL without opening the system browser
  --port <PORT>               Local callback port for browser PKCE (default: 1455, fallback: 1457)
  --installation-id <UUID>    Explicit UUID v4 installation_id (preserved if re-authorizing an existing file)
  --auth-file <PATH>          Save credentials to explicit file (default: ~/.sub2api-codex/auth.json)
  --profile <NAME>            Save credentials to ~/.sub2api-codex/accounts/<NAME>.json
  -x, --proxy <URL>           Persist and use outbound proxy (http://, https://, socks5://)
  --user-agent <UA>           Persist and use custom User-Agent override
  --originator <NAME>         Persist and use custom originator override
  --issuer <URL>              OAuth issuer URL (default: https://auth.openai.com)
  --allow-private             Allow loopback/private OAuth issuer IPs
  -h, --help                  Show this help message";

pub const HELP_STATUS: &str = "\
sub2api-codex-cli status — Inspect saved local credentials, installation_id, and effective client headers

USAGE:
  sub2api-codex-cli status [--json] [account options]

OPTIONS:
  --json                      Output status as formatted JSON (tokens masked)
  --auth-file <PATH>          Credentials JSON path
  --profile <NAME>            Profile name under ~/.sub2api-codex/accounts/<NAME>.json
  --credentials-json <JSON>   Inline credentials JSON
  -x, --proxy <URL>           Override proxy display
  --user-agent <UA>           Override User-Agent display
  --originator <NAME>         Override originator display
  -h, --help                  Show this help message";

pub const HELP_LOGOUT: &str = "\
sub2api-codex-cli logout — Remove saved local credentials file

USAGE:
  sub2api-codex-cli logout [--revoke] [account options]

OPTIONS:
  --revoke              Revoke refresh/access token upstream (`POST /oauth/revoke`) before deleting file
  --auth-file <PATH>    Credentials JSON path
  --profile <NAME>      Profile name under ~/.sub2api-codex/accounts/<NAME>.json
  -x, --proxy <URL>     Outbound proxy for `--revoke`
  -h, --help            Show this help message";

pub const HELP_TEST: &str = concat!(
    "sub2api-codex-cli test — Run official Codex ",
    env!("CARGO_PKG_VERSION"),
    " account liveness test ('ping')\n\n\
USAGE:
  sub2api-codex-cli test [--model <SLUG>] [--json] [account options]

OPTIONS:
  -m, --model <SLUG>          Model to test (default: gpt-6.3-astra)
  --json                      Output structured JSON result including latency and quota window headers
  --auth-file <PATH>          Credentials JSON path
  --profile <NAME>            Profile name
  --credentials-json <JSON>   Inline credentials JSON
  -x, --proxy <URL>           Outbound proxy URL
  --base-url <URL>            Custom ChatGPT backend URL
  --user-agent <UA>           Custom User-Agent override
  --originator <NAME>         Custom originator override
  -h, --help                  Show this help message"
);

pub const HELP_QUOTA: &str = "\
sub2api-codex-cli quota (alias: usage) — Query ChatGPT Codex quota windows, credits, and reset card count

Calls `GET /backend-api/wham/usage` using official Codex headers, auto-refreshing tokens if needed.
Windows are keyed by duration (`300m` -> `5h`, `10080m` -> `7d`), plus code-review and feature limits.

USAGE:
  sub2api-codex-cli quota [--json | --raw] [account options]
  sub2api-codex-cli usage [--json | --raw] [account options]

OPTIONS:
  --json                      Output normalized summary + raw payload as pretty JSON
  --raw                       Output exact raw upstream JSON response from `/backend-api/wham/usage`
  --auth-file <PATH>          Credentials JSON path
  --profile <NAME>            Profile name
  --credentials-json <JSON>   Inline credentials JSON
  -x, --proxy <URL>           Outbound proxy URL
  --base-url <URL>            Custom ChatGPT backend URL
  --user-agent <UA>           Custom User-Agent override
  --originator <NAME>         Custom originator override
  -h, --help                  Show this help message";

pub const HELP_RESET_CREDITS: &str = "\
sub2api-codex-cli reset-credits (aliases: resets, reset-cards) — List or use rate-limit reset cards (重置卡)

SUBCOMMANDS / ACTIONS:
  list      Query available and historical reset cards (`GET /backend-api/wham/rate-limit-reset-credits`), sorted by soonest expiry (default action)
  use       Spend one reset card to immediately reset used-up quota windows (`POST /backend-api/wham/rate-limit-reset-credits/consume`; aliases: consume, spend)

USAGE:
  sub2api-codex-cli reset-credits [list] [--json | --raw] [account options]
  sub2api-codex-cli reset-credits use [--credit-id <ID>] [--request-id <UUID>] [--json] [account options]

OPTIONS FOR `list`:
  --json                      Output normalized sorted credits list as pretty JSON
  --raw                       Output exact raw upstream JSON response

OPTIONS FOR `use` / `consume`:
  --credit-id <ID>            Specific credit card ID to spend (default: upstream picks soonest expiring card)
  --request-id <UUID>         Explicit idempotency UUID (default: random UUID v4, retried once on network drop)
  -y, --yes                   Confirm consumption (accepted for scripting compatibility)
  --json                      Output structured JSON result (`outcome`: reset | already_redeemed | nothing_to_reset | no_credit)

EXAMPLES:
  sub2api-codex-cli reset-credits
  sub2api-codex-cli reset-credits list --json
  sub2api-codex-cli reset-credits use
  sub2api-codex-cli reset-credits use --credit-id rc_123456 --json";

pub const HELP_RESPONSES: &str = "\
sub2api-codex-cli responses — Send a direct `/backend-api/codex/responses` request over identity-matched HTTP/2 (rustls) or HTTP/1.1 (Linux OpenSSL) zstd

USAGE:
  sub2api-codex-cli responses [options] [PROMPT]

OPTIONS:
  -p, --prompt <TEXT>         User prompt text (may also be passed positionally)
  -m, --model <SLUG>          Model slug (default: gpt-6-sol)
  --instructions <TEXT>       System/developer instructions (converted to input[0] developer message)
  --service-tier <TIER>       Service tier (`auto`, `default`, `flex`, `priority`, or `fast` -> `priority`)
  -d, --data <JSON>           Raw Responses JSON request object
  --stdin                     Read raw Responses JSON request object from stdin
  --raw-sse                   Print raw upstream SSE frames instead of assistant text
  --auth-file <PATH>          Credentials JSON path
  --profile <NAME>            Profile name
  --credentials-json <JSON>   Inline credentials JSON
  -x, --proxy <URL>           Outbound proxy URL
  --base-url <URL>            Custom ChatGPT backend URL
  -h, --help                  Show this help message";

pub const HELP_GATEWAY: &str = "\
sub2api-codex-cli gateway — Run local OpenAI-compatible HTTP forwarding server

Exposes local endpoints backed by your saved ChatGPT Codex credentials (with automatic token refresh):
  POST /v1/responses                HTTP streaming SSE & non-streaming JSON forwarding
  POST /v1/chat/completions         Chat Completions -> Codex Responses conversion (streaming & JSON)
  GET  /v1/quota (or /v1/usage)     Account quota windows & credits JSON
  GET  /v1/reset-credits            List rate-limit reset cards JSON
  POST /v1/reset-credits/consume    Spend a rate-limit reset card (`{\"credit_id\"?: \"...\"}`)
  GET  /healthz                     Health check (no auth required)

USAGE:
  sub2api-codex-cli gateway [--bind <HOST:PORT>] [--api-key <KEY>] [account options]

OPTIONS:
  --bind <HOST:PORT>          Listen address (default: 127.0.0.1:8787)
  --api-key <KEY>             Require `Authorization: Bearer <KEY>` or `x-api-key: <KEY>` from local clients
  --auth-file <PATH>          Credentials JSON path
  --profile <NAME>            Profile name
  -x, --proxy <URL>           Outbound proxy URL
  --base-url <URL>            Custom ChatGPT backend URL
  -h, --help                  Show this help message";

pub const HELP_SERVE: &str = "\
sub2api-codex-cli serve — Internal loopback transport bridge for sub2api Core

Endpoints: POST /http (one upstream HTTP request), GET /ws (upgrade to an
upstream Responses WebSocket dialed with the official Codex fingerprint).

USAGE:
  sub2api-codex-cli serve [--unix <socket_path> | --bind <addr>]

OPTIONS:
  --unix <socket_path>  Listen on a Unix domain socket (Unix platforms only)
  --bind <addr>         Loopback TCP listen address (default: 127.0.0.1:0)
  -h, --help            Show this help message";

pub const HELP_REQUEST: &str = "\
sub2api-codex-cli request — Execute a raw HTTP request through the Codex TLS/zstd transport pool (auto-selects HTTP/2 rustls or HTTP/1.1 Linux OpenSSL by identity)

USAGE:
  sub2api-codex-cli request --url <URL> [options]

OPTIONS:
  --url <URL>                 Target URL (may also be passed as first positional argument)
  -X, --method <METHOD>       HTTP method (default: GET, or POST when --data is set)
  -H, --header <NAME:VALUE>   Request header (repeatable)
  -d, --data <BODY>           Request body string
  --stdin                     Read request body from stdin
  -x, --proxy <URL>           Outbound proxy URL (http://, https://, socks5://)
  --cookie-scope <SCOPE>      Explicit cookie & connection-pool isolation scope
  --compress-zstd             Enable zstd level-3 request compression (for chatgpt.com or --allow-private)
  -L, --follow-redirects      Follow HTTP redirects
  --allow-private             Allow loopback/private destination IPs
  -i, --include               Include HTTP status and response headers in output
  -h, --help                  Show this help message";

pub(crate) fn help_text_for(topic: Option<&str>) -> Result<&'static str, String> {
    match topic.map(str::trim).filter(|s| !s.is_empty()) {
        None | Some("help") | Some("--help") | Some("-h") => Ok(TOP_HELP),
        Some("version") => Ok(HELP_VERSION),
        Some("login") => Ok(HELP_LOGIN),
        Some("status") => Ok(HELP_STATUS),
        Some("logout") => Ok(HELP_LOGOUT),
        Some("test") => Ok(HELP_TEST),
        Some("quota" | "usage") => Ok(HELP_QUOTA),
        Some("reset-credits" | "resets" | "reset-card" | "reset-cards") => Ok(HELP_RESET_CREDITS),
        Some("responses") => Ok(HELP_RESPONSES),
        Some("gateway") => Ok(HELP_GATEWAY),
        Some("serve") => Ok(HELP_SERVE),
        Some("request") => Ok(HELP_REQUEST),
        Some(other) => Err(format!("unknown help topic {other:?}\n\n{TOP_HELP}")),
    }
}
