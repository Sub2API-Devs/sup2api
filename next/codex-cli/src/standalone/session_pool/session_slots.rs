//! Bounded per-account `session/thread` slot pool (`SessionSlotPool`).

use std::collections::HashMap;
use std::sync::Mutex;
use std::time::{Duration, Instant};

use super::uuid_v7::{mint_distinct_uuid_v7, uuid_v7_ts_ms};
use super::MAX_ROUTES_PER_ACCOUNT;

struct SessionSlot {
    id: String,
    bound_logical: String,
    idle_deadline: Instant,
    hard_deadline: Instant,
    last_used_seq: u64,
}

#[derive(Clone)]
struct SessionRoute {
    slot_idx: usize,
    id: String,
    seen_at: Instant,
}

struct SessionSlotState {
    seq: u64,
    last_ts_ms: u64,
    slots: Vec<Option<SessionSlot>>,
    routes: HashMap<String, SessionRoute>,
}

/// Bounded per-account `session/thread` slot pool (default 4 slots / 240 min).
pub(super) struct SessionSlotPool {
    pool_size: usize,
    ttl: Duration,
    state: Mutex<SessionSlotState>,
}

impl SessionSlotPool {
    pub(super) fn new(pool_size: usize, ttl: Duration) -> Self {
        let mut slots = Vec::with_capacity(pool_size);
        slots.resize_with(pool_size, || None);
        Self {
            pool_size,
            ttl,
            state: Mutex::new(SessionSlotState {
                seq: 0,
                last_ts_ms: 0,
                slots,
                routes: HashMap::new(),
            }),
        }
    }

    fn try_reuse_session_route(
        &self,
        st: &mut SessionSlotState,
        logical_id: &str,
        avoid_id: Option<&str>,
        cur_seq: u64,
        now: Instant,
    ) -> Option<String> {
        if logical_id.is_empty() {
            return None;
        }
        let route = st.routes.get(logical_id).cloned()?;
        if let Some(Some(slot)) = st.slots.get_mut(route.slot_idx) {
            if slot.id == route.id && avoid_id != Some(slot.id.as_str()) {
                slot.last_used_seq = cur_seq;
                if !slot.bound_logical.is_empty() && slot.bound_logical == logical_id {
                    slot.idle_deadline = (now + self.ttl).min(slot.hard_deadline);
                }
                let out = slot.id.clone();
                if let Some(r) = st.routes.get_mut(logical_id) {
                    r.seen_at = now;
                }
                return Some(out);
            }
        }
        st.routes.remove(logical_id);
        None
    }

    fn prune_session_routes_if_full(st: &mut SessionSlotState) {
        if st.routes.len() < MAX_ROUTES_PER_ACCOUNT {
            return;
        }
        let slots_snapshot: Vec<Option<String>> = st
            .slots
            .iter()
            .map(|s| s.as_ref().map(|x| x.id.clone()))
            .collect();
        st.routes.retain(|_, r| {
            slots_snapshot
                .get(r.slot_idx)
                .and_then(Option::as_ref)
                .is_some_and(|live_id| live_id == &r.id)
        });
        if st.routes.len() < MAX_ROUTES_PER_ACCOUNT {
            return;
        }
        if let Some(oldest_key) = st
            .routes
            .iter()
            .min_by_key(|(_, r)| r.seen_at)
            .map(|(k, _)| k.clone())
        {
            st.routes.remove(&oldest_key);
        }
    }

    fn pick_lru_session_slot(
        &self,
        slots: &[Option<SessionSlot>],
        avoid_id: Option<&str>,
    ) -> usize {
        let mut best_lru: Option<(usize, u64)> = None;
        let mut fallback_lru: Option<(usize, u64)> = None;
        for (idx, slot_opt) in slots.iter().enumerate() {
            let Some(slot) = slot_opt else {
                continue;
            };
            if fallback_lru.is_none_or(|(_, best_seq)| slot.last_used_seq < best_seq) {
                fallback_lru = Some((idx, slot.last_used_seq));
            }
            if avoid_id == Some(slot.id.as_str()) && self.pool_size > 1 {
                continue;
            }
            if best_lru.is_none_or(|(_, best_seq)| slot.last_used_seq < best_seq) {
                best_lru = Some((idx, slot.last_used_seq));
            }
        }
        best_lru.or(fallback_lru).map(|(i, _)| i).unwrap_or(0)
    }

    pub(super) fn resolve(&self, logical_id: &str, avoid_id: Option<&str>) -> String {
        if self.pool_size == 0 {
            return logical_id.to_string();
        }
        let mut st = self.state.lock().unwrap_or_else(|e| e.into_inner());
        let now = Instant::now();
        st.seq += 1;
        let cur_seq = st.seq;

        for slot_opt in &mut st.slots {
            if slot_opt
                .as_ref()
                .is_some_and(|s| now >= s.idle_deadline || now >= s.hard_deadline)
            {
                *slot_opt = None;
            }
        }

        if let Some(reused) =
            self.try_reuse_session_route(&mut st, logical_id, avoid_id, cur_seq, now)
        {
            return reused;
        }
        Self::prune_session_routes_if_full(&mut st);

        if let Some(idx) = st.slots.iter().position(Option::is_none) {
            let new_id = mint_distinct_uuid_v7(avoid_id, st.last_ts_ms.saturating_add(1));
            if let Some(ts) = uuid_v7_ts_ms(&new_id) {
                st.last_ts_ms = st.last_ts_ms.max(ts);
            }
            st.slots[idx] = Some(SessionSlot {
                id: new_id.clone(),
                bound_logical: logical_id.to_string(),
                idle_deadline: now + self.ttl,
                hard_deadline: now + self.ttl.saturating_mul(3),
                last_used_seq: cur_seq,
            });
            if !logical_id.is_empty() {
                st.routes.insert(
                    logical_id.to_string(),
                    SessionRoute {
                        slot_idx: idx,
                        id: new_id.clone(),
                        seen_at: now,
                    },
                );
            }
            return new_id;
        }

        let target_idx = self.pick_lru_session_slot(&st.slots, avoid_id);
        let borrowed_id = {
            let slot = st.slots[target_idx]
                .as_mut()
                .expect("target session slot must exist");
            slot.last_used_seq = cur_seq;
            slot.id.clone()
        };
        if !logical_id.is_empty() {
            st.routes.insert(
                logical_id.to_string(),
                SessionRoute {
                    slot_idx: target_idx,
                    id: borrowed_id.clone(),
                    seen_at: now,
                },
            );
        }
        borrowed_id
    }
}
