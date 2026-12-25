//! Custom CA certificate bundle loader and rustls provider initialization aligned with
//! `codex-rs/http-client/src/custom_ca.rs` (`rust-v0.179.0`).

use std::env;
use std::fs;
use std::path::Path;
use std::sync::{Arc, OnceLock};

use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use base64::Engine;
use ring::digest::{Context as DigestContext, SHA256};
use rustls_pki_types::CertificateDer;

#[cfg(test)]
mod tests;

const MAX_CUSTOM_CA_BYTES: u64 = 1024 * 1024;
const STD_BEGIN_TAG: &str = "-----BEGIN CERTIFICATE-----";
const STD_END_TAG: &str = "-----END CERTIFICATE-----";
const TRUSTED_BEGIN_TAG: &str = "-----BEGIN TRUSTED CERTIFICATE-----";
const TRUSTED_END_TAG: &str = "-----END TRUSTED CERTIFICATE-----";
const CODEX_CA_CERT_ENV: &str = "CODEX_CA_CERTIFICATE";
const SSL_CERT_FILE_ENV: &str = "SSL_CERT_FILE";
const CA_CERT_HINT: &str = "If you set CODEX_CA_CERTIFICATE or SSL_CERT_FILE, ensure it points to a PEM file containing one or more CERTIFICATE blocks, or unset it to use system roots.";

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
static CUSTOM_CA_CACHE: OnceLock<Result<CustomCaBundle, String>> = OnceLock::new();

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

/// Extracts the first top-level ASN.1 DER `SEQUENCE` (tag `0x30`) from `der`,
/// stripping any trailing OpenSSL `X509_CERT_AUX` trust metadata appended by
/// `openssl x509 -trustout` (`TRUSTED CERTIFICATE` blocks), matching
/// `codex-rs/http-client/src/custom_ca.rs:672-724`.
fn first_der_sequence(der: &[u8]) -> Option<&[u8]> {
    if *der.first()? != 0x30 {
        return None;
    }
    let len = der_item_length(der)?;
    der.get(..len)
}

fn der_item_length(der: &[u8]) -> Option<usize> {
    let &length_octet = der.get(1)?;
    if length_octet & 0x80 == 0 {
        return Some(2 + usize::from(length_octet)).filter(|&len| len <= der.len());
    }
    let length_octets = usize::from(length_octet & 0x7f);
    if length_octets == 0 || length_octets > std::mem::size_of::<usize>() {
        return None;
    }
    let length_start = 2usize;
    let length_end = length_start.checked_add(length_octets)?;
    let length_bytes = der.get(length_start..length_end)?;
    let mut content_length = 0usize;
    for &byte in length_bytes {
        content_length = content_length
            .checked_mul(256)?
            .checked_add(usize::from(byte))?;
    }
    length_end
        .checked_add(content_length)
        .filter(|&len| len <= der.len())
}

