use std::env;
use std::fs;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};
use std::path::{Path, PathBuf};
use std::sync::{Arc, OnceLock};

use aws_lc_rs::digest::{Context as DigestContext, SHA256};
use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use base64::Engine;
use rustls::crypto::CryptoProvider;
use rustls::SignatureScheme;
use rustls_pki_types::CertificateDer;
use url::Url;

const MAX_EXTRA_CA_BYTES: u64 = 1024 * 1024;

const SYSTEM_DEFAULT_CERT_DIRS: &[&str] = &[
    "/etc/ssl/certs",
    "/etc/pki/tls/certs",
    "/usr/share/ca-certificates",
];

/// Signature algorithms that the official 1.0.45 build offers, in wire order. Newer
/// `rustls` releases also offer ML-DSA, which would change the ClientHello.
const OFFICIAL_SIGNATURE_SCHEMES: [SignatureScheme; 10] = [
    SignatureScheme::ECDSA_NISTP384_SHA384,
    SignatureScheme::ECDSA_NISTP256_SHA256,
    SignatureScheme::ECDSA_NISTP521_SHA512,
    SignatureScheme::ED25519,
    SignatureScheme::RSA_PSS_SHA512,
    SignatureScheme::RSA_PSS_SHA384,
    SignatureScheme::RSA_PSS_SHA256,
    SignatureScheme::RSA_PKCS1_SHA512,
    SignatureScheme::RSA_PKCS1_SHA384,
    SignatureScheme::RSA_PKCS1_SHA256,
];

static PROVIDER_INIT: OnceLock<()> = OnceLock::new();
static EXTRA_CA_CACHE: OnceLock<ExtraCaBundle> = OnceLock::new();

#[derive(Clone, Default)]
pub struct ExtraCaBundle {
    pub certs: Arc<Vec<reqwest::Certificate>>,
    pub hash: u64,
}

impl ExtraCaBundle {
    pub fn empty() -> Self {
        Self {
            certs: Arc::new(Vec::new()),
            hash: 0,
        }
    }
}

struct CaBundleBuilder {
    certs: Vec<reqwest::Certificate>,
    hasher: DigestContext,
}

impl CaBundleBuilder {
    fn new() -> Self {
        Self {
            certs: Vec::new(),
            hasher: DigestContext::new(&SHA256),
        }
    }

