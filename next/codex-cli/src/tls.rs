use std::env;
use std::fs;
use std::net::{IpAddr, Ipv4Addr};
use std::path::Path;
use std::sync::{Arc, OnceLock};

use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use base64::Engine;
use ring::digest::{Context as DigestContext, SHA256};
use rustls_pki_types::CertificateDer;
use url::Url;

const MAX_CUSTOM_CA_BYTES: u64 = 1024 * 1024;

const SYSTEM_DEFAULT_CERT_DIRS: &[&str] = &[
    "/etc/ssl/certs",
    "/etc/pki/tls/certs",
    "/usr/share/ca-certificates",
];

const SYSTEM_DEFAULT_CERT_FILES: &[&str] = &[
    "/etc/ssl/certs/ca-certificates.crt",
    "/etc/ssl/cert.pem",
    "/etc/pki/tls/certs/ca-bundle.crt",
    "/etc/pki/tls/certs/ca-bundle.trust.crt",
    "/etc/pki/tls/cert.pem",
    "/etc/ssl/ca-bundle.pem",
    "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
    "/etc/ssl/certs/ca-bundle.crt",
    "/usr/local/share/certs/ca-root-nss.crt",
];

static PROVIDER_INIT: OnceLock<()> = OnceLock::new();
static CUSTOM_CA_CACHE: OnceLock<CustomCaBundle> = OnceLock::new();

#[derive(Clone, Default)]
pub struct CustomCaBundle {
    pub certs: Arc<Vec<reqwest::Certificate>>,
    /// The same certificates in DER form for the rustls WebSocket root store.
    pub ders: Arc<Vec<CertificateDer<'static>>>,
    pub hash: u64,
}

impl CustomCaBundle {
    pub fn empty() -> Self {
        Self {
            certs: Arc::new(Vec::new()),
            ders: Arc::new(Vec::new()),
            hash: 0,
        }
    }

    pub fn is_empty(&self) -> bool {
        self.certs.is_empty()
    }
}

struct CaBundleBuilder {
    certs: Vec<reqwest::Certificate>,
    ders: Vec<CertificateDer<'static>>,
    hasher: DigestContext,
}

impl CaBundleBuilder {
    fn new() -> Self {
        Self {
            certs: Vec::new(),
            ders: Vec::new(),
            hasher: DigestContext::new(&SHA256),
        }
    }

    fn append_pem_bytes(&mut self, raw: &[u8], source: &str) {
        const BEGIN_TAG: &str = "-----BEGIN CERTIFICATE-----";
        const END_TAG: &str = "-----END CERTIFICATE-----";

        let text = String::from_utf8_lossy(raw);
        let mut rest = text.as_ref();

        while let Some(start) = rest.find(BEGIN_TAG) {
            let after_begin = &rest[start + BEGIN_TAG.len()..];
            let Some(end_rel) = after_begin.find(END_TAG) else {
                eprintln!(
                    "sub2api-codex-cli: warning: truncated PEM certificate block in {source}; skipping"
                );
                break;
            };
            let b64_body: String = after_begin[..end_rel]
                .chars()
                .filter(|c| !c.is_ascii_whitespace())
                .collect();
            rest = &after_begin[end_rel + END_TAG.len()..];

            let der = match BASE64_STANDARD.decode(b64_body.as_bytes()) {
                Ok(d) if !d.is_empty() => d,
                Ok(_) => {
                    eprintln!(
                        "sub2api-codex-cli: warning: skipping empty certificate block in {source}"
                    );
                    continue;
                }
                Err(err) => {
                    eprintln!(
                        "sub2api-codex-cli: warning: skipping malformed base64 certificate in {source}: {err}"
                    );
                    continue;
                }
            };

            let mut verifier_store = rustls::RootCertStore::empty();
            if let Err(err) = verifier_store.add(CertificateDer::from(der.as_slice())) {
                eprintln!(
                    "sub2api-codex-cli: warning: skipping invalid X.509 certificate in {source}: {err}"
                );
                continue;
            }

            match reqwest::Certificate::from_der(&der) {
                Ok(cert) => {
                    self.hasher.update(&(der.len() as u32).to_le_bytes());
                    self.hasher.update(&der);
                    self.certs.push(cert);
                    self.ders.push(CertificateDer::from(der));
                }
                Err(err) => {
                    eprintln!(
                        "sub2api-codex-cli: warning: skipping malformed certificate in {source}: {err}"
                    );
                }
            }
        }
    }

