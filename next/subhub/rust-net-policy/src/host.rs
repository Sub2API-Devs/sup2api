//! Classification of the host part of a URL.

use std::net::{IpAddr, Ipv4Addr};

use crate::{is_forbidden_ip, ADDRESS_NOT_ALLOWED};

/// `host` without the brackets of an IPv6 literal and the dot of a rooted name.
pub fn clean_host(host: &str) -> &str {
    host.trim_start_matches('[')
        .trim_end_matches(']')
        .trim_end_matches('.')
}

/// Reports whether `host` names a cloud instance metadata service.
pub fn is_metadata_hostname(host: &str) -> bool {
    let host = clean_host(host).to_ascii_lowercase();
    matches!(
        host.as_str(),
        "metadata" | "metadata.goog" | "metadata.google.internal"
    ) || host.ends_with(".metadata.google.internal")
}

/// Reports whether `host` is `localhost` or a name below it.
pub fn is_blocked_hostname(host: &str) -> bool {
    let host = clean_host(host).to_ascii_lowercase();
    host == "localhost" || host.ends_with(".localhost")
}

/// Reports whether `host` is a name without a dot, like those of a container network.
pub fn is_single_label_hostname(host: &str) -> bool {
    let host = clean_host(host);
    !host.is_empty() && !host.contains('.') && host.parse::<IpAddr>().is_err()
}

/// Reports whether the last label of `host` is a number. System resolvers read such a host
/// as an IPv4 address in short, octal or hexadecimal form (`127.1`, `0x7f000001`).
fn ends_in_number(host: &str) -> bool {
    let last = host.rsplit('.').next().unwrap_or_default();
    match last.strip_prefix("0x").or_else(|| last.strip_prefix("0X")) {
        Some(hex) => hex.bytes().all(|b| b.is_ascii_hexdigit()),
        None => !last.is_empty() && last.bytes().all(|b| b.is_ascii_digit()),
    }
}

/// Reads `host` like `inet_aton`.
fn parse_numeric_ipv4(host: &str) -> Option<Ipv4Addr> {
    let parts = host
        .split('.')
        .map(|part| {
            let hex = part.strip_prefix("0x").or_else(|| part.strip_prefix("0X"));
            let (digits, radix) = match hex {
                Some(hex) => (hex, 16),
                None if part.len() > 1 && part.starts_with('0') => (part, 8),
                None => (part, 10),
            };
            if hex == Some("") {
                return Some(0);
            }
            u32::from_str_radix(digits, radix).ok()
        })
        .collect::<Option<Vec<u32>>>()?;
    let (&last, leading) = parts.split_last()?;
    if leading.len() > 3 || leading.iter().any(|&p| p > 0xff) {
        return None;
    }
    // The last part fills all bytes the leading ones leave.
    let free_bits = 32 - 8 * leading.len() as u32;
    if u64::from(last) >= 1 << free_bits {
        return None;
    }
    let high = leading
        .iter()
        .enumerate()
        .fold(0, |acc, (i, &p)| acc | p << (24 - 8 * i));
    Some(Ipv4Addr::from(high | last))
}

/// Decides on `host` without resolving it. Returns the address of an IP literal, `None` for
/// a name that still has to be resolved and checked with `check_resolved_addrs`.
pub fn check_host(
    host: &str,
    allow_private: bool,
    allow_single_label: bool,
) -> Result<Option<IpAddr>, &'static str> {
    let host = clean_host(host);
    if host.is_empty() || is_metadata_hostname(host) {
        return Err(ADDRESS_NOT_ALLOWED);
    }
    if let Ok(ip) = host.parse::<IpAddr>() {
        if is_forbidden_ip(ip, allow_private) {
            return Err(ADDRESS_NOT_ALLOWED);
        }
        return Ok(Some(ip));
    }
    if ends_in_number(host) {
        let forbidden =
            parse_numeric_ipv4(host).is_some_and(|v4| is_forbidden_ip(v4.into(), allow_private));
        if !allow_private || forbidden {
            return Err(ADDRESS_NOT_ALLOWED);
        }
    }
    if !allow_private
        && (is_blocked_hostname(host) || (!allow_single_label && is_single_label_hostname(host)))
    {
        return Err(ADDRESS_NOT_ALLOWED);
    }
    Ok(None)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn metadata_names_are_refused_under_every_policy() {
        for host in [
            "metadata",
            "METADATA.",
            "metadata.goog",
            "Metadata.Google.Internal.",
            "x.metadata.google.internal",
        ] {
            assert!(is_metadata_hostname(host), "{host}");
            assert!(check_host(host, true, true).is_err(), "{host}");
        }
        for host in ["metadata.example.com", "mymetadata.google.internal"] {
            assert!(!is_metadata_hostname(host), "{host}");
            assert_eq!(check_host(host, false, false), Ok(None), "{host}");
        }
    }

    #[test]
    fn local_names_need_allow_private() {
        for host in ["localhost", "LOCALHOST.", "api.localhost"] {
            assert!(check_host(host, false, true).is_err(), "{host}");
            assert_eq!(check_host(host, true, false), Ok(None), "{host}");
        }
        assert!(!is_blocked_hostname("notlocalhost"));
        assert!(check_host("valkey", false, false).is_err());
        assert_eq!(check_host("valkey", false, true), Ok(None));
        assert_eq!(check_host("valkey", true, false), Ok(None));
        assert!(!is_single_label_hostname("[::1]"));
        for empty in ["", ".", "[]"] {
            assert!(check_host(empty, true, true).is_err(), "{empty:?}");
        }
    }

    #[test]
    fn address_literals_are_returned_when_allowed() {
        let ip = |s: &str| Ok(Some(s.parse().unwrap()));
        assert_eq!(check_host("1.1.1.1", false, false), ip("1.1.1.1"));
        assert_eq!(
            check_host("[2606:4700::1]", false, false),
            ip("2606:4700::1")
        );
        assert_eq!(check_host("10.0.0.1", true, false), ip("10.0.0.1"));
        assert!(check_host("10.0.0.1", false, true).is_err());
        assert!(check_host("[::ffff:169.254.169.254]", true, true).is_err());
    }

    #[test]
    fn numeric_hosts_are_read_like_inet_aton() {
        for (host, want) in [
            ("127.1", Some("127.0.0.1")),
            ("0x7f.0.0.1", Some("127.0.0.1")),
            ("0177.0.0.01", Some("127.0.0.1")),
            ("2852039166", Some("169.254.169.254")),
            ("0xA9FEA9FE", Some("169.254.169.254")),
            ("169.254.43518", Some("169.254.169.254")),
            ("1.2.3.0x", Some("1.2.3.0")),
            ("4294967295", Some("255.255.255.255")),
            ("4294967296", None),
            ("1.2.3.256", None),
            ("256.1", None),
            ("1.2.3.4.5", None),
            ("1..2", None),
            ("08.1", None),
            ("a.1", None),
        ] {
            assert!(ends_in_number(host), "{host}");
            let want = want.map(|s| s.parse().unwrap());
            assert_eq!(parse_numeric_ipv4(host), want, "{host}");
            assert!(check_host(host, false, true).is_err(), "{host}");
        }
        assert_eq!(check_host("127.1", true, true), Ok(None));
        for metadata in [
            "2852039166",
            "169.254.43518",
            "0xa9fea9fe",
            "0144.100.100.200",
        ] {
            assert!(check_host(metadata, true, true).is_err(), "{metadata}");
        }
        for name in ["proxy-1", "1.example.com", "0x7f.example", "0xyz"] {
            assert!(!ends_in_number(name), "{name}");
        }
    }
}
