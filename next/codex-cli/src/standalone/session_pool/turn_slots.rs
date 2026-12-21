//! Bounded per-account fixed-window `root_turn_id` quota pool (`RootTurnPool`).

use std::collections::HashMap;
use std::sync::Mutex;
use std::time::{Duration, Instant};

use super::uuid_v7::{
    align_uuid_v7_min_ts, mint_distinct_uuid_v7, mint_uuid_v7_with_min_ts, uuid_v7_ts_ms,
};
use super::MAX_ROUTES_PER_ACCOUNT;

pub(super) struct RootTurnSlot {
    pub(super) id: String,
    pub(super) owner_session: String,
    pub(super) expires_at: Instant,
    pub(super) last_used_seq: u64,
}

#[derive(Clone)]
pub(super) struct RootTurnRoute {
    pub(super) slot_idx: usize,
    pub(super) root_turn_id: String,
    pub(super) turn_id: String,
    pub(super) expires_at: Instant,
    pub(super) seen_at: Instant,
}

#[derive(Clone)]
pub(super) struct RootLineageEntry {
    pub(super) slot_idx: usize,
    pub(super) root_turn_id: String,
    pub(super) expires_at: Instant,
    pub(super) seen_at: Instant,
}

#[derive(Clone)]
pub(super) struct MappedTurnEntry {
    pub(super) turn_id: String,
    pub(super) expires_at: Instant,
    pub(super) seen_at: Instant,
}

pub(super) struct RootTurnState {
    pub(super) seq: u64,
    pub(super) last_ts_ms: u64,
    pub(super) slots: Vec<Option<RootTurnSlot>>,
    pub(super) routes: HashMap<String, RootTurnRoute>,
    pub(super) root_lineage: HashMap<String, RootLineageEntry>,
    pub(super) turn_id_map: HashMap<String, MappedTurnEntry>,
}

pub(super) struct ResolvedTurnIds {
    pub root_turn_id: String,
    pub parent_turn_id: Option<String>,
    pub turn_id: String,
}

pub(super) struct RootTurnPool {
    pub(super) ttl: Duration,
    state: Mutex<RootTurnState>,
}

fn prune_bounded_map<V>(
    map: &mut HashMap<String, V>,
    now: Instant,
    times: impl Fn(&V) -> (Instant, Instant),
) {
    if map.len() < MAX_ROUTES_PER_ACCOUNT {
        return;
    }
    map.retain(|_, v| now < times(v).0);
    if map.len() < MAX_ROUTES_PER_ACCOUNT {
        return;
    }
    if let Some(oldest_key) = map
        .iter()
        .min_by_key(|(_, v)| times(v).1)
        .map(|(k, _)| k.clone())
    {
        map.remove(&oldest_key);
    }
}

impl RootTurnPool {
    pub(super) fn new(pool_size: usize, ttl: Duration) -> Self {
        let mut slots = Vec::with_capacity(pool_size);
        slots.resize_with(pool_size, || None);
        Self {
            ttl,
            state: Mutex::new(RootTurnState {
                seq: 0,
                last_ts_ms: 0,
                slots,
                routes: HashMap::new(),
                root_lineage: HashMap::new(),
                turn_id_map: HashMap::new(),
            }),
        }
    }

    fn prune_maps(st: &mut RootTurnState, now: Instant) {
        prune_bounded_map(&mut st.routes, now, |r| (r.expires_at, r.seen_at));
        prune_bounded_map(&mut st.root_lineage, now, |r| (r.expires_at, r.seen_at));
        prune_bounded_map(&mut st.turn_id_map, now, |r| (r.expires_at, r.seen_at));
    }

