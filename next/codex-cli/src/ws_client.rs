use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll};

use base64::engine::general_purpose::STANDARD as BASE64_STD;
use base64::Engine;
use bytes::{Bytes, BytesMut};
use http::{header, HeaderMap, HeaderName, HeaderValue};
use rustls_pki_types::ServerName;
use serde::{Deserialize, Serialize};
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, ReadBuf, ReadHalf, WriteHalf};
use tokio::net::TcpStream;
use tokio_rustls::TlsConnector;
use url::Url;

use crate::cookies::{resolve_account_scope, ChatGptCookieStore};
use crate::http_client::{response_headers_vec, HttpResponseMeta};
use crate::tls::{build_rustls_client_config, check_and_resolve_target, check_and_resolve_url};
use crate::ws_proto::{
    derive_ws_accept_key, generate_ws_key, parse_permessage_deflate, split_ws_with_deflate,
    WsReader, WsRole, WsWriter, PERMESSAGE_DEFLATE_OFFER,
};

const MAX_WS_HANDSHAKE_HEADER_BYTES: usize = 64 * 1024;
const MAX_WS_REJECT_BODY_BYTES: usize = 4 * 1024 * 1024;

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WsConnectSpec {
    pub url: String,
    #[serde(default)]
    pub headers: Vec<(String, String)>,
    #[serde(default)]
    pub proxy: Option<String>,
    #[serde(default)]
    pub allow_private: bool,
    #[serde(default)]
    pub allow_private_proxy: bool,
    #[serde(default)]
    pub cookie_scope: Option<String>,
    #[serde(default)]
    pub ephemeral: bool,
}

pub trait AsyncReadWrite: AsyncRead + AsyncWrite + Unpin + Send {}
impl<T: AsyncRead + AsyncWrite + Unpin + Send> AsyncReadWrite for T {}

pub struct BoxedStream(pub Box<dyn AsyncReadWrite>);

impl AsyncRead for BoxedStream {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<std::io::Result<()>> {
        Pin::new(&mut *self.0).poll_read(cx, buf)
    }
}

impl AsyncWrite for BoxedStream {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<std::io::Result<usize>> {
        Pin::new(&mut *self.0).poll_write(cx, buf)
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<std::io::Result<()>> {
        Pin::new(&mut *self.0).poll_flush(cx)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<std::io::Result<()>> {
        Pin::new(&mut *self.0).poll_shutdown(cx)
    }
}

pub enum WsConnectOutcome {
    Connected {
        reader: WsReader<ReadHalf<BoxedStream>>,
        writer: WsWriter<WriteHalf<BoxedStream>>,
        handshake_meta: HttpResponseMeta,
    },
    HttpRejected {
        meta: HttpResponseMeta,
        body: Bytes,
    },
}

/// Connects to an upstream WebSocket using pure `rustls` (with empty ALPN, never
/// advertising `h2`), `permessage-deflate` negotiation, per-account cookie jar,
/// and optional HTTP/HTTPS `CONNECT` or `SOCKS5` proxy, matching
/// `codex-rs/websocket-client` and `codex-api/src/endpoint/responses_websocket.rs`.
pub async fn connect_upstream_ws(
    spec: &WsConnectSpec,
    cookies: &Arc<ChatGptCookieStore>,
) -> Result<WsConnectOutcome, String> {
    let mut target_url =
        Url::parse(&spec.url).map_err(|e| format!("invalid WebSocket URL: {e}"))?;
    match target_url.scheme() {
        "ws" | "wss" => {}
        "http" => {
            let _ = target_url.set_scheme("ws");
        }
        "https" => {
            let _ = target_url.set_scheme("wss");
        }
        other => {
            return Err(format!("unsupported WebSocket scheme {other}"));
        }
    }
    let host = target_url
        .host_str()
        .ok_or_else(|| "WebSocket URL missing host".to_string())?
        .trim_start_matches('[')
        .trim_end_matches(']')
        .to_string();
    let port = target_url
        .port_or_known_default()
        .ok_or_else(|| "WebSocket URL missing port".to_string())?;

    let scope = resolve_account_scope(spec.cookie_scope.as_deref(), &spec.headers);

    let proxy_raw = spec
        .proxy
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty());

