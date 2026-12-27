//! Pure stateless HTTP client pool aligned with `codex-rs/http-client` (`rust-v0.180.0`).
//!
//! Selects `TlsBackend::Rustls` (`rustls` 0.23.46 + `aws-lc-rs` + `X25519MLKEM768`, ALPN `h2`/`http/1.1`)
//! when a custom CA bundle is configured, `x-sub2api-codex-tls-profile: rustls` is requested,
//! or the outbound `User-Agent` classifies as macOS or Windows; selects static vendored OpenSSL
//! (`TlsBackend::NativeTls`, HTTP/1.1) for Linux / explicit `"native"` without custom CA.
//! Contains zero standalone stateful caches (`ChatGptCookieStore`, `TurnStateStore`,
//! `ReasoningCache`, `SessionPool` live exclusively under `crate::standalone`).

mod codec;

use std::sync::Arc;
use std::time::Duration;

use bytes::Bytes;
use http::{header, HeaderMap, HeaderName, HeaderValue, Method};
use mini_moka::sync::Cache;
use serde::{Deserialize, Serialize};
use url::Url;

pub(crate) use codec::{compress_zstd_for_url, decode_body_bounded, should_compress_zstd};
pub use codec::{
    format_reqwest_error, has_compressed_content_encoding, read_decoded_body, response_headers_vec,
};

use crate::client_metadata_shuffle::http_client_metadata_in_hashmap_order;
use crate::custom_ca::{cached_custom_ca, ensure_rustls_crypto_provider};
pub use crate::header_order::ACCOUNTS_CHECK_PATH;
pub(crate) use crate::header_order::{
    find_pair_header_ci, header_map_trimmed, is_analytics_events_request, is_auth_request,
    is_foreign_client_sdk_header, is_images_endpoint, is_internal_sub2api_header,
    is_models_request, is_otlp_metrics_endpoint, is_statsig_api_endpoint, is_wham_request,
    order_analytics_headers, order_auth_headers, order_codex_http_headers, order_images_headers,
    order_models_headers, order_otlp_metrics_headers, order_statsig_headers, order_wham_headers,
    OFFICIAL_ACCEPT_ENCODING, TLS_PROFILE_HEADER,
};
pub(crate) use crate::net_policy::normalize_proxy_url;
use crate::net_policy::{
    build_redirect_policy, ensure_public_resolved_host, extract_private_proxy_domain_host,
    validate_url_policy, GuardedDnsResolver,
};
use crate::scope::resolve_http_pool_scope;
use crate::turn_anchor::is_codex_responses_endpoint;

#[cfg(test)]
mod tests;

