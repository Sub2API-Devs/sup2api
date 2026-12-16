use std::time::Duration;

use http::{HeaderMap, HeaderValue};
use serde::de::IgnoredAny;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use url::Url;

use crate::state_backend::{self, SharedBackend, StateBackend, StateError, StateResult};

pub const X_CODEX_TURN_STATE_HEADER: &str = "x-codex-turn-state";
pub const THREAD_ID_HEADER: &str = "thread-id";

const TURN_STATE_TTL: Duration = Duration::from_secs(30 * 60);

#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct TurnScan {
    pub user_anchor: String,
    pub is_tool_continuation: bool,
}

#[derive(Deserialize)]
struct ResponsesScanEnvelope {
    #[serde(default)]
    input: Option<ScanInputField>,
}

#[derive(Deserialize)]
#[serde(untagged)]
enum ScanInputField {
    Items(Vec<ScanInputItem>),
    Other(IgnoredAny),
}

#[derive(Deserialize)]
struct ScanInputItem {
    #[serde(default, rename = "type")]
    item_type: Option<String>,
    #[serde(default)]
    role: Option<String>,
    #[serde(default)]
    id: Option<String>,
    #[serde(default)]
    content: Option<Value>,
}

fn is_continuation_item_type(item_type: &str) -> bool {
    let t = item_type.trim();
    t.ends_with("_output")
        || t.eq_ignore_ascii_case("mcp_approval_response")
        || t.eq_ignore_ascii_case("compaction")
        || t.eq_ignore_ascii_case("compaction_summary")
}

fn extract_scan_message_text(content: Option<&Value>) -> String {
    match content {
        Some(Value::String(s)) => s.clone(),
        Some(Value::Array(parts)) => {
            let mut out = String::new();
            for p in parts {
                if let Some(t) = p.get("text").and_then(Value::as_str) {
                    out.push_str(t);
                    if out.len() >= 512 {
                        break;
                    }
                }
            }
            out
        }
        _ => String::new(),
    }
}

pub(crate) fn is_synthetic_user_context_text(raw: &str) -> bool {
    let t = raw.trim();
    if t.is_empty() {
        return false;
    }
    t.starts_with("<environment_context>")
        || t.starts_with("<time_reminder>")
        || t.starts_with("<turn_aborted>")
        || (t.starts_with("<system-reminder>") && t.ends_with("</system-reminder>"))
}

/// Scans an uncompressed `/backend-api/codex/responses` JSON payload, ignoring
/// synthetic context-injection `user` items (`<environment_context>`, `<time_reminder>`,
/// `<turn_aborted>`, standalone `<system-reminder>...</system-reminder>`), and returns
/// the active real user-turn anchor plus whether the request continues that user turn
/// with tool outputs or compaction items.
pub(crate) fn scan_responses_turn(body: &[u8]) -> Option<TurnScan> {
    if body.is_empty() {
        return None;
    }
    let env: ResponsesScanEnvelope = serde_json::from_slice(body).ok()?;
    let ScanInputField::Items(items) = env.input? else {
        return None;
    };
    if items.is_empty() {
        return None;
    }

    let mut user_count = 0usize;
    let mut last_user_idx: Option<usize> = None;
    let mut last_user_id = String::new();

    for (idx, item) in items.iter().enumerate() {
        let typ = item.item_type.as_deref().unwrap_or("").trim();
        let is_msg = typ.is_empty() || typ == "message";
        if is_msg
            && item
                .role
                .as_deref()
                .is_some_and(|r| r.trim().eq_ignore_ascii_case("user"))
        {
            let sample = extract_scan_message_text(item.content.as_ref());
            if is_synthetic_user_context_text(&sample) {
                continue;
            }
            user_count += 1;
            last_user_idx = Some(idx);
            last_user_id.clear();
            if let Some(id) = item.id.as_deref().map(str::trim).filter(|s| !s.is_empty()) {
                last_user_id.push_str(id);
            }
        }
    }

    let u_idx = last_user_idx?;
    let has_continuation_after_last_user = items[u_idx + 1..].iter().any(|item| {
        item.item_type
            .as_deref()
            .is_some_and(is_continuation_item_type)
    });

    Some(TurnScan {
        user_anchor: format!("{user_count}:{u_idx}:{last_user_id}"),
        is_tool_continuation: has_continuation_after_last_user,
    })
}