    let tcp_or_tunnel = if let Some(proxy_str) = proxy_raw {
        let proxy_url = Url::parse(proxy_str).map_err(|e| format!("invalid proxy URL: {e}"))?;
        let allow_proxy = spec.allow_private || spec.allow_private_proxy;
        check_and_resolve_url(&proxy_url, allow_proxy, true, true).await?;
        check_and_resolve_target(&target_url, spec.allow_private, true).await?;
        dial_via_proxy(&proxy_url, &host, port, allow_proxy).await?
    } else {
        let addrs = check_and_resolve_target(&target_url, spec.allow_private, false).await?;
        dial_direct(&addrs).await?
    };

    let mut transport: BoxedStream = if target_url.scheme() == "wss" {
        let tls_cfg = build_rustls_client_config()?;
        let server_name = ServerName::try_from(host.clone())
            .map_err(|e| format!("invalid TLS server name {host:?}: {e}"))?;
        let tls_stream = TlsConnector::from(tls_cfg)
            .connect(server_name, tcp_or_tunnel)
            .await
            .map_err(|e| format!("WebSocket TLS handshake failed: {e}"))?;
        BoxedStream(Box::new(tls_stream))
    } else {
        tcp_or_tunnel
    };

    let host_header = match (target_url.scheme(), target_url.port()) {
        (_, None) => target_url.host_str().unwrap_or(&host).to_string(),
        ("ws", Some(80)) | ("wss", Some(443)) => target_url.host_str().unwrap_or(&host).to_string(),
        (_, Some(p)) => format!("{}:{p}", target_url.host_str().unwrap_or(&host)),
    };

    let mut resource = if target_url.path().is_empty() {
        "/".to_string()
    } else {
        target_url.path().to_string()
    };
    if let Some(q) = target_url.query() {
        resource.push('?');
        resource.push_str(q);
    }

    let sec_key = generate_ws_key()?;
    let mut req_bytes = Vec::with_capacity(1024);
    req_bytes.extend_from_slice(format!("GET {resource} HTTP/1.1\r\n").as_bytes());
    req_bytes.extend_from_slice(format!("Host: {host_header}\r\n").as_bytes());
    req_bytes.extend_from_slice(
        b"Connection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n",
    );
    req_bytes.extend_from_slice(format!("Sec-WebSocket-Key: {sec_key}\r\n").as_bytes());

    let mut existing_cookies: Vec<String> = Vec::new();
    let mut has_ws_extensions = false;
    for (name, value) in &spec.headers {
        let hn = HeaderName::from_bytes(name.trim().as_bytes())
            .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
        if matches!(
            hn,
            header::HOST
                | header::CONNECTION
                | header::UPGRADE
                | header::SEC_WEBSOCKET_VERSION
                | header::SEC_WEBSOCKET_KEY
        ) {
            continue;
        }
        if hn == header::COOKIE {
            let trimmed = value.trim();
            if !trimmed.is_empty() {
                existing_cookies.push(trimmed.to_string());
            }
            continue;
        } else if hn == header::SEC_WEBSOCKET_EXTENSIONS {
            has_ws_extensions = true;
        }
        let hv = HeaderValue::from_str(value)
            .map_err(|e| format!("invalid header value for {name:?}: {e}"))?;
        let wire_name: &[u8] = if hn == header::ORIGIN {
            b"Origin"
        } else if hn == header::SEC_WEBSOCKET_PROTOCOL {
            b"Sec-WebSocket-Protocol"
        } else {
            hn.as_str().as_bytes()
        };
        req_bytes.extend_from_slice(wire_name);
        req_bytes.extend_from_slice(b": ");
        req_bytes.extend_from_slice(hv.as_bytes());
        req_bytes.extend_from_slice(b"\r\n");
    }
    if !has_ws_extensions {
        req_bytes.extend_from_slice(b"sec-websocket-extensions: ");
        req_bytes.extend_from_slice(PERMESSAGE_DEFLATE_OFFER.as_bytes());
        req_bytes.extend_from_slice(b"\r\n");
    }
    let joined_existing_cookie = if existing_cookies.is_empty() {
        None
    } else {
        Some(existing_cookies.join("; "))
    };
    if !spec.ephemeral {
        if let Some(cookie_hv) = cookies.merged_cookie_header_for_url(
            &scope,
            &target_url,
            joined_existing_cookie.as_deref(),
        ) {
            req_bytes.extend_from_slice(b"cookie: ");
            req_bytes.extend_from_slice(cookie_hv.as_bytes());
            req_bytes.extend_from_slice(b"\r\n");
        }
    } else if let Some(ref ex) = joined_existing_cookie {
        if let Ok(cookie_hv) = HeaderValue::from_str(ex) {
            req_bytes.extend_from_slice(b"cookie: ");
            req_bytes.extend_from_slice(cookie_hv.as_bytes());
            req_bytes.extend_from_slice(b"\r\n");
        }
    }
    req_bytes.extend_from_slice(b"\r\n");

