//! Browser PKCE OAuth login server and authorization code exchange (`codex-rs` 0.179.0).

use std::collections::HashMap;
use std::convert::Infallible;
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use bytes::Bytes;
use http::{header, Method, Request, Response, StatusCode};
use http_body_util::Full;
use hyper::body::Incoming;
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use ring::digest::{digest, SHA256};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::oneshot;
use url::Url;

use super::{
    is_uuid_v4, unix_now_secs, StoredAccount, TokenEndpointResponse, CODEX_CLIENT_ID, CODEX_SCOPE,
    DEFAULT_CALLBACK_PORT, DEFAULT_ISSUER, FALLBACK_CALLBACK_PORT,
};
use crate::http_client::{read_decoded_body, HttpRequestSpec};
use crate::standalone::env_info::resolve_originator;
use crate::standalone::http_client::StandaloneHttpClient;

const BROWSER_AUTH_TTL: Duration = Duration::from_secs(15 * 60);

#[derive(Debug, Clone)]
pub struct LoginOptions {
    pub issuer: String,
    pub proxy: Option<String>,
    pub originator: Option<String>,
    pub user_agent: Option<String>,
    pub installation_id: Option<String>,
    pub port: Option<u16>,
    pub no_browser: bool,
    pub allow_private: bool,
}

impl Default for LoginOptions {
    fn default() -> Self {
        Self {
            issuer: DEFAULT_ISSUER.to_string(),
            proxy: None,
            originator: None,
            user_agent: None,
            installation_id: None,
            port: None,
            no_browser: false,
            allow_private: false,
        }
    }
}

pub(super) fn validate_optional_installation_id(raw: Option<&str>) -> Result<(), String> {
    if let Some(trimmed) = raw.map(str::trim).filter(|s| !s.is_empty()) {
        if !is_uuid_v4(trimmed) {
            return Err(format!(
                "--installation-id {trimmed:?} must be a valid UUID v4"
            ));
        }
    }
    Ok(())
}

fn random_base64url(len: usize) -> Result<String, String> {
    let mut raw = vec![0u8; len];
    getrandom::fill(&mut raw).map_err(|e| format!("generate random token: {e}"))?;
    Ok(URL_SAFE_NO_PAD.encode(&raw))
}

pub fn pkce_s256_challenge(verifier: &str) -> String {
    let sum = digest(&SHA256, verifier.as_bytes());
    URL_SAFE_NO_PAD.encode(sum.as_ref())
}

pub(super) fn apply_token_response(
    base: Option<StoredAccount>,
    tr: TokenEndpointResponse,
    opts: &LoginOptions,
) -> Result<StoredAccount, String> {
    let access_token = tr.access_token.trim().to_string();
    if access_token.is_empty() {
        return Err("token endpoint response did not include an access_token".to_string());
    }
    let mut acc = base.unwrap_or_default();
    acc.access_token = access_token;
    if !tr.refresh_token.trim().is_empty() {
        acc.refresh_token = tr.refresh_token.trim().to_string();
    }
    if !tr.id_token.trim().is_empty() {
        acc.id_token = tr.id_token.trim().to_string();
    }
    acc.expires_at = if tr.expires_in > 0 {
        unix_now_secs() + tr.expires_in
    } else {
        0
    };
    acc.email.clear();
    acc.chatgpt_account_id.clear();
    acc.plan_type.clear();

    if let Some(trimmed) = opts
        .installation_id
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        if !is_uuid_v4(trimmed) {
            return Err(format!(
                "--installation-id {trimmed:?} must be a valid UUID v4"
            ));
        }
        acc.installation_id = trimmed.to_string();
    }
    if let Some(orig) = opts
        .originator
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        acc.originator = orig.to_string();
    }
    if let Some(ua) = opts
        .user_agent
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        acc.user_agent = ua.to_string();
    }
    if let Some(prx) = opts
        .proxy
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        acc.proxy = prx.to_string();
    }
    let clean_issuer = opts.issuer.trim().trim_end_matches('/');
    if !clean_issuer.is_empty() && clean_issuer != DEFAULT_ISSUER {
        acc.issuer = clean_issuer.to_string();
    }
    acc.normalize(None)?;
    Ok(acc)
}

