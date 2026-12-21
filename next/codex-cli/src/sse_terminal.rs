//! Early terminal-event detector and bounded tail drainer for relayed
//! `/backend-api/codex/responses` SSE streams.

use bytes::Bytes;
use futures_util::StreamExt;
use http::{header, HeaderMap, Version};

use crate::json_scan::extract_event_type_fast;

const SSE_TAIL_DRAIN_TIMEOUT: std::time::Duration = std::time::Duration::from_millis(100);
pub(crate) const SSE_TAIL_DRAIN_MAX_BYTES: usize = 64;

/// Events larger than this are not scanned (the stream is then read to its end).
const MAX_SSE_EVENT: usize = 32 << 20;

pub(crate) fn spawn_sse_tail_drain<S, E>(mut upstream: S, mut remaining: usize)
where
    S: futures_util::Stream<Item = Result<Bytes, E>> + Unpin + Send + 'static,
{
    tokio::spawn(async move {
        let _ = tokio::time::timeout(SSE_TAIL_DRAIN_TIMEOUT, async {
            while let Some(Ok(chunk)) = upstream.next().await {
                if chunk.is_empty() || chunk.len() > remaining {
                    break;
                }
                remaining -= chunk.len();
            }
        })
        .await;
    });
}

/// Finds the end of a Responses SSE stream's terminal event
/// (`response.completed`, `response.done`, `response.incomplete`, or
/// `response.failed`): the events `codex-rs` stops reading at.
/// Each byte is scanned once: `scanned` is how far `pending` has been
/// searched for an event's end.
#[derive(Default)]
pub(crate) struct SseTerminal {
    pending: Vec<u8>,
    scanned: usize,
    off: bool,
}

impl SseTerminal {
    /// Returns an active terminal scanner for a relayed identity-encoded
    /// Codex Responses stream when the HTTP framing is streaming (HTTP/1.1
    /// `Transfer-Encoding: chunked` or HTTP/2+ without fixed `Content-Length`).
    ///
    /// Compressed bodies (`zstd`, `gzip`, `br`) and fixed `Content-Length`
    /// bodies are passed through whole without early cutoff.
    pub(crate) fn for_response(relay: bool, version: Version, headers: &HeaderMap) -> Option<Self> {
        if !relay {
            return None;
        }
        let encoded = headers
            .get(header::CONTENT_ENCODING)
            .and_then(|v| v.to_str().ok())
            .is_some_and(|v| {
                let v = v.trim();
                !v.is_empty() && !v.eq_ignore_ascii_case("identity")
            });
        if encoded || headers.contains_key(header::CONTENT_LENGTH) {
            return None;
        }
        let is_streaming_framing = match version {
            Version::HTTP_2 | Version::HTTP_3 => true,
            _ => headers
                .get(header::TRANSFER_ENCODING)
                .and_then(|v| v.to_str().ok())
                .is_some_and(|v| {
                    v.split(',')
                        .any(|tok| tok.trim().eq_ignore_ascii_case("chunked"))
                }),
        };
        is_streaming_framing.then(Self::default)
    }

    /// Feeds one chunk; returns how many of its bytes run through the end of
    /// the terminal event, once that event is complete.
    pub(crate) fn feed(&mut self, chunk: &[u8]) -> Option<usize> {
        if self.off {
            return None;
        }
        let base = self.pending.len();
        self.pending.extend_from_slice(chunk);
        let mut start = 0;
        loop {
            // A separator (`\r\n\r\n`, `\r\n\n`, `\n\r\n`, `\n\n`) may straddle
            // the last chunk boundary: back up by max separator length minus 1 (3).
            let from = start.max(self.scanned.saturating_sub(3));
            let Some((pos, sep)) = find_event_end(&self.pending[from..]) else {
                self.scanned = self.pending.len();
                break;
            };
            let pos = from + pos;
            let end = pos + sep;
            if is_terminal_event(&self.pending[start..pos]) {
                self.pending = Vec::new();
                self.off = true;
                return Some(end - base);
            }
            start = end;
            self.scanned = end;
        }
        self.pending.drain(..start);
        self.scanned -= start;
        if self.pending.len() > MAX_SSE_EVENT {
            self.pending = Vec::new();
            self.off = true;
        }
        None
    }
}

/// Finds the earliest blank-line SSE event delimiter in `b`, supporting
/// `\n\n` (2), `\r\n\n` (3), `\n\r\n` (3), and `\r\n\r\n` (4).
///
/// Note: if `b` ends with `\r\n` or `\n\r`, we intentionally wait when more
/// bytes could form `\r\n\r\n` / `\n\r\n`? No — `\r\n` alone is only ONE
/// line break (never a blank line), and `\n\n` / `\r\n\n` / `\n\r\n` /
/// `\r\n\r\n` are complete two-linebreak sequences! Wait: what if `b` ends
/// with `\r\n\r`? `i + 3 < b.len()` is false, so it returns `None` until the
/// final `\n` arrives in the next chunk!
fn find_event_end(b: &[u8]) -> Option<(usize, usize)> {
    let mut i = 0;
    while i + 1 < b.len() {
        if b[i] == b'\n' {
            if b[i + 1] == b'\n' {
                return Some((i, 2));
            }
            if i + 2 < b.len() && b[i + 1] == b'\r' && b[i + 2] == b'\n' {
                return Some((i, 3));
            }
        } else if b[i] == b'\r' && b[i + 1] == b'\n' {
            if i + 2 < b.len() && b[i + 2] == b'\n' {
                return Some((i, 3));
            }
            if i + 3 < b.len() && b[i + 2] == b'\r' && b[i + 3] == b'\n' {
                return Some((i, 4));
            }
        }
        i += 1;
    }
    None
}

