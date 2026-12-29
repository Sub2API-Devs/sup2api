//! `serve` command line and environment.

use std::path::PathBuf;

use crate::{DEFAULT_SERVE_BIND, MIN_BRIDGE_TOKEN_LEN};

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ServeListenTarget {
    Tcp(String),
    Unix(PathBuf),
}

impl ServeListenTarget {
    /// Rejects Unix sockets on platforms without them.
    pub fn ensure_supported(&self) -> Result<(), String> {
        if cfg!(not(unix)) && matches!(self, Self::Unix(_)) {
            return Err("--unix is only supported on unix platforms".to_string());
        }
        Ok(())
    }
}

pub fn parse_serve_args(args: &[String]) -> Result<ServeListenTarget, String> {
    let mut bind: Option<String> = None;
    let mut unix_path: Option<PathBuf> = None;
    let mut i = 0;

    while i < args.len() {
        match args[i].as_str() {
            "--bind" => {
                i += 1;
                let addr = args
                    .get(i)
                    .map(|s| s.trim())
                    .filter(|s| !s.is_empty())
                    .ok_or_else(|| "--bind requires an address".to_string())?;
                bind = Some(addr.to_string());
            }
            "--unix" => {
                i += 1;
                let raw = args
                    .get(i)
                    .map(|s| s.trim())
                    .filter(|s| !s.is_empty())
                    .ok_or_else(|| "--unix requires a socket path".to_string())?;
                unix_path = Some(PathBuf::from(raw));
            }
            other => return Err(format!("unknown serve flag {other:?}")),
        }
        i += 1;
    }

    match (unix_path, bind) {
        (Some(_), Some(_)) => Err("cannot specify both --unix and --bind".to_string()),
        (Some(path), None) => Ok(ServeListenTarget::Unix(path)),
        (None, Some(addr)) => Ok(ServeListenTarget::Tcp(addr)),
        (None, None) => Ok(ServeListenTarget::Tcp(DEFAULT_SERVE_BIND.to_string())),
    }
}

/// Reads the shared secret every bridge call must carry.
pub fn read_bridge_token_from_env(env_var: &str) -> Result<String, String> {
    validate_bridge_token(env_var, std::env::var(env_var).unwrap_or_default())
}

fn validate_bridge_token(env_var: &str, token: String) -> Result<String, String> {
    if token.len() < MIN_BRIDGE_TOKEN_LEN {
        return Err(format!(
            "{env_var} must be set to at least {MIN_BRIDGE_TOKEN_LEN} characters"
        ));
    }
    if token.chars().any(char::is_control) {
        return Err(format!("{env_var} must not contain control characters"));
    }
    Ok(token)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn parse(items: &[&str]) -> Result<ServeListenTarget, String> {
        parse_serve_args(&items.iter().map(|s| s.to_string()).collect::<Vec<_>>())
    }

    #[test]
    fn parses_targets() {
        let tcp = |addr: &str| Ok(ServeListenTarget::Tcp(addr.to_string()));
        assert_eq!(parse(&[]), tcp("127.0.0.1:0"));
        assert_eq!(
            parse(&["--bind", " 127.0.0.1:9100 "]),
            tcp("127.0.0.1:9100")
        );
        assert_eq!(
            parse(&["--unix", "/tmp/bridge.sock"]),
            Ok(ServeListenTarget::Unix(PathBuf::from("/tmp/bridge.sock")))
        );
    }

    #[test]
    fn rejects_bad_arguments() {
        for args in [
            &["--unix"][..],
            &["--bind"],
            &["--bind", "  "],
            &["--ws"],
            &["--bind", "127.0.0.1:0", "--unix", "/tmp/a.sock"],
        ] {
            assert!(parse(args).is_err(), "{args:?}");
        }
    }

    #[test]
    fn token_must_be_long_enough_and_printable() {
        let check = |token: &str| validate_bridge_token("T", token.to_string());
        assert_eq!(check("0123456789abcdef").unwrap(), "0123456789abcdef");
        for short in ["", "0123456789abcde"] {
            assert_eq!(
                check(short).unwrap_err(),
                "T must be set to at least 16 characters"
            );
        }
        assert_eq!(
            check("0123456789abcdef\n").unwrap_err(),
            "T must not contain control characters"
        );
        assert!(read_bridge_token_from_env("SUBHUB_BRIDGE_CORE_UNSET_TOKEN").is_err());
    }
}
