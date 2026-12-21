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

    let turn1_compacted = br#"{
        "model":"gpt-6.2-sol",
        "input":[
            {"id":"msg_input_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]},
            {"type":"compaction","encrypted_content":"gAAAAABo..."}
        ]
    }"#;
    let s_comp = scan_responses_turn(turn1_compacted).unwrap();
    assert!(s_comp.is_tool_continuation);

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

    assert!(store
        .resolve_for_request("account:2", "thr-1", &s1_cont)
        .is_none());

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
