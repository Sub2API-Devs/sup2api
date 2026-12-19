use std::env;

pub const DEFAULT_ORIGINATOR: &str = "codex_cli_rs";
pub const CODEX_VERSION: &str = "0.179.0";
pub const ORIGINATOR_OVERRIDE_ENV: &str = "CODEX_INTERNAL_ORIGINATOR_OVERRIDE";
pub const USER_AGENT_OVERRIDE_ENV: &str = "SUB2API_CODEX_USER_AGENT";

/// Resolves the effective `originator` header value:
/// 1. `CODEX_INTERNAL_ORIGINATOR_OVERRIDE` environment variable (matches `codex-rs` precedence)
/// 2. Explicit override (CLI flag or local `auth.json`)
/// 3. Default `"codex_cli_rs"`.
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

/// Resolves the effective `User-Agent` header value:
/// 1. Explicit override (CLI flag or local `auth.json`)
/// 2. `SUB2API_CODEX_USER_AGENT` environment variable
/// 3. Official `codex-rs` formula `{originator}/{version} ({os_type} {os_version}; {arch}) {terminal}`
///    using real host OS version, CPU architecture, and terminal environment (zero hardware IDs).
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

/// Inspects the `(<os_type> <os_version>; <arch>)` segment of a `User-Agent`
/// string and returns the matching `codex-rs` 0.179.0 sandbox tag (`"seatbelt"`
/// for macOS, `"windows_sandbox"` for Windows, `"seccomp"` for Linux
/// distributions), or `None` if no recognized OS token is present.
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
        || os_part.starts_with("macos")
        || os_part.starts_with("darwin")
    {
        Some("seatbelt")
    } else if os_part.starts_with("windows") {
        Some("windows_sandbox")
    } else if os_part.contains("linux")
        || [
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
            "nobara",
            "uos",
            "opencloudos",
            "euleros",
            "pikaos",
            "solus",
            "ultramarine",
        ]
        .iter()
        .any(|p| os_part.starts_with(p))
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

pub fn detect_arch() -> &'static str {
    #[cfg(all(any(target_os = "macos", windows), target_arch = "aarch64"))]
    {
        "arm64"
    }
    #[cfg(not(all(any(target_os = "macos", windows), target_arch = "aarch64")))]
    {
        env::consts::ARCH
    }
}

pub fn detect_os_type_and_version() -> (String, String) {
    #[cfg(windows)]
    {
        detect_windows_os()
    }
    #[cfg(target_os = "linux")]
    {
        detect_linux_os()
    }
    #[cfg(target_os = "macos")]
    {
        detect_macos_os()
    }
    #[cfg(not(any(windows, target_os = "linux", target_os = "macos")))]
    {
        (env::consts::OS.to_string(), "1.0".to_string())
    }
}

#[cfg(windows)]
fn detect_windows_os() -> (String, String) {
    #[repr(C)]
    struct OsVersionInfoW {
        dw_os_version_info_size: u32,
        dw_major_version: u32,
        dw_minor_version: u32,
        dw_build_number: u32,
        dw_platform_id: u32,
        sz_csd_version: [u16; 128],
    }

    #[link(name = "ntdll")]
    extern "system" {
        fn RtlGetVersion(lp_version_information: *mut OsVersionInfoW) -> i32;
    }

    let mut info = OsVersionInfoW {
        dw_os_version_info_size: std::mem::size_of::<OsVersionInfoW>() as u32,
        dw_major_version: 0,
        dw_minor_version: 0,
        dw_build_number: 0,
        dw_platform_id: 0,
        sz_csd_version: [0; 128],
    };
    // SAFETY: `info` is a properly sized and initialized `OSVERSIONINFOW` struct.
    // `RtlGetVersion` reads no hardware serials and only fills OS version numbers.
    let status = unsafe { RtlGetVersion(&mut info) };
    if status == 0 && info.dw_major_version > 0 {
        return (
            "Windows".to_string(),
            format!(
                "{}.{}.{}",
                info.dw_major_version, info.dw_minor_version, info.dw_build_number
            ),
        );
    }
    ("Windows".to_string(), "10.0.26100".to_string())
}

#[cfg(target_os = "linux")]
fn detect_linux_os() -> (String, String) {
    for path in ["/etc/os-release", "/usr/lib/os-release"] {
        if let Ok(content) = std::fs::read_to_string(path) {
            if let Some(pair) = parse_os_release(&content) {
                return pair;
            }
        }
    }
    if let Ok(rel) = std::fs::read_to_string("/proc/sys/kernel/osrelease") {
        let trimmed = rel.trim();
        if !trimmed.is_empty() {
            return ("Linux".to_string(), trimmed.to_string());
        }
    }
    ("Linux".to_string(), "6.0".to_string())
}

