/// Encodes `input` as a valid RFC 8878 Zstandard streaming frame capped to a
/// 2 MiB decoder window (`Window_Descriptor = 0x58`, matching official
/// `xai-org/grok-build` `request_compression.rs`) using uncompressed
/// `Raw_Block` chunks (<= 128 KiB each).
///
/// When invoked via the Go core bridge (`groktransport`), `>= 64 KiB` JSON bodies
/// targeting `cli-chat-proxy.grok.com` are pre-compressed at Zstandard level 3
/// (`klauspost/compress/zstd` with `WithWindowSize(2 << 20)`) and arrive with
/// `Content-Encoding: zstd` already set, bypassing this fallback encoder. This
/// encoder ensures standalone CLI calls also emit RFC 8878 Zstandard frames
/// within `cli-chat-proxy`'s 2 MiB window cap without requiring C `libzstd`.
pub fn encode_zstd_frame(input: &[u8]) -> Vec<u8> {
    const MAX_BLOCK_SIZE: usize = 128 * 1024;
    let blocks = if input.is_empty() {
        1
    } else {
        input.len().div_ceil(MAX_BLOCK_SIZE)
    };
    let mut out = Vec::with_capacity(4 + 1 + 1 + 8 + blocks * 3 + input.len());

    // RFC 8878 §3.1.1 Magic_Number (0xFD2FB528 LE)
    out.extend_from_slice(&[0x28, 0xB5, 0x2F, 0xFD]);
    // Frame_Header_Descriptor:
    //   FCS_Field_Size = 3 (8 bytes u64 LE), Single_Segment = 0,
    //   Content_Checksum = 0, Dict_ID = 0 => 0xC0.
    out.push(0xC0);
    // Window_Descriptor (RFC 8878 §3.1.1.1.2):
    //   Exponent = 11, Mantissa = 0 => 1 << (10 + 11) = 2 MiB (0x58).
    out.push(0x58);
    out.extend_from_slice(&(input.len() as u64).to_le_bytes());

    if input.is_empty() {
        out.extend_from_slice(&[0x01, 0x00, 0x00]);
        return out;
    }

    let chunks: Vec<&[u8]> = input.chunks(MAX_BLOCK_SIZE).collect();
    let total = chunks.len();
    for (idx, chunk) in chunks.into_iter().enumerate() {
        let last_block: u32 = u32::from(idx + 1 == total);
        let block_type: u32 = 0; // Raw_Block
        let block_size: u32 = chunk.len() as u32;
        let hdr: u32 = last_block | (block_type << 1) | (block_size << 3);
        out.push((hdr & 0xFF) as u8);
        out.push(((hdr >> 8) & 0xFF) as u8);
        out.push(((hdr >> 16) & 0xFF) as u8);
        out.extend_from_slice(chunk);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn encodes_valid_zstd_magic_window_and_blocks() {
        let payload = b"{\"model\":\"grok-4.6\",\"stream\":true}";
        let frame = encode_zstd_frame(payload);
        assert_eq!(&frame[..4], &[0x28, 0xB5, 0x2F, 0xFD]);
        assert_eq!(frame[4], 0xC0);
        assert_eq!(frame[5], 0x58); // 2 MiB Window_Descriptor
        let fcs = u64::from_le_bytes(frame[6..14].try_into().unwrap());
        assert_eq!(fcs as usize, payload.len());
        assert_eq!(&frame[17..], payload);
    }
}
