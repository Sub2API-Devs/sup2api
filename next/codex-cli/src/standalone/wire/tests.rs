use super::*;
use crate::scope::parse_rfc4122_uuid_bytes;
use crate::standalone::env_info::default_sandbox;
use serde_json::json;

#[test]
fn builds_official_0179_responses_payload_and_ascii_turn_metadata() {
    let mut acc = StoredAccount {
        access_token: "at-local".to_string(),
        chatgpt_account_id: "acct-local".to_string(),
        installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
        ..Default::default()
    };
    acc.normalize(None).unwrap();

    let raw = r#"{"model":"gpt-6-sol","instructions":"用中文回答 🚀","input":"hello","temperature":0.5,"service_tier":"fast","stream_options":{"include_usage":true,"reasoning_summary_delivery":"sequential_cutoff"},"previous_response_id":"resp_1","generate":false,"prompt_cache_key":"conv-42"}"#.as_bytes();
    let http_built = build_codex_responses_request(&acc, None, None, None, raw).unwrap();
    assert_eq!(
        http_built.url,
        "https://chatgpt.com/backend-api/codex/responses"
    );
    let doc: Value = serde_json::from_slice(&http_built.body).unwrap();

    assert_eq!(doc["store"], Value::Bool(false));
    assert_eq!(doc["stream"], Value::Bool(true));
    assert_eq!(doc["service_tier"], Value::String("priority".to_string()));
    assert!(doc.get("type").is_none());
    assert!(doc.get("instructions").is_none());
    assert!(doc.get("temperature").is_none());
    assert!(doc.get("generate").is_none());
    assert_eq!(
        doc["stream_options"],
        json!({ "reasoning_summary_delivery": "sequential_cutoff" })
    );
    assert!(doc.get("previous_response_id").is_none());
    assert_eq!(doc["input"][0]["role"], "developer");
    assert_eq!(doc["input"][1]["role"], "user");
    assert_eq!(
        doc["prompt_cache_key"],
        doc["client_metadata"]["session_id"]
    );
    assert_eq!(
        doc["client_metadata"]["x-codex-installation-id"],
        "550e8400-e29b-41d4-a716-446655440000"
    );

    let tm_hdr = &http_built
        .headers
        .iter()
        .find(|(k, _)| k == "x-codex-turn-metadata")
        .unwrap()
        .1;
    assert!(tm_hdr.is_ascii());
    let tm_val: Value = serde_json::from_str(tm_hdr).unwrap();
    assert_eq!(tm_val["sandbox"], default_sandbox());
    assert_eq!(tm_val["request_kind"], "turn");
    assert_eq!(tm_val["auto_review_enabled"], Value::Bool(true));
}

