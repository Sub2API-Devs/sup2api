use std::collections::HashMap;

use super::os_terminal::{parse_macos_plist_version, parse_os_release};
use super::*;

#[test]
fn codex_version_matches_cargo_package_version() {
    assert_eq!(CODEX_VERSION, "0.180.0");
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
            "codex-tui/0.180.0 (Raspberry Pi OS 12.0.0; aarch64) xterm-256color (codex-tui; 0.180.0)"
        ),
        Some("seccomp")
    );
}

#[test]
fn explicit_sandbox_maps_mac_os_to_seatbelt_and_covers_all_linux_distros() {
    for mac_ua in [
        "codex-tui/0.180.0 (Mac OS 15.4.0; arm64) Ghostty",
        "codex-tui/0.180.0 (mac_os 15.4.0; arm64) Ghostty",
        "codex_cli_rs/0.180.0 (macOS 15.3.1; arm64) Apple_Terminal/455",
        "codex_cli_rs/0.180.0 (Darwin 24.3.0; arm64) iTerm.app",
    ] {
        assert_eq!(
            explicit_sandbox_for_user_agent(mac_ua),
            Some("seatbelt"),
            "{mac_ua}"
        );
    }

    for prefix in crate::os_family::LINUX_DISTRO_PREFIXES {
        let ua = format!("codex-tui/0.180.0 ({prefix} 1.0.0; x86_64) xterm-256color");
        assert_eq!(
            explicit_sandbox_for_user_agent(&ua),
            Some("seccomp"),
            "{ua}"
        );
    }

    for distro in [
        "Ubuntu 24.04",
        "Debian 12",
        "Arch Linux rolling",
        "Fedora 41",
        "Alpine 3.21",
        "Rocky Linux 9.5",
        "AlmaLinux 9.5",
        "RedHatEnterprise 9.4",
        "Red_Hat 9.4",
        "Red Hat Enterprise Linux 9",
        "CentOS 9",
        "NixOS 24.11",
        "openSUSE 15.6",
        "SUSE 15",
        "Manjaro 24.2",
        "Mint 22",
        "Pop 22.04",
        "Kali 2025.1",
        "Gentoo 2.17",
        "EndeavourOS rolling",
        "CachyOS rolling",
        "Zorin 17",
        "Elementary 8.0",
        "Raspbian 12",
        "Raspberry Pi OS 12",
        "Wolfi 20250101",
        "Void rolling",
        "Alpaquita 23",
        "ALT Linux 10",
        "Amazon Linux 2023",
        "AOSC OS 12",
        "Artix rolling",
        "Bluefin 41",
        "Garuda rolling",
        "InstantOS 24",
        "Mabox 24",
        "Mariner 2.0",
        "Nobara 41",
        "UOS 20",
        "OpenCloudOS 9",
        "EulerOS 2.0",
        "Oracle Linux 9.5",
        "openKylin 2.0",
        "openkylin 2.0",
        "Deepin 23",
        "deepin 23",
        "Kylin V10",
        "kylin V10",
        "PikaOS 4",
        "Solus 4.7",
        "Ultramarine 41",
    ] {
        let ua = format!("codex-tui/0.180.0 ({distro}; x86_64) xterm-256color");
        assert_eq!(
            explicit_sandbox_for_user_agent(&ua),
            Some("seccomp"),
            "{ua}"
        );
    }

    assert_eq!(
        explicit_sandbox_for_user_agent("codex-tui/0.180.0 (FreeBSD 14.2; x86_64) xterm-256color"),
        None
    );

    assert_eq!(
        parse_os_release("NAME=\"openKylin\"\nVERSION_ID=\"2.0\"\nID=openkylin\n"),
        Some(("openKylin".to_string(), "2.0".to_string()))
    );
    assert_eq!(
        parse_os_release("NAME=\"Deepin\"\nVERSION_ID=\"23\"\nID=deepin\n"),
        Some(("Deepin".to_string(), "23".to_string()))
    );
    assert_eq!(
        parse_os_release("NAME=\"Kylin Linux\"\nVERSION_ID=\"V10\"\nID=kylin\n"),
        Some(("Kylin".to_string(), "V10".to_string()))
    );
    assert_eq!(
        parse_os_release("NAME=\"openEuler\"\nVERSION_ID=\"24.03\"\nID=openeuler\n"),
        Some(("openEuler".to_string(), "24.03".to_string()))
    );
}