pub(crate) fn is_codex_responses_endpoint(url: &Url) -> bool {
    url.path()
        .trim_end_matches('/')
        .ends_with("/backend-api/codex/responses")
}

/// Per-account, per-thread sticky turn-state store matching `ModelClientSession`
/// in `codex-rs/core/src/client.rs`: replays `x-codex-turn-state` strictly across
/// tool-output continuations of the same user turn on the same account scope, and
/// discards it as soon as a new user turn begins.
///
/// Entries are shared across nodes (`ts:{sha256(scope)}:{sha256(thread)}`,
/// 30 minutes, last writer wins), so a continuation landing on another node
/// still replays the token.
pub struct TurnStateStore {
    backend: SharedBackend,
}

#[derive(Serialize, Deserialize)]
struct TurnStateEntry {
    #[serde(rename = "a")]
    user_anchor: String,
    #[serde(rename = "t")]
    token: String,
}

impl Default for TurnStateStore {
    fn default() -> Self {
        Self::new()
    }
}

/// The shared key of `thread_id`'s entry (None: nothing to read).
pub(crate) fn entry_key(scope: &str, thread_id: &str) -> Option<String> {
    let thread_id = thread_id.trim();
    if scope.is_empty() || thread_id.is_empty() {
        return None;
    }
    Some(format!(
        "{}:{}",
        state_backend::scoped_key("ts", scope),
        state_backend::sha_hex(thread_id)
    ))
}

impl TurnStateStore {
    /// Entries in this process only (standalone CLI, tests).
    pub fn new() -> Self {
        Self::with_backend(state_backend::memory())
    }

    pub fn with_backend(backend: SharedBackend) -> Self {
        Self { backend }
    }

    async fn load(&self, key: &str) -> StateResult<Option<TurnStateEntry>> {
        Self::load_via(&*self.backend, key).await
    }

    async fn load_via(be: &dyn StateBackend, key: &str) -> StateResult<Option<TurnStateEntry>> {
        Ok(state_backend::get(be, key)
            .await?
            .and_then(|b| serde_json::from_slice(&b).ok()))
    }

    async fn save(&self, key: &str, entry: &TurnStateEntry) -> StateResult<()> {
        let bytes =
            serde_json::to_vec(entry).map_err(|_| StateError("encode turn state".into()))?;
        self.backend.set(key, bytes, Some(TURN_STATE_TTL)).await
    }

    /// The token to replay on this request. Fails when the store cannot be
    /// read (the request must not go out unpinned by mistake).
    #[cfg(test)]
    pub(crate) async fn resolve_for_request(
        &self,
        scope: &str,
        thread_id: &str,
        scan: &TurnScan,
    ) -> StateResult<Option<HeaderValue>> {
        Self::resolve_via(&*self.backend, scope, thread_id, scan).await
    }

    /// `resolve_for_request` through `be` (a request's prefetched view).
    pub(crate) async fn resolve_via(
        be: &dyn StateBackend,
        scope: &str,
        thread_id: &str,
        scan: &TurnScan,
    ) -> StateResult<Option<HeaderValue>> {
        let Some(key) = entry_key(scope, thread_id) else {
            return Ok(None);
        };
        let entry = Self::load_via(be, &key).await?;

        if !scan.is_tool_continuation {
            // Starting a fresh user turn: clear any previous turn's routing token
            // so a stale token is never replayed across user turns.
            if entry.is_some_and(|e| e.user_anchor != scan.user_anchor) {
                be.delete(&[key]).await?;
            }
            return Ok(None);
        }

        Ok(entry
            .filter(|e| e.user_anchor == scan.user_anchor)
            .and_then(|e| HeaderValue::from_str(&e.token).ok()))
    }

    pub async fn evict(&self, scope: &str, thread_id: &str) {
        let Some(key) = entry_key(scope, thread_id) else {
            return;
        };
        if let Err(e) = self.backend.delete(&[key]).await {
            state_backend::warn_limited("turn state not saved", &e);
        }
    }

