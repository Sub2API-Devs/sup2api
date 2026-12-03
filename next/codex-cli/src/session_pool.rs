#[cfg(test)]
use std::collections::HashSet;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use http::{HeaderMap, HeaderName, HeaderValue};
use mini_moka::sync::Cache;
use serde_json::Value;

pub const POOL_SIZE_HEADER: &str = "x-sub2api-codex-pool-size";
pub const POOL_TTL_MINUTES_HEADER: &str = "x-sub2api-codex-pool-ttl-min";
pub const TURN_POOL_SIZE_HEADER: &str = "x-sub2api-codex-turn-pool-size";
pub const TURN_POOL_TTL_MINUTES_HEADER: &str = "x-sub2api-codex-turn-ttl-min";

pub const POOL_SIZE_ENV: &str = "SUB2API_CODEX_SESSION_POOL_SIZE";
pub const POOL_TTL_MINUTES_ENV: &str = "SUB2API_CODEX_SESSION_TTL_MINUTES";
pub const TURN_POOL_SIZE_ENV: &str = "SUB2API_CODEX_TURN_POOL_SIZE";
pub const TURN_POOL_TTL_MINUTES_ENV: &str = "SUB2API_CODEX_TURN_TTL_MINUTES";

pub const DEFAULT_SESSION_POOL_SIZE: usize = 4;
pub const MAX_SESSION_POOL_SIZE: usize = 64;
pub const DEFAULT_SESSION_TTL_MINUTES: u64 = 240;
pub const MIN_SESSION_TTL_MINUTES: u64 = 5;
pub const MAX_SESSION_TTL_MINUTES: u64 = 1440;

pub const DEFAULT_TURN_POOL_SIZE: usize = 5;
pub const DEFAULT_TURN_TTL_MINUTES: u64 = 10;
pub const MIN_TURN_TTL_MINUTES: u64 = 1;

const MAX_ACCOUNT_POOLS: u64 = 4096;
const MAX_ROUTES_PER_ACCOUNT: u64 = 512;

#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct SessionPoolConfig {
    pub pool_size: usize,
    pub ttl: Duration,
    pub turn_pool_size: usize,
    pub turn_ttl: Duration,
}

impl Default for SessionPoolConfig {
    fn default() -> Self {
        Self {
            pool_size: DEFAULT_SESSION_POOL_SIZE,
            ttl: Duration::from_secs(DEFAULT_SESSION_TTL_MINUTES * 60),
            turn_pool_size: DEFAULT_TURN_POOL_SIZE,
            turn_ttl: Duration::from_secs(DEFAULT_TURN_TTL_MINUTES * 60),
        }
    }
}

fn apply_pool_size(target: &mut usize, raw: Option<&str>) {
    if let Some(n) = raw.and_then(|s| s.trim().parse::<usize>().ok()) {
        *target = n.min(MAX_SESSION_POOL_SIZE);
    }
}

fn apply_pool_ttl(target: &mut Duration, raw: Option<&str>, min_minutes: u64) {
    if let Some(m) = raw.and_then(|s| s.trim().parse::<u64>().ok()) {
        *target = Duration::from_secs(m.clamp(min_minutes, MAX_SESSION_TTL_MINUTES) * 60);
    }
}

impl SessionPoolConfig {
    /// Reads pool settings from internal bridge headers (always popped before
    /// trace/send), falling back to environment variables and built-in defaults.
    pub fn take_from_headers(header_map: &mut HeaderMap) -> Self {
        let mut cfg = Self::from_env();
        let pool_size_hdr = pop_header_str(header_map, POOL_SIZE_HEADER);
        let pool_ttl_hdr = pop_header_str(header_map, POOL_TTL_MINUTES_HEADER);
        let turn_size_hdr = pop_header_str(header_map, TURN_POOL_SIZE_HEADER);
        let turn_ttl_hdr = pop_header_str(header_map, TURN_POOL_TTL_MINUTES_HEADER);
        apply_pool_size(&mut cfg.pool_size, pool_size_hdr.as_deref());
        apply_pool_ttl(
            &mut cfg.ttl,
            pool_ttl_hdr.as_deref(),
            MIN_SESSION_TTL_MINUTES,
        );
        apply_pool_size(&mut cfg.turn_pool_size, turn_size_hdr.as_deref());
        apply_pool_ttl(
            &mut cfg.turn_ttl,
            turn_ttl_hdr.as_deref(),
            MIN_TURN_TTL_MINUTES,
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
            MIN_SESSION_TTL_MINUTES,
        );
        apply_pool_size(
            &mut cfg.turn_pool_size,
            std::env::var(TURN_POOL_SIZE_ENV).ok().as_deref(),
        );
        apply_pool_ttl(
            &mut cfg.turn_ttl,
            std::env::var(TURN_POOL_TTL_MINUTES_ENV).ok().as_deref(),
            MIN_TURN_TTL_MINUTES,
        );
        cfg
    }
}

fn pop_header_str(header_map: &mut HeaderMap, name: &str) -> Option<String> {
    header_map
        .remove(name)
        .and_then(|v| v.to_str().ok().map(str::trim).map(str::to_string))
        .filter(|s| !s.is_empty())
}

struct SlotEntry {
    id: String,
    owner_session: String,
    last_used_seq: AtomicU64,
}

fn current_unix_ms() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as u64)
        .unwrap_or(1_767_225_600_000)
}

fn parse_uuid_bytes(raw: &str) -> Option<[u8; 16]> {
    let s = raw.trim();
    if s.len() != 36 {
        return None;
    }
    let bytes_in = s.as_bytes();
    if bytes_in[8] != b'-' || bytes_in[13] != b'-' || bytes_in[18] != b'-' || bytes_in[23] != b'-' {
        return None;
    }
    let mut out = [0u8; 16];
    let mut out_idx = 0usize;
    let mut i = 0usize;
    while i < 36 {
        if bytes_in[i] == b'-' {
            i += 1;
            continue;
        }
        let hi = (bytes_in[i] as char).to_digit(16)? as u8;
        let lo = (bytes_in[i + 1] as char).to_digit(16)? as u8;
        out[out_idx] = (hi << 4) | lo;
        out_idx += 1;
        i += 2;
    }
    Some(out)
}

