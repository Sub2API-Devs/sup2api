use std::collections::{HashMap, HashSet};
use std::io::Write;
use std::sync::{Arc, RwLock};
use std::time::{Duration, Instant};

use flate2::write::GzDecoder;
use ring::digest::{digest, SHA256};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};

use crate::cookies::ChatGptCookieStore;
use crate::turn_state::TurnStateStore;

const REASONING_TTL: Duration = Duration::from_secs(60 * 60);
const MAX_THREAD_ENTRIES: usize = 2048;
const MAX_BINDINGS_PER_THREAD: usize = 256;
const MAX_LINE_BUFFER_BYTES: usize = 8 * 1024 * 1024;

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct ThreadKey {
    scope: String,
    thread_id: String,
}

#[derive(Clone, Debug)]
pub(crate) struct CachedReasoningItem {
    pub enc_hash: String,
    pub item_value: Value,
}

#[derive(Clone, Debug, Default)]
struct CallReasoningBinding {
    pre_msg_fallback: Vec<CachedReasoningItem>,
    direct: Vec<CachedReasoningItem>,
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

    fn record_msg_binding(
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

    fn record_call_binding(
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

    /// Inspects `plain_json` for `(scope, thread_id)` and splices in any missing
    /// cached `reasoning` items before their anchored `assistant` message or
    /// `function_call` / `custom_tool_call`. Returns `None` in O(1) when no
    /// cached entries exist or when all reasoning signatures are already present.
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

        let mut present_enc: HashSet<String> = HashSet::new();
        for item in items.iter() {
            if item.get("type").and_then(Value::as_str) == Some("reasoning") {
                if let Some(enc) = item
                    .get("encrypted_content")
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| is_valid_openai_fernet(s))
                {
                    present_enc.insert(short_sha256_hex(enc.as_bytes()));
                }
            }
        }

        let mut out: Vec<Value> = Vec::with_capacity(items.len() + 4);
        let mut backfilled = 0usize;
        let mut prev_asst_replayed = false;

        for item in std::mem::take(items) {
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
                if let Some(mhash) = assistant_message_hash(&item) {
                    if let Some(cached_list) = snapshot.by_msg_hash.get(&mhash) {
                        pop_trailing_unencrypted_reasoning(&mut out, cached_list, &present_enc);
                        for c in cached_list {
                            if present_enc.insert(c.enc_hash.clone()) {
                                out.push(c.item_value.clone());
                                backfilled += 1;
                            }
                        }
                    }
                }
                prev_asst_replayed = true;
                out.push(item);
                continue;
            }

            if typ == "function_call" || typ == "custom_tool_call" {
                if let Some(call_id) = item
                    .get("call_id")
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                {
                    if let Some(binding) = snapshot.by_call_id.get(call_id) {
                        let mut candidates: Vec<&CachedReasoningItem> = Vec::new();
                        if !prev_asst_replayed {
                            candidates.extend(binding.pre_msg_fallback.iter());
                        }
                        candidates.extend(binding.direct.iter());
                        pop_trailing_unencrypted_reasoning_refs(
                            &mut out,
                            &candidates,
                            &present_enc,
                        );
                        for c in candidates {
                            if present_enc.insert(c.enc_hash.clone()) {
                                out.push(c.item_value.clone());
                                backfilled += 1;
                            }
                        }
                    }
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

        if backfilled == 0 {
            return None;
        }
        *items = out;
        let encoded = serde_json::to_vec(&doc).ok()?;
        Some((encoded, backfilled))
    }
}

fn pop_trailing_unencrypted_reasoning(
    out: &mut Vec<Value>,
    candidates: &[CachedReasoningItem],
    present_enc: &HashSet<String>,
) {
    let refs: Vec<&CachedReasoningItem> = candidates.iter().collect();
    pop_trailing_unencrypted_reasoning_refs(out, &refs, present_enc);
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

pub(crate) fn is_valid_openai_fernet(s: &str) -> bool {
    s.len() >= 64
        && s.starts_with("gAAAA")
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'+' | b'/' | b'='))
}

fn short_sha256_hex(data: &[u8]) -> String {
    let d = digest(&SHA256, data);
    let mut s = String::with_capacity(32);
    for b in &d.as_ref()[..16] {
        use std::fmt::Write;
        let _ = write!(s, "{b:02x}");
    }
    s
}

fn assistant_message_hash(item: &Value) -> Option<String> {
    let content = item.get("content")?;
    let mut text = String::new();
    match content {
        Value::String(s) => text.push_str(s),
        Value::Array(parts) => {
            for p in parts {
                if let Some(t) = p.get("text").and_then(Value::as_str) {
                    text.push_str(t);
                } else if let Some(r) = p.get("refusal").and_then(Value::as_str) {
                    text.push_str(r);
                }
            }
        }
        _ => return None,
    }
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return None;
    }
    Some(short_sha256_hex(trimmed.as_bytes()))
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct AnchoredReasoningItem {
    pub anchor_kind: String,
    pub anchor: String,
    pub raw_json: String,
}

pub(crate) const MAX_STREAM_LINE_BUFFER_BYTES: usize = MAX_LINE_BUFFER_BYTES;

pub(crate) enum StreamDecoder {
    Identity,
    Gzip(Box<GzDecoder<Vec<u8>>>),
    Zstd(zstd::stream::write::Decoder<'static, Vec<u8>>),
}

impl StreamDecoder {
    pub(crate) fn new(content_encoding: Option<&str>) -> Self {
        match content_encoding
            .map(|s| s.trim().to_ascii_lowercase())
            .as_deref()
        {
            Some("gzip") => Self::Gzip(Box::new(GzDecoder::new(Vec::new()))),
            Some("zstd") => zstd::stream::write::Decoder::new(Vec::new())
                .map(Self::Zstd)
                .unwrap_or(Self::Identity),
            _ => Self::Identity,
        }
    }

