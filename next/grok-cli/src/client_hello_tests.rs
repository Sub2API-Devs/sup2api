//! Captures the ClientHello that the HTTP pool really sends and compares it with the one of
//! the official Linux client 1.0.45.

use aws_lc_rs::digest::{digest, SHA256};
use bytes::Bytes;
use tokio::io::AsyncReadExt;

use crate::account_scope::hex_encode;
use crate::http_client::{GrokHttpPool, HttpRequestSpec};

const OFFICIAL_JA4: &str = "t13d1011h2_61a7ad8aa9b6_f9531d972513";

const EXT_SERVER_NAME: u16 = 0x0000;
const EXT_SUPPORTED_GROUPS: u16 = 0x000a;
const EXT_SIGNATURE_ALGORITHMS: u16 = 0x000d;
const EXT_ALPN: u16 = 0x0010;
const EXT_SUPPORTED_VERSIONS: u16 = 0x002b;
const EXT_KEY_SHARE: u16 = 0x0033;

/// Cursor over TLS wire data; reading past the end panics and fails the test.
struct Reader<'a>(&'a [u8]);

impl<'a> Reader<'a> {
    fn take(&mut self, n: usize) -> &'a [u8] {
        let (head, tail) = self.0.split_at(n);
        self.0 = tail;
        head
    }

    fn u8(&mut self) -> usize {
        usize::from(self.take(1)[0])
    }

    fn u16(&mut self) -> u16 {
        u16::from_be_bytes(self.take(2).try_into().unwrap())
    }

    /// A vector with a one-byte length.
    fn vec8(&mut self) -> Reader<'a> {
        let n = self.u8();
        Reader(self.take(n))
    }

    /// A vector with a two-byte length.
    fn vec16(&mut self) -> Reader<'a> {
        let n = usize::from(self.u16());
        Reader(self.take(n))
    }

    fn u16_list(mut self) -> Vec<u16> {
        let mut out = Vec::new();
        while !self.0.is_empty() {
            out.push(self.u16());
        }
        out
    }
}

fn is_grease(v: u16) -> bool {
    v & 0x0f0f == 0x0a0a && v >> 8 == v & 0xff
}

fn without_grease(mut list: Vec<u16>) -> Vec<u16> {
    list.retain(|v| !is_grease(*v));
    list
}

struct ClientHello {
    ciphers: Vec<u16>,
    extensions: Vec<(u16, Vec<u8>)>,
}

impl ClientHello {
    fn parse(handshake: &[u8]) -> Self {
        let mut r = Reader(handshake);
        assert_eq!(r.u8(), 1, "handshake type");
        r.take(3); // length
        r.take(2 + 32); // legacy_version, random
        r.vec8(); // session id
        let ciphers = without_grease(r.vec16().u16_list());
        r.vec8(); // compression methods
        let mut list = r.vec16();
        assert!(r.0.is_empty(), "trailing bytes");
        let mut extensions = Vec::new();
        while !list.0.is_empty() {
            let kind = list.u16();
            let data = list.vec16().0.to_vec();
            if !is_grease(kind) {
                extensions.push((kind, data));
            }
        }
        Self {
            ciphers,
            extensions,
        }
    }