pub(super) async fn exchange_authorization_code(
    pool: &StandaloneHttpClient,
    issuer: &str,
    code: &str,
    verifier: &str,
    redirect_uri: &str,
    proxy: Option<String>,
    allow_private: bool,
) -> Result<TokenEndpointResponse, String> {
    let form_body = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("grant_type", "authorization_code")
        .append_pair("client_id", CODEX_CLIENT_ID)
        .append_pair("code", code)
        .append_pair("redirect_uri", redirect_uri)
        .append_pair("code_verifier", verifier)
        .finish();
    let (status, bytes) = post_token_form(pool, issuer, form_body, proxy, allow_private).await?;
    if !status.is_success() {
        return Err(format!(
            "OAuth token exchange failed (HTTP {}): {}",
            status.as_u16(),
            String::from_utf8_lossy(&bytes)
        ));
    }
    serde_json::from_slice(&bytes).map_err(|e| format!("decode OAuth token response: {e}"))
}

/// Best-effort API key token-exchange the official browser login sends right
/// after redeeming the code (`codex-rs` 0.179.0 `login/src/server.rs`
/// `obtain_api_key`, awaited with `.ok()`). The device code login never sends
/// it. Callers ignore the result: a failure never fails the login.
pub(super) async fn try_obtain_api_key(
    pool: &StandaloneHttpClient,
    issuer: &str,
    id_token: &str,
    proxy: Option<String>,
    allow_private: bool,
) -> Result<(), String> {
    let form_body = url::form_urlencoded::Serializer::new(String::new())
        .append_pair(
            "grant_type",
            "urn:ietf:params:oauth:grant-type:token-exchange",
        )
        .append_pair("client_id", CODEX_CLIENT_ID)
        .append_pair("requested_token", "openai-api-key")
        .append_pair("subject_token", id_token)
        .append_pair(
            "subject_token_type",
            "urn:ietf:params:oauth:token-type:id_token",
        )
        .finish();
    let (status, _) = post_token_form(pool, issuer, form_body, proxy, allow_private).await?;
    if !status.is_success() {
        return Err(format!(
            "API key exchange failed (HTTP {})",
            status.as_u16()
        ));
    }
    Ok(())
}

/// POSTs an ordered form to `{issuer}/oauth/token` with only the raw
/// `HttpClientBuilder` content type (no Originator / User-Agent).
async fn post_token_form(
    pool: &StandaloneHttpClient,
    issuer: &str,
    form_body: String,
    proxy: Option<String>,
    allow_private: bool,
) -> Result<(StatusCode, Vec<u8>), String> {
    let spec = HttpRequestSpec {
        method: "POST".to_string(),
        url: format!("{}/oauth/token", issuer.trim_end_matches('/')),
        headers: vec![(
            "content-type".to_string(),
            "application/x-www-form-urlencoded".to_string(),
        )],
        proxy,
        allow_private,
        cookie_scope: Some("oauth-login".to_string()),
        ephemeral: true,
        ..Default::default()
    };
    let resp = pool.execute(&spec, Bytes::from(form_body)).await?;
    let status = resp.status();
    Ok((status, read_decoded_body(resp).await?))
}

type CallbackSenderSlot = Arc<std::sync::Mutex<Option<oneshot::Sender<Result<String, String>>>>>;

fn deliver_callback_result(tx_slot: &CallbackSenderSlot, result: Result<String, String>) {
    let Ok(mut guard) = tx_slot.lock() else {
        return;
    };
    if let Some(sender) = guard.take() {
        let _ = sender.send(result);
    }
}

fn handle_oauth_callback_request(
    req: Request<Incoming>,
    tx_slot: &CallbackSenderSlot,
    expected_state: &str,
) -> Response<Full<Bytes>> {
    if req.method() != Method::GET || req.uri().path() != "/auth/callback" {
        let mut r = Response::new(Full::new(Bytes::from_static(b"Not Found")));
        *r.status_mut() = StatusCode::NOT_FOUND;
        return r;
    }

    let query = req.uri().query().unwrap_or_default();
    let params: HashMap<String, String> = url::form_urlencoded::parse(query.as_bytes())
        .into_owned()
        .collect();
    let got_state = params.get("state").map(String::as_str).unwrap_or_default();
    if got_state != expected_state {
        return html_callback_response(
            StatusCode::BAD_REQUEST,
            "State mismatch — please return to the terminal and try again.",
        );
    }

    if let Some(err_code) = params.get("error") {
        let desc = params.get("error_description").cloned().unwrap_or_default();
        deliver_callback_result(
            tx_slot,
            Err(format!("OAuth authorization refused ({err_code}): {desc}")),
        );
        return html_callback_response(
            StatusCode::BAD_REQUEST,
            "Authorization was declined. You may close this tab.",
        );
    }

    let Some(code) = params
        .get("code")
        .map(|c| c.trim())
        .filter(|c| !c.is_empty())
    else {
        return html_callback_response(StatusCode::BAD_REQUEST, "Missing authorization code.");
    };

    deliver_callback_result(tx_slot, Ok(code.to_string()));
    html_callback_response(
        StatusCode::OK,
        "Codex authorization succeeded! You can close this window and return to your terminal.",
    )
}