    pub(crate) fn push_and_take(&mut self, chunk: &[u8]) -> Vec<u8> {
        match self {
            Self::Identity => chunk.to_vec(),
            Self::Gzip(gz) => {
                if gz.write_all(chunk).is_err() || gz.flush().is_err() {
                    return Vec::new();
                }
                std::mem::take(gz.get_mut())
            }
            Self::Zstd(zd) => {
                if zd.write_all(chunk).is_err() || zd.flush().is_err() {
                    return Vec::new();
                }
                std::mem::take(zd.get_mut())
            }
        }
    }
}

#[derive(Default)]
pub(crate) struct ReasoningAnchorExtractor {
    pending_direct: Vec<CachedReasoningItem>,
    pre_call_fallback: Vec<CachedReasoningItem>,
    items: Vec<AnchoredReasoningItem>,
}

impl ReasoningAnchorExtractor {
    pub(crate) fn observe_output_item(&mut self, item: &Value) {
        self.observe_output_item_with_cache(item, None);
    }

    fn observe_output_item_with_cache(
        &mut self,
        item: &Value,
        cache_ctx: Option<(&ReasoningCache, &str, &str)>,
    ) {
        let typ = item
            .get("type")
            .and_then(Value::as_str)
            .unwrap_or("")
            .trim();
        match typ {
            "reasoning" => {
                let Some(enc) = item
                    .get("encrypted_content")
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| is_valid_openai_fernet(s))
                else {
                    return;
                };
                let summary = item
                    .get("summary")
                    .filter(|v| v.is_array())
                    .cloned()
                    .unwrap_or_else(|| json!([]));
                let clean_item = json!({
                    "type": "reasoning",
                    "summary": summary,
                    "encrypted_content": enc,
                });
                self.pending_direct.push(CachedReasoningItem {
                    enc_hash: short_sha256_hex(enc.as_bytes()),
                    item_value: clean_item,
                });
            }
            "" | "message" => {
                let role = item
                    .get("role")
                    .and_then(Value::as_str)
                    .unwrap_or("")
                    .trim();
                if role.eq_ignore_ascii_case("assistant") {
                    if let Some(mhash) = assistant_message_hash(item) {
                        if !self.pending_direct.is_empty() {
                            let captured = std::mem::take(&mut self.pending_direct);
                            for c in &captured {
                                if let Ok(raw_json) = serde_json::to_string(&c.item_value) {
                                    self.items.push(AnchoredReasoningItem {
                                        anchor_kind: "msg_hash".to_string(),
                                        anchor: mhash.clone(),
                                        raw_json,
                                    });
                                }
                            }
                            if let Some((cache, scope, thread_id)) = cache_ctx {
                                cache.record_msg_binding(scope, thread_id, mhash, captured.clone());
                            }
                            self.pre_call_fallback = captured;
                        }
                    }
                }
            }
            "function_call" | "custom_tool_call" => {
                if let Some(call_id) = item
                    .get("call_id")
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                {
                    let direct = std::mem::take(&mut self.pending_direct);
                    let pre_msg_fallback = std::mem::take(&mut self.pre_call_fallback);
                    for c in &pre_msg_fallback {
                        if let Ok(raw_json) = serde_json::to_string(&c.item_value) {
                            self.items.push(AnchoredReasoningItem {
                                anchor_kind: "pre_msg_fallback".to_string(),
                                anchor: call_id.to_string(),
                                raw_json,
                            });
                        }
                    }
                    for c in &direct {
                        if let Ok(raw_json) = serde_json::to_string(&c.item_value) {
                            self.items.push(AnchoredReasoningItem {
                                anchor_kind: "call_id".to_string(),
                                anchor: call_id.to_string(),
                                raw_json,
                            });
                        }
                    }
                    if (!direct.is_empty() || !pre_msg_fallback.is_empty()) && cache_ctx.is_some() {
                        if let Some((cache, scope, thread_id)) = cache_ctx {
                            cache.record_call_binding(
                                scope,
                                thread_id,
                                call_id.to_string(),
                                CallReasoningBinding {
                                    pre_msg_fallback,
                                    direct,
                                },
                            );
                        }
                    }
                }
            }
            _ => {}
        }
    }

