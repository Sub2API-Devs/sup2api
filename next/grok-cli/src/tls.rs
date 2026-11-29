use std::env;
use std::fs;
use std::net::{IpAddr, Ipv4Addr, SocketAddr};
use std::path::Path;
use std::sync::OnceLock;

use tokio::net::lookup_host;
use url::Url;

static PROVIDER_INIT: OnceLock<()> = OnceLock::new();

pub fn ensure_rustls_crypto_provider() {
    PROVIDER_INIT.get_or_init(|| {
        let _ = rustls::crypto::ring::default_provider().install_default();
    });
}

/// Reads optional custom CA PEM bytes from `GROK_EXTRA_CA_BUNDLE`,
/// `SSL_CERT_FILE`, and any custom directories in `SSL_CERT_DIR` (matching
/// `xai-grok-extra-ca`).
pub fn load_custom_ca_pem() -> Result<Option<Vec<u8>>, String> {
    let mut combined = Vec::new();

    for var in ["GROK_EXTRA_CA_BUNDLE", "SSL_CERT_FILE"] {
        if let Ok(val) = env::var(var) {
            let trimmed = val.trim();
            if !trimmed.is_empty() {
                let bytes = fs::read(trimmed)
                    .map_err(|e| format!("read custom CA file {trimmed} ({var}): {e}"))?;
                combined.extend_from_slice(&bytes);
                combined.push(b'\n');
            }
        }
    }

    if let Ok(dir_val) = env::var("SSL_CERT_DIR") {
        let trimmed = dir_val.trim();
        if !trimmed.is_empty() {
            for dir in env::split_paths(trimmed) {
                if dir == Path::new("/etc/ssl/certs") {
                    continue;
                }
                append_dir_pem_certs(&dir, &mut combined);
            }
        }
    }

    if combined.is_empty() {
        Ok(None)
    } else {
        Ok(Some(combined))
    }
}

fn append_dir_pem_certs(dir: &Path, out: &mut Vec<u8>) {
    let Ok(entries) = fs::read_dir(dir) else {
        return;
    };
    for entry in entries.flatten() {
        let path = entry.path();
        if !path.is_file() {
            continue;
        }
        let ext = path
            .extension()
            .and_then(|s| s.to_str())
            .unwrap_or_default()
            .to_ascii_lowercase();
        if !matches!(ext.as_str(), "pem" | "crt" | "cer") {
            continue;
        }
        if let Ok(bytes) = fs::read(&path) {
            if bytes.windows(11).any(|w| w == b"-----BEGIN ") {
                out.extend_from_slice(&bytes);
                out.push(b'\n');
            }
        }
    }
}

/// Checks whether an IP address is publicly routable (1:1 parity with Go `netguard`).
pub fn is_public_ip(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v4) => {
            let octets = v4.octets();
            if octets[0] == 0
                || v4.is_private()
                || v4.is_loopback()
                || v4.is_link_local()
                || v4.is_broadcast()
                || v4.is_documentation()
                || v4.is_unspecified()
                || v4.is_multicast()
            {
                return false;
            }
            if octets[0] == 100 && (octets[1] & 0b1100_0000) == 0b0100_0000 {
                return false;
            }
            if octets[0] == 192 && octets[1] == 0 && octets[2] == 0 {
                return false;
            }
            if octets[0] == 198 && (octets[1] == 18 || octets[1] == 19) {
                return false;
            }
            if octets[0] >= 224 {
                return false;
            }
            true
        }
        IpAddr::V6(v6) => {
            if let Some(v4) = v6.to_ipv4_mapped() {
                return is_public_ip(IpAddr::V4(v4));
            }
            let s = v6.segments();
            if v6.is_loopback() || v6.is_unspecified() || v6.is_multicast() {
                return false;
            }
            if s[0..6] == [0, 0, 0, 0, 0, 0] {
                let v4 =
                    Ipv4Addr::new((s[6] >> 8) as u8, s[6] as u8, (s[7] >> 8) as u8, s[7] as u8);
                return is_public_ip(IpAddr::V4(v4));
            }
            if s[0] == 0x0064 && s[1] == 0xff9b && (s[2..6] == [0, 0, 0, 0] || s[2] == 0x0001) {
                return false;
            }
            if s[0] == 0x0100 && s[1..4] == [0, 0, 0] {
                return false;
            }
            if s[0] == 0x2001 && (s[1] == 0x0000 || s[1] == 0x0db8) {
                return false;
            }
            if s[0] == 0x2002 {
                let v4 =
                    Ipv4Addr::new((s[1] >> 8) as u8, s[1] as u8, (s[2] >> 8) as u8, s[2] as u8);
                return is_public_ip(IpAddr::V4(v4));
            }
            if (s[0] & 0xfe00) == 0xfc00 || (s[0] & 0xffc0) == 0xfe80 || (s[0] & 0xffc0) == 0xfec0 {
                return false;
            }
            true
        }
    }
}

