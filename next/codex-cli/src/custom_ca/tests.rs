use super::*;
use crate::net_policy::{is_blocked_hostname, is_public_ip, validate_url_policy};
use url::Url;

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
    let kp =
        EcdsaKeyPair::from_pkcs8(&ECDSA_P256_SHA256_ASN1_SIGNING, pkcs8.as_ref(), &rng).unwrap();

    let sig_alg = asn1_wrap(
        0x30,
        &[0x06, 0x08, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x04, 0x03, 0x02],
    );
    let cn_oid = [0x06, 0x03, 0x55, 0x04, 0x03];
    let mut atv = Vec::from(cn_oid);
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
        let skipped = resolve_and_load_custom_ca(None, Some(sys_bundle), None).unwrap();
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
    let via_ssl_file = resolve_and_load_custom_ca(None, Some(custom_str), None).unwrap();
    assert_eq!(via_ssl_file.certs.len(), 1);
    assert_ne!(via_ssl_file.hash, 0);

    let via_codex_ca = resolve_and_load_custom_ca(
        Some(custom_str),
        Some("/etc/ssl/certs/ca-certificates.crt"),
        None,
    )
    .unwrap();
    assert_eq!(via_codex_ca.certs.len(), 1);
    assert_eq!(via_codex_ca.hash, via_ssl_file.hash);

    // Explicit non-system SSL_CERT_FILE MUST fail closed on missing, empty, or malformed PEM!
    let missing_ssl_err =
        resolve_and_load_custom_ca(None, Some(base.join("missing.pem").to_str().unwrap()), None)
            .err()
            .expect("missing explicit SSL_CERT_FILE must fail closed");
    assert!(
        missing_ssl_err.contains("SSL_CERT_FILE"),
        "{missing_ssl_err}"
    );

    let empty_ssl = base.join("empty-ssl.pem");
    fs::write(&empty_ssl, "# no certs\n").unwrap();
    let empty_ssl_err = resolve_and_load_custom_ca(None, Some(empty_ssl.to_str().unwrap()), None)
        .err()
        .expect("empty explicit SSL_CERT_FILE must fail closed");
    assert!(
        empty_ssl_err.contains("SSL_CERT_FILE")
            && empty_ssl_err.contains("no certificates found in PEM file"),
        "{empty_ssl_err}"
    );

    let malformed_ssl = base.join("malformed-ssl.pem");
    fs::write(
        &malformed_ssl,
        "-----BEGIN CERTIFICATE-----\n@@@invalid-base64@@@\n-----END CERTIFICATE-----\n",
    )
    .unwrap();
    let malformed_ssl_err =
        resolve_and_load_custom_ca(None, Some(malformed_ssl.to_str().unwrap()), None)
            .err()
            .expect("malformed explicit SSL_CERT_FILE must fail closed");
    assert!(
        malformed_ssl_err.contains("SSL_CERT_FILE"),
        "{malformed_ssl_err}"
    );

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

    let bundle = resolve_and_load_custom_ca(None, None, Some(&joined)).unwrap();
    assert_eq!(bundle.certs.len(), 2);
    assert_ne!(bundle.hash, 0);

    let sys_only = resolve_and_load_custom_ca(None, None, Some("/etc/ssl/certs")).unwrap();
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