    pub(crate) fn into_items(self) -> Vec<AnchoredReasoningItem> {
        self.items
    }
}

/// Zero-delay pass-through SSE / JSON observer that extracts `response.output_item.done`
/// `reasoning.encrypted_content` items into [`ReasoningCache`] and invalidates
/// [`TurnStateStore`] if the upstream stream emits an `error` or `response.failed` event.
pub struct ReasoningStreamObserver {
    scope: String,
    thread_id: String,
    is_json_body: bool,
    cache: Arc<ReasoningCache>,
    turn_states: Arc<TurnStateStore>,
    cookies: Arc<ChatGptCookieStore>,
    decoder: StreamDecoder,
    line_buf: Vec<u8>,
    extractor: ReasoningAnchorExtractor,
}

impl ReasoningStreamObserver {
    pub fn new(
        scope: String,
        thread_id: String,
        content_encoding: Option<&str>,
        content_type: Option<&str>,
        cache: Arc<ReasoningCache>,
        turn_states: Arc<TurnStateStore>,
        cookies: Arc<ChatGptCookieStore>,
    ) -> Self {
        let is_json_body = content_type
            .map(|ct| ct.to_ascii_lowercase().contains("application/json"))
            .unwrap_or(false);
        Self {
            scope,
            thread_id,
            is_json_body,
            cache,
            turn_states,
            cookies,
            decoder: StreamDecoder::new(content_encoding),
            line_buf: Vec::new(),
            extractor: ReasoningAnchorExtractor::default(),
        }
    }

