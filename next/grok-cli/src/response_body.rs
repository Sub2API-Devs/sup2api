//! Decodes compressed upstream answers for the standalone CLI. The bridge passes them on
//! unchanged: its Go client decodes them.

use std::io::{self, Write};

use brotli_decompressor::DecompressorWriter;
use flate2::write::{DeflateDecoder, MultiGzDecoder, ZlibDecoder};
use http::{header, HeaderMap};

const BROTLI_BUFFER_BYTES: usize = 16 * 1024;

/// Incremental decoder for one answer; every chunk yields what can be decoded so far.
pub(crate) enum BodyDecoder {
    Identity,
    Brotli(Box<DecompressorWriter<Vec<u8>>>),
    Gzip(Box<MultiGzDecoder<Vec<u8>>>),
    Zstd(Box<zstd::stream::write::Decoder<'static, Vec<u8>>>),
    /// `deflate`, zlib-wrapped or raw: the first two bytes tell which.
    DeflateStart(Vec<u8>),
    Zlib(Box<ZlibDecoder<Vec<u8>>>),
    RawDeflate(Box<DeflateDecoder<Vec<u8>>>),
}

impl BodyDecoder {
    pub(crate) fn for_headers(headers: &HeaderMap) -> Result<Self, String> {
        let encoding = headers
            .get(header::CONTENT_ENCODING)
            .and_then(|v| v.to_str().ok())
            .map(|v| v.trim().to_ascii_lowercase())
            .unwrap_or_default();
        Ok(match encoding.as_str() {
            "" | "identity" => Self::Identity,
            "br" => Self::Brotli(Box::new(DecompressorWriter::new(
                Vec::new(),
                BROTLI_BUFFER_BYTES,
            ))),
            "gzip" | "x-gzip" => Self::Gzip(Box::new(MultiGzDecoder::new(Vec::new()))),
            "zstd" => Self::Zstd(Box::new(
                zstd::stream::write::Decoder::new(Vec::new())
                    .map_err(|e| format!("create zstd decoder: {e}"))?,
            )),
            "deflate" => Self::DeflateStart(Vec::new()),
            other => return Err(format!("unsupported response content-encoding {other:?}")),
        })
    }

    pub(crate) fn is_identity(&self) -> bool {
        matches!(self, Self::Identity)
    }

    pub(crate) fn push(&mut self, chunk: &[u8]) -> Result<Vec<u8>, String> {
        let mut input = chunk;
        let buffered;
        if let Self::DeflateStart(head) = self {
            head.extend_from_slice(chunk);
            if head.len() < 2 {
                return Ok(Vec::new());
            }
            buffered = std::mem::take(head);
            input = &buffered;
            *self = if is_zlib_header(input[0], input[1]) {
                Self::Zlib(Box::new(ZlibDecoder::new(Vec::new())))
            } else {
                Self::RawDeflate(Box::new(DeflateDecoder::new(Vec::new())))
            };
        }
        self.write(input)
            .map_err(|e| format!("decode response body: {e}"))
    }