#[test]
fn preserves_client_metadata_isolates_account_ids_and_strips_workspaces_and_trace_headers() {
    let mut acc1 = StoredAccount {
        access_token: "at-local-1".to_string(),
        chatgpt_account_id: "acct-local-1".to_string(),
        installation_id: "550e8400-e29b-41d4-a716-446655440077".to_string(),
        ..Default::default()
    };
    acc1.normalize(None).unwrap();
    let mut acc2 = StoredAccount {
        access_token: "at-local-2".to_string(),
        chatgpt_account_id: "acct-local-2".to_string(),
        installation_id: "660e8400-e29b-41d4-a716-446655440088".to_string(),
        ..Default::default()
    };
    acc2.normalize(None).unwrap();

    let raw_root_thread = "019ab73f-ef00-7abc-8def-0123456789ab";
    let raw_root_turn = "019ab73f-f0f4-7111-8222-333344445555";
    let raw_child_thread = "019ab740-0288-7333-8444-555566667777";
    let raw_child_turn = "019ab740-02ec-7555-8666-777788889999";
    let raw_msg_input = "msg_input_019ab740-02ec-7555-8666-777788889999";
    let base_text = "Base Codex instructions";
    let raw_base_msg_id = format!(
        "msg_{}",
        thread_content_uuid_v5(raw_root_thread, base_text.as_bytes())
    );

    let root_raw = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "prompt_cache_key": raw_root_thread,
        "conversation": "conv_strip_1",
        "conversation_id": "conv_strip_2",
        "moderation": "auto",
        "context_management": { "compact": true },
        "input": [
            { "id": raw_base_msg_id, "type": "message", "role": "developer", "content": [{ "type": "input_text", "text": base_text }] },
            { "id": raw_msg_input, "type": "message", "role": "user", "content": [{ "type": "input_text", "text": "user question" }] },
            { "id": "rs_019ab73f-f0fa-7bbb-8ccc-ddddeeeeffff", "type": "reasoning", "summary": [], "encrypted_content": "cipher" },
            { "id": "msg_019ab73f-f0fc-7ddd-8eee-ffff00001111", "type": "message", "role": "assistant", "content": [{ "type": "output_text", "text": "prior reply" }] }
        ],
        "client_metadata": {
            "x-codex-installation-id": "client-machine-id",
            "session_id": raw_root_thread,
            "thread_id": raw_root_thread,
            "turn_id": raw_root_turn,
            "root_turn_id": raw_root_turn,
            "x-codex-window-id": format!("{raw_root_thread}:3"),
            "x-codex-turn-state": "sticky-state-1",
            "x-openai-internal-codex-responses-lite": "true",
            "traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
            "tracestate": "vendor=leak",
            "x-codex-turn-metadata": json!({
                "installation_id": "client-machine-id",
                "session_id": raw_root_thread,
                "thread_id": raw_root_thread,
                "turn_id": raw_root_turn,
                "root_turn_id": raw_root_turn,
                "turn_started_at_unix_ms": 1_777_777_777_123i64,
                "request_kind": "compaction",
                "agent_name": "planner",
                "sandbox_mode": "workspace-write",
                "codex_version": "0.180.0",
                "workspaces": { "/repo/测试": { "latest_git_commit_hash": "deadbeef" } },
                "tool_namespaces_info": { "mcp": 3 }
            }).to_string()
        }
    }))
    .unwrap();

    let built_root = build_codex_responses_request(&acc1, None, None, None, &root_raw).unwrap();
    let built_root_acc2 =
        build_codex_responses_request(&acc2, None, None, None, &root_raw).unwrap();
    let doc_root: Value = serde_json::from_slice(&built_root.body).unwrap();
    let doc_root_acc2: Value = serde_json::from_slice(&built_root_acc2.body).unwrap();

    for stripped in [
        "conversation",
        "conversation_id",
        "moderation",
        "context_management",
    ] {
        assert!(
            doc_root.get(stripped).is_none(),
            "expected unsupported field {stripped} removed"
        );
    }

    let salted_inst = doc_root["client_metadata"]["x-codex-installation-id"]
        .as_str()
        .unwrap()
        .to_string();
    assert_eq!(salted_inst, "550e8400-e29b-41d4-a716-446655440077");
    assert_ne!(
        salted_inst,
        doc_root_acc2["client_metadata"]["x-codex-installation-id"]
            .as_str()
            .unwrap()
    );
    assert!(built_root
        .headers
        .iter()
        .any(|(k, v)| k == "x-codex-installation-id" && v == &salted_inst));

    let salted_root_thread = doc_root["client_metadata"]["thread_id"]
        .as_str()
        .unwrap()
        .to_string();
    let salted_root_turn = doc_root["client_metadata"]["turn_id"]
        .as_str()
        .unwrap()
        .to_string();
    assert!(salted_root_thread.starts_with("019ab73f-ef00-7"));
    assert_ne!(salted_root_thread, raw_root_thread);
    assert_eq!(
        doc_root["client_metadata"]["session_id"],
        salted_root_thread
    );
    assert_eq!(doc_root["prompt_cache_key"], salted_root_thread);
    assert_eq!(
        doc_root["client_metadata"]["x-codex-window-id"],
        format!("{salted_root_thread}:3")
    );
    assert_eq!(
        doc_root["client_metadata"]["root_turn_id"],
        salted_root_turn
    );
    // Default `guardian_credits_requested: "true"` injected automatically on non-guardian turns.
    assert_eq!(
        doc_root["client_metadata"]["guardian_credits_requested"],
        "true"
    );
    assert!(doc_root["client_metadata"]
        .get("x-codex-turn-state")
        .is_none());
    assert!(built_root
        .headers
        .iter()
        .any(|(k, v)| k == "x-codex-turn-state" && v == "sticky-state-1"));
    assert!(built_root
        .headers
        .iter()
        .any(|(k, v)| k == "x-openai-internal-codex-responses-lite" && v == "true"));
    // `traceparent` and `tracestate` are stripped from both client_metadata and outbound headers!
    assert!(doc_root["client_metadata"].get("traceparent").is_none());
    assert!(doc_root["client_metadata"].get("tracestate").is_none());
    assert!(!built_root
        .headers
        .iter()
        .any(|(k, _)| k == "traceparent" || k == "tracestate"));

    assert_eq!(
        doc_root["input"][0]["id"],
        format!(
            "msg_{}",
            thread_content_uuid_v5(&salted_root_thread, base_text.as_bytes())
        )
    );
    // `msg_input_<uuidv7>` is matched before `msg_` and salted per account while keeping timestamp!
    let salted_msg_input_1 = doc_root["input"][1]["id"].as_str().unwrap();
    let salted_msg_input_2 = doc_root_acc2["input"][1]["id"].as_str().unwrap();
    assert!(salted_msg_input_1.starts_with("msg_input_019ab740-02ec-7"));
    assert_ne!(salted_msg_input_1, raw_msg_input);
    assert_ne!(salted_msg_input_1, salted_msg_input_2);

    assert_eq!(
        doc_root["input"][2]["id"],
        "rs_019ab73f-f0fa-7bbb-8ccc-ddddeeeeffff"
    );
    assert_eq!(
        doc_root["input"][3]["id"],
        "msg_019ab73f-f0fc-7ddd-8eee-ffff00001111"
    );

    let body_tm: Value = serde_json::from_str(
        doc_root["client_metadata"]["x-codex-turn-metadata"]
            .as_str()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(body_tm["installation_id"], salted_inst);
    assert_eq!(body_tm["turn_started_at_unix_ms"], 1_777_777_777_123i64);
    assert_eq!(body_tm["window_number"], 3);
    assert_eq!(body_tm["request_kind"], "compaction");
    assert_eq!(body_tm["agent_name"], "/root");
    assert_eq!(body_tm["sandbox_mode"], "workspace-write");
    assert!(body_tm.get("codex_version").is_none());
    assert!(body_tm.get("workspaces").is_none());
    assert!(
        body_tm.get("tool_namespaces_info").is_none(),
        "turn_metadata_includes_tool_info defaults to false in 0.180.0"
    );

    let hdr_tm_str = &built_root
        .headers
        .iter()
        .find(|(k, _)| k == "x-codex-turn-metadata")
        .unwrap()
        .1;
    assert!(hdr_tm_str.is_ascii());
    let hdr_tm: Value = serde_json::from_str(hdr_tm_str).unwrap();
    assert!(hdr_tm.get("tool_namespaces_info").is_none());
    assert!(hdr_tm.get("workspaces").is_none());

    // Child subagent turn WITHOUT explicit `session_id` inherits `salted_parent_thread`,
    // and `memory_consolidation` emits `x-openai-memgen-request: true`!
    let child_raw = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "prompt_cache_key": format!("memory_consolidation:{raw_root_thread}"),
        "input": "subtask",
        "client_metadata": {
            "x-codex-installation-id": "client-machine-id",
            "thread_id": raw_child_thread,
            "turn_id": raw_child_turn,
            "parent_turn_id": raw_root_turn,
            "root_turn_id": raw_root_turn,
            "x-openai-subagent": "memory_consolidation",
            "traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
            "x-codex-turn-metadata": json!({
                "parent_thread_id": raw_root_thread,
                "forked_from_thread_id": raw_root_thread,
                "request_kind": "turn"
            }).to_string()
        }
    }))
    .unwrap();
    let built_child = build_codex_responses_request(&acc1, None, None, None, &child_raw).unwrap();
    let doc_child: Value = serde_json::from_slice(&built_child.body).unwrap();
    let child_tm: Value = serde_json::from_str(
        doc_child["client_metadata"]["x-codex-turn-metadata"]
            .as_str()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(
        doc_child["client_metadata"]["session_id"],
        salted_root_thread
    );
    assert_eq!(child_tm["session_id"], salted_root_thread);
    assert_eq!(
        doc_child["prompt_cache_key"],
        format!("memory_consolidation:{salted_root_thread}")
    );
    assert!(doc_child["client_metadata"].get("traceparent").is_none());
    assert!(!built_child
        .headers
        .iter()
        .any(|(k, _)| k == "traceparent" || k == "tracestate"));
    assert!(built_child
        .headers
        .iter()
        .any(|(k, v)| k == "x-openai-memgen-request" && v == "true"));
    assert!(built_child
        .headers
        .iter()
        .any(|(k, v)| k == "session-id" && v == &salted_root_thread));
    assert_eq!(
        doc_child["client_metadata"]["x-codex-parent-thread-id"],
        salted_root_thread
    );
    assert_eq!(child_tm["parent_thread_id"], salted_root_thread);
    assert!(child_tm.get("forked_from_thread_id").is_none());
    assert!(built_child
        .headers
        .iter()
        .any(|(k, v)| k == "x-codex-parent-thread-id" && v == &salted_root_thread));
    assert_eq!(
        doc_child["client_metadata"]["parent_turn_id"],
        salted_root_turn
    );
    assert_eq!(
        doc_child["client_metadata"]["root_turn_id"],
        salted_root_turn
    );
    assert_eq!(child_tm["parent_turn_id"], salted_root_turn);
    assert_eq!(child_tm["root_turn_id"], salted_root_turn);
    assert!(child_tm["turn_started_at_unix_ms"].as_i64().unwrap() > 0);

    // `guardian` subagent must NOT auto-inject `guardian_credits_requested: "true"`.
    let guardian_raw = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "input": "review safety",
        "client_metadata": {
            "x-openai-subagent": "guardian"
        }
    }))
    .unwrap();
    let built_guardian =
        build_codex_responses_request(&acc1, None, None, None, &guardian_raw).unwrap();
    let doc_guardian: Value = serde_json::from_slice(&built_guardian.body).unwrap();
    assert!(doc_guardian["client_metadata"]
        .get("guardian_credits_requested")
        .is_none());
}

