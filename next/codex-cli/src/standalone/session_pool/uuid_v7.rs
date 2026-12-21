//! UUIDv7 timestamp reading, minting, and monotonic alignment helpers.

use std::time::{SystemTime, UNIX_EPOCH};

use crate::scope::parse_uuid_bytes;

fn current_unix_ms() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as u64)
        .unwrap_or(1_767_225_600_000)
}

pub(super) fn uuid_version_from_bytes(bytes: &[u8; 16]) -> u8 {
    (bytes[6] >> 4) & 0x0f
}

fn uuid_v7_ts_from_bytes(bytes: &[u8; 16]) -> Option<u64> {
    if uuid_version_from_bytes(bytes) != 7 {
        return None;
    }
    let ts = ((bytes[0] as u64) << 40)
        | ((bytes[1] as u64) << 32)
        | ((bytes[2] as u64) << 24)
        | ((bytes[3] as u64) << 16)
        | ((bytes[4] as u64) << 8)
        | (bytes[5] as u64);
    Some(ts)
}

pub(crate) fn uuid_v7_ts_ms(raw: &str) -> Option<u64> {
    let bytes = parse_uuid_bytes(raw)?;
    uuid_v7_ts_from_bytes(&bytes)
}

fn write_uuid_v7_ts_ms(bytes: &mut [u8; 16], ts_ms: u64) {
    bytes[0] = ((ts_ms >> 40) & 0xff) as u8;
    bytes[1] = ((ts_ms >> 32) & 0xff) as u8;
    bytes[2] = ((ts_ms >> 24) & 0xff) as u8;
    bytes[3] = ((ts_ms >> 16) & 0xff) as u8;
    bytes[4] = ((ts_ms >> 8) & 0xff) as u8;
    bytes[5] = (ts_ms & 0xff) as u8;
}

fn format_uuid_bytes(bytes: &[u8; 16]) -> String {
    format!(
        "{:02x}{:02x}{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}{:02x}{:02x}{:02x}{:02x}",
        bytes[0], bytes[1], bytes[2], bytes[3],
        bytes[4], bytes[5], bytes[6], bytes[7],
        bytes[8], bytes[9], bytes[10], bytes[11],
        bytes[12], bytes[13], bytes[14], bytes[15]
    )
}

pub(super) fn mint_uuid_v7_with_min_ts(min_ts_ms: u64) -> String {
    let ts_ms = current_unix_ms().max(min_ts_ms);
    let mut bytes = [0u8; 16];
    let _ = getrandom::fill(&mut bytes);
    write_uuid_v7_ts_ms(&mut bytes, ts_ms);
    bytes[6] = (bytes[6] & 0x0f) | 0x70;
    bytes[8] = (bytes[8] & 0x3f) | 0x80;
    format_uuid_bytes(&bytes)
}

pub(super) fn align_uuid_v7_min_ts(raw: &str, min_ts_ms: u64) -> String {
    if min_ts_ms == 0 {
        return raw.to_string();
    }
    let Some(mut bytes) = parse_uuid_bytes(raw) else {
        return raw.to_string();
    };
    let Some(cur_ts) = uuid_v7_ts_from_bytes(&bytes) else {
        return raw.to_string();
    };
    if cur_ts >= min_ts_ms {
        return raw.to_string();
    }
    write_uuid_v7_ts_ms(&mut bytes, min_ts_ms);
    format_uuid_bytes(&bytes)
}

pub(super) fn rewrite_uuid_v7_exact_ts(raw: &str, target_ts_ms: u64) -> Option<String> {
    let mut bytes = parse_uuid_bytes(raw)?;
    if uuid_v7_ts_from_bytes(&bytes)? == target_ts_ms {
        return None;
    }
    write_uuid_v7_ts_ms(&mut bytes, target_ts_ms);
    Some(format_uuid_bytes(&bytes))
}

pub(super) fn mint_distinct_uuid_v7(avoid: Option<&str>, min_ts_ms: u64) -> String {
    let mut id = mint_uuid_v7_with_min_ts(min_ts_ms);
    while avoid.is_some_and(|a| id.eq_ignore_ascii_case(a)) {
        id = mint_uuid_v7_with_min_ts(min_ts_ms);
    }
    id
}
