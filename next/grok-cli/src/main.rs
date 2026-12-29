mod auth;
mod billing;
mod cookies;
mod env_info;
mod header_order;
mod http_client;
mod local_gateway;
mod response_body;
mod server;
mod session_pool;
mod tls;
mod wire;
mod zstd_frame;

use std::io::{Read, Write};
use std::path::PathBuf;
use std::process::ExitCode;
use std::sync::Arc;
use std::time::Duration;

use bytes::Bytes;
use serde_json::json;

use crate::auth::{
    convert_sso_to_build, load_account_from_file, load_account_from_json_str, login_browser_pkce,
    login_device_code, mask_secret, resolve_auth_file_path, save_account_to_file, AuthSession,
    LoginOptions, StoredAccount, DEFAULT_CALLBACK_PORT, DEFAULT_ISSUER, GROK_CLIENT_ID,
};
use crate::billing::fetch_billing;
use crate::cookies::GrokCookieStore;
use crate::env_info::{
    build_host_user_agent, detect_arch, detect_os, DEFAULT_CLIENT_IDENTIFIER, GROK_CLI_VERSION,
};
use crate::http_client::{GrokHttpPool, HttpRequestSpec};
use crate::local_gateway::{
    run_account_test, run_direct_responses, run_local_gateway, LocalGatewayConfig,
};
use crate::response_body::read_decoded;

const USAGE: &str = "\
usage: sub2api-grok-cli <subcommand> [options]

