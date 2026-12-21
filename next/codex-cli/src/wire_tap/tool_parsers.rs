//! Structured argument and item parsers for `web_search_call`, `web.run`,
//! `image_generation_call`, `image_gen.imagegen`, and collab tool receiver hints.

use serde_json::{Map, Value};
use url::Url;

use super::events::{ObservedImageGenCall, ObservedWebSearchCall};

pub(crate) fn extract_call_id(item: &Value) -> String {
    item.get("call_id")
        .or_else(|| item.get("id"))
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim()
        .to_string()
}

pub(crate) fn parse_item_arguments_object(item: &Value) -> Option<Map<String, Value>> {
    match item.get("arguments").or_else(|| item.get("input"))? {
        Value::Object(m) => Some(m.clone()),
        Value::String(s) => {
            let trimmed = s.trim();
            if trimmed.is_empty() {
                return Some(Map::new());
            }
            match serde_json::from_str::<Value>(trimmed).ok()? {
                Value::Object(m) => Some(m),
                _ => None,
            }
        }
        _ => None,
    }
}

pub(crate) fn parse_observed_image_gen_call(
    item: &Value,
    args: Option<&Map<String, Value>>,
) -> ObservedImageGenCall {
    let call_id = extract_call_id(item);
    let status = item
        .get("status")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or("completed")
        .to_string();
    let revised_prompt_present = item
        .get("revised_prompt")
        .and_then(Value::as_str)
        .is_some_and(|s| !s.trim().is_empty())
        || args
            .and_then(|m| m.get("revised_prompt"))
            .and_then(Value::as_str)
            .is_some_and(|s| !s.trim().is_empty());
    ObservedImageGenCall {
        call_id,
        status,
        revised_prompt_present,
    }
}

fn try_parse_web_run_typed_queries(
    id: &str,
    args: &Map<String, Value>,
) -> Option<(ObservedWebSearchCall, bool)> {
    for query_field in ["search_query", "literature_search_query", "image_query"] {
        let Some(arr) = args
            .get(query_field)
            .and_then(Value::as_array)
            .filter(|a| !a.is_empty())
        else {
            continue;
        };
        let has_q = arr.iter().any(|entry| {
            entry
                .get("q")
                .or_else(|| entry.get("query"))
                .and_then(Value::as_str)
                .or_else(|| entry.as_str())
                .is_some_and(|s| !s.trim().is_empty())
        });
        return Some((
            ObservedWebSearchCall {
                id: id.to_string(),
                action: Some("search".to_string()),
                query_count: Some(arr.len() as u64),
            },
            has_q,
        ));
    }
    None
}

fn try_parse_web_run_open_or_find(
    id: &str,
    args: &Map<String, Value>,
) -> Option<(ObservedWebSearchCall, bool)> {
    if let Some(first_open) = args
        .get("open")
        .and_then(Value::as_array)
        .and_then(|a| a.first())
    {
        let explicit_url = first_open
            .get("url")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty());
        let ref_url = first_open
            .get("ref_id")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| Url::parse(s).is_ok());
        let (act, has_url) = if explicit_url.or(ref_url).is_some() {
            ("open_page", true)
        } else {
            ("other", false)
        };
        return Some((
            ObservedWebSearchCall {
                id: id.to_string(),
                action: Some(act.to_string()),
                query_count: None,
            },
            has_url,
        ));
    }

    let first_find = args
        .get("find")
        .and_then(Value::as_array)
        .and_then(|a| a.first())?;
    let has_pat = first_find
        .get("pattern")
        .and_then(Value::as_str)
        .is_some_and(|s| !s.trim().is_empty())
        || first_find
            .get("ref_id")
            .and_then(Value::as_str)
            .is_some_and(|s| Url::parse(s.trim()).is_ok());
    Some((
        ObservedWebSearchCall {
            id: id.to_string(),
            action: Some("find_in_page".to_string()),
            query_count: None,
        },
        has_pat,
    ))
}

fn try_parse_web_run_action_fallback(
    id: &str,
    args: &Map<String, Value>,
) -> Option<(ObservedWebSearchCall, bool)> {
    if args.get("action").is_none() && args.get("query").is_none() && args.get("queries").is_none()
    {
        return None;
    }
    if args.get("action").is_none() {
        if let Some(arr) = args
            .get("queries")
            .and_then(Value::as_array)
            .filter(|a| !a.is_empty())
        {
            let has_q = arr
                .iter()
                .filter_map(Value::as_str)
                .any(|q| !q.trim().is_empty());
            return Some((
                ObservedWebSearchCall {
                    id: id.to_string(),
                    action: Some("search".to_string()),
                    query_count: Some(arr.len() as u64),
                },
                has_q,
            ));
        }
        if args
            .get("query")
            .and_then(Value::as_str)
            .is_some_and(|q| !q.trim().is_empty())
        {
            return Some((
                ObservedWebSearchCall {
                    id: id.to_string(),
                    action: Some("search".to_string()),
                    query_count: Some(1),
                },
                true,
            ));
        }
    }
    let synthetic = Value::Object(args.clone());
    let mut parsed = parse_observed_web_search_call(&synthetic);
    parsed.id = id.to_string();
    Some((parsed, web_search_has_query(&synthetic)))
}