async fn serve_callback_connection(
    tcp: TcpStream,
    tx_slot: CallbackSenderSlot,
    expected_state: String,
) {
    let io = TokioIo::new(tcp);
    let svc = service_fn(move |req: Request<Incoming>| {
        let resp = handle_oauth_callback_request(req, &tx_slot, &expected_state);
        std::future::ready(Ok::<_, Infallible>(resp))
    });
    let _ = ServerBuilder::new(TokioExecutor::new())
        .serve_connection(io, svc)
        .await;
}

fn spawn_callback_listener(
    listener: TcpListener,
    tx_slot: CallbackSenderSlot,
    expected_state: String,
) {
    tokio::spawn(async move {
        while let Ok((tcp, _)) = listener.accept().await {
            tokio::spawn(serve_callback_connection(
                tcp,
                tx_slot.clone(),
                expected_state.clone(),
            ));
            if tx_slot.lock().map(|g| g.is_none()).unwrap_or(true) {
                break;
            }
        }
    });
}

async fn bind_callback_listener(port: Option<u16>) -> Result<TcpListener, String> {
    if let Some(p) = port {
        return TcpListener::bind(("127.0.0.1", p))
            .await
            .map_err(|e| format!("bind OAuth callback 127.0.0.1:{p}: {e}"));
    }
    if let Ok(listener) = TcpListener::bind(("127.0.0.1", DEFAULT_CALLBACK_PORT)).await {
        return Ok(listener);
    }
    TcpListener::bind(("127.0.0.1", FALLBACK_CALLBACK_PORT))
        .await
        .map_err(|e| {
            format!(
                "bind OAuth callback on 127.0.0.1:{DEFAULT_CALLBACK_PORT} or {FALLBACK_CALLBACK_PORT}: {e}"
            )
        })
}

/// Binds the local PKCE callback server (`127.0.0.1:1455`, fallback `1457`) and
/// prepares the authorization URL with `redirect_uri`
/// `http://127.0.0.1:<port>/auth/callback`, matching `codex-rs` 0.179.0
/// `login/src/server.rs` (`bind_server`, `run_login_server`).
pub struct PreparedPkceLogin {
    pub authorize_url: String,
    pub callback_addr: SocketAddr,
    redirect_uri: String,
    pub(crate) verifier: String,
    rx: oneshot::Receiver<Result<String, String>>,
}

pub async fn prepare_browser_pkce_login(opts: &LoginOptions) -> Result<PreparedPkceLogin, String> {
    validate_optional_installation_id(opts.installation_id.as_deref())?;
    let verifier = random_base64url(64)?;
    let challenge = pkce_s256_challenge(&verifier);
    let state = random_base64url(32)?;

    let listener = bind_callback_listener(opts.port).await?;
    let callback_addr = listener
        .local_addr()
        .map_err(|e| format!("read OAuth callback addr: {e}"))?;
    let redirect_uri = format!("http://127.0.0.1:{}/auth/callback", callback_addr.port());
    let originator = resolve_originator(opts.originator.as_deref());

    let mut auth_url = Url::parse(&format!(
        "{}/oauth/authorize",
        opts.issuer.trim_end_matches('/')
    ))
    .map_err(|e| format!("invalid issuer URL: {e}"))?;
    auth_url
        .query_pairs_mut()
        .append_pair("response_type", "code")
        .append_pair("client_id", CODEX_CLIENT_ID)
        .append_pair("redirect_uri", &redirect_uri)
        .append_pair("code_challenge", &challenge)
        .append_pair("code_challenge_method", "S256")
        .append_pair("state", &state)
        .append_pair("scope", CODEX_SCOPE)
        .append_pair("id_token_add_organizations", "true")
        .append_pair("codex_cli_simplified_flow", "true")
        .append_pair("originator", &originator);

    let (tx, rx) = oneshot::channel::<Result<String, String>>();
    let tx_slot = Arc::new(std::sync::Mutex::new(Some(tx)));

    spawn_callback_listener(listener, tx_slot, state);

    Ok(PreparedPkceLogin {
        authorize_url: auth_url.to_string(),
        callback_addr,
        redirect_uri,
        verifier,
        rx,
    })
}

