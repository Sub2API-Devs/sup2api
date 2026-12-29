use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use http::{HeaderMap, HeaderName, HeaderValue};
use mini_moka::sync::Cache;
use url::Url;

use crate::wire::random_uuid_v4;

pub const POOL_SIZE_HEADER: &str = "x-sub2api-grok-pool-size";
pub const POOL_TTL_MINUTES_HEADER: &str = "x-sub2api-grok-pool-ttl-min";

pub const POOL_SIZE_ENV: &str = "SUB2API_GROK_SESSION_POOL_SIZE";
pub const POOL_TTL_MINUTES_ENV: &str = "SUB2API_GROK_SESSION_TTL_MINUTES";

pub const DEFAULT_SESSION_POOL_SIZE: usize = 4;
pub const MAX_SESSION_POOL_SIZE: usize = 64;
pub const DEFAULT_SESSION_TTL_MINUTES: u64 = 240;
pub const MIN_SESSION_TTL_MINUTES: u64 = 5;
pub const MAX_SESSION_TTL_MINUTES: u64 = 1440;

const MAX_ACCOUNT_POOLS: u64 = 4096;
const MAX_ROUTES_PER_ACCOUNT: u64 = 512;

#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct SessionPoolConfig {
    pub pool_size: usize,
    pub ttl: Duration,
}

impl Default for SessionPoolConfig {
    fn default() -> Self {
        Self {
            pool_size: DEFAULT_SESSION_POOL_SIZE,
            ttl: Duration::from_secs(DEFAULT_SESSION_TTL_MINUTES * 60),
        }
    }
}

fn apply_pool_size(target: &mut usize, raw: Option<&str>) {
    if let Some(n) = raw.and_then(|s| s.trim().parse::<usize>().ok()) {
        *target = n.min(MAX_SESSION_POOL_SIZE);
    }
}

fn apply_pool_ttl(target: &mut Duration, raw: Option<&str>) {
    if let Some(m) = raw.and_then(|s| s.trim().parse::<u64>().ok()) {
        *target =
            Duration::from_secs(m.clamp(MIN_SESSION_TTL_MINUTES, MAX_SESSION_TTL_MINUTES) * 60);
    }
}

impl SessionPoolConfig {
    /// Reads pool settings from internal bridge headers (always popped before
    /// sending upstream), falling back to environment variables and defaults.
    /// A bridge caller that does not ask for a pool has resolved the conversation and
    /// session IDs itself, so they must be sent as they are.
    pub fn take_from_headers(header_map: &mut HeaderMap, from_bridge: bool) -> Self {
        let mut cfg = Self::from_env();
        if from_bridge {
            cfg.pool_size = 0;
        }
        let size_hdr = pop_header_str(header_map, POOL_SIZE_HEADER);
        let ttl_hdr = pop_header_str(header_map, POOL_TTL_MINUTES_HEADER);
        apply_pool_size(&mut cfg.pool_size, size_hdr.as_deref());
        apply_pool_ttl(&mut cfg.ttl, ttl_hdr.as_deref());
        cfg
    }

    pub fn from_env() -> Self {
        let mut cfg = Self::default();
        apply_pool_size(
            &mut cfg.pool_size,
            std::env::var(POOL_SIZE_ENV).ok().as_deref(),
        );
        apply_pool_ttl(
            &mut cfg.ttl,
            std::env::var(POOL_TTL_MINUTES_ENV).ok().as_deref(),
        );
        cfg
    }
}

pub(crate) fn is_grok_sampling_endpoint(url: &Url) -> bool {
    let p = url.path().trim_end_matches('/');
    p.ends_with("/responses") || p.ends_with("/chat/completions")
}

struct SlotEntry {
    id: String,
    last_used_seq: AtomicU64,
}

/// Fixed-capacity LRU + lazy sliding-TTL UUIDv4 slot pool backed by `mini-moka`.
struct SlotPool {
    pool_size: usize,
    slots: Cache<usize, Arc<SlotEntry>>,
    routes: Cache<String, (usize, String)>,
    seq: Mutex<u64>,
}

