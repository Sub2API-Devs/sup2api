// A character diff of two short texts, for the similarity match of a record
// (SimMatchSection): the common prefix and suffix are cut first, the middle
// is compared by the longest common subsequence (by code point, so emoji and
// CJK stay whole). The middle is at most MAX_CELLS of LCS table; past that
// it is reported as one deleted and one inserted run (`truncated`).

export type DiffOp = 'same' | 'del' | 'ins'
export interface DiffPart {
  op: DiffOp
  text: string
}

/** The most cells (a × b) of the LCS table: about 4 MB of Uint16. */
export const MAX_CELLS = 2_000_000

/** Appends a run, merging it into the previous one of the same op. */
function push(out: DiffPart[], op: DiffOp, text: string) {
  if (!text) return
  const last = out[out.length - 1]
  if (last && last.op === op) last.text += text
  else out.push({ op, text })
}

/**
 * The parts that turn `a` (the source record) into `b` (this record):
 * same, del (only in a), ins (only in b).
 */
export function charDiff(a: string, b: string): { parts: DiffPart[]; truncated: boolean } {
  const A = Array.from(a)
  const B = Array.from(b)
  let pre = 0
  while (pre < A.length && pre < B.length && A[pre] === B[pre]) pre++
  let suf = 0
  while (suf < A.length - pre && suf < B.length - pre && A[A.length - 1 - suf] === B[B.length - 1 - suf]) suf++
  const x = A.slice(pre, A.length - suf)
  const y = B.slice(pre, B.length - suf)
  const out: DiffPart[] = []
  push(out, 'same', A.slice(0, pre).join(''))
  let truncated = false
  const n = x.length
  const m = y.length
  if (n * m > MAX_CELLS) {
    truncated = true
    push(out, 'del', x.join(''))
    push(out, 'ins', y.join(''))
  } else if (n && m) {
    // dp[i][j] = LCS of x[i:] and y[j:], row-major in one array
    const w = m + 1
    const dp = new Uint32Array((n + 1) * w)
    for (let i = n - 1; i >= 0; i--) {
      for (let j = m - 1; j >= 0; j--) {
        dp[i * w + j] = x[i] === y[j] ? dp[(i + 1) * w + j + 1] + 1 : Math.max(dp[(i + 1) * w + j], dp[i * w + j + 1])
      }
    }
    let i = 0
    let j = 0
    while (i < n && j < m) {
      if (x[i] === y[j]) {
        push(out, 'same', x[i])
        i++
        j++
      } else if (dp[(i + 1) * w + j] >= dp[i * w + j + 1]) push(out, 'del', x[i++])
      else push(out, 'ins', y[j++])
    }
    push(out, 'del', x.slice(i).join(''))
    push(out, 'ins', y.slice(j).join(''))
  } else {
    push(out, 'del', x.join(''))
    push(out, 'ins', y.join(''))
  }
  push(out, 'same', A.slice(A.length - suf).join(''))
  return { parts: out, truncated }
}