#[test]
fn parses_profile_email_fallback_and_emits_fedramp_header() {
    use base64::engine::general_purpose::URL_SAFE_NO_PAD;
    use base64::Engine;

    let hdr = URL_SAFE_NO_PAD.encode(br#"{"alg":"none"}"#);
    let payload = URL_SAFE_NO_PAD.encode(
        json!({
            "exp": 1_900_000_000i64,
            "https://api.openai.com/profile": {
                "email": "fedramp-user@agency.gov"
            },
            "https://api.openai.com/auth": {
                "chatgpt_account_id": "acct-gov-1",
                "chatgpt_plan_type": "enterprise",
                "chatgpt_account_is_fedramp": true
            }
        })
        .to_string()
        .as_bytes(),
    );
    let id_tok = format!("{hdr}.{payload}.sig");

    let mut acc = StoredAccount {
        access_token: "at-gov".to_string(),
        id_token: id_tok,
        installation_id: "550e8400-e29b-41d4-a716-446655440011".to_string(),
        ..Default::default()
    };
    acc.normalize(None).unwrap();
    assert_eq!(acc.email, "fedramp-user@agency.gov");
    assert_eq!(acc.chatgpt_account_id, "acct-gov-1");
    assert_eq!(acc.plan_type, "enterprise");
    assert!(acc.is_fedramp());

    let built = build_codex_responses_request(
        &acc,
        None,
        None,
        None,
        br#"{"model":"gpt-6-sol","input":"hi"}"#,
    )
    .unwrap();
    assert!(built
        .headers
        .iter()
        .any(|(k, v)| k == "x-openai-fedramp" && v == "true"));

    let wham_hdrs = crate::standalone::wham::build_wham_headers(&acc, None, None, false);
    assert!(wham_hdrs
        .iter()
        .any(|(k, v)| k == "x-openai-fedramp" && v == "true"));
    assert!(wham_hdrs.iter().any(|(k, v)| k == "accept" && v == "*/*"));
}

#[test]
fn user_agent_os_aligns_turn_metadata_sandbox() {
    for (ua, client_sb, want_sb) in [
        (
            "codex_cli_rs/0.180.0 (Mac OS 15.5; arm64) Apple_Terminal/455",
            None,
            "seatbelt",
        ),
        (
            "codex_cli_rs/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
            None,
            "windows_sandbox",
        ),
        (
            "codex_cli_rs/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color",
            None,
            "seccomp",
        ),
        (
            "codex_cli_rs/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
            Some("landlock"),
            "windows_sandbox",
        ),
        (
            "codex_cli_rs/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
            Some("windows_restricted_token"),
            "windows_sandbox",
        ),
        (
            "codex_cli_rs/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
            Some("windows_elevated"),
            "windows_elevated",
        ),
        (
            "codex_cli_rs/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
            Some("windows_mxc"),
            "windows_mxc",
        ),
        (
            "codex_cli_rs/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color",
            Some("seatbelt"),
            "seccomp",
        ),
        (
            "codex_cli_rs/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color",
            Some("bwrap"),
            "seccomp",
        ),
        (
            "codex_cli_rs/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color",
            Some("docker"),
            "seccomp",
        ),
        (
            "codex_cli_rs/0.180.0 (Mac OS 15.4.1; arm64) iTerm.app/3.5.11",
            Some("bad"),
            "seatbelt",
        ),
        (
            "codex_cli_rs/0.180.0 (Mac OS 15.4.1; arm64) iTerm.app/3.5.11",
            Some("external"),
            "external",
        ),
        (
            "codex_cli_rs/0.180.0 (Mac OS 15.4.1; arm64) iTerm.app/3.5.11",
            Some("none"),
            "none",
        ),
    ] {
        let mut acc = StoredAccount {
            access_token: "at".to_string(),
            installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
            user_agent: ua.to_string(),
            ..Default::default()
        };
        acc.normalize(None).unwrap();
        let raw = match client_sb {
            Some(sb) => serde_json::to_vec(&json!({
                "model": "gpt-6-sol",
                "input": "hi",
                "client_metadata": {
                    "x-codex-turn-metadata": json!({ "sandbox": sb }).to_string()
                }
            }))
            .unwrap(),
            None => br#"{"model":"gpt-6-sol","input":"hi"}"#.to_vec(),
        };
        let built = build_codex_responses_request(&acc, None, None, None, &raw).unwrap();
        let doc: Value = serde_json::from_slice(&built.body).unwrap();
        let body_tm: Value = serde_json::from_str(
            doc["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(
            body_tm["sandbox"], want_sb,
            "ua={ua} client_sb={client_sb:?}"
        );
    }
}

#[test]
fn enforces_0179_field_whitelist_subagent_metadata_and_future_timestamp_guard() {
    let mut acc = StoredAccount {
        access_token: "at-local".to_string(),
        chatgpt_account_id: "acct-local".to_string(),
        installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
        ..Default::default()
    };
    acc.normalize(None).unwrap();
    let now_ms = unix_now_ms();
    let far_future_ms = now_ms + 30 * 60_000;
    let mut fb = [0x22u8; 16];
    put_uuidv7_ts_ms(&mut fb, far_future_ms);
    fb[6] = (fb[6] & 0x0f) | 0x70;
    fb[8] = (fb[8] & 0x3f) | 0x80;
    let far_future_uuid = format_uuid_bytes(&fb);

    // 1. Unknown top-level keys, invalid reasoning/text/include/stream_options/parallel_tool_calls/tools,
    //    future UUIDv7 / future turn_started_at_unix_ms, and collab_spawn subagent enrichment.
    let raw = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "input": "subagent work",
        "custom_sdk_private_key": { "leak": true },
        "metadata": { "tag": "bad" },
        "tools": "not-an-array",
        "parallel_tool_calls": "yes",
        "reasoning": {
            "effort": "super_ultra",
            "summary": "verbose_invalid",
            "unknown_subkey": 123
        },
        "text": {
            "verbosity": "extreme",
            "unknown_text_key": "drop"
        },
        "include": ["bad.field", 42, "reasoning.encrypted_content", "message.encrypted_content"],
        "stream_options": { "reasoning_summary_delivery": "auto", "include_usage": true },
        "client_metadata": {
            "thread_id": far_future_uuid,
            "x-openai-subagent": "collab_spawn",
            "x-codex-turn-metadata": json!({
                "request_kind": "invalid_kind",
                "sandbox_mode": "invalid_mode",
                "history_initialization": "bogus_init",
                "workspace_kind": "bogus_ws",
                "analytics_enabled": "not-a-bool",
                "agent_name": "/root/worker",
                "subagent_kind": "bogus_subagent_kind",
                "turn_started_at_unix_ms": far_future_ms,
                "forked_from_ordinal_exclusive": 7,
                "guardian_recorded_items": true,
                "history_ingest_requested": true,
                "subagent_source": "must_strip_0180_field"
            }).to_string()
        }
    }))
    .unwrap();

    let built = build_codex_responses_request(&acc, None, None, None, &raw).unwrap();
    let doc: Value = serde_json::from_slice(&built.body).unwrap();
    assert!(doc.get("custom_sdk_private_key").is_none());
    assert!(doc.get("metadata").is_none());
    assert!(doc.get("tools").is_none());
    assert_eq!(doc["parallel_tool_calls"], Value::Bool(false));
    assert_eq!(
        doc["reasoning"],
        json!({ "effort": "medium", "summary": "auto" })
    );
    assert!(doc.get("text").is_none());
    assert!(doc.get("stream_options").is_none());
    assert_eq!(
        doc["include"],
        json!(["reasoning.encrypted_content", "message.encrypted_content"])
    );

    let out_thread = doc["client_metadata"]["thread_id"].as_str().unwrap();
    let (tb, _) = parse_rfc4122_uuid_bytes(out_thread).unwrap();
    assert!(extract_uuidv7_ts_ms(&tb) <= now_ms + MAX_FUTURE_UUIDV7_SKEW_MS);

    let tm: Value = serde_json::from_str(
        doc["client_metadata"]["x-codex-turn-metadata"]
            .as_str()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(tm["request_kind"], "turn");
    assert_eq!(tm["sandbox_mode"], "workspace-write");
    assert_eq!(tm["history_initialization"], "new");
    assert!(tm.get("workspace_kind").is_none());
    assert_eq!(tm["analytics_enabled"], Value::Bool(false));
    assert_eq!(tm["agent_name"], "/root/worker");
    assert_eq!(tm["subagent_kind"], "thread_spawn");
    assert_eq!(tm["forked_from_ordinal_exclusive"], 7);
    assert_eq!(tm["guardian_recorded_items"], Value::Bool(true));
    assert_eq!(tm["history_ingest_requested"], Value::Bool(true));
    assert_eq!(tm["auto_review_enabled"], Value::Bool(false));
    assert!(tm.get("subagent_source").is_none());
    assert!(tm["turn_started_at_unix_ms"].as_i64().unwrap() <= now_ms + MAX_FUTURE_UUIDV7_SKEW_MS);

    // Root user turn rewrites invalid workspace_kind -> "projectless" and strips stray subagent_kind.
    let root_bad_raw = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "input": "root turn",
        "client_metadata": {
            "x-codex-turn-metadata": json!({
                "workspace_kind": "bogus_ws",
                "subagent_kind": "thread_spawn"
            }).to_string()
        }
    }))
    .unwrap();
    let built_rb = build_codex_responses_request(&acc, None, None, None, &root_bad_raw).unwrap();
    let doc_rb: Value = serde_json::from_slice(&built_rb.body).unwrap();
    let tm_rb: Value = serde_json::from_str(
        doc_rb["client_metadata"]["x-codex-turn-metadata"]
            .as_str()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(tm_rb["workspace_kind"], "projectless");
    assert!(tm_rb.get("subagent_kind").is_none());

    // 2. Guardian turn strips service_tier, x-codex-routing-hint, turn_trigger, sets thread_source=guardian_review & subagent_kind=guardian.
    let guardian_raw = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "service_tier": "fast",
        "input": "check command",
        "client_metadata": {
            "x-openai-subagent": "guardian",
            "x-codex-turn-metadata": json!({
                "turn_trigger": "user",
                "turn_started_at_unix_ms": (now_ms - 1000) as f64 + 0.75
            }).to_string()
        }
    }))
    .unwrap();
    let built_g = build_codex_responses_request(&acc, None, None, None, &guardian_raw).unwrap();
    let doc_g: Value = serde_json::from_slice(&built_g.body).unwrap();
    assert!(doc_g.get("service_tier").is_none());
    assert!(!built_g
        .headers
        .iter()
        .any(|(k, _)| k == "x-codex-routing-hint"));
    let tm_g: Value = serde_json::from_str(
        doc_g["client_metadata"]["x-codex-turn-metadata"]
            .as_str()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(tm_g["thread_source"], "guardian_review");
    assert_eq!(tm_g["subagent_kind"], "guardian");
    assert_eq!(tm_g["agent_name"], "/root");
    assert_eq!(tm_g["auto_review_enabled"], Value::Bool(false));
    assert!(tm_g.get("turn_trigger").is_none());
    assert_eq!(tm_g["turn_started_at_unix_ms"], now_ms - 1000);

    // 3. Memory request sets read-only + memory_consolidation thread_source/turn_trigger and omits agent_name & subagent_kind.
    let mem_raw = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "input": "consolidate",
        "client_metadata": {
            "x-openai-subagent": "memory_consolidation",
            "x-codex-turn-metadata": json!({
                "request_kind": "memory",
                "agent_name": "/root",
                "subagent_kind": "memory_consolidation"
            }).to_string()
        }
    }))
    .unwrap();
    let built_m = build_codex_responses_request(&acc, None, None, None, &mem_raw).unwrap();
    let doc_m: Value = serde_json::from_slice(&built_m.body).unwrap();
    let tm_m: Value = serde_json::from_str(
        doc_m["client_metadata"]["x-codex-turn-metadata"]
            .as_str()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(tm_m["sandbox_mode"], "read-only");
    assert_eq!(tm_m["thread_source"], "memory_consolidation");
    assert_eq!(tm_m["turn_trigger"], "memory_consolidation");
    assert!(tm_m.get("agent_name").is_none());
    assert!(tm_m.get("subagent_kind").is_none());
}

