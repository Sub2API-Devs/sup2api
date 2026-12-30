use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use http::{HeaderMap, HeaderValue};
use mini_moka::sync::Cache;

use crate::wire::{derive_conversation_group_id, new_uuid_v7};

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
const MAX_COUNTED_CONVERSATIONS: u64 = 16_384;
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
    /// Reads pool settings from the internal bridge headers (`header_order` strips them
    /// before sending), falling back to environment variables and defaults.
    /// A bridge caller that does not ask for a pool has resolved the conversation and
    /// session IDs itself, so they must be sent as they are.
    pub fn from_headers(header_map: &HeaderMap, from_bridge: bool) -> Self {
        let mut cfg = Self::from_env();
        if from_bridge {
            cfg.pool_size = 0;
        }
        apply_pool_size(
            &mut cfg.pool_size,
            header_str(header_map, POOL_SIZE_HEADER).as_deref(),
        );
        apply_pool_ttl(
            &mut cfg.ttl,
            header_str(header_map, POOL_TTL_MINUTES_HEADER).as_deref(),
        );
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

struct SlotEntry {
    id: String,
    last_used_seq: AtomicU64,
}

/// Fixed-capacity LRU + lazy sliding-TTL UUIDv7 slot pool backed by `mini-moka`.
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
        let new_id = new_uuid_v7();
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

        // 2. Empty or lazily expired slot in `0..pool_size`: mint a fresh UUIDv7.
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

/// Bounded per-account pool of Grok sessions, backed by `mini-moka` lazy `time_to_idle`
/// caches (Redis-style sliding TTL without background timer threads). As in the official
/// client, a session is one conversation: `x-grok-session-id` equals `x-grok-conv-id`.
pub struct SessionPool {
    accounts: Cache<(String, usize, u64), Arc<SlotPool>>,
    /// Turns so far of each conversation, by the ID it goes out with.
    turns: Mutex<Cache<String, u64>>,
}

impl Default for SessionPool {
    fn default() -> Self {
        Self::new()
    }
}

impl SessionPool {
    pub fn new() -> Self {
        Self {
            accounts: new_pool_cache(),
            turns: Mutex::new(
                Cache::builder()
                    .max_capacity(MAX_COUNTED_CONVERSATIONS)
                    .time_to_idle(Duration::from_secs(MAX_SESSION_TTL_MINUTES * 60))
                    .build(),
            ),
        }
    }

    /// Counts a turn of the conversation that goes out as `conv_id`, from 1. Every request
    /// is a turn, as in `grok-hub`; a slot that is replaced starts over with its new ID.
    pub(crate) fn next_turn(&self, conv_id: &str) -> u64 {
        let turns = self.turns.lock().unwrap_or_else(|e| e.into_inner());
        let key = conv_id.to_string();
        let turn = turns.get(&key).unwrap_or(0) + 1;
        turns.insert(key, turn);
        turn
    }

    /// Replaces the logical conversation of a request by the ID of its slot, in both
    /// `x-grok-conv-id` and `x-grok-session-id`. A header that is absent stays absent;
    /// `x-grok-conv-group-id` follows the conversation unless the caller chose another one;
    /// `x-grok-agent-id` and `x-grok-req-id` are left untouched.
    pub(crate) fn rewrite_outbound_headers(
        &self,
        scope: &str,
        cfg: &SessionPoolConfig,
        header_map: &mut HeaderMap,
    ) {
        const CONV_HEADER: &str = "x-grok-conv-id";
        const GROUP_HEADER: &str = "x-grok-conv-group-id";
        const ID_HEADERS: [&str; 2] = [CONV_HEADER, "x-grok-session-id"];
        if cfg.pool_size == 0 || scope.is_empty() {
            return;
        }
        let Some(logical_id) = ID_HEADERS.iter().find_map(|n| header_str(header_map, n)) else {
            return;
        };
        let slots = get_or_create_slot_pool(&self.accounts, scope, cfg.pool_size, cfg.ttl);
        let slot_id = slots.resolve_id(&logical_id);
        let Ok(id) = HeaderValue::from_str(&slot_id) else {
            return;
        };
        if let Some(conv_id) = header_str(header_map, CONV_HEADER) {
            let follows = header_str(header_map, GROUP_HEADER)
                .is_none_or(|group| group == derive_conversation_group_id(&conv_id));
            let group = HeaderValue::from_str(&derive_conversation_group_id(&slot_id));
            if let (true, Ok(group)) = (follows, group) {
                header_map.insert(GROUP_HEADER, group);
            }
        }
        for name in ID_HEADERS {
            if let Some(value) = header_map.get_mut(name) {
                *value = id.clone();
            }
        }
    }
}

pub(crate) fn header_str(header_map: &HeaderMap, name: &str) -> Option<String> {
    header_map
        .get(name)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_string)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::thread;

    /// Sends one request of `conv` through the pool and returns the ID it goes out with.
    fn pooled_id(pool: &SessionPool, account: &str, cfg: &SessionPoolConfig, conv: &str) -> String {
        let mut h = HeaderMap::new();
        h.insert("x-grok-conv-id", HeaderValue::from_str(conv).unwrap());
        h.insert("x-grok-session-id", HeaderValue::from_static("logical"));
        h.insert("x-grok-agent-id", HeaderValue::from_static("fixed-agent"));
        pool.rewrite_outbound_headers(account, cfg, &mut h);
        assert_eq!(h["x-grok-session-id"], h["x-grok-conv-id"]);
        assert_eq!(h["x-grok-agent-id"], "fixed-agent");
        let id = h["x-grok-conv-id"].to_str().unwrap().to_string();
        assert_eq!(h["x-grok-conv-group-id"], derive_conversation_group_id(&id));
        assert_eq!(crate::wire::parse_standard_uuid(&id).as_ref(), Some(&id));
        assert_eq!(&id[14..15], "7");
        id
    }

    #[test]
    fn reads_the_pool_settings_from_the_bridge_headers() {
        let def = SessionPoolConfig::default();
        assert_eq!(def.pool_size, 4);
        assert_eq!(def.ttl, Duration::from_secs(240 * 60));

        let mut hdrs = HeaderMap::new();
        hdrs.insert(POOL_SIZE_HEADER, HeaderValue::from_static("4"));
        hdrs.insert(POOL_TTL_MINUTES_HEADER, HeaderValue::from_static("240"));
        assert_eq!(SessionPoolConfig::from_headers(&hdrs, true), def);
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
            let cfg = SessionPoolConfig::from_headers(&hdrs, from_bridge);
            assert_eq!(cfg.pool_size, want, "size {size:?}, bridge {from_bridge}");
        }
    }

    #[test]
    fn conversations_share_a_bounded_number_of_sessions_per_account() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig::default();
        let ids: Vec<String> = (0..12)
            .map(|i| pooled_id(&pool, "account:10", &cfg, &format!("conv-{i}")))
            .collect();
        for (i, id) in ids.iter().enumerate() {
            // The first four get a slot each; later ones reuse the least recently used.
            assert_eq!(ids.iter().position(|other| other == id), Some(i % 4));
        }
        assert_eq!(pooled_id(&pool, "account:10", &cfg, "conv-11"), ids[11]);
        assert!(!ids.contains(&pooled_id(&pool, "account:11", &cfg, "conv-0")));
    }

    #[test]
    fn a_slot_lives_while_it_is_used_and_is_replaced_after_idling() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig {
            pool_size: 4,
            ttl: Duration::from_millis(400),
        };
        let used = pooled_id(&pool, "account:10", &cfg, "conv-used");
        let idle = pooled_id(&pool, "account:10", &cfg, "conv-idle");
        for _ in 0..4 {
            thread::sleep(Duration::from_millis(150));
            assert_eq!(pooled_id(&pool, "account:10", &cfg, "conv-used"), used);
        }
        assert_ne!(pooled_id(&pool, "account:10", &cfg, "conv-idle"), idle);
        thread::sleep(Duration::from_millis(500));
        assert_ne!(pooled_id(&pool, "account:10", &cfg, "conv-used"), used);
    }

    #[test]
    fn turns_are_counted_per_conversation_from_one() {
        let pool = SessionPool::new();
        assert_eq!([(); 3].map(|()| pool.next_turn("a")), [1, 2, 3]);
        assert_eq!(pool.next_turn("b"), 1);
        assert_eq!(pool.next_turn("a"), 4);
    }

    #[test]
    fn absent_id_headers_stay_absent() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig::default();
        let mut h = HeaderMap::new();
        pool.rewrite_outbound_headers("account:10", &cfg, &mut h);
        assert!(h.is_empty());
        h.insert("x-grok-session-id", HeaderValue::from_static("conv"));
        pool.rewrite_outbound_headers("account:10", &cfg, &mut h);
        assert_eq!(h.len(), 1);
    }

    #[test]
    fn the_group_follows_the_conversation_unless_the_caller_chose_another() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig::default();
        let send = |group: Option<&str>| {
            let mut h = HeaderMap::new();
            h.insert("x-grok-conv-id", HeaderValue::from_static("conv"));
            if let Some(group) = group {
                h.insert(
                    "x-grok-conv-group-id",
                    HeaderValue::from_str(group).unwrap(),
                );
            }
            pool.rewrite_outbound_headers("account:10", &cfg, &mut h);
            let text = |name: &str| h[name].to_str().unwrap().to_string();
            (text("x-grok-conv-id"), text("x-grok-conv-group-id"))
        };
        let (conv, group) = send(None);
        assert_eq!(group, derive_conversation_group_id(&conv));
        let derived = derive_conversation_group_id("conv");
        assert_eq!(send(Some(&derived)), (conv.clone(), group));
        assert_eq!(send(Some("root-group")), (conv, "root-group".to_string()));
    }
}
