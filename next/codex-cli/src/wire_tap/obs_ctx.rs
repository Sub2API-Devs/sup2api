//! Loopback correlation context (`x-sub2api-codex-obs-ctx` and `__sub2api_obs_ctx`).

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

use crate::client_metadata_shuffle::OBS_CTX_METADATA_KEY;
use crate::http_client::HttpRequestSpec;
use crate::scope::proxy_fingerprint;

pub const OBS_CTX_HEADER: &str = "x-sub2api-codex-obs-ctx";

fn clean_opt_str(opt: Option<String>) -> Option<String> {
    opt.map(|s| s.trim().to_string()).filter(|s| !s.is_empty())
}

fn parse_account_id_from_scope(cookie_scope: Option<&str>) -> Option<i64> {
    let raw = cookie_scope?.trim();
    let id_str = raw
        .strip_prefix("account:")
        .or_else(|| raw.strip_prefix("acct:"))?
        .trim();
    id_str.parse::<i64>().ok().filter(|&id| id > 0)
}

fn find_spec_header<'a>(headers: &'a [(String, String)], name: &str) -> Option<&'a str> {
    headers
        .iter()
        .find(|(k, _)| k.trim().eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
        .filter(|v| !v.is_empty())
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct ObsCtx {
    #[serde(default)]
    pub account_id: i64,
    #[serde(default)]
    pub proxy_fp: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub thread_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub logical_thread_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub turn_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub request_kind: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub ws_pending_key: String,
}

#[derive(Debug, Default, Deserialize)]
struct FrameObsOverride {
    #[serde(default)]
    thread_id: Option<String>,
    #[serde(default)]
    logical_thread_id: Option<String>,
    #[serde(default)]
    turn_id: Option<String>,
    #[serde(default)]
    request_kind: Option<String>,
}

impl ObsCtx {
    /// Extracts observation correlation metadata from `x-sub2api-codex-obs-ctx`,
    /// falling back to `spec.cookie_scope` (`"account:<id>"`) and `spec.proxy`
    /// fingerprint when the header is omitted or partial.
    pub fn from_spec(spec: &HttpRequestSpec) -> Self {
        let mut ctx = find_spec_header(&spec.headers, OBS_CTX_HEADER)
            .and_then(|raw| serde_json::from_str::<ObsCtx>(raw).ok())
            .unwrap_or_default();

        if ctx.account_id <= 0 {
            if let Some(id) = parse_account_id_from_scope(spec.cookie_scope.as_deref()) {
                ctx.account_id = id;
            }
        }
        ctx.proxy_fp = ctx.proxy_fp.trim().to_string();
        if ctx.proxy_fp.is_empty() {
            ctx.proxy_fp = proxy_fingerprint(spec.proxy.as_deref());
        }
        ctx.thread_id = clean_opt_str(ctx.thread_id)
            .or_else(|| find_spec_header(&spec.headers, "thread-id").map(ToString::to_string));
        ctx.logical_thread_id = clean_opt_str(ctx.logical_thread_id);
        ctx.turn_id = clean_opt_str(ctx.turn_id);
        ctx.request_kind = clean_opt_str(ctx.request_kind);
        ctx.ws_pending_key = ctx.ws_pending_key.trim().to_string();
        ctx
    }

    /// Resolves per-frame correlation context for a WebSocket `response.create`
    /// message, overriding `(thread_id, turn_id, request_kind)` from
    /// `client_metadata["__sub2api_obs_ctx"]` when present.
    pub fn for_ws_frame(
        &self,
        client_metadata: Option<&Map<String, Value>>,
        is_first_frame: bool,
        is_prewarm: bool,
    ) -> Self {
        let cm_str = |k: &str| -> Option<String> {
            client_metadata
                .and_then(|m| m.get(k))
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string)
        };
        let tm_val = client_metadata
            .and_then(|m| m.get("x-codex-turn-metadata"))
            .and_then(Value::as_str)
            .and_then(|s| serde_json::from_str::<Value>(s).ok());
        let tm_str = |k: &str| -> Option<String> {
            tm_val
                .as_ref()
                .and_then(|v| v.get(k))
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string)
        };

        if let Some(raw_override) = cm_str(OBS_CTX_METADATA_KEY) {
            if let Ok(ov) = serde_json::from_str::<FrameObsOverride>(&raw_override) {
                return Self {
                    account_id: self.account_id,
                    proxy_fp: self.proxy_fp.clone(),
                    thread_id: clean_opt_str(ov.thread_id)
                        .or_else(|| cm_str("thread_id"))
                        .or_else(|| tm_str("thread_id"))
                        .or_else(|| self.thread_id.clone()),
                    logical_thread_id: clean_opt_str(ov.logical_thread_id)
                        .or_else(|| self.logical_thread_id.clone()),
                    turn_id: clean_opt_str(ov.turn_id),
                    request_kind: clean_opt_str(ov.request_kind).or_else(|| {
                        if is_prewarm {
                            Some("prewarm".to_string())
                        } else {
                            None
                        }
                    }),
                    ws_pending_key: String::new(),
                };
            }
        }

        let thread_id = cm_str("thread_id")
            .or_else(|| tm_str("thread_id"))
            .or_else(|| self.thread_id.clone());
        let turn_id = if is_prewarm {
            None
        } else {
            cm_str("turn_id")
                .or_else(|| tm_str("turn_id"))
                .or_else(|| is_first_frame.then(|| self.turn_id.clone()).flatten())
        };
        let request_kind = if is_prewarm {
            Some("prewarm".to_string())
        } else {
            tm_str("request_kind")
                .or_else(|| is_first_frame.then(|| self.request_kind.clone()).flatten())
                .or_else(|| Some("turn".to_string()))
        };

        Self {
            account_id: self.account_id,
            proxy_fp: self.proxy_fp.clone(),
            thread_id,
            logical_thread_id: self.logical_thread_id.clone(),
            turn_id,
            request_kind,
            ws_pending_key: String::new(),
        }
    }
}
