//! Outbound HTTP header + JSON body session/turn pooling rewriter (`SessionPool::rewrite_outbound_request`).

use std::sync::Arc;

use http::{HeaderMap, HeaderName, HeaderValue};
use serde_json::Value;

use super::item_rewriter::{
    apply_pooled_body_metadata, extract_inbound_turn_meta, header_str, patch_turn_metadata_json,
    rewrite_input_passthrough_turn_ids, rewrite_input_thread_items, InboundTurnMeta, TurnMetaPatch,
};
use super::session_slots::SessionSlotPool;
use super::turn_slots::RootTurnPool;
use super::uuid_v7::{align_uuid_v7_min_ts, uuid_v7_ts_ms};
use super::{
    get_or_create_root_turn_pool, get_or_create_session_pool, SessionPool, SessionPoolConfig,
};
use crate::scope::split_prefixed_session_key;

struct PooledSessions {
    orig_thread_id: String,
    orig_session_hdr: Option<String>,
    orig_parent_hdr: Option<String>,
    session_pool: Option<Arc<SessionSlotPool>>,
    pooled_parent: Option<String>,
    pooled_thread: String,
    pooled_hdr_session: String,
    pooled_body_session: String,
    pooled_pck: Option<String>,
    pooled_window_id: String,
    orig_thread_ts: u64,
    thread_ts: u64,
    parent_ts: u64,
    root_session_ts: u64,
}

impl PooledSessions {
    fn resolve_bare(&self, raw: &str) -> String {
        if raw.eq_ignore_ascii_case(&self.orig_thread_id) {
            return self.pooled_thread.clone();
        }
        if let (Some(raw_p), Some(pooled_p)) = (&self.orig_parent_hdr, &self.pooled_parent) {
            if raw.eq_ignore_ascii_case(raw_p) {
                return pooled_p.clone();
            }
        }
        match &self.session_pool {
            Some(sp) => sp.resolve(raw, None),
            None => raw.to_string(),
        }
    }

    fn resolve_maybe_prefixed(&self, raw: &str) -> (String, String) {
        if let Some((pfx, rhs)) = split_prefixed_session_key(raw) {
            let bare = self.resolve_bare(rhs);
            (format!("{pfx}:{bare}"), bare)
        } else {
            let bare = self.resolve_bare(raw);
            (bare.clone(), bare)
        }
    }

    fn root_session(&self) -> &str {
        self.pooled_parent.as_deref().unwrap_or(&self.pooled_thread)
    }
}

struct PooledTurns {
    rt_pool: Option<Arc<RootTurnPool>>,
    effective_root_turn: Option<String>,
    effective_parent_turn: Option<String>,
    effective_turn_id: Option<String>,
}

impl SessionPool {
    fn resolve_pooled_sessions(
        &self,
        scope: &str,
        cfg: &SessionPoolConfig,
        header_map: &HeaderMap,
        doc_opt: Option<&Value>,
    ) -> Option<PooledSessions> {
        let orig_thread_id = header_str(header_map, "thread-id")?;
        let orig_session_hdr = header_str(header_map, "session-id");
        let orig_parent_hdr = header_str(header_map, "x-codex-parent-thread-id");
        let orig_pck = doc_opt
            .and_then(|d| d.get("prompt_cache_key"))
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string);

        let session_pool = (cfg.pool_size > 0)
            .then(|| get_or_create_session_pool(&self.sessions, scope, cfg.pool_size, cfg.ttl));

        let pooled_parent = match (&session_pool, orig_parent_hdr.as_deref()) {
            (Some(sp), Some(p)) => Some(sp.resolve(p, None)),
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
            Some(sp) => sp.resolve(&orig_thread_id, avoid_for_thread),
            None => orig_thread_id.clone(),
        };
        let win_num = header_str(header_map, "x-codex-window-id")
            .and_then(|w| parse_window_suffix(&w).map(str::to_string))
            .unwrap_or_else(|| "0".to_string());
        let pooled_window_id = format!("{pooled_thread}:{win_num}");
        let orig_thread_ts = uuid_v7_ts_ms(&orig_thread_id).unwrap_or(0);
        let thread_ts = uuid_v7_ts_ms(&pooled_thread).unwrap_or(0);
        let parent_ts = pooled_parent
            .as_deref()
            .and_then(uuid_v7_ts_ms)
            .unwrap_or(0);
        let root_session_ts =
            uuid_v7_ts_ms(pooled_parent.as_deref().unwrap_or(&pooled_thread)).unwrap_or(0);

