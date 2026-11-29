use base64::engine::general_purpose::STANDARD as BASE64_STD;
use base64::Engine;
use bytes::{Bytes, BytesMut};
use flate2::{Compress, Compression, Decompress, FlushCompress, FlushDecompress, Status};
use http::{header, HeaderMap};
use ring::digest::{digest, SHA1_FOR_LEGACY_USE_ONLY};
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, ReadHalf, WriteHalf};

/// Outbound WebSocket message fragment size matching
/// `codex-rs/codex-api/src/endpoint/responses_websocket.rs` (`1 MiB`).
pub const WS_FRAGMENT_SIZE: usize = 1024 * 1024;

/// RFC 7692 handshake offer matching `tungstenite` (`features = ["deflate"]`).
pub const PERMESSAGE_DEFLATE_OFFER: &str = "permessage-deflate; client_max_window_bits";

/// Maximum inbound WebSocket frame/message size (64 MiB, matching `tungstenite` default).
pub const MAX_WS_MESSAGE_BYTES: usize = 64 * 1024 * 1024;

const WS_GUID: &[u8] = b"258EAFA5-E914-47DA-95CA-C5AB0DC85B11";
const DEFLATE_SYNC_TRAILER: [u8; 4] = [0x00, 0x00, 0xff, 0xff];

const OP_CONTINUATION: u8 = 0x0;
const OP_TEXT: u8 = 0x1;
const OP_BINARY: u8 = 0x2;
const OP_CLOSE: u8 = 0x8;
const OP_PING: u8 = 0x9;
const OP_PONG: u8 = 0xA;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum WsRole {
    Client,
    Server,
}

/// Negotiated RFC 7692 `permessage-deflate` parameters.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct WsDeflateConfig {
    pub client_no_context_takeover: bool,
    pub server_no_context_takeover: bool,
}

impl WsDeflateConfig {
    /// Returns `(outbound_no_context_takeover, inbound_no_context_takeover)` for `role`.
    fn directional_reset(self, role: WsRole) -> (bool, bool) {
        match role {
            WsRole::Client => (
                self.client_no_context_takeover,
                self.server_no_context_takeover,
            ),
            WsRole::Server => (
                self.server_no_context_takeover,
                self.client_no_context_takeover,
            ),
        }
    }
}

