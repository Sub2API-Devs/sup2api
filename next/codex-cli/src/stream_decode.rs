//! Pure stateless stream decompression (`identity` / `gzip` / `zstd`), bounded SSE
//! line scanning, and encrypted reasoning anchor extraction.

use std::io::Write;

use flate2::write::GzDecoder;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};

use crate::scope::short_sha256_hex;

pub(crate) const MAX_STREAM_LINE_BUFFER_BYTES: usize = 32 * 1024 * 1024;

#[derive(Clone, Debug)]
pub(crate) struct CachedReasoningItem {
    pub enc_hash: String,
    pub item_id: Option<String>,
    pub item_value: Value,
}

#[derive(Clone, Debug, Default)]
pub(crate) struct CallReasoningBinding {
    pub pre_msg_fallback: Vec<CachedReasoningItem>,
    pub direct: Vec<CachedReasoningItem>,
}

pub(crate) enum AnchoredBindingEvent {
    Message {
        msg_hash: String,
        items: Vec<CachedReasoningItem>,
    },
    ToolCall {
        call_id: String,
        binding: CallReasoningBinding,
    },
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct AnchoredReasoningItem {
    pub anchor_kind: String,
    pub anchor: String,
    pub raw_json: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub item_id: Option<String>,
}

pub(crate) fn is_valid_openai_fernet(s: &str) -> bool {
    s.len() >= 64
        && s.starts_with("gAAAA")
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'+' | b'/' | b'='))
}

pub(crate) fn assistant_message_hash(item: &Value) -> Option<String> {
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

/// Scans `chunk` line-by-line for `\n`, bounding `line_buf` to `max_line_bytes`
/// without discarding subsequent valid lines that share a chunk with an
/// oversized line.
pub(crate) fn scan_bounded_sse_lines<F>(
    line_buf: &mut Vec<u8>,
    discarding_oversized_line: &mut bool,
    chunk: &[u8],
    max_line_bytes: usize,
    mut on_line: F,
) where
    F: FnMut(&[u8]) -> bool,
{
    let mut rem = chunk;
    while !rem.is_empty() {
        if *discarding_oversized_line {
            match rem.iter().position(|&b| b == b'\n') {
                Some(nl) => {
                    *discarding_oversized_line = false;
                    rem = &rem[nl + 1..];
                    continue;
                }
                None => return,
            }
        }

        match rem.iter().position(|&b| b == b'\n') {
            Some(nl) => {
                let segment = &rem[..nl];
                rem = &rem[nl + 1..];
                if line_buf.is_empty() {
                    if segment.len() <= max_line_bytes && on_line(segment) {
                        return;
                    }
                } else if line_buf.len() + segment.len() <= max_line_bytes {
                    line_buf.extend_from_slice(segment);
                    let stop = on_line(line_buf);
                    line_buf.clear();
                    if stop {
                        return;
                    }
                } else {
                    line_buf.clear();
                }
            }
            None => {
                if line_buf.len() + rem.len() <= max_line_bytes {
                    line_buf.extend_from_slice(rem);
                } else {
                    line_buf.clear();
                    *discarding_oversized_line = true;
                }
                return;
            }
        }
    }
}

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
    observed_ids: Vec<(String, String)>,
    emitted_id_hashes: Vec<String>,
    emitted_any_hashes: Vec<String>,
    emitted_enc_bindings: Vec<(String, Option<String>)>,
    items: Vec<AnchoredReasoningItem>,
}

impl ReasoningAnchorExtractor {
    fn note_emitted_item(&mut self, enc_hash: &str, item_id: &Option<String>) {
        if !self.emitted_any_hashes.iter().any(|h| h == enc_hash) {
            self.emitted_any_hashes.push(enc_hash.to_string());
        }
        if item_id.is_some() && !self.emitted_id_hashes.iter().any(|h| h == enc_hash) {
            self.emitted_id_hashes.push(enc_hash.to_string());
        }
    }

    fn record_incremental_binding(
        &mut self,
        out: &mut Vec<(String, Option<String>)>,
        enc_hash: &str,
        rs_id: Option<&str>,
    ) {
        let id_opt = rs_id
            .map(str::trim)
            .filter(|s| s.starts_with("rs_") && s.len() > 3)
            .map(str::to_string);
        let already_emitted = self
            .emitted_enc_bindings
            .iter()
            .any(|(h, id)| h == enc_hash && *id == id_opt);
        if !already_emitted {
            self.emitted_enc_bindings
                .push((enc_hash.to_string(), id_opt.clone()));
            out.push((enc_hash.to_string(), id_opt));
        }
    }