    pub(crate) async fn record_from_response(
        &self,
        scope: &str,
        thread_id: &str,
        scan: &TurnScan,
        status: u16,
        resp_headers: &HeaderMap,
    ) {
        let Some(key) = entry_key(scope, thread_id) else {
            return;
        };
        if let Err(e) = self.record(key, scan, status, resp_headers).await {
            state_backend::warn_limited("turn state not saved", &e);
        }
    }

    async fn record(
        &self,
        key: String,
        scan: &TurnScan,
        status: u16,
        resp_headers: &HeaderMap,
    ) -> StateResult<()> {
        if !(200..300).contains(&status) {
            // Evict sticky turn-state on any upstream error (`529`, `5xx`, `429`, `4xx`)
            // so retries and subsequent tool continuations never stay pinned to an
            // overloaded or failed backend worker replica.
            return self.backend.delete(&[key]).await;
        }

        let Some(raw_val) = resp_headers
            .get(X_CODEX_TURN_STATE_HEADER)
            .and_then(|v| v.to_str().ok())
            .map(str::trim)
            .filter(|s| !s.is_empty())
        else {
            // Continuation responses often omit a new `x-codex-turn-state` header when
            // the client already supplied the active token; refresh its TTL in-place.
            return match self.load(&key).await? {
                Some(existing) if existing.user_anchor == scan.user_anchor => {
                    self.save(&key, &existing).await
                }
                _ => Ok(()),
            };
        };
        if HeaderValue::from_str(raw_val).is_err() {
            return Ok(());
        }
        self.save(
            &key,
            &TurnStateEntry {
                user_anchor: scan.user_anchor.clone(),
                token: raw_val.to_string(),
            },
        )
        .await
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn scan_distinguishes_initial_user_turn_from_tool_continuation_and_next_turn() {
        let turn1_step1 = br#"{
            "model":"gpt-6.2-sol",
            "input":[
                {"id":"msg_dev","type":"message","role":"developer","content":[{"type":"input_text","text":"sys"}]},
                {"id":"msg_input_env","type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>"}]},
                {"id":"msg_input_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]}
            ]
        }"#;
        let s1 = scan_responses_turn(turn1_step1).unwrap();
        assert_eq!(s1.user_anchor, "1:2:msg_input_u1");
        assert!(!s1.is_tool_continuation);

