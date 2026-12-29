//! Partition key that isolates connection pools and session slots per account, proxy and
//! upstream user.

use aws_lc_rs::digest::{digest, SHA256};
use url::Url;

pub(crate) fn hex_encode(bytes: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for &b in bytes {
        out.push(HEX[(b >> 4) as usize] as char);
        out.push(HEX[(b & 0x0f) as usize] as char);
    }
    out
}

fn find_header_value<'a>(headers: &'a [(String, String)], name: &str) -> Option<&'a str> {
    headers
        .iter()
        .find(|(k, _)| k.eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
        .filter(|v| !v.is_empty())
}

fn proxy_fingerprint(proxy: Option<&str>) -> String {
    let Some(raw) = proxy.map(str::trim).filter(|s| !s.is_empty()) else {
        return "direct".to_string();
    };
    let normalized = match Url::parse(raw) {
        Ok(parsed) => format!("{}{}", parsed.scheme(), &raw[parsed.scheme().len()..]),
        Err(_) => raw.to_string(),
    };
    let d = digest(&SHA256, normalized.as_bytes());
    hex_encode(&d.as_ref()[..8])
}

/// Derives a partition-isolated scope key combining:
/// 1. Base scope (`explicit` e.g. `"account:<id>"` or standalone fallback);
/// 2. Normalized outbound `proxy` fingerprint (`"direct"` or 16-char hex SHA-256);
/// 3. Stable upstream user identity fingerprint (`x-grok-user-id` or `x-userid`,
///    intentionally excluding `authorization` when `explicit` scope is provided so
///    hourly `access_token` refreshes on the same account & proxy keep their connections
///    while proxy switches or re-authorized `user_id`s get new ones).
pub fn resolve_account_scope(
    explicit: Option<&str>,
    proxy: Option<&str>,
    headers: &[(String, String)],
) -> String {
    let uid = find_header_value(headers, "x-grok-user-id")
        .or_else(|| find_header_value(headers, "x-userid"));

    let base = if let Some(s) = explicit.map(str::trim).filter(|s| !s.is_empty()) {
        s.to_string()
    } else if let Some(u) = uid {
        format!("user:{u}")
    } else if let Some(auth) = find_header_value(headers, "authorization") {
        let d = digest(&SHA256, auth.as_bytes());
        format!("auth:{}", hex_encode(&d.as_ref()[..12]))
    } else {
        "default".to_string()
    };

    let proxy_fp = proxy_fingerprint(proxy);
    let id_fp = match uid {
        Some(u) => {
            let d = digest(&SHA256, u.as_bytes());
            hex_encode(&d.as_ref()[..8])
        }
        None => "none".to_string(),
    };
    format!("{base}|proxy:{proxy_fp}|id:{id_fp}")
}

#[cfg(test)]
mod tests {
    use super::*;

    fn headers(token: &str, uid_name: &str, uid: &str) -> Vec<(String, String)> {
        vec![
            ("Authorization".to_string(), format!("Bearer {token}")),
            (uid_name.to_string(), uid.to_string()),
        ]
    }

    #[test]
    fn scope_changes_with_account_proxy_and_user_but_not_with_the_token() {
        let proxy_a = Some("socks5://127.0.0.1:1080");
        let first = headers("hour-1", "x-grok-user-id", "user-1");
        let base = resolve_account_scope(Some("account:42"), proxy_a, &first);
        for (account, proxy, uid) in [
            ("account:43", proxy_a, "user-1"),
            ("account:42", Some("socks5://127.0.0.1:1081"), "user-1"),
            ("account:42", None, "user-1"),
            ("account:42", proxy_a, "user-2"),
        ] {
            let other = headers("hour-1", "x-grok-user-id", uid);
            assert_ne!(base, resolve_account_scope(Some(account), proxy, &other));
        }
        let rotated = headers("hour-2", "x-userid", "user-1");
        let same = resolve_account_scope(
            Some("account:42"),
            Some("SOCKS5://127.0.0.1:1080"),
            &rotated,
        );
        assert_eq!(base, same);
    }
}