    pub(super) fn pick_borrow_slot(slots: &[Option<RootTurnSlot>], owner_session: &str) -> usize {
        let mut best_owner_lru: Option<(usize, u64)> = None;
        let mut best_global_lru: Option<(usize, u64)> = None;
        for (idx, slot_opt) in slots.iter().enumerate() {
            let Some(slot) = slot_opt else {
                continue;
            };
            if !owner_session.is_empty()
                && slot.owner_session == owner_session
                && best_owner_lru.is_none_or(|(_, best_seq)| slot.last_used_seq < best_seq)
            {
                best_owner_lru = Some((idx, slot.last_used_seq));
            }
            if best_global_lru.is_none_or(|(_, best_seq)| slot.last_used_seq < best_seq) {
                best_global_lru = Some((idx, slot.last_used_seq));
            }
        }
        best_owner_lru
            .or(best_global_lru)
            .map(|(i, _)| i)
            .unwrap_or(0)
    }

    fn try_reuse_root_route(
        st: &mut RootTurnState,
        now: Instant,
        cur_seq: u64,
        turn_key: &str,
        logical_root: &str,
        orig_turn_id: Option<&str>,
    ) -> Option<ResolvedTurnIds> {
        if turn_key.is_empty() {
            return None;
        }
        let route = st.routes.get(turn_key).cloned()?;
        if now >= route.expires_at {
            st.routes.remove(turn_key);
            return None;
        }
        if let Some(Some(slot)) = st.slots.get_mut(route.slot_idx) {
            if slot.id == route.root_turn_id {
                slot.last_used_seq = cur_seq;
            }
        }
        if let Some(r) = st.routes.get_mut(turn_key) {
            r.seen_at = now;
        }
        if let Some(lin) = st.root_lineage.get_mut(logical_root) {
            lin.seen_at = now;
        }
        if let Some(ot) = orig_turn_id {
            if let Some(m) = st.turn_id_map.get_mut(&ot.to_ascii_lowercase()) {
                m.seen_at = now;
            }
        }
        Some(ResolvedTurnIds {
            root_turn_id: route.root_turn_id,
            parent_turn_id: None,
            turn_id: route.turn_id,
        })
    }

    #[allow(clippy::too_many_arguments)]
    fn record_root_turn_mappings(
        st: &mut RootTurnState,
        slot_idx: usize,
        root_id: &str,
        turn_id: &str,
        turn_key: &str,
        logical_root: &str,
        orig_turn_id: Option<&str>,
        cont_exp: Instant,
        now: Instant,
    ) {
        if !turn_key.is_empty() {
            st.routes.insert(
                turn_key.to_string(),
                RootTurnRoute {
                    slot_idx,
                    root_turn_id: root_id.to_string(),
                    turn_id: turn_id.to_string(),
                    expires_at: cont_exp,
                    seen_at: now,
                },
            );
        }
        if !logical_root.is_empty() {
            st.root_lineage.insert(
                logical_root.to_string(),
                RootLineageEntry {
                    slot_idx,
                    root_turn_id: root_id.to_string(),
                    expires_at: cont_exp,
                    seen_at: now,
                },
            );
        }
        if let Some(ot) = orig_turn_id.filter(|s| !s.is_empty()) {
            st.turn_id_map.insert(
                ot.to_ascii_lowercase(),
                MappedTurnEntry {
                    turn_id: turn_id.to_string(),
                    expires_at: cont_exp,
                    seen_at: now,
                },
            );
        }
    }

    fn borrow_root_slot_turn(
        st: &mut RootTurnState,
        owner_session: &str,
        orig_turn_id: Option<&str>,
        cur_seq: u64,
        min_ts_ms: u64,
    ) -> (usize, String, String) {
        let target_idx = Self::pick_borrow_slot(&st.slots, owner_session);
        let borrowed_root = {
            let slot = st.slots[target_idx]
                .as_mut()
                .expect("target root_turn slot must exist");
            slot.last_used_seq = cur_seq;
            slot.id.clone()
        };
        let r_ts = uuid_v7_ts_ms(&borrowed_root).unwrap_or(0);
        let t_min = min_ts_ms
            .max(r_ts.saturating_add(1))
            .max(st.last_ts_ms.saturating_add(1));
        let turn_id = match orig_turn_id.filter(|s| uuid_v7_ts_ms(s).is_some()) {
            Some(ot) => {
                let aligned = align_uuid_v7_min_ts(ot, t_min);
                if !aligned.eq_ignore_ascii_case(&borrowed_root) {
                    aligned
                } else {
                    mint_distinct_uuid_v7(Some(&borrowed_root), t_min)
                }
            }
            None => mint_distinct_uuid_v7(Some(&borrowed_root), t_min),
        };
        if let Some(ts) = uuid_v7_ts_ms(&turn_id) {
            st.last_ts_ms = st.last_ts_ms.max(ts);
        }
        (target_idx, borrowed_root, turn_id)
    }

