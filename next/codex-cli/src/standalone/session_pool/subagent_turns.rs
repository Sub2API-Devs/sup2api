//! Subagent turn lineage resolution (`root_turn_id`, `parent_turn_id`, `turn_id`)
//! for `RootTurnPool`.

use std::time::Instant;

use super::turn_slots::{
    MappedTurnEntry, ResolvedTurnIds, RootLineageEntry, RootTurnPool, RootTurnRoute, RootTurnSlot,
    RootTurnState,
};
use super::uuid_v7::{
    align_uuid_v7_min_ts, mint_distinct_uuid_v7, mint_uuid_v7_with_min_ts, uuid_v7_ts_ms,
};

impl RootTurnPool {
    #[allow(clippy::too_many_arguments)]
    fn acquire_subagent_root_slot(
        &self,
        st: &mut RootTurnState,
        now: Instant,
        cur_seq: u64,
        cont_exp: Instant,
        logical_root: &str,
        owner_session: &str,
        min_ts_ms: u64,
    ) -> (usize, String) {
        if let Some(lin) = st
            .root_lineage
            .get(logical_root)
            .cloned()
            .filter(|l| now < l.expires_at)
        {
            if let Some(Some(slot)) = st.slots.get_mut(lin.slot_idx) {
                if slot.id == lin.root_turn_id {
                    slot.last_used_seq = cur_seq;
                }
            }
            if let Some(l) = st.root_lineage.get_mut(logical_root) {
                l.seen_at = now;
            }
            return (lin.slot_idx, lin.root_turn_id);
        }

        let (slot_idx, root_id) = if let Some(idx) = st.slots.iter().position(Option::is_none) {
            let floor = min_ts_ms.max(st.last_ts_ms.saturating_add(1));
            let minted = mint_uuid_v7_with_min_ts(floor);
            if let Some(ts) = uuid_v7_ts_ms(&minted) {
                st.last_ts_ms = st.last_ts_ms.max(ts);
            }
            st.slots[idx] = Some(RootTurnSlot {
                id: minted.clone(),
                owner_session: owner_session.to_string(),
                expires_at: now + self.ttl,
                last_used_seq: cur_seq,
            });
            (idx, minted)
        } else {
            let target_idx = Self::pick_borrow_slot(&st.slots, owner_session);
            let slot = st.slots[target_idx]
                .as_mut()
                .expect("target root_turn slot must exist");
            slot.last_used_seq = cur_seq;
            (target_idx, slot.id.clone())
        };

        if !logical_root.is_empty() {
            st.root_lineage.insert(
                logical_root.to_string(),
                RootLineageEntry {
                    slot_idx,
                    root_turn_id: root_id.clone(),
                    expires_at: cont_exp,
                    seen_at: now,
                },
            );
        }
        (slot_idx, root_id)
    }

    fn resolve_subagent_parent_turn(
        st: &mut RootTurnState,
        now: Instant,
        orig_parent_turn_id: Option<&str>,
        root_ts: u64,
        parent_thread_ts_ms: u64,
    ) -> Option<String> {
        orig_parent_turn_id.map(|pt| {
            let key = pt.to_ascii_lowercase();
            if let Some(mapped) = st
                .turn_id_map
                .get(&key)
                .cloned()
                .filter(|m| now < m.expires_at)
            {
                if let Some(m) = st.turn_id_map.get_mut(&key) {
                    m.seen_at = now;
                }
                return mapped.turn_id;
            }
            let p_min = root_ts.max(parent_thread_ts_ms).saturating_add(1);
            align_uuid_v7_min_ts(pt, p_min)
        })
    }

    fn mint_subagent_turn_id(
        st: &mut RootTurnState,
        orig_turn_id: Option<&str>,
        effective_root_turn: &str,
        effective_parent_turn: Option<&str>,
        min_ts_ms: u64,
        root_ts: u64,
    ) -> String {
        let parent_turn_ts = effective_parent_turn.and_then(uuid_v7_ts_ms).unwrap_or(0);
        let t_min = min_ts_ms
            .max(root_ts.saturating_add(1))
            .max(parent_turn_ts.saturating_add(1))
            .max(st.last_ts_ms.saturating_add(1));
        let sub_turn_id = match orig_turn_id.filter(|s| uuid_v7_ts_ms(s).is_some()) {
            Some(ot) => {
                let aligned = align_uuid_v7_min_ts(ot, t_min);
                let collides_root = aligned.eq_ignore_ascii_case(effective_root_turn);
                let collides_parent =
                    effective_parent_turn.is_some_and(|p| aligned.eq_ignore_ascii_case(p));
                if !collides_root && !collides_parent {
                    aligned
                } else {
                    mint_distinct_uuid_v7(Some(effective_root_turn), t_min)
                }
            }
            None => mint_distinct_uuid_v7(Some(effective_root_turn), t_min),
        };
        if let Some(ts) = uuid_v7_ts_ms(&sub_turn_id) {
            st.last_ts_ms = st.last_ts_ms.max(ts);
        }
        sub_turn_id
    }

    #[allow(clippy::too_many_arguments)]
    pub(super) fn resolve_subagent_turn(
        &self,
        st: &mut RootTurnState,
        now: Instant,
        cur_seq: u64,
        cont_exp: Instant,
        logical_root: &str,
        orig_turn_id: Option<&str>,
        orig_parent_turn_id: Option<&str>,
        owner_session: &str,
        min_ts_ms: u64,
        parent_thread_ts_ms: u64,
    ) -> ResolvedTurnIds {
        let (root_slot_idx, effective_root_turn) = self.acquire_subagent_root_slot(
            st,
            now,
            cur_seq,
            cont_exp,
            logical_root,
            owner_session,
            min_ts_ms,
        );
        let root_ts = uuid_v7_ts_ms(&effective_root_turn).unwrap_or(0);
        let effective_parent_turn = Self::resolve_subagent_parent_turn(
            st,
            now,
            orig_parent_turn_id,
            root_ts,
            parent_thread_ts_ms,
        );

        let sub_key = orig_turn_id
            .filter(|s| !s.is_empty())
            .map(|ot| format!("sub:{logical_root}:{ot}"));
        if let Some(ref sk) = sub_key {
            if let Some(route) = st.routes.get(sk).cloned().filter(|r| now < r.expires_at) {
                if let Some(r) = st.routes.get_mut(sk) {
                    r.seen_at = now;
                }
                return ResolvedTurnIds {
                    root_turn_id: effective_root_turn,
                    parent_turn_id: effective_parent_turn,
                    turn_id: route.turn_id,
                };
            }
        }

        let sub_turn_id = Self::mint_subagent_turn_id(
            st,
            orig_turn_id,
            &effective_root_turn,
            effective_parent_turn.as_deref(),
            min_ts_ms,
            root_ts,
        );
        if let Some(sk) = sub_key {
            st.routes.insert(
                sk,
                RootTurnRoute {
                    slot_idx: root_slot_idx,
                    root_turn_id: effective_root_turn.clone(),
                    turn_id: sub_turn_id.clone(),
                    expires_at: cont_exp,
                    seen_at: now,
                },
            );
        }
        if let Some(ot) = orig_turn_id.filter(|s| !s.is_empty()) {
            st.turn_id_map.insert(
                ot.to_ascii_lowercase(),
                MappedTurnEntry {
                    turn_id: sub_turn_id.clone(),
                    expires_at: cont_exp,
                    seen_at: now,
                },
            );
        }
        ResolvedTurnIds {
            root_turn_id: effective_root_turn,
            parent_turn_id: effective_parent_turn,
            turn_id: sub_turn_id,
        }
    }
}