#[test]
fn strips_ws_pseudo_headers_without_promoting_to_http_headers() {
    let mut acc = StoredAccount {
        access_token: "at".to_string(),
        installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
        ..Default::default()
    };
    acc.normalize(None).unwrap();

    let raw = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "input": "hi",
        "client_metadata": {
            "ws_request_header_traceparent": "00-1111-2222-01",
            "ws_request_header_tracestate": "vendor=1",
            "ws_request_header_x_openai_internal_codex_responses_lite": "true",
            "ws_request_header_x_openai_memgen_request": "true",
            "ws_request_header_custom": "legacy",
            "x-codex-ws-stream-request-start-ms": "1777777777000",
            "x-openai-memgen-request": "false"
        }
    }))
    .unwrap();

    let built = build_codex_responses_request(&acc, None, None, None, &raw).unwrap();
    let doc: Value = serde_json::from_slice(&built.body).unwrap();
    let cm = doc["client_metadata"].as_object().unwrap();

    assert!(!cm.keys().any(|k| k.starts_with("ws_request_header_")));
    assert!(!cm.contains_key("x-codex-ws-stream-request-start-ms"));
    assert!(!cm.contains_key("x-openai-memgen-request"));
    assert!(!built.headers.iter().any(|(k, _)| {
        matches!(
            k.as_str(),
            "traceparent"
                | "tracestate"
                | "x-openai-internal-codex-responses-lite"
                | "x-openai-memgen-request"
        )
    }));
}