    fn observe_non_reasoning_encrypted_item(
        &mut self,
        item: &Value,
        new_bindings: &mut Vec<(String, Option<String>)>,
    ) {
        let tokens = collect_non_reasoning_encrypted_tokens(item);
        if tokens.is_empty() {
            return;
        }
        let bound_id = item
            .get("id")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .unwrap_or("1")
            .to_string();
        for enc in tokens {
            let enc_hash = short_sha256_hex(enc.as_bytes());
            self.record_incremental_binding(new_bindings, &enc_hash, None);
            if self.emitted_id_hashes.iter().any(|h| h == &enc_hash) {
                continue;
            }
            if let Ok(raw_json) = serde_json::to_string(&json!({ "encrypted_content": enc })) {
                let bound_opt = Some(bound_id.clone());
                self.note_emitted_item(&enc_hash, &bound_opt);
                self.items.push(AnchoredReasoningItem {
                    anchor_kind: "id_binding".to_string(),
                    anchor: enc_hash,
                    raw_json,
                    item_id: bound_opt,
                });
            }
        }
    }

    pub(crate) fn observe_output_item(&mut self, item: &Value) -> Option<AnchoredBindingEvent> {
        self.observe_output_item_with_bindings(item).0
    }

    pub(crate) fn observe_output_item_with_bindings(
        &mut self,
        item: &Value,
    ) -> (Option<AnchoredBindingEvent>, Vec<(String, Option<String>)>) {
        let mut new_bindings = Vec::new();
        let typ = item
            .get("type")
            .and_then(Value::as_str)
            .unwrap_or("")
            .trim();
        if typ != "reasoning" {
            self.observe_non_reasoning_encrypted_item(item, &mut new_bindings);
        }
        let anchor_ev = match typ {
            "reasoning" => {
                let Some(enc) = item
                    .get("encrypted_content")
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| is_valid_openai_fernet(s))
                else {
                    return (None, new_bindings);
                };
                let item_id = item
                    .get("id")
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| s.starts_with("rs_") && s.len() > 3)
                    .map(str::to_string);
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
                let enc_hash = short_sha256_hex(enc.as_bytes());
                self.record_incremental_binding(&mut new_bindings, &enc_hash, item_id.as_deref());
                if let Some(ref id) = item_id {
                    if let Some(existing) =
                        self.observed_ids.iter_mut().find(|(h, _)| h == &enc_hash)
                    {
                        existing.1 = id.clone();
                    } else {
                        self.observed_ids.push((enc_hash.clone(), id.clone()));
                    }
                }
                self.pending_direct.push(CachedReasoningItem {
                    enc_hash,
                    item_id,
                    item_value: clean_item,
                });
                None
            }
            "" | "message" => {
                let role = item
                    .get("role")
                    .and_then(Value::as_str)
                    .unwrap_or("")
                    .trim();
                if !role.eq_ignore_ascii_case("assistant") || self.pending_direct.is_empty() {
                    return (None, new_bindings);
                }
                let Some(mhash) = assistant_message_hash(item) else {
                    return (None, new_bindings);
                };
                let captured = std::mem::take(&mut self.pending_direct);
                for c in &captured {
                    if let Ok(raw_json) = serde_json::to_string(&c.item_value) {
                        self.note_emitted_item(&c.enc_hash, &c.item_id);
                        self.items.push(AnchoredReasoningItem {
                            anchor_kind: "msg_hash".to_string(),
                            anchor: mhash.clone(),
                            raw_json,
                            item_id: c.item_id.clone(),
                        });
                    }
                }
                self.pre_call_fallback = captured.clone();
                Some(AnchoredBindingEvent::Message {
                    msg_hash: mhash,
                    items: captured,
                })
            }
            "function_call" | "custom_tool_call" => {
                let Some(call_id) = item
                    .get("call_id")
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                else {
                    return (None, new_bindings);
                };
                let direct = std::mem::take(&mut self.pending_direct);
                let pre_msg_fallback = std::mem::take(&mut self.pre_call_fallback);
                for c in &pre_msg_fallback {
                    if let Ok(raw_json) = serde_json::to_string(&c.item_value) {
                        self.note_emitted_item(&c.enc_hash, &c.item_id);
                        self.items.push(AnchoredReasoningItem {
                            anchor_kind: "pre_msg_fallback".to_string(),
                            anchor: call_id.to_string(),
                            raw_json,
                            item_id: c.item_id.clone(),
                        });
                    }
                }
                for c in &direct {
                    if let Ok(raw_json) = serde_json::to_string(&c.item_value) {
                        self.note_emitted_item(&c.enc_hash, &c.item_id);
                        self.items.push(AnchoredReasoningItem {
                            anchor_kind: "call_id".to_string(),
                            anchor: call_id.to_string(),
                            raw_json,
                            item_id: c.item_id.clone(),
                        });
                    }
                }
                if direct.is_empty() && pre_msg_fallback.is_empty() {
                    return (None, new_bindings);
                }
                Some(AnchoredBindingEvent::ToolCall {
                    call_id: call_id.to_string(),
                    binding: CallReasoningBinding {
                        pre_msg_fallback,
                        direct,
                    },
                })
            }
            _ => None,
        };
        (anchor_ev, new_bindings)
    }

    pub(crate) fn into_items(mut self) -> Vec<AnchoredReasoningItem> {
        for (enc_hash, id) in std::mem::take(&mut self.observed_ids) {
            if !self.emitted_id_hashes.iter().any(|h| h == &enc_hash) {
                let item_id = Some(id);
                self.note_emitted_item(&enc_hash, &item_id);
                self.items.push(AnchoredReasoningItem {
                    anchor_kind: "id_binding".to_string(),
                    anchor: enc_hash,
                    raw_json: String::new(),
                    item_id,
                });
            }
        }
        for c in std::mem::take(&mut self.pending_direct) {
            if !self.emitted_any_hashes.iter().any(|h| h == &c.enc_hash) {
                self.note_emitted_item(&c.enc_hash, &c.item_id);
                self.items.push(AnchoredReasoningItem {
                    anchor_kind: "id_binding".to_string(),
                    anchor: c.enc_hash,
                    raw_json: String::new(),
                    item_id: c.item_id,
                });
            }
        }
        self.items
    }
}