#[test]
fn trusted_certificate_pem_strips_openssl_aux_bytes_and_explicit_codex_ca_fails_closed() {
    let base = env::temp_dir().join(format!("sub2api-codex-ca-trusted-{}", std::process::id()));
    let _ = fs::remove_dir_all(&base);
    fs::create_dir_all(&base).unwrap();

    let std_pem_a = make_test_ca_pem("sub2api-trusted-ca-a");
    let std_pem_b = make_test_ca_pem("sub2api-trusted-ca-b");
    let std_bundle = parse_custom_ca_pem_bytes(std_pem_a.as_bytes(), "std.pem");
    assert_eq!(std_bundle.certs.len(), 1);
    let cert_a_der = std_bundle.ders[0].as_ref();

    let aux_metadata = asn1_wrap(
        0x30,
        &[
            0x30, 0x0a, 0x06, 0x08, 0x2b, 0x06, 0x01, 0x05, 0x05, 0x07, 0x03, 0x01,
        ],
    );
    let mut cert_plus_aux = Vec::from(cert_a_der);
    cert_plus_aux.extend_from_slice(&aux_metadata);
    let trusted_pem = format!(
        "# OpenSSL trusted CA fixture\n-----BEGIN TRUSTED CERTIFICATE-----\n{}\n-----END TRUSTED CERTIFICATE-----\n",
        BASE64_STANDARD.encode(&cert_plus_aux)
    );
    let trusted_path = base.join("trusted-root.pem");
    fs::write(&trusted_path, &trusted_pem).unwrap();
    let trusted_str = trusted_path.to_str().unwrap();

    let via_codex = resolve_and_load_custom_ca(Some(trusted_str), None, None).unwrap();
    assert_eq!(via_codex.certs.len(), 1);
    assert_eq!(via_codex.ders[0].as_ref(), cert_a_der);
    assert_eq!(via_codex.hash, std_bundle.hash);

    let via_ssl_file = resolve_and_load_custom_ca(None, Some(trusted_str), None).unwrap();
    assert_eq!(via_ssl_file.certs.len(), 1);
    assert_eq!(via_ssl_file.hash, std_bundle.hash);

    let mixed_valid = format!(
        "{trusted_pem}\n-----BEGIN X509 CRL-----\n{}\n-----END X509 CRL-----\n{std_pem_b}",
        BASE64_STANDARD.encode([0x30, 0x03, 0x02, 0x01, 0x00])
    );
    let mixed_path = base.join("mixed-trusted-crl.pem");
    fs::write(&mixed_path, mixed_valid).unwrap();
    let loaded_mixed =
        resolve_and_load_custom_ca(Some(mixed_path.to_str().unwrap()), None, None).unwrap();
    assert_eq!(loaded_mixed.certs.len(), 2);

    let missing_err = resolve_and_load_custom_ca(
        Some(base.join("does-not-exist.pem").to_str().unwrap()),
        None,
        None,
    )
    .err()
    .expect("missing CODEX_CA_CERTIFICATE must fail closed");
    assert!(
        missing_err.contains("CODEX_CA_CERTIFICATE"),
        "{missing_err}"
    );

    let empty_path = base.join("empty.pem");
    fs::write(&empty_path, "# comment only\n").unwrap();
    let empty_err = resolve_and_load_custom_ca(Some(empty_path.to_str().unwrap()), None, None)
        .err()
        .expect("empty CODEX_CA_CERTIFICATE must fail closed");
    assert!(
        empty_err.contains("no certificates found in PEM file"),
        "{empty_err}"
    );

    let corrupt_path = base.join("corrupt.pem");
    fs::write(
        &corrupt_path,
        "-----BEGIN CERTIFICATE-----\n@@@bad-base64@@@\n-----END CERTIFICATE-----\n",
    )
    .unwrap();
    assert!(resolve_and_load_custom_ca(Some(corrupt_path.to_str().unwrap()), None, None).is_err());

    let bad_trusted_der = base.join("bad-trusted.pem");
    fs::write(
        &bad_trusted_der,
        format!(
            "-----BEGIN TRUSTED CERTIFICATE-----\n{}\n-----END TRUSTED CERTIFICATE-----\n",
            BASE64_STANDARD.encode([0x30, 0x82, 0x05, 0x00, 0x01])
        ),
    )
    .unwrap();
    assert!(
        resolve_and_load_custom_ca(Some(bad_trusted_der.to_str().unwrap()), None, None).is_err()
    );

    let _ = fs::remove_dir_all(&base);
}
