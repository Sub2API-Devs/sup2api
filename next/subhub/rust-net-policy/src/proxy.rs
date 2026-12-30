//! Proxy URLs.

use std::net::IpAddr;

use url::Url;

use crate::{check_host, clean_host, validate_url_policy, ADDRESS_NOT_ALLOWED};

/// Validates the scheme (`http`, `https`, `socks5`, `socks5h`) and address of a proxy URL
/// and returns it with a lowercase scheme and otherwise unchanged. `socks5` and `socks5h`
/// stay what the user configured: neither is ever turned into the other.
pub fn normalize_proxy_url(raw: &str, allow_private: bool) -> Result<String, String> {
    let invalid = |e: url::ParseError| format!("invalid proxy URL: {e}");
    let raw = raw.trim();
    let parsed = Url::parse(raw).map_err(invalid)?;
    let scheme = match parsed.scheme() {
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

/// Reports whether `host` is under a suffix that only private networks resolve.
fn is_internal_suffix(host: &str) -> bool {
    let host = clean_host(host).to_ascii_lowercase();
    host.ends_with(".internal") || host.ends_with(".local")
}

/// Decides on the target of a proxied request by its name alone, before the proxy is dialed.
/// Unless private targets are allowed, names of private networks and of the proxy itself are
/// refused. Addresses the client resolves itself still need `check_resolved_addrs`.
pub fn check_proxied_target(
    host: &str,
    proxy_url: &str,
    allow_private: bool,
) -> Result<(), &'static str> {
    check_host(host, allow_private, false)?;
    let is_proxy_host = || {
        extract_private_proxy_domain_host(Some(proxy_url), true)
            .is_some_and(|proxy| clean_host(host).eq_ignore_ascii_case(&proxy))
    };
    if !allow_private && (is_internal_suffix(host) || is_proxy_host()) {
        return Err(ADDRESS_NOT_ALLOWED);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_the_case_of_the_scheme_is_normalized() {
        for (raw, want) in [
            ("socks5://1.1.1.1:1080", "socks5://1.1.1.1:1080"),
            (
                " SOCKS5://user:p%40ss@1.1.1.1:1080\n",
                "socks5://user:p%40ss@1.1.1.1:1080",
            ),
            ("Socks5h://proxy.test", "socks5h://proxy.test"),
            ("HTTP://proxy.test:80", "http://proxy.test:80"),
            ("HTTPS://proxy.test", "https://proxy.test"),
        ] {
            assert_eq!(normalize_proxy_url(raw, false).unwrap(), want);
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
            let err = normalize_proxy_url(raw, private).unwrap_err();
            assert!(err.contains(want), "{raw}: {err}");
        }
        assert!(normalize_proxy_url("socks5://127.0.0.1:1080", true).is_ok());
    }

    #[test]
    fn proxied_targets_are_judged_by_name() {
        for proxy in [
            "socks5://warp.example.com:1080",
            "socks5h://warp.example.com:1080",
            "http://warp.example.com:8080",
        ] {
            let check = |host, private| check_proxied_target(host, proxy, private);
            assert_eq!(check("chatgpt.com", false), Ok(()));
            for host in [
                "valkey",
                "localhost",
                "10.0.0.1",
                "db.internal",
                "Printer.Local.",
                "Warp.Example.com.",
            ] {
                assert!(check(host, false).is_err(), "{proxy} {host}");
                assert_eq!(check(host, true), Ok(()), "{proxy} {host}");
            }
            for host in ["169.254.169.254", "metadata.google.internal"] {
                assert!(check(host, true).is_err(), "{proxy} {host}");
            }
        }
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