    fn append_file(&mut self, path: &Path) {
        let label = path.display().to_string();
        let meta = match fs::metadata(path) {
            Ok(m) => m,
            Err(err) => {
                eprintln!("sub2api-codex-cli: warning: cannot stat custom CA file {label}: {err}");
                return;
            }
        };
        if !meta.is_file() {
            return;
        }
        if meta.len() > MAX_CUSTOM_CA_BYTES {
            eprintln!(
                "sub2api-codex-cli: warning: custom CA file {label} exceeds 1 MiB limit ({} bytes); ignoring",
                meta.len()
            );
            return;
        }
        let bytes = match fs::read(path) {
            Ok(b) => b,
            Err(err) => {
                eprintln!("sub2api-codex-cli: warning: cannot read custom CA file {label}: {err}");
                return;
            }
        };
        if bytes.len() as u64 > MAX_CUSTOM_CA_BYTES {
            eprintln!(
                "sub2api-codex-cli: warning: custom CA file {label} exceeds 1 MiB limit ({} bytes); ignoring",
                bytes.len()
            );
            return;
        }
        self.append_pem_bytes(&bytes, &label);
    }

    fn append_dir(&mut self, dir: &Path) {
        let entries = match fs::read_dir(dir) {
            Ok(rd) => rd,
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => return,
            Err(err) => {
                eprintln!(
                    "sub2api-codex-cli: warning: cannot read SSL_CERT_DIR {}: {err}",
                    dir.display()
                );
                return;
            }
        };
        let mut files: Vec<_> = entries
            .filter_map(Result::ok)
            .map(|e| e.path())
            .filter(|p| is_pem_or_crt_file(p) && fs::metadata(p).is_ok_and(|m| m.is_file()))
            .collect();
        files.sort();
        for file in files {
            self.append_file(&file);
        }
    }

    fn finish(self) -> CustomCaBundle {
        if self.certs.is_empty() {
            return CustomCaBundle::empty();
        }
        let digest = self.hasher.finish();
        let hash = u64::from_le_bytes(digest.as_ref()[..8].try_into().unwrap());
        CustomCaBundle {
            certs: Arc::new(self.certs),
            ders: Arc::new(self.ders),
            hash,
        }
    }
}

/// Installs the process-wide rustls provider exactly like codex-rs
/// `utils/rustls-provider`: aws-lc-rs. Every rustls connection of this process
/// (the Responses WebSocket and the custom-CA HTTP client, which reqwest builds
/// from the default provider) then offers the official cipher suites and key
/// exchange groups.
pub fn ensure_rustls_crypto_provider() {
    PROVIDER_INIT.get_or_init(|| {
        let _ = rustls::crypto::aws_lc_rs::default_provider().install_default();
    });
}

pub fn is_system_default_cert_dir(path: &Path) -> bool {
    let normalized = path.to_string_lossy().replace('\\', "/");
    let clean = normalized.trim().trim_end_matches('/');
    SYSTEM_DEFAULT_CERT_DIRS.contains(&clean)
}

pub fn is_system_default_cert_file(path: &Path) -> bool {
    let normalized = path.to_string_lossy().replace('\\', "/");
    let clean = normalized.trim();
    SYSTEM_DEFAULT_CERT_FILES.contains(&clean)
}

fn is_pem_or_crt_file(path: &Path) -> bool {
    path.extension()
        .and_then(|e| e.to_str())
        .is_some_and(|ext| ext.eq_ignore_ascii_case("pem") || ext.eq_ignore_ascii_case("crt"))
}

#[cfg(test)]
pub fn parse_custom_ca_pem_bytes(raw: &[u8], source: &str) -> CustomCaBundle {
    let mut builder = CaBundleBuilder::new();
    builder.append_pem_bytes(raw, source);
    builder.finish()
}

pub fn load_custom_ca_from_path(path: &Path) -> CustomCaBundle {
    let mut builder = CaBundleBuilder::new();
    builder.append_file(path);
    builder.finish()
}