pub(crate) fn parse_web_run_call(
    call_id: &str,
    args: Option<&Map<String, Value>>,
) -> (ObservedWebSearchCall, bool) {
    let Some(args) = args else {
        return (
            ObservedWebSearchCall {
                id: call_id.to_string(),
                action: None,
                query_count: None,
            },
            false,
        );
    };
    if let Some(found) = try_parse_web_run_typed_queries(call_id, args) {
        return found;
    }
    if let Some(found) = try_parse_web_run_open_or_find(call_id, args) {
        return found;
    }
    if let Some(found) = try_parse_web_run_action_fallback(call_id, args) {
        return found;
    }
    (
        ObservedWebSearchCall {
            id: call_id.to_string(),
            action: Some("other".to_string()),
            query_count: None,
        },
        false,
    )
}

pub(crate) fn extract_collab_receiver_hints(
    args: Option<&Map<String, Value>>,
) -> (Option<u32>, Option<String>) {
    let Some(args) = args else {
        return (None, None);
    };
    for list_key in ["ids", "targets", "receiver_thread_ids", "agent_ids"] {
        let Some(arr) = args.get(list_key).and_then(Value::as_array) else {
            continue;
        };
        let non_empty: Vec<&str> = arr
            .iter()
            .filter_map(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .collect();
        if !non_empty.is_empty() {
            let single = (non_empty.len() == 1).then(|| non_empty[0].to_string());
            return (u32::try_from(non_empty.len()).ok(), single);
        }
    }
    for single_key in [
        "target",
        "id",
        "agent_id",
        "recipient",
        "receiver_thread_id",
    ] {
        if let Some(val) = args
            .get(single_key)
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
        {
            return (Some(1), Some(val.to_string()));
        }
    }
    (None, None)
}

pub(crate) fn parse_observed_web_search_call(item: &Value) -> ObservedWebSearchCall {
    let id = extract_call_id(item);
    let top_query = item
        .get("query")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|q| !q.is_empty());

    if let Some(raw_action_str) = item.get("action").and_then(Value::as_str) {
        let action_kind = match raw_action_str.trim() {
            "search" => "search",
            "open_page" => "open_page",
            "find_in_page" => "find_in_page",
            _ => "other",
        };
        return ObservedWebSearchCall {
            id,
            action: Some(action_kind.to_string()),
            query_count: (action_kind == "search" && top_query.is_some()).then_some(1),
        };
    }

    let Some(action_obj) = item.get("action").and_then(Value::as_object) else {
        return ObservedWebSearchCall {
            id,
            action: None,
            query_count: top_query.map(|_| 1),
        };
    };

    let raw_type = action_obj
        .get("type")
        .and_then(Value::as_str)
        .map(str::trim)
        .unwrap_or("");
    let action_kind = match raw_type {
        "search" => "search",
        "open_page" => "open_page",
        "find_in_page" => "find_in_page",
        _ => "other",
    };
    let query_count = if action_kind == "search" {
        let non_empty_queries = action_obj
            .get("queries")
            .and_then(Value::as_array)
            .filter(|arr| !arr.is_empty())
            .map(|arr| arr.len() as u64);
        let has_single_query = action_obj
            .get("query")
            .and_then(Value::as_str)
            .is_some_and(|q| !q.trim().is_empty())
            || top_query.is_some();
        non_empty_queries.or_else(|| has_single_query.then_some(1))
    } else {
        None
    };

    ObservedWebSearchCall {
        id,
        action: Some(action_kind.to_string()),
        query_count,
    }
}

pub(crate) fn web_search_has_query(item: &Value) -> bool {
    if item
        .get("query")
        .and_then(Value::as_str)
        .is_some_and(|q| !q.trim().is_empty())
    {
        return true;
    }
    let Some(action) = item.get("action") else {
        return false;
    };
    if action
        .get("query")
        .and_then(Value::as_str)
        .is_some_and(|q| !q.trim().is_empty())
    {
        return true;
    }
    action
        .get("queries")
        .and_then(Value::as_array)
        .is_some_and(|arr| {
            arr.iter()
                .filter_map(Value::as_str)
                .any(|q| !q.trim().is_empty())
        })
}
