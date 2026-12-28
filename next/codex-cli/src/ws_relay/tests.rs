use std::collections::HashSet;

use futures_util::{SinkExt, StreamExt};
use tokio::sync::mpsc;
use tokio_tungstenite::tungstenite::protocol::frame::coding::CloseCode;
use tokio_tungstenite::tungstenite::Error as WsError;

use super::conn_state::{now_unix_ms, turn_key, MAX_TRACKED_RESPONSE_IDS};
use super::*;
use crate::client_metadata_shuffle::{
    http_client_metadata_in_hashmap_order, rebuild_client_metadata, set_client_metadata,
    OBS_CTX_METADATA_KEY,
};
use crate::json_scan::scan_top_level_json_object;
use crate::wire_tap::{ObsCtx, WireTap};

fn state(max: Option<usize>, handshake_ts: Option<&str>) -> ConnState {
    ConnState::new(
        WireTap::noop(),
        ObsCtx::default(),
        None,
        max,
        handshake_ts.map(str::to_string),
        None,
    )
}

fn create(turn_id: &str, extra: &str) -> String {
    format!(
        r#"{{"type":"response.create","model":"gpt-6","stream":true,{extra}"input":[{{"type":"message","role":"user","content":[]}}],"store":false,"client_metadata":{{"turn_id":"{turn_id}","x-codex-ws-stream-request-start-ms":"1","thread_id":"th"}},"access_programs":null}}"#
    )
}

fn sent(o: Outbound) -> Value {
    match o {
        Outbound::Send(s) => serde_json::from_str(&s).unwrap(),
        Outbound::Reply(r) => panic!("unexpected local reply {r}"),
    }
}

#[test]
fn request_frames_splits_at_one_mib_and_keeps_extensions_per_fragment() {
    let small: Vec<Message> = request_frames(Utf8Bytes::from("x".repeat(FRAGMENT_SIZE))).collect();
    assert_eq!(small.len(), 1);
    assert!(matches!(&small[0], Message::Text(t) if t.len() == FRAGMENT_SIZE));

    let big = "y".repeat(FRAGMENT_SIZE * 2 + FRAGMENT_SIZE / 2);
    let frames: Vec<Message> = request_frames(Utf8Bytes::from(big)).collect();
    let expected = vec![
        Message::Frame(Frame::message_fragment(
            "y".repeat(FRAGMENT_SIZE),
            Data::Text,
            Fragment::More,
        )),
        Message::Frame(Frame::message_fragment(
            "y".repeat(FRAGMENT_SIZE),
            Data::Continue,
            Fragment::More,
        )),
        Message::Frame(Frame::message_fragment(
            "y".repeat(FRAGMENT_SIZE / 2),
            Data::Continue,
            Fragment::Final,
        )),
    ];
    assert_eq!(frames, expected);
}

#[test]
fn turn_tracker_carries_within_a_turn_and_clears_on_a_new_one() {
    let mut t = TurnTracker::with_handshake(Some("hs".into()));
    assert_eq!(
        t.on_request(Some("turn:a".into()), false, false).as_deref(),
        Some("hs")
    );
    t.capture("later-ignored");
    assert_eq!(
        t.on_request(Some("turn:a".into()), false, false).as_deref(),
        Some("hs")
    );
    assert_eq!(t.on_request(None, true, false).as_deref(), Some("hs"));
    assert_eq!(t.on_request(Some("turn:b".into()), false, false), None);
    t.capture("  ts-b  ");
    t.capture("ts-b2");
    assert_eq!(
        t.on_request(Some("turn:b".into()), false, false).as_deref(),
        Some("ts-b")
    );
    assert_eq!(t.on_request(Some("turn:c".into()), false, false), None);
}

#[test]
fn turn_tracker_prewarm_drops_the_handshake_state_and_hands_over_its_own() {
    let mut t = TurnTracker::with_handshake(Some("ts_conn".into()));
    assert_eq!(t.on_request(None, false, true), None);
    t.capture("ts_prewarm");
    assert_eq!(
        t.on_request(Some("turn:a".into()), false, false).as_deref(),
        Some("ts_prewarm")
    );
    t.capture("ts_turn_a");
    assert_eq!(
        t.on_request(Some("turn:a".into()), false, false).as_deref(),
        Some("ts_prewarm")
    );
    assert_eq!(t.on_request(Some("turn:b".into()), false, false), None);
}

#[test]
fn turn_tracker_without_a_key_does_not_carry_into_a_later_turn() {
    let mut t = TurnTracker::with_handshake(Some("hs".into()));
    assert_eq!(t.on_request(None, false, false).as_deref(), Some("hs"));
    t.capture("x");
    assert_eq!(t.on_request(None, false, false), None);
    t.capture("ts-2");
    assert_eq!(t.on_request(None, true, false).as_deref(), Some("ts-2"));
    assert_eq!(t.on_request(None, false, false), None);
    t.capture("ts-3");
    assert_eq!(
        t.on_request(Some("turn:z".into()), false, false).as_deref(),
        Some("ts-3")
    );
}