    #[allow(clippy::too_many_arguments)]
    pub(super) fn resolve_turn(
        &self,
        logical_root: &str,
        orig_turn_id: Option<&str>,
        orig_parent_turn_id: Option<&str>,
        is_subagent: bool,
        owner_session: &str,
        min_ts_ms: u64,
        parent_thread_ts_ms: u64,
    ) -> ResolvedTurnIds {
        let mut st = self.state.lock().unwrap_or_else(|e| e.into_inner());
        let now = Instant::now();
        st.seq += 1;
        let cur_seq = st.seq;
        let cont_exp = now + self.ttl.saturating_mul(2);

        for slot_opt in &mut st.slots {
            if slot_opt.as_ref().is_some_and(|s| now >= s.expires_at) {
                *slot_opt = None;
            }
        }
        Self::prune_maps(&mut st, now);

        if is_subagent {
            return self.resolve_subagent_turn(
                &mut st,
                now,
                cur_seq,
                cont_exp,
                logical_root,
                orig_turn_id,
                orig_parent_turn_id,
                owner_session,
                min_ts_ms,
                parent_thread_ts_ms,
            );
        }

        let turn_key = orig_turn_id
            .filter(|s| !s.is_empty())
            .unwrap_or(logical_root);
        if let Some(reused) =
            Self::try_reuse_root_route(&mut st, now, cur_seq, turn_key, logical_root, orig_turn_id)
        {
            return reused;
        }

        if let Some(idx) = st.slots.iter().position(Option::is_none) {
            let floor = min_ts_ms.max(st.last_ts_ms.saturating_add(1));
            let root_id = mint_uuid_v7_with_min_ts(floor);
            if let Some(ts) = uuid_v7_ts_ms(&root_id) {
                st.last_ts_ms = st.last_ts_ms.max(ts);
            }
            st.slots[idx] = Some(RootTurnSlot {
                id: root_id.clone(),
                owner_session: owner_session.to_string(),
                expires_at: now + self.ttl,
                last_used_seq: cur_seq,
            });
            Self::record_root_turn_mappings(
                &mut st,
                idx,
                &root_id,
                &root_id,
                turn_key,
                logical_root,
                orig_turn_id,
                cont_exp,
                now,
            );
            return ResolvedTurnIds {
                root_turn_id: root_id.clone(),
                parent_turn_id: None,
                turn_id: root_id,
            };
        }

        let (target_idx, borrowed_root, turn_id) =
            Self::borrow_root_slot_turn(&mut st, owner_session, orig_turn_id, cur_seq, min_ts_ms);
        Self::record_root_turn_mappings(
            &mut st,
            target_idx,
            &borrowed_root,
            &turn_id,
            turn_key,
            logical_root,
            orig_turn_id,
            cont_exp,
            now,
        );
        ResolvedTurnIds {
            root_turn_id: borrowed_root,
            parent_turn_id: None,
            turn_id,
        }
    }

    pub(super) fn lookup_mapped_turn(&self, orig_turn_id: &str) -> Option<String> {
        let key = orig_turn_id.trim().to_ascii_lowercase();
        if key.is_empty() {
            return None;
        }
        let st = self.state.lock().unwrap_or_else(|e| e.into_inner());
        let now = Instant::now();
        st.turn_id_map
            .get(&key)
            .filter(|m| now < m.expires_at)
            .map(|m| m.turn_id.clone())
    }
}
