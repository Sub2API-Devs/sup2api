//! Host OS version and terminal token detection.

use std::env;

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
pub(super) fn parse_os_release(content: &str) -> Option<(String, String)> {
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
        "openkylin" => "openKylin".to_string(),
        "deepin" => "Deepin".to_string(),
        "kylin" => "Kylin".to_string(),
        "openeuler" => "openEuler".to_string(),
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
pub(super) fn parse_macos_plist_version(plist: &str) -> Option<String> {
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