#[test]
fn turn_state_prefers_connection_captured_and_falls_back_to_plugin_except_on_prewarm() {
    let mut st = state(None, None);
    let first = sent(st.prepare_outbound(&create("t1", "")));
    assert!(first["client_metadata"].get(TURN_STATE_KEY).is_none());

    let with_plugin_ts = r#"{"type":"response.create","model":"gpt-6","stream":true,"input":[{"type":"message","role":"user","content":[]}],"client_metadata":{"turn_id":"t1","x-codex-turn-state":"ts-from-plugin"}}"#;
    let plugin_backed = sent(st.prepare_outbound(with_plugin_ts));
    assert_eq!(
        plugin_backed["client_metadata"][TURN_STATE_KEY],
        "ts-from-plugin"
    );

    st.observe_upstream(
        r#"{"type":"response.metadata","headers":{"X-Codex-Turn-State":["ts-conn-1"]}}"#,
    );
    let second = sent(st.prepare_outbound(with_plugin_ts));
    assert_eq!(second["client_metadata"][TURN_STATE_KEY], "ts-conn-1");

    let third = sent(st.prepare_outbound(&create("t2", "")));
    assert!(third["client_metadata"].get(TURN_STATE_KEY).is_none());

    let mut hs_pw = state(None, Some("from-101"));
    let pw_frame = r#"{"type":"response.create","model":"gpt-6","generate":false,"input":[],"client_metadata":{"turn_id":"","x-codex-turn-state":"ts-from-plugin"}}"#;
    let pw_sent = sent(hs_pw.prepare_outbound(pw_frame));
    assert!(pw_sent["client_metadata"].get(TURN_STATE_KEY).is_none());
    hs_pw.observe_upstream(
        r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-prewarm"}}"#,
    );
    let after_pw = sent(hs_pw.prepare_outbound(&create("t9", "")));
    assert_eq!(after_pw["client_metadata"][TURN_STATE_KEY], "ts-prewarm");
}