    fn append_pem_bytes(&mut self, raw: &[u8], source: &str) {
        const BEGIN_TAG: &str = "-----BEGIN CERTIFICATE-----";
        const END_TAG: &str = "-----END CERTIFICATE-----";

        let text = normalize_trusted_certificate_labels(raw);
        let mut rest = text.as_str();

        while let Some(start) = rest.find(BEGIN_TAG) {
            let after_begin = &rest[start + BEGIN_TAG.len()..];
            let Some(end_rel) = after_begin.find(END_TAG) else {
                eprintln!(
                    "sub2api-grok-cli: warning: truncated PEM certificate block in {source}; skipping"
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
                        "sub2api-grok-cli: warning: skipping empty certificate block in {source}"
                    );
                    continue;
                }
                Err(err) => {
                    eprintln!(
                        "sub2api-grok-cli: warning: skipping malformed base64 certificate in {source}: {err}"
                    );
                    continue;
                }
            };
            let der = first_der_item(&der).unwrap_or(&der);

            let mut verifier_store = rustls::RootCertStore::empty();
            if let Err(err) = verifier_store.add(CertificateDer::from(der)) {
                eprintln!(
                    "sub2api-grok-cli: warning: skipping invalid X.509 certificate in {source}: {err}"
                );
                continue;
            }

            match reqwest::Certificate::from_der(der) {
                Ok(cert) => {
                    self.hasher.update(&(der.len() as u32).to_le_bytes());
                    self.hasher.update(der);
                    self.certs.push(cert);
                }
                Err(err) => {
                    eprintln!(
                        "sub2api-grok-cli: warning: skipping malformed certificate in {source}: {err}"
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
                eprintln!("sub2api-grok-cli: warning: cannot stat extra CA file {label}: {err}");
                return;
            }
        };
        if !meta.is_file() {
            return;
        }
        if meta.len() > MAX_EXTRA_CA_BYTES {
            eprintln!(
                "sub2api-grok-cli: warning: extra CA file {label} exceeds 1 MiB limit ({} bytes); ignoring",
                meta.len()
            );
            return;
        }
        let bytes = match fs::read(path) {
            Ok(b) => b,
            Err(err) => {
                eprintln!("sub2api-grok-cli: warning: cannot read extra CA file {label}: {err}");
                return;
            }
        };
        if bytes.len() as u64 > MAX_EXTRA_CA_BYTES {
            eprintln!(
                "sub2api-grok-cli: warning: extra CA file {label} exceeds 1 MiB limit ({} bytes); ignoring",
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
                    "sub2api-grok-cli: warning: cannot read SSL_CERT_DIR {}: {err}",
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

    fn finish(self) -> ExtraCaBundle {
        if self.certs.is_empty() {
            return ExtraCaBundle::empty();
        }
        let digest = self.hasher.finish();
        let hash = u64::from_le_bytes(digest.as_ref()[..8].try_into().unwrap());
        ExtraCaBundle {
            certs: Arc::new(self.certs),
            hash,
        }
    }
}

/// Relabels OpenSSL `TRUSTED CERTIFICATE` blocks as plain certificates.
fn normalize_trusted_certificate_labels(raw: &[u8]) -> String {
    String::from_utf8_lossy(raw)
        .replace(
            "-----BEGIN TRUSTED CERTIFICATE-----",
            "-----BEGIN CERTIFICATE-----",
        )
        .replace(
            "-----END TRUSTED CERTIFICATE-----",
            "-----END CERTIFICATE-----",
        )
}

/// Returns the first DER SEQUENCE of `der`, dropping the trust settings that OpenSSL
/// appends to a trusted certificate. `None` if the header is malformed.
fn first_der_item(der: &[u8]) -> Option<&[u8]> {
    if der.first() != Some(&0x30) {
        return None;
    }
    let (len, header) = match *der.get(1)? {
        n @ 0x00..=0x7f => (usize::from(n), 2),
        n @ 0x81..=0x84 => {
            let octets = usize::from(n - 0x80);
            let len = der
                .get(2..2 + octets)?
                .iter()
                .fold(0usize, |len, b| (len << 8) | usize::from(*b));
            (len, 2 + octets)
        }
        _ => return None,
    };
    der.get(..header.checked_add(len)?)
}

/// The `aws-lc-rs` provider reduced to `OFFICIAL_SIGNATURE_SCHEMES`.
fn official_crypto_provider() -> CryptoProvider {
    let mut provider = rustls::crypto::aws_lc_rs::default_provider();
    let algorithms = &mut provider.signature_verification_algorithms;
    let mapping: Vec<_> = OFFICIAL_SIGNATURE_SCHEMES
        .iter()
        .filter_map(|scheme| algorithms.mapping.iter().find(|(s, _)| s == scheme))
        .copied()
        .collect();
    // The provider needs a static slice; this runs once per process.
    algorithms.mapping = Box::leak(mapping.into_boxed_slice());
    provider
}

/// Installs the process-wide TLS provider. Must run before any `reqwest` client is built.
pub fn ensure_rustls_crypto_provider() {
    PROVIDER_INIT.get_or_init(|| {
        let _ = official_crypto_provider().install_default();
    });
}

pub fn is_system_default_cert_dir(path: &Path) -> bool {
    let normalized = path.to_string_lossy().replace('\\', "/");
    let clean = normalized.trim().trim_end_matches('/');
    SYSTEM_DEFAULT_CERT_DIRS.contains(&clean)
}

fn is_pem_or_crt_file(path: &Path) -> bool {
    path.extension()
        .and_then(|e| e.to_str())
        .is_some_and(|ext| ext.eq_ignore_ascii_case("pem") || ext.eq_ignore_ascii_case("crt"))
}

/// Resolves the custom CA path following official `xai-grok-extra-ca` precedence:
/// - If `GROK_EXTRA_CA_BUNDLE` is set: an empty/whitespace value explicitly
///   disables extra CA loading (without falling back to `SSL_CERT_FILE`);
///   a non-empty value selects that path.
/// - Only when `GROK_EXTRA_CA_BUNDLE` is unset (`None`) does `SSL_CERT_FILE` apply.
pub fn resolve_extra_ca_path(
    grok_bundle: Option<&str>,
    ssl_cert_file: Option<&str>,
) -> Option<PathBuf> {
    if let Some(val) = grok_bundle {
        let trimmed = val.trim();
        if trimmed.is_empty() {
            return None;
        }
        return Some(PathBuf::from(trimmed));
    }
    let trimmed = ssl_cert_file?.trim();
    if trimmed.is_empty() {
        None
    } else {
        Some(PathBuf::from(trimmed))
    }
}

/// Parses individual PEM certificate blocks, eagerly validating each X.509 DER
/// entry against `rustls::RootCertStore` so malformed certificates are warned
/// and skipped instead of breaking `reqwest::Client::build` (`xai-grok-extra-ca` parity).
#[cfg(test)]
pub fn parse_extra_ca_pem_bytes(raw: &[u8], source: &str) -> ExtraCaBundle {
    let mut builder = CaBundleBuilder::new();
    builder.append_pem_bytes(raw, source);
    builder.finish()
}

pub fn load_extra_ca_from_path(path: &Path) -> ExtraCaBundle {
    let mut builder = CaBundleBuilder::new();
    builder.append_file(path);
    builder.finish()
}

/// Resolves and loads extra CA certificates:
/// - When `GROK_EXTRA_CA_BUNDLE` is explicitly empty/whitespace, disables all extra CA fallback;
/// - When `GROK_EXTRA_CA_BUNDLE` or `SSL_CERT_FILE` hits an existing regular file, loads it;
/// - Otherwise scans `SSL_CERT_DIR` (`std::env::split_paths`) across index >= 1 directories
///   and non-system-default directories for `.pem` / `.crt` files (<= 1 MiB each).
pub fn resolve_and_load_extra_ca(
    grok_bundle: Option<&str>,
    ssl_cert_file: Option<&str>,
    ssl_cert_dir: Option<&str>,
) -> ExtraCaBundle {
    if grok_bundle.is_some_and(|v| v.trim().is_empty()) {
        return ExtraCaBundle::empty();
    }
    if let Some(path) = resolve_extra_ca_path(grok_bundle, ssl_cert_file) {
        if path.is_file() {
            return load_extra_ca_from_path(&path);
        }
        let _ = load_extra_ca_from_path(&path);
    }
    let Some(dirs_raw) = ssl_cert_dir.map(str::trim).filter(|s| !s.is_empty()) else {
        return ExtraCaBundle::empty();
    };
    let mut builder = CaBundleBuilder::new();
    for (idx, dir) in env::split_paths(dirs_raw)
        .filter(|p| !p.as_os_str().is_empty())
        .enumerate()
    {
        if idx > 0 || !is_system_default_cert_dir(&dir) {
            builder.append_dir(&dir);
        }
    }
    builder.finish()
}

/// Returns the process-wide cached extra CA bundle (`OnceLock`), avoiding
/// per-request filesystem reads and preserving HTTP/2 connection pooling even
/// when `GROK_EXTRA_CA_BUNDLE`, `SSL_CERT_FILE`, or `SSL_CERT_DIR` is configured.
pub fn cached_extra_ca() -> &'static ExtraCaBundle {
    EXTRA_CA_CACHE.get_or_init(|| {
        let grok_var = env::var("GROK_EXTRA_CA_BUNDLE").ok();
        let ssl_var = env::var("SSL_CERT_FILE").ok();
        let dir_var = env::var("SSL_CERT_DIR").ok();
        resolve_and_load_extra_ca(grok_var.as_deref(), ssl_var.as_deref(), dir_var.as_deref())
    })
}

/// Returns the IPv4 address inside an IPv4-mapped, IPv4-compatible, NAT64 (`64:ff9b::/96`)
/// or 6to4 (`2002::/16`) address.
fn embedded_ipv4(v6: Ipv6Addr) -> Option<Ipv4Addr> {
    let (high, low) = match v6.segments() {
        [0x0064, 0xff9b, 0, 0, 0, 0, high, low] => (high, low),
        [0x2002, high, low, ..] => (high, low),
        _ => return v6.to_ipv4(),
    };
    Some(Ipv4Addr::from((u32::from(high) << 16) | u32::from(low)))
}

/// Reports whether `ip` is a cloud instance metadata address, also when it is written as
/// an IPv6 address that embeds the IPv4 one. These are blocked even when private
/// addresses are allowed (parity with `codex-cli`).
pub fn is_cloud_metadata_ip(ip: IpAddr) -> bool {
    const METADATA_V4: [Ipv4Addr; 2] = [
        Ipv4Addr::new(169, 254, 169, 254),
        Ipv4Addr::new(100, 100, 100, 200),
    ];
    match ip {
        IpAddr::V4(v4) => METADATA_V4.contains(&v4),
        IpAddr::V6(v6) => {
            embedded_ipv4(v6).is_some_and(|v4| METADATA_V4.contains(&v4))
                || v6.segments() == [0xfd00, 0x0ec2, 0, 0, 0, 0, 0, 0x0254]
        }
    }
}

/// Reports whether connecting to `ip` is refused under the given policy.
pub fn is_forbidden_ip(ip: IpAddr, allow_private: bool) -> bool {
    is_cloud_metadata_ip(ip) || (!allow_private && !is_public_ip(ip))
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
            octets[0] < 224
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
    if clean_host
        .parse::<IpAddr>()
        .is_ok_and(|ip| is_forbidden_ip(ip, allow_private))
    {
        return Err("private or non-public upstream address is not allowed".to_string());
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

    fn make_test_ca_pem(cn: &str) -> String {
        use aws_lc_rs::rand::SystemRandom;
        use aws_lc_rs::signature::{EcdsaKeyPair, KeyPair, ECDSA_P256_SHA256_ASN1_SIGNING};

        let rng = SystemRandom::new();
        let pkcs8 = EcdsaKeyPair::generate_pkcs8(&ECDSA_P256_SHA256_ASN1_SIGNING, &rng).unwrap();
        let kp = EcdsaKeyPair::from_pkcs8(&ECDSA_P256_SHA256_ASN1_SIGNING, pkcs8.as_ref()).unwrap();

        let sig_alg = asn1_wrap(
            0x30,
            &[0x06, 0x08, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x04, 0x03, 0x02],
        );
        let mut atv = vec![0x06, 0x03, 0x55, 0x04, 0x03];
        atv.extend_from_slice(&asn1_wrap(0x0c, cn.as_bytes()));
        let name = asn1_wrap(0x30, &asn1_wrap(0x31, &asn1_wrap(0x30, &atv)));

        let mut validity_inner = asn1_wrap(0x17, b"250101000000Z");
        validity_inner.extend_from_slice(&asn1_wrap(0x17, b"350101000000Z"));
        let validity = asn1_wrap(0x30, &validity_inner);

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

        let bc_ext = asn1_wrap(
            0x30,
            &[
                0x06, 0x03, 0x55, 0x1d, 0x13, 0x01, 0x01, 0xff, 0x04, 0x05, 0x30, 0x03, 0x01, 0x01,
                0xff,
            ],
        );
        let exts = asn1_wrap(0xa3, &asn1_wrap(0x30, &bc_ext));

        let mut tbs_inner = Vec::new();
        tbs_inner.extend_from_slice(&asn1_wrap(0xa0, &[0x02, 0x01, 0x02]));
        tbs_inner.extend_from_slice(&[0x02, 0x01, 0x01]);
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

    #[test]
    fn grok_extra_ca_empty_disables_ssl_cert_file_and_ssl_cert_dir() {
        assert_eq!(
            resolve_extra_ca_path(Some(""), Some("/etc/ssl/cert.pem")),
            None
        );
        assert_eq!(
            resolve_extra_ca_path(Some("   "), Some("/etc/ssl/cert.pem")),
            None
        );
        assert_eq!(
            resolve_extra_ca_path(None, Some("/etc/ssl/cert.pem")),
            Some(PathBuf::from("/etc/ssl/cert.pem"))
        );
        assert_eq!(
            resolve_extra_ca_path(Some("/custom/ca.pem"), Some("/etc/ssl/cert.pem")),
            Some(PathBuf::from("/custom/ca.pem"))
        );

        let base = env::temp_dir().join(format!("sub2api-grok-ca-dir-{}", std::process::id()));
        let _ = fs::remove_dir_all(&base);
        let dir1 = base.join("e2e-tls");
        let dir2 = base.join("extra-2");
        fs::create_dir_all(&dir1).unwrap();
        fs::create_dir_all(&dir2).unwrap();
        fs::write(dir1.join("ca1.crt"), make_test_ca_pem("grok-ca-1")).unwrap();
        fs::write(dir2.join("ca2.pem"), make_test_ca_pem("grok-ca-2")).unwrap();

        let joined = env::join_paths([Path::new("/etc/ssl/certs"), dir1.as_path(), dir2.as_path()])
            .unwrap()
            .into_string()
            .unwrap();

        // Explicit empty GROK_EXTRA_CA_BUNDLE disables SSL_CERT_DIR fallback too.
        let disabled = resolve_and_load_extra_ca(Some(""), None, Some(&joined));
        assert!(disabled.certs.is_empty());
        assert_eq!(disabled.hash, 0);

        // Unset GROK_EXTRA_CA_BUNDLE + unset SSL_CERT_FILE scans SSL_CERT_DIR extra dirs.
        let loaded = resolve_and_load_extra_ca(None, None, Some(&joined));
        assert_eq!(loaded.certs.len(), 2);
        assert_ne!(loaded.hash, 0);

        let _ = fs::remove_dir_all(&base);
    }

    #[test]
    fn extra_ca_skips_malformed_pem_and_enforces_size_cap() {
        let bad_only = b"\
-----BEGIN CERTIFICATE-----\nnot-base64!!!\n-----END CERTIFICATE-----\n\
-----BEGIN CERTIFICATE-----\nAQIDBAUG\n-----END CERTIFICATE-----\n";
        let parsed = parse_extra_ca_pem_bytes(bad_only, "bad.pem");
        assert!(parsed.certs.is_empty());
        assert_eq!(parsed.hash, 0);

        // Oversized (> 1 MiB) file is ignored cleanly.
        let tmp = std::env::temp_dir().join(format!(
            "sub2api-grok-oversize-ca-{}.pem",
            std::process::id()
        ));
        fs::write(&tmp, vec![b'A'; (MAX_EXTRA_CA_BYTES as usize) + 16]).unwrap();
        let over = load_extra_ca_from_path(&tmp);
        let _ = fs::remove_file(&tmp);
        assert!(over.certs.is_empty());
        assert_eq!(over.hash, 0);
    }

    #[test]
    fn loads_openssl_trusted_certificates_and_drops_the_trust_settings() {
        let plain = make_test_ca_pem("grok-trusted");
        let b64: String = plain.lines().filter(|l| !l.starts_with("-----")).collect();
        let mut der = BASE64_STANDARD.decode(b64).unwrap();
        // X509_CERT_AUX { trust { serverAuth } }
        der.extend_from_slice(&asn1_wrap(
            0x30,
            &asn1_wrap(
                0x30,
                &[0x06, 0x08, 0x2b, 0x06, 0x01, 0x05, 0x05, 0x07, 0x03, 0x01],
            ),
        ));
        let trusted = format!(
            "-----BEGIN TRUSTED CERTIFICATE-----\n{}\n-----END TRUSTED CERTIFICATE-----\n",
            BASE64_STANDARD.encode(&der)
        );
        let want = parse_extra_ca_pem_bytes(plain.as_bytes(), "plain.pem");
        let got = parse_extra_ca_pem_bytes(trusted.as_bytes(), "trusted.pem");
        assert_eq!(got.certs.len(), 1);
        assert_eq!(got.hash, want.hash);
        let both = parse_extra_ca_pem_bytes((trusted + &plain).as_bytes(), "both.pem");
        assert_eq!(both.certs.len(), 2);
    }

    #[test]
    fn der_item_rejects_malformed_headers() {
        assert_eq!(
            first_der_item(&[0x30, 0x01, 0xaa, 0xbb]),
            Some(&[0x30, 0x01, 0xaa][..])
        );
        for bad in [
            &[][..],
            &[0x30],
            &[0x02, 0x01, 0x01],
            &[0x30, 0x02, 0x01],
            &[0x30, 0x80, 0x00],
            &[0x30, 0x82, 0x01],
            &[0x30, 0x84, 0xff, 0xff, 0xff, 0xff],
        ] {
            assert_eq!(first_der_item(bad), None, "{bad:02x?}");
        }
    }

    #[test]
    fn cloud_metadata_is_blocked_even_when_private_addresses_are_allowed() {
        for ip in [
            "169.254.169.254",
            "100.100.100.200",
            "::ffff:169.254.169.254",
            "::169.254.169.254",
            "fd00:ec2::254",
            "64:ff9b::a9fe:a9fe",
            "2002:a9fe:a9fe::1",
        ] {
            assert!(is_forbidden_ip(ip.parse().unwrap(), true), "{ip}");
            assert!(is_forbidden_ip(ip.parse().unwrap(), false), "{ip}");
        }
        for ip in ["127.0.0.1", "::1", "10.0.0.1", "192.168.1.5", "fd00::1"] {
            assert!(!is_forbidden_ip(ip.parse().unwrap(), true), "{ip}");
            assert!(is_forbidden_ip(ip.parse().unwrap(), false), "{ip}");
        }
    }
}
