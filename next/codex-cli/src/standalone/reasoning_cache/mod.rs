//! Per-account, per-thread store of upstream `reasoning.encrypted_content` items
//! for standalone CLI (`gateway`, `responses`, `request`).

mod observer;

#[cfg(test)]
mod tests;

use std::collections::{HashMap, HashSet};
use std::sync::RwLock;
use std::time::{Duration, Instant};

use serde_json::Value;

pub use observer::ReasoningStreamObserver;

use crate::scope::short_sha256_hex;
use crate::stream_decode::{
    assistant_message_hash, is_valid_openai_fernet, CachedReasoningItem, CallReasoningBinding,
};

const REASONING_TTL: Duration = Duration::from_secs(60 * 60);
const MAX_THREAD_ENTRIES: usize = 2048;
const MAX_BINDINGS_PER_THREAD: usize = 256;

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct ThreadKey {
    scope: String,
    thread_id: String,
}

#[derive(Clone, Debug)]
struct ThreadReasoningState {
    by_call_id: HashMap<String, CallReasoningBinding>,
    by_msg_hash: HashMap<String, Vec<CachedReasoningItem>>,
    updated_at: Instant,
}

impl ThreadReasoningState {
    fn new(now: Instant) -> Self {
        Self {
            by_call_id: HashMap::new(),
            by_msg_hash: HashMap::new(),
            updated_at: now,
        }
    }

    fn trim_if_needed(&mut self) {
        if self.by_call_id.len() > MAX_BINDINGS_PER_THREAD {
            self.by_call_id.clear();
        }
        if self.by_msg_hash.len() > MAX_BINDINGS_PER_THREAD {
            self.by_msg_hash.clear();
        }
    }
}

fn collect_present_encrypted_hashes(items: &[Value]) -> HashSet<String> {
    let mut present_enc = HashSet::new();
    for item in items {
        if item.get("type").and_then(Value::as_str) != Some("reasoning") {
            continue;
        }
        if let Some(enc) = item
            .get("encrypted_content")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| is_valid_openai_fernet(s))
        {
            present_enc.insert(short_sha256_hex(enc.as_bytes()));
        }
    }
    present_enc
}

fn push_missing_reasoning_items(
    out: &mut Vec<Value>,
    candidates: &[&CachedReasoningItem],
    present_enc: &mut HashSet<String>,
) -> usize {
    pop_trailing_unencrypted_reasoning_refs(out, candidates, present_enc);
    let mut added = 0usize;
    for c in candidates {
        if present_enc.insert(c.enc_hash.clone()) {
            out.push(c.item_value.clone());
            added += 1;
        }
    }
    added
}

fn splice_backfilled_items(
    items: Vec<Value>,
    snapshot: &ThreadReasoningState,
) -> (Vec<Value>, usize) {
    let mut present_enc = collect_present_encrypted_hashes(&items);
    let mut out: Vec<Value> = Vec::with_capacity(items.len() + 4);
    let mut backfilled = 0usize;
    let mut prev_asst_replayed = false;

    for item in items {
        let typ = item
            .get("type")
            .and_then(Value::as_str)
            .unwrap_or("")
            .trim();
        let role = item
            .get("role")
            .and_then(Value::as_str)
            .unwrap_or("")
            .trim();

        if (typ.is_empty() || typ == "message") && role.eq_ignore_ascii_case("assistant") {
            if let Some(cached_list) =
                assistant_message_hash(&item).and_then(|mh| snapshot.by_msg_hash.get(&mh))
            {
                let refs: Vec<&CachedReasoningItem> = cached_list.iter().collect();
                backfilled += push_missing_reasoning_items(&mut out, &refs, &mut present_enc);
            }
            prev_asst_replayed = true;
            out.push(item);
            continue;
        }

        if typ == "function_call" || typ == "custom_tool_call" {
            let call_id = item
                .get("call_id")
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty());
            if let Some(binding) = call_id.and_then(|cid| snapshot.by_call_id.get(cid)) {
                let mut candidates: Vec<&CachedReasoningItem> = Vec::new();
                if !prev_asst_replayed {
                    candidates.extend(binding.pre_msg_fallback.iter());
                }
                candidates.extend(binding.direct.iter());
                backfilled += push_missing_reasoning_items(&mut out, &candidates, &mut present_enc);
            }
            prev_asst_replayed = false;
            out.push(item);
            continue;
        }

        if (typ.is_empty() || typ == "message") && role.eq_ignore_ascii_case("user") {
            prev_asst_replayed = false;
        }
        out.push(item);
    }

    (out, backfilled)
}