#[cfg(any(target_os = "linux", test))]
fn parse_os_release(content: &str) -> Option<(String, String)> {
    let mut id = String::new();
    let mut name = String::new();
    let mut version_id = String::new();
    for line in content.lines() {
        let line = line.trim();
        if line.is_empty() || line.starts_with('#') {
            continue;
        }
        let Some((k, v)) = line.split_once('=') else {
            continue;
        };
        let val = v.trim().trim_matches('"').trim_matches('\'').trim();
        match k.trim() {
            "ID" => id = val.to_ascii_lowercase(),
            "NAME" => name = val.to_string(),
            "VERSION_ID" => version_id = val.to_string(),
            _ => {}
        }
    }
    let distro = match id.as_str() {
        "ubuntu" => "Ubuntu".to_string(),
        "debian" => "Debian".to_string(),
        "alpine" => "Alpine".to_string(),
        "arch" => "Arch Linux".to_string(),
        "fedora" => "Fedora".to_string(),
        "centos" => "CentOS".to_string(),
        "rhel" => "RedHatEnterprise".to_string(),
        "rocky" => "Rocky Linux".to_string(),
        "almalinux" => "AlmaLinux".to_string(),
        "nixos" => "NixOS".to_string(),
        s if s.starts_with("opensuse") => "openSUSE".to_string(),
        _ if !name.is_empty() => name
            .strip_suffix(" GNU/Linux")
            .unwrap_or(&name)
            .trim()
            .to_string(),
        _ => return None,
    };
    let ver = if version_id.is_empty() {
        "rolling".to_string()
    } else {
        version_id
    };
    Some((distro, ver))
}

#[cfg(target_os = "macos")]
fn detect_macos_os() -> (String, String) {
    if let Ok(plist) = std::fs::read_to_string("/System/Library/CoreServices/SystemVersion.plist") {
        if let Some(ver) = parse_macos_plist_version(&plist) {
            return ("Mac OS".to_string(), ver);
        }
    }
    ("Mac OS".to_string(), "15.0".to_string())
}

#[cfg(any(target_os = "macos", test))]
fn parse_macos_plist_version(plist: &str) -> Option<String> {
    let key_marker = "<key>ProductVersion</key>";
    let rest = plist.split_once(key_marker)?.1;
    let after_open = rest.split_once("<string>")?.1;
    let ver = after_open.split_once("</string>")?.0.trim();
    if ver.is_empty() {
        None
    } else {
        Some(ver.to_string())
    }
}

/// Detects the current terminal token matching `codex-rs/terminal-detection/src/lib.rs`.
pub fn detect_terminal() -> String {
    detect_terminal_with(|k| env::var(k).ok())
}

pub fn detect_terminal_with<F>(lookup: F) -> String
where
    F: Fn(&str) -> Option<String>,
{
    let non_empty = |k: &str| -> Option<String> {
        lookup(k)
            .map(|v| v.trim().to_string())
            .filter(|v| !v.is_empty())
    };

    if let Some(tp) = non_empty("TERM_PROGRAM") {
        if !tp.eq_ignore_ascii_case("tmux") {
            let raw = match non_empty("TERM_PROGRAM_VERSION") {
                Some(ver) => format!("{tp}/{ver}"),
                None => tp,
            };
            return sanitize_terminal_token(&raw);
        }
    }
    if non_empty("GHOSTTY_RESOURCES_DIR").is_some() {
        return "Ghostty".to_string();
    }
    if let Some(ver) = lookup("WEZTERM_VERSION") {
        let ver = ver.trim();
        return if ver.is_empty() {
            "WezTerm".to_string()
        } else {
            sanitize_terminal_token(&format!("WezTerm/{ver}"))
        };
    }
    if lookup("ITERM_SESSION_ID").is_some()
        || lookup("ITERM_PROFILE").is_some()
        || lookup("ITERM_PROFILE_NAME").is_some()
    {
        return "iTerm.app".to_string();
    }
    if lookup("KITTY_WINDOW_ID").is_some()
        || lookup("TERM")
            .map(|t| t.to_ascii_lowercase().contains("kitty"))
            .unwrap_or(false)
    {
        return "kitty".to_string();
    }
    if lookup("ALACRITTY_SOCKET").is_some()
        || lookup("TERM")
            .map(|t| t.trim().eq_ignore_ascii_case("alacritty"))
            .unwrap_or(false)
    {
        return "Alacritty".to_string();
    }
    if let Some(ver) = lookup("KONSOLE_VERSION") {
        let ver = ver.trim();
        return if ver.is_empty() {
            "Konsole".to_string()
        } else {
            sanitize_terminal_token(&format!("Konsole/{ver}"))
        };
    }
    if lookup("GNOME_TERMINAL_SCREEN").is_some() {
        return "gnome-terminal".to_string();
    }
    if let Some(ver) = lookup("VTE_VERSION") {
        let ver = ver.trim();
        return if ver.is_empty() {
            "VTE".to_string()
        } else {
            sanitize_terminal_token(&format!("VTE/{ver}"))
        };
    }
    if lookup("WT_SESSION").is_some() {
        return "WindowsTerminal".to_string();
    }
    if let Some(term) = non_empty("TERM") {
        return sanitize_terminal_token(&term);
    }
    "unknown".to_string()
}