#[test]
fn parity_0179_role_message_key_order_persistent_effort_and_enum_normalizations() {
    let mut acc = StoredAccount {
        access_token: "at".to_string(),
        installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
        ..Default::default()
    };
    acc.normalize(None).unwrap();

    // 1. `"type":"message"` precedes `"id"` on generated developer/user message items,
    //    `configuration_update` strips dead `"id":"cu_..."`, `"persistent" -> "disabled"` on `gpt-6.3*`
    //    populates `"summary":"auto"` + `stream_options.reasoning_summary_delivery = "sequential_cutoff"`,
    //    `"request_kind":"thread_title" -> "turn"`, `"history_initialization":"resumed" -> "cold_resume"`.
    let raw_63 = serde_json::to_vec(&json!({
        "model": "gpt-6.3-astra",
        "instructions": "sys prompt",
        "reasoning": { "effort": "persistent" },
        "input": [
            { "id": "cu_019ab740-02ec-7555-8666-777788889999", "type": "configuration_update", "reasoning_effort": "low" },
            { "type": "message", "role": "user", "content": [{ "type": "input_text", "text": "hello" }] }
        ],
        "client_metadata": {
            "x-codex-turn-metadata": json!({
                "request_kind": "thread_title",
                "history_initialization": "resumed"
            }).to_string()
        }
    }))
    .unwrap();
    let built_63 = build_codex_responses_request(&acc, None, None, None, &raw_63).unwrap();
    let body_str = std::str::from_utf8(&built_63.body).unwrap();
    assert!(
        body_str.contains(r#"{"type":"message","id":"msg_"#),
        "role_message_item must serialize \"type\" before \"id\": {body_str}"
    );
    let doc_63: Value = serde_json::from_slice(&built_63.body).unwrap();
    assert!(doc_63["input"][1].get("id").is_none());
    assert_eq!(
        doc_63["reasoning"],
        json!({ "effort": "disabled", "summary": "auto" })
    );
    assert_eq!(
        doc_63["stream_options"],
        json!({ "reasoning_summary_delivery": "sequential_cutoff" })
    );
    let tm_63: Value = serde_json::from_str(
        doc_63["client_metadata"]["x-codex-turn-metadata"]
            .as_str()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(tm_63["request_kind"], "turn");
    assert_eq!(tm_63["thread_source"], "thread_title");
    assert_eq!(tm_63["history_initialization"], "cold_resume");
    assert_eq!(tm_63["reasoning_effort"], "disabled");

    // 2. Explicit valid `reasoning.summary` is preserved on `"disabled"` and `"none"`,
    //    and `"history_initialization":"forked"` normalizes to `"warm_fork"`.
    for (model, effort, summary, want_effort) in [
        ("gpt-6.3-astra", "disabled", "detailed", "disabled"),
        ("gpt-6-sol", "none", "concise", "none"),
    ] {
        let raw = serde_json::to_vec(&json!({
            "model": model,
            "input": "hi",
            "reasoning": { "effort": effort, "summary": summary },
            "client_metadata": {
                "x-codex-turn-metadata": json!({
                    "history_initialization": "forked"
                }).to_string()
            }
        }))
        .unwrap();
        let built = build_codex_responses_request(&acc, None, None, None, &raw).unwrap();
        let doc: Value = serde_json::from_slice(&built.body).unwrap();
        assert_eq!(
            doc["reasoning"],
            json!({ "effort": want_effort, "summary": summary })
        );
        assert_eq!(
            doc["stream_options"],
            json!({ "reasoning_summary_delivery": "sequential_cutoff" })
        );
        let tm: Value = serde_json::from_str(
            doc["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(tm["history_initialization"], "warm_fork");
    }
}

#[test]
fn sampling_request_id_and_predecessor_response_ids_emit_in_body_only_and_drop_in_order_over_8096()
{
    let root_idx = KNOWN_TURN_METADATA_KEYS
        .iter()
        .position(|&k| k == "root_turn_id")
        .unwrap();
    let samp_idx = KNOWN_TURN_METADATA_KEYS
        .iter()
        .position(|&k| k == "sampling_request_id")
        .unwrap();
    let pred_idx = KNOWN_TURN_METADATA_KEYS
        .iter()
        .position(|&k| k == "predecessor_response_ids")
        .unwrap();
    let sub_idx = KNOWN_TURN_METADATA_KEYS
        .iter()
        .position(|&k| k == "subagent_kind")
        .unwrap();
    assert!(root_idx < samp_idx && samp_idx < pred_idx && pred_idx < sub_idx);

    let mut acc = StoredAccount {
        access_token: "at".to_string(),
        installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
        ..Default::default()
    };
    acc.normalize(None).unwrap();

    // 1. Under 8096 bytes: both appear in body client_metadata["x-codex-turn-metadata"],
    //    and NEITHER appears in the HTTP header `x-codex-turn-metadata`.
    let samp_id = "11111111-2222-4333-8444-555555555555";
    let preds = vec![
        "resp_0123456789abcdef0123456789abcdef",
        "resp_fedcba9876543210fedcba9876543210",
    ];
    let raw_fit = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "input": "hello",
        "client_metadata": {
            "x-codex-turn-metadata": json!({
                "sampling_request_id": samp_id,
                "predecessor_response_ids": preds,
                "tool_namespaces_info": { "functions": { "name": "functions" } }
            }).to_string()
        }
    }))
    .unwrap();
    let built_fit = build_codex_responses_request(&acc, None, None, None, &raw_fit).unwrap();
    let doc_fit: Value = serde_json::from_slice(&built_fit.body).unwrap();
    let body_tm_fit: Value = serde_json::from_str(
        doc_fit["client_metadata"]["x-codex-turn-metadata"]
            .as_str()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(body_tm_fit["sampling_request_id"], samp_id);
    assert_eq!(body_tm_fit["predecessor_response_ids"], json!(preds));
    assert!(body_tm_fit.get("tool_namespaces_info").is_none());

    let hdr_tm_fit_str = &built_fit
        .headers
        .iter()
        .find(|(k, _)| k == "x-codex-turn-metadata")
        .unwrap()
        .1;
    let hdr_tm_fit: Value = serde_json::from_str(hdr_tm_fit_str).unwrap();
    assert!(hdr_tm_fit.get("sampling_request_id").is_none());
    assert!(hdr_tm_fit.get("predecessor_response_ids").is_none());

    // 2. Overflowing 8096 bytes due to predecessor_response_ids drops predecessor_response_ids
    //    FIRST while preserving sampling_request_id!
    let huge_preds: Vec<String> = (0..180).map(|i| format!("resp_{i:048x}")).collect();
    let raw_drop_preds = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "input": "hello",
        "client_metadata": {
            "x-codex-turn-metadata": json!({
                "sampling_request_id": samp_id,
                "predecessor_response_ids": huge_preds,
            }).to_string()
        }
    }))
    .unwrap();
    let built_drop_preds =
        build_codex_responses_request(&acc, None, None, None, &raw_drop_preds).unwrap();
    let doc_drop_preds: Value = serde_json::from_slice(&built_drop_preds.body).unwrap();
    let body_tm_str_1 = doc_drop_preds["client_metadata"]["x-codex-turn-metadata"]
        .as_str()
        .unwrap();
    assert!(body_tm_str_1.len() <= MAX_TURN_METADATA_BYTES);
    let body_tm_1: Value = serde_json::from_str(body_tm_str_1).unwrap();
    assert!(body_tm_1.get("predecessor_response_ids").is_none());
    assert_eq!(body_tm_1["sampling_request_id"], samp_id);

    // 3. Still > 8096 bytes even without predecessor_response_ids drops sampling_request_id SECOND
    //    before touching turn_trigger / other metadata!
    let padding_trigger = "t".repeat(7200);
    let oversize_samp_id = "s".repeat(300);
    let raw_drop_samp = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "input": "hello",
        "client_metadata": {
            "x-codex-turn-metadata": json!({
                "turn_trigger": padding_trigger,
                "sampling_request_id": oversize_samp_id,
                "predecessor_response_ids": ["resp_0123456789abcdef0123456789abcdef"],
            }).to_string()
        }
    }))
    .unwrap();
    let built_drop_samp =
        build_codex_responses_request(&acc, None, None, None, &raw_drop_samp).unwrap();
    let doc_drop_samp: Value = serde_json::from_slice(&built_drop_samp.body).unwrap();
    let body_tm_str_2 = doc_drop_samp["client_metadata"]["x-codex-turn-metadata"]
        .as_str()
        .unwrap();
    assert!(body_tm_str_2.len() <= MAX_TURN_METADATA_BYTES);
    let body_tm_2: Value = serde_json::from_str(body_tm_str_2).unwrap();
    assert!(body_tm_2.get("predecessor_response_ids").is_none());
    assert!(body_tm_2.get("sampling_request_id").is_none());
    assert_eq!(body_tm_2["turn_trigger"], padding_trigger);
}