fn uuid_v7_ts_from_bytes(bytes: &[u8; 16]) -> Option<u64> {
    if (bytes[6] & 0xf0) != 0x70 {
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

#[cfg_attr(not(test), allow(dead_code))]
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

fn mint_uuid_v7_with_min_ts(min_ts_ms: u64) -> String {
    let ts_ms = current_unix_ms().max(min_ts_ms);
    let mut bytes = [0u8; 16];
    let _ = getrandom::fill(&mut bytes);
    write_uuid_v7_ts_ms(&mut bytes, ts_ms);
    bytes[6] = (bytes[6] & 0x0f) | 0x70;
    bytes[8] = (bytes[8] & 0x3f) | 0x80;
    format_uuid_bytes(&bytes)
}

/// Ensures a canonical UUIDv7 has timestamp >= `min_ts_ms` while preserving its
/// deterministic lower 80 bits (non-UUID strings are returned unchanged).
fn align_uuid_v7_min_ts(raw: &str, min_ts_ms: u64) -> String {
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

fn mint_distinct_uuid_v7(avoid: Option<&str>, min_ts_ms: u64) -> String {
    let mut id = mint_uuid_v7_with_min_ts(min_ts_ms);
    while avoid.is_some_and(|a| id.eq_ignore_ascii_case(a)) {
        id = mint_uuid_v7_with_min_ts(min_ts_ms);
    }
    id
}

/// Fixed-capacity LRU + lazy sliding-TTL UUIDv7 slot pool shared by both
/// per-account `session/thread` IDs and `root_turn_id` values.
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

    fn mint_slot_entry(
        &self,
        slot_idx: usize,
        logical_id: &str,
        owner_session: &str,
        min_ts_ms: u64,
        cur_seq: u64,
        avoid_id: Option<&str>,
    ) -> String {
        let new_id = mint_distinct_uuid_v7(avoid_id, min_ts_ms);
        let entry = Arc::new(SlotEntry {
            id: new_id.clone(),
            owner_session: owner_session.to_string(),
            last_used_seq: AtomicU64::new(cur_seq),
        });
        self.slots.insert(slot_idx, entry);
        if !logical_id.is_empty() {
            self.routes
                .insert(logical_id.to_string(), (slot_idx, new_id.clone()));
        }
        new_id
    }

    #[cfg(test)]
    fn resolve_id(&self, logical_id: &str, avoid_id: Option<&str>) -> String {
        self.resolve_with_owner(logical_id, "", 0, avoid_id)
    }

    fn resolve_with_owner(
        &self,
        logical_id: &str,
        owner_session: &str,
        min_ts_ms: u64,
        avoid_id: Option<&str>,
    ) -> String {
        let mut seq_guard = self.seq.lock().unwrap_or_else(|e| e.into_inner());
        *seq_guard += 1;
        let cur_seq = *seq_guard;

        // 1. Sticky logical route to a live slot: `Cache::get` extends `time_to_idle`.
        //    Do not reject on `owner_session` mismatch so nested subagents
        //    (`Root -> Child -> Grandchild`) always share the ancestor's `root_turn_id`.
        let logical_key = logical_id.to_string();
        if !logical_key.is_empty() {
            if let Some((slot_idx, bound_id)) = self.routes.get(&logical_key) {
                if let Some(entry) = self.slots.get(&slot_idx) {
                    if entry.id == bound_id && avoid_id != Some(entry.id.as_str()) {
                        entry.last_used_seq.store(cur_seq, Ordering::Relaxed);
                        return entry.id.clone();
                    }
                }
                self.routes.invalidate(&logical_key);
            }
        }

        // 2. If any slot index in `0..pool_size` is empty (initial or lazily expired
        //    after idle >= TTL), allocate a fresh UUIDv7 slot bound to `owner_session`.
        for idx in 0..self.pool_size {
            if !self.slots.contains_key(&idx) {
                return self.mint_slot_entry(
                    idx,
                    logical_id,
                    owner_session,
                    min_ts_ms,
                    cur_seq,
                    avoid_id,
                );
            }
        }

        // 3. All `pool_size` slots are active: reuse the LRU live slot belonging to
        //    `owner_session` first (preventing cross-session drift), falling back to
        //    the global LRU slot if `owner_session` has no live slot yet.
        let mut best_owner_lru: Option<(usize, u64)> = None;
        let mut best_global_lru: Option<(usize, u64)> = None;
        let mut fallback_lru: Option<(usize, u64)> = None;
        for item in self.slots.iter() {
            let idx = *item.key();
            let entry_ref = item.value();
            if idx >= self.pool_size {
                continue;
            }
            let seq = entry_ref.last_used_seq.load(Ordering::Relaxed);
            if fallback_lru.is_none_or(|(_, best_seq)| seq < best_seq) {
                fallback_lru = Some((idx, seq));
            }
            if avoid_id == Some(entry_ref.id.as_str()) && self.pool_size > 1 {
                continue;
            }
            if !owner_session.is_empty()
                && entry_ref.owner_session == owner_session
                && best_owner_lru.is_none_or(|(_, best_seq)| seq < best_seq)
            {
                best_owner_lru = Some((idx, seq));
            }
            if best_global_lru.is_none_or(|(_, best_seq)| seq < best_seq) {
                best_global_lru = Some((idx, seq));
            }
        }

        let target_idx = best_owner_lru
            .or(best_global_lru)
            .or(fallback_lru)
            .map(|(i, _)| i)
            .unwrap_or(0);
        if let Some(entry) = self.slots.get(&target_idx) {
            entry.last_used_seq.store(cur_seq, Ordering::Relaxed);
            if !logical_id.is_empty() {
                self.routes
                    .insert(logical_id.to_string(), (target_idx, entry.id.clone()));
            }
            return entry.id.clone();
        }

        // Rare race if `target_idx` expired between `iter` and `get`: mint fresh.
        self.mint_slot_entry(
            target_idx,
            logical_id,
            owner_session,
            min_ts_ms,
            cur_seq,
            avoid_id,
        )
    }
}

/// Bounded per-account session/thread pool and independent `root_turn_id` pool,
/// both backed by `mini-moka` lazy `time_to_idle` caches (sliding TTL without
/// background timer threads).
pub struct SessionPool {
    sessions: Cache<(String, usize, u64), Arc<SlotPool>>,
    root_turns: Cache<(String, usize, u64), Arc<SlotPool>>,
}

impl Default for SessionPool {
    fn default() -> Self {
        Self::new()
    }
}

fn new_account_pool_cache() -> Cache<(String, usize, u64), Arc<SlotPool>> {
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

impl SessionPool {
    pub fn new() -> Self {
        Self {
            sessions: new_account_pool_cache(),
            root_turns: new_account_pool_cache(),
        }
    }

    #[cfg(test)]
    pub(crate) fn resolve_id(
        &self,
        scope: &str,
        cfg: &SessionPoolConfig,
        logical_id: &str,
        avoid_id: Option<&str>,
    ) -> String {
        if cfg.pool_size == 0 || scope.is_empty() {
            return logical_id.to_string();
        }
        let sp = get_or_create_slot_pool(&self.sessions, scope, cfg.pool_size, cfg.ttl);
        sp.resolve_id(logical_id, avoid_id)
    }

    #[cfg(test)]
    pub(crate) fn resolve_root_turn(
        &self,
        scope: &str,
        cfg: &SessionPoolConfig,
        logical_root: &str,
    ) -> String {
        if cfg.turn_pool_size == 0 || scope.is_empty() {
            return logical_root.to_string();
        }
        let rtp =
            get_or_create_slot_pool(&self.root_turns, scope, cfg.turn_pool_size, cfg.turn_ttl);
        rtp.resolve_id(logical_root, None)
    }

    /// Rewrites outbound `session-id`, `thread-id`, `x-client-request-id`,
    /// `x-codex-window-id`, `x-codex-parent-thread-id`, `x-codex-turn-metadata`,
    /// `client_metadata`, and `prompt_cache_key` into the account's bounded
    /// session slots (default 4 / 240 min) and `root_turn_id` slots (default 5 / 10 min)
    /// while preserving all parent/subagent/prefix invariants.
    ///
    /// Returns `Some(updated_json_bytes)` when the JSON body was modified.
    pub(crate) fn rewrite_outbound_request(
        &self,
        scope: &str,
        cfg: &SessionPoolConfig,
        header_map: &mut HeaderMap,
        plain_json: Option<&[u8]>,
    ) -> Option<Vec<u8>> {
        if (cfg.pool_size == 0 && cfg.turn_pool_size == 0) || scope.is_empty() {
            return None;
        }

        let orig_thread_id = header_str(header_map, "thread-id")?;
        let orig_session_hdr = header_str(header_map, "session-id");
        let orig_parent_hdr = header_str(header_map, "x-codex-parent-thread-id");

        let mut doc_opt: Option<Value> =
            plain_json.and_then(|raw| serde_json::from_slice::<Value>(raw).ok());

        let orig_pck = doc_opt
            .as_ref()
            .and_then(|d| d.get("prompt_cache_key"))
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string);

        let session_pool = (cfg.pool_size > 0)
            .then(|| get_or_create_slot_pool(&self.sessions, scope, cfg.pool_size, cfg.ttl));

        let pooled_parent = match (&session_pool, orig_parent_hdr.as_deref()) {
            (Some(sp), Some(p)) => Some(sp.resolve_with_owner(p, "", 0, None)),
            (None, Some(p)) => Some(p.to_string()),
            _ => None,
        };
        let avoid_for_thread = match (&orig_parent_hdr, &pooled_parent) {
            (Some(raw_p), Some(pooled_p)) if !raw_p.eq_ignore_ascii_case(&orig_thread_id) => {
                Some(pooled_p.as_str())
            }
            _ => None,
        };
        let pooled_thread = match &session_pool {
            Some(sp) => sp.resolve_with_owner(&orig_thread_id, "", 0, avoid_for_thread),
            None => orig_thread_id.clone(),
        };

        let resolve_bare = |raw: &str| -> String {
            if raw.eq_ignore_ascii_case(&orig_thread_id) {
                return pooled_thread.clone();
            }
            if let (Some(raw_p), Some(pooled_p)) = (&orig_parent_hdr, &pooled_parent) {
                if raw.eq_ignore_ascii_case(raw_p) {
                    return pooled_p.clone();
                }
            }
            match &session_pool {
                Some(sp) => sp.resolve_with_owner(raw, "", 0, None),
                None => raw.to_string(),
            }
        };

        let resolve_maybe_prefixed = |raw: &str| -> (String, String) {
            if let Some((pfx, rhs)) = split_prefixed_session_key(raw) {
                let bare = resolve_bare(rhs);
                (format!("{pfx}:{bare}"), bare)
            } else {
                let bare = resolve_bare(raw);
                (bare.clone(), bare)
            }
        };

        let (pooled_hdr_session, pooled_body_session) = match orig_session_hdr.as_deref() {
            Some(s) => resolve_maybe_prefixed(s),
            None => (pooled_thread.clone(), pooled_thread.clone()),
        };
        let pooled_pck = orig_pck.as_deref().map(|p| resolve_maybe_prefixed(p).0);

        // Extract inbound `root_turn_id`, `parent_turn_id`, `turn_id`, `request_kind`,
        // and `context_window_id` from header or body and resolve `effective_root_turn`
        // via the dedicated per-account `root_turns` pool (default 5 slots / 10 min
        // sliding TTL), keeping session ownership affinity and `thread <= root_turn < turn`.
        let hdr_tm_raw = header_str(header_map, "x-codex-turn-metadata");
        let hdr_tm_val = hdr_tm_raw
            .as_deref()
            .and_then(|raw| serde_json::from_str::<Value>(raw).ok());
        let body_cm = doc_opt.as_ref().and_then(|d| d.get("client_metadata"));
        let body_tm_val = body_cm
            .and_then(|cm| cm.get("x-codex-turn-metadata"))
            .and_then(Value::as_str)
            .and_then(|raw| serde_json::from_str::<Value>(raw).ok());
        let pick_meta_str = |key: &str| -> Option<String> {
            let from_val = |v: &Value| {
                v.get(key)
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                    .map(str::to_string)
            };
            hdr_tm_val
                .as_ref()
                .and_then(from_val)
                .or_else(|| body_tm_val.as_ref().and_then(from_val))
                .or_else(|| body_cm.and_then(from_val))
        };
        let orig_root_turn_id = pick_meta_str("root_turn_id");
        let orig_parent_turn_id = pick_meta_str("parent_turn_id");
        let orig_turn_id = pick_meta_str("turn_id");
        let request_kind = pick_meta_str("request_kind");
        let orig_ctx_win = pick_meta_str("context_window_id");

        let is_memory_without_root = request_kind
            .as_deref()
            .is_some_and(|rk| rk.eq_ignore_ascii_case("memory"))
            && orig_root_turn_id.is_none()
            && orig_parent_turn_id.is_none();

        let thread_ts = uuid_v7_ts_ms(&pooled_thread).unwrap_or(0);
        let parent_ts = pooled_parent.as_deref().and_then(uuid_v7_ts_ms);
        let root_session = pooled_parent.as_deref().unwrap_or(&pooled_thread);
        let root_session_ts = uuid_v7_ts_ms(root_session).unwrap_or(0);

        let effective_ctx_win = if cfg.pool_size > 0 && thread_ts > 0 {
            orig_ctx_win
                .as_deref()
                .map(|cw| align_uuid_v7_min_ts(cw, thread_ts))
        } else {
            None
        };

        let (effective_root_turn, effective_parent_turn, effective_turn_id) = if cfg.turn_pool_size
            > 0
            && !is_memory_without_root
        {
            let rt_pool =
                get_or_create_slot_pool(&self.root_turns, scope, cfg.turn_pool_size, cfg.turn_ttl);
            // Prefer `orig_root_turn_id` first so Root -> Child -> Grandchild all converge
            // to the same pooled `root_turn_id` slot without splitting nested subagents.
            let logical_root = orig_root_turn_id
                .as_deref()
                .or(orig_parent_turn_id.as_deref())
                .or(orig_parent_hdr.as_deref())
                .or(orig_turn_id.as_deref())
                .unwrap_or(&orig_thread_id);
            let (owner, floor_ts) = if cfg.pool_size > 0 {
                (root_session, root_session_ts)
            } else {
                ("", 0)
            };
            let root_turn = rt_pool.resolve_with_owner(logical_root, owner, floor_ts, None);
            let root_ts = uuid_v7_ts_ms(&root_turn).unwrap_or(0);
            let turn_min_ts = root_ts.max(thread_ts).saturating_add(1);
            let turn_id = match orig_turn_id.as_deref() {
                Some(t) => {
                    let aligned = align_uuid_v7_min_ts(t, turn_min_ts);
                    if !aligned.eq_ignore_ascii_case(&root_turn) {
                        aligned
                    } else {
                        mint_distinct_uuid_v7(Some(&root_turn), turn_min_ts)
                    }
                }
                None => mint_distinct_uuid_v7(Some(&root_turn), turn_min_ts),
            };
            // Preserve the parent's real outbound `turn_id` correlation (`child.parent_turn_id == parent.turn_id`)
            // instead of overwriting `parent_turn_id` with `root_turn`.
            let parent_turn = orig_parent_turn_id.as_deref().map(|pt| {
                let p_min_ts = root_ts.max(parent_ts.unwrap_or(0)).saturating_add(1);
                align_uuid_v7_min_ts(pt, p_min_ts)
            });
            (Some(root_turn), parent_turn, Some(turn_id))
        } else {
            (None, None, None)
        };

        // Update HTTP headers consistently when the respective pool is active.
        if cfg.pool_size > 0 {
            set_header(header_map, "thread-id", &pooled_thread);
            set_header(header_map, "x-client-request-id", &pooled_thread);
            if orig_session_hdr.is_some() {
                set_header(header_map, "session-id", &pooled_hdr_session);
            }
            if let Some(ref p_id) = pooled_parent {
                set_header(header_map, "x-codex-parent-thread-id", p_id);
            }
        }
        let win_num = header_str(header_map, "x-codex-window-id")
            .and_then(|w| parse_window_suffix(&w).map(str::to_string))
            .unwrap_or_else(|| "0".to_string());
        let pooled_window_id = format!("{pooled_thread}:{win_num}");
        if cfg.pool_size > 0 {
            set_header(header_map, "x-codex-window-id", &pooled_window_id);
        }

        // Update `x-codex-turn-metadata` header.
        let mut forked_cache: Option<(String, String)> = None;
        let mut resolve_forked = |raw_f: &str| -> String {
            if let Some((ref k, ref v)) = forked_cache {
                if k.eq_ignore_ascii_case(raw_f) {
                    return v.clone();
                }
            }
            let mapped = resolve_bare(raw_f);
            forked_cache = Some((raw_f.to_string(), mapped.clone()));
            mapped
        };

        if let Some(raw_tm) = hdr_tm_raw {
            if let Some(rewritten_tm) = patch_turn_metadata_json(
                &raw_tm,
                cfg.pool_size > 0,
                &pooled_body_session,
                &pooled_thread,
                &pooled_window_id,
                pooled_parent.as_deref(),
                effective_ctx_win.as_deref(),
                effective_root_turn.as_deref(),
                effective_parent_turn.as_deref(),
                effective_turn_id.as_deref(),
                &mut resolve_forked,
            ) {
                set_header(header_map, "x-codex-turn-metadata", &rewritten_tm);
            }
        }

        // Update JSON body fields (`prompt_cache_key`, `client_metadata`, nested `x-codex-turn-metadata`).
        let Some(ref mut doc) = doc_opt else {
            return None;
        };
        let Some(obj) = doc.as_object_mut() else {
            return None;
        };
        let mut body_changed = false;

        if cfg.pool_size > 0 {
            if let Some(ref pck) = pooled_pck {
                if obj.get("prompt_cache_key").and_then(Value::as_str) != Some(pck.as_str()) {
                    obj.insert("prompt_cache_key".to_string(), Value::String(pck.clone()));
                    body_changed = true;
                }
            }
        }

        if let Some(cm) = obj
            .get_mut("client_metadata")
            .and_then(Value::as_object_mut)
        {
            if cfg.pool_size > 0 {
                if cm.contains_key("session_id") {
                    cm.insert(
                        "session_id".to_string(),
                        Value::String(pooled_body_session.clone()),
                    );
                    body_changed = true;
                }
                if cm.contains_key("thread_id") {
                    cm.insert(
                        "thread_id".to_string(),
                        Value::String(pooled_thread.clone()),
                    );
                    body_changed = true;
                }
                if cm.contains_key("x-codex-window-id") {
                    cm.insert(
                        "x-codex-window-id".to_string(),
                        Value::String(pooled_window_id.clone()),
                    );
                    body_changed = true;
                }
                if let Some(ref p_id) = pooled_parent {
                    if cm.contains_key("x-codex-parent-thread-id") {
                        cm.insert(
                            "x-codex-parent-thread-id".to_string(),
                            Value::String(p_id.clone()),
                        );
                        body_changed = true;
                    }
                }
            }
            if let Some(ref rt) = effective_root_turn {
                if cm.contains_key("root_turn_id") {
                    cm.insert("root_turn_id".to_string(), Value::String(rt.clone()));
                    body_changed = true;
                }
            }
            if let Some(ref pt) = effective_parent_turn {
                if cm.contains_key("parent_turn_id") {
                    cm.insert("parent_turn_id".to_string(), Value::String(pt.clone()));
                    body_changed = true;
                }
            }
            if let Some(ref ti) = effective_turn_id {
                if cm.contains_key("turn_id") {
                    cm.insert("turn_id".to_string(), Value::String(ti.clone()));
                    body_changed = true;
                }
            }
            if let Some(raw_tm) = cm.get("x-codex-turn-metadata").and_then(Value::as_str) {
                if let Some(rewritten_tm) = patch_turn_metadata_json(
                    raw_tm,
                    cfg.pool_size > 0,
                    &pooled_body_session,
                    &pooled_thread,
                    &pooled_window_id,
                    pooled_parent.as_deref(),
                    effective_ctx_win.as_deref(),
                    effective_root_turn.as_deref(),
                    effective_parent_turn.as_deref(),
                    effective_turn_id.as_deref(),
                    &mut resolve_forked,
                ) {
                    cm.insert(
                        "x-codex-turn-metadata".to_string(),
                        Value::String(rewritten_tm),
                    );
                    body_changed = true;
                }
            }
        }

        if !body_changed {
            return None;
        }
        serde_json::to_vec(doc).ok()
    }
}

#[allow(clippy::too_many_arguments)]
fn patch_turn_metadata_json<F>(
    raw: &str,
    rewrite_session: bool,
    pooled_session: &str,
    pooled_thread: &str,
    pooled_window_id: &str,
    pooled_parent: Option<&str>,
    effective_ctx_win: Option<&str>,
    effective_root_turn: Option<&str>,
    effective_parent_turn: Option<&str>,
    effective_turn_id: Option<&str>,
    resolve_forked: &mut F,
) -> Option<String>
where
    F: FnMut(&str) -> String,
{
    let mut val: Value = serde_json::from_str(raw).ok()?;
    let obj = val.as_object_mut()?;
    if rewrite_session {
        if obj.contains_key("session_id") {
            obj.insert(
                "session_id".to_string(),
                Value::String(pooled_session.to_string()),
            );
        }
        if obj.contains_key("thread_id") {
            obj.insert(
                "thread_id".to_string(),
                Value::String(pooled_thread.to_string()),
            );
        }
        if obj.contains_key("window_id") {
            obj.insert(
                "window_id".to_string(),
                Value::String(pooled_window_id.to_string()),
            );
        }
        if let Some(cw) = effective_ctx_win {
            if obj.contains_key("context_window_id") {
                obj.insert(
                    "context_window_id".to_string(),
                    Value::String(cw.to_string()),
                );
            }
        }
        if let Some(p_id) = pooled_parent {
            if obj.contains_key("parent_thread_id") {
                obj.insert(
                    "parent_thread_id".to_string(),
                    Value::String(p_id.to_string()),
                );
            }
        }
        if let Some(f) = obj
            .get("forked_from_thread_id")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
        {
            obj.insert(
                "forked_from_thread_id".to_string(),
                Value::String(resolve_forked(&f)),
            );
        }
    }
    if let Some(rt) = effective_root_turn {
        if obj.contains_key("root_turn_id") {
            obj.insert("root_turn_id".to_string(), Value::String(rt.to_string()));
        }
    }
    if let Some(pt) = effective_parent_turn {
        if obj.contains_key("parent_turn_id") {
            obj.insert("parent_turn_id".to_string(), Value::String(pt.to_string()));
        }
    }
    if let Some(ti) = effective_turn_id {
        if obj.contains_key("turn_id") {
            obj.insert("turn_id".to_string(), Value::String(ti.to_string()));
        }
    }
    let json_str = serde_json::to_string(&val).ok()?;
    Some(to_ascii_json_string(&json_str))
}

fn to_ascii_json_string(raw: &str) -> String {
    if raw.is_ascii() {
        return raw.to_string();
    }
    let mut out = String::with_capacity(raw.len() + 16);
    for ch in raw.chars() {
        if (ch as u32) < 0x80 {
            out.push(ch);
        } else if (ch as u32) <= 0xFFFF {
            use std::fmt::Write;
            let _ = write!(out, "\\u{:04x}", ch as u32);
        } else {
            let mut buf = [0u16; 2];
            for unit in ch.encode_utf16(&mut buf) {
                use std::fmt::Write;
                let _ = write!(out, "\\u{:04x}", unit);
            }
        }
    }
    out
}

fn split_prefixed_session_key(raw: &str) -> Option<(&str, &str)> {
    let s = raw.trim();
    let idx = s.find(':')?;
    if idx == 0 || idx >= s.len() - 1 {
        return None;
    }
    let (prefix, rhs) = (&s[..idx], s[idx + 1..].trim());
    if rhs.is_empty() || rhs.parse::<u64>().is_ok() {
        return None;
    }
    let mut bytes = prefix.bytes();
    let first = bytes.next()?;
    if !first.is_ascii_lowercase() {
        return None;
    }
    if !bytes.all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_' || b == b'-') {
        return None;
    }
    Some((prefix, rhs))
}

fn parse_window_suffix(window_id: &str) -> Option<&str> {
    let (_, suffix) = window_id.trim().rsplit_once(':')?;
    let trimmed = suffix.trim();
    if trimmed.is_empty() || trimmed.parse::<u64>().is_err() {
        return None;
    }
    Some(trimmed)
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
pub(crate) fn unique_count(ids: &[String]) -> usize {
    let set: HashSet<&str> = ids.iter().map(String::as_str).collect();
    set.len()
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::thread;

    #[test]
    fn bounds_sessions_per_account_extends_ttl_on_hit_and_mints_new_after_idle_expiry() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig {
            pool_size: 4,
            ttl: Duration::from_millis(120),
            turn_pool_size: 5,
            turn_ttl: Duration::from_millis(120),
        };

        // 1. First 4 distinct conversations get 4 distinct slots.
        let mut first_four = Vec::new();
        for i in 0..4 {
            first_four.push(pool.resolve_id("account:1", &cfg, &format!("conv-{i}"), None));
        }
        assert_eq!(unique_count(&first_four), 4);
        for id in &first_four {
            assert_eq!(id.len(), 36);
            assert_eq!(&id[14..15], "7");
        }

        // 2. Conversations 5..24 MUST converge into the exact 4 active slots (no 5th ID!).
        let mut overflow = Vec::new();
        for i in 4..24 {
            overflow.push(pool.resolve_id("account:1", &cfg, &format!("conv-{i}"), None));
        }
        for id in &overflow {
            assert!(
                first_four.contains(id),
                "overflow conv created unexpected 5th session id {id}"
            );
        }

        // 3. Account 2 is completely isolated from Account 1.
        let acc2_id = pool.resolve_id("account:2", &cfg, "conv-0", None);
        assert!(!first_four.contains(&acc2_id));

        // 4. Sliding TTL extension: repeatedly hitting slot for `conv-0` keeps it alive past 120ms,
        //    while untouched slots expire lazily and mint brand-new UUIDv7s when new conversations arrive!
        let pinned_id = first_four[0].clone();
        for _ in 0..4 {
            thread::sleep(Duration::from_millis(50));
            assert_eq!(
                pool.resolve_id("account:1", &cfg, "conv-0", None),
                pinned_id
            );
        }
        // Now >200ms elapsed since slots 1..3 were last used (`ttl = 120ms`): they lazily expired,
        // so fresh conversations mint brand-new IDs into those freed slots while `pinned_id` stays alive!
        let fresh_after_expiry = pool.resolve_id("account:1", &cfg, "brand-new-after-idle", None);
        assert!(!first_four.contains(&fresh_after_expiry));
        assert_eq!(
            pool.resolve_id("account:1", &cfg, "conv-0", None),
            pinned_id
        );
    }

    #[test]
    fn avoids_parent_collision_for_subagent_and_rewrites_headers_and_body_consistently() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig {
            pool_size: 4,
            ttl: Duration::from_secs(600),
            turn_pool_size: 5,
            turn_ttl: Duration::from_secs(600),
        };

        let mut hdrs = HeaderMap::new();
        hdrs.insert("session-id", HeaderValue::from_static("raw-root-1"));
        hdrs.insert("thread-id", HeaderValue::from_static("raw-child-1"));
        hdrs.insert(
            "x-client-request-id",
            HeaderValue::from_static("raw-child-1"),
        );
        hdrs.insert(
            "x-codex-window-id",
            HeaderValue::from_static("raw-child-1:2"),
        );
        hdrs.insert(
            "x-codex-parent-thread-id",
            HeaderValue::from_static("raw-root-1"),
        );
        hdrs.insert(
            "x-codex-turn-metadata",
            HeaderValue::from_static(
                r#"{"session_id":"raw-root-1","thread_id":"raw-child-1","parent_thread_id":"raw-root-1","parent_turn_id":"raw-parent-turn","root_turn_id":"raw-parent-turn","turn_id":"raw-child-turn","window_id":"raw-child-1:2"}"#,
            ),
        );

        let body = serde_json::json!({
            "model": "gpt-6-sol",
            "prompt_cache_key": "raw-root-1",
            "client_metadata": {
                "session_id": "raw-root-1",
                "thread_id": "raw-child-1",
                "root_turn_id": "raw-parent-turn",
                "parent_turn_id": "raw-parent-turn",
                "turn_id": "raw-child-turn",
                "x-codex-window-id": "raw-child-1:2",
                "x-codex-parent-thread-id": "raw-root-1",
                "x-codex-turn-metadata": r#"{"session_id":"raw-root-1","thread_id":"raw-child-1","parent_thread_id":"raw-root-1","parent_turn_id":"raw-parent-turn","root_turn_id":"raw-parent-turn","turn_id":"raw-child-turn","window_id":"raw-child-1:2"}"#
            }
        });
        let raw_body = serde_json::to_vec(&body).unwrap();
        let updated = pool
            .rewrite_outbound_request("account:10", &cfg, &mut hdrs, Some(&raw_body))
            .expect("expected pooled body rewrite");
        let parsed: Value = serde_json::from_slice(&updated).unwrap();

        let out_sess = hdrs.get("session-id").unwrap().to_str().unwrap();
        let out_thr = hdrs.get("thread-id").unwrap().to_str().unwrap();
        let out_parent = hdrs
            .get("x-codex-parent-thread-id")
            .unwrap()
            .to_str()
            .unwrap();
        assert_eq!(out_sess, out_parent);
        assert_ne!(out_thr, out_parent);
        assert_eq!(
            hdrs.get("x-client-request-id").unwrap().to_str().unwrap(),
            out_thr
        );
        assert_eq!(
            hdrs.get("x-codex-window-id").unwrap().to_str().unwrap(),
            format!("{out_thr}:2")
        );
        let hdr_tm: Value =
            serde_json::from_str(hdrs.get("x-codex-turn-metadata").unwrap().to_str().unwrap())
                .unwrap();
        assert_ne!(hdr_tm["root_turn_id"], hdr_tm["turn_id"]);
        // Child preserves parent's turn_id (does not overwrite `parent_turn_id` with pooled root).
        assert_eq!(hdr_tm["parent_turn_id"], "raw-parent-turn");
        assert_eq!(parsed["prompt_cache_key"], out_sess);
        assert_eq!(parsed["client_metadata"]["session_id"], out_sess);
        assert_eq!(parsed["client_metadata"]["thread_id"], out_thr);
        assert_eq!(
            parsed["client_metadata"]["root_turn_id"],
            hdr_tm["root_turn_id"]
        );
        assert_eq!(
            parsed["client_metadata"]["parent_turn_id"],
            "raw-parent-turn"
        );
        assert_eq!(parsed["client_metadata"]["turn_id"], hdr_tm["turn_id"]);
        assert_eq!(
            parsed["client_metadata"]["x-codex-window-id"],
            format!("{out_thr}:2")
        );
        let body_tm: Value = serde_json::from_str(
            parsed["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(body_tm["root_turn_id"], hdr_tm["root_turn_id"]);
        assert_eq!(body_tm["turn_id"], hdr_tm["turn_id"]);
    }

    #[test]
    fn bounds_root_turns_to_five_with_independent_ttl_and_ensures_turn_id_differs() {
        let pool = SessionPool::new();
        // Default config has 4 sessions / 240 min and 5 root turns / 10 min.
        let def = SessionPoolConfig::default();
        assert_eq!(def.pool_size, 4);
        assert_eq!(def.ttl, Duration::from_secs(240 * 60));
        assert_eq!(def.turn_pool_size, 5);
        assert_eq!(def.turn_ttl, Duration::from_secs(10 * 60));

        // Verify `take_from_headers` parses and unconditionally strips all 4 internal headers.
        let mut hdrs = HeaderMap::new();
        hdrs.insert(POOL_SIZE_HEADER, HeaderValue::from_static("4"));
        hdrs.insert(POOL_TTL_MINUTES_HEADER, HeaderValue::from_static("240"));
        hdrs.insert(TURN_POOL_SIZE_HEADER, HeaderValue::from_static("5"));
        hdrs.insert(TURN_POOL_TTL_MINUTES_HEADER, HeaderValue::from_static("10"));
        let parsed_cfg = SessionPoolConfig::take_from_headers(&mut hdrs);
        assert_eq!(parsed_cfg, def);
        assert!(
            hdrs.is_empty(),
            "all internal pool headers must be stripped"
        );

        // Even with session pool disabled (`pool_size = 0`), 10 conversations converge into
        // 5 pooled `root_turn_id` slots while keeping original `thread-id`/`session-id` untouched.
        let cfg = SessionPoolConfig {
            pool_size: 0,
            ttl: Duration::from_secs(240 * 60),
            turn_pool_size: 5,
            turn_ttl: Duration::from_millis(120),
        };

        let mut seen_roots = HashSet::new();
        for i in 0..10 {
            let turn = format!("same-root-and-turn-{i}");
            let mut req_hdrs = HeaderMap::new();
            req_hdrs.insert(
                "thread-id",
                HeaderValue::from_str(&format!("conv-{i}")).unwrap(),
            );
            req_hdrs.insert(
                "session-id",
                HeaderValue::from_str(&format!("conv-{i}")).unwrap(),
            );
            req_hdrs.insert(
                "x-codex-turn-metadata",
                HeaderValue::from_str(&format!(
                    r#"{{"session_id":"conv-{i}","thread_id":"conv-{i}","root_turn_id":"{turn}","turn_id":"{turn}"}}"#
                ))
                .unwrap(),
            );
            let body = serde_json::json!({
                "model": "gpt-6-astra",
                "prompt_cache_key": format!("conv-{i}"),
                "client_metadata": {
                    "session_id": format!("conv-{i}"),
                    "thread_id": format!("conv-{i}"),
                    "root_turn_id": turn,
                    "turn_id": turn,
                }
            });
            let raw = serde_json::to_vec(&body).unwrap();
            let updated = pool
                .rewrite_outbound_request("account:49", &cfg, &mut req_hdrs, Some(&raw))
                .unwrap();
            let parsed: Value = serde_json::from_slice(&updated).unwrap();
            assert_eq!(
                req_hdrs.get("thread-id").unwrap().to_str().unwrap(),
                format!("conv-{i}")
            );
            assert_eq!(parsed["prompt_cache_key"], format!("conv-{i}"));

            let tm: Value = serde_json::from_str(
                req_hdrs
                    .get("x-codex-turn-metadata")
                    .unwrap()
                    .to_str()
                    .unwrap(),
            )
            .unwrap();
            let rt = tm["root_turn_id"].as_str().unwrap().to_string();
            let ti = tm["turn_id"].as_str().unwrap().to_string();
            assert_ne!(rt, ti, "turn_id must differ from root_turn_id");
            assert_eq!(&rt[14..15], "7");
            assert_eq!(parsed["client_metadata"]["root_turn_id"], rt);
            assert_eq!(parsed["client_metadata"]["turn_id"], ti);
            seen_roots.insert(rt);
        }
        assert_eq!(
            seen_roots.len(),
            5,
            "10 conversations must share 5 pooled root_turn_ids: {seen_roots:?}"
        );

        // Sliding TTL for root turns: repeatedly touching slot 0 keeps it alive past 120ms,
        // while untouched slots lazily expire and mint a fresh UUIDv7 root_turn_id!
        let pinned_root = pool.resolve_root_turn("account:50", &cfg, "rt-0");
        let mut first_five = vec![pinned_root.clone()];
        for i in 1..5 {
            first_five.push(pool.resolve_root_turn("account:50", &cfg, &format!("rt-{i}")));
        }
        assert_eq!(unique_count(&first_five), 5);
        for _ in 0..4 {
            thread::sleep(Duration::from_millis(50));
            assert_eq!(
                pool.resolve_root_turn("account:50", &cfg, "rt-0"),
                pinned_root
            );
        }
        let fresh_root = pool.resolve_root_turn("account:50", &cfg, "rt-brand-new");
        assert!(!first_five.contains(&fresh_root));
        assert_eq!(
            pool.resolve_root_turn("account:50", &cfg, "rt-0"),
            pinned_root
        );
    }

    #[test]
    fn nested_subagents_share_root_turn_preserve_parent_turn_and_skip_memory_requests() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig {
            pool_size: 4,
            ttl: Duration::from_secs(600),
            turn_pool_size: 5,
            turn_ttl: Duration::from_secs(600),
        };
        // Synthetic early-2026 UUIDv7 IDs like Go's deterministic stateless fallback.
        let old_root_thr = "019b0000-0000-7000-8000-000000000001";
        let old_root_turn = "019b0000-0001-7000-8000-000000000002";
        let old_child_thr = "019b0000-0002-7000-8000-000000000003";
        let old_child_turn = "019b0000-0003-7000-8000-000000000004";
        let old_gc_thr = "019b0000-0004-7000-8000-000000000005";
        let old_gc_turn = "019b0000-0005-7000-8000-000000000006";
        let old_ctx_win = "019b0000-0000-7000-8000-000000000099";

        let send = |thr: &str,
                    sess: &str,
                    parent_thr: Option<&str>,
                    parent_turn: Option<&str>,
                    root_turn: &str,
                    turn: &str| {
            let mut h = HeaderMap::new();
            h.insert("thread-id", HeaderValue::from_str(thr).unwrap());
            h.insert("session-id", HeaderValue::from_str(sess).unwrap());
            if let Some(pt) = parent_thr {
                h.insert(
                    "x-codex-parent-thread-id",
                    HeaderValue::from_str(pt).unwrap(),
                );
            }
            let mut tm = serde_json::json!({
                "session_id": sess,
                "thread_id": thr,
                "context_window_id": old_ctx_win,
                "root_turn_id": root_turn,
                "turn_id": turn,
                "request_kind": "turn"
            });
            if let Some(pt) = parent_thr {
                tm["parent_thread_id"] = Value::String(pt.to_string());
            }
            if let Some(pturn) = parent_turn {
                tm["parent_turn_id"] = Value::String(pturn.to_string());
            }
            let tm_str = tm.to_string();
            h.insert(
                "x-codex-turn-metadata",
                HeaderValue::from_str(&tm_str).unwrap(),
            );
            let mut cm = serde_json::json!({
                "session_id": sess,
                "thread_id": thr,
                "root_turn_id": root_turn,
                "turn_id": turn,
                "x-codex-turn-metadata": tm_str
            });
            if let Some(pturn) = parent_turn {
                cm["parent_turn_id"] = Value::String(pturn.to_string());
            }
            let body = serde_json::json!({
                "model": "gpt-6-astra",
                "prompt_cache_key": sess,
                "client_metadata": cm
            });
            let raw = serde_json::to_vec(&body).unwrap();
            let out = pool
                .rewrite_outbound_request("account:99", &cfg, &mut h, Some(&raw))
                .unwrap();
            let parsed: Value = serde_json::from_slice(&out).unwrap();
            let out_tm: Value =
                serde_json::from_str(h.get("x-codex-turn-metadata").unwrap().to_str().unwrap())
                    .unwrap();
            (h, parsed, out_tm)
        };

        // 1. Root turn -> Child subagent -> Grandchild subagent.
        let (rh, rp, rtm) = send(
            old_root_thr,
            old_root_thr,
            None,
            None,
            old_root_turn,
            old_root_turn,
        );
        let (ch, cp, ctm) = send(
            old_child_thr,
            old_root_thr,
            Some(old_root_thr),
            Some(old_root_turn),
            old_root_turn,
            old_child_turn,
        );
        let (gh, gp, gtm) = send(
            old_gc_thr,
            old_root_thr,
            Some(old_child_thr),
            Some(old_child_turn),
            old_root_turn,
            old_gc_turn,
        );

        let root_thr = rh.get("thread-id").unwrap().to_str().unwrap().to_string();
        let child_thr = ch.get("thread-id").unwrap().to_str().unwrap().to_string();
        let gc_thr = gh.get("thread-id").unwrap().to_str().unwrap().to_string();
        assert_ne!(root_thr, child_thr);
        assert_ne!(child_thr, gc_thr);

        let r_root = rtm["root_turn_id"].as_str().unwrap();
        let r_turn = rtm["turn_id"].as_str().unwrap();
        assert_ne!(r_root, r_turn);
        assert_eq!(ctm["root_turn_id"], r_root);
        assert_eq!(
            gtm["root_turn_id"], r_root,
            "grandchild must keep root's root_turn_id"
        );
        assert_eq!(
            ctm["parent_turn_id"], r_turn,
            "child parent_turn_id must match parent turn_id"
        );
        assert_eq!(cp["client_metadata"]["parent_turn_id"], r_turn);
        assert_eq!(
            gtm["parent_turn_id"], ctm["turn_id"],
            "grandchild parent_turn_id must match child turn_id"
        );
        assert_eq!(gp["client_metadata"]["parent_turn_id"], ctm["turn_id"]);
        assert_eq!(rp["client_metadata"]["root_turn_id"], r_root);

        // Monotonic UUIDv7 timestamps: thread_ts <= context_window_ts, root_ts < turn_ts.
        assert!(
            uuid_v7_ts_ms(&root_thr).unwrap()
                <= uuid_v7_ts_ms(rtm["context_window_id"].as_str().unwrap()).unwrap()
        );
        assert!(uuid_v7_ts_ms(r_root).unwrap() < uuid_v7_ts_ms(r_turn).unwrap());

        // 2. Memory consolidation (`request_kind: "memory"` without `root_turn_id`) must NOT get `root_turn_id` inserted.
        let mut mem_h = HeaderMap::new();
        mem_h.insert("thread-id", HeaderValue::from_static("mem-thr-1"));
        mem_h.insert(
            "session-id",
            HeaderValue::from_static("memory_consolidation:mem-thr-1"),
        );
        mem_h.insert(
            "x-codex-turn-metadata",
            HeaderValue::from_static(r#"{"session_id":"mem-thr-1","thread_id":"mem-thr-1","turn_id":"019c0000-0000-7000-8000-000000000010","request_kind":"memory"}"#),
        );
        let mem_body = serde_json::json!({
            "model": "gpt-6-astra",
            "client_metadata": {
                "session_id": "mem-thr-1",
                "thread_id": "mem-thr-1",
                "turn_id": "019c0000-0000-7000-8000-000000000010",
                "x-codex-turn-metadata": r#"{"session_id":"mem-thr-1","thread_id":"mem-thr-1","turn_id":"019c0000-0000-7000-8000-000000000010","request_kind":"memory"}"#
            }
        });
        let mem_out = pool
            .rewrite_outbound_request(
                "account:99",
                &cfg,
                &mut mem_h,
                Some(&serde_json::to_vec(&mem_body).unwrap()),
            )
            .unwrap();
        let mem_parsed: Value = serde_json::from_slice(&mem_out).unwrap();
        let mem_hdr_tm: Value = serde_json::from_str(
            mem_h
                .get("x-codex-turn-metadata")
                .unwrap()
                .to_str()
                .unwrap(),
        )
        .unwrap();
        assert!(mem_hdr_tm.get("root_turn_id").is_none());
        assert!(mem_parsed["client_metadata"].get("root_turn_id").is_none());
    }

    #[test]
    fn root_turn_overflow_prefers_same_session_slot_without_cross_session_drift() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig::default();
        let mut pairs: Vec<(String, String)> = Vec::new();
        for i in 0..10 {
            let old_id = format!("019b0000-{i:04x}-7000-8000-000000000001");
            let old_turn = format!("019b0000-{i:04x}-7000-8000-000000000002");
            let mut h = HeaderMap::new();
            h.insert("thread-id", HeaderValue::from_str(&old_id).unwrap());
            h.insert("session-id", HeaderValue::from_str(&old_id).unwrap());
            let tm_raw = format!(
                r#"{{"session_id":"{old_id}","thread_id":"{old_id}","root_turn_id":"{old_turn}","turn_id":"{old_turn}","request_kind":"turn"}}"#
            );
            h.insert(
                "x-codex-turn-metadata",
                HeaderValue::from_str(&tm_raw).unwrap(),
            );
            let body = serde_json::json!({
                "model": "gpt-6-astra",
                "prompt_cache_key": old_id,
                "client_metadata": {
                    "session_id": old_id,
                    "thread_id": old_id,
                    "root_turn_id": old_turn,
                    "turn_id": old_turn,
                    "x-codex-turn-metadata": tm_raw
                }
            });
            let out = pool
                .rewrite_outbound_request(
                    "account:49",
                    &cfg,
                    &mut h,
                    Some(&serde_json::to_vec(&body).unwrap()),
                )
                .unwrap();
            let _ = out;
            let thr = h.get("thread-id").unwrap().to_str().unwrap().to_string();
            let tm: Value =
                serde_json::from_str(h.get("x-codex-turn-metadata").unwrap().to_str().unwrap())
                    .unwrap();
            let rt = tm["root_turn_id"].as_str().unwrap().to_string();
            let ti = tm["turn_id"].as_str().unwrap().to_string();
            assert!(uuid_v7_ts_ms(&thr).unwrap() <= uuid_v7_ts_ms(&rt).unwrap());
            assert!(uuid_v7_ts_ms(&rt).unwrap() < uuid_v7_ts_ms(&ti).unwrap());
            pairs.push((thr, rt));
        }
        // For sessions #5..#9 reusing session slots 1..3 & 0, their `root_turn_id` must already belong
        // to that exact same `thread-id` (`pairs[1]`, `pairs[2]`, `pairs[3]`, `pairs[0]`) without hopping!
        assert_eq!(pairs[5], pairs[1]);
        assert_eq!(pairs[6], pairs[2]);
        assert_eq!(pairs[7], pairs[3]);
        assert_eq!(pairs[8].0, pairs[0].0);
        assert!(pairs[8].1 == pairs[0].1 || pairs[8].1 == pairs[4].1);
        assert_eq!(pairs[9], pairs[1]);
    }
}