/// Parses `Sec-WebSocket-Extensions` headers from a `101 Switching Protocols`
/// response (or client upgrade request) for `permessage-deflate`.
pub fn parse_permessage_deflate(headers: &HeaderMap) -> Option<WsDeflateConfig> {
    for hv in headers.get_all(header::SEC_WEBSOCKET_EXTENSIONS) {
        let Ok(raw) = hv.to_str() else {
            continue;
        };
        for ext in raw.split(',') {
            let mut parts = ext.split(';').map(str::trim).filter(|s| !s.is_empty());
            let Some(name) = parts.next() else {
                continue;
            };
            if !name.eq_ignore_ascii_case("permessage-deflate") {
                continue;
            }
            let mut cfg = WsDeflateConfig::default();
            let mut valid = true;
            for param in parts {
                let mut kv = param.splitn(2, '=').map(str::trim);
                let param_name = kv.next().unwrap_or_default();
                let param_val = kv.next().map(|v| v.trim_matches('"'));
                if param_name.eq_ignore_ascii_case("client_no_context_takeover") {
                    cfg.client_no_context_takeover = true;
                } else if param_name.eq_ignore_ascii_case("server_no_context_takeover") {
                    cfg.server_no_context_takeover = true;
                } else if param_name.eq_ignore_ascii_case("client_max_window_bits") {
                    if let Some(v) = param_val {
                        match v.parse::<u8>() {
                            Ok(15) => {}
                            _ => {
                                valid = false;
                                break;
                            }
                        }
                    }
                } else if param_name.eq_ignore_ascii_case("server_max_window_bits") {
                    if let Some(v) = param_val {
                        if !matches!(v.parse::<u8>(), Ok(8..=15)) {
                            valid = false;
                            break;
                        }
                    }
                }
            }
            if valid {
                return Some(cfg);
            }
        }
    }
    None
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum WsMessage {
    Text(String),
    Binary(Bytes),
    Ping(Bytes),
    Pong(Bytes),
    Close(Option<(u16, String)>),
}

pub fn generate_ws_key() -> Result<String, String> {
    let mut raw = [0u8; 16];
    getrandom::fill(&mut raw).map_err(|e| format!("generate WebSocket key: {e}"))?;
    Ok(BASE64_STD.encode(raw))
}

pub fn derive_ws_accept_key(key: &str) -> String {
    let mut input = Vec::with_capacity(key.trim().len() + WS_GUID.len());
    input.extend_from_slice(key.trim().as_bytes());
    input.extend_from_slice(WS_GUID);
    let sha1 = digest(&SHA1_FOR_LEGACY_USE_ONLY, &input);
    BASE64_STD.encode(sha1.as_ref())
}

pub fn split_ws<S>(
    stream: S,
    prefetched: &[u8],
    role: WsRole,
) -> (WsReader<ReadHalf<S>>, WsWriter<WriteHalf<S>>)
where
    S: AsyncRead + AsyncWrite,
{
    split_ws_with_deflate(stream, prefetched, role, None)
}

pub fn split_ws_with_deflate<S>(
    stream: S,
    prefetched: &[u8],
    role: WsRole,
    deflate: Option<WsDeflateConfig>,
) -> (WsReader<ReadHalf<S>>, WsWriter<WriteHalf<S>>)
where
    S: AsyncRead + AsyncWrite,
{
    let (rd, wr) = tokio::io::split(stream);
    let mut buf = BytesMut::with_capacity(prefetched.len().max(8192));
    if !prefetched.is_empty() {
        buf.extend_from_slice(prefetched);
    }
    let (inflater, deflater) = match deflate {
        Some(cfg) => {
            let (out_reset, in_reset) = cfg.directional_reset(role);
            (
                Some(WsInflater {
                    dec: Decompress::new(false),
                    no_context_takeover: in_reset,
                }),
                Some(WsDeflater {
                    enc: Compress::new(Compression::fast(), false),
                    no_context_takeover: out_reset,
                }),
            )
        }
        None => (None, None),
    };
    (
        WsReader {
            reader: rd,
            role,
            buf,
            frag_opcode: None,
            frag_compressed: false,
            frag_buf: Vec::new(),
            inflater,
        },
        WsWriter {
            writer: wr,
            role,
            deflater,
        },
    )
}

struct WsInflater {
    dec: Decompress,
    no_context_takeover: bool,
}

impl WsInflater {
    fn inflate(&mut self, compressed: &[u8]) -> Result<Vec<u8>, String> {
        let mut input = Vec::with_capacity(compressed.len() + DEFLATE_SYNC_TRAILER.len());
        input.extend_from_slice(compressed);
        input.extend_from_slice(&DEFLATE_SYNC_TRAILER);

        let mut out = Vec::with_capacity(compressed.len().saturating_mul(2).max(256));
        let mut chunk = [0u8; 16 * 1024];
        let mut in_pos = 0usize;

        loop {
            let before_in = self.dec.total_in();
            let before_out = self.dec.total_out();
            let status = self
                .dec
                .decompress(&input[in_pos..], &mut chunk, FlushDecompress::Sync)
                .map_err(|e| format!("WebSocket permessage-deflate inflate error: {e}"))?;
            let consumed = (self.dec.total_in() - before_in) as usize;
            let produced = (self.dec.total_out() - before_out) as usize;
            in_pos += consumed;

            if produced > 0 {
                if out.len().saturating_add(produced) > MAX_WS_MESSAGE_BYTES {
                    return Err("decompressed WebSocket message exceeds 64 MiB".to_string());
                }
                out.extend_from_slice(&chunk[..produced]);
            }

            if matches!(status, Status::StreamEnd) {
                self.dec.reset(false);
                break;
            }
            if in_pos >= input.len() && produced < chunk.len() {
                break;
            }
            if consumed == 0 && produced == 0 {
                break;
            }
        }

        if self.no_context_takeover {
            self.dec.reset(false);
        }
        Ok(out)
    }
}

struct WsDeflater {
    enc: Compress,
    no_context_takeover: bool,
}

impl WsDeflater {
    fn deflate(&mut self, plain: &[u8]) -> Result<Vec<u8>, String> {
        let mut out = Vec::with_capacity(plain.len() / 2 + 64);
        let mut chunk = [0u8; 16 * 1024];
        let mut in_pos = 0usize;

        loop {
            let before_in = self.enc.total_in();
            let before_out = self.enc.total_out();
            let flush = if in_pos < plain.len() {
                FlushCompress::None
            } else {
                FlushCompress::Sync
            };
            self.enc
                .compress(&plain[in_pos..], &mut chunk, flush)
                .map_err(|e| format!("WebSocket permessage-deflate compress error: {e}"))?;
            let consumed = (self.enc.total_in() - before_in) as usize;
            let produced = (self.enc.total_out() - before_out) as usize;
            in_pos += consumed;
            if produced > 0 {
                out.extend_from_slice(&chunk[..produced]);
            }
            if in_pos >= plain.len() && flush == FlushCompress::Sync && produced < chunk.len() {
                break;
            }
        }

        if out.ends_with(&DEFLATE_SYNC_TRAILER) {
            out.truncate(out.len() - DEFLATE_SYNC_TRAILER.len());
        } else if out.is_empty() {
            out.push(0x00);
        }

        if self.no_context_takeover {
            self.enc.reset();
        }
        Ok(out)
    }
}

pub struct WsReader<R> {
    reader: R,
    role: WsRole,
    buf: BytesMut,
    frag_opcode: Option<u8>,
    frag_compressed: bool,
    frag_buf: Vec<u8>,
    inflater: Option<WsInflater>,
}

impl<R: AsyncRead + Unpin> WsReader<R> {
    async fn read_exact_bytes(&mut self, n: usize) -> Result<Option<BytesMut>, String> {
        while self.buf.len() < n {
            let read = self
                .reader
                .read_buf(&mut self.buf)
                .await
                .map_err(|e| format!("WebSocket read error: {e}"))?;
            if read == 0 {
                if self.buf.is_empty() {
                    return Ok(None);
                }
                return Err("unexpected EOF mid WebSocket frame".to_string());
            }
        }
        Ok(Some(self.buf.split_to(n)))
    }

    pub async fn read_raw_frame(&mut self) -> Result<Option<(bool, bool, u8, Bytes)>, String> {
        let Some(hdr) = self.read_exact_bytes(2).await? else {
            return Ok(None);
        };
        let b0 = hdr[0];
        let b1 = hdr[1];
        if (b0 & 0x30) != 0 {
            return Err("unexpected non-zero RSV2/RSV3 bits on WebSocket frame".to_string());
        }
        let fin = (b0 & 0x80) != 0;
        let rsv1 = (b0 & 0x40) != 0;
        let opcode = b0 & 0x0F;
        let masked = (b1 & 0x80) != 0;
        let len7 = (b1 & 0x7F) as usize;

        if self.role == WsRole::Client && masked {
            return Err("received masked WebSocket frame from server".to_string());
        }

        if opcode >= 0x8 {
            if !fin {
                return Err("fragmented WebSocket control frame".to_string());
            }
            if rsv1 {
                return Err("compressed WebSocket control frame".to_string());
            }
            if len7 > 125 {
                return Err("WebSocket control frame exceeds 125 bytes".to_string());
            }
            if opcode == OP_CLOSE && len7 == 1 {
                return Err("invalid 1-byte WebSocket close payload".to_string());
            }
        }

        let payload_len: usize = match len7 {
            126 => {
                let ext = self
                    .read_exact_bytes(2)
                    .await?
                    .ok_or_else(|| "EOF reading 16-bit WebSocket length".to_string())?;
                u16::from_be_bytes([ext[0], ext[1]]) as usize
            }
            127 => {
                let ext = self
                    .read_exact_bytes(8)
                    .await?
                    .ok_or_else(|| "EOF reading 64-bit WebSocket length".to_string())?;
                let len64 = u64::from_be_bytes(ext[..8].try_into().unwrap());
                usize::try_from(len64).map_err(|_| "WebSocket frame exceeds usize".to_string())?
            }
            n => n,
        };
        if payload_len > MAX_WS_MESSAGE_BYTES {
            return Err("WebSocket frame exceeds 64 MiB".to_string());
        }

        let mask_key = if masked {
            let m = self
                .read_exact_bytes(4)
                .await?
                .ok_or_else(|| "EOF reading WebSocket mask".to_string())?;
            Some([m[0], m[1], m[2], m[3]])
        } else {
            None
        };

        let mut payload = if payload_len == 0 {
            BytesMut::new()
        } else {
            self.read_exact_bytes(payload_len)
                .await?
                .ok_or_else(|| "EOF reading WebSocket payload".to_string())?
        };

        if let Some(mask) = mask_key {
            for (i, byte) in payload.iter_mut().enumerate() {
                *byte ^= mask[i & 3];
            }
        }

        Ok(Some((fin, rsv1, opcode, payload.freeze())))
    }

    fn decode_data_message(
        &mut self,
        opcode: u8,
        compressed: bool,
        raw_bytes: Vec<u8>,
    ) -> Result<WsMessage, String> {
        let plain = if compressed {
            let Some(ref mut inf) = self.inflater else {
                return Err(
                    "received RSV1 compressed WebSocket frame without negotiated permessage-deflate"
                        .to_string(),
                );
            };
            inf.inflate(&raw_bytes)?
        } else {
            raw_bytes
        };
        if opcode == OP_TEXT {
            let s = String::from_utf8(plain)
                .map_err(|e| format!("invalid UTF-8 in WebSocket text message: {e}"))?;
            Ok(WsMessage::Text(s))
        } else {
            Ok(WsMessage::Binary(Bytes::from(plain)))
        }
    }

    pub async fn read_message(&mut self) -> Result<Option<WsMessage>, String> {
        loop {
            let Some((fin, rsv1, opcode, payload)) = self.read_raw_frame().await? else {
                return Ok(None);
            };
            match opcode {
                OP_PING => return Ok(Some(WsMessage::Ping(payload))),
                OP_PONG => return Ok(Some(WsMessage::Pong(payload))),
                OP_CLOSE => {
                    if payload.len() >= 2 {
                        let code = u16::from_be_bytes([payload[0], payload[1]]);
                        let reason = String::from_utf8_lossy(&payload[2..]).into_owned();
                        return Ok(Some(WsMessage::Close(Some((code, reason)))));
                    }
                    return Ok(Some(WsMessage::Close(None)));
                }
                OP_TEXT | OP_BINARY => {
                    if self.frag_opcode.is_some() {
                        return Err(
                            "received new WebSocket data frame before continuation finished"
                                .to_string(),
                        );
                    }
                    if fin {
                        return self
                            .decode_data_message(opcode, rsv1, payload.to_vec())
                            .map(Some);
                    }
                    self.frag_opcode = Some(opcode);
                    self.frag_compressed = rsv1;
                    self.frag_buf.clear();
                    self.frag_buf.extend_from_slice(&payload);
                }
                OP_CONTINUATION => {
                    if rsv1 {
                        return Err(
                            "unexpected RSV1 bit on WebSocket continuation frame".to_string()
                        );
                    }
                    let Some(orig_opcode) = self.frag_opcode else {
                        return Err("unexpected WebSocket continuation frame".to_string());
                    };
                    if self.frag_buf.len().saturating_add(payload.len()) > MAX_WS_MESSAGE_BYTES {
                        return Err("fragmented WebSocket message exceeds 64 MiB".to_string());
                    }
                    self.frag_buf.extend_from_slice(&payload);
                    if fin {
                        self.frag_opcode = None;
                        let compressed = self.frag_compressed;
                        self.frag_compressed = false;
                        let full = std::mem::take(&mut self.frag_buf);
                        return self
                            .decode_data_message(orig_opcode, compressed, full)
                            .map(Some);
                    }
                }
                other => return Err(format!("unsupported WebSocket opcode {other:#x}")),
            }
        }
    }
}

pub struct WsWriter<W> {
    writer: W,
    role: WsRole,
    deflater: Option<WsDeflater>,
}

impl<W: AsyncWrite + Unpin> WsWriter<W> {
    pub async fn write_raw_frame(
        &mut self,
        fin: bool,
        rsv1: bool,
        opcode: u8,
        payload: &[u8],
    ) -> Result<(), String> {
        let mut header = [0u8; 14];
        header[0] = (if fin { 0x80 } else { 0 }) | (if rsv1 { 0x40 } else { 0 }) | (opcode & 0x0F);
        let mask_bit = if self.role == WsRole::Client { 0x80 } else { 0 };

        let mut hdr_len = 2usize;
        if payload.len() < 126 {
            header[1] = mask_bit | (payload.len() as u8);
        } else if payload.len() <= u16::MAX as usize {
            header[1] = mask_bit | 126;
            let ext = (payload.len() as u16).to_be_bytes();
            header[2..4].copy_from_slice(&ext);
            hdr_len = 4;
        } else {
            header[1] = mask_bit | 127;
            let ext = (payload.len() as u64).to_be_bytes();
            header[2..10].copy_from_slice(&ext);
            hdr_len = 10;
        }

        if self.role == WsRole::Client {
            let mut mask = [0u8; 4];
            getrandom::fill(&mut mask).map_err(|e| format!("generate WebSocket mask: {e}"))?;
            header[hdr_len..hdr_len + 4].copy_from_slice(&mask);
            hdr_len += 4;

            self.writer
                .write_all(&header[..hdr_len])
                .await
                .map_err(|e| format!("write WebSocket header: {e}"))?;

            let mut masked_chunk = vec![0u8; payload.len().min(64 * 1024)];
            let mut offset = 0usize;
            while offset < payload.len() {
                let n = (payload.len() - offset).min(masked_chunk.len());
                for i in 0..n {
                    masked_chunk[i] = payload[offset + i] ^ mask[(offset + i) & 3];
                }
                self.writer
                    .write_all(&masked_chunk[..n])
                    .await
                    .map_err(|e| format!("write masked WebSocket payload: {e}"))?;
                offset += n;
            }
        } else {
            self.writer
                .write_all(&header[..hdr_len])
                .await
                .map_err(|e| format!("write WebSocket header: {e}"))?;
            if !payload.is_empty() {
                self.writer
                    .write_all(payload)
                    .await
                    .map_err(|e| format!("write WebSocket payload: {e}"))?;
            }
        }

        self.writer
            .flush()
            .await
            .map_err(|e| format!("flush WebSocket frame: {e}"))
    }

    async fn send_compressed_data(&mut self, opcode: u8, plain: &[u8]) -> Result<(), String> {
        let compressed = self
            .deflater
            .as_mut()
            .expect("deflater present")
            .deflate(plain)?;
        if self.role == WsRole::Client && compressed.len() > WS_FRAGMENT_SIZE {
            let total = compressed.len().div_ceil(WS_FRAGMENT_SIZE);
            for (idx, chunk) in compressed.chunks(WS_FRAGMENT_SIZE).enumerate() {
                let op = if idx == 0 { opcode } else { OP_CONTINUATION };
                let rsv1 = idx == 0;
                let fin = idx + 1 == total;
                self.write_raw_frame(fin, rsv1, op, chunk).await?;
            }
            return Ok(());
        }
        self.write_raw_frame(true, true, opcode, &compressed).await
    }

    pub async fn send_message(&mut self, msg: &WsMessage) -> Result<(), String> {
        match msg {
            WsMessage::Text(text) if self.deflater.is_some() => {
                self.send_compressed_data(OP_TEXT, text.as_bytes()).await
            }
            WsMessage::Binary(bin) if self.deflater.is_some() => {
                self.send_compressed_data(OP_BINARY, bin).await
            }
            WsMessage::Text(text)
                if self.role == WsRole::Client && text.len() > WS_FRAGMENT_SIZE =>
            {
                let parts = split_utf8_chunks(text, WS_FRAGMENT_SIZE);
                let total = parts.len();
                for (idx, part) in parts.into_iter().enumerate() {
                    let opcode = if idx == 0 { OP_TEXT } else { OP_CONTINUATION };
                    let fin = idx + 1 == total;
                    self.write_raw_frame(fin, false, opcode, part.as_bytes())
                        .await?;
                }
                Ok(())
            }
            WsMessage::Text(text) => {
                self.write_raw_frame(true, false, OP_TEXT, text.as_bytes())
                    .await
            }
            WsMessage::Binary(bin) => self.write_raw_frame(true, false, OP_BINARY, bin).await,
            WsMessage::Ping(p) => {
                self.write_raw_frame(true, false, OP_PING, &p[..p.len().min(125)])
                    .await
            }
            WsMessage::Pong(p) => {
                self.write_raw_frame(true, false, OP_PONG, &p[..p.len().min(125)])
                    .await
            }
            WsMessage::Close(Some((code, reason))) => {
                let reason_bytes = reason.as_bytes();
                let cap = reason_bytes.len().min(123);
                let mut payload = Vec::with_capacity(2 + cap);
                payload.extend_from_slice(&code.to_be_bytes());
                payload.extend_from_slice(&reason_bytes[..cap]);
                self.write_raw_frame(true, false, OP_CLOSE, &payload).await
            }
            WsMessage::Close(None) => self.write_raw_frame(true, false, OP_CLOSE, &[]).await,
        }
    }

    pub async fn shutdown(&mut self) {
        let _ = self.writer.shutdown().await;
    }
}

pub fn split_utf8_chunks(s: &str, max_bytes: usize) -> Vec<&str> {
    let max_bytes = max_bytes.max(4);
    let mut chunks = Vec::new();
    let mut start = 0;
    while start < s.len() {
        let mut end = (start + max_bytes).min(s.len());
        while end > start && !s.is_char_boundary(end) {
            end -= 1;
        }
        chunks.push(&s[start..end]);
        start = end;
    }
    chunks
}

#[cfg(test)]
mod tests {
    use http::HeaderValue;

    use super::*;

    #[test]
    fn rfc6455_accept_key_matches_spec_vector() {
        assert_eq!(
            derive_ws_accept_key("dGhlIHNhbXBsZSBub25jZQ=="),
            "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
        );
    }

    #[test]
    fn parses_permessage_deflate_extension_parameters() {
        let mut h = HeaderMap::new();
        h.insert(
            header::SEC_WEBSOCKET_EXTENSIONS,
            HeaderValue::from_static(
                "permessage-deflate; server_no_context_takeover; client_max_window_bits=15",
            ),
        );
        assert_eq!(
            parse_permessage_deflate(&h),
            Some(WsDeflateConfig {
                client_no_context_takeover: false,
                server_no_context_takeover: true,
            })
        );
    }

    #[tokio::test]
    async fn client_splits_over_1mib_utf8_and_server_reassembles() {
        let unit = "你好世界codex"; // multi-byte UTF-8
        let big = unit.repeat((WS_FRAGMENT_SIZE * 2 + 50_000) / unit.len());
        assert!(big.len() > WS_FRAGMENT_SIZE * 2);

        let (client_sock, server_sock) = tokio::io::duplex(256 * 1024);
        let (_, mut client_wr) = split_ws(client_sock, &[], WsRole::Client);
        let (mut server_rd, _) = split_ws(server_sock, &[], WsRole::Server);

        let sent = big.clone();
        let writer_task = tokio::spawn(async move {
            client_wr
                .send_message(&WsMessage::Text(sent))
                .await
                .unwrap();
        });

        let f0 = server_rd.read_raw_frame().await.unwrap().unwrap();
        assert!(!f0.0);
        assert!(!f0.1);
        assert_eq!(f0.2, OP_TEXT);
        assert!(f0.3.len() <= WS_FRAGMENT_SIZE);
        assert!(std::str::from_utf8(&f0.3).is_ok());

        let f1 = server_rd.read_raw_frame().await.unwrap().unwrap();
        assert!(!f1.0);
        assert!(!f1.1);
        assert_eq!(f1.2, OP_CONTINUATION);
        assert!(std::str::from_utf8(&f1.3).is_ok());

        let f2 = server_rd.read_raw_frame().await.unwrap().unwrap();
        assert!(f2.0);
        assert!(!f2.1);
        assert_eq!(f2.2, OP_CONTINUATION);

        let mut combined = Vec::new();
        combined.extend_from_slice(&f0.3);
        combined.extend_from_slice(&f1.3);
        combined.extend_from_slice(&f2.3);
        assert_eq!(String::from_utf8(combined).unwrap(), big);

        writer_task.await.unwrap();
    }

    #[tokio::test]
    async fn permessage_deflate_roundtrips_multi_turn_context_and_no_takeover() {
        for cfg in [
            WsDeflateConfig::default(),
            WsDeflateConfig {
                client_no_context_takeover: true,
                server_no_context_takeover: true,
            },
        ] {
            let (client_sock, server_sock) = tokio::io::duplex(256 * 1024);
            let (mut client_rd, mut client_wr) =
                split_ws_with_deflate(client_sock, &[], WsRole::Client, Some(cfg));
            let (mut server_rd, mut server_wr) =
                split_ws_with_deflate(server_sock, &[], WsRole::Server, Some(cfg));

            for turn in 0..5 {
                let msg = format!(
                    r#"{{"type":"response.create","turn":{turn},"padding":"{}"}}"#,
                    "codex-deflate-repeat-".repeat(2048)
                );
                client_wr
                    .send_message(&WsMessage::Text(msg.clone()))
                    .await
                    .unwrap();
                let got = server_rd.read_message().await.unwrap().unwrap();
                assert_eq!(got, WsMessage::Text(msg.clone()));

                // Control frames remain uncompressed in between compressed turns!
                server_wr
                    .send_message(&WsMessage::Ping(Bytes::from_static(b"ping")))
                    .await
                    .unwrap();
                assert_eq!(
                    client_rd.read_message().await.unwrap().unwrap(),
                    WsMessage::Ping(Bytes::from_static(b"ping"))
                );

                server_wr
                    .send_message(&WsMessage::Text(msg.clone()))
                    .await
                    .unwrap();
                assert_eq!(
                    client_rd.read_message().await.unwrap().unwrap(),
                    WsMessage::Text(msg)
                );
            }
        }
    }
}
