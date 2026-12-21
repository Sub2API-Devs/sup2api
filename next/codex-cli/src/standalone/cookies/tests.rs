use super::*;

#[test]
fn filters_cookies_to_trusted_chatgpt_hosts_and_isolates_accounts() {
    let store = ChatGptCookieStore::new();
    let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
    let api = Url::parse("https://api.openai.com/v1/responses").unwrap();

    let headers_a = [
        HeaderValue::from_static("__cf_bm=bm_acct_a; Path=/; HttpOnly"),
        HeaderValue::from_static("__oailb=lb_acct_a; Path=/"),
        HeaderValue::from_static("cf_chl_2=chl3; Path=/"),
        HeaderValue::from_static("session_secret=drop_me; Path=/"),
    ];
    let headers_b = [
        HeaderValue::from_static("__cf_bm=bm_acct_b; Path=/; HttpOnly"),
        HeaderValue::from_static("__oailb=lb_acct_b; Path=/"),
    ];
    let scope_a = resolve_account_scope(
        None,
        None,
        &[("chatgpt-account-id".to_string(), "acct-a".to_string())],
    );
    let scope_b = resolve_account_scope(
        None,
        None,
        &[("chatgpt-account-id".to_string(), "acct-b".to_string())],
    );
    let scope_c = resolve_account_scope(
        None,
        None,
        &[("Authorization".to_string(), "Bearer tok-c".to_string())],
    );

    store.set_cookies(&scope_a, &mut headers_a.iter(), &chatgpt);
    store.set_cookies(&scope_a, &mut headers_a.iter(), &api);
    store.set_cookies(&scope_b, &mut headers_b.iter(), &chatgpt);

    assert!(store.cookie_header_for_url(&scope_a, &api).is_none());
    assert_eq!(
        store
            .cookie_header_for_url(&scope_a, &chatgpt)
            .unwrap()
            .to_str()
            .unwrap(),
        "__cf_bm=bm_acct_a; __oailb=lb_acct_a; cf_chl_2=chl3"
    );
    assert_eq!(
        store
            .cookie_header_for_url(&scope_b, &chatgpt)
            .unwrap()
            .to_str()
            .unwrap(),
        "__cf_bm=bm_acct_b; __oailb=lb_acct_b"
    );
    assert!(store.cookie_header_for_url(&scope_c, &chatgpt).is_none());
}

#[test]
fn enforces_per_host_cookie_count_and_value_size_limits() {
    let store = ChatGptCookieStore::new();
    let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();

    let oversize = format!("__cf_bm={}; Path=/", "x".repeat(MAX_COOKIE_VALUE_BYTES + 1));
    let oversize_hv = [HeaderValue::from_str(&oversize).unwrap()];
    store.set_cookies("acct:1", &mut oversize_hv.iter(), &chatgpt);
    assert!(store.cookie_header_for_url("acct:1", &chatgpt).is_none());

    let many: Vec<HeaderValue> = (0..40)
        .map(|i| HeaderValue::from_str(&format!("cf_chl_{i}=v{i}; Path=/")).unwrap())
        .collect();
    store.set_cookies("acct:1", &mut many.iter(), &chatgpt);
    let hdr = store.cookie_header_for_url("acct:1", &chatgpt).unwrap();
    assert_eq!(
        hdr.to_str().unwrap().split("; ").count(),
        MAX_COOKIES_PER_HOST
    );

    let update_hv = [HeaderValue::from_static("cf_chl_0=updated; Path=/")];
    store.set_cookies("acct:1", &mut update_hv.iter(), &chatgpt);
    let updated = store.cookie_header_for_url("acct:1", &chatgpt).unwrap();
    assert!(updated.to_str().unwrap().contains("cf_chl_0=updated"));
}

