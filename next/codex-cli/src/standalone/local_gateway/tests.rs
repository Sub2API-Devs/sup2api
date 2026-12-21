use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use http::Request;
use hyper::body::Incoming;

use super::*;
use crate::standalone::auth::{
    load_account_from_file, login_device_code, pkce_s256_challenge, prepare_browser_pkce_login,
    save_account_to_file, LoginOptions, CODEX_CLIENT_ID,
};
use crate::standalone::cookies::ChatGptCookieStore;
use crate::standalone::http_client::StandaloneHttpClient;
use crate::standalone::wham::{consume_reset_credit, fetch_quota_usage, fetch_reset_credits};

fn fake_jwt(email: &str, acct: &str, plan: &str, exp: i64) -> String {
    let h = URL_SAFE_NO_PAD.encode(br#"{"alg":"none"}"#);
    let p = URL_SAFE_NO_PAD.encode(
        json!({
            "email": email,
            "exp": exp,
            "https://api.openai.com/auth": {
                "chatgpt_account_id": acct,
                "chatgpt_plan_type": plan,
            }
        })
        .to_string()
        .as_bytes(),
    );
    format!("{h}.{p}.sig")
}

#[tokio::test]
async fn standalone_pkce_and_device_login_auto_refresh_and_local_gateway_http() {
    let device_polls = Arc::new(std::sync::Mutex::new(0u32));
    let refresh_calls = Arc::new(std::sync::Mutex::new(0u32));

    let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up_listener.local_addr().unwrap();

    let dp = device_polls.clone();
    let rc = refresh_calls.clone();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = up_listener.accept().await {
            let dp = dp.clone();
            let rc = rc.clone();
            tokio::spawn(async move {
                let io = TokioIo::new(tcp);
                let svc = service_fn(move |req: Request<Incoming>| {
                    let dp = dp.clone();
                    let rc = rc.clone();
                    async move {
                        let path = req.uri().path().to_string();
                        if path == "/api/accounts/deviceauth/usercode" {
                            assert!(req.headers().get("originator").is_none());
                            assert!(req.headers().get(header::USER_AGENT).is_none());
                            assert_ne!(
                                req.headers()
                                    .get(header::ACCEPT)
                                    .and_then(|v| v.to_str().ok()),
                                Some("application/json")
                            );
                            assert_eq!(
                                req.headers()
                                    .get(header::ACCEPT_ENCODING)
                                    .unwrap()
                                    .to_str()
                                    .unwrap(),
                                "zstd,gzip"
                            );
                            let body = req.into_body().collect().await.unwrap().to_bytes();
                            let v: Value = serde_json::from_slice(&body).unwrap();
                            assert_eq!(v["client_id"], CODEX_CLIENT_ID);
                            return Ok::<_, Infallible>(Response::new(full_body(
                                r#"{"device_auth_id":"dev-cli-1","user_code":"CLI-9999","interval":1}"#,
                            )));
                        }
                        if path == "/api/accounts/deviceauth/token" {
                            assert!(req.headers().get("originator").is_none());
                            assert!(req.headers().get(header::USER_AGENT).is_none());
                            assert_ne!(
                                req.headers()
                                    .get(header::ACCEPT)
                                    .and_then(|v| v.to_str().ok()),
                                Some("application/json")
                            );
                            assert_eq!(
                                req.headers()
                                    .get(header::ACCEPT_ENCODING)
                                    .unwrap()
                                    .to_str()
                                    .unwrap(),
                                "zstd,gzip"
                            );
                            let n = {
                                let mut g = dp.lock().unwrap();
                                *g += 1;
                                *g
                            };
                            if n == 1 {
                                let mut r = Response::new(full_body(
                                    r#"{"error":"authorization_pending"}"#,
                                ));
                                *r.status_mut() = StatusCode::FORBIDDEN;
                                return Ok(r);
                            }
                            return Ok(Response::new(full_body(
                                r#"{"authorization_code":"dev-code-1","code_verifier":"dev-ver-1"}"#,
                            )));
                        }
                        if path == "/oauth/token" {
                            assert_ne!(
                                req.headers()
                                    .get(header::ACCEPT)
                                    .and_then(|v| v.to_str().ok()),
                                Some("application/json")
                            );
                            assert_eq!(
                                req.headers()
                                    .get(header::ACCEPT_ENCODING)
                                    .unwrap()
                                    .to_str()
                                    .unwrap(),
                                "zstd,gzip"
                            );
                            let hdr_names: Vec<String> = req
                                .headers()
                                .keys()
                                .map(|k| k.as_str().to_string())
                                .collect();
                            let has_originator = req.headers().get("originator").is_some();
                            let has_ua = req.headers().get(header::USER_AGENT).is_some();
                            let ct = req
                                .headers()
                                .get(header::CONTENT_TYPE)
                                .unwrap()
                                .to_str()
                                .unwrap()
                                .to_string();
                            let body = req.into_body().collect().await.unwrap().to_bytes();
                            if ct.starts_with("application/json") {
                                assert!(has_originator);
                                assert!(has_ua);
                                let pos = |n: &str| hdr_names.iter().position(|x| x == n).unwrap();
                                assert!(pos("content-type") < pos("originator"));
                                assert!(pos("originator") < pos("user-agent"));
                                assert!(pos("user-agent") < pos("accept-encoding"));
                                let mut g = rc.lock().unwrap();
                                *g += 1;
                                let v: Value = serde_json::from_slice(&body).unwrap();
                                assert_eq!(v["grant_type"], "refresh_token");
                                assert_eq!(v["refresh_reason"], "unauthorized_recovery");
                                let idt =
                                    fake_jwt("cli@example.com", "acct-cli-1", "pro", 2_000_000_000);
                                return Ok(Response::new(full_body(
                                    json!({
                                        "access_token": "at-refreshed",
                                        "refresh_token": "rt-rotated",
                                        "id_token": idt,
                                        "expires_in": 3600,
                                    })
                                    .to_string(),
                                )));
                            }
                            assert!(!has_originator);
                            assert!(!has_ua);
                            let params: std::collections::HashMap<String, String> =
                                url::form_urlencoded::parse(&body).into_owned().collect();
                            if params.get("grant_type").map(String::as_str)
                                == Some("urn:ietf:params:oauth:grant-type:token-exchange")
                            {
                                assert_eq!(params["client_id"], CODEX_CLIENT_ID);
                                assert_eq!(params["requested_token"], "openai-api-key");
                                assert_eq!(
                                    params["subject_token_type"],
                                    "urn:ietf:params:oauth:token-type:id_token"
                                );
                                assert!(!params["subject_token"].is_empty());
                                return Ok(Response::new(full_body(
                                    json!({"access_token": "sk-mock-api-key"}).to_string(),
                                )));
                            }
                            assert_eq!(params["grant_type"], "authorization_code");
                            assert_eq!(params["client_id"], CODEX_CLIENT_ID);
                            let code = &params["code"];
                            let tok = if code == "pkce-code-1" {
                                "at-expired-once"
                            } else {
                                "at-device-ok"
                            };
                            let idt =
                                fake_jwt("cli@example.com", "acct-cli-1", "pro", 2_000_000_000);
                            return Ok(Response::new(full_body(
                                json!({
                                    "access_token": tok,
                                    "refresh_token": "rt-initial",
                                    "id_token": idt,
                                    "expires_in": 3600,
                                })
                                .to_string(),
                            )));
                        }
                        if path == "/backend-api/codex/responses" {
                            let auth = req
                                .headers()
                                .get(header::AUTHORIZATION)
                                .unwrap()
                                .to_str()
                                .unwrap()
                                .to_string();
                            if auth == "Bearer at-expired-once" {
                                let mut r =
                                    Response::new(full_body(r#"{"error":"token_expired"}"#));
                                *r.status_mut() = StatusCode::UNAUTHORIZED;
                                return Ok(r);
                            }
                            assert_eq!(auth, "Bearer at-refreshed");
                            assert_eq!(
                                req.headers().get("user-agent").unwrap().to_str().unwrap(),
                                "custom-codex-ua/0.179.0"
                            );
                            assert_eq!(
                                req.headers()
                                    .get(header::CONTENT_ENCODING)
                                    .unwrap()
                                    .to_str()
                                    .unwrap(),
                                "zstd"
                            );
                            let body = req.into_body().collect().await.unwrap().to_bytes();
                            assert_eq!(&body[..4], &[0x28, 0xB5, 0x2F, 0xFD]);

                            let sse = concat!(
                                "data: {\"type\":\"response.output_text.delta\",\"delta\":\"gateway-ok\"}\n\n",
                                "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-6-sol\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"gateway-ok\"}]}],\"usage\":{\"input_tokens\":12,\"output_tokens\":5,\"total_tokens\":17}}}\n\n"
                            );
                            let mut r = Response::new(full_body(sse));
                            r.headers_mut().insert(
                                header::CONTENT_TYPE,
                                HeaderValue::from_static("text/event-stream"),
                            );
                            return Ok(r);
                        }
                        let mut r = Response::new(full_body("not found"));
                        *r.status_mut() = StatusCode::NOT_FOUND;
                        Ok(r)
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(io, svc)
                    .await;
            });
        }
    });

    let pool = Arc::new(StandaloneHttpClient::new(Arc::new(
        ChatGptCookieStore::new(),
    )));
    let issuer = format!("http://{up_addr}");

    let dev_opts = LoginOptions {
        issuer: issuer.clone(),
        allow_private: true,
        ..Default::default()
    };
    let dev_acc = login_device_code(&pool, None, &dev_opts, |_, code| {
        assert_eq!(code, "CLI-9999");
    })
    .await
    .unwrap();
    assert_eq!(dev_acc.access_token, "at-device-ok");
    assert_eq!(dev_acc.email, "cli@example.com");
    assert_eq!(dev_acc.chatgpt_account_id, "acct-cli-1");

    let pkce_opts = LoginOptions {
        issuer: issuer.clone(),
        user_agent: Some("custom-codex-ua/0.179.0".to_string()),
        installation_id: Some("123e4567-e89b-42d3-a456-426614174000".to_string()),
        port: Some(0),
        no_browser: true,
        allow_private: true,
        ..Default::default()
    };
    let prepared = prepare_browser_pkce_login(&pkce_opts).await.unwrap();
    let auth_u = url::Url::parse(&prepared.authorize_url).unwrap();
    let q: std::collections::HashMap<String, String> = auth_u.query_pairs().into_owned().collect();
    assert_eq!(q["code_challenge_method"], "S256");
    assert_eq!(q["code_challenge"], pkce_s256_challenge(&prepared.verifier));
    let state_param = q["state"].clone();
    let cb_addr = prepared.callback_addr;

    tokio::spawn(async move {
        let cli = reqwest::Client::builder().no_proxy().build().unwrap();
        let cb_resp = cli
            .get(format!(
                "http://{cb_addr}/auth/callback?code=pkce-code-1&state={state_param}"
            ))
            .send()
            .await
            .unwrap();
        assert_eq!(cb_resp.status(), StatusCode::OK);
    });

    let mut pkce_acc = prepared
        .wait_and_exchange(&pool, None, &pkce_opts)
        .await
        .unwrap();
    let tmp_dir = std::env::temp_dir().join(format!("sub2api-cli-test-{}", std::process::id()));
    let auth_file = tmp_dir.join("auth.json");
    save_account_to_file(&auth_file, &mut pkce_acc).unwrap();

    let reloaded = load_account_from_file(&auth_file).unwrap();
    assert_eq!(
        reloaded.installation_id,
        "123e4567-e89b-42d3-a456-426614174000"
    );
    assert_eq!(reloaded.user_agent, "custom-codex-ua/0.179.0");

    let session = Arc::new(AuthSession::new(
        reloaded,
        Some(auth_file.clone()),
        pool.clone(),
        Some(issuer.clone()),
        None,
        None,
        None,
        true,
    ));
    let gw_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let gw_addr = spawn_local_gateway_on(
        gw_listener,
        Arc::new(LocalGatewayConfig {
            session,
            base_url: Some(format!("http://{up_addr}")),
            required_api_key: Some("local-secret".to_string()),
        }),
    )
    .unwrap();

    let cli = reqwest::Client::builder().no_proxy().build().unwrap();

    let r1 = cli
        .post(format!("http://{gw_addr}/v1/responses"))
        .header("Authorization", "Bearer local-secret")
        .json(&json!({
            "model": "gpt-6-sol",
            "instructions": "Be brief",
            "input": "hello",
            "stream": false
        }))
        .send()
        .await
        .unwrap();
    assert_eq!(r1.status(), StatusCode::OK);
    let r1_json: Value = r1.json().await.unwrap();
    assert_eq!(r1_json["id"], "resp_1");
    assert_eq!(*refresh_calls.lock().unwrap(), 1);

    let persisted = load_account_from_file(&auth_file).unwrap();
    assert_eq!(persisted.access_token, "at-refreshed");
    assert_eq!(persisted.refresh_token, "rt-rotated");

    let cc = cli
        .post(format!("http://{gw_addr}/v1/chat/completions"))
        .header("Authorization", "Bearer local-secret")
        .json(&json!({
            "model": "gpt-6-sol",
            "messages": [{"role": "user", "content": "hi"}]
        }))
        .send()
        .await
        .unwrap();
    assert_eq!(cc.status(), StatusCode::OK);
    let cc_json: Value = cc.json().await.unwrap();
    assert_eq!(cc_json["choices"][0]["message"]["content"], "gateway-ok");

    let get_ws = cli
        .get(format!("http://{gw_addr}/v1/responses"))
        .header("Authorization", "Bearer local-secret")
        .header("Upgrade", "websocket")
        .send()
        .await
        .unwrap();
    assert_eq!(get_ws.status(), StatusCode::NOT_FOUND);

    let _ = std::fs::remove_dir_all(&tmp_dir);
}

#[tokio::test]
async fn quota_and_reset_credits_list_and_idempotent_consume_over_cli_and_gateway() {
    let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up_listener.local_addr().unwrap();

    type SeenConsumeList = Vec<(String, Option<String>)>;
    let drop_first_consume = Arc::new(std::sync::atomic::AtomicBool::new(true));
    let seen_consume_ids: Arc<std::sync::Mutex<SeenConsumeList>> =
        Arc::new(std::sync::Mutex::new(Vec::new()));

    let drop_cl = drop_first_consume.clone();
    let seen_cl = seen_consume_ids.clone();

    tokio::spawn(async move {
        while let Ok((tcp, _)) = up_listener.accept().await {
            let drop_cl = drop_cl.clone();
            let seen_cl = seen_cl.clone();
            tokio::spawn(async move {
                let io = TokioIo::new(tcp);
                let svc = service_fn(move |req: Request<Incoming>| {
                    let drop_cl = drop_cl.clone();
                    let seen_cl = seen_cl.clone();
                    async move {
                        let path = req.uri().path().to_string();
                        assert_eq!(
                            req.headers()
                                .get(header::AUTHORIZATION)
                                .unwrap()
                                .to_str()
                                .unwrap(),
                            "Bearer at-quota-1"
                        );
                        assert_eq!(
                            req.headers()
                                .get("chatgpt-account-id")
                                .unwrap()
                                .to_str()
                                .unwrap(),
                            "acct-quota-1"
                        );
                        assert_eq!(
                            req.headers().get(header::ACCEPT).unwrap().to_str().unwrap(),
                            "application/json"
                        );
                        assert_eq!(
                            req.headers()
                                .get(header::ACCEPT_ENCODING)
                                .unwrap()
                                .to_str()
                                .unwrap(),
                            "zstd,gzip"
                        );
                        let wham_names: Vec<&str> =
                            req.headers().keys().map(|k| k.as_str()).collect();
                        let wpos = |n: &str| wham_names.iter().position(|&x| x == n).unwrap();
                        assert!(wpos("user-agent") < wpos("authorization"));
                        assert!(wpos("authorization") < wpos("chatgpt-account-id"));
                        assert!(wpos("chatgpt-account-id") < wpos("accept"));
                        assert!(wpos("accept") < wpos("accept-encoding"));

                        if path == "/backend-api/wham/usage" {
                            let body = json!({
                                "plan_type": "pro",
                                "rate_limit": {
                                    "allowed": true,
                                    "limit_reached": false,
                                    "primary_window": {
                                        "used_percent": 35.5,
                                        "limit_window_seconds": 18000,
                                        "reset_at": 1796003600
                                    },
                                    "secondary_window": {
                                        "used_percent": 12.0,
                                        "limit_window_seconds": 604800,
                                        "reset_at": 1796500000
                                    }
                                },
                                "rate_limit_reset_credits": { "available_count": 2 }
                            })
                            .to_string();
                            return Ok::<_, std::io::Error>(json_response(StatusCode::OK, body));
                        }

                        if path == "/backend-api/wham/rate-limit-reset-credits" {
                            let body = json!({
                                "available_count": 2,
                                "credits": [
                                    {
                                        "id": "rc_second",
                                        "status": "available",
                                        "granted_at": "2026-11-01T00:00:00Z",
                                        "expires_at": "2026-12-10T00:00:00Z",
                                        "title": "Second card"
                                    },
                                    {
                                        "id": "rc_first",
                                        "status": "available",
                                        "granted_at": "2026-11-01T00:00:00Z",
                                        "expires_at": "2026-12-01T00:00:00Z",
                                        "title": "First card"
                                    }
                                ]
                            })
                            .to_string();
                            return Ok(json_response(StatusCode::OK, body));
                        }

                        if path == "/backend-api/wham/rate-limit-reset-credits/consume" {
                            let raw = req.into_body().collect().await.unwrap().to_bytes();
                            let v: Value = serde_json::from_slice(&raw).unwrap();
                            let rid = v["redeem_request_id"].as_str().unwrap().to_string();
                            let cid = v
                                .get("credit_id")
                                .and_then(Value::as_str)
                                .map(ToString::to_string);
                            seen_cl.lock().unwrap().push((rid, cid.clone()));

                            if drop_cl.swap(false, std::sync::atomic::Ordering::SeqCst) {
                                return Err(std::io::Error::new(
                                    std::io::ErrorKind::ConnectionReset,
                                    "simulated mid-flight reset",
                                ));
                            }

                            let code = if cid.as_deref() == Some("rc_noop") {
                                "nothing_to_reset"
                            } else {
                                "reset"
                            };
                            let body = json!({
                                "code": code,
                                "windows_reset": if code == "reset" { 2 } else { 0 }
                            })
                            .to_string();
                            return Ok(json_response(StatusCode::OK, body));
                        }

                        let mut r = Response::new(full_body("not found"));
                        *r.status_mut() = StatusCode::NOT_FOUND;
                        Ok(r)
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(io, svc)
                    .await;
            });
        }
    });

    let mut acc = StoredAccount {
        access_token: "at-quota-1".to_string(),
        chatgpt_account_id: "acct-quota-1".to_string(),
        email: "pro@example.com".to_string(),
        plan_type: "pro".to_string(),
        installation_id: "550e8400-e29b-41d4-a716-446655440099".to_string(),
        ..Default::default()
    };
    acc.normalize(None).unwrap();

    let pool = Arc::new(StandaloneHttpClient::new(Arc::new(
        ChatGptCookieStore::new(),
    )));
    let base_url = format!("http://{up_addr}");
    let session = Arc::new(AuthSession::new(
        acc, None, pool, None, None, None, None, true,
    ));

    let (quota, _) = fetch_quota_usage(&session, Some(&base_url)).await.unwrap();
    assert_eq!(quota.plan_type, "pro");
    assert_eq!(quota.windows[0].key, "5h");
    assert_eq!(quota.windows[0].used_percent, 35.5);
    assert_eq!(quota.windows[1].key, "7d");
    assert_eq!(quota.available_reset_credits, Some(2));

    let (credits_list, _) = fetch_reset_credits(&session, Some(&base_url))
        .await
        .unwrap();
    assert_eq!(credits_list.available_count, 2);
    assert_eq!(credits_list.credits[0].id, "rc_first");
    assert_eq!(credits_list.credits[1].id, "rc_second");

    let spent = consume_reset_credit(&session, Some(&base_url), Some("rc_first"), None)
        .await
        .unwrap();
    assert!(spent.ok);
    assert_eq!(spent.outcome, "reset");
    assert_eq!(spent.windows_reset, 2);

    let seen = seen_consume_ids.lock().unwrap().clone();
    assert_eq!(seen.len(), 2);
    assert_eq!(seen[0].0, seen[1].0);
    assert_eq!(seen[0].1.as_deref(), Some("rc_first"));

    let gw_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let gw_addr = spawn_local_gateway_on(
        gw_listener,
        Arc::new(LocalGatewayConfig {
            session,
            base_url: Some(base_url),
            required_api_key: Some("gw-key".to_string()),
        }),
    )
    .unwrap();

    let cli = reqwest::Client::builder().no_proxy().build().unwrap();
    let gq: Value = cli
        .get(format!("http://{gw_addr}/v1/quota"))
        .header("Authorization", "Bearer gw-key")
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(gq["summary"]["windows"][0]["key"], "5h");

    let gl: Value = cli
        .get(format!("http://{gw_addr}/v1/reset-credits"))
        .header("Authorization", "Bearer gw-key")
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(gl["available_count"], 2);

    let noop_resp = cli
        .post(format!("http://{gw_addr}/v1/reset-credits/consume"))
        .header("Authorization", "Bearer gw-key")
        .json(&json!({ "credit_id": "rc_noop" }))
        .send()
        .await
        .unwrap();
    assert_eq!(noop_resp.status(), StatusCode::CONFLICT);
    let noop_json: Value = noop_resp.json().await.unwrap();
    assert_eq!(noop_json["outcome"], "nothing_to_reset");
}

#[test]
fn streaming_sse_byte_line_buffer_preserves_split_multibyte_utf8() {
    let frame = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"你好世界 🚀✨\"}\n\n";
    let mut line_buf = Vec::new();
    let mut out = String::new();
    for b in frame.as_bytes() {
        for delta in drain_sse_delta_lines(&mut line_buf, std::slice::from_ref(b)) {
            out.push_str(&delta);
        }
    }
    assert_eq!(out, "你好世界 🚀✨");
}
