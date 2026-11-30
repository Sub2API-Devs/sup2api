use std::env;

/// Official `xai-org/grok-build` version (`xai-grok-version`).
pub const GROK_CLI_VERSION: &str = "1.0.45";
/// Default `x-grok-client-identifier` header value (`grok-shell`).
pub const DEFAULT_CLIENT_IDENTIFIER: &str = "grok-shell";
/// Default `x-xai-token-auth` value for `cli-chat-proxy.grok.com` OAuth traffic.
pub const DEFAULT_TOKEN_AUTH: &str = "xai-grok-cli";
/// Required `x-authenticateresponse` header value on `cli-chat-proxy.grok.com`.
pub const DEFAULT_AUTHENTICATE_RESPONSE: &str = "authenticate-response";
/// Default `x-grok-client-mode` value (`interactive` in `xai-org/grok-build`).
pub const DEFAULT_CLIENT_MODE: &str = "interactive";
/// Default OAuth referrer sent to `auth.x.ai`.
pub const DEFAULT_OAUTH_REFERRER: &str = "grok-build";

pub fn detect_os() -> &'static str {
    env::consts::OS
}

pub fn detect_arch() -> &'static str {
    match env::consts::ARCH {
        "arm64" | "aarch64" => "aarch64",
        "x86_64" => "x86_64",
        other => other,
    }
}

pub fn resolve_client_version(override_ver: Option<&str>) -> String {
    if let Some(v) = override_ver.map(str::trim).filter(|s| !s.is_empty()) {
        return v.to_string();
    }
    if let Ok(v) = env::var("XAI_GROK_CLI_VERSION") {
        let trimmed = v.trim();
        if !trimmed.is_empty() {
            return trimmed.to_string();
        }
    }
    GROK_CLI_VERSION.to_string()
}

pub fn resolve_client_identifier(override_id: Option<&str>) -> String {
    if let Some(id) = override_id.map(str::trim).filter(|s| !s.is_empty()) {
        return id.to_string();
    }
    if let Ok(id) = env::var("GROK_CLIENT_NAME") {
        let trimmed = id.trim();
        if !trimmed.is_empty() {
            return trimmed.to_string();
        }
    }
    DEFAULT_CLIENT_IDENTIFIER.to_string()
}

/// Builds the official `xai-grok-http` User-Agent:
///   - `grok-shell/<version> (<os>; <arch>)` when identifier == `grok-shell`
///   - `<identifier>/<version> grok-shell/1.0.45 (<os>; <arch>)` otherwise
pub fn build_host_user_agent(client_identifier: &str, client_version: &str) -> String {
    let ident = {
        let trimmed = client_identifier.trim();
        if trimmed.is_empty() {
            DEFAULT_CLIENT_IDENTIFIER
        } else {
            trimmed
        }
    };
    let ver = {
        let trimmed = client_version.trim();
        if trimmed.is_empty() {
            GROK_CLI_VERSION
        } else {
            trimmed
        }
    };
    let os = detect_os();
    let arch = detect_arch();
    if ident == DEFAULT_CLIENT_IDENTIFIER {
        format!("{DEFAULT_CLIENT_IDENTIFIER}/{ver} ({os}; {arch})")
    } else {
        format!("{ident}/{ver} {DEFAULT_CLIENT_IDENTIFIER}/{GROK_CLI_VERSION} ({os}; {arch})")
    }
}

pub fn resolve_user_agent(
    override_ua: Option<&str>,
    client_identifier: &str,
    client_version: &str,
) -> String {
    if let Some(ua) = override_ua.map(str::trim).filter(|s| !s.is_empty()) {
        return ua.to_string();
    }
    build_host_user_agent(client_identifier, client_version)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn default_user_agent_matches_grok_build() {
        let ua = build_host_user_agent("grok-shell", "1.0.45");
        assert!(ua.starts_with("grok-shell/1.0.45 ("), "got {ua}");
        assert!(ua.ends_with(')'), "got {ua}");
    }

    #[test]
    fn pager_user_agent_includes_origin_and_shell() {
        let ua = build_host_user_agent("grok-pager", "1.0.45");
        assert!(
            ua.starts_with("grok-pager/1.0.45 grok-shell/1.0.45 ("),
            "got {ua}"
        );
        let custom_ver_ua = build_host_user_agent("grok-pager", "2.0.0");
        assert!(
            custom_ver_ua.starts_with("grok-pager/2.0.0 grok-shell/1.0.45 ("),
            "got {custom_ver_ua}"
        );
    }
}