pub fn sanitize_terminal_token(raw: &str) -> String {
    let cleaned: String = raw
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.' | '/') {
                c
            } else {
                '_'
            }
        })
        .collect();
    if cleaned.is_empty() {
        "unknown".to_string()
    } else {
        cleaned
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

#[cfg(test)]
mod tests {
    use std::collections::HashMap;

    use super::*;

    #[test]
    fn codex_version_matches_cargo_package_version() {
        assert_eq!(CODEX_VERSION, "0.179.0");
        assert_eq!(CODEX_VERSION, env!("CARGO_PKG_VERSION"));
    }

    #[test]
    fn real_host_user_agent_has_valid_official_format() {
        let ua = build_host_user_agent(DEFAULT_ORIGINATOR);
        assert!(
            ua.starts_with(&format!("{DEFAULT_ORIGINATOR}/{CODEX_VERSION} (")),
            "unexpected UA: {ua}"
        );
        assert!(ua.contains("; "), "missing arch separator in UA: {ua}");
        assert!(http::HeaderValue::from_str(&ua).is_ok());
    }

    #[test]
    fn terminal_detection_matches_codex_priority() {
        let from_pairs = |pairs: &[(&str, &str)]| {
            let map: HashMap<String, String> = pairs
                .iter()
                .map(|(k, v)| ((*k).to_string(), (*v).to_string()))
                .collect();
            detect_terminal_with(|k| map.get(k).cloned())
        };

        assert_eq!(
            from_pairs(&[
                ("TERM_PROGRAM", "vscode"),
                ("TERM_PROGRAM_VERSION", "1.99.0")
            ]),
            "vscode/1.99.0"
        );
        // tmux in TERM_PROGRAM falls through to WT_SESSION / TERM.
        assert_eq!(
            from_pairs(&[("TERM_PROGRAM", "tmux"), ("WT_SESSION", "uuid")]),
            "WindowsTerminal"
        );
        assert_eq!(
            from_pairs(&[("TERM_PROGRAM", "tmux"), ("TERM", "tmux-256color")]),
            "tmux-256color"
        );
        assert_eq!(
            from_pairs(&[("WEZTERM_VERSION", "20260301-1200")]),
            "WezTerm/20260301-1200"
        );
        assert_eq!(from_pairs(&[("KITTY_WINDOW_ID", "1")]), "kitty");
        assert_eq!(from_pairs(&[]), "unknown");
    }

    #[test]
    fn os_release_and_macos_plist_parsers_extract_clean_versions() {
        let ubuntu = "NAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nID=ubuntu\n";
        assert_eq!(
            parse_os_release(ubuntu),
            Some(("Ubuntu".to_string(), "24.04".to_string()))
        );
        let debian = "PRETTY_NAME=\"Debian GNU/Linux 12\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"12\"\nID=debian\n";
        assert_eq!(
            parse_os_release(debian),
            Some(("Debian".to_string(), "12".to_string()))
        );
        let plist = "<plist><dict><key>ProductName</key><string>macOS</string><key>ProductVersion</key><string>15.3.1</string></dict></plist>";
        assert_eq!(parse_macos_plist_version(plist), Some("15.3.1".to_string()));
        assert_eq!(
            explicit_sandbox_for_user_agent(
                "codex-tui/0.179.0 (Raspberry Pi OS 12.0.0; aarch64) xterm-256color (codex-tui; 0.179.0)"
            ),
            Some("seccomp")
        );
    }
}