impl SlotPool {
    fn new(pool_size: usize, ttl: Duration) -> Self {
        let slots = Cache::builder()
            .max_capacity(pool_size as u64)
            .time_to_idle(ttl)
            .build();
        let routes = Cache::builder()
            .max_capacity(MAX_ROUTES_PER_ACCOUNT)
            .time_to_idle(ttl)
            .build();
        Self {
            pool_size,
            slots,
            routes,
            seq: Mutex::new(0),
        }
    }

    fn mint_slot_entry(&self, slot_idx: usize, logical_id: &str, cur_seq: u64) -> String {
        let new_id = random_uuid_v4();
        let entry = Arc::new(SlotEntry {
            id: new_id.clone(),
            last_used_seq: AtomicU64::new(cur_seq),
        });
        self.slots.insert(slot_idx, entry);
        if !logical_id.is_empty() {
            self.routes
                .insert(logical_id.to_string(), (slot_idx, new_id.clone()));
        }
        new_id
    }

    fn resolve_id(&self, logical_id: &str) -> String {
        let mut seq_guard = self.seq.lock().unwrap_or_else(|e| e.into_inner());
        *seq_guard += 1;
        let cur_seq = *seq_guard;

        // 1. Sticky logical route to a live slot: `Cache::get` extends `time_to_idle`.
        let logical_key = logical_id.to_string();
        if !logical_key.is_empty() {
            if let Some((slot_idx, bound_id)) = self.routes.get(&logical_key) {
                if let Some(entry) = self.slots.get(&slot_idx) {
                    if entry.id == bound_id {
                        entry.last_used_seq.store(cur_seq, Ordering::Relaxed);
                        return entry.id.clone();
                    }
                }
                self.routes.invalidate(&logical_key);
            }
        }

        // 2. Empty or lazily expired slot in `0..pool_size`: mint a fresh UUIDv4.
        for idx in 0..self.pool_size {
            if !self.slots.contains_key(&idx) {
                return self.mint_slot_entry(idx, logical_id, cur_seq);
            }
        }

        // 3. Overflow: reuse the LRU active slot and extend its TTI.
        let mut best_lru: Option<(usize, u64)> = None;
        for item in self.slots.iter() {
            let idx = *item.key();
            if idx >= self.pool_size {
                continue;
            }
            let seq = item.value().last_used_seq.load(Ordering::Relaxed);
            if best_lru.is_none_or(|(_, best_seq)| seq < best_seq) {
                best_lru = Some((idx, seq));
            }
        }

        let target_idx = best_lru.map(|(i, _)| i).unwrap_or(0);
        if let Some(entry) = self.slots.get(&target_idx) {
            entry.last_used_seq.store(cur_seq, Ordering::Relaxed);
            if !logical_id.is_empty() {
                self.routes
                    .insert(logical_id.to_string(), (target_idx, entry.id.clone()));
            }
            return entry.id.clone();
        }

        self.mint_slot_entry(target_idx, logical_id, cur_seq)
    }
}

fn new_pool_cache() -> Cache<(String, usize, u64), Arc<SlotPool>> {
    Cache::builder()
        .max_capacity(MAX_ACCOUNT_POOLS)
        .time_to_idle(Duration::from_secs(24 * 60 * 60))
        .build()
}

fn get_or_create_slot_pool(
    cache: &Cache<(String, usize, u64), Arc<SlotPool>>,
    scope: &str,
    pool_size: usize,
    ttl: Duration,
) -> Arc<SlotPool> {
    let ttl_secs = ttl.as_secs().max(1);
    let key = (scope.to_string(), pool_size, ttl_secs);
    if let Some(pool) = cache.get(&key) {
        return pool;
    }
    let pool = Arc::new(SlotPool::new(pool_size, ttl));
    cache.insert(key, pool.clone());
    pool
}

