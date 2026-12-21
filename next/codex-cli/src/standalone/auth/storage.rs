//! Credential file path resolution, atomic disk persistence, and secret masking.

use std::env;
use std::fs;
use std::io::Write;
use std::path::{Path, PathBuf};

use super::{unix_now_secs, StoredAccount, AUTH_FILE_ENV};

fn rfc3339_now_utc() -> String {
    let secs = unix_now_secs().max(0);
    let days = secs / 86_400;
    let rem = secs % 86_400;
    let z = days + 719_468;
    let era = if z >= 0 { z } else { z - 146_096 } / 146_097;
    let doe = z - era * 146_097;
    let yoe = (doe - doe / 1460 + doe / 36524 - doe / 146_096) / 365;
    let y = yoe + era * 400;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = if m <= 2 { y + 1 } else { y };
    let hour = rem / 3600;
    let min = (rem % 3600) / 60;
    let sec = rem % 60;
    format!("{year:04}-{m:02}-{d:02}T{hour:02}:{min:02}:{sec:02}Z")
}

fn home_dir() -> Result<PathBuf, String> {
    if let Ok(h) = env::var("HOME") {
        if !h.trim().is_empty() {
            return Ok(PathBuf::from(h.trim()));
        }
    }
    if let Ok(up) = env::var("USERPROFILE") {
        if !up.trim().is_empty() {
            return Ok(PathBuf::from(up.trim()));
        }
    }
    Err(
        "cannot determine user home directory (set --auth-file or SUB2API_CODEX_AUTH_FILE)"
            .to_string(),
    )
}

fn default_codex_dir() -> Result<PathBuf, String> {
    Ok(home_dir()?.join(".sub2api-codex"))
}

pub fn resolve_auth_file_path(
    explicit_file: Option<&str>,
    profile: Option<&str>,
    for_write: bool,
) -> Result<PathBuf, String> {
    if let Some(p) = explicit_file.map(str::trim).filter(|s| !s.is_empty()) {
        return Ok(PathBuf::from(p));
    }
    if let Some(prof) = profile.map(str::trim).filter(|s| !s.is_empty()) {
        if !prof
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.'))
        {
            return Err(format!("invalid profile name {prof:?}; use [A-Za-z0-9._-]"));
        }
        return Ok(default_codex_dir()?
            .join("accounts")
            .join(format!("{prof}.json")));
    }
    if let Ok(env_path) = env::var(AUTH_FILE_ENV) {
        let trimmed = env_path.trim();
        if !trimmed.is_empty() {
            return Ok(PathBuf::from(trimmed));
        }
    }
    let primary = default_codex_dir()?.join("auth.json");
    if !for_write && !primary.exists() {
        if let Ok(codex_home) = env::var("CODEX_HOME") {
            let candidate = PathBuf::from(codex_home.trim()).join("auth.json");
            if candidate.exists() {
                return Ok(candidate);
            }
        }
        if let Ok(home) = home_dir() {
            let candidate = home.join(".codex").join("auth.json");
            if candidate.exists() {
                return Ok(candidate);
            }
        }
    }
    Ok(primary)
}

pub fn load_account_from_file(path: &Path) -> Result<StoredAccount, String> {
    let raw = fs::read_to_string(path)
        .map_err(|e| format!("read credentials file {}: {e}", path.display()))?;
    let mut acc: StoredAccount = serde_json::from_str(&raw)
        .map_err(|e| format!("parse credentials file {}: {e}", path.display()))?;
    acc.normalize(path.parent())?;
    if acc.access_token.is_empty() {
        return Err(format!(
            "credentials file {} has no access_token; run `sub2api-codex-cli login` first",
            path.display()
        ));
    }
    Ok(acc)
}

pub fn load_account_from_json_str(raw: &str) -> Result<StoredAccount, String> {
    let mut acc: StoredAccount =
        serde_json::from_str(raw).map_err(|e| format!("parse credentials JSON: {e}"))?;
    acc.normalize(None)?;
    if acc.access_token.is_empty() {
        return Err("credentials JSON has no access_token".to_string());
    }
    Ok(acc)
}

pub fn save_account_to_file(path: &Path, acc: &mut StoredAccount) -> Result<(), String> {
    let parent = path
        .parent()
        .ok_or_else(|| format!("invalid credentials path {}", path.display()))?;
    fs::create_dir_all(parent)
        .map_err(|e| format!("create credentials directory {}: {e}", parent.display()))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(parent, fs::Permissions::from_mode(0o700));
    }

    acc.last_refresh = Some(rfc3339_now_utc());
    acc.normalize(Some(parent))?;

    if path.file_name().and_then(|n| n.to_str()) == Some("auth.json") {
        let inst_path = parent.join("installation_id");
        if !inst_path.exists() {
            let _ = fs::write(&inst_path, format!("{}\n", acc.installation_id));
        }
    }

    let mut serialized =
        serde_json::to_vec_pretty(acc).map_err(|e| format!("serialize credentials JSON: {e}"))?;
    serialized.push(b'\n');

    let tmp_name = format!(
        ".{}.tmp.{}",
        path.file_name()
            .and_then(|s| s.to_str())
            .unwrap_or("auth.json"),
        std::process::id()
    );
    let tmp_path = parent.join(tmp_name);
    {
        let mut opts = fs::OpenOptions::new();
        opts.write(true).create(true).truncate(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            opts.mode(0o600);
        }
        let mut f = opts
            .open(&tmp_path)
            .map_err(|e| format!("create temp credentials {}: {e}", tmp_path.display()))?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = f.set_permissions(fs::Permissions::from_mode(0o600));
        }
        f.write_all(&serialized)
            .map_err(|e| format!("write temp credentials {}: {e}", tmp_path.display()))?;
        f.sync_all()
            .map_err(|e| format!("sync temp credentials {}: {e}", tmp_path.display()))?;
    }
    fs::rename(&tmp_path, path).map_err(|e| {
        let _ = fs::remove_file(&tmp_path);
        format!("persist credentials {}: {e}", path.display())
    })
}

pub fn mask_secret(s: &str) -> String {
    let trimmed = s.trim();
    if trimmed.is_empty() {
        return "(none)".to_string();
    }
    if trimmed.len() <= 10 {
        return "******".to_string();
    }
    format!("{}...****", &trimmed[..6])
}
