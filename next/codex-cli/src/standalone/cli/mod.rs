//! CLI subcommand dispatcher and common account flag parser.

mod account_cmds;
mod transport_cmds;

#[cfg(test)]
mod tests;

use std::path::PathBuf;
use std::process::ExitCode;
use std::sync::Arc;

use super::auth::{
    load_account_from_file, load_account_from_json_str, resolve_auth_file_path, AuthSession,
};
use super::cookies::ChatGptCookieStore;
use super::env_info::{
    build_host_user_agent, default_sandbox, detect_arch, detect_os_type_and_version,
    detect_terminal, CODEX_VERSION, DEFAULT_ORIGINATOR,
};
use super::help::{help_text_for, HELP_VERSION, TOP_HELP};
use super::http_client::StandaloneHttpClient;
use account_cmds::{
    run_login_cmd, run_logout_cmd, run_quota_cmd, run_reset_credits_cmd, run_status_cmd,
    run_test_cmd,
};
use transport_cmds::{run_gateway_cmd, run_request_cmd, run_responses_cmd, run_serve_cmd};

pub(super) fn has_help_flag(args: &[String]) -> bool {
    args.iter().any(|a| a == "--help" || a == "-h")
}

pub(super) fn take_flag_value(
    args: &[String],
    i: &mut usize,
    flag: &str,
) -> Result<String, String> {
    *i += 1;
    args.get(*i)
        .cloned()
        .ok_or_else(|| format!("{flag} requires a value"))
}

pub async fn run_cli(args: Vec<String>) -> ExitCode {
    let Some(cmd) = args.first().map(String::as_str) else {
        println!("{TOP_HELP}");
        return ExitCode::from(2);
    };

    let res = match cmd {
        "help" | "--help" | "-h" => run_help_cmd(&args[1..]),
        "version" | "--version" | "-V" => run_version_cmd(&args[1..]),
        "login" => run_login_cmd(&args[1..]).await,
        "status" => run_status_cmd(&args[1..]),
        "logout" => run_logout_cmd(&args[1..]).await,
        "test" => run_test_cmd(&args[1..]).await,
        "quota" | "usage" => run_quota_cmd(&args[1..]).await,
        "reset-credits" | "resets" | "reset-card" | "reset-cards" => {
            run_reset_credits_cmd(&args[1..]).await
        }
        "responses" => run_responses_cmd(&args[1..]).await,
        "gateway" => run_gateway_cmd(&args[1..]).await,
        "serve" => run_serve_cmd(&args[1..]).await,
        "request" => run_request_cmd(&args[1..]).await,
        _ => Err(format!("unknown subcommand {cmd:?}\n\n{TOP_HELP}")),
    };

    match res {
        Ok(()) => ExitCode::SUCCESS,
        Err(err) => {
            eprintln!("sub2api-codex-cli: {err}");
            ExitCode::from(1)
        }
    }
}

fn run_help_cmd(args: &[String]) -> Result<(), String> {
    let text = help_text_for(args.first().map(String::as_str))?;
    println!("{text}");
    Ok(())
}

fn run_version_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_VERSION}");
        return Ok(());
    }
    if !args.iter().any(|a| a == "--verbose" || a == "-v") {
        println!("{CODEX_VERSION}");
        return Ok(());
    }
    let (os_type, os_ver) = detect_os_type_and_version();
    println!("version: {CODEX_VERSION}");
    println!("os: {os_type} {os_ver}");
    println!("arch: {}", detect_arch());
    println!("terminal: {}", detect_terminal());
    println!("sandbox: {}", default_sandbox());
    println!("default_originator: {DEFAULT_ORIGINATOR}");
    println!(
        "default_user_agent: {}",
        build_host_user_agent(DEFAULT_ORIGINATOR)
    );
    Ok(())
}

#[derive(Default)]
pub(super) struct CommonAccountFlags {
    pub auth_file: Option<String>,
    pub profile: Option<String>,
    pub credentials_json: Option<String>,
    pub issuer: Option<String>,
    pub base_url: Option<String>,
    pub proxy: Option<String>,
    pub originator: Option<String>,
    pub user_agent: Option<String>,
    pub allow_private: bool,
}

impl CommonAccountFlags {
    pub fn try_consume(&mut self, args: &[String], i: &mut usize) -> Result<bool, String> {
        match args[*i].as_str() {
            "--auth-file" => self.auth_file = Some(take_flag_value(args, i, "--auth-file")?),
            "--profile" => self.profile = Some(take_flag_value(args, i, "--profile")?),
            "--credentials-json" => {
                self.credentials_json = Some(take_flag_value(args, i, "--credentials-json")?)
            }
            "--issuer" => self.issuer = Some(take_flag_value(args, i, "--issuer")?),
            "--base-url" => self.base_url = Some(take_flag_value(args, i, "--base-url")?),
            "--proxy" | "-x" => self.proxy = Some(take_flag_value(args, i, "--proxy")?),
            "--originator" => self.originator = Some(take_flag_value(args, i, "--originator")?),
            "--user-agent" => self.user_agent = Some(take_flag_value(args, i, "--user-agent")?),
            "--allow-private" => self.allow_private = true,
            _ => return Ok(false),
        }
        Ok(true)
    }

    pub fn build_session(&self) -> Result<(Arc<AuthSession>, Option<PathBuf>), String> {
        let (acc, file_path) = match self.credentials_json.as_deref() {
            Some(raw_json) => (load_account_from_json_str(raw_json)?, None),
            None => {
                let path = resolve_auth_file_path(
                    self.auth_file.as_deref(),
                    self.profile.as_deref(),
                    false,
                )?;
                (load_account_from_file(&path)?, Some(path))
            }
        };
        let pool = Arc::new(StandaloneHttpClient::new(Arc::new(
            ChatGptCookieStore::new(),
        )));
        let session = Arc::new(AuthSession::new(
            acc,
            file_path.clone(),
            pool,
            self.issuer.clone(),
            self.proxy.clone(),
            self.originator.clone(),
            self.user_agent.clone(),
            self.allow_private,
        ));
        Ok((session, file_path))
    }
}