    transport
        .write_all(&req_bytes)
        .await
        .map_err(|e| format!("write WebSocket handshake request: {e}"))?;
    transport
        .flush()
        .await
        .map_err(|e| format!("flush WebSocket handshake request: {e}"))?;

    let mut raw_buf = BytesMut::with_capacity(4096);
    let hdr_end = loop {
        if let Some(pos) = raw_buf.windows(4).position(|w| w == b"\r\n\r\n") {
            break pos + 4;
        }
        if raw_buf.len() >= MAX_WS_HANDSHAKE_HEADER_BYTES {
            return Err("WebSocket handshake response headers exceeded 64 KiB".to_string());
        }
        let n = transport
            .read_buf(&mut raw_buf)
            .await
            .map_err(|e| format!("read WebSocket handshake response: {e}"))?;
        if n == 0 {
            return Err(
                "upstream closed connection before completing WebSocket handshake".to_string(),
            );
        }
    };

    let head_bytes = raw_buf.split_to(hdr_end);
    let leftover = raw_buf;

    let (status, resp_headers) = parse_http_response_head(&head_bytes)?;
    if !spec.ephemeral {
        cookies.record_header_map(&scope, &target_url, &resp_headers);
    }

    let meta = HttpResponseMeta {
        status,
        version: "HTTP/1.1".to_string(),
        headers: response_headers_vec(&resp_headers),
    };

    if status == 101 {
        let expected_accept = derive_ws_accept_key(&sec_key);
        let got_accept = resp_headers
            .get(header::SEC_WEBSOCKET_ACCEPT)
            .and_then(|v| v.to_str().ok())
            .map(str::trim)
            .unwrap_or_default();
        if !got_accept.eq_ignore_ascii_case(&expected_accept) {
            return Err(format!(
                "invalid Sec-WebSocket-Accept from upstream: got {got_accept:?}"
            ));
        }
        let deflate_cfg = parse_permessage_deflate(&resp_headers);
        let (reader, writer) =
            split_ws_with_deflate(transport, &leftover, WsRole::Client, deflate_cfg);
        return Ok(WsConnectOutcome::Connected {
            reader,
            writer,
            handshake_meta: meta,
        });
    }