/// Resolves and loads custom CA certificates:
/// 1. `CODEX_CA_CERTIFICATE` if set and non-empty;
/// 2. Non-system `SSL_CERT_FILE` if set and points to an existing regular file
///    (standard OS CA bundles such as `/etc/ssl/certs/ca-certificates.crt` are
///    excluded so container images never silently switch from OpenSSL to `rustls`);
/// 3. Additional non-system directories in `SSL_CERT_DIR` (`std::env::split_paths`,
///    excluding `/etc/ssl/certs`, `/etc/pki/tls/certs`, `/usr/share/ca-certificates`),
///    scanning `.pem` / `.crt` files up to 1 MiB each.
pub fn resolve_and_load_custom_ca(
    codex_ca: Option<&str>,
    ssl_cert_file: Option<&str>,
    ssl_cert_dir: Option<&str>,
) -> CustomCaBundle {
    if let Some(raw) = codex_ca.map(str::trim).filter(|s| !s.is_empty()) {
        return load_custom_ca_from_path(Path::new(raw));
    }
    if let Some(raw) = ssl_cert_file.map(str::trim).filter(|s| !s.is_empty()) {
        let path = Path::new(raw);
        if !is_system_default_cert_file(path) {
            if path.is_file() {
                return load_custom_ca_from_path(path);
            }
            let _ = load_custom_ca_from_path(path);
        }
    }
    let Some(dirs_raw) = ssl_cert_dir.map(str::trim).filter(|s| !s.is_empty()) else {
        return CustomCaBundle::empty();
    };
    let mut builder = CaBundleBuilder::new();
    for dir in env::split_paths(dirs_raw).filter(|p| !p.as_os_str().is_empty()) {
        if !is_system_default_cert_dir(&dir) {
            builder.append_dir(&dir);
        }
    }
    builder.finish()
}

/// Returns the process-wide cached custom CA bundle (`OnceLock`), eliminating
/// per-request disk reads and SHA-256 hashing on the HTTP/2 hot path.
pub fn cached_custom_ca() -> &'static CustomCaBundle {
    CUSTOM_CA_CACHE.get_or_init(|| {
        let codex_var = env::var("CODEX_CA_CERTIFICATE").ok();
        let file_var = env::var("SSL_CERT_FILE").ok();
        let dir_var = env::var("SSL_CERT_DIR").ok();
        resolve_and_load_custom_ca(
            codex_var.as_deref(),
            file_var.as_deref(),
            dir_var.as_deref(),
        )
    })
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
            octets[0] < 224
        }
        IpAddr::V6(v6) => {
            if let Some(v4) = v6.to_ipv4_mapped() {
                return is_public_ip(IpAddr::V4(v4));
            }
            if v6.is_loopback() || v6.is_unspecified() || v6.is_multicast() {
                return false;
            }
            let s = v6.segments();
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
            (s[0] & 0xfe00) != 0xfc00 && (s[0] & 0xffc0) != 0xfe80 && (s[0] & 0xffc0) != 0xfec0
        }
    }
}

pub fn is_blocked_hostname(clean_host: &str) -> bool {
    let lower = clean_host.trim_end_matches('.').to_ascii_lowercase();
    lower == "localhost" || lower.ends_with(".localhost")
}

fn effective_url_port(url: &Url) -> Option<u16> {
    url.port_or_known_default()
        .or_else(|| matches!(url.scheme(), "socks5" | "socks5h").then_some(1080))
        .filter(|&p| p > 0)
}