    fn write(&mut self, input: &[u8]) -> io::Result<Vec<u8>> {
        fn drain<W: Write>(
            decoder: &mut W,
            input: &[u8],
            out: impl FnOnce(&mut W) -> &mut Vec<u8>,
        ) -> io::Result<Vec<u8>> {
            decoder.write_all(input)?;
            decoder.flush()?;
            Ok(std::mem::take(out(decoder)))
        }
        match self {
            Self::Identity | Self::DeflateStart(_) => Ok(input.to_vec()),
            Self::Brotli(d) => drain(d.as_mut(), input, |d| d.get_mut()),
            Self::Gzip(d) => drain(d.as_mut(), input, |d| d.get_mut()),
            Self::Zstd(d) => drain(d.as_mut(), input, |d| d.get_mut()),
            Self::Zlib(d) => drain(d.as_mut(), input, |d| d.get_mut()),
            Self::RawDeflate(d) => drain(d.as_mut(), input, |d| d.get_mut()),
        }
    }
}

/// RFC 1950: compression method 8 and a header that is a multiple of 31.
fn is_zlib_header(cmf: u8, flg: u8) -> bool {
    cmf & 0x0f == 8 && (u16::from(cmf) << 8 | u16::from(flg)) % 31 == 0
}

/// Reads a whole answer and decodes it.
pub(crate) async fn read_decoded(mut resp: reqwest::Response) -> Result<Vec<u8>, String> {
    let mut decoder = BodyDecoder::for_headers(resp.headers())?;
    let mut out = Vec::new();
    while let Some(chunk) = resp.chunk().await.map_err(|e| e.to_string())? {
        out.extend_from_slice(&decoder.push(&chunk)?);
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use flate2::write::{DeflateEncoder, GzEncoder, ZlibEncoder};
    use flate2::Compression;
    use http::HeaderValue;

    use super::*;

    fn headers(encoding: &'static str) -> HeaderMap {
        let mut h = HeaderMap::new();
        h.insert(header::CONTENT_ENCODING, HeaderValue::from_static(encoding));
        h
    }

    #[test]
    fn decodes_every_encoding_split_at_any_byte() {
        let plain = "data: {\"delta\":\"你好\"}\n\n".repeat(50).into_bytes();
        let level = Compression::default();
        let mut gz = GzEncoder::new(Vec::new(), level);
        gz.write_all(&plain).unwrap();
        let mut zlib = ZlibEncoder::new(Vec::new(), level);
        zlib.write_all(&plain).unwrap();
        let mut raw = DeflateEncoder::new(Vec::new(), level);
        raw.write_all(&plain).unwrap();
        let mut br = brotli::CompressorWriter::new(Vec::new(), 4096, 5, 22);
        br.write_all(&plain).unwrap();
        for (encoding, body) in [
            ("br", br.into_inner()),
            ("identity", plain.clone()),
            ("gzip", gz.finish().unwrap()),
            ("zstd", zstd::stream::encode_all(&plain[..], 3).unwrap()),
            ("deflate", zlib.finish().unwrap()),
            ("deflate", raw.finish().unwrap()),
        ] {
            for size in [1, 7, body.len()] {
                let mut decoder = BodyDecoder::for_headers(&headers(encoding)).unwrap();
                let mut out = Vec::new();
                for chunk in body.chunks(size) {
                    out.extend(decoder.push(chunk).unwrap());
                }
                assert_eq!(out, plain, "{encoding} in chunks of {size}");
            }
        }
    }

    #[test]
    fn flushed_stream_data_is_available_before_the_end() {
        let mut enc = zstd::stream::write::Encoder::new(Vec::new(), 3).unwrap();
        enc.write_all(b"data: first\n\n").unwrap();
        enc.flush().unwrap();
        let mut decoder = BodyDecoder::for_headers(&headers("zstd")).unwrap();
        assert_eq!(decoder.push(enc.get_ref()).unwrap(), b"data: first\n\n");
    }

    #[test]
    fn brotli_events_are_available_as_soon_as_they_are_flushed() {
        for size in [1, 7, usize::MAX] {
            let mut enc = brotli::CompressorWriter::new(Vec::new(), 4096, 5, 22);
            let mut decoder = BodyDecoder::for_headers(&headers("br")).unwrap();
            let mut sent = 0;
            for i in 0..20 {
                let event = format!("data: {{\"seq\":{i},\"delta\":\"你好\"}}\n\n");
                enc.write_all(event.as_bytes()).unwrap();
                enc.flush().unwrap();
                let wire = &enc.get_ref()[sent..];
                let mut out = Vec::new();
                for chunk in wire.chunks(size) {
                    out.extend(decoder.push(chunk).unwrap());
                }
                assert_eq!(out, event.as_bytes(), "event {i} in chunks of {size}");
                sent = enc.get_ref().len();
            }
        }
    }

    #[test]
    fn brotli_output_larger_than_the_buffer_is_complete() {
        let plain = vec![b'x'; BROTLI_BUFFER_BYTES * 20 + 3];
        let mut enc = brotli::CompressorWriter::new(Vec::new(), 4096, 5, 22);
        enc.write_all(&plain).unwrap();
        let mut decoder = BodyDecoder::for_headers(&headers("br")).unwrap();
        assert!(decoder.push(&enc.into_inner()).unwrap() == plain);
    }

    #[test]
    fn reports_corrupt_and_unknown_encodings() {
        assert!(BodyDecoder::for_headers(&headers("compress")).is_err());
        let mut decoder = BodyDecoder::for_headers(&headers("br")).unwrap();
        assert!(decoder.push(&[0xff; 64]).is_err());
        let mut decoder = BodyDecoder::for_headers(&headers("zstd")).unwrap();
        assert!(decoder.push(b"definitely not a zstd frame").is_err());
    }
}
