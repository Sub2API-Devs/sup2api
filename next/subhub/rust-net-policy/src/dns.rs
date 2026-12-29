//! Checks around a DNS lookup. The caller does the lookup itself, between the two.

use std::io;
use std::net::{IpAddr, SocketAddr};

use crate::{check_host, is_forbidden_ip, ADDRESS_NOT_ALLOWED};

fn denied() -> io::Error {
    io::Error::new(io::ErrorKind::PermissionDenied, ADDRESS_NOT_ALLOWED)
}

/// Decides whether `host` may be looked up. An IP literal needs no lookup and is returned.
pub fn check_lookup_host(host: &str, allow_private: bool) -> io::Result<Option<IpAddr>> {
    check_host(host, allow_private, true).map_err(|_| denied())
}

/// Refuses the answer to a lookup of `host` if it is empty or any address in it is
/// forbidden, so a public name cannot be rebound to a private address.
pub fn check_resolved_addrs(
    host: &str,
    addrs: &[SocketAddr],
    allow_private: bool,
) -> io::Result<()> {
    if addrs.is_empty() {
        return Err(io::Error::other(format!("resolve {host}: no addresses")));
    }
    if addrs
        .iter()
        .any(|addr| is_forbidden_ip(addr.ip(), allow_private))
    {
        return Err(denied());
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hosts_are_checked_before_the_lookup() {
        let kind = |host, private| check_lookup_host(host, private).map_err(|e| e.kind());
        let refused = Err(io::ErrorKind::PermissionDenied);
        assert_eq!(kind("api.x.ai", false), Ok(None));
        assert_eq!(kind("valkey", false), Ok(None));
        assert_eq!(
            kind("[2606:4700::1]", false),
            Ok(Some("2606:4700::1".parse().unwrap()))
        );
        assert_eq!(kind("[::1]", false), refused);
        assert_eq!(kind("localhost", false), refused);
        assert_eq!(kind("localhost", true), Ok(None));
        assert_eq!(kind("metadata", true), refused);
        assert_eq!(kind("2852039166", true), refused);
    }

    #[test]
    fn one_forbidden_address_refuses_the_whole_answer() {
        let check = |ips: &[&str], private| {
            let addrs: Vec<SocketAddr> = ips
                .iter()
                .map(|ip| SocketAddr::new(ip.parse().unwrap(), 0))
                .collect();
            check_resolved_addrs("example.com", &addrs, private).map_err(|e| e.to_string())
        };
        assert_eq!(check(&["1.1.1.1", "2606:4700::1"], false), Ok(()));
        assert_eq!(check(&["10.0.0.1"], true), Ok(()));
        let refused = Err(ADDRESS_NOT_ALLOWED.to_string());
        assert_eq!(check(&["1.1.1.1", "10.0.0.1"], false), refused);
        assert_eq!(check(&["1.1.1.1", "169.254.169.254"], true), refused);
        assert_eq!(check(&["64:ff9b::a9fe:a9fe"], true), refused);
        let empty = check(&[], true).unwrap_err();
        assert_eq!(empty, "resolve example.com: no addresses");
    }
}
