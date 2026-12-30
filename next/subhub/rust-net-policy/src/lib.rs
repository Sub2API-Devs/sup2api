//! Outbound address policy shared by the sub2api transport helpers
//! (`sub2api-codex-cli`, `sub2api-grok-cli`).
//!
//! Pure decisions about addresses, host names, proxy URLs, DNS answers and redirect
//! targets. The helpers resolve names, dial, and plug these decisions into their HTTP
//! clients themselves; this crate does no I/O and has no TLS or HTTP dependency.

mod dns;
mod host;
mod ip;
mod proxy;
mod target;

pub use dns::{check_lookup_host, check_resolved_addrs};
pub use host::{
    check_host, clean_host, is_blocked_hostname, is_metadata_hostname, is_single_label_hostname,
};
pub use ip::{is_cloud_metadata_ip, is_forbidden_ip, is_public_ip};
pub use proxy::{check_proxied_target, extract_private_proxy_domain_host, normalize_proxy_url};
pub use target::{is_redirect_target_allowed, validate_url_policy, MAX_REDIRECTS};

/// What every refused address or host is reported as.
pub const ADDRESS_NOT_ALLOWED: &str = "private or non-public upstream address is not allowed";
