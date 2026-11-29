/// Encodes `input` as a valid RFC 8878 Zstandard single-segment frame using
/// uncompressed `Raw_Block` chunks (<= 128 KiB each).
///
/// Note: When invoked via the Go core bridge (`codextransport`), request bodies
/// are pre-compressed at Zstandard level 3 (`klauspost/compress/zstd`) and arrive
/// with `Content-Encoding: zstd` already set, bypassing this fallback encoder.
/// This encoder ensures standalone CLI calls (`sub2api-codex-cli request --compress-zstd`)
/// also emit valid RFC 8878 Zstandard frames without requiring C `libzstd`.
pub fn encode_zstd_frame(input: &[u8]) -> Vec<u8> {
    const MAX_BLOCK_SIZE: usize = 128 * 1024;
    let blocks = if input.is_empty() {
        1
    } else {
        input.len().div_ceil(MAX_BLOCK_SIZE)
    };
    let mut out = Vec::with_capacity(4 + 1 + 8 + blocks * 3 + input.len());

    // RFC 8878 §3.1.1 Magic_Number (0xFD2FB528 LE)
    out.extend_from_slice(&[0x28, 0xB5, 0x2F, 0xFD]);
    // Frame_Header_Descriptor:
    //   FCS_Field_Size = 3 (8 bytes u64 LE), Single_Segment = 1 (no Window_Descriptor),
    //   Content_Checksum = 0, Dict_ID = 0 => (0b11 << 6) | (1 << 5) = 0xE0.
    out.push(0xE0);
    out.extend_from_slice(&(input.len() as u64).to_le_bytes());

    if input.is_empty() {
        // Single empty Raw_Block with Last_Block = 1, Block_Type = 0, Block_Size = 0.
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
    fn encodes_valid_zstd_magic_and_blocks() {
        let payload = b"{\"model\":\"gpt-6-sol\",\"stream\":true}";
        let frame = encode_zstd_frame(payload);
        assert_eq!(&frame[..4], &[0x28, 0xB5, 0x2F, 0xFD]);
        assert_eq!(frame[4], 0xE0);
        let fcs = u64::from_le_bytes(frame[5..13].try_into().unwrap());
        assert_eq!(fcs as usize, payload.len());
        let blk_hdr = u32::from_le_bytes([frame[13], frame[14], frame[15], 0]);
        assert_eq!(blk_hdr & 1, 1); // Last_Block
        assert_eq!((blk_hdr >> 1) & 3, 0); // Raw_Block
        assert_eq!((blk_hdr >> 3) as usize, payload.len());
        assert_eq!(&frame[16..], payload);
    }
}
