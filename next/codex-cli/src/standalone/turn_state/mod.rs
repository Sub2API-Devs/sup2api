//! Per-account, per-thread sticky `x-codex-turn-state` store for standalone CLI.

#[cfg(test)]
mod tests;

use std::collections::HashMap;
use std::sync::RwLock;
use std::time::{Duration, Instant};

use http::{HeaderMap, HeaderValue};

pub(crate) use crate::turn_anchor::{is_codex_responses_endpoint, scan_responses_turn, TurnScan};
pub use crate::turn_anchor::{THREAD_ID_HEADER, X_CODEX_TURN_STATE_HEADER};

const TURN_STATE_TTL: Duration = Duration::from_secs(30 * 60);
const MAX_TURN_STATE_ENTRIES: usize = 4096;

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct TurnStateKey {
    scope: String,
    thread_id: String,
}

#[derive(Clone, Debug)]
struct TurnStateEntry {
    user_anchor: String,
    token: HeaderValue,
    updated_at: Instant,
}

/// Per-account, per-thread sticky turn-state store matching `ModelClientSession`
/// in `codex-rs/core/src/client.rs`: replays `x-codex-turn-state` strictly across
/// tool-output continuations of the same user turn on the same account scope, and
/// discards it as soon as a new user turn begins.
pub struct TurnStateStore {
    entries: RwLock<HashMap<TurnStateKey, TurnStateEntry>>,
}

impl Default for TurnStateStore {
    fn default() -> Self {
        Self::new()
    }
}

impl TurnStateStore {
    pub fn new() -> Self {
        Self {
            entries: RwLock::new(HashMap::new()),
        }
    }

    pub(crate) fn resolve_for_request(
        &self,
        scope: &str,
        thread_id: &str,
        scan: &TurnScan,
    ) -> Option<HeaderValue> {
        let thread_id = thread_id.trim();
        if scope.is_empty() || thread_id.is_empty() {
            return None;
        }
        let key = TurnStateKey {
            scope: scope.to_string(),
            thread_id: thread_id.to_string(),
        };
        let now = Instant::now();

        if !scan.is_tool_continuation {
            if let Ok(mut guard) = self.entries.write() {
                if guard.get(&key).is_some_and(|e| {
                    e.user_anchor != scan.user_anchor
                        || now.duration_since(e.updated_at) >= TURN_STATE_TTL
                }) {
                    guard.remove(&key);
                }
            }
            return None;
        }

        let guard = self.entries.read().ok()?;
        let entry = guard.get(&key)?;
        if now.duration_since(entry.updated_at) >= TURN_STATE_TTL {
            return None;
        }
        if entry.user_anchor != scan.user_anchor {
            return None;
        }
        Some(entry.token.clone())
    }

    pub fn evict(&self, scope: &str, thread_id: &str) {
        let thread_id = thread_id.trim();
        if scope.is_empty() || thread_id.is_empty() {
            return;
        }
        if let Ok(mut guard) = self.entries.write() {
            guard.remove(&TurnStateKey {
                scope: scope.to_string(),
                thread_id: thread_id.to_string(),
            });
        }
    }

    pub(crate) fn record_from_response(
        &self,
        scope: &str,
        thread_id: &str,
        scan: &TurnScan,
        status: u16,
        resp_headers: &HeaderMap,
    ) {
        let thread_id = thread_id.trim();
        if scope.is_empty() || thread_id.is_empty() {
            return;
        }
        let key = TurnStateKey {
            scope: scope.to_string(),
            thread_id: thread_id.to_string(),
        };

        if !(200..300).contains(&status) {
            if let Ok(mut guard) = self.entries.write() {
                guard.remove(&key);
            }
            return;
        }

        let now = Instant::now();
        let Some(raw_val) = resp_headers
            .get(X_CODEX_TURN_STATE_HEADER)
            .and_then(|v| v.to_str().ok())
            .map(str::trim)
            .filter(|s| !s.is_empty())
        else {
            if let Ok(mut guard) = self.entries.write() {
                if let Some(existing) = guard.get_mut(&key) {
                    if existing.user_anchor == scan.user_anchor {
                        existing.updated_at = now;
                    }
                }
            }
            return;
        };
        let Ok(token) = HeaderValue::from_str(raw_val) else {
            return;
        };

        let Ok(mut guard) = self.entries.write() else {
            return;
        };
        if !guard.contains_key(&key) && guard.len() >= MAX_TURN_STATE_ENTRIES {
            guard.retain(|_, v| now.duration_since(v.updated_at) < TURN_STATE_TTL);
            if guard.len() >= MAX_TURN_STATE_ENTRIES {
                if let Some(oldest_key) = guard
                    .iter()
                    .min_by_key(|(_, v)| v.updated_at)
                    .map(|(k, _)| k.clone())
                {
                    guard.remove(&oldest_key);
                }
            }
        }
        guard.insert(
            key,
            TurnStateEntry {
                user_anchor: scan.user_anchor.clone(),
                token,
                updated_at: now,
            },
        );
    }
}
