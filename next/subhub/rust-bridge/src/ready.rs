//! The one JSON line a bridge prints on stdout once it accepts connections.

use std::io::Write;

use serde::Serialize;

#[derive(Debug, Serialize)]
pub struct ReadyBanner<'a> {
    pub network: &'static str,
    pub addr: &'a str,
    pub version: &'static str,
}

pub fn format_ready_banner(
    network: &'static str,
    addr: &str,
    version: &'static str,
) -> Result<String, String> {
    serde_json::to_string(&ReadyBanner {
        network,
        addr,
        version,
    })
    .map_err(|e| e.to_string())
}

pub fn write_ready_banner(
    network: &'static str,
    addr: &str,
    version: &'static str,
) -> Result<(), String> {
    let banner = format_ready_banner(network, addr, version)?;
    let mut stdout = std::io::stdout().lock();
    writeln!(stdout, "{banner}").map_err(|e| format!("write ready banner: {e}"))?;
    stdout
        .flush()
        .map_err(|e| format!("flush ready banner: {e}"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn banner_is_one_json_line_in_field_order() {
        assert_eq!(
            format_ready_banner("unix", "/tmp/a \"b\".sock", "1.2.3").unwrap(),
            r#"{"network":"unix","addr":"/tmp/a \"b\".sock","version":"1.2.3"}"#
        );
    }
}
