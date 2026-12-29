//! Transport & server CLI subcommands (`responses`, `gateway`, `serve`, `request`).

use std::io::{Read, Write};
use std::sync::Arc;

use bytes::Bytes;
use futures_util::StreamExt;
use serde_json::json;

use super::{has_help_flag, take_flag_value, CommonAccountFlags};
use crate::http_client::{read_decoded_body, response_headers_vec, HttpRequestSpec};
use crate::server;
use crate::standalone::cookies::ChatGptCookieStore;
use crate::standalone::help::{HELP_GATEWAY, HELP_REQUEST, HELP_RESPONSES, HELP_SERVE};
use crate::standalone::http_client::StandaloneHttpClient;
use crate::standalone::local_gateway::{
    run_direct_responses, run_local_gateway, LocalGatewayConfig,
};
use crate::standalone::wire::DEFAULT_RESPONSES_MODEL;

pub(super) async fn run_responses_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_RESPONSES}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut model = DEFAULT_RESPONSES_MODEL.to_string();
    let mut prompt: Option<String> = None;
    let mut instructions: Option<String> = None;
    let mut service_tier: Option<String> = None;
    let mut data_json: Option<String> = None;
    let mut read_stdin = false;
    let mut raw_sse = false;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--model" | "-m" => model = take_flag_value(args, &mut i, "--model")?,
            "--prompt" | "-p" => prompt = Some(take_flag_value(args, &mut i, "--prompt")?),
            "--instructions" => {
                instructions = Some(take_flag_value(args, &mut i, "--instructions")?)
            }
            "--service-tier" => {
                service_tier = Some(take_flag_value(args, &mut i, "--service-tier")?)
            }
            "--data" | "-d" => data_json = Some(take_flag_value(args, &mut i, "--data")?),
            "--stdin" => read_stdin = true,
            "--raw-sse" => raw_sse = true,
            other if !other.starts_with('-') && prompt.is_none() && data_json.is_none() => {
                prompt = Some(other.to_string());
            }
            other => return Err(format!("unknown responses flag {other:?}")),
        }
        i += 1;
    }

    let raw_body = if read_stdin {
        let mut buf = Vec::new();
        std::io::stdin()
            .read_to_end(&mut buf)
            .map_err(|e| format!("read stdin: {e}"))?;
        buf
    } else if let Some(raw) = data_json {
        raw.into_bytes()
    } else if let Some(text) = prompt {
        let mut obj = json!({
            "model": model,
            "input": text,
        });
        if let Some(instr) = instructions {
            obj["instructions"] = json!(instr);
        }
        if let Some(st) = service_tier {
            obj["service_tier"] = json!(st);
        }
        serde_json::to_vec(&obj).map_err(|e| e.to_string())?
    } else {
        return Err("provide --prompt <TEXT>, --data <JSON>, or --stdin".to_string());
    };

    let (session, _) = common.build_session()?;
    run_direct_responses(&session, common.base_url.as_deref(), &raw_body, raw_sse).await
}

pub(super) async fn run_gateway_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_GATEWAY}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut bind = "127.0.0.1:8787".to_string();
    let mut api_key: Option<String> = None;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--bind" => bind = take_flag_value(args, &mut i, "--bind")?,
            "--api-key" => {
                let raw = take_flag_value(args, &mut i, "--api-key")?;
                if raw.trim().is_empty() {
                    return Err("--api-key requires a non-empty value".to_string());
                }
                api_key = Some(raw);
            }
            other => return Err(format!("unknown gateway flag {other:?}")),
        }
        i += 1;
    }

    let (session, _) = common.build_session()?;
    let cfg = Arc::new(LocalGatewayConfig {
        session,
        base_url: common.base_url,
        required_api_key: api_key,
    });
    run_local_gateway(&bind, cfg).await
}

pub(super) async fn run_serve_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_SERVE}");
        return Ok(());
    }
    let target = subhub_bridge_core::parse_serve_args(args)?;
    server::run_serve(target).await
}

pub(super) async fn run_request_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_REQUEST}");
        return Ok(());
    }
    let mut spec = HttpRequestSpec {
        method: "GET".to_string(),
        ..Default::default()
    };
    let mut body_arg: Option<Vec<u8>> = None;
    let mut read_stdin = false;
    let mut include_headers = false;

    let mut i = 0;
    while i < args.len() {
        match args[i].as_str() {
            "--method" | "-X" => spec.method = take_flag_value(args, &mut i, "--method")?,
            "--url" => spec.url = take_flag_value(args, &mut i, "--url")?,
            "--header" | "-H" => {
                let raw = take_flag_value(args, &mut i, "--header")?;
                let (k, v) = raw
                    .split_once(':')
                    .ok_or_else(|| format!("header {raw:?} must be NAME:VALUE"))?;
                spec.headers
                    .push((k.trim().to_string(), v.trim().to_string()));
            }
            "--proxy" | "-x" => spec.proxy = Some(take_flag_value(args, &mut i, "--proxy")?),
            "--cookie-scope" => {
                spec.cookie_scope = Some(take_flag_value(args, &mut i, "--cookie-scope")?);
            }
            "--data" | "-d" => {
                let d = take_flag_value(args, &mut i, "--data")?;
                if spec.method == "GET" {
                    spec.method = "POST".to_string();
                }
                body_arg = Some(d.into_bytes());
            }
            "--stdin" => read_stdin = true,
            "--compress-zstd" => spec.compress_zstd = true,
            "--follow-redirects" | "-L" => spec.follow_redirects = true,
            "--allow-private" => spec.allow_private = true,
            "--include" | "-i" => include_headers = true,
            other if !other.starts_with('-') && spec.url.is_empty() => {
                spec.url = other.to_string();
            }
            other => return Err(format!("unknown request argument {other:?}")),
        }
        i += 1;
    }

    if spec.url.is_empty() {
        return Err("--url is required".to_string());
    }

    let body = if read_stdin {
        let mut buf = Vec::new();
        std::io::stdin()
            .read_to_end(&mut buf)
            .map_err(|e| format!("read stdin: {e}"))?;
        Bytes::from(buf)
    } else {
        Bytes::from(body_arg.unwrap_or_default())
    };

    let cookies = Arc::new(ChatGptCookieStore::new());
    let pool = StandaloneHttpClient::new(cookies);
    let resp = pool.execute(&spec, body).await?;

    let is_compressed = crate::http_client::has_compressed_content_encoding(resp.headers());

    if include_headers {
        let mut stdout = std::io::stdout().lock();
        writeln!(stdout, "HTTP {}", resp.status().as_u16()).map_err(|e| e.to_string())?;
        for (k, v) in response_headers_vec(resp.headers()) {
            writeln!(stdout, "{k}: {v}").map_err(|e| e.to_string())?;
        }
        writeln!(stdout).map_err(|e| e.to_string())?;
    }

    if is_compressed {
        let decoded = read_decoded_body(resp).await?;
        let mut stdout = std::io::stdout().lock();
        stdout.write_all(&decoded).map_err(|e| e.to_string())?;
        stdout.flush().map_err(|e| e.to_string())?;
        return Ok(());
    }

    let mut stream = resp.bytes_stream();
    while let Some(chunk) = stream.next().await {
        let chunk = chunk.map_err(|e| format!("read response stream: {e}"))?;
        let mut stdout = std::io::stdout().lock();
        stdout.write_all(&chunk).map_err(|e| e.to_string())?;
        stdout.flush().map_err(|e| e.to_string())?;
    }
    Ok(())
}
