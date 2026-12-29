//! Classification of IP addresses.

use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};

/// The IPv4 addresses `v6` may stand for: IPv4-mapped, IPv4-compatible, 6to4
/// (`2002::/16`) and NAT64. The local-use NAT64 prefix `64:ff9b:1::/48` may be split into
/// longer ones, so every position RFC 6052 allows in it is returned.
fn embedded_ipv4s(v6: Ipv6Addr) -> impl Iterator<Item = Ipv4Addr> {
    let o = v6.octets();
    let at = |i: [usize; 4]| Some(Ipv4Addr::from(i.map(|i| o[i])));
    let last = at([12, 13, 14, 15]);
    let found = match v6.segments() {
        [0, 0, 0, 0, 0, 0 | 0xffff, ..] | [0x0064, 0xff9b, 0, 0, 0, 0, ..] => {
            [last, None, None, None]
        }
        [0x0064, 0xff9b, 1, ..] => [
            last,
            at([6, 7, 9, 10]),
            at([7, 9, 10, 11]),
            at([9, 10, 11, 12]),
        ],
        [0x2002, ..] => [at([2, 3, 4, 5]), None, None, None],
        _ => [None; 4],
    };
    found.into_iter().flatten()
}

/// Reports whether `ip` belongs to a cloud instance metadata service: `169.254.0.0/16`,
/// `100.100.100.200` or `fd00:ec2::/32`, also when an IPv6 address embeds the IPv4 one.
/// These are refused even when private addresses are allowed.
pub fn is_cloud_metadata_ip(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v4) => v4.is_link_local() || v4 == Ipv4Addr::new(100, 100, 100, 200),
        IpAddr::V6(v6) => {
            matches!(v6.segments(), [0xfd00, 0x0ec2, ..])
                || embedded_ipv4s(v6).any(|v4| is_cloud_metadata_ip(v4.into()))
        }
    }
}

/// Reports whether connecting to `ip` is refused under the given policy.
pub fn is_forbidden_ip(ip: IpAddr, allow_private: bool) -> bool {
    is_cloud_metadata_ip(ip) || (!allow_private && !is_public_ip(ip))
}

/// Reports whether `ip` is publicly routable, like Go `netguard`. NAT64 addresses never
/// count as public, whatever they embed.
pub fn is_public_ip(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v4) => is_public_ipv4(v4),
        IpAddr::V6(v6) => is_public_ipv6(v6),
    }
}

fn is_public_ipv4(v4: Ipv4Addr) -> bool {
    let reserved = matches!(
        v4.octets(),
        [0, ..] | [100, 64..=127, ..] | [192, 0, 0, _] | [198, 18..=19, ..] | [224..=255, ..] // multicast, reserved and broadcast
    );
    !(reserved
        || v4.is_private()
        || v4.is_loopback()
        || v4.is_link_local()
        || v4.is_documentation())
}

fn is_public_ipv6(v6: Ipv6Addr) -> bool {
    match v6.segments() {
        [0, 0, 0, 0, 0, 0 | 0xffff, ..] | [0x2002, ..] => {
            embedded_ipv4s(v6).all(is_public_ipv4)
        }
        [0x0064, 0xff9b, 0, 0, 0, 0, ..]
        | [0x0064, 0xff9b, 1, ..]
        | [0x0100, 0, 0, 0, ..] // discard-only
        | [0x2001, 0 | 0x0db8, ..] // Teredo, documentation
        | [0x3fff, 0..=0x0fff, ..] // documentation
        | [0xfc00..=0xfdff, ..] // unique local
        | [0xfe80..=0xfeff, ..] // link-local, site-local
        | [0xff00..=0xffff, ..] => false, // multicast
        _ => true,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ip(s: &str) -> IpAddr {
        s.parse().unwrap()
    }

    #[test]
    fn public_addresses_are_allowed() {
        for s in [
            "1.1.1.1",
            "8.8.8.8",
            "100.63.255.255",
            "100.128.0.1",
            "172.32.0.1",
            "198.20.0.1",
            "223.255.255.255",
            "2606:4700:4700::1111",
            "::ffff:1.1.1.1",
            "2002:0808:0808::1",
        ] {
            assert!(is_public_ip(ip(s)), "{s}");
            assert!(!is_forbidden_ip(ip(s), false), "{s}");
        }
    }

    #[test]
    fn non_public_addresses_need_allow_private() {
        for s in [
            "0.0.0.0",
            "0.1.2.3",
            "10.0.0.1",
            "100.64.0.1",
            "100.127.255.255",
            "127.0.0.1",
            "172.16.0.1",
            "192.0.0.1",
            "192.0.2.1",
            "192.168.1.5",
            "198.18.0.1",
            "198.51.100.1",
            "203.0.113.1",
            "224.0.0.1",
            "240.0.0.1",
            "255.255.255.255",
            "::",
            "::1",
            "::127.0.0.1",
            "::ffff:10.0.0.1",
            "64:ff9b::1",
            "64:ff9b::808:808",
            "64:ff9b:1::808:808",
            "100::1",
            "2001::1",
            "2001:db8::1",
            "3fff::1",
            "2002:7f00:1::1",
            "fc00::1",
            "fd00::1",
            "fe80::1",
            "fec0::1",
            "ff02::1",
        ] {
            assert!(!is_public_ip(ip(s)), "{s}");
            assert!(is_forbidden_ip(ip(s), false), "{s}");
            assert!(!is_forbidden_ip(ip(s), true), "{s}");
        }
    }

    #[test]
    fn cloud_metadata_is_refused_even_when_private_addresses_are_allowed() {
        for s in [
            "169.254.169.254",
            "169.254.170.2",
            "100.100.100.200",
            "::ffff:169.254.169.254",
            "::169.254.169.254",
            "64:ff9b::a9fe:a9fe",
            "64:ff9b::6464:64c8",
            "2002:a9fe:a9fe::1",
            // 64:ff9b:1::/48 split as /96, /48, /56 and /64.
            "64:ff9b:1::a9fe:a9fe",
            "64:ff9b:1:a9fe:a9:fe00::",
            "64:ff9b:1:a9:fe:a9fe::",
            "64:ff9b:1:0:a9:fea9:fe00:0",
            "fd00:ec2::254",
            "fd00:ec2:1::23",
        ] {
            assert!(is_cloud_metadata_ip(ip(s)), "{s}");
            assert!(is_forbidden_ip(ip(s), true), "{s}");
            assert!(!is_public_ip(ip(s)), "{s}");
        }
    }
}