subcommands:
  help        Show general help or help for one subcommand (help <subcommand>)
  version     Print version (use --verbose for detected host OS / User-Agent)
  login       Authorize Grok Build account (browser PKCE, --device-auth, --sso-token, or --api-key)
  status      Show saved local account status, base URL, and resolved User-Agent
  logout      Remove saved local credentials
  billing     Query /v1/billing weekly/monthly credits and subscription tier
  test        Run official Grok Build 1.0.45 account test ('ping')
  responses   Send a direct /v1/responses request (HTTP/2 rustls + optional zstd)
  gateway     Start local HTTP API gateway (/v1/responses, /v1/chat/completions, /v1/images/*, /v1/videos/*, /v1/tts, /v1/stt, /v1/billing)
  serve       Run internal loopback transport bridge for sub2api Core
  request     Execute a raw HTTP/2 rustls request";

fn subcommand_help(cmd: &str) -> Option<&'static str> {
    match cmd {
        "version" => Some("usage: sub2api-grok-cli version [--verbose]"),
        "login" => Some(
            "usage: sub2api-grok-cli login [--device-auth | --sso-token <cookie> | --api-key <key>] [--team] [--port <port>] [--no-browser] [--base-url <url>] [--proxy <url>] [--profile <name>] [--auth-file <path>]",
        ),
        "status" => Some("usage: sub2api-grok-cli status [--json] [--profile <name>] [--auth-file <path>]"),
        "logout" => Some("usage: sub2api-grok-cli logout [--profile <name>] [--auth-file <path>]"),
        "billing" => Some("usage: sub2api-grok-cli billing [--json] [--base-url <url>] [--proxy <url>] [--profile <name>]"),
        "test" => Some("usage: sub2api-grok-cli test [--model <id>] [--json] [--base-url <url>] [--proxy <url>]"),
        "responses" => Some("usage: sub2api-grok-cli responses [--model <id>] [--prompt <text>] [--raw-sse] [--compress-zstd]"),
        "gateway" => Some("usage: sub2api-grok-cli gateway [--bind <addr>] [--api-key <key>] [--base-url <url>] [--compress-zstd]"),
        "serve" => Some("usage: sub2api-grok-cli serve [--unix <socket_path> | --bind <addr>]  (requires SUB2API_GROK_BRIDGE_TOKEN)"),
        "request" => Some("usage: sub2api-grok-cli request [-X <method>] [-H <Name: Value>] [-d <body>] [-x <proxy>] [--compress-zstd] [--allow-private] <url>"),
        _ => None,
    }
}

fn take_flag_value(args: &[String], i: &mut usize, flag: &str) -> Result<String, String> {
    *i += 1;
    args.get(*i)
        .cloned()
        .ok_or_else(|| format!("{flag} requires a value"))
}

/// How long exit waits for leftover blocking work. `serve` keeps a read on stdin
/// pending until the parent closes the pipe, and an unbounded runtime drop would
/// wait for that read after SIGTERM/SIGINT.
const RUNTIME_SHUTDOWN_TIMEOUT: Duration = Duration::from_millis(200);

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let runtime = match tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
    {
        Ok(runtime) => runtime,
        Err(err) => {
            eprintln!("sub2api-grok-cli: start async runtime: {err}");
            return ExitCode::from(1);
        }
    };
    let code = runtime.block_on(run_cli(args));
    runtime.shutdown_timeout(RUNTIME_SHUTDOWN_TIMEOUT);
    code
}

async fn run_cli(args: Vec<String>) -> ExitCode {
    let Some(cmd) = args.first().map(String::as_str) else {
        eprintln!("{USAGE}");
        return ExitCode::from(2);
    };

    if matches!(cmd, "help" | "--help" | "-h") {
        let Some(target) = args.get(1).map(String::as_str) else {
            println!("{USAGE}");
            return ExitCode::SUCCESS;
        };
        let Some(text) = subcommand_help(target) else {
            eprintln!("sub2api-grok-cli: unknown subcommand {target:?}\n\n{USAGE}");
            return ExitCode::from(2);
        };
        println!("{text}");
        return ExitCode::SUCCESS;
    }

    if args[1..].iter().any(|a| a == "--help" || a == "-h") {
        if let Some(text) = subcommand_help(cmd) {
            println!("{text}");
            return ExitCode::SUCCESS;
        }
    }

    let res = match cmd {
        "version" | "--version" | "-V" => run_version_cmd(&args[1..]),
        "login" => run_login_cmd(&args[1..]).await,
        "status" => run_status_cmd(&args[1..]),
        "logout" => run_logout_cmd(&args[1..]),
        "billing" => run_billing_cmd(&args[1..]).await,
        "test" => run_test_cmd(&args[1..]).await,
        "responses" => run_responses_cmd(&args[1..]).await,
        "gateway" => run_gateway_cmd(&args[1..]).await,
        "serve" => run_serve_cmd(&args[1..]).await,
        "request" => run_request_cmd(&args[1..]).await,
        _ => Err(format!("unknown subcommand {cmd:?}\n\n{USAGE}")),
    };

    match res {
        Ok(()) => ExitCode::SUCCESS,
        Err(err) => {
            eprintln!("sub2api-grok-cli: {err}");
            ExitCode::from(1)
        }
    }
}

fn run_version_cmd(args: &[String]) -> Result<(), String> {
    if !args.iter().any(|a| a == "--verbose" || a == "-v") {
        println!("{GROK_CLI_VERSION}");
        return Ok(());
    }
    println!("version: {GROK_CLI_VERSION}");
    println!("os: {}", detect_os());
    println!("arch: {}", detect_arch());
    println!("default_client_identifier: {DEFAULT_CLIENT_IDENTIFIER}");
    println!(
        "default_user_agent: {}",
        build_host_user_agent(DEFAULT_CLIENT_IDENTIFIER, GROK_CLI_VERSION)
    );
    Ok(())
}

#[derive(Default)]
struct CommonAccountFlags {
    auth_file: Option<String>,
    profile: Option<String>,
    credentials_json: Option<String>,
    issuer: Option<String>,
    base_url: Option<String>,
    proxy: Option<String>,
    client_version: Option<String>,
    client_identifier: Option<String>,
    user_agent: Option<String>,
    allow_private: bool,
}

impl CommonAccountFlags {
    fn try_consume(&mut self, args: &[String], i: &mut usize) -> Result<bool, String> {
        match args[*i].as_str() {
            "--auth-file" => self.auth_file = Some(take_flag_value(args, i, "--auth-file")?),
            "--profile" => self.profile = Some(take_flag_value(args, i, "--profile")?),
            "--credentials-json" => {
                self.credentials_json = Some(take_flag_value(args, i, "--credentials-json")?)
            }
            "--issuer" => self.issuer = Some(take_flag_value(args, i, "--issuer")?),
            "--base-url" => self.base_url = Some(take_flag_value(args, i, "--base-url")?),
            "--proxy" | "-x" => self.proxy = Some(take_flag_value(args, i, "--proxy")?),
            "--client-version" => {
                self.client_version = Some(take_flag_value(args, i, "--client-version")?)
            }
            "--client-identifier" => {
                self.client_identifier = Some(take_flag_value(args, i, "--client-identifier")?)
            }
            "--user-agent" => self.user_agent = Some(take_flag_value(args, i, "--user-agent")?),
            "--allow-private" => self.allow_private = true,
            _ => return Ok(false),
        }
        Ok(true)
    }

    fn build_session(&self) -> Result<(Arc<AuthSession>, Option<PathBuf>), String> {
        let (acc, file_path) = match self.credentials_json.as_deref() {
            Some(raw_json) => (load_account_from_json_str(raw_json)?, None),
            None => {
                let read_path = resolve_auth_file_path(
                    self.auth_file.as_deref(),
                    self.profile.as_deref(),
                    false,
                )?;
                let write_path = resolve_auth_file_path(
                    self.auth_file.as_deref(),
                    self.profile.as_deref(),
                    true,
                )?;
                (load_account_from_file(&read_path)?, Some(write_path))
            }
        };
        let pool = Arc::new(GrokHttpPool::new(Arc::new(GrokCookieStore::new())));
        let session = Arc::new(AuthSession::new(
            acc,
            file_path.clone(),
            pool,
            self.issuer.clone(),
            self.proxy.clone(),
            self.client_version.clone(),
            self.client_identifier.clone(),
            self.user_agent.clone(),
            self.allow_private,
        ));
        Ok((session, file_path))
    }
}

async fn run_login_cmd(args: &[String]) -> Result<(), String> {
    let mut common = CommonAccountFlags::default();
    let mut device_auth = false;
    let mut team = false;
    let mut no_browser = false;
    let mut port = DEFAULT_CALLBACK_PORT;
    let mut sso_token: Option<String> = None;
    let mut api_key: Option<String> = None;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--device-auth" => device_auth = true,
            "--team" => team = true,
            "--no-browser" => no_browser = true,
            "--port" => {
                let raw = take_flag_value(args, &mut i, "--port")?;
                port = raw
                    .parse::<u16>()
                    .map_err(|e| format!("invalid --port {raw:?}: {e}"))?;
            }
            "--sso-token" => sso_token = Some(take_flag_value(args, &mut i, "--sso-token")?),
            "--api-key" => api_key = Some(take_flag_value(args, &mut i, "--api-key")?),
            other => return Err(format!("unknown login flag {other:?}")),
        }
        i += 1;
    }

    let pool = Arc::new(GrokHttpPool::new(Arc::new(GrokCookieStore::new())));
    let mut acc = if let Some(key) = api_key {
        let mut a = StoredAccount {
            auth_mode: "api_key".to_string(),
            api_key: key.trim().to_string(),
            access_token: key.trim().to_string(),
            base_url: common.base_url.clone().unwrap_or_default(),
            proxy: common.proxy.clone().unwrap_or_default(),
            ..Default::default()
        };
        a.normalize();
        a
    } else {
        let opts = LoginOptions {
            issuer: common
                .issuer
                .clone()
                .unwrap_or_else(|| DEFAULT_ISSUER.to_string()),
            client_id: GROK_CLIENT_ID.to_string(),
            proxy: common.proxy.clone(),
            client_version: common.client_version.clone(),
            client_identifier: common.client_identifier.clone(),
            user_agent: common.user_agent.clone(),
            allow_private: common.allow_private,
            team,
            port,
            no_browser,
        };
        if let Some(sso) = sso_token {
            convert_sso_to_build(&pool, &sso, &opts).await?
        } else if device_auth {
            login_device_code(&pool, &opts).await?
        } else {
            login_browser_pkce(&pool, &opts).await?
        }
    };

    if let Some(ref b) = common.base_url {
        acc.base_url = b.trim().trim_end_matches('/').to_string();
    }
    if let Some(ref v) = common.client_version {
        acc.client_version = v.trim().to_string();
    }
    if let Some(ref id) = common.client_identifier {
        acc.client_identifier = id.trim().to_string();
    }
    if let Some(ref ua) = common.user_agent {
        acc.user_agent = ua.trim().to_string();
    }

    let out_path =
        resolve_auth_file_path(common.auth_file.as_deref(), common.profile.as_deref(), true)?;
    save_account_to_file(&out_path, &acc)?;
    println!("Saved Grok Build credentials to {}", out_path.display());
    println!("  auth_mode: {}", acc.auth_mode);
    if !acc.email.is_empty() {
        println!("  email: {}", acc.email);
    }
    if !acc.user_id.is_empty() {
        println!("  user_id: {}", acc.user_id);
    }
    Ok(())
}

fn run_status_cmd(args: &[String]) -> Result<(), String> {
    let mut common = CommonAccountFlags::default();
    let mut json_out = false;
    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--json" => json_out = true,
            other => return Err(format!("unknown status flag {other:?}")),
        }
        i += 1;
    }
    let path = resolve_auth_file_path(
        common.auth_file.as_deref(),
        common.profile.as_deref(),
        false,
    )?;
    let acc = load_account_from_file(&path)?;
    let base_url = acc.effective_base_url(common.base_url.as_deref());
    if json_out {
        println!(
            "{}",
            serde_json::to_string_pretty(&json!({
                "auth_file": path.display().to_string(),
                "auth_mode": acc.auth_mode,
                "email": acc.email,
                "user_id": acc.user_id,
                "base_url": base_url,
                "expires_at": acc.expires_at,
                "access_token": mask_secret(acc.effective_token()),
                "has_refresh_token": !acc.refresh_token.is_empty(),
            }))
            .unwrap()
        );
        return Ok(());
    }
    println!("auth_file: {}", path.display());
    println!("auth_mode: {}", acc.auth_mode);
    println!("email: {}", acc.email);
    println!("user_id: {}", acc.user_id);
    println!("base_url: {base_url}");
    println!("access_token: {}", mask_secret(acc.effective_token()));
    println!("has_refresh_token: {}", !acc.refresh_token.is_empty());
    Ok(())
}

fn run_logout_cmd(args: &[String]) -> Result<(), String> {
    let mut common = CommonAccountFlags::default();
    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        return Err(format!("unknown logout flag {:?}", args[i]));
    }
    let path =
        resolve_auth_file_path(common.auth_file.as_deref(), common.profile.as_deref(), true)?;
    if path.exists() {
        std::fs::remove_file(&path).map_err(|e| format!("remove {}: {e}", path.display()))?;
        println!("Removed {}", path.display());
    } else {
        println!("No auth file found at {}", path.display());
    }
    Ok(())
}

async fn run_billing_cmd(args: &[String]) -> Result<(), String> {
    let mut common = CommonAccountFlags::default();
    let mut json_out = false;
    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--json" => json_out = true,
            other => return Err(format!("unknown billing flag {other:?}")),
        }
        i += 1;
    }
    let (session, _) = common.build_session()?;
    let snap = session.snapshot().await;
    let base_url = snap.effective_base_url(common.base_url.as_deref());
    let summary = fetch_billing(&session, &base_url).await?;
    if json_out {
        println!("{}", serde_json::to_string_pretty(&summary).unwrap());
        return Ok(());
    }
    println!("plan: {}", summary.plan.as_deref().unwrap_or("unknown"));
    if let Some(pct) = summary.usage_percent {
        println!("weekly_usage_percent: {pct:.1}%");
    }
    if let (Some(used), Some(limit)) = (summary.used_cents, summary.monthly_limit_cents) {
        println!("monthly: ${:.2} / ${:.2}", used / 100.0, limit / 100.0);
    }
    if let Some(bal) = summary.prepaid_balance {
        println!("prepaid_balance: ${bal:.2}");
    }
    Ok(())
}

async fn run_test_cmd(args: &[String]) -> Result<(), String> {
    let mut common = CommonAccountFlags::default();
    let mut model: Option<String> = None;
    let mut json_out = false;
    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--model" | "-m" => model = Some(take_flag_value(args, &mut i, "--model")?),
            "--json" => json_out = true,
            other => return Err(format!("unknown test flag {other:?}")),
        }
        i += 1;
    }
    let (session, _) = common.build_session()?;
    run_account_test(
        &session,
        common.base_url.as_deref(),
        model.as_deref(),
        json_out,
    )
    .await
}

async fn run_responses_cmd(args: &[String]) -> Result<(), String> {
    let mut common = CommonAccountFlags::default();
    let mut model: Option<String> = None;
    let mut prompt: Option<String> = None;
    let mut raw_sse = false;
    let mut compress_zstd = false;
    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--model" | "-m" => model = Some(take_flag_value(args, &mut i, "--model")?),
            "--prompt" | "-p" => prompt = Some(take_flag_value(args, &mut i, "--prompt")?),
            "--raw-sse" => raw_sse = true,
            "--compress-zstd" => compress_zstd = true,
            other if prompt.is_none() && !other.starts_with('-') => {
                prompt = Some(other.to_string());
            }
            other => return Err(format!("unknown responses flag {other:?}")),
        }
        i += 1;
    }
    let prompt_text = match prompt {
        Some(p) => p,
        None => {
            let mut s = String::new();
            std::io::stdin()
                .read_to_string(&mut s)
                .map_err(|e| format!("read stdin: {e}"))?;
            s.trim().to_string()
        }
    };
    if prompt_text.is_empty() {
        return Err("prompt is required (pass --prompt or pipe stdin)".to_string());
    }
    let (session, _) = common.build_session()?;
    run_direct_responses(
        &session,
        common.base_url.as_deref(),
        model.as_deref(),
        &prompt_text,
        raw_sse,
        compress_zstd,
    )
    .await
}

async fn run_gateway_cmd(args: &[String]) -> Result<(), String> {
    let mut common = CommonAccountFlags::default();
    let mut bind = "127.0.0.1:8788".to_string();
    let mut api_key: Option<String> = None;
    let mut compress_zstd = false;
    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--bind" | "-b" => bind = take_flag_value(args, &mut i, "--bind")?,
            "--api-key" => api_key = Some(take_flag_value(args, &mut i, "--api-key")?),
            "--compress-zstd" => compress_zstd = true,
            other => return Err(format!("unknown gateway flag {other:?}")),
        }
        i += 1;
    }
    let (session, _) = common.build_session()?;
    run_local_gateway(
        session,
        LocalGatewayConfig {
            bind,
            api_key,
            base_url: common.base_url,
            compress_zstd,
        },
    )
    .await
}

async fn run_serve_cmd(args: &[String]) -> Result<(), String> {
    let target = subhub_bridge_core::parse_serve_args(args)?;
    server::run_serve(target).await
}

async fn run_request_cmd(args: &[String]) -> Result<(), String> {
    let mut method = "GET".to_string();
    let mut url: Option<String> = None;
    let mut headers = Vec::new();
    let mut proxy: Option<String> = None;
    let mut allow_private = false;
    let mut compress_zstd = false;
    let mut body: Option<String> = None;

    let mut i = 0;
    while i < args.len() {
        match args[i].as_str() {
            "-X" | "--method" => method = take_flag_value(args, &mut i, "--method")?,
            "-H" | "--header" => {
                let raw = take_flag_value(args, &mut i, "--header")?;
                let (k, v) = raw
                    .split_once(':')
                    .ok_or_else(|| format!("invalid header {raw:?}"))?;
                headers.push((k.trim().to_string(), v.trim().to_string()));
            }
            "-d" | "--data" => body = Some(take_flag_value(args, &mut i, "--data")?),
            "-x" | "--proxy" => proxy = Some(take_flag_value(args, &mut i, "--proxy")?),
            "--allow-private" => allow_private = true,
            "--compress-zstd" => compress_zstd = true,
            other if url.is_none() && !other.starts_with('-') => {
                url = Some(other.to_string());
            }
            other => return Err(format!("unknown request flag {other:?}")),
        }
        i += 1;
    }
    let url = url.ok_or("URL is required")?;
    let pool = GrokHttpPool::new(Arc::new(GrokCookieStore::new()));
    let spec = HttpRequestSpec {
        method,
        url,
        headers,
        proxy,
        follow_redirects: false,
        allow_private,
        compress_zstd,
        force_http1: false,
        cookie_scope: None,
        ..Default::default()
    };
    let resp = pool
        .execute(&spec, Bytes::from(body.unwrap_or_default()))
        .await?;
    eprintln!("HTTP {}", resp.status().as_u16());
    let bytes = read_decoded(resp).await?;
    std::io::stdout()
        .write_all(&bytes)
        .map_err(|e| e.to_string())?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn subcommand_help_covers_all_commands_and_documents_serve_unix_flag() {
        for cmd in [
            "version",
            "login",
            "status",
            "logout",
            "billing",
            "test",
            "responses",
            "gateway",
            "serve",
            "request",
        ] {
            let text = subcommand_help(cmd).unwrap_or_else(|| panic!("missing help for {cmd}"));
            assert!(!text.is_empty());
        }
        let serve_help = subcommand_help("serve").unwrap();
        assert!(serve_help.contains("[--unix <socket_path> | --bind <addr>]"));
        assert!(subcommand_help("nonexistent").is_none());
    }
}