fn is_terminal_event(event: &[u8]) -> bool {
    let text = String::from_utf8_lossy(event);
    let mut data = String::new();
    for raw_line in text.split('\n') {
        let line = raw_line.strip_suffix('\r').unwrap_or(raw_line);
        if let Some(d) = line.strip_prefix("data:") {
            if !data.is_empty() {
                data.push('\n');
            }
            data.push_str(d.strip_prefix(' ').unwrap_or(d));
        }
    }
    let kind = extract_event_type_fast(&data);
    matches!(
        kind.as_deref(),
        Some("response.completed" | "response.done" | "response.incomplete" | "response.failed")
    )
}

#[cfg(test)]
mod tests {
    use http::HeaderValue;

    use super::*;

    #[test]
    fn sse_terminal_ends_after_terminal_events_including_response_done_and_mixed_crlf_lf() {
        let mut t = SseTerminal::default();
        let a = b"event: response.created\ndata: {\"type\":\"response.created\"}\n\nevent: response.completed\ndata: {\"type\":";
        assert_eq!(t.feed(a), None);
        let b = b"\"response.completed\",\"response\":{}}\n\ntrailing";
        assert_eq!(t.feed(b), Some(b.len() - "trailing".len()));
        assert_eq!(t.feed(b"more"), None);

        let mut t = SseTerminal::default();
        let c = b"data: {\"type\":\"response.failed\"}\r\n\r\n";
        assert_eq!(t.feed(c), Some(c.len()));

        // `response.done` + `\r\n\n` mixed delimiter + multi-line `data:`
        let mut t = SseTerminal::default();
        let d = b"event: response.done\r\ndata: {\"type\":\"response.done\",\r\ndata: \"response\":{\"id\":\"r1\"}}\r\n\ndata: [DONE]\r\n\r\n";
        let expected = d.len() - b"data: [DONE]\r\n\r\n".len();
        assert_eq!(t.feed(d), Some(expected));

        // `\n\r\n` mixed delimiter
        let mut t = SseTerminal::default();
        let e = b"data: {\"type\":\"response.done\"}\n\r\nafter";
        assert_eq!(t.feed(e), Some(e.len() - b"after".len()));

        let mut t = SseTerminal::default();
        assert_eq!(
            t.feed(b"data: {\"type\":\"response.output_text.delta\"}\n\n"),
            None
        );

        // A separator split across chunks (`\r\n\r\n` and `\r\n\n`).
        let mut t = SseTerminal::default();
        assert_eq!(t.feed(b"data: {\"type\":\"response.completed\"}\r\n"), None);
        assert_eq!(t.feed(b"\r"), None);
        assert_eq!(t.feed(b"\nafter"), Some(1));

        let mut t = SseTerminal::default();
        assert_eq!(t.feed(b"data: {\"type\":\"response.done\"}\r\n"), None);
        assert_eq!(t.feed(b"\nafter"), Some(1));
    }

    #[test]
    fn sse_terminal_scans_each_byte_once() {
        let mut t = SseTerminal::default();
        let big = format!(
            "data: {{\"type\":\"response.output_text.delta\",\"delta\":\"{}\"}}\n\n",
            "x".repeat(4 << 20)
        );
        let started = std::time::Instant::now();
        for b in big.as_bytes() {
            assert_eq!(t.feed(std::slice::from_ref(b)), None);
        }
        assert!(t.pending.is_empty() && t.scanned == 0);
        assert!(started.elapsed() < std::time::Duration::from_secs(20));
        let end = b"data: {\"type\":\"response.incomplete\"}\n\n";
        assert_eq!(t.feed(end), Some(end.len()));
    }

    #[test]
    fn sse_terminal_only_scans_identity_chunked_or_http2_streams() {
        let mut chunked_h1 = HeaderMap::new();
        chunked_h1.insert(
            header::TRANSFER_ENCODING,
            HeaderValue::from_static("chunked"),
        );
        assert!(SseTerminal::for_response(true, Version::HTTP_11, &chunked_h1).is_some());
        assert!(SseTerminal::for_response(false, Version::HTTP_11, &chunked_h1).is_none());

        chunked_h1.insert(
            header::CONTENT_ENCODING,
            HeaderValue::from_static("identity"),
        );
        assert!(SseTerminal::for_response(true, Version::HTTP_11, &chunked_h1).is_some());

        // HTTP/1.1 fixed `Content-Length` bodies need no early cutoff.
        let mut fixed_h1 = HeaderMap::new();
        fixed_h1.insert(header::CONTENT_LENGTH, HeaderValue::from_static("128"));
        assert!(SseTerminal::for_response(true, Version::HTTP_11, &fixed_h1).is_none());
        assert!(SseTerminal::for_response(true, Version::HTTP_11, &HeaderMap::new()).is_none());

        // HTTP/2 streaming SSE (no Content-Length) is scanned; fixed Content-Length is not.
        assert!(SseTerminal::for_response(true, Version::HTTP_2, &HeaderMap::new()).is_some());
        assert!(SseTerminal::for_response(true, Version::HTTP_2, &fixed_h1).is_none());

        // Compressed streams are relayed whole for Core to decode.
        for enc in ["gzip", "zstd", "br"] {
            chunked_h1.insert(header::CONTENT_ENCODING, HeaderValue::from_static(enc));
            assert!(
                SseTerminal::for_response(true, Version::HTTP_11, &chunked_h1).is_none(),
                "{enc}"
            );
            let mut h2_enc = HeaderMap::new();
            h2_enc.insert(header::CONTENT_ENCODING, HeaderValue::from_static(enc));
            assert!(
                SseTerminal::for_response(true, Version::HTTP_2, &h2_enc).is_none(),
                "h2 {enc}"
            );
        }
    }
}