#[test]
fn tool_follow_up_keeps_turn_state_despite_a_new_turn_id() {
    let mut st = state(None, Some("ts-101"));
    let first = sent(st.prepare_outbound(&create("t1", "")));
    assert_eq!(first["client_metadata"][TURN_STATE_KEY], "ts-101");
    st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_1"}}"#);

    let follow_up = r#"{"type":"response.create","model":"gpt-6","stream":true,"previous_response_id":"resp_1","input":[{"type":"function_call_output","call_id":"c1","output":"ok"}],"client_metadata":{"turn_id":"t-other"}}"#;
    let v = sent(st.prepare_outbound(follow_up));
    assert_eq!(v["client_metadata"][TURN_STATE_KEY], "ts-101");

    let next = create("t-next", r#""previous_response_id":"resp_1","#);
    let v = sent(st.prepare_outbound(&next));
    assert!(v["client_metadata"].get(TURN_STATE_KEY).is_none());
}

#[test]
fn turn_key_falls_back_to_turn_metadata_and_user_anchor() {
    let body: Map<String, Value> = serde_json::from_str(
        r#"{"client_metadata":{"x-codex-turn-metadata":"{\"turn_id\":\"m1\"}"}}"#,
    )
    .unwrap();
    assert_eq!(turn_key(&body, b"{}").as_deref(), Some("turn:m1"));
    let raw = br#"{"input":[{"type":"message","role":"user","id":"u1","content":[]}]}"#;
    let body: Map<String, Value> = serde_json::from_slice(raw).unwrap();
    assert_eq!(turn_key(&body, raw).as_deref(), Some("anchor:1:0:u1"));
}

#[test]
fn restamps_request_start_ms_at_send_time() {
    let mut st = state(None, None);
    let before = now_unix_ms();
    let v = sent(st.prepare_outbound(&create("t1", "")));
    let stamped: u128 = v["client_metadata"][STREAM_REQUEST_START_MS_KEY]
        .as_str()
        .unwrap()
        .parse()
        .unwrap();
    assert!(stamped >= before && stamped <= now_unix_ms());
    assert_eq!(v["client_metadata"]["thread_id"], "th");
    assert_eq!(v["client_metadata"]["turn_id"], "t1");
    let keys: Vec<&String> = v.as_object().unwrap().keys().collect();
    assert_eq!(
        keys,
        [
            "type",
            "model",
            "stream",
            "input",
            "store",
            "client_metadata",
            "access_programs"
        ]
    );
}

#[test]
fn client_metadata_is_a_rust_hashmap_with_random_key_order() {
    let incoming = serde_json::json!({
        "a": "1", "b": "2", "c": "3", "d": "4", "e": "5", "f": "6", "g": "7", "h": "8",
        "x-codex-turn-state": "drop-me", "n": 5, "z": null
    });
    let mut orders = HashSet::new();
    for _ in 0..32 {
        let m = rebuild_client_metadata(Some(&incoming), Some("ts"), 42);
        assert_eq!(m.get(TURN_STATE_KEY).map(String::as_str), Some("ts"));
        assert_eq!(
            m.get(STREAM_REQUEST_START_MS_KEY).map(String::as_str),
            Some("42")
        );
        assert_eq!(m.get("n").map(String::as_str), Some("5"));
        assert!(!m.contains_key("z"));
        let mut body = Map::new();
        body.insert("type".into(), "response.create".into());
        set_client_metadata(&mut body, m);
        let order: Vec<String> = body["client_metadata"]
            .as_object()
            .unwrap()
            .keys()
            .cloned()
            .collect();
        orders.insert(order);
    }
    assert!(orders.len() > 1, "HashMap order should vary per request");
}

#[test]
fn client_metadata_is_inserted_before_access_programs_when_missing() {
    let mut st = state(None, None);
    let v = sent(st.prepare_outbound(
        r#"{"type":"response.create","model":"m","generate":false,"access_programs":null,"request_country":"US"}"#,
    ));
    let keys: Vec<&String> = v.as_object().unwrap().keys().collect();
    assert_eq!(
        keys,
        [
            "type",
            "model",
            "generate",
            "client_metadata",
            "access_programs",
            "request_country"
        ]
    );
}

#[test]
fn previous_response_id_must_belong_to_this_connection() {
    let mut st = state(None, None);
    let foreign = create("t1", r#""previous_response_id":"resp_other","#);
    let Outbound::Reply(reply) = st.prepare_outbound(&foreign) else {
        panic!("foreign previous_response_id must not go upstream");
    };
    let v: Value = serde_json::from_str(&reply).unwrap();
    assert_eq!(
        v,
        serde_json::json!({
            "type": "error",
            "status": 400,
            "error": {
                "type": "invalid_request_error",
                "code": "previous_response_not_found",
                "message": "Previous response with id 'resp_other' not found.",
                "param": "previous_response_id"
            }
        })
    );

    st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_mine"}}"#);
    let own = create("t1", r#""previous_response_id":"resp_mine","#);
    let v = sent(st.prepare_outbound(&own));
    assert_eq!(v["previous_response_id"], "resp_mine");

    let v = sent(st.prepare_outbound(&create("t1", r#""previous_response_id":null,"#)));
    assert!(v["previous_response_id"].is_null());
}

#[test]
fn outbound_limit_replies_locally_with_413() {
    let mut st = state(Some(64), None);
    let Outbound::Reply(r) = st.prepare_outbound(&create("t1", "")) else {
        panic!("over-limit message must not be sent");
    };
    let v: Value = serde_json::from_str(&r).unwrap();
    assert_eq!(v["status"], 413);
    assert_eq!(v["error"]["code"], "websocket_message_too_large");

    st.remember_response_id(&"r".repeat(80));
    let interrupt =
        r#"{"type":"response.interrupt","response_id":"r","mode":"discard_partial_items"}"#;
    let Outbound::Reply(r) =
        st.prepare_outbound(&interrupt.replace("\"r\"", &format!("\"{}\"", "r".repeat(80))))
    else {
        panic!("over-limit interrupt must not be sent");
    };
    assert!(r.contains("websocket_message_too_large"), "{r}");
    let mut open = state(None, None);
    let other = r#"{"type":"session.update","x":1}"#;
    assert_eq!(
        open.prepare_outbound(other),
        Outbound::Send(other.to_string())
    );
    assert_eq!(
        open.prepare_outbound("not json"),
        Outbound::Send("not json".into())
    );
}

#[test]
fn strips_sub2api_obs_ctx_and_emits_per_frame_ws_turn_done_without_rewriting_ids() {
    let (tap, mut rx) = WireTap::with_channel(8);
    let base_obs = ObsCtx {
        account_id: 42,
        proxy_fp: "0123456789abcdef".into(),
        thread_id: Some("thr-handshake".into()),
        logical_thread_id: None,
        turn_id: None,
        request_kind: Some("prewarm".into()),
        ..Default::default()
    };
    let mut st = ConnState::new(
        tap,
        base_obs,
        Some(25),
        None,
        Some("ts-101".into()),
        Some("\"etag-hs\"".into()),
    )
    .with_bridge_conn("wsc-777".into());

    let thread = "0193f2a0-0000-7000-8000-000000000101";
    let pw_msg = serde_json::json!({
        "type": "response.create",
        "model": "gpt-6.3-astra",
        "generate": false,
        "input": [],
        "prompt_cache_key": thread,
        "client_metadata": {
            "session_id": thread,
            "thread_id": thread,
            "turn_id": "",
            "__sub2api_obs_ctx": r#"{"thread_id":"0193f2a0-0000-7000-8000-000000000101","turn_id":"","request_kind":"prewarm"}"#
        }
    });
    let pw_out = sent(st.prepare_outbound(&pw_msg.to_string()));
    assert!(pw_out["client_metadata"]
        .get(OBS_CTX_METADATA_KEY)
        .is_none());
    assert!(pw_out["client_metadata"].get(TURN_STATE_KEY).is_none());
    assert_eq!(pw_out["client_metadata"]["thread_id"], thread);
    assert_eq!(pw_out["prompt_cache_key"], thread);

    st.observe_upstream(r#"{"type":"response.created","response":{"id":"warm_1"}}"#);
    let pw_started_1: Value =
        serde_json::from_slice(&rx.try_recv().expect("prewarm turn_started on created")).unwrap();
    assert_eq!(pw_started_1["ws_conn_id"], "wsc-777");

    st.observe_upstream(
        r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-warm"}}"#,
    );
    let pw_started_2: Value =
        serde_json::from_slice(&rx.try_recv().expect("prewarm turn_started on metadata")).unwrap();
    assert_eq!(pw_started_2["ws_conn_id"], "wsc-777");
    st.observe_upstream(r#"{"type":"response.completed","response":{"id":"warm_1"}}"#);

    let pw_ev: Value = serde_json::from_slice(&rx.try_recv().expect("prewarm turn_done")).unwrap();
    assert_eq!(pw_ev["kind"], "turn_done");
    assert_eq!(pw_ev["transport"], "ws");
    assert_eq!(pw_ev["ws_conn_id"], "wsc-777");
    assert_eq!(pw_ev["turn_state"], "ts-warm");

    let t1 = "0193f2a0-0000-7000-8000-000000000201";
    let turn1_msg = serde_json::json!({
        "type": "response.create",
        "model": "gpt-6.3-astra",
        "previous_response_id": "warm_1",
        "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]}],
        "prompt_cache_key": thread,
        "client_metadata": {
            "session_id": thread,
            "thread_id": thread,
            "turn_id": t1,
            "root_turn_id": t1,
            "__sub2api_obs_ctx": format!(r#"{{"thread_id":"{thread}","turn_id":"{t1}","request_kind":"turn"}}"#)
        }
    });
    let t1_out = sent(st.prepare_outbound(&turn1_msg.to_string()));
    assert!(t1_out["client_metadata"]
        .get(OBS_CTX_METADATA_KEY)
        .is_none());
    assert_eq!(t1_out["client_metadata"][TURN_STATE_KEY], "ts-warm");

    st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_t1"}}"#);
    let t1_started: Value =
        serde_json::from_slice(&rx.try_recv().expect("turn 1 turn_started")).unwrap();
    assert_eq!(t1_started["ws_conn_id"], "wsc-777");
    st.observe_upstream(
        r#"{"type":"response.completed","response":{"id":"resp_t1","usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}}"#,
    );
    let t1_ev: Value = serde_json::from_slice(&rx.try_recv().expect("turn 1 turn_done")).unwrap();
    assert_eq!(t1_ev["turn_id"], t1);
    assert_eq!(t1_ev["ws_conn_id"], "wsc-777");
    assert_eq!(t1_ev["usage"]["input_tokens"], 50);
}

#[test]
fn observe_upstream_tracks_ids_and_bounds_memory() {
    let mut st = state(None, None);
    st.observe_upstream(r#"{"type":"response.output_text.delta","delta":"resp_x"}"#);
    assert!(st.response_ids.is_empty());
    st.observe_upstream(r#"{"type":"response.completed","response":{"id":"resp_1","usage":{}}}"#);
    assert!(st.response_ids.contains("resp_1"));
    for i in 0..(MAX_TRACKED_RESPONSE_IDS + 10) {
        st.remember_response_id(&format!("r{i}"));
    }
    assert_eq!(st.response_ids.len(), MAX_TRACKED_RESPONSE_IDS);
    assert!(!st.response_ids.contains("resp_1"));
}

#[test]
fn http_client_metadata_gets_hashmap_order_and_keeps_the_rest() {
    let body = br#"{"model":"m","input":[],"client_metadata":{"a":"1","b":"2","c":"3","d":"4","e":"5","f":"6","g":"7","h":"8","__sub2api_obs_ctx":"{\"turn_id\":\"t1\"}"},"reasoning":null}"#;
    let mut orders = HashSet::new();
    for _ in 0..32 {
        let out = http_client_metadata_in_hashmap_order(body).unwrap();
        let v: Map<String, Value> = serde_json::from_slice(&out).unwrap();
        assert_eq!(
            v.keys().collect::<Vec<_>>(),
            ["model", "input", "client_metadata", "reasoning"]
        );
        let cm = v["client_metadata"].as_object().unwrap();
        assert_eq!(cm.len(), 8);
        assert!(cm.get(OBS_CTX_METADATA_KEY).is_none());
        orders.insert(cm.keys().cloned().collect::<Vec<_>>());
    }
    assert!(orders.len() > 1);
    assert!(http_client_metadata_in_hashmap_order(br#"{"model":"m"}"#).is_none());
    assert!(http_client_metadata_in_hashmap_order(b"not json").is_none());
}

#[test]
fn surgical_client_metadata_splice_leaves_floats_escapes_and_nested_keys_byte_for_byte_intact() {
    let prefix = r#"{"type":"response.create","model":"gpt-6","temperature":1.00,"top_p":1e+0,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"keep \u003ctag\u003e and \"client_metadata\":{\"nested\":1.00}"}]}],"tools":[ { "type" : "function" , "name" : "fn1" , "client_metadata" : { "keep_nested" : 2.50 } } ],"client_metadata":"#;
    let cm_raw = r#"{"a":"1","b":"2","__sub2api_obs_ctx":"{\"turn_id\":\"t1\"}"}"#;
    let suffix = r#" , "reasoning" : { "effort" : "high" } }"#;
    let full = format!("{prefix}{cm_raw}{suffix}");

    let http_out = http_client_metadata_in_hashmap_order(full.as_bytes()).unwrap();
    let http_str = std::str::from_utf8(&http_out).unwrap();
    assert!(http_str.starts_with(prefix));
    assert!(http_str.ends_with(suffix));
    assert!(!http_str.contains(OBS_CTX_METADATA_KEY));

    let mut st = state(None, Some("ts-surgical"));
    let Outbound::Send(ws_str) = st.prepare_outbound(&full) else {
        panic!("expected Outbound::Send");
    };
    assert!(ws_str.starts_with(prefix));
    assert!(ws_str.ends_with(suffix));
    assert!(!ws_str.contains(OBS_CTX_METADATA_KEY));
    let parsed_ws: Value = serde_json::from_str(&ws_str).unwrap();
    assert_eq!(parsed_ws["client_metadata"][TURN_STATE_KEY], "ts-surgical");
}

#[test]
fn interrupts_are_checked_against_this_connection_and_rebuilt() {
    let mut st = state(None, None);
    st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_1"}}"#);

    let sent = st.prepare_outbound(
        r#"{"mode":"discard_partial_items","extra":true,"response_id":"resp_1","type":"response.interrupt","stream_id":"s"}"#,
    );
    assert_eq!(
        sent,
        Outbound::Send(
            r#"{"type":"response.interrupt","response_id":"resp_1","mode":"discard_partial_items"}"#
                .into()
        )
    );
    assert_eq!(
        st.prepare_outbound(
            r#"{"type":"response.interrupt","response_id":"resp_1","mode":"keep_partial_items"}"#
        ),
        Outbound::Send(
            r#"{"type":"response.interrupt","response_id":"resp_1","mode":"discard_partial_items"}"#
                .into()
        )
    );
    assert_eq!(
        st.prepare_outbound(r#"{"type":"response.cancel","response_id":"resp_1"}"#),
        Outbound::Send(
            r#"{"type":"response.interrupt","response_id":"resp_1","mode":"discard_partial_items"}"#
                .into()
        )
    );

    for foreign in [
        r#"{"type":"response.interrupt","response_id":"resp_other","mode":"discard_partial_items"}"#,
        r#"{"type":"response.cancel","response_id":"resp_other"}"#,
        r#"{"type":"response.interrupt"}"#,
    ] {
        let Outbound::Reply(r) = st.prepare_outbound(foreign) else {
            panic!("foreign interrupt must not go upstream: {foreign}");
        };
        let v: Value = serde_json::from_str(&r).unwrap();
        assert_eq!(v["type"], "response.interrupt.failed");
        assert_eq!(v["error"]["code"], "response_not_found");
    }
}

#[tokio::test]
async fn upstream_reads_stop_while_the_core_queue_is_full() {
    use tokio_tungstenite::tungstenite::protocol::Role;
    use tokio_tungstenite::WebSocketStream;
    let (a, b) = tokio::io::duplex(1 << 20);
    let mut upstream_server = WebSocketStream::from_raw_socket(b, Role::Server, None).await;
    let client = WebSocketStream::from_raw_socket(a, Role::Client, None).await;
    for i in 0..20 {
        upstream_server
            .send(Message::text(format!("{{\"n\":{i}}}")))
            .await
            .unwrap();
    }
    let (tx, mut rx) = mpsc::channel::<Message>(2);
    let mut pump = UpstreamPump::new(client, tx, state(None, None));
    let mut never = futures_util::stream::pending::<Result<Message, WsError>>();
    let _ = tokio::time::timeout(
        std::time::Duration::from_millis(100),
        pump.next_local(&mut never),
    )
    .await;
    assert_eq!(rx.len(), 2);
    let mut got = Vec::new();
    while got.len() < 20 {
        let _ = tokio::time::timeout(
            std::time::Duration::from_millis(20),
            pump.next_local(&mut never),
        )
        .await;
        while let Ok(m) = rx.try_recv() {
            got.push(m.into_text().unwrap().to_string());
        }
    }
    assert_eq!(got[0], r#"{"n":0}"#);
    assert_eq!(got[19], r#"{"n":19}"#);
}

#[tokio::test]
async fn an_upstream_gone_without_close_closes_the_core_connection() {
    use tokio_tungstenite::tungstenite::protocol::Role;
    use tokio_tungstenite::WebSocketStream;
    let (core_io, local_io) = tokio::io::duplex(1 << 16);
    let mut core = WebSocketStream::from_raw_socket(core_io, Role::Client, None).await;
    let local = WebSocketStream::from_raw_socket(local_io, Role::Server, None).await;
    let (up_io, server_io) = tokio::io::duplex(1 << 16);
    let upstream = WebSocketStream::from_raw_socket(up_io, Role::Client, None).await;
    let mut server = WebSocketStream::from_raw_socket(server_io, Role::Server, None).await;
    server
        .send(Message::text(
            r#"{"type":"response.created","response":{"id":"r1"}}"#,
        ))
        .await
        .unwrap();
    drop(server);
    let relay = tokio::spawn(run(local, upstream, state(None, None)));
    let mut close = None;
    while let Ok(Some(Ok(m))) =
        tokio::time::timeout(std::time::Duration::from_secs(5), core.next()).await
    {
        if let Message::Close(frame) = m {
            close = frame;
            break;
        }
    }
    let frame = close.expect("the core got a Close");
    assert_eq!(frame.code, CloseCode::Error);
    assert_eq!(frame.reason.as_str(), "upstream connection lost");
    tokio::time::timeout(std::time::Duration::from_secs(10), relay)
        .await
        .expect("the relay ended")
        .unwrap();
}

#[tokio::test]
async fn binary_frames_from_local_or_upstream_are_rejected_even_when_valid_utf8() {
    use tokio_tungstenite::tungstenite::protocol::Role;
    use tokio_tungstenite::WebSocketStream;

    // 1. Valid UTF-8 `Message::Binary` from Core -> Bridge MUST be rejected with
    // `CloseCode::Unsupported` and never forwarded upstream!
    for payload in [
        br#"{"type":"response.create","model":"gpt-6"}"#.to_vec(),
        vec![0xff, 0xfe, 0xfd],
    ] {
        let (core_io, local_io) = tokio::io::duplex(1 << 16);
        let mut core = WebSocketStream::from_raw_socket(core_io, Role::Client, None).await;
        let local = WebSocketStream::from_raw_socket(local_io, Role::Server, None).await;
        let (up_io, server_io) = tokio::io::duplex(1 << 16);
        let upstream = WebSocketStream::from_raw_socket(up_io, Role::Client, None).await;
        let mut server = WebSocketStream::from_raw_socket(server_io, Role::Server, None).await;

        let relay = tokio::spawn(run(local, upstream, state(None, None)));
        core.send(Message::Binary(payload.into())).await.unwrap();

        let mut close_frame = None;
        while let Ok(Some(Ok(m))) =
            tokio::time::timeout(std::time::Duration::from_secs(5), core.next()).await
        {
            if let Message::Close(cf) = m {
                close_frame = cf;
                break;
            }
        }
        let cf = close_frame.expect("expected CloseCode::Unsupported on inbound binary frame");
        assert_eq!(cf.code, CloseCode::Unsupported);

        tokio::time::timeout(std::time::Duration::from_secs(5), relay)
            .await
            .unwrap()
            .unwrap();
        while let Some(item) = server.next().await {
            assert!(
                item.is_err(),
                "upstream must never receive inbound binary frames: {item:?}"
            );
        }
    }

    // 2. `Message::Binary` from Upstream -> Core MUST be treated as a protocol error
    // (`responses_websocket.rs:1313-1315`), terminating the relay with `CloseCode::Error`
    // and never forwarding binary bytes to Core!
    let (core_io, local_io) = tokio::io::duplex(1 << 16);
    let mut core = WebSocketStream::from_raw_socket(core_io, Role::Client, None).await;
    let local = WebSocketStream::from_raw_socket(local_io, Role::Server, None).await;
    let (up_io, server_io) = tokio::io::duplex(1 << 16);
    let upstream = WebSocketStream::from_raw_socket(up_io, Role::Client, None).await;
    let mut server = WebSocketStream::from_raw_socket(server_io, Role::Server, None).await;

    let relay = tokio::spawn(run(local, upstream, state(None, None)));
    server
        .send(Message::Binary(b"{\"unexpected\":true}".to_vec().into()))
        .await
        .unwrap();

    let mut close_frame = None;
    while let Ok(Some(Ok(m))) =
        tokio::time::timeout(std::time::Duration::from_secs(5), core.next()).await
    {
        assert!(
            !matches!(m, Message::Binary(_)),
            "upstream binary frame must never be forwarded to Core"
        );
        if let Message::Close(cf) = m {
            close_frame = cf;
            break;
        }
    }
    let cf = close_frame.expect("expected CloseCode::Error on upstream binary frame");
    assert_eq!(cf.code, CloseCode::Error);
    tokio::time::timeout(std::time::Duration::from_secs(5), relay)
        .await
        .unwrap()
        .unwrap();
}

#[test]
fn duplicate_top_level_keys_and_non_string_previous_response_id_never_smuggle_cross_tenant_ids() {
    let mut st = state(None, Some("ts-hs"));
    st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_own"}}"#);

    for dup_json in [
        r#"{"type":"response.create","type":"response.create"}"#,
        r#"{"previous_response_id":null,"previous_response_id":null}"#,
        r#"{"stream_id":"s1","stream_id":"s2"}"#,
        r#"{"response_id":"r1","response_id":"r2"}"#,
        r#"{"generate":false,"generate":true}"#,
        r#"{"input":[],"input":[]}"#,
        r#"{"client_metadata":{},"client_metadata":{}}"#,
        r#"{"access_programs":null,"access_programs":[]}"#,
        r#"{"request_country":"US","request_country":"CA"}"#,
        r#"{"type":"response.create","previous_response_id":123}"#,
        r#"{"type":"response.create","previous_response_id":["resp_own"]}"#,
    ] {
        assert!(scan_top_level_json_object(dup_json.as_bytes()).is_none());
    }

    for rejected in [
        r#"{"type":"response.create","previous_response_id":null,"previous_response_id":"resp_victim","input":[]}"#,
        r#"{"type":"response.create","previous_response_id":"resp_own","previous_response_id":"resp_victim","input":[]}"#,
        r#"{"type":"response.create","previous_response_id":null,"previous_response_\u0069d":"resp_victim","input":[]}"#,
        r#"{"type":"noop","previous_response_id":"resp_victim","type":"response.create","input":[]}"#,
        r#"{"type":"response.create","previous_response_id":9999,"input":[]}"#,
        r#"{"type":"response.create","previous_response_id":["resp_victim"],"input":[]}"#,
    ] {
        let Outbound::Reply(reply) = st.prepare_outbound(rejected) else {
            panic!("expected local rejection: {rejected}");
        };
        let v: Value = serde_json::from_str(&reply).unwrap();
        assert_eq!(v["error"]["code"], "previous_response_not_found");
    }

    let last_null = r#"{"type":"response.create","previous_response_id":"resp_victim","previous_response_id":null,"input":[]}"#;
    let Outbound::Send(out_null) = st.prepare_outbound(last_null) else {
        panic!("expected Outbound::Send");
    };
    assert!(!out_null.contains("resp_victim"));

    let dup_type = r#"{"type":"response.create","previous_response_id":"resp_victim","type":"session.update"}"#;
    let Outbound::Send(out_type) = st.prepare_outbound(dup_type) else {
        panic!("expected Outbound::Send");
    };
    assert!(!out_type.contains("response.create"));
}

#[test]
fn http_client_metadata_omits_empty_property_when_stripping_obs_ctx_leaves_map_empty() {
    let only = br#"{"client_metadata":{"__sub2api_obs_ctx":"{\"turn_id\":\"t1\"}"}}"#;
    let out_only = http_client_metadata_in_hashmap_order(only).unwrap();
    let v_only: Value = serde_json::from_slice(&out_only).unwrap();
    assert_eq!(v_only, serde_json::json!({}));

    let first = br#"{"client_metadata":{"__sub2api_obs_ctx":"{}","null_k":null}, "temperature":1.00,"text":"\u003chi\u003e"}"#;
    let out_first = http_client_metadata_in_hashmap_order(first).unwrap();
    assert_eq!(
        std::str::from_utf8(&out_first).unwrap(),
        r#"{"temperature":1.00,"text":"\u003chi\u003e"}"#
    );

    let mid =
        br#"{"model":"gpt-6","temperature":1.00, "client_metadata":{"__sub2api_obs_ctx":"{}"}, "store":false}"#;
    let out_mid = http_client_metadata_in_hashmap_order(mid).unwrap();
    assert_eq!(
        std::str::from_utf8(&out_mid).unwrap(),
        r#"{"model":"gpt-6","temperature":1.00, "store":false}"#
    );

    let last =
        br#"{"model":"gpt-6","temperature":1.00,"client_metadata":{"__sub2api_obs_ctx":"{}"}}"#;
    let out_last = http_client_metadata_in_hashmap_order(last).unwrap();
    assert_eq!(
        std::str::from_utf8(&out_last).unwrap(),
        r#"{"model":"gpt-6","temperature":1.00}"#
    );

    let dom_dup = br#"{"model":"gpt-6","input":[1],"input":[2],"client_metadata":{"a":"keep"},"client_metadata":{"__sub2api_obs_ctx":"{}"}}"#;
    let out_dom = http_client_metadata_in_hashmap_order(dom_dup).unwrap();
    let v_dom: Value = serde_json::from_slice(&out_dom).unwrap();
    assert!(v_dom.get("client_metadata").is_none());
    assert_eq!(v_dom["input"], serde_json::json!([2]));
}

#[test]
fn incremental_tool_followup_ignores_all_0179_synthetic_context_blocks() {
    use crate::turn_anchor::is_synthetic_user_context_text;

    let synthetic_blocks = [
        "<current_time_reminder>It is 2026-12-21 08:00:00 UTC.</current_time_reminder>",
        "<current_time_unavailable>failed to read current time</current_time_unavailable>",
        "<permissions instructions>sandbox: workspace-write</permissions instructions>",
        "<collaboration_mode>default</collaboration_mode>",
        "<skill>\n<name>demo</name>\nbody\n</skill>",
        "<skills_instructions>available skills</skills_instructions>",
        "<subagent_notification>worker finished</subagent_notification>",
        "<user_shell_command>echo 42</user_shell_command>",
        "# AGENTS.md instructions for /repo\n\n<INSTRUCTIONS>\nfollow rules\n</INSTRUCTIONS>",
    ];
    for block in synthetic_blocks {
        assert!(
            is_synthetic_user_context_text(block),
            "expected synthetic context recognition for: {block}"
        );
    }
    assert!(!is_synthetic_user_context_text(
        "<current_time_reminder>now</current_time_reminder>\nPlease run tests"
    ));

    let mut st = state(None, None);
    let first = r#"{"type":"response.create","model":"gpt-6","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"initial prompt"}]}],"client_metadata":{"thread_id":"th-1"}}"#;
    let _ = sent(st.prepare_outbound(first));
    st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_turn_1"}}"#);
    st.observe_upstream(
        r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-sticky-0179"}}"#,
    );

    for block in synthetic_blocks {
        let followup = serde_json::json!({
            "type": "response.create",
            "model": "gpt-6",
            "stream": true,
            "previous_response_id": "resp_turn_1",
            "input": [
                {"type": "function_call_output", "call_id": "call_1", "output": "ok"},
                {"type": "message", "role": "user", "content": [{"type": "input_text", "text": block}]}
            ],
            "client_metadata": {"thread_id": "th-1"}
        })
        .to_string();
        let out = sent(st.prepare_outbound(&followup));
        assert_eq!(
            out["client_metadata"]["x-codex-turn-state"], "ts-sticky-0179",
            "synthetic block must not evict turn_state on incremental tool followup: {block}"
        );
    }

    let next_real_user = serde_json::json!({
        "type": "response.create",
        "model": "gpt-6",
        "stream": true,
        "previous_response_id": "resp_turn_1",
        "input": [
            {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "<current_time_reminder>t</current_time_reminder>\nnew user question"}]}
        ],
        "client_metadata": {"thread_id": "th-1"}
    })
    .to_string();
    let out_new = sent(st.prepare_outbound(&next_real_user));
    assert!(
        out_new["client_metadata"]
            .get("x-codex-turn-state")
            .is_none(),
        "genuine new user message must advance turn anchor and clear sticky turn_state"
    );
}

#[test]
fn bridge_conn_enforces_default_deny_client_frame_whitelist() {
    let mut st = state(None, Some("ts-hs")).with_bridge_conn("wsc-99".into());

    // Whitelisted `response.create`, `response.interrupt`, and `response.cancel` continue working identically.
    let created = sent(st.prepare_outbound(&create("t1", "")));
    assert_eq!(created["type"], "response.create");
    st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_ok"}}"#);

    assert_eq!(
        st.prepare_outbound(r#"{"type":"response.interrupt","response_id":"resp_ok"}"#),
        Outbound::Send(
            r#"{"type":"response.interrupt","response_id":"resp_ok","mode":"discard_partial_items"}"#
                .into()
        )
    );
    assert_eq!(
        st.prepare_outbound(r#"{"type":"response.cancel","response_id":"resp_ok"}"#),
        Outbound::Send(
            r#"{"type":"response.interrupt","response_id":"resp_ok","mode":"discard_partial_items"}"#
                .into()
        )
    );

    // Every non-whitelisted frame on a bridge WS connection is rejected locally (`Outbound::Reply`).
    for (bad_frame, want_stream_id) in [
        (r#"{"type":"session.update","x":1}"#, None),
        (
            r#"{"type":"conversation.item.create","stream_id":"st-42","item":{}}"#,
            Some("st-42"),
        ),
        (
            r#"{"model":"gpt-6","stream_id":"st-missing"}"#,
            Some("st-missing"),
        ),
        (r#"{"type":123,"stream_id":"st-num"}"#, Some("st-num")),
        (
            r#"{"type":"response.create","previous_response_id":"resp_ok","type":"session.update","stream_id":"st-dup"}"#,
            Some("st-dup"),
        ),
        (r#"["response.create"]"#, None),
        ("not json", None),
    ] {
        let Outbound::Reply(reply) = st.prepare_outbound(bad_frame) else {
            panic!("expected bridge default-deny reply for: {bad_frame}");
        };
        let v: Value = serde_json::from_str(&reply).unwrap();
        assert_eq!(v["type"], "error", "{bad_frame} -> {v}");
        assert_eq!(v["status"], 400, "{bad_frame} -> {v}");
        assert_eq!(
            v["error"]["code"], "unsupported_event_type",
            "{bad_frame} -> {v}"
        );
        assert_eq!(v.get("stream_id").and_then(Value::as_str), want_stream_id);
    }
}
