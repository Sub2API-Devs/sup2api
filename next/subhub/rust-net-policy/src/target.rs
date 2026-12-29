//! Checks of request targets and redirects.

use url::Url;

use crate::{check_host, clean_host, ADDRESS_NOT_ALLOWED};

/// How many redirects a helper follows.
pub const MAX_REDIRECTS: usize = 10;

const CREDENTIALS_NOT_ALLOWED: &str = "invalid URL: embedded credentials are not allowed";

fn has_userinfo(url: &Url) -> bool {
    !url.username().is_empty() || url.password().is_some()
}

fn has_valid_port(url: &Url) -> bool {
    url.port_or_known_default()
        .or_else(|| matches!(url.scheme(), "socks5" | "socks5h").then_some(1080))
        .is_some_and(|port| port > 0)
}

/// Validates a target or proxy URL without resolving its host. Names, also those without a
/// dot, are checked again once they are resolved.
pub fn validate_url_policy(
    url: &Url,
    allow_private: bool,
    allow_userinfo: bool,
) -> Result<(), String> {
    if !allow_userinfo && has_userinfo(url) {
        return Err(CREDENTIALS_NOT_ALLOWED.to_string());
    }
    let Some(host) = url.host_str() else {
        return Err("target URL has no host".to_string());
    };
    if clean_host(host).is_empty() {
        return Err("target URL has empty host".to_string());
    }
    if !has_valid_port(url) {
        return Err("target URL has no valid port".to_string());
    }
    check_host(host, allow_private, true)?;
    Ok(())
}

/// Decides whether a redirect to `url` may be followed. Unless private addresses are
/// allowed, that excludes names without a dot and the host of a private proxy, which the
/// DNS check lets through for the proxy's sake.
pub fn is_redirect_target_allowed(
    url: &Url,
    allow_private: bool,
    allowed_private_proxy_host: Option<&str>,
) -> Result<(), &'static str> {
    if !matches!(url.scheme(), "http" | "https") {
        return Err("unsupported redirect scheme");
    }
    if has_userinfo(url) {
        return Err(CREDENTIALS_NOT_ALLOWED);
    }
    if !has_valid_port(url) {
        return Err("target URL has no valid port");
    }
    let host = url.host_str().unwrap_or_default();
    check_host(host, allow_private, false)?;
    if !allow_private
        && allowed_private_proxy_host.is_some_and(|p| clean_host(host).eq_ignore_ascii_case(p))
    {
        return Err(ADDRESS_NOT_ALLOWED);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn url(s: &str) -> Url {
        Url::parse(s).unwrap()
    }

    #[test]
    fn targets_are_checked_without_dns() {
        let check = |u: &str, private, userinfo| validate_url_policy(&url(u), private, userinfo);
        assert_eq!(
            check("https://chatgpt.com/backend-api", false, false),
            Ok(())
        );
        assert_eq!(check("http://valkey:6379/", false, false), Ok(()));
        assert_eq!(check("http://127.0.0.1:8080/", true, false), Ok(()));
        assert_eq!(check("socks5h://u:p@1.1.1.1", false, true), Ok(()));
        for (u, private, userinfo, want) in [
            ("https://u:p@chatgpt.com/", false, false, "credentials"),
            ("https://u@chatgpt.com/", true, false, "credentials"),
            ("mailto:a@b.c", true, true, "no host"),
            ("http://1.1.1.1:0/", true, false, "no valid port"),
            ("foo://1.1.1.1/", true, false, "no valid port"),
            ("http://api.localhost/", false, false, "not allowed"),
            ("http://127.1/", false, false, "not allowed"),
            ("http://2852039166/", true, false, "not allowed"),
            ("http://[64:ff9b::a9fe:a9fe]/", true, false, "not allowed"),
            (
                "http://metadata.google.internal/",
                true,
                false,
                "not allowed",
            ),
        ] {
            let err = check(u, private, userinfo).unwrap_err();
            assert!(err.contains(want), "{u}: {err}");
        }
    }

    #[test]
    fn redirects_must_not_lead_inside() {
        let check = |u: &str, private, proxy| is_redirect_target_allowed(&url(u), private, proxy);
        assert_eq!(check("https://api.openai.com/v1", false, None), Ok(()));
        assert_eq!(check("http://valkey:6379/", true, None), Ok(()));
        let proxy = Some("warp.internal");
        assert_eq!(check("http://warp.internal/", true, proxy), Ok(()));
        for (u, private, proxy) in [
            ("ftp://example.com/", true, None),
            ("https://u:p@example.com/", true, None),
            ("http://example.com:0/", true, None),
            ("http://valkey:6379/", false, None),
            ("http://localhost/", false, None),
            ("http://10.0.0.1/", false, None),
            ("http://[2002:7f00:1::]/", false, None),
            ("http://169.254.169.254/latest/", true, None),
            ("http://metadata.goog/", true, None),
            ("http://Warp.Internal./", false, proxy),
        ] {
            assert!(check(u, private, proxy).is_err(), "{u}");
        }
    }
}
