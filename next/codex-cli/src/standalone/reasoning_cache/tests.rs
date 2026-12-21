use std::sync::Arc;

use super::*;
use crate::standalone::cookies::ChatGptCookieStore;
use crate::standalone::turn_state::TurnStateStore;
use crate::stream_decode::{scan_bounded_sse_lines, MAX_STREAM_LINE_BUFFER_BYTES};

#[test]
fn caches_from_sse_and_backfills_tool_calls_and_messages_idempotently() {
    let cache = Arc::new(ReasoningCache::new());
    let ts = Arc::new(TurnStateStore::new());
    let cookies = Arc::new(ChatGptCookieStore::new());
    let enc1 =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";
    let enc2 =
        "gAAAAABpKLMNuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq99";

    let mut obs1 = ReasoningStreamObserver::new(
        "account:59".to_string(),
        "thr-1".to_string(),
        None,
        Some("text/event-stream"),
        cache.clone(),
        ts.clone(),
        cookies.clone(),
    );
    let sse1 = format!(
        "event: response.output_item.done\ndata: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_1\",\"type\":\"reasoning\",\"summary\":[{{\"type\":\"summary_text\",\"text\":\"plan\"}}],\"encrypted_content\":\"{enc1}\"}}}}\n\n\
         event: response.output_item.done\ndata: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{{\"type\":\"output_text\",\"text\":\"Checking file.\"}}]}}}}\n\n\
         event: response.output_item.done\ndata: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_1\",\"name\":\"read_file\",\"arguments\":\"{{}}\"}}}}\n\n"
    );
    obs1.observe_chunk(sse1.as_bytes());
    obs1.finish();

    let step2_dropped_msg = br#"{
        "model":"gpt-6.2-sol",
        "stream":true,
        "input":[
            {"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]},
            {"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"},
            {"id":"fco_1","type":"function_call_output","call_id":"call_1","output":"package main"}
        ]
    }"#;
    let (patched_a, cnt_a) = cache
        .backfill_request("account:59", "thr-1", step2_dropped_msg)
        .expect("should backfill before call_1");
    assert_eq!(cnt_a, 1);
    let doc_a: Value = serde_json::from_slice(&patched_a).unwrap();
    assert_eq!(doc_a["input"][1]["type"], "reasoning");
    assert_eq!(doc_a["input"][1]["encrypted_content"], enc1);
    assert!(doc_a["input"][1].get("id").is_none());
    assert_eq!(doc_a["input"][2]["type"], "function_call");

    let step2_with_msg = br#"{
        "model":"gpt-6.2-sol",
        "stream":true,
        "input":[
            {"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]},
            {"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking file."}]},
            {"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"},
            {"id":"fco_1","type":"function_call_output","call_id":"call_1","output":"package main"}
        ]
    }"#;
    let (patched_b, cnt_b) = cache
        .backfill_request("account:59", "thr-1", step2_with_msg)
        .expect("should backfill before assistant msg");
    assert_eq!(cnt_b, 1);
    let doc_b: Value = serde_json::from_slice(&patched_b).unwrap();
    assert_eq!(doc_b["input"].as_array().unwrap().len(), 5);
    assert_eq!(doc_b["input"][1]["type"], "reasoning");
    assert_eq!(doc_b["input"][1]["encrypted_content"], enc1);
    assert_eq!(doc_b["input"][2]["role"], "assistant");
    assert_eq!(doc_b["input"][3]["type"], "function_call");

    assert!(cache
        .backfill_request("account:59", "thr-1", &patched_b)
        .is_none());

    assert!(cache
        .backfill_request("account:76", "thr-1", step2_dropped_msg)
        .is_none());

    let mut obs2 = ReasoningStreamObserver::new(
        "account:59".to_string(),
        "thr-1".to_string(),
        None,
        Some("text/event-stream"),
        cache.clone(),
        ts,
        cookies,
    );
    let sse2 = format!(
        "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_2\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{enc2}\"}}}}\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"msg_2\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{{\"type\":\"output_text\",\"text\":\"All good.\"}}]}}}}\n"
    );
    obs2.observe_chunk(sse2.as_bytes());
    obs2.finish();

    let turn2 = br#"{
        "model":"gpt-6.2-sol",
        "stream":true,
        "input":[
            {"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"read main.go"}]},
            {"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"},
            {"id":"fco_1","type":"function_call_output","call_id":"call_1","output":"package main"},
            {"type":"message","role":"assistant","content":[{"type":"output_text","text":"All good."}]},
            {"id":"msg_u2","type":"message","role":"user","content":[{"type":"input_text","text":"thanks"}]}
        ]
    }"#;
    let (patched_t2, cnt_t2) = cache
        .backfill_request("account:59", "thr-1", turn2)
        .expect("should backfill both step 1 and step 2 reasoning items");
    assert_eq!(cnt_t2, 2);
    let doc_t2: Value = serde_json::from_slice(&patched_t2).unwrap();
    assert_eq!(doc_t2["input"][1]["encrypted_content"], enc1);
    assert_eq!(doc_t2["input"][4]["encrypted_content"], enc2);
}

#[test]
fn scan_bounded_sse_lines_discards_only_oversized_line_and_keeps_trailing_lines() {
    assert_eq!(MAX_STREAM_LINE_BUFFER_BYTES, 32 * 1024 * 1024);

    let mut buf = Vec::new();
    let mut discarding = false;
    let mut seen: Vec<String> = Vec::new();

    let chunk1 = format!("data: {}\ndata: ok-1\n\n", "x".repeat(100));
    scan_bounded_sse_lines(&mut buf, &mut discarding, chunk1.as_bytes(), 64, |line| {
        seen.push(String::from_utf8_lossy(line).to_string());
        false
    });
    assert!(!discarding);
    assert!(buf.is_empty());
    assert_eq!(seen, vec!["data: ok-1", ""]);

    seen.clear();
    scan_bounded_sse_lines(&mut buf, &mut discarding, &[b'a'; 40], 64, |_| false);
    assert!(!discarding);
    assert_eq!(buf.len(), 40);
    scan_bounded_sse_lines(&mut buf, &mut discarding, &[b'b'; 40], 64, |_| false);
    assert!(discarding);
    assert!(buf.is_empty());
    scan_bounded_sse_lines(&mut buf, &mut discarding, &[b'c'; 40], 64, |_| false);
    assert!(discarding);
    scan_bounded_sse_lines(
        &mut buf,
        &mut discarding,
        b"tail-of-oversized\ndata: ok-2\n",
        64,
        |line| {
            seen.push(String::from_utf8_lossy(line).to_string());
            false
        },
    );
    assert!(!discarding);
    assert!(buf.is_empty());
    assert_eq!(seen, vec!["data: ok-2"]);

    seen.clear();
    scan_bounded_sse_lines(&mut buf, &mut discarding, &[b'd'; 50], 64, |_| false);
    assert!(!discarding);
    scan_bounded_sse_lines(
        &mut buf,
        &mut discarding,
        b"01234567890123456789\ndata: ok-3\n",
        64,
        |line| {
            seen.push(String::from_utf8_lossy(line).to_string());
            false
        },
    );
    assert!(!discarding);
    assert!(buf.is_empty());
    assert_eq!(seen, vec!["data: ok-3"]);
}

#[test]
fn reasoning_observer_captures_trailing_items_after_33mib_oversized_sse_line() {
    let cache = Arc::new(ReasoningCache::new());
    let ts = Arc::new(TurnStateStore::new());
    let cookies = Arc::new(ChatGptCookieStore::new());
    let enc =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";

    let mut obs = ReasoningStreamObserver::new(
        "account:88".to_string(),
        "thr-big".to_string(),
        None,
        Some("text/event-stream"),
        cache.clone(),
        ts,
        cookies,
    );

    let mut huge_chunk = Vec::with_capacity((33 << 20) + 1024);
    huge_chunk.extend_from_slice(b"data: {\"type\":\"image\",\"b64\":\"");
    huge_chunk.resize(33 << 20, b'A');
    huge_chunk.extend_from_slice(b"\"}\n\n");
    let trailing = format!(
        "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_big\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{enc}\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_big\",\"type\":\"function_call\",\"call_id\":\"call_after_big\",\"name\":\"exec_command\",\"arguments\":\"{{}}\"}}}}\n\n"
    );
    huge_chunk.extend_from_slice(trailing.as_bytes());

    obs.observe_chunk(&huge_chunk);
    obs.finish();

    let next_req = br#"{"model":"gpt-6","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"go"}]},{"type":"function_call","call_id":"call_after_big","name":"exec_command","arguments":"{}"},{"type":"function_call_output","call_id":"call_after_big","output":"ok"}]}"#;
    let (_, count) = cache
        .backfill_request("account:88", "thr-big", next_req)
        .expect("trailing reasoning item after >32 MiB line must still be cached");
    assert_eq!(count, 1);
}
