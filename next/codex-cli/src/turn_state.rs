use std::collections::HashMap;
use std::sync::RwLock;
use std::time::{Duration, Instant};

use http::{HeaderMap, HeaderValue};
use serde::de::IgnoredAny;
use serde::Deserialize;
use serde_json::Value;
use url::Url;

pub const X_CODEX_TURN_STATE_HEADER: &str = "x-codex-turn-state";
pub const THREAD_ID_HEADER: &str = "thread-id";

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

fn strip_delimited_span(raw: &str, open_tag: &str, close_tag: &str) -> String {
    if !raw.contains(open_tag) {
        return raw.to_string();
    }
    let mut out = String::with_capacity(raw.len());
    let mut rest = raw;
    while let Some(start) = rest.find(open_tag) {
        out.push_str(&rest[..start]);
        let after_open = &rest[start + open_tag.len()..];
        if let Some(end) = after_open.find(close_tag) {
            rest = &after_open[end + close_tag.len()..];
        } else {
            out.push_str(&rest[start..]);
            return out;
        }
    }
    out.push_str(rest);
    out
}

fn strip_all_synthetic_spans(raw: &str) -> String {
    let mut s = strip_delimited_span(raw, "<system-reminder>", "</system-reminder>");
    s = strip_delimited_span(&s, "<local-command-caveat>", "</local-command-caveat>");
    s = strip_delimited_span(&s, "<environment_context>", "</environment_context>");
    s = strip_delimited_span(&s, "<time_reminder>", "</time_reminder>");
    s = strip_delimited_span(&s, "<turn_aborted>", "</turn_aborted>");
    s = strip_delimited_span(&s, "<INSTRUCTIONS>", "</INSTRUCTIONS>");
    s
}

pub(crate) fn is_synthetic_user_context_text(raw: &str) -> bool {
    let t = raw.trim();
    if t.is_empty() {
        return false;
    }
    if (t.starts_with("<environment_context>") && !t.contains("</environment_context>"))
        || (t.starts_with("<time_reminder>") && !t.contains("</time_reminder>"))
        || (t.starts_with("<turn_aborted>") && !t.contains("</turn_aborted>"))
    {
        return true;
    }
    if t.contains("<system-reminder>")
        || t.contains("<local-command-caveat>")
        || t.contains("<environment_context>")
        || t.contains("<time_reminder>")
        || t.contains("<turn_aborted>")
        || t.contains("<INSTRUCTIONS>")
    {
        return strip_all_synthetic_spans(t).trim().is_empty();
    }
    false
}

fn content_is_purely_synthetic(content: Option<&Value>) -> bool {
    match content {
        Some(Value::String(s)) => is_synthetic_user_context_text(s),
        Some(Value::Array(parts)) => {
            if parts.is_empty() {
                return false;
            }
            let mut saw_synthetic = false;
            for p in parts {
                if let Some(t) = p.get("text").and_then(Value::as_str) {
                    let trimmed = t.trim();
                    if trimmed.is_empty() {
                        continue;
                    }
                    if is_synthetic_user_context_text(trimmed) {
                        saw_synthetic = true;
                    } else {
                        return false;
                    }
                } else if let Some(pt) = p.get("type").and_then(Value::as_str) {
                    if !pt.is_empty() && pt != "input_text" && pt != "text" {
                        return false;
                    }
                }
            }
            saw_synthetic
        }
        _ => false,
    }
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
            if content_is_purely_synthetic(item.content.as_ref()) {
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
            // Starting a fresh user turn: clear any previous turn's routing token
            // so a stale token is never replayed across user turns.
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
            // Evict sticky turn-state on any upstream error (`529`, `5xx`, `429`, `4xx`)
            // so retries and subsequent tool continuations never stay pinned to an
            // overloaded or failed backend worker replica.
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
            // Continuation responses often omit a new `x-codex-turn-state` header when
            // the client already supplied the active token; refresh its TTL in-place.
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

    #[test]
    fn store_replays_within_same_turn_and_isolates_accounts_and_next_turns() {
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
            .is_none());
        store.record_from_response("account:1", "thr-1", &s1, 200, &resp_headers);

        // Tool continuation on same account & thread gets cached token.
        let s1_cont = TurnScan {
            user_anchor: "2:2:msg_input_u1".to_string(),
            is_tool_continuation: true,
        };
        assert_eq!(
            store
                .resolve_for_request("account:1", "thr-1", &s1_cont)
                .unwrap()
                .to_str()
                .unwrap(),
            "ts-acc1-t1"
        );

        // Different account scope never sees Account 1's token.
        assert!(store
            .resolve_for_request("account:2", "thr-1", &s1_cont)
            .is_none());

        // Next user turn clears Turn 1's token and does not replay it.
        let s2 = TurnScan {
            user_anchor: "3:5:msg_input_u2".to_string(),
            is_tool_continuation: false,
        };
        assert!(store
            .resolve_for_request("account:1", "thr-1", &s2)
            .is_none());
        assert!(store
            .resolve_for_request("account:1", "thr-1", &s1_cont)
            .is_none());

        // 529 / 5xx overload on continuation evicts cached turn-state so retry hits a healthy worker!
        store.record_from_response("account:1", "thr-1", &s2, 200, &resp_headers);
        let s2_cont = TurnScan {
            user_anchor: "3:5:msg_input_u2".to_string(),
            is_tool_continuation: true,
        };
        assert!(store
            .resolve_for_request("account:1", "thr-1", &s2_cont)
            .is_some());
        store.record_from_response("account:1", "thr-1", &s2_cont, 529, &HeaderMap::new());
        assert!(store
            .resolve_for_request("account:1", "thr-1", &s2_cont)
            .is_none());
    }
}