    let body = read_http_rejection_body(&mut transport, &resp_headers, leftover).await?;
    Ok(WsConnectOutcome::HttpRejected { meta, body })
}

fn parse_http_response_head(head_bytes: &[u8]) -> Result<(u16, HeaderMap), String> {
    let mut storage = [httparse::EMPTY_HEADER; 128];
    let mut resp = httparse::Response::new(&mut storage);
    match resp.parse(head_bytes) {
        Ok(httparse::Status::Complete(_)) => {}
        Ok(httparse::Status::Partial) => {
            return Err("incomplete HTTP response headers".to_string());
        }
        Err(e) => return Err(format!("parse HTTP response headers: {e}")),
    }
    let status = resp
        .code
        .ok_or_else(|| "HTTP response missing status code".to_string())?;
    let mut map = HeaderMap::new();
    for h in resp.headers.iter() {
        if let (Ok(hn), Ok(hv)) = (
            HeaderName::from_bytes(h.name.as_bytes()),
            HeaderValue::from_bytes(h.value),
        ) {
            map.append(hn, hv);
        }
    }
    Ok((status, map))
}

async fn read_http_rejection_body(
    transport: &mut BoxedStream,
    headers: &HeaderMap,
    mut buf: BytesMut,
) -> Result<Bytes, String> {
    if let Some(cl) = headers
        .get(header::CONTENT_LENGTH)
        .and_then(|v| v.to_str().ok())
        .and_then(|s| s.trim().parse::<usize>().ok())
    {
        let target = cl.min(MAX_WS_REJECT_BODY_BYTES);
        while buf.len() < target {
            let n = transport
                .read_buf(&mut buf)
                .await
                .map_err(|e| format!("read HTTP rejection body: {e}"))?;
            if n == 0 {
                break;
            }
        }
        buf.truncate(target);
        return Ok(buf.freeze());
    }

    let is_chunked = headers
        .get(header::TRANSFER_ENCODING)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.to_ascii_lowercase().contains("chunked"))
        .unwrap_or(false);

    if is_chunked {
        return read_chunked_body(transport, buf).await;
    }

    let is_close = headers
        .get(header::CONNECTION)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.to_ascii_lowercase().contains("close"))
        .unwrap_or(false);
    if is_close {
        while buf.len() < MAX_WS_REJECT_BODY_BYTES {
            let n = transport
                .read_buf(&mut buf)
                .await
                .map_err(|e| format!("read HTTP rejection body: {e}"))?;
            if n == 0 {
                break;
            }
        }
    }
    Ok(buf.freeze())
}

async fn read_chunked_body(
    transport: &mut BoxedStream,
    mut raw: BytesMut,
) -> Result<Bytes, String> {
    let mut out = Vec::new();
    loop {
        let line_end = loop {
            if let Some(pos) = raw.windows(2).position(|w| w == b"\r\n") {
                break pos;
            }
            let n = transport
                .read_buf(&mut raw)
                .await
                .map_err(|e| format!("read chunk header: {e}"))?;
            if n == 0 {
                return Ok(Bytes::from(out));
            }
        };
        let line = raw.split_to(line_end + 2);
        let size_hex = std::str::from_utf8(&line[..line_end])
            .unwrap_or_default()
            .split(';')
            .next()
            .unwrap_or_default()
            .trim();
        let chunk_len = usize::from_str_radix(size_hex, 16)
            .map_err(|e| format!("invalid chunk length {size_hex:?}: {e}"))?;
        if chunk_len == 0 {
            return Ok(Bytes::from(out));
        }
        while raw.len() < chunk_len + 2 {
            let n = transport
                .read_buf(&mut raw)
                .await
                .map_err(|e| format!("read chunk data: {e}"))?;
            if n == 0 {
                break;
            }
        }
        let take = chunk_len.min(raw.len());
        if out.len() + take <= MAX_WS_REJECT_BODY_BYTES {
            out.extend_from_slice(&raw[..take]);
        }
        let consume = (chunk_len + 2).min(raw.len());
        let _ = raw.split_to(consume);
    }
}

async fn dial_direct(addrs: &[std::net::SocketAddr]) -> Result<BoxedStream, String> {
    let mut last_err = None;
    for addr in addrs {
        match TcpStream::connect(addr).await {
            Ok(stream) => {
                return Ok(BoxedStream(Box::new(stream)));
            }
            Err(e) => last_err = Some(e),
        }
    }
    Err(format!(
        "connect failed: {}",
        last_err
            .map(|e| e.to_string())
            .unwrap_or_else(|| "no addresses".to_string())
    ))
}

