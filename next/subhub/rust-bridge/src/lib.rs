//! Loopback IPC server shared by the sub2api transport helpers
//! (`sub2api-codex-cli serve`, `sub2api-grok-cli serve`).
//!
//! It owns what both bridges do the same way: `serve` arguments, the bridge
//! token, the ready line, shutdown on a signal or stdin EOF, the private Unix
//! socket or loopback TCP listener, and the request/response envelope. Upstream
//! transports stay in the helpers; this crate has no TLS or HTTP client.

mod args;
mod envelope;
mod listener;
mod ready;
mod serve;
mod shutdown;

pub use args::{parse_serve_args, read_bridge_token_from_env, ServeListenTarget};
pub use envelope::{
    constant_time_eq, decode_meta, encode_resp_meta, error_response, full_body, healthz_response,
    redact_url_userinfo, sanitize_bridge_error_ascii, verify_request_token,
};
pub use listener::{bind_loopback_tcp, BridgeAccept};
#[cfg(unix)]
pub use listener::{prepare_unix_listener, UnixSocketGuard};
pub use ready::{format_ready_banner, write_ready_banner, ReadyBanner};
pub use serve::{serve_listener, serve_with_handler, ServeOptions};
pub use shutdown::{shutdown_signal, spawn_shutdown_watcher};

pub const HEADER_BRIDGE_TOKEN: &str = "x-sub2api-bridge-token";
pub const HEADER_BRIDGE_META: &str = "x-sub2api-bridge-meta";
pub const HEADER_BRIDGE_RESP: &str = "x-sub2api-bridge-resp";
pub const HEADER_BRIDGE_ERROR: &str = "x-sub2api-bridge-error";
pub const DEFAULT_SERVE_BIND: &str = "127.0.0.1:0";
/// Prefix of `X-Sub2api-Bridge-Error` when the helper refuses for its own
/// capacity (CONTRACTS §157.2): the core switches accounts without cooling.
pub const LOCAL_CAPACITY_PREFIX: &str = "local capacity: ";
pub const MIN_BRIDGE_TOKEN_LEN: usize = 16;

pub type BoxBody = http_body_util::combinators::BoxBody<bytes::Bytes, std::io::Error>;