#[test]
fn standalone_0180_parity_analytics_originator_parent_thread_and_service_tier_catalog() {
    assert_eq!(DEFAULT_TEST_MODEL, "gpt-6.3-astra");

    let mut acc = StoredAccount {
        access_token: "at".to_string(),
        chatgpt_account_id: "acct".to_string(),
        installation_id: "550e8400-e29b-41d4-a716-446655440000".to_string(),
        originator: "Codex Desktop".to_string(),
        ..Default::default()
    };
    acc.normalize(None).unwrap();

    // 1. Caller analytics_enabled:true, client_metadata.originator spoof, stray parent_thread_id,
    //    access_programs, request_country, and service_tier:"auto"/"default" are scrubbed/omitted.
    for omitted_tier in ["auto", "default"] {
        let raw = serde_json::to_vec(&json!({
            "model": "gpt-6.3-astra",
            "service_tier": omitted_tier,
            "access_programs": { "cyber": "daybreak_blue" },
            "request_country": "US",
            "input": "hello",
            "client_metadata": {
                "originator": "spoofed_third_party_cli",
                "x-codex-turn-metadata": json!({
                    "analytics_enabled": true,
                    "parent_thread_id": ""
                }).to_string()
            }
        }))
        .unwrap();
        let built = build_codex_responses_request(&acc, None, None, None, &raw).unwrap();
        let doc: Value = serde_json::from_slice(&built.body).unwrap();
        assert!(doc.get("service_tier").is_none());
        assert!(doc.get("access_programs").is_none());
        assert!(doc.get("request_country").is_none());
        assert_eq!(doc["client_metadata"]["originator"], "Codex Desktop");
        assert!(built
            .headers
            .iter()
            .any(|(k, v)| k == "originator" && v == "Codex Desktop"));
        assert!(built
            .headers
            .iter()
            .any(|(k, v)| k == "x-codex-routing-hint" && v == "model=gpt-6.3-astra"));

        let tm: Value = serde_json::from_str(
            doc["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(tm["analytics_enabled"], Value::Bool(false));
        assert!(tm.get("parent_thread_id").is_none());
    }

    // 2. ultrafast succeeds on the 4 server-catalog models and fails on unsupported models.
    let ok_ultra = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "service_tier": "ultrafast",
        "input": "hi"
    }))
    .unwrap();
    let built_ultra = build_codex_responses_request(&acc, None, None, None, &ok_ultra).unwrap();
    let doc_ultra: Value = serde_json::from_slice(&built_ultra.body).unwrap();
    assert_eq!(doc_ultra["service_tier"], "ultrafast");
    assert!(built_ultra
        .headers
        .iter()
        .any(|(k, v)| k == "x-codex-routing-hint" && v == "model=gpt-6.2-sol;tier=ultrafast"));

    let bad_ultra = serde_json::to_vec(&json!({
        "model": "gpt-6-sol",
        "service_tier": "ultrafast",
        "input": "hi"
    }))
    .unwrap();
    let err_ultra = build_codex_responses_request(&acc, None, None, None, &bad_ultra).unwrap_err();
    assert_eq!(
        err_ultra,
        "Model 'gpt-6-sol' does not support service_tier 'ultrafast'. Supported service tiers: priority (fast), flex."
    );

    let bad_fast = serde_json::to_vec(&json!({
        "model": "gpt-daybreak-red-latest",
        "service_tier": "fast",
        "input": "hi"
    }))
    .unwrap();
    let err_fast = build_codex_responses_request(&acc, None, None, None, &bad_fast).unwrap_err();
    assert_eq!(
        err_fast,
        "Model 'gpt-daybreak-red-latest' does not support service_tier 'fast'. Supported service tiers: flex."
    );

    let bad_type = serde_json::to_vec(&json!({
        "model": "gpt-6.3-astra",
        "service_tier": 123,
        "input": "hi"
    }))
    .unwrap();
    let err_type = build_codex_responses_request(&acc, None, None, None, &bad_type).unwrap_err();
    assert_eq!(
        err_type,
        "Invalid type for 'service_tier': expected a string."
    );
}
