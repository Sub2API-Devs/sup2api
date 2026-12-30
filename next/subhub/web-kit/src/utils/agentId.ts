/** The namespace of UUID v5 names that are object identifiers (RFC 9562, 6.6). */
const NAMESPACE_OID = '6ba7b812-9dad-11d1-80b4-00c04fd430c8'

const toHex = (bytes: Uint8Array): string => Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
const fromHex = (hex: string): Uint8Array => Uint8Array.from(hex.match(/../g) ?? [], (pair) => parseInt(pair, 16))
const rotl = (x: number, n: number): number => (x << n) | (x >>> (32 - n))

/** SHA-1 in plain code: crypto.subtle is asynchronous and missing on plain HTTP pages. Not for anything secret. */
function sha1(message: Uint8Array): Uint8Array {
  const padded = new Uint8Array((((message.length + 8) >> 6) + 1) * 64)
  padded.set(message)
  padded[message.length] = 0x80
  const view = new DataView(padded.buffer)
  view.setUint32(padded.length - 4, message.length * 8)

  const state = [0x67452301, 0xefcdab89, 0x98badcfe, 0x10325476, 0xc3d2e1f0]
  const w = new Int32Array(80)
  for (let block = 0; block < padded.length; block += 64) {
    for (let i = 0; i < 80; i++) {
      w[i] = i < 16 ? view.getInt32(block + i * 4) : rotl(w[i - 3] ^ w[i - 8] ^ w[i - 14] ^ w[i - 16], 1)
    }
    let [a, b, c, d, e] = state
    for (let i = 0; i < 80; i++) {
      const [f, k] =
        i < 20
          ? [(b & c) | (~b & d), 0x5a827999]
          : i < 40
            ? [b ^ c ^ d, 0x6ed9eba1]
            : i < 60
              ? [(b & c) | (b & d) | (c & d), 0x8f1bbcdc]
              : [b ^ c ^ d, 0xca62c1d6]
      const next = (rotl(a, 5) + f + e + k + w[i]) | 0
      ;[a, b, c, d, e] = [next, a, rotl(b, 30), c, d]
    }
    ;[a, b, c, d, e].forEach((v, i) => (state[i] = (state[i] + v) | 0))
  }
  const digest = new DataView(new ArrayBuffer(20))
  state.forEach((v, i) => digest.setInt32(i * 4, v))
  return new Uint8Array(digest.buffer)
}

/** The UUID v5 of a name in the OID namespace. */
export function uuidV5(name: string): string {
  const input = fromHex(NAMESPACE_OID.replaceAll('-', '') + toHex(new TextEncoder().encode(name)))
  const id = sha1(input).slice(0, 16)
  id[6] = (id[6] & 0x0f) | 0x50
  id[8] = (id[8] & 0x3f) | 0x80
  const hex = toHex(id)
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join('-')
}

/** A new agent id of the kind the official client has: a UUID v5, here of a random name. */
export function generateAgentUuidV5(): string {
  return uuidV5(toHex(crypto.getRandomValues(new Uint8Array(32))))
}