fn next_pem_cert_header(rest: &str) -> Option<(usize, &'static str, &'static str, bool)> {
    match (rest.find(STD_BEGIN_TAG), rest.find(TRUSTED_BEGIN_TAG)) {
        (Some(s), Some(t)) if s <= t => Some((s, STD_BEGIN_TAG, STD_END_TAG, false)),
        (Some(_), Some(t)) => Some((t, TRUSTED_BEGIN_TAG, TRUSTED_END_TAG, true)),
        (Some(s), None) => Some((s, STD_BEGIN_TAG, STD_END_TAG, false)),
        (None, Some(t)) => Some((t, TRUSTED_BEGIN_TAG, TRUSTED_END_TAG, true)),
        (None, None) => None,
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

    fn register_cert_der(&mut self, cert_der: &[u8]) -> Result<(), String> {
        ensure_rustls_crypto_provider();
        let mut verifier_store = rustls::RootCertStore::empty();
        verifier_store
            .add(CertificateDer::from(cert_der))
            .map_err(|err| format!("invalid X.509 certificate: {err}"))?;
        let cert = reqwest::Certificate::from_der(cert_der)
            .map_err(|err| format!("malformed DER certificate: {err}"))?;
        self.hasher.update(&(cert_der.len() as u32).to_le_bytes());
        self.hasher.update(cert_der);
        self.certs.push(cert);
        self.ders.push(CertificateDer::from(cert_der.to_vec()));
        Ok(())
    }

    fn append_pem_bytes_inner(
        &mut self,
        raw: &[u8],
        source: &str,
        strict: bool,
    ) -> Result<(), String> {
        let text = String::from_utf8_lossy(raw);
        let mut rest = text.as_ref();

        while let Some((start, begin_tag, end_tag, is_trusted)) = next_pem_cert_header(rest) {
            let after_begin = &rest[start + begin_tag.len()..];
            let Some(end_rel) = after_begin.find(end_tag) else {
                let msg = format!("truncated PEM certificate block in {source}");
                if strict {
                    return Err(msg);
                }
                eprintln!("sub2api-codex-cli: warning: {msg}; skipping");
                break;
            };
            let b64_body: String = after_begin[..end_rel]
                .chars()
                .filter(|c| !c.is_ascii_whitespace())
                .collect();
            rest = &after_begin[end_rel + end_tag.len()..];

            let raw_der = match BASE64_STANDARD.decode(b64_body.as_bytes()) {
                Ok(d) if !d.is_empty() => d,
                Ok(_) => {
                    let msg = format!("empty certificate block in {source}");
                    if strict {
                        return Err(msg);
                    }
                    eprintln!("sub2api-codex-cli: warning: skipping {msg}");
                    continue;
                }
                Err(err) => {
                    let msg = format!("malformed base64 certificate in {source}: {err}");
                    if strict {
                        return Err(msg);
                    }
                    eprintln!("sub2api-codex-cli: warning: skipping {msg}");
                    continue;
                }
            };

            let cert_der: &[u8] = if is_trusted {
                match first_der_sequence(&raw_der) {
                    Some(slice) => slice,
                    None => {
                        let msg = format!(
                            "failed to extract certificate data from TRUSTED CERTIFICATE in {source}: invalid DER length"
                        );
                        if strict {
                            return Err(msg);
                        }
                        eprintln!("sub2api-codex-cli: warning: skipping {msg}");
                        continue;
                    }
                }
            } else {
                &raw_der
            };

            if let Err(detail) = self.register_cert_der(cert_der) {
                if strict {
                    return Err(format!("{detail} in {source}"));
                }
                eprintln!("sub2api-codex-cli: warning: skipping {detail} in {source}");
            }
        }
        Ok(())
    }

    fn append_pem_bytes(&mut self, raw: &[u8], source: &str) {
        let _ = self.append_pem_bytes_inner(raw, source, false);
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

/// Installs the process-wide rustls provider (`aws-lc-rs`), matching codex-rs
/// `utils/rustls-provider`.
pub fn ensure_rustls_crypto_provider() {
    PROVIDER_INIT.get_or_init(|| {
        let _ = rustls::crypto::aws_lc_rs::default_provider().install_default();
    });
}

/// Builds a `rustls::ClientConfig` (`aws-lc-rs`, native roots + custom CA,
/// optional ALPN protocols) shared by `ws_upstream` and `http_client`.
pub fn build_rustls_client_config(alpn_protocols: &[&[u8]]) -> Result<rustls::ClientConfig, String> {
    ensure_rustls_crypto_provider();
    let custom_ca = cached_custom_ca()?;
    let mut roots = rustls::RootCertStore::empty();
    let native = rustls_native_certs::load_native_certs();
    let _ = roots.add_parsable_certificates(native.certs);
    for der in custom_ca.ders.iter() {
        let _ = roots.add(der.clone());
    }
    let mut config = rustls::ClientConfig::builder()
        .with_root_certificates(roots)
        .with_no_client_auth();
    if !alpn_protocols.is_empty() {
        config.alpn_protocols = alpn_protocols.iter().map(|p| p.to_vec()).collect();
    }
    Ok(config)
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

/// Loads an explicitly configured CA file (`CODEX_CA_CERTIFICATE` or explicit
/// non-system `SSL_CERT_FILE`), failing closed if the path cannot be read,
/// exceeds 1 MiB, contains a malformed certificate block, or yields zero valid
/// certificates (`codex-rs/http-client/src/custom_ca.rs` parity).
pub fn load_explicit_custom_ca_from_path(
    path: &Path,
    source_env: &'static str,
) -> Result<CustomCaBundle, String> {
    let label = path.display().to_string();
    let meta = fs::metadata(path).map_err(|err| {
        format!(
            "Failed to read CA certificate file {label} selected by {source_env}: {err}. {CA_CERT_HINT}"
        )
    })?;
    if !meta.is_file() {
        return Err(format!(
            "Failed to read CA certificate file {label} selected by {source_env}: path is not a regular file. {CA_CERT_HINT}"
        ));
    }
    if meta.len() > MAX_CUSTOM_CA_BYTES {
        return Err(format!(
            "Failed to load CA certificates from {label} selected by {source_env}: file exceeds 1 MiB limit ({} bytes). {CA_CERT_HINT}",
            meta.len()
        ));
    }
    let bytes = fs::read(path).map_err(|err| {
        format!(
            "Failed to read CA certificate file {label} selected by {source_env}: {err}. {CA_CERT_HINT}"
        )
    })?;
    if bytes.len() as u64 > MAX_CUSTOM_CA_BYTES {
        return Err(format!(
            "Failed to load CA certificates from {label} selected by {source_env}: file exceeds 1 MiB limit ({} bytes). {CA_CERT_HINT}",
            bytes.len()
        ));
    }
    let mut builder = CaBundleBuilder::new();
    builder
        .append_pem_bytes_inner(&bytes, &label, true)
        .map_err(|detail| {
            format!(
                "Failed to load CA certificates from {label} selected by {source_env}: {detail}. {CA_CERT_HINT}"
            )
        })?;
    let bundle = builder.finish();
    if bundle.is_empty() {
        return Err(format!(
            "Failed to load CA certificates from {label} selected by {source_env}: no certificates found in PEM file. {CA_CERT_HINT}"
        ));
    }
    Ok(bundle)
}

/// Resolves and loads custom CA certificates:
/// 1. `CODEX_CA_CERTIFICATE` if set and non-empty (strictly fail-closed);
/// 2. Explicit non-system `SSL_CERT_FILE` if set and non-empty (strictly
///    fail-closed on missing, empty, or malformed PEM files; standard OS CA
///    bundles such as `/etc/ssl/certs/ca-certificates.crt` are skipped so
///    container images preserve static OpenSSL TLS fingerprints);
/// 3. Additional non-system directories in `SSL_CERT_DIR`.
pub fn resolve_and_load_custom_ca(
    codex_ca: Option<&str>,
    ssl_cert_file: Option<&str>,
    ssl_cert_dir: Option<&str>,
) -> Result<CustomCaBundle, String> {
    if let Some(raw) = codex_ca.map(str::trim).filter(|s| !s.is_empty()) {
        return load_explicit_custom_ca_from_path(Path::new(raw), CODEX_CA_CERT_ENV);
    }
    if let Some(raw) = ssl_cert_file.map(str::trim).filter(|s| !s.is_empty()) {
        let path = Path::new(raw);
        if !is_system_default_cert_file(path) {
            return load_explicit_custom_ca_from_path(path, SSL_CERT_FILE_ENV);
        }
    }
    let Some(dirs_raw) = ssl_cert_dir.map(str::trim).filter(|s| !s.is_empty()) else {
        return Ok(CustomCaBundle::empty());
    };
    let mut builder = CaBundleBuilder::new();
    for dir in env::split_paths(dirs_raw).filter(|p| !p.as_os_str().is_empty()) {
        if !is_system_default_cert_dir(&dir) {
            builder.append_dir(&dir);
        }
    }
    Ok(builder.finish())
}

/// Returns the process-wide cached custom CA bundle (`OnceLock`), preserving
/// any fail-closed `CODEX_CA_CERTIFICATE` or explicit `SSL_CERT_FILE` error.
pub fn cached_custom_ca() -> Result<&'static CustomCaBundle, String> {
    CUSTOM_CA_CACHE
        .get_or_init(|| {
            let codex_var = env::var(CODEX_CA_CERT_ENV).ok();
            let file_var = env::var(SSL_CERT_FILE_ENV).ok();
            let dir_var = env::var("SSL_CERT_DIR").ok();
            resolve_and_load_custom_ca(
                codex_var.as_deref(),
                file_var.as_deref(),
                dir_var.as_deref(),
            )
        })
        .as_ref()
        .map_err(Clone::clone)
}
