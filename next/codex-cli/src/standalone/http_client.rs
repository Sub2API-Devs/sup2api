//! Stateful HTTP client wrapper for standalone CLI subcommands (`login`, `test`,
//! `quota`, `reset-credits`, `responses`, `gateway`, `request`).
//!
//! Wraps the pure stateless [`CodexHttpPool`] with standalone-only caches
//! (`ChatGptCookieStore`, `TurnStateStore`, `ReasoningCache`, `SessionPool`).

use std::borrow::Cow;
use std::io::{Cursor, Read};
use std::sync::Arc;

use bytes::Bytes;
use flate2::read::MultiGzDecoder;
use http::{header, HeaderMap, HeaderName, HeaderValue};
use url::Url;

use super::cookies::ChatGptCookieStore;
use super::reasoning_cache::{ReasoningCache, ReasoningStreamObserver};
use super::session_pool::{SessionPool, SessionPoolConfig};
use super::turn_state::{
    is_codex_responses_endpoint, scan_responses_turn, TurnScan, TurnStateStore, THREAD_ID_HEADER,
    X_CODEX_TURN_STATE_HEADER,
};
use crate::client_metadata_shuffle::http_client_metadata_in_hashmap_order;
use crate::http_client::{
    compress_zstd_for_url, normalize_proxy_url, CodexHttpPool, HttpRequestSpec,
};
use crate::scope::resolve_account_scope;

pub struct StandaloneHttpClient {
    pool: CodexHttpPool,
    cookies: Arc<ChatGptCookieStore>,
    turn_states: Arc<TurnStateStore>,
    reasoning_cache: Arc<ReasoningCache>,
    session_pool: Arc<SessionPool>,
}

impl StandaloneHttpClient {
    pub fn new(cookies: Arc<ChatGptCookieStore>) -> Self {
        Self {
            pool: CodexHttpPool::new(),
            cookies,
            turn_states: Arc::new(TurnStateStore::new()),
            reasoning_cache: Arc::new(ReasoningCache::new()),
            session_pool: Arc::new(SessionPool::new()),
        }
    }

