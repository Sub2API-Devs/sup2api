use crate::standalone::help::help_text_for;

#[test]
fn help_topics_cover_all_subcommands_and_aliases() {
    let top = help_text_for(None).unwrap();
    assert!(top.contains("0.180.0"));
    assert!(!top.contains("0.179.0"));
    assert!(!top.contains("0.177.3"));
    assert!(help_text_for(Some("test")).unwrap().contains("0.180.0"));
    assert!(top.contains("quota"));
    assert!(top.contains("reset-credits"));
    assert!(top.contains("help"));
    assert!(!top.contains("--ws"));

    for topic in [
        "help",
        "version",
        "login",
        "status",
        "logout",
        "test",
        "quota",
        "usage",
        "reset-credits",
        "resets",
        "reset-cards",
        "responses",
        "gateway",
        "serve",
        "request",
    ] {
        let txt = help_text_for(Some(topic)).unwrap();
        assert!(!txt.is_empty(), "empty help for {topic}");
    }
    let serve_help = help_text_for(Some("serve")).unwrap();
    assert!(serve_help.contains("[--unix <socket_path> | --bind <addr>]"));
    assert!(serve_help.contains("GET /ws"));
    assert!(!help_text_for(Some("responses")).unwrap().contains("--ws"));
    assert!(!help_text_for(Some("gateway"))
        .unwrap()
        .contains("WebSocket"));
    assert!(help_text_for(Some("nonexistent-cmd")).is_err());
}