fn push_unique_fernet(out: &mut Vec<String>, candidate: Option<&str>) {
    let Some(trimmed) = candidate
        .map(str::trim)
        .filter(|s| is_valid_openai_fernet(s))
    else {
        return;
    };
    if !out.iter().any(|existing| existing == trimmed) {
        out.push(trimmed.to_string());
    }
}

fn collect_non_reasoning_encrypted_tokens(item: &Value) -> Vec<String> {
    let mut tokens = Vec::new();
    push_unique_fernet(
        &mut tokens,
        item.get("encrypted_content").and_then(Value::as_str),
    );
    for field in ["content", "output", "content_items"] {
        if let Some(parts) = item.get(field).and_then(Value::as_array) {
            for part in parts {
                push_unique_fernet(
                    &mut tokens,
                    part.get("encrypted_content").and_then(Value::as_str),
                );
            }
        }
    }
    match item.get("encrypted_function_args") {
        Some(Value::String(s)) => push_unique_fernet(&mut tokens, Some(s.as_str())),
        Some(Value::Object(map)) => {
            for val in map.values() {
                push_unique_fernet(&mut tokens, val.as_str());
            }
        }
        Some(Value::Array(names)) if !names.is_empty() => {
            let parsed_args: Option<Value>;
            let args_obj = match item.get("arguments") {
                Some(Value::Object(map)) => Some(map),
                Some(Value::String(raw)) => {
                    parsed_args = serde_json::from_str::<Value>(raw.trim()).ok();
                    parsed_args.as_ref().and_then(Value::as_object)
                }
                _ => None,
            };
            for raw_name in names.iter().filter_map(Value::as_str) {
                let name = raw_name.trim();
                if is_valid_openai_fernet(name) {
                    push_unique_fernet(&mut tokens, Some(name));
                } else if let Some(map) = args_obj {
                    push_unique_fernet(&mut tokens, map.get(name).and_then(Value::as_str));
                }
            }
        }
        _ => {}
    }
    tokens
}
