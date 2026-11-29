use std::env;
use std::fs;
use std::net::{IpAddr, Ipv4Addr, SocketAddr};
use std::path::Path;
use std::sync::{Arc, OnceLock};

use rustls::{ClientConfig, RootCertStore};
use rustls_pki_types::pem::PemObject;
use rustls_pki_types::CertificateDer;
use tokio::net::lookup_host;
use url::Url;

static PROVIDER_INIT: OnceLock<()> = OnceLock::new();

pub fn ensure_rustls_crypto_provider() {
    PROVIDER_INIT.get_or_init(|| {
        let _ = rustls::crypto::ring::default_provider().install_default();
    });
}

/// Reads optional custom CA PEM bytes from `CODEX_CA_CERTIFICATE`,
/// `SSL_CERT_FILE`, and any custom directories in `SSL_CERT_DIR` (matching
/// `codex-rs/http-client/src/custom_ca.rs` plus `SSL_CERT_DIR` support).
pub fn load_custom_ca_pem() -> Result<Option<Vec<u8>>, String> {
    let mut combined = Vec::new();

    for var in ["CODEX_CA_CERTIFICATE", "SSL_CERT_FILE"] {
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

pub fn parse_pem_certs(pem: &[u8]) -> Result<Vec<CertificateDer<'static>>, String> {
    let mut certs = Vec::new();
    for item in CertificateDer::pem_slice_iter(pem) {
        let cert = item.map_err(|e| format!("parse custom CA PEM certificate: {e}"))?;
        certs.push(cert);
    }
    if certs.is_empty() {
        return Err("custom CA PEM contains no certificates".to_string());
    }
    Ok(certs)
}

fn load_os_native_roots(root_store: &mut RootCertStore) {
    #[cfg(windows)]
    {
        if let Ok(store) = schannel::cert_store::CertStore::open_current_user("ROOT") {
            for cert in store.certs() {
                let _ = root_store.add(CertificateDer::from(cert.to_der().to_vec()));
            }
        }
    }
    #[cfg(unix)]
    {
        const UNIX_CA_BUNDLES: &[&str] = &[
            "/etc/ssl/certs/ca-certificates.crt",
            "/etc/pki/tls/certs/ca-bundle.crt",
            "/etc/ssl/cert.pem",
            "/etc/ssl/ca-bundle.pem",
        ];
        for bundle in UNIX_CA_BUNDLES {
            if let Ok(bytes) = fs::read(bundle) {
                for cert in CertificateDer::pem_slice_iter(&bytes).flatten() {
                    let _ = root_store.add(cert);
                }
                break;
            }
        }
    }
}

/// Builds a pure-rustls `ClientConfig` with OS native root certificates plus
/// Mozilla WebPKI roots and any custom CA bundle, with empty ALPN (never
/// advertising `h2`, matching `codex-websocket-client`).
pub fn build_rustls_client_config() -> Result<Arc<ClientConfig>, String> {
    ensure_rustls_crypto_provider();
    let mut root_store = RootCertStore::empty();
    root_store.extend(webpki_roots::TLS_SERVER_ROOTS.iter().cloned());
    load_os_native_roots(&mut root_store);
    if let Some(pem) = load_custom_ca_pem()? {
        for cert in parse_pem_certs(&pem)? {
            root_store
                .add(cert)
                .map_err(|e| format!("add custom CA certificate to root store: {e}"))?;
        }
    }
    let cfg = ClientConfig::builder()
        .with_root_certificates(root_store)
        .with_no_client_auth();
    Ok(Arc::new(cfg))
}

/// Matches connection-time TLS protocol negotiation failures that trigger
/// bounded per-origin fallback from `native-tls` to `rustls` in
/// `codex-rs/http-client/src/tls_backend_fallback.rs`.
pub fn is_tls_protocol_negotiation_error(msg: &str) -> bool {
    let lower = msg.to_ascii_lowercase();
    lower.contains("protocol version")
        || lower.contains("bad protocol version")
        || lower.contains("unsupported protocol")
        || lower.contains("tlsv1 alert protocol version")
        || lower.contains("0x80090302")
        || lower.contains("sec_e_unsupported_function")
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
            // 100.64.0.0/10 (CGNAT)
            if octets[0] == 100 && (octets[1] & 0b1100_0000) == 0b0100_0000 {
                return false;
            }
            // 192.0.0.0/24 (IETF protocol assignments)
            if octets[0] == 192 && octets[1] == 0 && octets[2] == 0 {
                return false;
            }
            // 198.18.0.0/15 (benchmarking)
            if octets[0] == 198 && (octets[1] == 18 || octets[1] == 19) {
                return false;
            }
            // 224.0.0.0/4 + 240.0.0.0/4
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
            // ::/96 (IPv4-compatible)
            if s[0..6] == [0, 0, 0, 0, 0, 0] {
                let v4 =
                    Ipv4Addr::new((s[6] >> 8) as u8, s[6] as u8, (s[7] >> 8) as u8, s[7] as u8);
                return is_public_ip(IpAddr::V4(v4));
            }
            // 64:ff9b::/96 and 64:ff9b:1::/48 (NAT64)
            if s[0] == 0x0064 && s[1] == 0xff9b && (s[2..6] == [0, 0, 0, 0] || s[2] == 0x0001) {
                return false;
            }
            // 100::/64 (Discard-Only)
            if s[0] == 0x0100 && s[1..4] == [0, 0, 0] {
                return false;
            }
            // 2001::/32 (Teredo) and 2001:db8::/32 (Documentation)
            if s[0] == 0x2001 && (s[1] == 0x0000 || s[1] == 0x0db8) {
                return false;
            }
            // 2002::/16 (6to4)
            if s[0] == 0x2002 {
                let v4 =
                    Ipv4Addr::new((s[1] >> 8) as u8, s[1] as u8, (s[2] >> 8) as u8, s[2] as u8);
                return is_public_ip(IpAddr::V4(v4));
            }
            // fc00::/7 (ULA), fe80::/10 (Link-Local), fec0::/10 (Site-Local)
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

pub async fn check_and_resolve_target(
    url: &Url,
    allow_private: bool,
    proxied: bool,
) -> Result<Vec<SocketAddr>, String> {
    check_and_resolve_url(url, allow_private, proxied, false).await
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
            "100.64.1.1",
            "169.254.169.254",
            "192.0.0.1",
            "198.18.0.1",
            "::1",
            "64:ff9b::1",
            "64:ff9b:1::1",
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
        assert!(is_public_ip("2606:4700:4700::1111".parse().unwrap()));
        assert!(is_blocked_hostname("localhost."));
        assert!(is_blocked_hostname("api.localhost"));
    }

    #[test]
    fn detects_tls_fallback_messages() {
        assert!(is_tls_protocol_negotiation_error(
            "error:1409442E:SSL routines:ssl3_read_bytes:tlsv1 alert protocol version"
        ));
        assert!(is_tls_protocol_negotiation_error("OS error 0x80090302"));
        assert!(!is_tls_protocol_negotiation_error("connection refused"));
    }
}