const MAX_POOLED_CLIENTS: u64 = 512;
const MAX_TURN_POOLED_CLIENTS: u64 = 512;
const GLOBAL_CLIENT_IDLE_TTL: Duration = Duration::from_secs(90);
const TURN_CLIENT_IDLE_TTL: Duration = Duration::from_secs(60);

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum TlsBackend {
    NativeTls,
    Rustls,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct PoolKey {
    scope: String,
    proxy: Option<String>,
    tls: TlsBackend,
    custom_ca_hash: u64,
    follow_redirects: bool,
    allow_private: bool,
    allow_private_proxy: bool,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct HttpRequestSpec {
    pub method: String,
    pub url: String,
    #[serde(default)]
    pub headers: Vec<(String, String)>,
    #[serde(default)]
    pub proxy: Option<String>,
    #[serde(default)]
    pub follow_redirects: bool,
    #[serde(default)]
    pub allow_private: bool,
    #[serde(default)]
    pub allow_private_proxy: bool,
    #[serde(default)]
    pub compress_zstd: bool,
    #[serde(default)]
    pub cookie_scope: Option<String>,
    #[serde(default)]
    pub ephemeral: bool,
    #[serde(default)]
    pub from_bridge: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct HttpResponseMeta {
    pub status: u16,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub version: String,
    pub headers: Vec<(String, String)>,
}

/// Checked-out per-turn `reqwest::Client` lease returned when starting a `/responses` POST.
/// Returned to `turn_clients` only when `commit()` is called after a clean SSE terminal event.
pub(crate) struct TurnClientLease {
    turn_clients: Cache<(PoolKey, String), reqwest::Client>,
    key: (PoolKey, String),
    client: reqwest::Client,
}

impl TurnClientLease {
    pub(crate) fn commit(self) {
        self.turn_clients.insert(self.key, self.client);
    }
}

fn user_agent_prefers_native_tls(ua: &str) -> bool {
    crate::os_family::classify_ua_os_family(ua) == Some(crate::os_family::UaOsFamily::Linux)
}

fn is_blocked_statsig_header(hn: &HeaderName) -> bool {
    let name = hn.as_str();
    matches!(
        name,
        "user-agent" | "cookie" | "originator" | "authorization" | "chatgpt-account-id"
    ) || name.starts_with("statsig-")
}

fn build_outbound_headers(
    spec: &HttpRequestSpec,
    is_statsig: bool,
) -> Result<(HeaderMap, bool), String> {
    let mut header_map = HeaderMap::new();
    let mut has_content_encoding = false;
    let mut has_accept_encoding = false;
    let mut existing_cookies: Vec<String> = Vec::new();
    for (name, value) in &spec.headers {
        if is_internal_sub2api_header(name)
            || (spec.from_bridge && is_foreign_client_sdk_header(name))
        {
            continue;
        }
        let hn = HeaderName::from_bytes(name.trim().as_bytes())
            .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
        if is_statsig && is_blocked_statsig_header(&hn) {
            continue;
        }
        if hn == header::CONTENT_ENCODING {
            has_content_encoding = true;
        } else if hn == header::ACCEPT_ENCODING {
            has_accept_encoding = true;
            if is_statsig {
                continue;
            }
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

    if is_statsig {
        header_map.insert(
            header::ACCEPT_ENCODING,
            HeaderValue::from_static("identity"),
        );
    } else {
        if !header_map.contains_key(header::ACCEPT) {
            header_map.insert(header::ACCEPT, HeaderValue::from_static("*/*"));
        }
        if !has_accept_encoding {
            header_map.insert(
                header::ACCEPT_ENCODING,
                HeaderValue::from_static(OFFICIAL_ACCEPT_ENCODING),
            );
        }
        if !existing_cookies.is_empty() {
            let joined = existing_cookies.join("; ");
            if let Ok(cookie_hv) = HeaderValue::from_str(&joined) {
                header_map.insert(header::COOKIE, cookie_hv);
            }
        }
    }
    Ok((header_map, has_content_encoding))
}

fn prepare_outbound_body(
    spec: &HttpRequestSpec,
    method: &Method,
    parsed_url: &Url,
    is_responses_post: bool,
    has_content_encoding: bool,
    header_map: &mut HeaderMap,
    body: Bytes,
) -> Bytes {
    header_map.remove(header::CONTENT_LENGTH);
    let maybe_reordered = if is_responses_post && !has_content_encoding {
        http_client_metadata_in_hashmap_order(&body)
    } else {
        None
    };
    if let Some(reordered) = maybe_reordered {
        if should_compress_zstd(spec, method, parsed_url, false, &reordered) {
            header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
            return Bytes::from(compress_zstd_for_url(parsed_url, &reordered));
        }
        return Bytes::from(reordered);
    }
    if should_compress_zstd(spec, method, parsed_url, has_content_encoding, &body) {
        header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
        return Bytes::from(compress_zstd_for_url(parsed_url, body.as_ref()));
    }
    body
}

fn apply_endpoint_header_order(
    header_map: HeaderMap,
    parsed_url: &Url,
    is_responses_post: bool,
) -> HeaderMap {
    if is_responses_post {
        order_codex_http_headers(header_map)
    } else if is_images_endpoint(parsed_url) {
        order_images_headers(header_map)
    } else if is_wham_request(parsed_url) {
        order_wham_headers(header_map)
    } else if is_analytics_events_request(parsed_url) {
        order_analytics_headers(header_map)
    } else if is_models_request(parsed_url) {
        order_models_headers(header_map)
    } else if is_otlp_metrics_endpoint(parsed_url) {
        order_otlp_metrics_headers(header_map)
    } else if is_statsig_api_endpoint(parsed_url) {
        order_statsig_headers(header_map)
    } else if is_auth_request(parsed_url) {
        order_auth_headers(header_map)
    } else {
        header_map
    }
}

async fn validate_target_and_proxy(
    spec: &HttpRequestSpec,
    parsed_url: &Url,
) -> Result<Option<String>, String> {
    if !matches!(parsed_url.scheme(), "http" | "https") {
        return Err(format!("unsupported HTTP scheme {}", parsed_url.scheme()));
    }
    let proxy = match spec
        .proxy
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        Some(raw_proxy) => Some(normalize_proxy_url(
            raw_proxy,
            spec.allow_private,
            spec.allow_private_proxy,
        )?),
        None => None,
    };
    if !spec.allow_private {
        validate_url_policy(parsed_url, false, false)?;
        if let Some(proxy_host) =
            extract_private_proxy_domain_host(proxy.as_deref(), spec.allow_private_proxy)
        {
            let target_host = parsed_url
                .host_str()
                .unwrap_or_default()
                .trim_start_matches('[')
                .trim_end_matches(']')
                .trim_end_matches('.');
            if target_host.eq_ignore_ascii_case(&proxy_host) {
                ensure_public_resolved_host(target_host).await?;
            }
        }
    } else {
        validate_url_policy(parsed_url, true, false)?;
    }
    Ok(proxy)
}

fn extract_outbound_turn_id(headers: &HeaderMap) -> Option<String> {
    if let Some(raw_tm) = headers
        .get("x-codex-turn-metadata")
        .and_then(|v| v.to_str().ok())
    {
        if let Ok(parsed) = serde_json::from_str::<serde_json::Value>(raw_tm) {
            if let Some(tid) = parsed
                .get("turn_id")
                .and_then(serde_json::Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
            {
                return Some(tid.to_string());
            }
        }
    }
    header_map_trimmed(headers, "turn_id").or_else(|| header_map_trimmed(headers, "turn-id"))
}

/// Account- and route-aware pure stateless HTTP client pool.
pub struct CodexHttpPool {
    clients: Cache<PoolKey, reqwest::Client>,
    turn_clients: Cache<(PoolKey, String), reqwest::Client>,
}

impl Default for CodexHttpPool {
    fn default() -> Self {
        Self::new()
    }
}

impl CodexHttpPool {
    pub fn new() -> Self {
        Self {
            clients: Cache::builder()
                .max_capacity(MAX_POOLED_CLIENTS)
                .time_to_idle(GLOBAL_CLIENT_IDLE_TTL)
                .build(),
            turn_clients: Cache::builder()
                .max_capacity(MAX_TURN_POOLED_CLIENTS)
                .time_to_idle(TURN_CLIENT_IDLE_TTL)
                .build(),
        }
    }

    pub fn new_bridge() -> Self {
        Self::new()
    }

    pub(crate) fn select_tls_backend(
        has_custom_ca: bool,
        explicit_profile: Option<&str>,
        headers: &[(String, String)],
    ) -> TlsBackend {
        if has_custom_ca {
            return TlsBackend::Rustls;
        }
        let profile = explicit_profile
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .or_else(|| find_pair_header_ci(headers, TLS_PROFILE_HEADER));
        if let Some(p) = profile {
            if p.eq_ignore_ascii_case("rustls") {
                return TlsBackend::Rustls;
            }
            if p.eq_ignore_ascii_case("native") {
                return TlsBackend::NativeTls;
            }
        }
        if find_pair_header_ci(headers, "user-agent").is_some_and(user_agent_prefers_native_tls) {
            TlsBackend::NativeTls
        } else {
            TlsBackend::Rustls
        }
    }

    fn lookup_cached_client(&self, key: &PoolKey) -> Option<reqwest::Client> {
        self.clients.get(key)
    }

    fn store_cached_client(&self, key: PoolKey, client: reqwest::Client) {
        self.clients.insert(key, client);
    }

    fn build_reqwest_client(
        key: &PoolKey,
        custom_certs: &[reqwest::Certificate],
        idle_timeout: Duration,
    ) -> Result<reqwest::Client, String> {
        let allowed_private_proxy_host =
            extract_private_proxy_domain_host(key.proxy.as_deref(), key.allow_private_proxy);
        let mut builder = reqwest::Client::builder()
            .redirect(build_redirect_policy(
                key.follow_redirects,
                key.allow_private,
                allowed_private_proxy_host.clone(),
            ))
            .pool_idle_timeout(idle_timeout);

        let resolver = Arc::new(GuardedDnsResolver {
            allow_private_upstream: key.allow_private,
            allowed_private_proxy_host,
        });

        builder = match &key.proxy {
            Some(proxy_url) => {
                let proxy = reqwest::Proxy::all(proxy_url)
                    .map_err(|e| format!("invalid proxy URL: {e}"))?;
                builder.proxy(proxy).dns_resolver(resolver)
            }
            None => builder.no_proxy().dns_resolver(resolver),
        };

        if key.tls == TlsBackend::Rustls {
            ensure_rustls_crypto_provider();
            builder = builder.use_rustls_tls();
            for cert in custom_certs {
                builder = builder.add_root_certificate(cert.clone());
            }
        }

        builder
            .build()
            .map_err(|e| format!("build reqwest client: {e}"))
    }

    fn get_or_build_client(
        &self,
        key: PoolKey,
        custom_certs: &[reqwest::Certificate],
        cache_client: bool,
    ) -> Result<reqwest::Client, String> {
        if cache_client {
            if let Some(client) = self.lookup_cached_client(&key) {
                return Ok(client);
            }
        }

        let client = Self::build_reqwest_client(&key, custom_certs, GLOBAL_CLIENT_IDLE_TTL)?;

        if cache_client {
            self.store_cached_client(key, client.clone());
        }
        Ok(client)
    }

    fn checkout_or_build_turn_client(
        &self,
        key: PoolKey,
        turn_id: String,
        custom_certs: &[reqwest::Certificate],
    ) -> Result<(reqwest::Client, TurnClientLease), String> {
        let cache_key = (key, turn_id);
        let client = if let Some(existing) = self.turn_clients.get(&cache_key) {
            self.turn_clients.invalidate(&cache_key);
            existing
        } else {
            Self::build_reqwest_client(&cache_key.0, custom_certs, TURN_CLIENT_IDLE_TTL)?
        };
        let lease = TurnClientLease {
            turn_clients: self.turn_clients.clone(),
            key: cache_key,
            client: client.clone(),
        };
        Ok((client, lease))
    }

    pub(crate) async fn execute_with_lease(
        &self,
        spec: &HttpRequestSpec,
        body: Bytes,
    ) -> Result<(reqwest::Response, Option<TurnClientLease>), String> {
        self.execute_with_lease_and_context(spec, body, None, None)
            .await
    }

    pub(crate) async fn execute_with_lease_and_context(
        &self,
        spec: &HttpRequestSpec,
        body: Bytes,
        explicit_tls_profile: Option<&str>,
        obs_proxy_fp: Option<&str>,
    ) -> Result<(reqwest::Response, Option<TurnClientLease>), String> {
        let parsed_url = Url::parse(&spec.url).map_err(|e| format!("invalid URL: {e}"))?;
        let proxy = validate_target_and_proxy(spec, &parsed_url).await?;
        let method = Method::from_bytes(spec.method.trim().as_bytes())
            .map_err(|e| format!("invalid HTTP method: {e}"))?;
        let scope = resolve_http_pool_scope(
            spec.cookie_scope.as_deref(),
            obs_proxy_fp,
            proxy.as_deref(),
            &spec.headers,
        );

        let is_statsig = is_statsig_api_endpoint(&parsed_url);
        let (mut header_map, has_content_encoding) = build_outbound_headers(spec, is_statsig)?;
        let is_responses_post = method == Method::POST && is_codex_responses_endpoint(&parsed_url);
        let final_body = prepare_outbound_body(
            spec,
            &method,
            &parsed_url,
            is_responses_post,
            has_content_encoding,
            &mut header_map,
            body,
        );

        let custom_ca = cached_custom_ca()?;
        let tls =
            Self::select_tls_backend(!custom_ca.is_empty(), explicit_tls_profile, &spec.headers);
        let pool_key = PoolKey {
            scope,
            proxy,
            tls,
            custom_ca_hash: custom_ca.hash,
            follow_redirects: spec.follow_redirects,
            allow_private: spec.allow_private,
            allow_private_proxy: spec.allow_private_proxy,
        };
        let turn_id = (is_responses_post && !spec.ephemeral)
            .then(|| extract_outbound_turn_id(&header_map))
            .flatten();
        let (client, turn_lease) = if let Some(tid) = turn_id {
            let (c, lease) = self.checkout_or_build_turn_client(pool_key, tid, &custom_ca.certs)?;
            (c, Some(lease))
        } else if is_responses_post {
            (
                self.get_or_build_client(pool_key, &custom_ca.certs, false)?,
                None,
            )
        } else {
            let fresh_connection = parsed_url.path().trim_end_matches('/') == ACCOUNTS_CHECK_PATH
                || is_models_request(&parsed_url)
                || is_analytics_events_request(&parsed_url)
                || is_auth_request(&parsed_url);
            let cache_client = !spec.ephemeral && !fresh_connection;
            (
                self.get_or_build_client(pool_key, &custom_ca.certs, cache_client)?,
                None,
            )
        };

        let ordered_headers =
            apply_endpoint_header_order(header_map, &parsed_url, is_responses_post);

        let resp = client
            .request(method, parsed_url)
            .headers(ordered_headers)
            .body(final_body)
            .send()
            .await
            .map_err(|err| format_reqwest_error(&err))?;
        Ok((resp, turn_lease))
    }

    pub async fn execute(
        &self,
        spec: &HttpRequestSpec,
        body: Bytes,
    ) -> Result<reqwest::Response, String> {
        let (resp, _lease) = self.execute_with_lease(spec, body).await?;
        Ok(resp)
    }
}