/// Bounded per-account Grok conversation (`x-grok-conv-id`) and CLI session
/// (`x-grok-session-id`) pool backed by `mini-moka` lazy `time_to_idle` caches
/// (Redis-style sliding TTL without background timer threads).
pub struct SessionPool {
    convs: Cache<(String, usize, u64), Arc<SlotPool>>,
    cli_sessions: Cache<(String, usize, u64), Arc<SlotPool>>,
}

impl Default for SessionPool {
    fn default() -> Self {
        Self::new()
    }
}

impl SessionPool {
    pub fn new() -> Self {
        Self {
            convs: new_pool_cache(),
            cli_sessions: new_pool_cache(),
        }
    }

    /// Rewrites `x-grok-conv-id` into bounded per-account conversation slots and
    /// manages the 1-slot per-account lazy-expiring `x-grok-session-id` lifecycle.
    /// Fixed `x-grok-agent-id` and unique `x-grok-req-id` are left untouched.
    pub(crate) fn rewrite_outbound_headers(
        &self,
        scope: &str,
        cfg: &SessionPoolConfig,
        header_map: &mut HeaderMap,
    ) {
        if cfg.pool_size == 0 || scope.is_empty() {
            return;
        }
        if let Some(orig_conv) = header_str(header_map, "x-grok-conv-id") {
            let conv_pool = get_or_create_slot_pool(&self.convs, scope, cfg.pool_size, cfg.ttl);
            let pooled_conv = conv_pool.resolve_id(&orig_conv);
            set_header(header_map, "x-grok-conv-id", &pooled_conv);
        }
        if header_map.contains_key("x-grok-session-id") {
            let sess_pool = get_or_create_slot_pool(&self.cli_sessions, scope, 1, cfg.ttl);
            let pooled_sess = sess_pool.resolve_id("session");
            set_header(header_map, "x-grok-session-id", &pooled_sess);
        }
    }
}

fn pop_header_str(header_map: &mut HeaderMap, name: &str) -> Option<String> {
    header_map
        .remove(name)
        .and_then(|v| v.to_str().ok().map(str::trim).map(str::to_string))
        .filter(|s| !s.is_empty())
}

fn header_str(header_map: &HeaderMap, name: &str) -> Option<String> {
    header_map
        .get(name)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_string)
}

