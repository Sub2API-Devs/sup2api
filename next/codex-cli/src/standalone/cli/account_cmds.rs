//! Account-oriented CLI subcommands (`login`, `status`, `logout`, `test`, `quota`, `reset-credits`).

use std::sync::Arc;

use serde_json::json;

use super::{has_help_flag, take_flag_value, CommonAccountFlags};
use crate::standalone::auth::{
    load_account_from_file, load_account_from_json_str, login_device_code, mask_secret,
    prepare_browser_pkce_login, resolve_auth_file_path, save_account_to_file, try_open_browser,
    LoginOptions, StoredAccount, DEFAULT_ISSUER,
};
use crate::standalone::cookies::ChatGptCookieStore;
use crate::standalone::help::{
    HELP_LOGIN, HELP_LOGOUT, HELP_QUOTA, HELP_RESET_CREDITS, HELP_STATUS, HELP_TEST,
};
use crate::standalone::http_client::StandaloneHttpClient;
use crate::standalone::local_gateway::run_account_test;
use crate::standalone::wham::{
    consume_reset_credit, fetch_quota_usage, fetch_reset_credits, format_quota_human,
    format_reset_credits_human, quota_response_json,
};

pub(super) async fn run_login_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_LOGIN}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut device_auth = false;
    let mut no_browser = false;
    let mut port: Option<u16> = None;
    let mut installation_id: Option<String> = None;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--device-auth" => device_auth = true,
            "--no-browser" => no_browser = true,
            "--port" => {
                let raw = take_flag_value(args, &mut i, "--port")?;
                port = Some(
                    raw.parse::<u16>()
                        .map_err(|e| format!("invalid --port {raw:?}: {e}"))?,
                );
            }
            "--installation-id" => {
                installation_id = Some(take_flag_value(args, &mut i, "--installation-id")?);
            }
            other => return Err(format!("unknown login flag {other:?}")),
        }
        i += 1;
    }

    let save_path =
        resolve_auth_file_path(common.auth_file.as_deref(), common.profile.as_deref(), true)?;
    let existing = save_path
        .exists()
        .then(|| load_account_from_file(&save_path).ok())
        .flatten();

    let opts = LoginOptions {
        issuer: common.issuer.unwrap_or_else(|| DEFAULT_ISSUER.to_string()),
        proxy: common.proxy,
        originator: common.originator,
        user_agent: common.user_agent,
        installation_id,
        port,
        no_browser,
        allow_private: common.allow_private,
    };

    let pool = StandaloneHttpClient::new(Arc::new(ChatGptCookieStore::new()));
    let mut account: StoredAccount = if device_auth {
        login_device_code(&pool, existing, &opts, |url, code| {
            eprintln!(
                "Open this URL in your browser:\n  {url}\nEnter code:\n  {code}\nWaiting for approval..."
            );
        })
        .await?
    } else {
        let prepared = prepare_browser_pkce_login(&opts).await?;
        eprintln!(
            "Starting local OAuth callback on http://{} ...\nOpen this URL to sign in with Codex:\n  {}",
            prepared.callback_addr, prepared.authorize_url
        );
        if !opts.no_browser {
            try_open_browser(&prepared.authorize_url);
        }
        prepared.wait_and_exchange(&pool, existing, &opts).await?
    };

    save_account_to_file(&save_path, &mut account)?;
    println!("Saved credentials to {}", save_path.display());
    if !account.email.is_empty() {
        println!("  email:           {}", account.email);
    }
    if !account.plan_type.is_empty() {
        println!("  plan_type:       {}", account.plan_type);
    }
    if !account.chatgpt_account_id.is_empty() {
        println!("  account_id:      {}", account.chatgpt_account_id);
    }
    println!("  installation_id: {}", account.installation_id);
    Ok(())
}

fn non_empty_or<'a>(s: &'a str, fallback: &'a str) -> &'a str {
    if s.is_empty() {
        fallback
    } else {
        s
    }
}

pub(super) fn run_status_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_STATUS}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut json_output = false;
    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--json" => json_output = true,
            other => return Err(format!("unknown status flag {other:?}")),
        }
        i += 1;
    }

    let (acc, path_display) = match common.credentials_json.as_deref() {
        Some(raw_json) => (
            load_account_from_json_str(raw_json)?,
            "(inline --credentials-json)".to_string(),
        ),
        None => {
            let path = resolve_auth_file_path(
                common.auth_file.as_deref(),
                common.profile.as_deref(),
                false,
            )?;
            let loaded = load_account_from_file(&path)?;
            (loaded, path.display().to_string())
        }
    };
    let orig = acc.effective_originator(common.originator.as_deref());
    let ua = acc.effective_user_agent(common.user_agent.as_deref(), &orig);
    let prx = acc.effective_proxy(common.proxy.as_deref());

    if json_output {
        let out = json!({
            "auth_file": path_display,
            "email": acc.email,
            "plan_type": acc.plan_type,
            "account_id": acc.chatgpt_account_id,
            "installation_id": acc.installation_id,
            "access_token": mask_secret(&acc.access_token),
            "refresh_token": mask_secret(&acc.refresh_token),
            "expires_at": acc.expires_at,
            "originator": orig,
            "user_agent": ua,
            "proxy": prx,
        });
        println!("{}", serde_json::to_string_pretty(&out).unwrap());
        return Ok(());
    }

    println!("auth_file:       {path_display}");
    println!("email:           {}", non_empty_or(&acc.email, "(unknown)"));
    println!(
        "plan_type:       {}",
        non_empty_or(&acc.plan_type, "(unknown)")
    );
    println!(
        "account_id:      {}",
        non_empty_or(&acc.chatgpt_account_id, "(none)")
    );
    println!("installation_id: {}", acc.installation_id);
    println!("access_token:    {}", mask_secret(&acc.access_token));
    println!("refresh_token:   {}", mask_secret(&acc.refresh_token));
    println!("expires_at:      {}", acc.expires_at);
    println!("originator:      {orig}");
    println!("user_agent:      {ua}");
    if let Some(prx) = prx {
        println!("proxy:           {prx}");
    }
    Ok(())
}

