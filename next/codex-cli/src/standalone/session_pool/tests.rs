use super::uuid_v7::uuid_v7_ts_ms;
use super::*;
use http::{HeaderMap, HeaderValue};
use serde_json::Value;
use std::thread;

#[test]
fn bounds_sessions_extends_owner_idle_ttl_and_expires_despite_overflow_borrows() {
    let pool = SessionPool::new();
    let cfg = SessionPoolConfig {
        pool_size: 4,
        ttl: Duration::from_millis(120),
        turn_pool_size: 5,
        turn_ttl: Duration::from_millis(120),
    };

    // 1. First 4 distinct conversations get 4 distinct slots.
    let mut first_four = Vec::new();
    for i in 0..4 {
        first_four.push(pool.resolve_id("account:1", &cfg, &format!("conv-{i}"), None));
    }
    assert_eq!(unique_count(&first_four), 4);
    for id in &first_four {
        assert_eq!(id.len(), 36);
        assert_eq!(&id[14..15], "7");
    }

    // 2. Conversations 5..24 MUST converge into the exact 4 active slots (no 5th ID!).
    let mut overflow = Vec::new();
    for i in 4..24 {
        overflow.push(pool.resolve_id("account:1", &cfg, &format!("conv-{i}"), None));
    }
    for id in &overflow {
        assert!(
            first_four.contains(id),
            "overflow conv created unexpected 5th session id {id}"
        );
    }

    // 3. Account 2 is completely isolated from Account 1.
    let acc2_id = pool.resolve_id("account:2", &cfg, "conv-0", None);
    assert!(!first_four.contains(&acc2_id));

    // 4. Primary owner hits (`conv-0`) extend slot 0's `idle_deadline`, while continuous
    //    overflow borrows (`conv-overflow-*`) MUST NOT extend slots 1..3 past `ttl`!
    let pinned_id = first_four[0].clone();
    for step in 0..4 {
        thread::sleep(Duration::from_millis(45));
        assert_eq!(
            pool.resolve_id("account:1", &cfg, "conv-0", None),
            pinned_id
        );
        let _ = pool.resolve_id("account:1", &cfg, &format!("conv-overflow-{step}"), None);
    }
    // >180ms elapsed (`ttl = 120ms`): slots 1..3 expired right on schedule despite
    // continuous overflow traffic, while `conv-0`'s actively used slot stays warm!
    let fresh_after_expiry = pool.resolve_id("account:1", &cfg, "brand-new-after-idle", None);
    assert!(
        !first_four.contains(&fresh_after_expiry),
        "expired slot must mint a fresh UUIDv7 even after overflow traffic"
    );
    assert_eq!(
        pool.resolve_id("account:1", &cfg, "conv-0", None),
        pinned_id
    );
}