        let mut sess = PooledSessions {
            orig_thread_id,
            orig_session_hdr,
            orig_parent_hdr,
            session_pool,
            pooled_parent,
            pooled_thread: pooled_thread.clone(),
            pooled_hdr_session: pooled_thread.clone(),
            pooled_body_session: pooled_thread,
            pooled_pck: None,
            pooled_window_id,
            orig_thread_ts,
            thread_ts,
            parent_ts,
            root_session_ts,
        };
        if let Some(raw_sess) = sess.orig_session_hdr.clone() {
            let (hdr_s, body_s) = sess.resolve_maybe_prefixed(&raw_sess);
            sess.pooled_hdr_session = hdr_s;
            sess.pooled_body_session = body_s;
        }
        sess.pooled_pck = orig_pck.map(|p| sess.resolve_maybe_prefixed(&p).0);
        Some(sess)
    }

    fn resolve_pooled_turns(
        &self,
        scope: &str,
        cfg: &SessionPoolConfig,
        meta: &InboundTurnMeta,
        sess: &PooledSessions,
        max_input_item_ts: u64,
    ) -> PooledTurns {
        let rt_pool = (cfg.turn_pool_size > 0 && !meta.is_memory_without_root && !meta.is_prewarm)
            .then(|| {
                get_or_create_root_turn_pool(
                    &self.root_turns,
                    scope,
                    cfg.turn_pool_size,
                    cfg.turn_ttl,
                )
            });

        let Some(ref rtp) = rt_pool else {
            return PooledTurns {
                rt_pool: None,
                effective_root_turn: None,
                effective_parent_turn: None,
                effective_turn_id: None,
            };
        };

        let logical_root = meta
            .orig_root_turn_id
            .as_deref()
            .or(meta.orig_parent_turn_id.as_deref())
            .or(sess.orig_parent_hdr.as_deref())
            .or(meta.orig_turn_id.as_deref())
            .unwrap_or(&sess.orig_thread_id);
        let (owner, floor_ts) = if cfg.pool_size > 0 {
            (
                sess.root_session(),
                sess.root_session_ts
                    .max(sess.thread_ts)
                    .max(max_input_item_ts),
            )
        } else {
            ("", max_input_item_ts)
        };
        let resolved = rtp.resolve_turn(
            logical_root,
            meta.orig_turn_id.as_deref(),
            meta.orig_parent_turn_id.as_deref(),
            meta.is_subagent,
            owner,
            floor_ts,
            sess.parent_ts,
        );
        PooledTurns {
            rt_pool,
            effective_root_turn: Some(resolved.root_turn_id),
            effective_parent_turn: resolved.parent_turn_id,
            effective_turn_id: Some(resolved.turn_id),
        }
    }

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
        let mut doc_opt: Option<Value> =
            plain_json.and_then(|raw| serde_json::from_slice::<Value>(raw).ok());
        let sess = self.resolve_pooled_sessions(scope, cfg, header_map, doc_opt.as_ref())?;
        let meta = extract_inbound_turn_meta(
            header_map,
            doc_opt.as_ref(),
            sess.orig_parent_hdr.as_deref(),
        );

        let mut body_changed = false;
        let mut max_input_item_ts = 0u64;
        if cfg.pool_size > 0 {
            if let Some(ref mut doc) = doc_opt {
                let (changed, max_ts) = rewrite_input_thread_items(
                    doc,
                    &sess.orig_thread_id,
                    sess.orig_thread_ts,
                    &sess.pooled_thread,
                    sess.thread_ts,
                );
                body_changed |= changed;
                max_input_item_ts = max_ts;
            }
        }

        let effective_ctx_win = (cfg.pool_size > 0 && sess.thread_ts > 0)
            .then(|| {
                meta.orig_ctx_win
                    .as_deref()
                    .map(|cw| align_uuid_v7_min_ts(cw, sess.thread_ts))
            })
            .flatten();
        let turns = self.resolve_pooled_turns(scope, cfg, &meta, &sess, max_input_item_ts);

        if let Some(ref mut doc) = doc_opt {
            body_changed |= rewrite_input_passthrough_turn_ids(
                doc,
                meta.orig_turn_id.as_deref(),
                turns.effective_turn_id.as_deref(),
                turns.rt_pool.as_deref(),
                if cfg.pool_size > 0 { sess.thread_ts } else { 0 },
            );
        }

        let tm_patch = TurnMetaPatch {
            rewrite_session: cfg.pool_size > 0,
            pooled_session: &sess.pooled_body_session,
            pooled_thread: &sess.pooled_thread,
            pooled_window_id: &sess.pooled_window_id,
            pooled_parent: sess.pooled_parent.as_deref(),
            effective_ctx_win: effective_ctx_win.as_deref(),
            effective_root_turn: turns.effective_root_turn.as_deref(),
            effective_parent_turn: turns.effective_parent_turn.as_deref(),
            effective_turn_id: turns.effective_turn_id.as_deref(),
        };

        let mut forked_cache: Option<(String, String)> = None;
        let mut resolve_forked = |raw_f: &str| -> String {
            if let Some((ref k, ref v)) = forked_cache {
                if k.eq_ignore_ascii_case(raw_f) {
                    return v.clone();
                }
            }
            let mapped = sess.resolve_bare(raw_f);
            forked_cache = Some((raw_f.to_string(), mapped.clone()));
            mapped
        };

        apply_pooled_headers(
            header_map,
            cfg.pool_size > 0,
            &sess,
            meta.hdr_tm_raw.as_deref(),
            &tm_patch,
            &mut resolve_forked,
        );

        let doc = doc_opt.as_mut()?;
        body_changed |= apply_pooled_body_metadata(
            doc,
            sess.pooled_pck.as_deref(),
            &tm_patch,
            &mut resolve_forked,
        )?;
        body_changed.then(|| serde_json::to_vec(doc).ok()).flatten()
    }
}