/// Per-account, per-thread store of upstream `reasoning.encrypted_content` items
/// so stateless callers (`/v1/chat/completions` or downstream relays that drop
/// reasoning signatures across tool calls and turns) automatically get their
/// exact account-bound `reasoning` items spliced back before `assistant` messages
/// and `function_call` / `custom_tool_call` replay items.
pub struct ReasoningCache {
    threads: RwLock<HashMap<ThreadKey, ThreadReasoningState>>,
}

impl Default for ReasoningCache {
    fn default() -> Self {
        Self::new()
    }
}

impl ReasoningCache {
    pub fn new() -> Self {
        Self {
            threads: RwLock::new(HashMap::new()),
        }
    }

    pub(crate) fn record_msg_binding(
        &self,
        scope: &str,
        thread_id: &str,
        msg_hash: String,
        items: Vec<CachedReasoningItem>,
    ) {
        if scope.is_empty() || thread_id.is_empty() || msg_hash.is_empty() || items.is_empty() {
            return;
        }
        let now = Instant::now();
        let Ok(mut guard) = self.threads.write() else {
            return;
        };
        Self::evict_if_full(&mut guard, scope, thread_id, now);
        let state = guard
            .entry(ThreadKey {
                scope: scope.to_string(),
                thread_id: thread_id.to_string(),
            })
            .or_insert_with(|| ThreadReasoningState::new(now));
        state.updated_at = now;
        state.trim_if_needed();
        state.by_msg_hash.insert(msg_hash, items);
    }

    pub(crate) fn record_call_binding(
        &self,
        scope: &str,
        thread_id: &str,
        call_id: String,
        binding: CallReasoningBinding,
    ) {
        if scope.is_empty()
            || thread_id.is_empty()
            || call_id.is_empty()
            || (binding.direct.is_empty() && binding.pre_msg_fallback.is_empty())
        {
            return;
        }
        let now = Instant::now();
        let Ok(mut guard) = self.threads.write() else {
            return;
        };
        Self::evict_if_full(&mut guard, scope, thread_id, now);
        let state = guard
            .entry(ThreadKey {
                scope: scope.to_string(),
                thread_id: thread_id.to_string(),
            })
            .or_insert_with(|| ThreadReasoningState::new(now));
        state.updated_at = now;
        state.trim_if_needed();
        state.by_call_id.insert(call_id, binding);
    }

    fn evict_if_full(
        guard: &mut HashMap<ThreadKey, ThreadReasoningState>,
        scope: &str,
        thread_id: &str,
        now: Instant,
    ) {
        let probe = ThreadKey {
            scope: scope.to_string(),
            thread_id: thread_id.to_string(),
        };
        if guard.contains_key(&probe) || guard.len() < MAX_THREAD_ENTRIES {
            return;
        }
        guard.retain(|_, v| now.duration_since(v.updated_at) < REASONING_TTL);
        if guard.len() >= MAX_THREAD_ENTRIES {
            if let Some(oldest) = guard
                .iter()
                .min_by_key(|(_, v)| v.updated_at)
                .map(|(k, _)| k.clone())
            {
                guard.remove(&oldest);
            }
        }
    }

    pub fn backfill_request(
        &self,
        scope: &str,
        thread_id: &str,
        plain_json: &[u8],
    ) -> Option<(Vec<u8>, usize)> {
        let thread_id = thread_id.trim();
        if scope.is_empty() || thread_id.is_empty() || plain_json.is_empty() {
            return None;
        }
        let key = ThreadKey {
            scope: scope.to_string(),
            thread_id: thread_id.to_string(),
        };
        let now = Instant::now();
        let snapshot = {
            let guard = self.threads.read().ok()?;
            let st = guard.get(&key)?;
            if now.duration_since(st.updated_at) >= REASONING_TTL
                || (st.by_call_id.is_empty() && st.by_msg_hash.is_empty())
            {
                return None;
            }
            st.clone()
        };

        let mut doc: Value = serde_json::from_slice(plain_json).ok()?;
        let items = doc.get_mut("input")?.as_array_mut()?;
        if items.is_empty() {
            return None;
        }
        let (rebuilt, backfilled) = splice_backfilled_items(std::mem::take(items), &snapshot);
        if backfilled == 0 {
            return None;
        }
        *items = rebuilt;
        let encoded = serde_json::to_vec(&doc).ok()?;
        Some((encoded, backfilled))
    }
}

fn pop_trailing_unencrypted_reasoning_refs(
    out: &mut Vec<Value>,
    candidates: &[&CachedReasoningItem],
    present_enc: &HashSet<String>,
) {
    let will_insert = candidates
        .iter()
        .any(|c| !present_enc.contains(&c.enc_hash));
    if !will_insert {
        return;
    }
    while let Some(last) = out.last() {
        let is_unenc_rs = last.get("type").and_then(Value::as_str) == Some("reasoning")
            && last
                .get("encrypted_content")
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .is_none();
        if is_unenc_rs {
            out.pop();
        } else {
            break;
        }
    }
}
