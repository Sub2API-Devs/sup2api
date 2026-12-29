//! Guarded DNS resolver and redirect policy for `reqwest` on top of `subhub-net-policy`,
//! which decides what may be reached.

use std::io;
use std::net::SocketAddr;

use reqwest::dns::{Addrs, Name, Resolve, Resolving};
use reqwest::redirect::Policy;
use subhub_net_policy::{
    check_host, check_lookup_host, check_resolved_addrs, clean_host, MAX_REDIRECTS,
};
pub(crate) use subhub_net_policy::{
    extract_private_proxy_domain_host, is_blocked_hostname, is_cloud_metadata_ip,
    is_metadata_hostname, is_public_ip, is_redirect_target_allowed, validate_url_policy,
};
use tokio::net::lookup_host;

/// Validates a proxy URL, keeping `socks5` and `socks5h` apart as configured
/// (CONTRACTS §143.1).
pub(crate) fn normalize_proxy_url(
    raw: &str,
    allow_private: bool,
    allow_private_proxy: bool,
) -> Result<String, String> {
    subhub_net_policy::normalize_proxy_url(raw, allow_private || allow_private_proxy, false)
}

pub(crate) struct GuardedDnsResolver {
    pub allow_private_upstream: bool,
    pub allowed_private_proxy_host: Option<String>,
}

async fn resolve_guarded(host: &str, allow_private: bool) -> io::Result<Vec<SocketAddr>> {
    if let Some(ip) = check_lookup_host(host, allow_private)? {
        return Ok(vec![SocketAddr::new(ip, 0)]);
    }
    let addrs: Vec<_> = lookup_host((host, 0)).await?.collect();
    check_resolved_addrs(host, &addrs, allow_private)?;
    Ok(addrs)
}

impl Resolve for GuardedDnsResolver {
    fn resolve(&self, name: Name) -> Resolving {
        let host = clean_host(name.as_str()).to_string();
        let allow_private = self.allow_private_upstream
            || self
                .allowed_private_proxy_host
                .as_deref()
                .is_some_and(|proxy| host.eq_ignore_ascii_case(proxy));
        Box::pin(async move {
            let addrs = resolve_guarded(&host, allow_private).await?;
            Ok(Box::new(addrs.into_iter()) as Addrs)
        })
    }
}

/// Refuses a target that is not public, for requests a private proxy would resolve and
/// reach on our behalf.
pub(crate) async fn ensure_public_resolved_host(host: &str) -> Result<(), String> {
    if check_host(host, false, false)?.is_some() {
        return Ok(());
    }
    match resolve_guarded(host, false).await {
        Ok(_) => Ok(()),
        Err(e) if e.kind() == io::ErrorKind::PermissionDenied => Err(e.to_string()),
        Err(e) => Err(format!("connect failed: {e}")),
    }
}

pub(crate) fn build_redirect_policy(
    follow_redirects: bool,
    allow_private: bool,
    allowed_private_proxy_host: Option<String>,
) -> Policy {
    if !follow_redirects {
        return Policy::none();
    }
    Policy::custom(move |attempt| {
        if attempt.previous().len() >= MAX_REDIRECTS {
            return attempt.error("too many redirects");
        }
        if let Err(msg) = is_redirect_target_allowed(
            attempt.url(),
            allow_private,
            allowed_private_proxy_host.as_deref(),
        ) {
            return attempt.error(msg);
        }
        attempt.follow()
    })
}