fn set_header(header_map: &mut HeaderMap, name: &str, value: &str) {
    if let (Ok(hn), Ok(hv)) = (
        HeaderName::from_bytes(name.as_bytes()),
        HeaderValue::from_str(value),
    ) {
        header_map.insert(hn, hv);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashSet;
    use std::thread;

    #[test]
    fn bounds_conv_ids_and_rotates_cli_session_lazily_without_touching_agent_id() {
        let pool = SessionPool::new();
        let def = SessionPoolConfig::default();
        assert_eq!(def.pool_size, 4);
        assert_eq!(def.ttl, Duration::from_secs(240 * 60));

        let mut hdrs = HeaderMap::new();
        hdrs.insert(POOL_SIZE_HEADER, HeaderValue::from_static("4"));
        hdrs.insert(POOL_TTL_MINUTES_HEADER, HeaderValue::from_static("240"));
        let parsed = SessionPoolConfig::take_from_headers(&mut hdrs, true);
        assert_eq!(parsed, def);
        assert!(hdrs.is_empty(), "internal pool headers must be stripped");
        for (size, from_bridge, want) in [
            (None, false, 4),
            (None, true, 0),
            (Some("0"), false, 0),
            (Some("0"), true, 0),
            (Some("nonsense"), true, 0),
        ] {
            let mut hdrs = HeaderMap::new();
            if let Some(size) = size {
                hdrs.insert(POOL_SIZE_HEADER, HeaderValue::from_static(size));
            }
            let cfg = SessionPoolConfig::take_from_headers(&mut hdrs, from_bridge);
            assert_eq!(cfg.pool_size, want, "size {size:?}, bridge {from_bridge}");
        }

        let cfg = SessionPoolConfig {
            pool_size: 4,
            ttl: Duration::from_millis(120),
        };
        let mut seen_convs = Vec::new();
        let mut seen_sessions = HashSet::new();
        for i in 0..12 {
            let mut h = HeaderMap::new();
            h.insert(
                "x-grok-conv-id",
                HeaderValue::from_str(&format!("conv-{i}")).unwrap(),
            );
            h.insert(
                "x-grok-session-id",
                HeaderValue::from_static("go-logical-sess"),
            );
            h.insert(
                "x-grok-agent-id",
                HeaderValue::from_static("fixed-agent-id"),
            );
            pool.rewrite_outbound_headers("account:10", &cfg, &mut h);
            let conv = h
                .get("x-grok-conv-id")
                .unwrap()
                .to_str()
                .unwrap()
                .to_string();
            let sess = h
                .get("x-grok-session-id")
                .unwrap()
                .to_str()
                .unwrap()
                .to_string();
            assert_eq!(conv.len(), 36);
            assert_eq!(&conv[14..15], "4");
            assert_eq!(sess.len(), 36);
            assert_eq!(&sess[14..15], "4");
            assert_eq!(
                h.get("x-grok-agent-id").unwrap().to_str().unwrap(),
                "fixed-agent-id"
            );
            seen_convs.push(conv);
            seen_sessions.insert(sess);
        }
        assert_eq!(seen_convs[..4].iter().collect::<HashSet<_>>().len(), 4);
        for c in &seen_convs[4..] {
            assert!(
                seen_convs[..4].contains(c),
                "overflow conv created unexpected slot: {c}"
            );
        }
        assert_eq!(
            seen_sessions.len(),
            1,
            "active account shares one CLI session UUID"
        );

        // Sliding TTL renewal on conv-0 keeps conv-0 & account session alive past 120ms,
        // while idle slots 1..3 expire lazily and mint a fresh UUIDv4!
        let pinned_conv = seen_convs[0].clone();
        let pinned_sess = seen_sessions.into_iter().next().unwrap();
        for _ in 0..4 {
            thread::sleep(Duration::from_millis(50));
            let mut h = HeaderMap::new();
            h.insert("x-grok-conv-id", HeaderValue::from_static("conv-0"));
            h.insert(
                "x-grok-session-id",
                HeaderValue::from_static("go-logical-sess"),
            );
            pool.rewrite_outbound_headers("account:10", &cfg, &mut h);
            assert_eq!(
                h.get("x-grok-conv-id").unwrap().to_str().unwrap(),
                pinned_conv
            );
            assert_eq!(
                h.get("x-grok-session-id").unwrap().to_str().unwrap(),
                pinned_sess
            );
        }
        let mut h_fresh = HeaderMap::new();
        h_fresh.insert(
            "x-grok-conv-id",
            HeaderValue::from_static("conv-after-expiry"),
        );
        h_fresh.insert(
            "x-grok-session-id",
            HeaderValue::from_static("go-logical-sess"),
        );
        pool.rewrite_outbound_headers("account:10", &cfg, &mut h_fresh);
        let fresh_conv = h_fresh
            .get("x-grok-conv-id")
            .unwrap()
            .to_str()
            .unwrap()
            .to_string();
        assert!(!seen_convs[..4].contains(&fresh_conv));

        // Account isolation & lazy session rotation after full idle expiry:
        thread::sleep(Duration::from_millis(160));
        let mut h_rotated = HeaderMap::new();
        h_rotated.insert("x-grok-conv-id", HeaderValue::from_static("conv-0"));
        h_rotated.insert(
            "x-grok-session-id",
            HeaderValue::from_static("go-logical-sess"),
        );
        pool.rewrite_outbound_headers("account:10", &cfg, &mut h_rotated);
        assert_ne!(
            h_rotated
                .get("x-grok-session-id")
                .unwrap()
                .to_str()
                .unwrap(),
            pinned_sess
        );
    }
}