    pub fn observe_chunk(&mut self, raw_chunk: &[u8]) {
        if raw_chunk.is_empty() {
            return;
        }
        let plain = self.decoder.push_and_take(raw_chunk);
        if plain.is_empty() {
            return;
        }
        if self.line_buf.len() + plain.len() > MAX_LINE_BUFFER_BYTES {
            self.line_buf.clear();
            return;
        }
        self.line_buf.extend_from_slice(&plain);
        if self.is_json_body {
            return;
        }
        while let Some(nl) = self.line_buf.iter().position(|&b| b == b'\n') {
            let line = self.line_buf.drain(..=nl).collect::<Vec<u8>>();
            self.process_sse_line(&line);
        }
    }

    pub fn finish(&mut self) {
        if self.line_buf.is_empty() {
            return;
        }
        let rem = std::mem::take(&mut self.line_buf);
        if self.is_json_body {
            if let Ok(doc) = serde_json::from_slice::<Value>(&rem) {
                if doc.get("error").is_some() {
                    self.turn_states.evict(&self.scope, &self.thread_id);
                    self.cookies.evict_routing_affinity(&self.scope);
                    return;
                }
                if let Some(arr) = doc.get("output").and_then(Value::as_array) {
                    for item in arr {
                        self.observe_output_item(item);
                    }
                }
            }
        } else {
            self.process_sse_line(&rem);
        }
    }

    fn process_sse_line(&mut self, raw_line: &[u8]) {
        let Ok(s) = std::str::from_utf8(raw_line) else {
            return;
        };
        let trimmed = s.trim();
        let Some(rest) = trimmed.strip_prefix("data:") else {
            return;
        };
        let payload = rest.trim();
        if payload.is_empty() || payload == "[DONE]" {
            return;
        }
        // Fast substring filter: skip high-frequency token delta events completely.
        if !payload.contains("output_item.done")
            && !payload.contains("\"error\"")
            && !payload.contains("response.failed")
        {
            return;
        }
        let Ok(ev) = serde_json::from_str::<Value>(payload) else {
            return;
        };
        match ev.get("type").and_then(Value::as_str).unwrap_or("") {
            "response.output_item.done" => {
                if let Some(item) = ev.get("item") {
                    self.observe_output_item(item);
                }
            }
            "error" | "response.failed" => {
                self.turn_states.evict(&self.scope, &self.thread_id);
                self.cookies.evict_routing_affinity(&self.scope);
            }
            _ => {}
        }
    }