impl PreparedPkceLogin {
    pub async fn wait_and_exchange(
        self,
        pool: &StandaloneHttpClient,
        existing: Option<StoredAccount>,
        opts: &LoginOptions,
    ) -> Result<StoredAccount, String> {
        let code = tokio::time::timeout(BROWSER_AUTH_TTL, self.rx)
            .await
            .map_err(|_| "timed out waiting 15m for browser OAuth callback".to_string())?
            .map_err(|_| "OAuth callback channel closed unexpectedly".to_string())??;

        let tr = exchange_authorization_code(
            pool,
            &opts.issuer,
            &code,
            &self.verifier,
            &self.redirect_uri,
            opts.proxy.clone(),
            opts.allow_private,
        )
        .await?;
        let id_token = tr.id_token.trim();
        if !id_token.is_empty() {
            let _ = try_obtain_api_key(
                pool,
                &opts.issuer,
                id_token,
                opts.proxy.clone(),
                opts.allow_private,
            )
            .await;
        }
        apply_token_response(existing, tr, opts)
    }
}

fn html_callback_response(status: StatusCode, message: &str) -> Response<Full<Bytes>> {
    let page = format!(
        "<!doctype html><html><head><meta charset=\"utf-8\"><title>Sub2API Codex Auth</title>\
         <style>body{{font-family:system-ui,sans-serif;padding:3rem;max-width:36rem;margin:0 auto;line-height:1.5}}</style>\
         </head><body><h2>Sub2API Codex CLI</h2><p>{message}</p></body></html>"
    );
    let mut resp = Response::new(Full::new(Bytes::from(page)));
    *resp.status_mut() = status;
    resp.headers_mut().insert(
        header::CONTENT_TYPE,
        http::HeaderValue::from_static("text/html; charset=utf-8"),
    );
    resp
}