        // Tool continuation within Turn 1 (even with trailing developer reminder or synthetic `<time_reminder>` user block)
        // keeps anchor and marks continuation!
        let turn1_step2 = br#"{
            "model":"gpt-6.2-sol",
            "input":[
                {"id":"msg_dev","type":"message","role":"developer","content":[{"type":"input_text","text":"sys"}]},
                {"id":"msg_input_env","type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>"}]},
                {"id":"msg_input_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]},
                {"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"},
                {"type":"function_call_output","call_id":"call_1","output":"package main"},
                {"id":"msg_time","type":"message","role":"user","content":[{"type":"input_text","text":"<time_reminder>2026-12-09</time_reminder>"}]},
                {"id":"msg_rem","type":"message","role":"developer","content":[{"type":"input_text","text":"reminder"}]}
            ]
        }"#;
        let s2 = scan_responses_turn(turn1_step2).unwrap();
        assert_eq!(s2.user_anchor, s1.user_anchor);
        assert!(s2.is_tool_continuation);

        // Compaction continuation within Turn 1 also preserves `is_tool_continuation = true`.
        let turn1_compacted = br#"{
            "model":"gpt-6.2-sol",
            "input":[
                {"id":"msg_input_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]},
                {"type":"compaction","encrypted_content":"gAAAAABo..."}
            ]
        }"#;
        let s_comp = scan_responses_turn(turn1_compacted).unwrap();
        assert!(s_comp.is_tool_continuation);

        // Turn 2 with a new real user message changes anchor and resets is_tool_continuation to false.
        let turn2_step1 = br#"{
            "model":"gpt-6.2-sol",
            "input":[
                {"id":"msg_dev","type":"message","role":"developer","content":[{"type":"input_text","text":"sys"}]},
                {"id":"msg_input_env","type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>"}]},
                {"id":"msg_input_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]},
                {"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"},
                {"type":"function_call_output","call_id":"call_1","output":"package main"},
                {"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]},
                {"id":"msg_input_u2","type":"message","role":"user","content":[{"type":"input_text","text":"now run tests"}]}
            ]
        }"#;
        let s3 = scan_responses_turn(turn2_step1).unwrap();
        assert_eq!(s3.user_anchor, "2:6:msg_input_u2");
        assert!(!s3.is_tool_continuation);
    }

    #[tokio::test]
    async fn store_replays_within_same_turn_and_isolates_accounts_and_next_turns() {
        let store = TurnStateStore::new();
        let mut resp_headers = HeaderMap::new();
        resp_headers.insert(
            X_CODEX_TURN_STATE_HEADER,
            HeaderValue::from_static("ts-acc1-t1"),
        );

        let s1 = TurnScan {
            user_anchor: "2:2:msg_input_u1".to_string(),
            is_tool_continuation: false,
        };
        assert!(store
            .resolve_for_request("account:1", "thr-1", &s1)
            .await
            .unwrap()
            .is_none());
        store
            .record_from_response("account:1", "thr-1", &s1, 200, &resp_headers)
            .await;

        // Tool continuation on same account & thread gets cached token.
        let s1_cont = TurnScan {
            user_anchor: "2:2:msg_input_u1".to_string(),
            is_tool_continuation: true,
        };
        assert_eq!(
            store
                .resolve_for_request("account:1", "thr-1", &s1_cont)
                .await
                .unwrap()
                .unwrap()
                .to_str()
                .unwrap(),
            "ts-acc1-t1"
        );

        // Different account scope never sees Account 1's token.
        assert!(store
            .resolve_for_request("account:2", "thr-1", &s1_cont)
            .await
            .unwrap()
            .is_none());

        // Next user turn clears Turn 1's token and does not replay it.
        let s2 = TurnScan {
            user_anchor: "3:5:msg_input_u2".to_string(),
            is_tool_continuation: false,
        };
        assert!(store
            .resolve_for_request("account:1", "thr-1", &s2)
            .await
            .unwrap()
            .is_none());
        assert!(store
            .resolve_for_request("account:1", "thr-1", &s1_cont)
            .await
            .unwrap()
            .is_none());

        // 529 / 5xx overload on continuation evicts cached turn-state so retry hits a healthy worker!
        store
            .record_from_response("account:1", "thr-1", &s2, 200, &resp_headers)
            .await;
        let s2_cont = TurnScan {
            user_anchor: "3:5:msg_input_u2".to_string(),
            is_tool_continuation: true,
        };
        assert!(store
            .resolve_for_request("account:1", "thr-1", &s2_cont)
            .await
            .unwrap()
            .is_some());
        store
            .record_from_response("account:1", "thr-1", &s2_cont, 529, &HeaderMap::new())
            .await;
        assert!(store
            .resolve_for_request("account:1", "thr-1", &s2_cont)
            .await
            .unwrap()
            .is_none());
    }

    #[tokio::test]
    async fn turn_state_recorded_on_one_node_is_replayed_on_another() {
        let shared = state_backend::memory();
        let (a, b) = (
            TurnStateStore::with_backend(shared.clone()),
            TurnStateStore::with_backend(shared.clone()),
        );
        let mut resp = HeaderMap::new();
        resp.insert(X_CODEX_TURN_STATE_HEADER, HeaderValue::from_static("ts-a"));
        let turn = TurnScan {
            user_anchor: "1:0:u1".into(),
            is_tool_continuation: false,
        };
        let cont = TurnScan {
            is_tool_continuation: true,
            ..turn.clone()
        };
        a.record_from_response("account:1", "thr", &turn, 200, &resp)
            .await;
        assert_eq!(
            b.resolve_for_request("account:1", "thr", &cont)
                .await
                .unwrap()
                .unwrap(),
            "ts-a"
        );
        // A new user turn on node B clears it for node A too.
        let next = TurnScan {
            user_anchor: "2:2:u2".into(),
            is_tool_continuation: false,
        };
        assert!(b
            .resolve_for_request("account:1", "thr", &next)
            .await
            .unwrap()
            .is_none());
        assert!(a
            .resolve_for_request("account:1", "thr", &cont)
            .await
            .unwrap()
            .is_none());
        let down = TurnStateStore::with_backend(std::sync::Arc::new(state_backend::DownBackend));
        assert!(down
            .resolve_for_request("account:1", "thr", &cont)
            .await
            .is_err());
    }
}