async fn dial_via_proxy(
    proxy_url: &Url,
    target_host: &str,
    target_port: u16,
    allow_private_proxy: bool,
) -> Result<BoxedStream, String> {
    let proxy_addrs = check_and_resolve_url(proxy_url, allow_private_proxy, false, true).await?;
    let tcp = dial_direct(&proxy_addrs).await?;

    match proxy_url.scheme() {
        "http" => http_connect_tunnel(tcp, proxy_url, target_host, target_port).await,
        "https" => {
            let proxy_host = proxy_url
                .host_str()
                .ok_or_else(|| "proxy URL missing host".to_string())?
                .trim_start_matches('[')
                .trim_end_matches(']')
                .to_string();
            let tls_cfg = build_rustls_client_config()?;
            let sni = ServerName::try_from(proxy_host.clone())
                .map_err(|e| format!("invalid proxy TLS host {proxy_host:?}: {e}"))?;
            let tls_proxy = TlsConnector::from(tls_cfg)
                .connect(sni, tcp)
                .await
                .map_err(|e| format!("proxy TLS handshake failed: {e}"))?;
            http_connect_tunnel(
                BoxedStream(Box::new(tls_proxy)),
                proxy_url,
                target_host,
                target_port,
            )
            .await
        }
        "socks5" | "socks5h" => {
            socks5_connect_tunnel(tcp, proxy_url, target_host, target_port).await
        }
        other => Err(format!("unsupported proxy scheme {other}")),
    }
}

async fn http_connect_tunnel(
    mut stream: BoxedStream,
    proxy_url: &Url,
    target_host: &str,
    target_port: u16,
) -> Result<BoxedStream, String> {
    let authority = if target_host.contains(':') {
        format!("[{target_host}]:{target_port}")
    } else {
        format!("{target_host}:{target_port}")
    };
    let mut req = format!("CONNECT {authority} HTTP/1.1\r\nHost: {authority}\r\n");
    if !proxy_url.username().is_empty() || proxy_url.password().is_some() {
        let creds = format!(
            "{}:{}",
            url_percent_decode(proxy_url.username()),
            url_percent_decode(proxy_url.password().unwrap_or_default())
        );
        req.push_str(&format!(
            "Proxy-Authorization: Basic {}\r\n",
            BASE64_STD.encode(creds.as_bytes())
        ));
    }
    req.push_str("\r\n");
    stream
        .write_all(req.as_bytes())
        .await
        .map_err(|e| format!("write HTTP CONNECT to proxy: {e}"))?;
    stream
        .flush()
        .await
        .map_err(|e| format!("flush HTTP CONNECT to proxy: {e}"))?;

    let mut buf = Vec::with_capacity(512);
    let mut byte = [0u8; 1];
    while buf.len() < 16 * 1024 {
        let n = stream
            .read(&mut byte)
            .await
            .map_err(|e| format!("read HTTP CONNECT response from proxy: {e}"))?;
        if n == 0 {
            return Err("proxy closed connection during HTTP CONNECT".to_string());
        }
        buf.push(byte[0]);
        if buf.ends_with(b"\r\n\r\n") {
            let head = String::from_utf8_lossy(&buf);
            let status_line = head.lines().next().unwrap_or_default();
            let status = status_line
                .split_whitespace()
                .nth(1)
                .and_then(|s| s.parse::<u16>().ok())
                .unwrap_or(0);
            if (200..300).contains(&status) {
                return Ok(stream);
            }
            return Err(format!("proxy CONNECT rejected with status {status_line}"));
        }
    }
    Err("proxy CONNECT response header exceeded 16 KiB".to_string())
}