pub fn try_open_browser(url: &str) {
    #[cfg(windows)]
    {
        let escaped = url.replace('&', "^&");
        let _ = std::process::Command::new("cmd")
            .args(["/C", "start", "", &escaped])
            .stdin(std::process::Stdio::null())
            .stdout(std::process::Stdio::null())
            .stderr(std::process::Stdio::null())
            .spawn();
    }
    #[cfg(target_os = "macos")]
    {
        let _ = std::process::Command::new("open")
            .arg(url)
            .stdin(std::process::Stdio::null())
            .stdout(std::process::Stdio::null())
            .stderr(std::process::Stdio::null())
            .spawn();
    }
    #[cfg(target_os = "linux")]
    {
        let _ = std::process::Command::new("xdg-open")
            .arg(url)
            .stdin(std::process::Stdio::null())
            .stdout(std::process::Stdio::null())
            .stderr(std::process::Stdio::null())
            .spawn();
    }
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::{AtomicU16, Ordering};
    use std::sync::Mutex;

    use http_body_util::BodyExt;

    use super::*;
    use crate::standalone::cookies::ChatGptCookieStore;

    const TOKEN_EXCHANGE_KEYS: [&str; 5] = [
        "grant_type",
        "client_id",
        "requested_token",
        "subject_token",
        "subject_token_type",
    ];

    fn keys_of(raw: &str) -> Vec<String> {
        url::form_urlencoded::parse(raw.as_bytes())
            .map(|(k, _)| k.into_owned())
            .collect()
    }

    fn pool() -> StandaloneHttpClient {
        StandaloneHttpClient::new(Arc::new(ChatGptCookieStore::new()))
    }

    /// Recorded token requests: (header names, body).
    type Seen = Arc<Mutex<Vec<(Vec<String>, String)>>>;

    /// A scripted `/oauth/token`: the code redemption answers tokens with an
    /// id_token, the API key exchange answers `api_key_status`. Every request
    /// is recorded as (header names, body).
    struct FakeIssuer {
        url: String,
        api_key_status: Arc<AtomicU16>,
        seen: Seen,
    }

    async fn fake_issuer() -> FakeIssuer {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let api_key_status = Arc::new(AtomicU16::new(200));
        let seen: Seen = Arc::new(Mutex::new(Vec::new()));
        let (st, sn) = (api_key_status.clone(), seen.clone());
        tokio::spawn(async move {
            while let Ok((tcp, _)) = listener.accept().await {
                let (st, sn) = (st.clone(), sn.clone());
                let svc = service_fn(move |req: Request<Incoming>| {
                    let (st, sn) = (st.clone(), sn.clone());
                    async move {
                        let names = req.headers().keys().map(|k| k.to_string()).collect();
                        let body = req.into_body().collect().await.unwrap().to_bytes();
                        let body = String::from_utf8_lossy(&body).into_owned();
                        let exchange = body.starts_with("grant_type=urn");
                        sn.lock().unwrap().push((names, body));
                        let (status, json) = if exchange {
                            (st.load(Ordering::SeqCst), r#"{"access_token":"sk-key"}"#)
                        } else {
                            (
                                200,
                                r#"{"access_token":"at-1","refresh_token":"rt-1","id_token":"a.b.c","expires_in":60}"#,
                            )
                        };
                        let mut r = Response::new(Full::new(Bytes::from(json)));
                        *r.status_mut() = StatusCode::from_u16(status).unwrap();
                        Ok::<_, Infallible>(r)
                    }
                });
                tokio::spawn(async move {
                    let _ = ServerBuilder::new(TokioExecutor::new())
                        .serve_connection(TokioIo::new(tcp), svc)
                        .await;
                });
            }
        });
        FakeIssuer {
            url: format!("http://{addr}"),
            api_key_status,
            seen,
        }
    }

    #[tokio::test]
    async fn authorize_url_keeps_official_parameter_order() {
        let opts = LoginOptions {
            issuer: "https://auth.example".to_string(),
            port: Some(0),
            no_browser: true,
            ..Default::default()
        };
        let prepared = prepare_browser_pkce_login(&opts).await.unwrap();
        let u = Url::parse(&prepared.authorize_url).unwrap();
        assert_eq!(
            keys_of(u.query().unwrap()),
            [
                "response_type",
                "client_id",
                "redirect_uri",
                "code_challenge",
                "code_challenge_method",
                "state",
                "scope",
                "id_token_add_organizations",
                "codex_cli_simplified_flow",
                "originator",
            ]
        );
    }

    #[tokio::test]
    async fn browser_login_sends_api_key_exchange_and_ignores_its_failure() {
        let iss = fake_issuer().await;
        let pool = pool();
        for status in [200u16, 400, 403, 500] {
            iss.api_key_status.store(status, Ordering::SeqCst);
            iss.seen.lock().unwrap().clear();
            let opts = LoginOptions {
                issuer: iss.url.clone(),
                port: Some(0),
                no_browser: true,
                allow_private: true,
                ..Default::default()
            };
            let prepared = prepare_browser_pkce_login(&opts).await.unwrap();
            let u = Url::parse(&prepared.authorize_url).unwrap();
            let state = u
                .query_pairs()
                .find(|(k, _)| k == "state")
                .unwrap()
                .1
                .into_owned();
            let cb = format!(
                "http://{}/auth/callback?code=code-1&state={state}",
                prepared.callback_addr
            );
            tokio::spawn(async move {
                let cli = reqwest::Client::builder().no_proxy().build().unwrap();
                let _ = cli.get(cb).send().await;
            });
            let acc = prepared
                .wait_and_exchange(&pool, None, &opts)
                .await
                .unwrap_or_else(|e| panic!("API key exchange {status} failed the login: {e}"));
            assert_eq!(acc.access_token, "at-1");
            assert_eq!(acc.refresh_token, "rt-1");
            assert_eq!(acc.id_token, "a.b.c");

            let seen = iss.seen.lock().unwrap().clone();
            assert_eq!(seen.len(), 2, "token requests: {seen:?}");
            assert!(seen[0].1.starts_with("grant_type=authorization_code&"));
            let (names, body) = &seen[1];
            assert_eq!(keys_of(body), TOKEN_EXCHANGE_KEYS);
            assert_eq!(
                body,
                &format!(
                    "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Atoken-exchange\
                     &client_id={CODEX_CLIENT_ID}&requested_token=openai-api-key\
                     &subject_token=a.b.c\
                     &subject_token_type=urn%3Aietf%3Aparams%3Aoauth%3Atoken-type%3Aid_token"
                )
            );
            assert!(!names.iter().any(|n| n == "originator" || n == "user-agent"));
        }
    }

    #[tokio::test]
    async fn api_key_exchange_reports_failures_without_panicking() {
        let iss = fake_issuer().await;
        iss.api_key_status.store(403, Ordering::SeqCst);
        let pool = pool();
        assert!(try_obtain_api_key(&pool, &iss.url, "a.b.c", None, true)
            .await
            .is_err());
        iss.api_key_status.store(200, Ordering::SeqCst);
        assert!(try_obtain_api_key(&pool, &iss.url, "a.b.c", None, true)
            .await
            .is_ok());
        // An unreachable issuer is an error the caller ignores.
        let closed = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = closed.local_addr().unwrap();
        drop(closed);
        assert!(
            try_obtain_api_key(&pool, &format!("http://{addr}"), "a.b.c", None, true)
                .await
                .is_err()
        );
    }
}