    pub fn maybe_stream_observer(
        &self,
        spec: &HttpRequestSpec,
        resp: &reqwest::Response,
    ) -> Option<ReasoningStreamObserver> {
        if spec.from_bridge || spec.ephemeral || !spec.method.trim().eq_ignore_ascii_case("POST") {
            return None;
        }
        let parsed_url = Url::parse(&spec.url).ok()?;
        if !is_codex_responses_endpoint(&parsed_url) || !resp.status().is_success() {
            return None;
        }
        let thread_id = spec
            .headers
            .iter()
            .find(|(k, _)| k.trim().eq_ignore_ascii_case(THREAD_ID_HEADER))
            .map(|(_, v)| v.trim().to_string())
            .filter(|s| !s.is_empty())?;
        let proxy = normalized_proxy_opt(spec);
        let scope = resolve_account_scope(
            spec.cookie_scope.as_deref(),
            proxy.as_deref(),
            &spec.headers,
        );
        let ce = resp
            .headers()
            .get(header::CONTENT_ENCODING)
            .and_then(|v| v.to_str().ok());
        let ct = resp
            .headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok());
        Some(ReasoningStreamObserver::new(
            scope,
            thread_id,
            ce,
            ct,
            self.reasoning_cache.clone(),
            self.turn_states.clone(),
            self.cookies.clone(),
        ))
    }

    fn collect_standalone_headers(
        &self,
        spec: &HttpRequestSpec,
        scope: &str,
        parsed_url: &Url,
    ) -> Result<(HeaderMap, Option<String>), String> {
        let mut header_map = HeaderMap::new();
        let mut incoming_encoding: Option<String> = None;
        let mut existing_cookies: Vec<String> = Vec::new();
        for (name, value) in &spec.headers {
            let hn = HeaderName::from_bytes(name.trim().as_bytes())
                .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
            if hn == header::CONTENT_ENCODING {
                incoming_encoding = Some(value.trim().to_string());
            } else if hn == header::COOKIE {
                let trimmed = value.trim();
                if !trimmed.is_empty() {
                    existing_cookies.push(trimmed.to_string());
                }
                continue;
            }
            let hv = HeaderValue::from_str(value)
                .map_err(|e| format!("invalid header value for {name:?}: {e}"))?;
            header_map.append(hn, hv);
        }

        let joined_existing_cookie =
            (!existing_cookies.is_empty()).then(|| existing_cookies.join("; "));
        if let Some(cookie_hv) = self.cookies.merged_cookie_header_for_url(
            scope,
            parsed_url,
            joined_existing_cookie.as_deref(),
        ) {
            header_map.insert(header::COOKIE, cookie_hv);
        }
        Ok((header_map, incoming_encoding))
    }

    fn prepare_stateful_responses_post(
        &self,
        scope: &str,
        parsed_url: &Url,
        header_map: &mut HeaderMap,
        incoming_encoding: Option<&str>,
        body: Bytes,
    ) -> (Bytes, Option<(String, TurnScan)>) {
        let mut rewritten_plain: Option<Vec<u8>> = None;
        let pool_cfg = SessionPoolConfig::from_env();
        let decoded_plain = decode_request_json_cow(&body, incoming_encoding);

        let tracking = header_map
            .get(THREAD_ID_HEADER)
            .and_then(|v| v.to_str().ok())
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
            .and_then(|tid| {
                let plain_json = decoded_plain.as_deref()?;
                if let Some((patched_json, _)) = self
                    .reasoning_cache
                    .backfill_request(scope, &tid, plain_json)
                {
                    let scan = scan_responses_turn(&patched_json);
                    rewritten_plain = Some(patched_json);
                    scan.map(|s| (tid, s))
                } else {
                    scan_responses_turn(plain_json).map(|s| (tid, s))
                }
            });

        if let Some((ref tid, ref scan)) = tracking {
            let cached_ts = self.turn_states.resolve_for_request(scope, tid, scan);
            if !scan.is_tool_continuation {
                header_map.remove(X_CODEX_TURN_STATE_HEADER);
            } else if !header_map.contains_key(X_CODEX_TURN_STATE_HEADER) {
                if let Some(ts) = cached_ts {
                    header_map.insert(X_CODEX_TURN_STATE_HEADER, ts);
                }
            }
        }

        if pool_cfg.pool_size > 0 || pool_cfg.turn_pool_size > 0 {
            let active_plain = rewritten_plain.as_deref().or(decoded_plain.as_deref());
            if let Some(pooled_json) = self.session_pool.rewrite_outbound_request(
                scope,
                &pool_cfg,
                header_map,
                active_plain,
            ) {
                rewritten_plain = Some(pooled_json);
            }
        }

        let active_plain = rewritten_plain.as_deref().or(decoded_plain.as_deref());
        if let Some(reordered) = active_plain.and_then(http_client_metadata_in_hashmap_order) {
            rewritten_plain = Some(reordered);
        }

        let out_body = match rewritten_plain {
            Some(patched) => {
                header_map.remove(header::CONTENT_LENGTH);
                header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
                Bytes::from(compress_zstd_for_url(parsed_url, &patched))
            }
            None => body,
        };
        (out_body, tracking)
    }

    pub async fn execute(
        &self,
        spec: &HttpRequestSpec,
        body: Bytes,
    ) -> Result<reqwest::Response, String> {
        if spec.from_bridge || spec.ephemeral {
            return self.pool.execute(spec, body).await;
        }

        let parsed_url = Url::parse(&spec.url).map_err(|e| format!("invalid URL: {e}"))?;
        let proxy = match spec
            .proxy
            .as_deref()
            .map(str::trim)
            .filter(|s| !s.is_empty())
        {
            Some(raw) => Some(normalize_proxy_url(
                raw,
                spec.allow_private,
                spec.allow_private_proxy,
            )?),
            None => None,
        };
        let scope = resolve_account_scope(
            spec.cookie_scope.as_deref(),
            proxy.as_deref(),
            &spec.headers,
        );

        let (mut header_map, incoming_encoding) =
            self.collect_standalone_headers(spec, &scope, &parsed_url)?;
        let is_stateful_post = spec.method.trim().eq_ignore_ascii_case("POST")
            && is_codex_responses_endpoint(&parsed_url);

        let (patched_body, turn_tracking) = if is_stateful_post {
            self.prepare_stateful_responses_post(
                &scope,
                &parsed_url,
                &mut header_map,
                incoming_encoding.as_deref(),
                body,
            )
        } else {
            (body, None)
        };

        let mut patched_spec = spec.clone();
        patched_spec.headers = header_map_to_pairs(&header_map);
        let resp = self.pool.execute(&patched_spec, patched_body).await?;

        self.cookies
            .record_header_map(&scope, resp.url(), resp.headers());
        if !resp.status().is_success() && is_stateful_post {
            self.cookies.evict_routing_affinity(&scope);
        }
        if let Some((ref tid, ref scan)) = turn_tracking {
            self.turn_states.record_from_response(
                &scope,
                tid,
                scan,
                resp.status().as_u16(),
                resp.headers(),
            );
        }
        Ok(resp)
    }
}

fn normalized_proxy_opt(spec: &HttpRequestSpec) -> Option<String> {
    spec.proxy
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .and_then(|raw| normalize_proxy_url(raw, spec.allow_private, spec.allow_private_proxy).ok())
}

fn header_map_to_pairs(headers: &HeaderMap) -> Vec<(String, String)> {
    let mut out = Vec::with_capacity(headers.len());
    for (name, value) in headers {
        if let Ok(s) = value.to_str() {
            out.push((name.as_str().to_string(), s.to_string()));
        }
    }
    out
}

fn decode_request_json_cow<'a>(
    body: &'a [u8],
    content_encoding: Option<&str>,
) -> Option<Cow<'a, [u8]>> {
    if body.is_empty() {
        return None;
    }
    match content_encoding
        .map(|s| s.trim().to_ascii_lowercase())
        .as_deref()
    {
        None | Some("") | Some("identity") => Some(Cow::Borrowed(body)),
        Some("zstd") => zstd::stream::decode_all(Cursor::new(body))
            .ok()
            .map(Cow::Owned),
        Some("gzip") => {
            let mut dec = MultiGzDecoder::new(Cursor::new(body));
            let mut out = Vec::new();
            dec.read_to_end(&mut out).ok()?;
            Some(Cow::Owned(out))
        }
        _ => None,
    }
}
