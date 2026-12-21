//! Shared pure stateless scoping, hashing, UUID, and ASCII-JSON helpers.

use ring::digest::{digest, SHA256};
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

pub(crate) fn short_sha256_hex(data: &[u8]) -> String {
    let sum = digest(&SHA256, data);
    hex_encode(&sum.as_ref()[..16])
}

fn find_header_value<'a>(headers: &'a [(String, String)], name: &str) -> Option<&'a str> {
    headers
        .iter()
        .find(|(k, _)| k.trim().eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
        .filter(|v| !v.is_empty())
}

fn extract_turn_installation_id(headers: &[(String, String)]) -> Option<String> {
    if let Some(direct) = find_header_value(headers, "x-codex-installation-id") {
        return Some(direct.to_string());
    }
    find_header_value(headers, "x-codex-turn-metadata")
        .and_then(|v| serde_json::from_str::<serde_json::Value>(v).ok())
        .and_then(|val| {
            val.get("installation_id")
                .and_then(serde_json::Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string)
        })
}

pub(crate) fn proxy_fingerprint(proxy: Option<&str>) -> String {
    let Some(raw) = proxy.map(str::trim).filter(|s| !s.is_empty()) else {
        return "direct".to_string();
    };
    let normalized = match Url::parse(raw) {
        Ok(parsed) => format!("{}{}", parsed.scheme(), &raw[parsed.scheme().len()..]),
        Err(_) => raw.to_string(),
    };
    let sum = digest(&SHA256, normalized.as_bytes());
    hex_encode(&sum.as_ref()[..8])
}

/// Derives a partition-isolated scope key combining:
/// 1. Base scope (`explicit` e.g. `"account:<id>"` or standalone fallback);
/// 2. Normalized outbound `proxy` fingerprint (`"direct"` or 16-char hex SHA-256);
/// 3. Stable upstream account identity fingerprint (`installation_id` from
///    `x-codex-turn-metadata` and/or `chatgpt-account-id`, intentionally excluding
///    `authorization` when `explicit` scope is provided so hourly `access_token`
///    refreshes on the same account & proxy preserve warm Cloudflare cookies while
///    proxy switches or re-authorized accounts get a clean jar).
pub fn resolve_account_scope(
    explicit: Option<&str>,
    proxy: Option<&str>,
    headers: &[(String, String)],
) -> String {
    let inst = extract_turn_installation_id(headers);
    let acct = find_header_value(headers, "chatgpt-account-id");

    let base = if let Some(trimmed) = explicit.map(str::trim).filter(|s| !s.is_empty()) {
        trimmed.to_string()
    } else if let Some(ref i) = inst {
        format!("inst:{i}")
    } else if let Some(auth) = find_header_value(headers, "authorization") {
        let sum = digest(&SHA256, auth.as_bytes());
        format!("auth:{}", hex_encode(&sum.as_ref()[..16]))
    } else if let Some(a) = acct {
        format!("acct:{a}")
    } else {
        "default".to_string()
    };

    let proxy_fp = proxy_fingerprint(proxy);
    let id_fp = match (inst.as_deref(), acct) {
        (None, None) => "none".to_string(),
        (i, a) => {
            let seed = format!(
                "inst={}|acct={}",
                i.unwrap_or_default(),
                a.unwrap_or_default()
            );
            let sum = digest(&SHA256, seed.as_bytes());
            hex_encode(&sum.as_ref()[..8])
        }
    };
    format!("{base}|proxy:{proxy_fp}|id:{id_fp}")
}

/// Escapes all non-ASCII characters (`> 0x7f`) as lowercase `\uXXXX` UTF-16
/// code units, matching `codex_utils_string::json::to_ascii_json_string`.
pub fn to_ascii_json_string(raw: &str) -> String {
    if raw.is_ascii() {
        return raw.to_string();
    }
    let mut out = String::with_capacity(raw.len() + 16);
    let mut utf16_buf = [0u16; 2];
    for ch in raw.chars() {
        if ch.is_ascii() {
            out.push(ch);
        } else {
            for unit in ch.encode_utf16(&mut utf16_buf) {
                use std::fmt::Write;
                let _ = write!(out, "\\u{unit:04x}");
            }
        }
    }
    out
}

pub(crate) fn parse_uuid_bytes(raw: &str) -> Option<[u8; 16]> {
    let bytes = raw.trim().as_bytes();
    if bytes.len() != 36
        || bytes[8] != b'-'
        || bytes[13] != b'-'
        || bytes[18] != b'-'
        || bytes[23] != b'-'
    {
        return None;
    }
    let hex_val = |c: u8| -> Option<u8> {
        match c {
            b'0'..=b'9' => Some(c - b'0'),
            b'a'..=b'f' => Some(c - b'a' + 10),
            b'A'..=b'F' => Some(c - b'A' + 10),
            _ => None,
        }
    };
    let mut out = [0u8; 16];
    let mut out_idx = 0usize;
    let mut i = 0usize;
    while i < 36 {
        if bytes[i] == b'-' {
            i += 1;
            continue;
        }
        let hi = hex_val(bytes[i])?;
        let lo = hex_val(bytes[i + 1])?;
        out[out_idx] = (hi << 4) | lo;
        out_idx += 1;
        i += 2;
    }
    Some(out)
}

pub(crate) fn parse_rfc4122_uuid_bytes(raw: &str) -> Option<([u8; 16], u8)> {
    let out = parse_uuid_bytes(raw)?;
    ((out[8] & 0xc0) == 0x80).then_some((out, out[6] >> 4))
}

pub(crate) fn split_prefixed_session_key(raw: &str) -> Option<(&str, &str)> {
    let s = raw.trim();
    let (prefix, rhs) = s.split_once(':')?;
    let rhs = rhs.trim();
    if prefix.is_empty() || rhs.is_empty() || rhs.parse::<u64>().is_ok() {
        return None;
    }
    let mut chars = prefix.bytes();
    if !chars.next()?.is_ascii_lowercase() {
        return None;
    }
    if !chars.all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == b'_' || c == b'-') {
        return None;
    }
    Some((prefix, rhs))
}
