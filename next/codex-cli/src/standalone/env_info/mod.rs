//! Host OS, CPU architecture, terminal environment, and `User-Agent` / `sandbox`
//! resolution aligned with `codex-rs` `rust-v0.179.0`.

mod os_terminal;

#[cfg(test)]
mod tests;

use std::env;

#[cfg(test)]
pub use os_terminal::detect_terminal_with;
pub use os_terminal::{detect_arch, detect_os_type_and_version, detect_terminal};

pub const DEFAULT_ORIGINATOR: &str = "codex_cli_rs";
pub const CODEX_VERSION: &str = "0.179.0";
pub const ORIGINATOR_OVERRIDE_ENV: &str = "CODEX_INTERNAL_ORIGINATOR_OVERRIDE";
pub const USER_AGENT_OVERRIDE_ENV: &str = "SUB2API_CODEX_USER_AGENT";

const LINUX_DISTRO_PREFIXES: &[&str] = &[
    "ubuntu",
    "debian",
    "arch",
    "fedora",
    "alpine",
    "rocky",
    "alma",
    "redhat",
    "red hat",
    "centos",
    "nixos",
    "opensuse",
    "suse",
    "manjaro",
    "mint",
    "pop",
    "kali",
    "gentoo",
    "endeavouros",
    "cachyos",
    "zorin",
    "elementary",
    "raspbian",
    "raspberry",
    "wolfi",
    "void",
    "alpaquita",
    "aosc",
    "artix",
    "bluefin",
    "garuda",
    "instantos",
    "mabox",
    "mariner",
    "cbl-mariner",
    "nobara",
    "uos",
    "opencloudos",
    "openeuler",
    "euleros",
    "openkylin",
    "deepin",
    "kylin",
    "pikaos",
    "solus",
    "ultramarine",
    "amazon",
    "oracle",
    "bazzite",
];

pub fn resolve_originator(explicit: Option<&str>) -> String {
    if let Ok(env_val) = env::var(ORIGINATOR_OVERRIDE_ENV) {
        let trimmed = env_val.trim();
        if !trimmed.is_empty() && is_valid_header_value(trimmed) {
            return trimmed.to_string();
        }
    }
    if let Some(val) = explicit {
        let trimmed = val.trim();
        if !trimmed.is_empty() && is_valid_header_value(trimmed) {
            return trimmed.to_string();
        }
    }
    DEFAULT_ORIGINATOR.to_string()
}

pub fn resolve_user_agent(explicit_ua: Option<&str>, originator: &str) -> String {
    if let Some(ua) = explicit_ua {
        let trimmed = ua.trim();
        if !trimmed.is_empty() {
            return sanitize_user_agent(trimmed, &format!("{originator}/{CODEX_VERSION}"));
        }
    }
    if let Ok(env_ua) = env::var(USER_AGENT_OVERRIDE_ENV) {
        let trimmed = env_ua.trim();
        if !trimmed.is_empty() {
            return sanitize_user_agent(trimmed, &format!("{originator}/{CODEX_VERSION}"));
        }
    }
    build_host_user_agent(originator)
}

/// Builds `{originator}/{version} ({os_type} {os_version}; {arch}) {terminal}`
/// matching `codex-rs/login/src/auth/default_client.rs:get_codex_user_agent()`.
pub fn build_host_user_agent(originator: &str) -> String {
    let orig = if originator.trim().is_empty() {
        DEFAULT_ORIGINATOR
    } else {
        originator.trim()
    };
    let (os_type, os_version) = detect_os_type_and_version();
    let arch = detect_arch();
    let detected = detect_terminal();
    let terminal = if detected == "unknown" {
        default_preset_terminal().to_string()
    } else {
        detected
    };
    let candidate = format!("{orig}/{CODEX_VERSION} ({os_type} {os_version}; {arch}) {terminal}");
    let fallback = format!("{orig}/{CODEX_VERSION}");
    sanitize_user_agent(&candidate, &fallback)
}

fn default_preset_terminal() -> &'static str {
    #[cfg(target_os = "macos")]
    {
        "Apple_Terminal/455"
    }
    #[cfg(windows)]
    {
        "WindowsTerminal"
    }
    #[cfg(not(any(target_os = "macos", windows)))]
    {
        "xterm-256color"
    }
}

/// Returns the platform sandbox identifier matching `protocol/src/sandbox.rs` in `codex-rs` 0.179.0.
pub fn default_sandbox() -> &'static str {
    #[cfg(target_os = "macos")]
    {
        "seatbelt"
    }
    #[cfg(windows)]
    {
        "windows_sandbox"
    }
    #[cfg(not(any(target_os = "macos", windows)))]
    {
        "seccomp"
    }
}

pub fn explicit_sandbox_for_user_agent(ua: &str) -> Option<&'static str> {
    let search = match ua.find('/') {
        Some(slash) => &ua[slash + 1..],
        None => ua,
    };
    let rest = match search.find('(') {
        Some(open) => &search[open + 1..],
        None => {
            let open = ua.find('(')?;
            &ua[open + 1..]
        }
    };
    let close = rest.find(')')?;
    let inside = rest[..close].trim();
    let os_part = inside
        .split(';')
        .next()
        .unwrap_or(inside)
        .trim()
        .to_ascii_lowercase();
    if os_part.starts_with("mac os")
        || os_part.starts_with("mac_os")
        || os_part.starts_with("macos")
        || os_part.starts_with("darwin")
    {
        Some("seatbelt")
    } else if os_part.starts_with("windows") {
        Some("windows_sandbox")
    } else if os_part.contains("linux")
        || LINUX_DISTRO_PREFIXES.iter().any(|p| os_part.starts_with(p))
    {
        Some("seccomp")
    } else {
        None
    }
}

pub fn sandbox_for_user_agent(ua: &str) -> (&'static str, Option<&'static str>) {
    match explicit_sandbox_for_user_agent(ua) {
        Some(exp) => (exp, Some(exp)),
        None => (default_sandbox(), None),
    }
}

pub fn sanitize_user_agent(candidate: &str, fallback: &str) -> String {
    let sanitized: String = candidate
        .chars()
        .map(|c| if (' '..='~').contains(&c) { c } else { '_' })
        .collect();
    let trimmed = sanitized.trim();
    if !trimmed.is_empty() && http::HeaderValue::from_str(trimmed).is_ok() {
        trimmed.to_string()
    } else if http::HeaderValue::from_str(fallback).is_ok() {
        fallback.to_string()
    } else {
        format!("{DEFAULT_ORIGINATOR}/{CODEX_VERSION}")
    }
}

pub fn is_valid_header_value(s: &str) -> bool {
    !s.chars().any(|c| c.is_control() && c != '\t') && http::HeaderValue::from_str(s).is_ok()
}
