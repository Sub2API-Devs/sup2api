//! Pure stateless `User-Agent` OS family classifier aligned 1:1 with
//! `codexprim/osfamily.go` (`codex-rs` / `os_info` 3.14.0 distribution labels).

/// Authoritative lower-cased prefix table for Linux distribution labels emitted
/// by `os_info` 3.14.0 and common Linux presets (47 entries, synced 1:1 with
/// `codexprim.LinuxDistroPrefixes`).
pub(crate) const LINUX_DISTRO_PREFIXES: &[&str] = &[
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
    "raspberry pi",
    "raspbian",
    "wolfi",
    "void",
    "alpaquita",
    "alt linux",
    "amazon linux",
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
    "oracle linux",
    "pikaos",
    "solus",
    "ultramarine",
    "openkylin",
    "deepin",
    "kylin",
];

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum UaOsFamily {
    MacOs,
    Windows,
    Linux,
}

fn extract_ua_os_segment(ua: &str) -> Option<String> {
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
    let mut sys_part = rest[..close].trim().to_ascii_lowercase();
    if let Some(semi) = sys_part.find(';') {
        sys_part.truncate(semi);
        sys_part = sys_part.trim().to_string();
    }
    (!sys_part.is_empty()).then_some(sys_part)
}

/// Classifies a `User-Agent` string (or a bare OS label without `'/'`) into
/// `MacOs`, `Windows`, `Linux`, or `None` when unrecognized, matching
/// `codexprim.ClassifyOSFamily`.
pub(crate) fn classify_ua_os_family(ua: &str) -> Option<UaOsFamily> {
    let sys_part = match extract_ua_os_segment(ua) {
        Some(seg) => seg,
        None if !ua.contains('/') => {
            let mut raw = ua.trim().to_ascii_lowercase();
            if let Some(semi) = raw.find(';') {
                raw.truncate(semi);
                raw = raw.trim().to_string();
            }
            if raw.is_empty() {
                return None;
            }
            raw
        }
        None => return None,
    };

    let normalized = sys_part.replace('_', " ");
    if normalized.starts_with("mac os")
        || normalized.starts_with("macos")
        || normalized.starts_with("darwin")
    {
        return Some(UaOsFamily::MacOs);
    }
    if normalized.starts_with("windows") {
        return Some(UaOsFamily::Windows);
    }
    if normalized.contains("linux") {
        return Some(UaOsFamily::Linux);
    }
    if LINUX_DISTRO_PREFIXES
        .iter()
        .any(|p| sys_part.starts_with(p) || normalized.starts_with(p))
    {
        return Some(UaOsFamily::Linux);
    }
    if sys_part.starts_with("raspberry") || normalized.starts_with("raspberry") {
        return Some(UaOsFamily::Linux);
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn classifies_os_families_and_rejects_unknown_unix_systems() {
        assert_eq!(LINUX_DISTRO_PREFIXES.len(), 47);

        for mac in [
            "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown",
            "codex-tui/0.180.0 (Mac_OS 15.3.0; arm64) Apple_Terminal/455",
            "codex_cli_rs/0.180.0 (macOS 15.3.1; arm64) Apple_Terminal/455",
            "codex_cli_rs/0.180.0 (Darwin 24.3.0; arm64) iTerm.app",
            "Mac_OS",
        ] {
            assert_eq!(classify_ua_os_family(mac), Some(UaOsFamily::MacOs), "{mac}");
        }

        assert_eq!(
            classify_ua_os_family("codex-tui/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal"),
            Some(UaOsFamily::Windows)
        );

        for prefix in LINUX_DISTRO_PREFIXES {
            let ua_space = format!("codex-tui/0.180.0 ({prefix} 1.0.0; x86_64) xterm-256color");
            let ua_under = format!(
                "codex-tui/0.180.0 ({} 1.0.0; x86_64) xterm-256color",
                prefix.replace(' ', "_")
            );
            let ua_no_arch = format!("codex-tui/0.180.0 ({prefix} 41.0.0) xterm-256color");
            assert_eq!(
                classify_ua_os_family(&ua_space),
                Some(UaOsFamily::Linux),
                "{ua_space}"
            );
            assert_eq!(
                classify_ua_os_family(&ua_under),
                Some(UaOsFamily::Linux),
                "{ua_under}"
            );
            assert_eq!(
                classify_ua_os_family(&ua_no_arch),
                Some(UaOsFamily::Linux),
                "{ua_no_arch}"
            );
        }

        for unknown in [
            "",
            "curl/8.5.0",
            "codex-tui/0.180.0 (FreeBSD 14.2; x86_64) xterm-256color",
            "codex-tui/0.180.0 (OpenBSD 7.6; amd64) xterm",
            "codex-tui/0.180.0 (NetBSD 10.0; x86_64) xterm",
            "codex-tui/0.180.0 (Solaris 11.4; sparc64) xterm",
            "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)",
        ] {
            assert_eq!(classify_ua_os_family(unknown), None, "{unknown}");
        }
    }
}
