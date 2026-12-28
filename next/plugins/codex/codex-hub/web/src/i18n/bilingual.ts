export type BilingualSide = 'en' | 'zh'

const SEPARATOR = ' / '
const HAN = /\p{Script=Han}/u
// "; " only delimits clauses when a "field: " prefix follows, so prose semicolons stay intact.
const CLAUSE_BOUNDARY = /; (?=[\w./-]*: )/
const FIELD_PREFIX = /^([\w./-]*): (?=\S)/
// "<Chinese text>: <detail>": details are only appended once, after the Chinese half.
const TRAILING_DETAIL = /^[^:]*\p{Script=Han}[^:]*(: .+)$/su

interface BilingualPair {
  en: string
  zh: string
}

/**
 * Splits "English / Chinese" at the separator that actually divides the two languages:
 * everything before it has no Chinese and the text right after it does. Slashes inside
 * URLs, paths and "a / b" lists never qualify.
 */
function splitPair(text: string): BilingualPair | null {
  let at = text.indexOf(SEPARATOR)
  while (at >= 0) {
    const en = text.slice(0, at).trim()
    if (HAN.test(en)) return null
    const zh = text.slice(at + SEPARATOR.length).trim()
    const next = zh.indexOf(SEPARATOR)
    if (en && HAN.test(next < 0 ? zh : zh.slice(0, next))) {
      const detail = TRAILING_DETAIL.exec(zh)?.[1] ?? ''
      return { en: HAN.test(detail) ? en : en + detail, zh }
    }
    at = text.indexOf(SEPARATOR, at + SEPARATOR.length)
  }
  return null
}

function pickClause(clause: string, side: BilingualSide): string | null {
  const field = FIELD_PREFIX.exec(clause)
  const pair = splitPair(field ? clause.slice(field[0].length) : clause)
  if (!pair) return null
  const text = pair[side]
  // Field rules usually repeat the field name in the message itself.
  return !field?.[1] || text.startsWith(field[1]) ? text : `${field[1]}: ${text}`
}

/**
 * Returns the requested side of every bilingual clause in `raw`, or null when it is not
 * bilingual. Clauses that carry a single language are kept as they are.
 */
export function pickBilingualClauses(raw: string, side: BilingualSide): string[] | null {
  const clauses = raw.split(CLAUSE_BOUNDARY)
  const picked = clauses.map((clause) => pickClause(clause, side))
  if (picked.every((text) => text === null)) return null
  if (picked.includes(null) && !FIELD_PREFIX.test(raw)) {
    const whole = pickClause(raw, side)
    return whole === null ? null : [whole]
  }
  return picked.map((text, i) => text ?? clauses[i])
}