async fn socks5_connect_tunnel(
    mut stream: BoxedStream,
    proxy_url: &Url,
    target_host: &str,
    target_port: u16,
) -> Result<BoxedStream, String> {
    let user = url_percent_decode(proxy_url.username());
    let pass = url_percent_decode(proxy_url.password().unwrap_or_default());
    let has_auth = !user.is_empty() || !pass.is_empty();

    let greeting: &[u8] = if has_auth {
        &[0x05, 0x02, 0x00, 0x02]
    } else {
        &[0x05, 0x01, 0x00]
    };
    stream
        .write_all(greeting)
        .await
        .map_err(|e| format!("write SOCKS5 greeting: {e}"))?;
    let mut choice = [0u8; 2];
    stream
        .read_exact(&mut choice)
        .await
        .map_err(|e| format!("read SOCKS5 method choice: {e}"))?;
    if choice[0] != 0x05 {
        return Err(format!("invalid SOCKS5 version {}", choice[0]));
    }
    match choice[1] {
        0x00 => {}
        0x02 if has_auth => {
            if user.len() > 255 || pass.len() > 255 {
                return Err("SOCKS5 credentials exceed 255 bytes".to_string());
            }
            let mut auth = Vec::with_capacity(3 + user.len() + pass.len());
            auth.push(0x01);
            auth.push(user.len() as u8);
            auth.extend_from_slice(user.as_bytes());
            auth.push(pass.len() as u8);
            auth.extend_from_slice(pass.as_bytes());
            stream
                .write_all(&auth)
                .await
                .map_err(|e| format!("write SOCKS5 auth: {e}"))?;
            let mut auth_resp = [0u8; 2];
            stream
                .read_exact(&mut auth_resp)
                .await
                .map_err(|e| format!("read SOCKS5 auth response: {e}"))?;
            if auth_resp[1] != 0x00 {
                return Err("SOCKS5 proxy authentication failed".to_string());
            }
        }
        0xff => return Err("SOCKS5 proxy rejected authentication methods".to_string()),
        m => return Err(format!("SOCKS5 proxy selected unsupported method {m:#x}")),
    }

    let mut req = Vec::with_capacity(7 + target_host.len());
    req.extend_from_slice(&[0x05, 0x01, 0x00]);
    if let Ok(ip) = target_host.parse::<std::net::IpAddr>() {
        match ip {
            std::net::IpAddr::V4(v4) => {
                req.push(0x01);
                req.extend_from_slice(&v4.octets());
            }
            std::net::IpAddr::V6(v6) => {
                req.push(0x04);
                req.extend_from_slice(&v6.octets());
            }
        }
    } else {
        if target_host.len() > 255 {
            return Err("SOCKS5 target host exceeds 255 bytes".to_string());
        }
        req.push(0x03);
        req.push(target_host.len() as u8);
        req.extend_from_slice(target_host.as_bytes());
    }
    req.extend_from_slice(&target_port.to_be_bytes());
    stream
        .write_all(&req)
        .await
        .map_err(|e| format!("write SOCKS5 CONNECT: {e}"))?;

    let mut head = [0u8; 4];
    stream
        .read_exact(&mut head)
        .await
        .map_err(|e| format!("read SOCKS5 CONNECT reply: {e}"))?;
    if head[0] != 0x05 || head[1] != 0x00 {
        return Err(format!("SOCKS5 CONNECT failed with code {:#x}", head[1]));
    }
    let skip = match head[3] {
        0x01 => 4 + 2,
        0x04 => 16 + 2,
        0x03 => {
            let mut len = [0u8; 1];
            stream
                .read_exact(&mut len)
                .await
                .map_err(|e| format!("read SOCKS5 domain length: {e}"))?;
            (len[0] as usize) + 2
        }
        atyp => return Err(format!("unknown SOCKS5 address type {atyp:#x}")),
    };
    let mut rest = vec![0u8; skip];
    stream
        .read_exact(&mut rest)
        .await
        .map_err(|e| format!("read SOCKS5 bound address: {e}"))?;
    Ok(stream)
}

fn url_percent_decode(input: &str) -> String {
    let bytes = input.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%' && i + 2 < bytes.len() {
            if let (Some(hi), Some(lo)) = (hex_val(bytes[i + 1]), hex_val(bytes[i + 2])) {
                out.push((hi << 4) | lo);
                i += 3;
                continue;
            }
        }
        out.push(bytes[i]);
        i += 1;
    }
    String::from_utf8_lossy(&out).into_owned()
}

fn hex_val(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}