#[test]
fn avoids_parent_collision_for_subagent_and_rewrites_headers_and_body_consistently() {
    let pool = SessionPool::new();
    let cfg = SessionPoolConfig {
        pool_size: 4,
        ttl: Duration::from_secs(600),
        turn_pool_size: 5,
        turn_ttl: Duration::from_secs(600),
    };

    let mut hdrs = HeaderMap::new();
    hdrs.insert("session-id", HeaderValue::from_static("raw-root-1"));
    hdrs.insert("thread-id", HeaderValue::from_static("raw-child-1"));
    hdrs.insert(
        "x-client-request-id",
        HeaderValue::from_static("raw-child-1"),
    );
    hdrs.insert(
        "x-codex-window-id",
        HeaderValue::from_static("raw-child-1:2"),
    );
    hdrs.insert(
        "x-codex-parent-thread-id",
        HeaderValue::from_static("raw-root-1"),
    );
    hdrs.insert(
        "x-codex-turn-metadata",
        HeaderValue::from_static(
            r#"{"session_id":"raw-root-1","thread_id":"raw-child-1","parent_thread_id":"raw-root-1","parent_turn_id":"raw-parent-turn","root_turn_id":"raw-parent-turn","turn_id":"raw-child-turn","window_id":"raw-child-1:2"}"#,
        ),
    );

    let body = serde_json::json!({
        "model": "gpt-6-sol",
        "prompt_cache_key": "raw-root-1",
        "client_metadata": {
            "session_id": "raw-root-1",
            "thread_id": "raw-child-1",
            "root_turn_id": "raw-parent-turn",
            "parent_turn_id": "raw-parent-turn",
            "turn_id": "raw-child-turn",
            "x-codex-window-id": "raw-child-1:2",
            "x-codex-parent-thread-id": "raw-root-1",
            "x-codex-turn-metadata": r#"{"session_id":"raw-root-1","thread_id":"raw-child-1","parent_thread_id":"raw-root-1","parent_turn_id":"raw-parent-turn","root_turn_id":"raw-parent-turn","turn_id":"raw-child-turn","window_id":"raw-child-1:2"}"#
        }
    });
    let raw_body = serde_json::to_vec(&body).unwrap();
    let updated = pool
        .rewrite_outbound_request("account:10", &cfg, &mut hdrs, Some(&raw_body))
        .expect("expected pooled body rewrite");
    let parsed: Value = serde_json::from_slice(&updated).unwrap();

    let out_sess = hdrs.get("session-id").unwrap().to_str().unwrap();
    let out_thr = hdrs.get("thread-id").unwrap().to_str().unwrap();
    let out_parent = hdrs
        .get("x-codex-parent-thread-id")
        .unwrap()
        .to_str()
        .unwrap();
    assert_eq!(out_sess, out_parent);
    assert_ne!(out_thr, out_parent);
    assert_eq!(
        hdrs.get("x-client-request-id").unwrap().to_str().unwrap(),
        out_thr
    );
    assert_eq!(
        hdrs.get("x-codex-window-id").unwrap().to_str().unwrap(),
        format!("{out_thr}:2")
    );
    let hdr_tm: Value =
        serde_json::from_str(hdrs.get("x-codex-turn-metadata").unwrap().to_str().unwrap()).unwrap();
    assert_ne!(hdr_tm["root_turn_id"], hdr_tm["turn_id"]);
    assert_eq!(hdr_tm["parent_turn_id"], "raw-parent-turn");
    assert_eq!(parsed["prompt_cache_key"], out_sess);
    assert_eq!(parsed["client_metadata"]["session_id"], out_sess);
    assert_eq!(parsed["client_metadata"]["thread_id"], out_thr);
    assert_eq!(
        parsed["client_metadata"]["root_turn_id"],
        hdr_tm["root_turn_id"]
    );
    assert_eq!(
        parsed["client_metadata"]["parent_turn_id"],
        "raw-parent-turn"
    );
    assert_eq!(parsed["client_metadata"]["turn_id"], hdr_tm["turn_id"]);
    assert_eq!(
        parsed["client_metadata"]["x-codex-window-id"],
        format!("{out_thr}:2")
    );
    let body_tm: Value = serde_json::from_str(
        parsed["client_metadata"]["x-codex-turn-metadata"]
            .as_str()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(body_tm["root_turn_id"], hdr_tm["root_turn_id"]);
    assert_eq!(body_tm["turn_id"], hdr_tm["turn_id"]);
}

#[test]
fn admits_real_root_user_turns_with_equal_turn_id_and_rotates_on_fixed_window() {
    let pool = SessionPool::new();
    let def = SessionPoolConfig::default();
    assert_eq!(def.pool_size, 4);
    assert_eq!(def.ttl, Duration::from_secs(240 * 60));
    assert_eq!(def.turn_pool_size, 5);
    assert_eq!(def.turn_ttl, Duration::from_secs(10 * 60));

    let cfg = SessionPoolConfig {
        pool_size: 4,
        ttl: Duration::from_secs(240 * 60),
        turn_pool_size: 5,
        turn_ttl: Duration::from_millis(120),
    };

    let send_user_turn = |conv: &str, turn: &str| -> (String, String, String) {
        let mut req_hdrs = HeaderMap::new();
        req_hdrs.insert("thread-id", HeaderValue::from_str(conv).unwrap());
        req_hdrs.insert("session-id", HeaderValue::from_str(conv).unwrap());
        req_hdrs.insert(
            "x-codex-turn-metadata",
            HeaderValue::from_str(&format!(
                r#"{{"session_id":"{conv}","thread_id":"{conv}","root_turn_id":"{turn}","turn_id":"{turn}","request_kind":"turn"}}"#
            ))
            .unwrap(),
        );
        let body = serde_json::json!({
            "model": "gpt-6-astra",
            "prompt_cache_key": conv,
            "client_metadata": {
                "session_id": conv,
                "thread_id": conv,
                "root_turn_id": turn,
                "turn_id": turn,
            }
        });
        let raw = serde_json::to_vec(&body).unwrap();
        let updated = pool
            .rewrite_outbound_request("account:49", &cfg, &mut req_hdrs, Some(&raw))
            .unwrap();
        let parsed: Value = serde_json::from_slice(&updated).unwrap();
        let thr = req_hdrs
            .get("thread-id")
            .unwrap()
            .to_str()
            .unwrap()
            .to_string();
        let tm: Value = serde_json::from_str(
            req_hdrs
                .get("x-codex-turn-metadata")
                .unwrap()
                .to_str()
                .unwrap(),
        )
        .unwrap();
        let rt = tm["root_turn_id"].as_str().unwrap().to_string();
        let ti = tm["turn_id"].as_str().unwrap().to_string();
        assert_eq!(parsed["client_metadata"]["root_turn_id"], rt);
        assert_eq!(parsed["client_metadata"]["turn_id"], ti);
        (thr, rt, ti)
    };

    // 1. Multi-turn on the SAME conversation (`conv-0` Turns 0..4):
    //    All 5 genuine user turns within quota MUST be admitted with `root_turn_id == turn_id`
    //    and advance to 5 distinct UUIDv7s instead of sticking to Turn 0's `root_turn_id`!
    let mut first_five_roots = Vec::new();
    for i in 0..5 {
        let (thr, rt, ti) = send_user_turn("conv-0", &format!("user-turn-{i}"));
        assert_eq!(
            rt, ti,
            "admitted root user turn {i} must emit official root_turn_id == turn_id"
        );
        assert_eq!(&rt[14..15], "7");
        assert!(uuid_v7_ts_ms(&thr).unwrap() <= uuid_v7_ts_ms(&rt).unwrap());
        // Same-turn tool continuation must keep exact `(rt, ti)`!
        let (_, cont_rt, cont_ti) = send_user_turn("conv-0", &format!("user-turn-{i}"));
        assert_eq!((cont_rt, cont_ti), (rt.clone(), ti.clone()));
        first_five_roots.push(rt);
    }
    assert_eq!(
        unique_count(&first_five_roots),
        5,
        "5 user turns on same conversation must advance through 5 distinct root_turn_ids"
    );

    // 2. Burst overflow turns 5..9 within the same 120ms fixed window borrow from the
    //    5 active `root_turn_id`s with `turn_id != root_turn_id` and DO NOT extend the window!
    for step in 5..10 {
        thread::sleep(Duration::from_millis(30));
        let (_, rt, ti) = send_user_turn("conv-0", &format!("overflow-turn-{step}"));
        if first_five_roots.contains(&rt) {
            assert_ne!(
                rt, ti,
                "overflow borrow must differentiate turn_id from borrowed root_turn_id"
            );
        }
    }

    // 3. Now >150ms elapsed since the initial 120ms window: even though overflow turns
    //    fired every 30ms with zero idle gap, the fixed window expired and the next real
    //    user turn immediately gets a fresh admitted `root_turn_id == turn_id`!
    let (_, fresh_rt, fresh_ti) = send_user_turn("conv-0", "post-window-real-user-turn");
    assert_eq!(fresh_rt, fresh_ti);
    assert!(
        !first_five_roots.contains(&fresh_rt),
        "fixed window must expire and mint a fresh root_turn_id despite continuous overflow traffic"
    );
}

#[test]
fn nested_subagents_share_root_turn_preserve_parent_turn_and_skip_memory_requests() {
    let pool = SessionPool::new();
    let cfg = SessionPoolConfig {
        pool_size: 4,
        ttl: Duration::from_secs(600),
        turn_pool_size: 5,
        turn_ttl: Duration::from_secs(600),
    };
    let old_root_thr = "019b0000-0000-7000-8000-000000000001";
    let old_root_turn = "019b0000-0001-7000-8000-000000000002";
    let old_child_thr = "019b0000-0002-7000-8000-000000000003";
    let old_child_turn = "019b0000-0003-7000-8000-000000000004";
    let old_gc_thr = "019b0000-0004-7000-8000-000000000005";
    let old_gc_turn = "019b0000-0005-7000-8000-000000000006";
    let old_ctx_win = "019b0000-0000-7000-8000-000000000099";

    let send = |thr: &str,
                sess: &str,
                parent_thr: Option<&str>,
                parent_turn: Option<&str>,
                root_turn: &str,
                turn: &str| {
        let mut h = HeaderMap::new();
        h.insert("thread-id", HeaderValue::from_str(thr).unwrap());
        h.insert("session-id", HeaderValue::from_str(sess).unwrap());
        if let Some(pt) = parent_thr {
            h.insert(
                "x-codex-parent-thread-id",
                HeaderValue::from_str(pt).unwrap(),
            );
        }
        let mut tm = serde_json::json!({
            "session_id": sess,
            "thread_id": thr,
            "context_window_id": old_ctx_win,
            "root_turn_id": root_turn,
            "turn_id": turn,
            "request_kind": "turn"
        });
        if let Some(pt) = parent_thr {
            tm["parent_thread_id"] = Value::String(pt.to_string());
        }
        if let Some(pturn) = parent_turn {
            tm["parent_turn_id"] = Value::String(pturn.to_string());
        }
        let tm_str = tm.to_string();
        h.insert(
            "x-codex-turn-metadata",
            HeaderValue::from_str(&tm_str).unwrap(),
        );
        let mut cm = serde_json::json!({
            "session_id": sess,
            "thread_id": thr,
            "root_turn_id": root_turn,
            "turn_id": turn,
            "x-codex-turn-metadata": tm_str
        });
        if let Some(pturn) = parent_turn {
            cm["parent_turn_id"] = Value::String(pturn.to_string());
        }
        let body = serde_json::json!({
            "model": "gpt-6-astra",
            "prompt_cache_key": sess,
            "client_metadata": cm
        });
        let raw = serde_json::to_vec(&body).unwrap();
        let out = pool
            .rewrite_outbound_request("account:99", &cfg, &mut h, Some(&raw))
            .unwrap();
        let parsed: Value = serde_json::from_slice(&out).unwrap();
        let out_tm: Value =
            serde_json::from_str(h.get("x-codex-turn-metadata").unwrap().to_str().unwrap())
                .unwrap();
        (h, parsed, out_tm)
    };

    // 1. Root turn -> Child subagent -> Grandchild subagent.
    let (rh, rp, rtm) = send(
        old_root_thr,
        old_root_thr,
        None,
        None,
        old_root_turn,
        old_root_turn,
    );
    let (ch, cp, ctm) = send(
        old_child_thr,
        old_root_thr,
        Some(old_root_thr),
        Some(old_root_turn),
        old_root_turn,
        old_child_turn,
    );
    let (gh, gp, gtm) = send(
        old_gc_thr,
        old_root_thr,
        Some(old_child_thr),
        Some(old_child_turn),
        old_root_turn,
        old_gc_turn,
    );

    let root_thr = rh.get("thread-id").unwrap().to_str().unwrap().to_string();
    let child_thr = ch.get("thread-id").unwrap().to_str().unwrap().to_string();
    let gc_thr = gh.get("thread-id").unwrap().to_str().unwrap().to_string();
    assert_ne!(root_thr, child_thr);
    assert_ne!(child_thr, gc_thr);

    let r_root = rtm["root_turn_id"].as_str().unwrap();
    let r_turn = rtm["turn_id"].as_str().unwrap();
    assert_eq!(
        r_root, r_turn,
        "admitted root user turn must satisfy root_turn_id == turn_id"
    );
    assert_eq!(ctm["root_turn_id"], r_root);
    assert_eq!(
        gtm["root_turn_id"], r_root,
        "grandchild must keep root's root_turn_id"
    );
    assert_eq!(
        ctm["parent_turn_id"], r_turn,
        "child parent_turn_id must match parent outbound turn_id"
    );
    assert_eq!(cp["client_metadata"]["parent_turn_id"], r_turn);
    assert_ne!(ctm["turn_id"], r_turn);
    assert_eq!(
        gtm["parent_turn_id"], ctm["turn_id"],
        "grandchild parent_turn_id must match child outbound turn_id"
    );
    assert_eq!(gp["client_metadata"]["parent_turn_id"], ctm["turn_id"]);
    assert_ne!(gtm["turn_id"], ctm["turn_id"]);
    assert_eq!(rp["client_metadata"]["root_turn_id"], r_root);

    // Monotonic UUIDv7 timestamps across thread -> context_window -> root -> child -> grandchild.
    assert!(
        uuid_v7_ts_ms(&root_thr).unwrap()
            <= uuid_v7_ts_ms(rtm["context_window_id"].as_str().unwrap()).unwrap()
    );
    assert!(uuid_v7_ts_ms(&root_thr).unwrap() <= uuid_v7_ts_ms(r_root).unwrap());
    assert!(
        uuid_v7_ts_ms(r_turn).unwrap() < uuid_v7_ts_ms(ctm["turn_id"].as_str().unwrap()).unwrap()
    );
    assert!(
        uuid_v7_ts_ms(ctm["turn_id"].as_str().unwrap()).unwrap()
            < uuid_v7_ts_ms(gtm["turn_id"].as_str().unwrap()).unwrap()
    );

    // 2. Memory consolidation (`request_kind: "memory"` without `root_turn_id`) must NOT get `root_turn_id` inserted.
    let mut mem_h = HeaderMap::new();
    mem_h.insert("thread-id", HeaderValue::from_static("mem-thr-1"));
    mem_h.insert(
        "session-id",
        HeaderValue::from_static("memory_consolidation:mem-thr-1"),
    );
    mem_h.insert(
        "x-codex-turn-metadata",
        HeaderValue::from_static(r#"{"session_id":"mem-thr-1","thread_id":"mem-thr-1","turn_id":"019c0000-0000-7000-8000-000000000010","request_kind":"memory"}"#),
    );
    let mem_body = serde_json::json!({
        "model": "gpt-6-astra",
        "client_metadata": {
            "session_id": "mem-thr-1",
            "thread_id": "mem-thr-1",
            "turn_id": "019c0000-0000-7000-8000-000000000010",
            "x-codex-turn-metadata": r#"{"session_id":"mem-thr-1","thread_id":"mem-thr-1","turn_id":"019c0000-0000-7000-8000-000000000010","request_kind":"memory"}"#
        }
    });
    let mem_out = pool
        .rewrite_outbound_request(
            "account:99",
            &cfg,
            &mut mem_h,
            Some(&serde_json::to_vec(&mem_body).unwrap()),
        )
        .unwrap();
    let mem_parsed: Value = serde_json::from_slice(&mem_out).unwrap();
    let mem_hdr_tm: Value = serde_json::from_str(
        mem_h
            .get("x-codex-turn-metadata")
            .unwrap()
            .to_str()
            .unwrap(),
    )
    .unwrap();
    assert!(mem_hdr_tm.get("root_turn_id").is_none());
    assert!(mem_parsed["client_metadata"].get("root_turn_id").is_none());
}

#[test]
fn root_turn_overflow_prefers_same_session_slot_without_cross_session_drift() {
    let pool = SessionPool::new();
    let cfg = SessionPoolConfig::default();
    let mut pairs: Vec<(String, String)> = Vec::new();
    for i in 0..10 {
        let old_id = format!("019b0000-{i:04x}-7000-8000-000000000001");
        let old_turn = format!("019b0000-{i:04x}-7000-8000-000000000002");
        let mut h = HeaderMap::new();
        h.insert("thread-id", HeaderValue::from_str(&old_id).unwrap());
        h.insert("session-id", HeaderValue::from_str(&old_id).unwrap());
        let tm_raw = format!(
            r#"{{"session_id":"{old_id}","thread_id":"{old_id}","root_turn_id":"{old_turn}","turn_id":"{old_turn}","request_kind":"turn"}}"#
        );
        h.insert(
            "x-codex-turn-metadata",
            HeaderValue::from_str(&tm_raw).unwrap(),
        );
        let body = serde_json::json!({
            "model": "gpt-6-astra",
            "prompt_cache_key": old_id,
            "client_metadata": {
                "session_id": old_id,
                "thread_id": old_id,
                "root_turn_id": old_turn,
                "turn_id": old_turn,
                "x-codex-turn-metadata": tm_raw
            }
        });
        let _ = pool
            .rewrite_outbound_request(
                "account:49",
                &cfg,
                &mut h,
                Some(&serde_json::to_vec(&body).unwrap()),
            )
            .unwrap();
        let thr = h.get("thread-id").unwrap().to_str().unwrap().to_string();
        let tm: Value =
            serde_json::from_str(h.get("x-codex-turn-metadata").unwrap().to_str().unwrap())
                .unwrap();
        let rt = tm["root_turn_id"].as_str().unwrap().to_string();
        let ti = tm["turn_id"].as_str().unwrap().to_string();
        assert!(uuid_v7_ts_ms(&thr).unwrap() <= uuid_v7_ts_ms(&rt).unwrap());
        if i < 5 {
            assert_eq!(
                rt, ti,
                "first 5 turns within quota must keep root_turn_id == turn_id"
            );
        } else {
            assert!(uuid_v7_ts_ms(&rt).unwrap() < uuid_v7_ts_ms(&ti).unwrap());
        }
        pairs.push((thr, rt));
    }
    // For sessions #5..#9 reusing session slots 1..3 & 0, their borrowed `root_turn_id`
    // must belong to that exact same `thread-id` without cross-session drift!
    assert_eq!(pairs[5], pairs[1]);
    assert_eq!(pairs[6], pairs[2]);
    assert_eq!(pairs[7], pairs[3]);
    assert_eq!(pairs[8].0, pairs[0].0);
    assert!(pairs[8].1 == pairs[0].1 || pairs[8].1 == pairs[4].1);
    assert_eq!(pairs[9], pairs[1]);
}

#[test]
fn rebinds_input_uuidv5_items_client_v7_timestamps_and_passthrough_turn_id() {
    let pool = SessionPool::new();
    let cfg = SessionPoolConfig::default();

    let orig_thr = "019b0000-0000-7000-8000-000000000001";
    let orig_turn = "019b0000-0000-7000-8000-000000000099";
    let tools_val =
        serde_json::json!([{"type":"function","name":"shell","parameters":{"type":"object"}}]);
    let tools_bytes = serde_json::to_vec(&tools_val).unwrap();
    let orig_at_id = format!(
        "at_{}",
        crate::standalone::wire::thread_content_uuid_v5(orig_thr, &tools_bytes)
    );
    let dev_text = "You are Codex.";
    let orig_dev_id = format!(
        "msg_{}",
        crate::standalone::wire::thread_content_uuid_v5(orig_thr, dev_text.as_bytes())
    );
    let orig_user_id = "msg_input_019b0000-0002-7000-8000-111122223333";
    let orig_fco_id = "fco_019b0000-0004-7000-8000-444455556666";

    let build_req = |extra_user: bool| {
        let mut h = HeaderMap::new();
        h.insert("thread-id", HeaderValue::from_static(orig_thr));
        h.insert("session-id", HeaderValue::from_static(orig_thr));
        let tm_raw = format!(
            r#"{{"session_id":"{orig_thr}","thread_id":"{orig_thr}","root_turn_id":"{orig_turn}","turn_id":"{orig_turn}","request_kind":"turn"}}"#
        );
        h.insert(
            "x-codex-turn-metadata",
            HeaderValue::from_str(&tm_raw).unwrap(),
        );
        let mut input = vec![
            serde_json::json!({"id": orig_at_id, "type": "additional_tools", "tools": tools_val}),
            serde_json::json!({"id": orig_dev_id, "type": "message", "role": "developer", "content": [{"type": "input_text", "text": dev_text}]}),
            serde_json::json!({
                "id": orig_user_id,
                "type": "message",
                "role": "user",
                "content": [{"type": "input_text", "text": "fix bug"}],
                "internal_chat_message_metadata_passthrough": {"turn_id": orig_turn}
            }),
            serde_json::json!({"type": "function_call", "call_id": "call_1", "name": "shell", "arguments": "{}"}),
            serde_json::json!({"id": orig_fco_id, "type": "function_call_output", "call_id": "call_1", "output": "ok"}),
        ];
        if extra_user {
            input.push(serde_json::json!({
                "id": "msg_input_019b0000-0006-7000-8000-777788889999",
                "type": "message",
                "role": "user",
                "content": [{"type": "input_text", "text": "turn 2"}]
            }));
        }
        let body = serde_json::json!({
            "model": "gpt-6-astra",
            "prompt_cache_key": orig_thr,
            "client_metadata": {
                "session_id": orig_thr,
                "thread_id": orig_thr,
                "root_turn_id": orig_turn,
                "turn_id": orig_turn,
                "x-codex-turn-metadata": tm_raw
            },
            "input": input
        });
        (h, serde_json::to_vec(&body).unwrap())
    };

    let (mut h1, raw1) = build_req(false);
    let out1 = pool
        .rewrite_outbound_request("account:77", &cfg, &mut h1, Some(&raw1))
        .unwrap();
    let p1: Value = serde_json::from_slice(&out1).unwrap();
    let pooled_thr = h1.get("thread-id").unwrap().to_str().unwrap().to_string();
    let thr_ts = uuid_v7_ts_ms(&pooled_thr).unwrap();
    let eff_turn = p1["client_metadata"]["turn_id"]
        .as_str()
        .unwrap()
        .to_string();

    assert_eq!(
        p1["input"][0]["id"],
        format!(
            "at_{}",
            crate::standalone::wire::thread_content_uuid_v5(&pooled_thr, &tools_bytes)
        )
    );
    assert_eq!(
        p1["input"][1]["id"],
        format!(
            "msg_{}",
            crate::standalone::wire::thread_content_uuid_v5(&pooled_thr, dev_text.as_bytes())
        )
    );
    let u1_id = p1["input"][2]["id"].as_str().unwrap().to_string();
    let fco1_id = p1["input"][4]["id"].as_str().unwrap().to_string();
    let u1_ts = uuid_v7_ts_ms(u1_id.strip_prefix("msg_input_").unwrap()).unwrap();
    let fco1_ts = uuid_v7_ts_ms(fco1_id.strip_prefix("fco_").unwrap()).unwrap();
    let turn_ts = uuid_v7_ts_ms(&eff_turn).unwrap();
    assert!(thr_ts < u1_ts && u1_ts < fco1_ts && fco1_ts <= turn_ts);
    assert!(u1_id.ends_with("8000-111122223333"));
    assert_eq!(
        p1["input"][2]["internal_chat_message_metadata_passthrough"]["turn_id"],
        eff_turn
    );

    // Turn 2 on the same conversation MUST keep the exact same prefix item IDs
    // (`at_`, `msg_`, `u1_id`, `fco1_id`, and Turn 1's mapped `passthrough.turn_id`)!
    let (mut h2, raw2) = build_req(true);
    let out2 = pool
        .rewrite_outbound_request("account:77", &cfg, &mut h2, Some(&raw2))
        .unwrap();
    let p2: Value = serde_json::from_slice(&out2).unwrap();
    assert_eq!(p2["input"][0]["id"], p1["input"][0]["id"]);
    assert_eq!(p2["input"][1]["id"], p1["input"][1]["id"]);
    assert_eq!(p2["input"][2]["id"], u1_id);
    assert_eq!(p2["input"][4]["id"], fco1_id);
    assert_eq!(
        p2["input"][2]["internal_chat_message_metadata_passthrough"]["turn_id"],
        eff_turn
    );

    // WebSocket prewarm (`generate: false` / `request_kind: "prewarm"`) pools `thread-id`
    // without burning a `RootTurnPool` quota slot or overwriting `turn_id: ""`.
    let mut pw_h = HeaderMap::new();
    pw_h.insert("thread-id", HeaderValue::from_static(orig_thr));
    pw_h.insert("session-id", HeaderValue::from_static(orig_thr));
    let pw_tm = format!(
        r#"{{"session_id":"{orig_thr}","thread_id":"{orig_thr}","turn_id":"","request_kind":"prewarm"}}"#
    );
    pw_h.insert(
        "x-codex-turn-metadata",
        HeaderValue::from_str(&pw_tm).unwrap(),
    );
    let pw_body = serde_json::json!({
        "type": "response.create",
        "model": "gpt-6-astra",
        "generate": false,
        "prompt_cache_key": orig_thr,
        "client_metadata": {
            "session_id": orig_thr,
            "thread_id": orig_thr,
            "turn_id": "",
            "x-codex-turn-metadata": pw_tm
        }
    });
    let pw_out = pool
        .rewrite_outbound_request(
            "account:77-pw",
            &SessionPoolConfig {
                pool_size: 4,
                ttl: Duration::from_secs(600),
                turn_pool_size: 1,
                turn_ttl: Duration::from_secs(600),
            },
            &mut pw_h,
            Some(&serde_json::to_vec(&pw_body).unwrap()),
        )
        .unwrap();
    let pw_parsed: Value = serde_json::from_slice(&pw_out).unwrap();
    assert_eq!(pw_parsed["client_metadata"]["turn_id"], "");
    assert!(pw_parsed["client_metadata"].get("root_turn_id").is_none());
    let pw_hdr_tm: Value =
        serde_json::from_str(pw_h.get("x-codex-turn-metadata").unwrap().to_str().unwrap()).unwrap();
    assert_eq!(pw_hdr_tm["turn_id"], "");
    assert!(pw_hdr_tm.get("root_turn_id").is_none());

    // Even when a HeaderMap retains stale handshake `x-codex-turn-metadata`
    // (such as `request_kind: "prewarm"`), a JSON body's own turn metadata
    // takes precedence and enters `RootTurnPool` cleanly.
    let t1_id = "0193f2a0-0000-7000-8000-0000000000a1";
    let t1_tm = format!(
        r#"{{"session_id":"{orig_thr}","thread_id":"{orig_thr}","turn_id":"{t1_id}","root_turn_id":"{t1_id}","request_kind":"turn"}}"#
    );
    let t1_body = serde_json::json!({
        "type": "response.create",
        "model": "gpt-6.3-astra",
        "prompt_cache_key": orig_thr,
        "client_metadata": {
            "session_id": orig_thr,
            "thread_id": orig_thr,
            "turn_id": t1_id,
            "root_turn_id": t1_id,
            "x-codex-turn-metadata": t1_tm
        }
    });
    let t1_out = pool
        .rewrite_outbound_request(
            "account:77-pw",
            &SessionPoolConfig {
                pool_size: 4,
                ttl: Duration::from_secs(600),
                turn_pool_size: 1,
                turn_ttl: Duration::from_secs(600),
            },
            &mut pw_h,
            Some(&serde_json::to_vec(&t1_body).unwrap()),
        )
        .unwrap();
    let t1_parsed: Value = serde_json::from_slice(&t1_out).unwrap();
    let t1_root = t1_parsed["client_metadata"]["root_turn_id"]
        .as_str()
        .unwrap();
    let t1_turn = t1_parsed["client_metadata"]["turn_id"].as_str().unwrap();
    assert!(!t1_root.is_empty());
    assert_ne!(t1_root, t1_id);
    assert_eq!(t1_root, t1_turn);
}
