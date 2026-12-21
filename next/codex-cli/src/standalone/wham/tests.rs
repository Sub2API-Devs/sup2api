use super::*;

#[test]
fn rfc3339_parser_handles_utc_fractional_and_offsets() {
    assert_eq!(parse_rfc3339_unix("1970-01-01T00:00:00Z"), Some(0));
    assert_eq!(
        parse_rfc3339_unix("2026-11-10T08:30:00Z"),
        Some(1_794_299_400)
    );
    assert_eq!(
        parse_rfc3339_unix("2026-11-10T16:30:00.987654+08:00"),
        Some(1_794_299_400)
    );
    assert_eq!(parse_rfc3339_unix("not-a-timestamp"), None);
}

#[test]
fn parses_wham_usage_windows_by_length_and_sorts_reset_credits() {
    let now = 1_794_300_000;
    let usage_json = br#"{
        "plan_type": "pro",
        "rate_limit": {
            "allowed": true,
            "limit_reached": false,
            "primary_window": {
                "used_percent": 62.5,
                "limit_window_seconds": 604800,
                "reset_at": 1794700000
            },
            "secondary_window": {
                "used_percent": 18.25,
                "limit_window_seconds": 18000,
                "reset_after_seconds": 7200
            }
        },
        "additional_rate_limits": [
            {
                "limit_name": "GPT-5.3-Codex-Spark",
                "metered_feature": "codex_spark",
                "rate_limit": {
                    "allowed": true,
                    "limit_reached": false,
                    "primary_window": {
                        "used_percent": 5.0,
                        "limit_window_seconds": 18000,
                        "reset_at": 1794307200
                    }
                }
            }
        ],
        "credits": {
            "has_credits": true,
            "unlimited": false,
            "balance": "15.00"
        },
        "rate_limit_reset_credits": {
            "available_count": 2
        }
    }"#;

    let (summary, _) = parse_wham_usage(usage_json, None, now).unwrap();
    assert_eq!(summary.plan_type, "pro");
    assert!(summary.allowed);
    assert!(!summary.limit_reached);
    assert_eq!(summary.windows.len(), 2);
    assert_eq!(summary.windows[0].key, "7d");
    assert_eq!(summary.windows[0].used_percent, 62.5);
    assert_eq!(summary.windows[1].key, "5h");
    assert_eq!(summary.windows[1].used_percent, 18.25);
    assert_eq!(summary.windows[1].reset_at, Some(now + 7200));
    assert_eq!(summary.additional_rate_limits.len(), 1);
    assert_eq!(summary.available_reset_credits, Some(2));

    let credits_json = br#"{
        "available_count": 2,
        "credits": [
            {"id": "rc_never", "status": "available", "granted_at": "2026-11-01T00:00:00Z", "expires_at": null, "title": "Permanent"},
            {"id": "rc_later", "status": "available", "granted_at": "2026-11-01T00:00:00Z", "expires_at": "2026-12-01T00:00:00Z", "title": "Dec"},
            {"id": "rc_sooner", "status": "available", "granted_at": "2026-11-01T00:00:00Z", "expires_at": "2026-11-15T00:00:00Z", "title": "Nov"}
        ]
    }"#;
    let (list, _) = parse_reset_credits_list(credits_json).unwrap();
    assert_eq!(list.available_count, 2);
    assert_eq!(list.credits[0].id, "rc_sooner");
    assert_eq!(list.credits[1].id, "rc_later");
    assert_eq!(list.credits[2].id, "rc_never");
}