pub(super) async fn run_logout_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_LOGOUT}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut revoke = false;
    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--revoke" => revoke = true,
            other => return Err(format!("unknown logout flag {other:?}")),
        }
        i += 1;
    }

    let path = resolve_auth_file_path(
        common.auth_file.as_deref(),
        common.profile.as_deref(),
        false,
    )?;
    if !path.exists() {
        println!("No credentials file at {}", path.display());
        return Ok(());
    }
    if revoke {
        if let Ok((session, _)) = common.build_session() {
            let _ = session.revoke().await;
        }
    }
    std::fs::remove_file(&path).map_err(|e| format!("remove {}: {e}", path.display()))?;
    println!("Removed credentials file {}", path.display());
    Ok(())
}

pub(super) async fn run_test_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_TEST}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut model: Option<String> = None;
    let mut json_output = false;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--model" | "-m" => model = Some(take_flag_value(args, &mut i, "--model")?),
            "--json" => json_output = true,
            other => return Err(format!("unknown test flag {other:?}")),
        }
        i += 1;
    }

    let (session, _) = common.build_session()?;
    run_account_test(
        &session,
        common.base_url.as_deref(),
        model.as_deref(),
        json_output,
    )
    .await
}

pub(super) async fn run_quota_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_QUOTA}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut json_output = false;
    let mut raw_output = false;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--json" => json_output = true,
            "--raw" => raw_output = true,
            other => return Err(format!("unknown quota flag {other:?}")),
        }
        i += 1;
    }

    let (session, _) = common.build_session()?;
    let (summary, raw) = fetch_quota_usage(&session, common.base_url.as_deref()).await?;
    if raw_output {
        println!("{}", serde_json::to_string_pretty(&raw).unwrap());
    } else if json_output {
        println!(
            "{}",
            serde_json::to_string_pretty(&quota_response_json(&summary, &raw)).unwrap()
        );
    } else {
        println!("{}", format_quota_human(&summary));
    }
    Ok(())
}

pub(super) async fn run_reset_credits_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) || args.first().map(String::as_str) == Some("help") {
        println!("{HELP_RESET_CREDITS}");
        return Ok(());
    }

    let (action, rest) = match args.first().map(String::as_str) {
        Some("list" | "ls") => ("list", &args[1..]),
        Some("use" | "consume" | "spend") => ("use", &args[1..]),
        Some(flag) if flag.starts_with('-') => ("list", args),
        None => ("list", args),
        Some(other) => {
            return Err(format!(
                "unknown reset-credits action {other:?} (expected `list` or `use`)\n\n{HELP_RESET_CREDITS}"
            ));
        }
    };

    if has_help_flag(rest) {
        println!("{HELP_RESET_CREDITS}");
        return Ok(());
    }

    let mut common = CommonAccountFlags::default();
    let mut json_output = false;
    let mut raw_output = false;
    let mut credit_id: Option<String> = None;
    let mut request_id: Option<String> = None;

    let mut i = 0;
    while i < rest.len() {
        if common.try_consume(rest, &mut i)? {
            i += 1;
            continue;
        }
        match rest[i].as_str() {
            "--json" => json_output = true,
            "--raw" if action == "list" => raw_output = true,
            "--credit-id" | "--id" if action == "use" => {
                credit_id = Some(take_flag_value(rest, &mut i, "--credit-id")?);
            }
            "--request-id" if action == "use" => {
                request_id = Some(take_flag_value(rest, &mut i, "--request-id")?);
            }
            "-y" | "--yes" if action == "use" => {}
            other => return Err(format!("unknown reset-credits {action} flag {other:?}")),
        }
        i += 1;
    }

    let (session, _) = common.build_session()?;
    if action == "list" {
        let (list, raw) = fetch_reset_credits(&session, common.base_url.as_deref()).await?;
        if raw_output {
            println!("{}", serde_json::to_string_pretty(&raw).unwrap());
        } else if json_output {
            println!("{}", serde_json::to_string_pretty(&list).unwrap());
        } else {
            println!("{}", format_reset_credits_human(&list));
        }
        return Ok(());
    }

    let outcome = consume_reset_credit(
        &session,
        common.base_url.as_deref(),
        credit_id.as_deref(),
        request_id.as_deref(),
    )
    .await?;

    if json_output {
        println!("{}", serde_json::to_string_pretty(&outcome).unwrap());
    } else {
        println!("outcome:           {}", outcome.outcome);
        println!("windows_reset:     {}", outcome.windows_reset);
        println!("redeem_request_id: {}", outcome.redeem_request_id);
        if let Some(ref cid) = outcome.credit_id {
            println!("credit_id:         {cid}");
        }
        println!("message:           {}", outcome.message);
    }

    if outcome.is_spent_or_replayed() {
        Ok(())
    } else {
        Err(format!("{}: {}", outcome.outcome, outcome.message))
    }
}
