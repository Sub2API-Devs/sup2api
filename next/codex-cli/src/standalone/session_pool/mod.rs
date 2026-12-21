//! Bounded per-account session/thread pool (default 4 / 240 min) and
//! fixed-window `root_turn_id` quota pool (default 5 / 10 min) for standalone CLI.

mod item_rewriter;
mod rewriter;
mod session_slots;
mod subagent_turns;
mod turn_slots;
mod uuid_v7;

#[cfg(test)]
mod tests;

#[cfg(test)]
use std::collections::HashSet;
use std::sync::Arc;
use std::time::Duration;

use mini_moka::sync::Cache;

use session_slots::SessionSlotPool;
use turn_slots::RootTurnPool;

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
pub(super) const MAX_ROUTES_PER_ACCOUNT: usize = 512;
pub(super) const MAX_POOLED_ITEM_OFFSET_MS: u64 = 1_000;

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

/// Bounded per-account session/thread pool (default 4 / 240 min) and
/// fixed-window `root_turn_id` quota pool (default 5 / 10 min).
pub struct SessionPool {
    sessions: Cache<(String, usize, u64), Arc<SessionSlotPool>>,
    root_turns: Cache<(String, usize, u64), Arc<RootTurnPool>>,
}

impl Default for SessionPool {
    fn default() -> Self {
        Self::new()
    }
}

fn new_account_cache<T: Send + Sync + 'static>() -> Cache<(String, usize, u64), Arc<T>> {
    Cache::builder()
        .max_capacity(MAX_ACCOUNT_POOLS)
        .time_to_idle(Duration::from_secs(24 * 60 * 60))
        .build()
}

fn get_or_create_session_pool(
    cache: &Cache<(String, usize, u64), Arc<SessionSlotPool>>,
    scope: &str,
    pool_size: usize,
    ttl: Duration,
) -> Arc<SessionSlotPool> {
    let ttl_secs = ttl.as_secs().max(1);
    let key = (scope.to_string(), pool_size, ttl_secs);
    if let Some(pool) = cache.get(&key) {
        return pool;
    }
    let pool = Arc::new(SessionSlotPool::new(pool_size, ttl));
    cache.insert(key, pool.clone());
    pool
}

fn get_or_create_root_turn_pool(
    cache: &Cache<(String, usize, u64), Arc<RootTurnPool>>,
    scope: &str,
    pool_size: usize,
    ttl: Duration,
) -> Arc<RootTurnPool> {
    let ttl_secs = ttl.as_secs().max(1);
    let key = (scope.to_string(), pool_size, ttl_secs);
    if let Some(pool) = cache.get(&key) {
        return pool;
    }
    let pool = Arc::new(RootTurnPool::new(pool_size, ttl));
    cache.insert(key, pool.clone());
    pool
}

impl SessionPool {
    pub fn new() -> Self {
        Self {
            sessions: new_account_cache(),
            root_turns: new_account_cache(),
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
        let sp = get_or_create_session_pool(&self.sessions, scope, cfg.pool_size, cfg.ttl);
        sp.resolve(logical_id, avoid_id)
    }
}

#[cfg(test)]
pub(crate) fn unique_count(ids: &[String]) -> usize {
    let set: HashSet<&str> = ids.iter().map(String::as_str).collect();
    set.len()
}