/// Validates a target or proxy URL in memory with zero DNS / network I/O.
/// Domain DNS resolution and private-IP rebinding defense are enforced at
/// connection establishment time by `GuardedDnsResolver`.
pub fn validate_url_policy(
    url: &Url,
    allow_private: bool,
    allow_userinfo: bool,
) -> Result<(), String> {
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
    if effective_url_port(url).is_none() {
        return Err("target URL has no valid port".to_string());
    }
    if !allow_private && is_blocked_hostname(clean_host) {
        return Err("private or non-public upstream address is not allowed".to_string());
    }
    if let Ok(ip) = clean_host.parse::<IpAddr>() {
        if !allow_private && !is_public_ip(ip) {
            return Err("private or non-public upstream address is not allowed".to_string());
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn asn1_wrap(tag: u8, content: &[u8]) -> Vec<u8> {
        let mut out = vec![tag];
        if content.len() < 128 {
            out.push(content.len() as u8);
        } else if content.len() < 256 {
            out.push(0x81);
            out.push(content.len() as u8);
        } else {
            out.push(0x82);
            out.push((content.len() >> 8) as u8);
            out.push(content.len() as u8);
        }
        out.extend_from_slice(content);
        out
    }

    /// Generates a valid self-signed X.509 v3 CA PEM certificate using `ring` ECDSA P-256.
    fn make_test_ca_pem(cn: &str) -> String {
        use ring::rand::SystemRandom;
        use ring::signature::{EcdsaKeyPair, KeyPair, ECDSA_P256_SHA256_ASN1_SIGNING};

        let rng = SystemRandom::new();
        let pkcs8 = EcdsaKeyPair::generate_pkcs8(&ECDSA_P256_SHA256_ASN1_SIGNING, &rng).unwrap();
        let kp = EcdsaKeyPair::from_pkcs8(&ECDSA_P256_SHA256_ASN1_SIGNING, pkcs8.as_ref(), &rng)
            .unwrap();

        // AlgorithmIdentifier: ecdsa-with-SHA256 (1.2.840.10045.4.3.2)
        let sig_alg = asn1_wrap(
            0x30,
            &[0x06, 0x08, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x04, 0x03, 0x02],
        );
        // Name: RDNSequence { CommonName = cn }
        let cn_oid = [0x06, 0x03, 0x55, 0x04, 0x03];
        let mut atv = Vec::from(cn_oid);
        atv.extend_from_slice(&asn1_wrap(0x0c, cn.as_bytes()));
        let name = asn1_wrap(0x30, &asn1_wrap(0x31, &asn1_wrap(0x30, &atv)));

        // Validity: 20250101000000Z .. 20350101000000Z
        let mut validity_inner = asn1_wrap(0x17, b"250101000000Z");
        validity_inner.extend_from_slice(&asn1_wrap(0x17, b"350101000000Z"));
        let validity = asn1_wrap(0x30, &validity_inner);

        // SubjectPublicKeyInfo: ecPublicKey (1.2.840.10045.2.1) + prime256v1 (1.2.840.10045.3.1.7)
        let spki_alg = asn1_wrap(
            0x30,
            &[
                0x06, 0x07, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x02, 0x01, 0x06, 0x08, 0x2a, 0x86, 0x48,
                0xce, 0x3d, 0x03, 0x01, 0x07,
            ],
        );
        let mut bit_str = vec![0x00];
        bit_str.extend_from_slice(kp.public_key().as_ref());
        let mut spki_inner = spki_alg;
        spki_inner.extend_from_slice(&asn1_wrap(0x03, &bit_str));
        let spki = asn1_wrap(0x30, &spki_inner);

        // X.509 v3 BasicConstraints (2.5.29.19) critical CA:TRUE
        let bc_ext = asn1_wrap(
            0x30,
            &[
                0x06, 0x03, 0x55, 0x1d, 0x13, 0x01, 0x01, 0xff, 0x04, 0x05, 0x30, 0x03, 0x01, 0x01,
                0xff,
            ],
        );
        let exts = asn1_wrap(0xa3, &asn1_wrap(0x30, &bc_ext));

        let mut tbs_inner = Vec::new();
        tbs_inner.extend_from_slice(&asn1_wrap(0xa0, &[0x02, 0x01, 0x02])); // v3
        tbs_inner.extend_from_slice(&[0x02, 0x01, 0x01]); // serial = 1
        tbs_inner.extend_from_slice(&sig_alg);
        tbs_inner.extend_from_slice(&name);
        tbs_inner.extend_from_slice(&validity);
        tbs_inner.extend_from_slice(&name);
        tbs_inner.extend_from_slice(&spki);
        tbs_inner.extend_from_slice(&exts);
        let tbs = asn1_wrap(0x30, &tbs_inner);

        let sig = kp.sign(&rng, &tbs).unwrap();
        let mut sig_bits = vec![0x00];
        sig_bits.extend_from_slice(sig.as_ref());

        let mut cert_inner = tbs;
        cert_inner.extend_from_slice(&sig_alg);
        cert_inner.extend_from_slice(&asn1_wrap(0x03, &sig_bits));
        let der = asn1_wrap(0x30, &cert_inner);

        format!(
            "-----BEGIN CERTIFICATE-----\n{}\n-----END CERTIFICATE-----\n",
            BASE64_STANDARD.encode(&der)
        )
    }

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
    fn ssl_cert_file_excludes_standard_system_ca_bundles_and_loads_explicit_custom_ca() {
        for sys_bundle in [
            "/etc/ssl/certs/ca-certificates.crt",
            "/etc/ssl/cert.pem",
            "/etc/pki/tls/certs/ca-bundle.crt",
            "/etc/pki/tls/certs/ca-bundle.trust.crt",
            "/etc/pki/tls/cert.pem",
            "/etc/ssl/ca-bundle.pem",
            "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
            "/etc/ssl/certs/ca-bundle.crt",
            "/usr/local/share/certs/ca-root-nss.crt",
        ] {
            assert!(
                is_system_default_cert_file(Path::new(sys_bundle)),
                "expected {sys_bundle} excluded as system CA bundle"
            );
            let skipped = resolve_and_load_custom_ca(None, Some(sys_bundle), None);
            assert!(
                skipped.is_empty(),
                "system SSL_CERT_FILE {sys_bundle} must not activate custom CA rustls mode"
            );
            assert_eq!(skipped.hash, 0);
        }

        let base = env::temp_dir().join(format!("sub2api-codex-ca-file-{}", std::process::id()));
        let _ = fs::remove_dir_all(&base);
        fs::create_dir_all(&base).unwrap();
        let custom_file = base.join("corp-root.pem");
        fs::write(&custom_file, make_test_ca_pem("sub2api-corp-ca")).unwrap();
        let custom_str = custom_file.to_str().unwrap();

        assert!(!is_system_default_cert_file(&custom_file));
        let via_ssl_file = resolve_and_load_custom_ca(None, Some(custom_str), None);
        assert_eq!(via_ssl_file.certs.len(), 1);
        assert_ne!(via_ssl_file.hash, 0);

        let via_codex_ca = resolve_and_load_custom_ca(
            Some(custom_str),
            Some("/etc/ssl/certs/ca-certificates.crt"),
            None,
        );
        assert_eq!(via_codex_ca.certs.len(), 1);
        assert_eq!(via_codex_ca.hash, via_ssl_file.hash);

        let _ = fs::remove_dir_all(&base);
    }

    #[test]
    fn ssl_cert_dir_loads_extra_dirs_skips_system_defaults_and_corrupt_blocks() {
        let base = env::temp_dir().join(format!("sub2api-codex-ca-dir-{}", std::process::id()));
        let _ = fs::remove_dir_all(&base);
        let extra_dir = base.join("e2e-tls");
        fs::create_dir_all(&extra_dir).unwrap();

        let pem_a = make_test_ca_pem("sub2api-e2e-ca-a");
        let pem_b = make_test_ca_pem("sub2api-e2e-ca-b");
        let mixed = format!(
            "-----BEGIN CERTIFICATE-----\nnot-valid-base64@@@\n-----END CERTIFICATE-----\n{pem_a}"
        );
        fs::write(extra_dir.join("01-mixed.pem"), mixed).unwrap();
        fs::write(extra_dir.join("02-second.crt"), &pem_b).unwrap();
        fs::write(extra_dir.join("ignored.txt"), &pem_b).unwrap();

        let joined = env::join_paths([Path::new("/etc/ssl/certs"), extra_dir.as_path()])
            .unwrap()
            .into_string()
            .unwrap();

        let bundle = resolve_and_load_custom_ca(None, None, Some(&joined));
        assert_eq!(bundle.certs.len(), 2);
        assert_ne!(bundle.hash, 0);

        // System-default-only SSL_CERT_DIR does not mark custom CA.
        let sys_only = resolve_and_load_custom_ca(None, None, Some("/etc/ssl/certs"));
        assert!(sys_only.is_empty());
        assert_eq!(sys_only.hash, 0);

        let bad_only = parse_custom_ca_pem_bytes(
            b"-----BEGIN CERTIFICATE-----\nnot-b64\n-----END CERTIFICATE-----\n",
            "bad.pem",
        );
        assert!(bad_only.is_empty());

        let _ = fs::remove_dir_all(&base);
    }

    #[test]
    fn validate_url_policy_enforces_userinfo_localhost_and_private_ips_without_dns() {
        let ok = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        assert!(validate_url_policy(&ok, false, false).is_ok());

        let userinfo = Url::parse("https://user:pass@chatgpt.com/v1").unwrap();
        assert!(validate_url_policy(&userinfo, false, false).is_err());
        assert!(validate_url_policy(&userinfo, false, true).is_ok());

        let localhost = Url::parse("http://api.localhost:8080/v1").unwrap();
        assert!(validate_url_policy(&localhost, false, false).is_err());
        assert!(validate_url_policy(&localhost, true, false).is_ok());

        let priv_ip = Url::parse("http://127.0.0.1:8080/v1").unwrap();
        assert!(validate_url_policy(&priv_ip, false, false).is_err());
        assert!(validate_url_policy(&priv_ip, true, false).is_ok());
    }
}