fn apply_pooled_headers<F>(
    header_map: &mut HeaderMap,
    rewrite_session: bool,
    sess: &PooledSessions,
    hdr_tm_raw: Option<&str>,
    tm_patch: &TurnMetaPatch<'_>,
    resolve_forked: &mut F,
) where
    F: FnMut(&str) -> String,
{
    if rewrite_session {
        set_header(header_map, "thread-id", &sess.pooled_thread);
        set_header(header_map, "x-client-request-id", &sess.pooled_thread);
        if sess.orig_session_hdr.is_some() {
            set_header(header_map, "session-id", &sess.pooled_hdr_session);
        }
        if let Some(ref p_id) = sess.pooled_parent {
            set_header(header_map, "x-codex-parent-thread-id", p_id);
        }
        set_header(header_map, "x-codex-window-id", &sess.pooled_window_id);
    }
    if let Some(raw_tm) = hdr_tm_raw {
        if let Some(rewritten_tm) = patch_turn_metadata_json(raw_tm, tm_patch, resolve_forked) {
            set_header(header_map, "x-codex-turn-metadata", &rewritten_tm);
        }
    }
}

fn parse_window_suffix(window_id: &str) -> Option<&str> {
    let (_, suffix) = window_id.trim().rsplit_once(':')?;
    let trimmed = suffix.trim();
    if trimmed.is_empty() || trimmed.parse::<u64>().is_err() {
        return None;
    }
    Some(trimmed)
}

fn set_header(header_map: &mut HeaderMap, name: &str, value: &str) {
    if let (Ok(hn), Ok(hv)) = (
        HeaderName::from_bytes(name.as_bytes()),
        HeaderValue::from_str(value),
    ) {
        header_map.insert(hn, hv);
    }
}