    fn extension(&self, kind: u16) -> Reader<'_> {
        let found = self.extensions.iter().find(|(k, _)| *k == kind);
        Reader(
            &found
                .unwrap_or_else(|| panic!("no extension {kind:#06x}"))
                .1,
        )
    }

    fn signature_algorithms(&self) -> Vec<u16> {
        without_grease(self.extension(EXT_SIGNATURE_ALGORITHMS).vec16().u16_list())
    }

    fn supported_groups(&self) -> Vec<u16> {
        without_grease(self.extension(EXT_SUPPORTED_GROUPS).vec16().u16_list())
    }

    /// Group and key length of every key share.
    fn key_shares(&self) -> Vec<(u16, usize)> {
        let mut list = self.extension(EXT_KEY_SHARE).vec16();
        let mut out = Vec::new();
        while !list.0.is_empty() {
            let group = list.u16();
            out.push((group, list.vec16().0.len()));
        }
        out.retain(|(group, _)| !is_grease(*group));
        out
    }

    /// JA4 of a TLS over TCP connection (FoxIO specification).
    fn ja4(&self) -> String {
        let versions = without_grease(self.extension(EXT_SUPPORTED_VERSIONS).vec8().u16_list());
        let version = match versions.iter().max() {
            Some(0x0304) => "13",
            Some(0x0303) => "12",
            other => panic!("unexpected TLS version {other:?}"),
        };
        let has = |kind| self.extensions.iter().any(|(k, _)| *k == kind);
        let sni = if has(EXT_SERVER_NAME) { 'd' } else { 'i' };
        let alpn = self.extension(EXT_ALPN).vec16().vec8().0;
        let (first, last) = (alpn[0] as char, alpn[alpn.len() - 1] as char);

        let mut ciphers = self.ciphers.clone();
        ciphers.sort_unstable();
        let mut kinds: Vec<u16> = self.extensions.iter().map(|(k, _)| *k).collect();
        kinds.retain(|k| ![EXT_SERVER_NAME, EXT_ALPN].contains(k));
        kinds.sort_unstable();
        format!(
            "t{version}{sni}{:02}{:02}{first}{last}_{}_{}",
            self.ciphers.len(),
            self.extensions.len(),
            ja4_hash(&hex_list(&ciphers)),
            ja4_hash(&format!(
                "{}_{}",
                hex_list(&kinds),
                hex_list(&self.signature_algorithms())
            )),
        )
    }
}

fn hex_list(list: &[u16]) -> String {
    let items: Vec<String> = list.iter().map(|v| format!("{v:04x}")).collect();
    items.join(",")
}

fn ja4_hash(input: &str) -> String {
    hex_encode(&digest(&SHA256, input.as_bytes()).as_ref()[..6])
}

/// Sends a request for `path` to a raw TCP listener and returns the ClientHello it receives.
async fn capture(path: &str) -> ClientHello {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    let server = tokio::spawn(async move {
        let (mut sock, _) = listener.accept().await.unwrap();
        let mut handshake = Vec::new();
        loop {
            let mut head = [0u8; 5];
            sock.read_exact(&mut head).await.unwrap();
            assert_eq!(head[0], 22, "not a handshake record");
            let mut fragment = vec![0; usize::from(u16::from_be_bytes([head[3], head[4]]))];
            sock.read_exact(&mut fragment).await.unwrap();
            handshake.extend_from_slice(&fragment);
            let length = u32::from_be_bytes([0, handshake[1], handshake[2], handshake[3]]);
            if handshake.len() >= 4 + length as usize {
                return handshake;
            }
        }
    });
    let spec = HttpRequestSpec {
        method: "GET".into(),
        // A name, not an address: only names are sent as SNI.
        url: format!("https://localhost:{port}{path}"),
        allow_private: true,
        ..Default::default()
    };
    // The listener hangs up after the ClientHello.
    let result = GrokHttpPool::new().execute(&spec, Bytes::new()).await;
    assert!(result.is_err());
    ClientHello::parse(&server.await.unwrap())
}

#[tokio::test]
async fn client_hello_equals_the_official_client() {
    // One path per client profile.
    for path in ["/v1/responses", "/oauth2/token"] {
        let hello = capture(path).await;
        assert_eq!(
            hello.ciphers,
            [0x1302, 0x1301, 0x1303, 0xc02c, 0xc02b, 0xcca9, 0xc030, 0xc02f, 0xcca8, 0x00ff],
            "{path}"
        );
        // X25519MLKEM768, X25519, secp256r1, secp384r1
        assert_eq!(
            hello.supported_groups(),
            [0x11ec, 0x001d, 0x0017, 0x0018],
            "{path}"
        );
        assert_eq!(hello.key_shares(), [(0x11ec, 1216), (0x001d, 32)], "{path}");
        assert_eq!(
            hello.signature_algorithms(),
            [0x0503, 0x0403, 0x0603, 0x0807, 0x0806, 0x0805, 0x0804, 0x0601, 0x0501, 0x0401],
            "{path}"
        );
        assert_eq!(
            hello.extension(EXT_ALPN).vec16().0,
            b"\x02h2\x08http/1.1",
            "{path}"
        );
        assert_eq!(hello.ja4(), OFFICIAL_JA4, "{path}");
    }
}