pub fn is_blocked_hostname(clean_host: &str) -> bool {
    let lower = clean_host.trim_end_matches('.').to_ascii_lowercase();
    lower == "localhost" || lower.ends_with(".localhost")
}

/// Validates a target or proxy URL against SSRF policy and returns resolved
/// socket addresses when dialing directly.
pub async fn check_and_resolve_url(
    url: &Url,
    allow_private: bool,
    proxied: bool,
    allow_userinfo: bool,
) -> Result<Vec<SocketAddr>, String> {
    if !allow_userinfo && (!url.username().is_empty() || url.password().is_some()) {
        return Err("invalid URL: embedded credentials are not allowed".to_string());
    }
    let Some(host) = url.host_str() else {
        return Err("target URL has no host".to_string());
    };
    let clean_host = host
        .trim_start_matches('[')
        .trim_end_matches(']')
        .trim_end_matches('.');
    if clean_host.is_empty() {
        return Err("target URL has empty host".to_string());
    }
    let Some(port) = url.port_or_known_default() else {
        return Err("target URL has no port".to_string());
    };
    if !allow_private && is_blocked_hostname(clean_host) {
        return Err("private or non-public upstream address is not allowed".to_string());
    }
    if let Ok(ip) = clean_host.parse::<IpAddr>() {
        if !allow_private && !is_public_ip(ip) {
            return Err("private or non-public upstream address is not allowed".to_string());
        }
        return Ok(vec![SocketAddr::new(ip, port)]);
    }
    if proxied {
        return Ok(Vec::new());
    }
    let resolved: Vec<SocketAddr> = lookup_host((clean_host, port))
        .await
        .map_err(|e| format!("resolve {clean_host}:{port}: {e}"))?
        .collect();
    if resolved.is_empty() {
        return Err(format!("resolve {clean_host}:{port}: no addresses"));
    }
    if !allow_private && resolved.iter().any(|sa| !is_public_ip(sa.ip())) {
        return Err("private or non-public upstream address is not allowed".to_string());
    }
    Ok(resolved)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn public_ip_guard_blocks_private_and_allows_public() {
        for blocked in [
            "0.1.2.3",
            "127.0.0.1",
            "10.0.0.1",
            "192.168.1.5",
            "169.254.169.254",
            "100.64.0.1",
            "192.0.0.1",
            "198.18.0.1",
            "::1",
            "64:ff9b::1",
            "100::1",
            "2001::1",
            "2002:7f00:0001::1",
            "fc00::1",
            "fec0::1",
        ] {
            assert!(
                !is_public_ip(blocked.parse().unwrap()),
                "expected {blocked} blocked"
            );
        }
        assert!(is_public_ip("1.1.1.1".parse().unwrap()));
        assert!(is_blocked_hostname("localhost."));
        assert!(is_blocked_hostname("sub.localhost"));
    }
}