    fn observe_output_item(&mut self, item: &Value) {
        self.extractor.observe_output_item_with_cache(
            item,
            Some((&self.cache, &self.scope, &self.thread_id)),
        );
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn caches_from_sse_and_backfills_tool_calls_and_messages_idempotently() {
        let cache = Arc::new(ReasoningCache::new());
        let ts = Arc::new(TurnStateStore::new());
        let cookies = Arc::new(ChatGptCookieStore::new());
        let enc1 = "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";
        let enc2 = "gAAAAABpKLMNuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq99";

        // Step 1 SSE: reasoning_1 -> commentary assistant msg -> function_call(call_1)
        let mut obs1 = ReasoningStreamObserver::new(
            "account:59".to_string(),
            "thr-1".to_string(),
            None,
            Some("text/event-stream"),
            cache.clone(),
            ts.clone(),
            cookies.clone(),
        );
        let sse1 = format!(
            "event: response.output_item.done\ndata: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_1\",\"type\":\"reasoning\",\"summary\":[{{\"type\":\"summary_text\",\"text\":\"plan\"}}],\"encrypted_content\":\"{enc1}\"}}}}\n\n\
             event: response.output_item.done\ndata: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{{\"type\":\"output_text\",\"text\":\"Checking file.\"}}]}}}}\n\n\
             event: response.output_item.done\ndata: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_1\",\"name\":\"read_file\",\"arguments\":\"{{}}\"}}}}\n\n"
        );
        obs1.observe_chunk(sse1.as_bytes());
        obs1.finish();

        // Case A: Stateless Chat client drops assistant commentary text and only replays tool_call + tool_output!
        let step2_dropped_msg = br#"{
            "model":"gpt-6.2-sol",
            "stream":true,
            "input":[
                {"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]},
                {"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"},
                {"id":"fco_1","type":"function_call_output","call_id":"call_1","output":"package main"}
            ]
        }"#;
        let (patched_a, cnt_a) = cache
            .backfill_request("account:59", "thr-1", step2_dropped_msg)
            .expect("should backfill before call_1");
        assert_eq!(cnt_a, 1);
        let doc_a: Value = serde_json::from_slice(&patched_a).unwrap();
        assert_eq!(doc_a["input"][1]["type"], "reasoning");
        assert_eq!(doc_a["input"][1]["encrypted_content"], enc1);
        assert!(doc_a["input"][1].get("id").is_none());
        assert_eq!(doc_a["input"][2]["type"], "function_call");

        // Case B: Stateless Chat client keeps BOTH assistant commentary text AND tool_call -> inserts once before assistant msg, NO duplicate before call_1!
        let step2_with_msg = br#"{
            "model":"gpt-6.2-sol",
            "stream":true,
            "input":[
                {"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]},
                {"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking file."}]},
                {"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"},
                {"id":"fco_1","type":"function_call_output","call_id":"call_1","output":"package main"}
            ]
        }"#;
        let (patched_b, cnt_b) = cache
            .backfill_request("account:59", "thr-1", step2_with_msg)
            .expect("should backfill before assistant msg");
        assert_eq!(cnt_b, 1);
        let doc_b: Value = serde_json::from_slice(&patched_b).unwrap();
        assert_eq!(doc_b["input"].as_array().unwrap().len(), 5);
        assert_eq!(doc_b["input"][1]["type"], "reasoning");
        assert_eq!(doc_b["input"][1]["encrypted_content"], enc1);
        assert_eq!(doc_b["input"][2]["role"], "assistant");
        assert_eq!(doc_b["input"][3]["type"], "function_call");

        // Idempotency: running backfill_request again on an already-populated `/v1/responses` payload returns None!
        assert!(cache
            .backfill_request("account:59", "thr-1", &patched_b)
            .is_none());

        // Strict account isolation: Account 76 never gets Account 59's Fernet token!
        assert!(cache
            .backfill_request("account:76", "thr-1", step2_dropped_msg)
            .is_none());

        // Step 2 SSE: final answer reasoning_2 -> final assistant message, replayed on Turn 2!
        let mut obs2 = ReasoningStreamObserver::new(
            "account:59".to_string(),
            "thr-1".to_string(),
            None,
            Some("text/event-stream"),
            cache.clone(),
            ts,
            cookies,
        );
        let sse2 = format!(
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_2\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{enc2}\"}}}}\n\
             data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"msg_2\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{{\"type\":\"output_text\",\"text\":\"All good.\"}}]}}}}\n"
        );
        obs2.observe_chunk(sse2.as_bytes());
        obs2.finish();

        let turn2 = br#"{
            "model":"gpt-6.2-sol",
            "stream":true,
            "input":[
                {"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]},
                {"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"},
                {"id":"fco_1","type":"function_call_output","call_id":"call_1","output":"package main"},
                {"type":"message","role":"assistant","content":[{"type":"output_text","text":"All good."}]},
                {"id":"msg_u2","type":"message","role":"user","content":[{"type":"input_text","text":"thanks"}]}
            ]
        }"#;
        let (patched_t2, cnt_t2) = cache
            .backfill_request("account:59", "thr-1", turn2)
            .expect("should backfill both step 1 and step 2 reasoning items");
        assert_eq!(cnt_t2, 2);
        let doc_t2: Value = serde_json::from_slice(&patched_t2).unwrap();
        assert_eq!(doc_t2["input"][1]["encrypted_content"], enc1);
        assert_eq!(doc_t2["input"][4]["encrypted_content"], enc2);
    }
}
