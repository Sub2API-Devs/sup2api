//! Proxy URLs.

use std::net::IpAddr;

use url::Url;

use crate::{clean_host, validate_url_policy};

/// Validates the scheme (`http`, `https`, `socks5`, `socks5h`) and address of a proxy URL
/// and returns it with a lowercase scheme and otherwise unchanged.
///
/// With `upgrade_socks5_to_remote_dns`, `socks5` becomes `socks5h`: the proxy resolves the
/// target, whose name then never reaches the DNS of this host. The official clients differ
/// here, so each helper states what it needs.
pub fn normalize_proxy_url(
    raw: &str,
    allow_private: bool,
    upgrade_socks5_to_remote_dns: bool,
) -> Result<String, String> {
    let invalid = |e: url::ParseError| format!("invalid proxy URL: {e}");
    let raw = raw.trim();
    let parsed = Url::parse(raw).map_err(invalid)?;
    let scheme = match parsed.scheme() {
        "socks5" if upgrade_socks5_to_remote_dns => "socks5h",
        scheme @ ("http" | "https" | "socks5" | "socks5h") => scheme,
        other => return Err(format!("unsupported proxy scheme {other}")),
    };
    if parsed.fragment().is_some() {
        return Err("invalid proxy URL: fragments are not allowed".to_string());
    }
    let normalized = format!("{scheme}{}", &raw[parsed.scheme().len()..]);
    let url = Url::parse(&normalized).map_err(invalid)?;
    validate_url_policy(&url, allow_private, true)?;
    Ok(normalized)
}

/// The name of a proxy that may resolve to a private address, for the DNS check to tell it
/// from the targets. `None` if private proxies are not allowed or the host is an address.
pub fn extract_private_proxy_domain_host(
    proxy_url: Option<&str>,
    allow_private_proxy: bool,
) -> Option<String> {
    if !allow_private_proxy {
        return None;
    }
    let parsed = Url::parse(proxy_url?).ok()?;
    let host = clean_host(parsed.host_str()?);
    if host.is_empty() || host.parse::<IpAddr>().is_ok() {
        return None;
    }
    Some(host.to_ascii_lowercase())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn socks5_is_kept_or_upgraded_as_asked() {
        for (raw, kept, upgraded) in [
            (
                "socks5://1.1.1.1:1080",
                "socks5://1.1.1.1:1080",
                "socks5h://1.1.1.1:1080",
            ),
            (
                " SOCKS5://user:p%40ss@1.1.1.1:1080\n",
                "socks5://user:p%40ss@1.1.1.1:1080",
                "socks5h://user:p%40ss@1.1.1.1:1080",
            ),
            (
                "Socks5h://proxy.test",
                "socks5h://proxy.test",
                "socks5h://proxy.test",
            ),
            (
                "HTTP://proxy.test:80",
                "http://proxy.test:80",
                "http://proxy.test:80",
            ),
            (
                "https://proxy.test",
                "https://proxy.test",
                "https://proxy.test",
            ),
        ] {
            assert_eq!(normalize_proxy_url(raw, false, false).unwrap(), kept);
            assert_eq!(normalize_proxy_url(raw, false, true).unwrap(), upgraded);
        }
    }

    #[test]
    fn bad_proxy_urls_are_refused() {
        for (raw, private, want) in [
            ("", true, "invalid proxy URL"),
            ("proxy.test", true, "invalid proxy URL"),
            ("http://proxy.test:65536", true, "invalid proxy URL"),
            ("http://proxy.test:8080#x", true, "fragments"),
            ("socks5://proxy.test:0", true, "no valid port"),
            ("socks5://", true, "host"),
            ("socks4://1.1.1.1:1080", true, "unsupported proxy scheme"),
            ("ftp://1.1.1.1:21", true, "unsupported proxy scheme"),
            ("socks5://127.0.0.1:1080", false, "not allowed"),
            ("http://[::1]:8080", false, "not allowed"),
            ("socks5://0x7f.1:1080", false, "not allowed"),
            ("http://169.254.169.254:80", true, "not allowed"),
            // The host of a socks URL is not normalized by the URL parser.
            ("socks5h://2852039166:80", true, "not allowed"),
            ("socks5://metadata.google.internal:80", true, "not allowed"),
        ] {
            for upgrade in [false, true] {
                let err = normalize_proxy_url(raw, private, upgrade).unwrap_err();
                assert!(err.contains(want), "{raw}: {err}");
            }
        }
        assert!(normalize_proxy_url("socks5://127.0.0.1:1080", true, false).is_ok());
    }

    #[test]
    fn only_named_private_proxies_get_a_dns_exception() {
        let host = |url, allowed| extract_private_proxy_domain_host(Some(url), allowed);
        assert_eq!(
            host("http://Warp-Proxy.Internal.:8080", true).as_deref(),
            Some("warp-proxy.internal")
        );
        assert_eq!(host("http://warp-proxy.internal:8080", false), None);
        assert_eq!(host("socks5://127.0.0.1:1080", true), None);
        assert_eq!(host("socks5://[::1]:1080", true), None);
        assert_eq!(extract_private_proxy_domain_host(None, true), None);
    }
}