#[test]
fn isolates_cookies_on_proxy_or_identity_change_and_preserves_across_token_refresh() {
    let store = ChatGptCookieStore::new();
    let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
    let set_cf = [
        HeaderValue::from_static("__cf_bm=bm_proxy_a_user_1; Path=/; HttpOnly"),
        HeaderValue::from_static("cf_clearance=clr_proxy_a_user_1; Path=/"),
        HeaderValue::from_static("__oailb=lb_proxy_a_user_1; Path=/"),
    ];

    let headers_tok_1 = vec![
        (
            "authorization".to_string(),
            "Bearer access-tok-hour-1".to_string(),
        ),
        ("chatgpt-account-id".to_string(), "org-team-1".to_string()),
        (
            "x-codex-turn-metadata".to_string(),
            r#"{"installation_id":"550e8400-e29b-41d4-a716-446655440001"}"#.to_string(),
        ),
    ];
    let scope_initial = resolve_account_scope(
        Some("account:42"),
        Some("socks5://127.0.0.1:1080"),
        &headers_tok_1,
    );
    store.set_cookies(&scope_initial, &mut set_cf.iter(), &chatgpt);

    let scope_proxy_b = resolve_account_scope(
        Some("account:42"),
        Some("socks5://127.0.0.1:1081"),
        &headers_tok_1,
    );
    assert_ne!(scope_initial, scope_proxy_b);
    assert!(store
        .cookie_header_for_url(&scope_proxy_b, &chatgpt)
        .is_none());

    let scope_direct = resolve_account_scope(Some("account:42"), None, &headers_tok_1);
    assert_ne!(scope_initial, scope_direct);
    assert!(store
        .cookie_header_for_url(&scope_direct, &chatgpt)
        .is_none());

    let headers_new_inst = vec![
        (
            "authorization".to_string(),
            "Bearer access-tok-hour-1".to_string(),
        ),
        ("chatgpt-account-id".to_string(), "org-team-1".to_string()),
        (
            "x-codex-turn-metadata".to_string(),
            r#"{"installation_id":"660e8400-e29b-41d4-a716-446655440002"}"#.to_string(),
        ),
    ];
    let scope_new_inst = resolve_account_scope(
        Some("account:42"),
        Some("socks5://127.0.0.1:1080"),
        &headers_new_inst,
    );
    assert_ne!(scope_initial, scope_new_inst);
    assert!(store
        .cookie_header_for_url(&scope_new_inst, &chatgpt)
        .is_none());

    let headers_new_acct = vec![
        (
            "authorization".to_string(),
            "Bearer access-tok-hour-1".to_string(),
        ),
        ("chatgpt-account-id".to_string(), "org-team-2".to_string()),
        (
            "x-codex-turn-metadata".to_string(),
            r#"{"installation_id":"550e8400-e29b-41d4-a716-446655440001"}"#.to_string(),
        ),
    ];
    let scope_new_acct = resolve_account_scope(
        Some("account:42"),
        Some("socks5://127.0.0.1:1080"),
        &headers_new_acct,
    );
    assert_ne!(scope_initial, scope_new_acct);
    assert!(store
        .cookie_header_for_url(&scope_new_acct, &chatgpt)
        .is_none());

    let headers_tok_2 = vec![
        (
            "authorization".to_string(),
            "Bearer access-tok-hour-2-refreshed".to_string(),
        ),
        ("chatgpt-account-id".to_string(), "org-team-1".to_string()),
        (
            "x-codex-turn-metadata".to_string(),
            r#"{"installation_id":"550e8400-e29b-41d4-a716-446655440001"}"#.to_string(),
        ),
    ];
    let scope_rotated_tok = resolve_account_scope(
        Some("account:42"),
        Some("SOCKS5://127.0.0.1:1080"),
        &headers_tok_2,
    );
    assert_eq!(scope_initial, scope_rotated_tok);
    assert_eq!(
        store
            .cookie_header_for_url(&scope_rotated_tok, &chatgpt)
            .unwrap()
            .to_str()
            .unwrap(),
        "__cf_bm=bm_proxy_a_user_1; __oailb=lb_proxy_a_user_1; cf_clearance=clr_proxy_a_user_1"
    );

    let set_cflb = [HeaderValue::from_static("__cflb=cflb_worker_9; Path=/")];
    store.set_cookies(&scope_rotated_tok, &mut set_cflb.iter(), &chatgpt);
    store.evict_routing_affinity(&scope_rotated_tok);
    assert_eq!(
        store
            .cookie_header_for_url(&scope_rotated_tok, &chatgpt)
            .unwrap()
            .to_str()
            .unwrap(),
        "__cf_bm=bm_proxy_a_user_1; cf_clearance=clr_proxy_a_user_1"
    );
}
