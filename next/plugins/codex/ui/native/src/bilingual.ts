// Splits the backend's "English / 中文" messages. This is a copy of the codex-hub console's
// codex-hub/web/src/i18n/bilingual.ts: the two UIs are built and versioned separately, and
// adding it to @sub2api/ui would require a newer core. Change both together; bilingual.spec.ts
// fails when the code differs.
export type BilingualSide = 'en' | 'zh'

const SEPARATOR = ' / '
const HAN = /\p{Script=Han}/u
const CLAUSE_BOUNDARY = /; (?=[\w./-]*: )/
const FIELD_PREFIX = /^([\w./-]*): (?=\S)/
// Language-neutral tail of the Chinese half: " (403)" and/or ": <detail>".
const NEUTRAL_TAIL = /^([^:]*?)( \(\d+\))?(?:: (.+))?$/s

interface BilingualPair {
  en: string
  zh: string
}

/**
 * Splits "English / Chinese" at the separator that actually divides the two languages:
 * everything before it has no Chinese and the text right after it does. Slashes inside
 * URLs, paths and "a / b" lists never qualify. The status code and detail after the
 * Chinese half belong to both languages; a detail may itself be bilingual.
 */
function splitPair(text: string): BilingualPair | null {
  let at = text.indexOf(SEPARATOR)
  while (at >= 0) {
    const en = text.slice(0, at).trim()
    if (HAN.test(en)) return null
    const rest = text.slice(at + SEPARATOR.length).trim()
    if (en && HAN.test(rest.split(SEPARATOR, 1)[0])) return withNeutralTail(en, rest)
    at = text.indexOf(SEPARATOR, at + SEPARATOR.length)
  }
  return null
}

function withNeutralTail(en: string, rest: string): BilingualPair {
  const [, zh = rest, code = '', detail] = NEUTRAL_TAIL.exec(rest) ?? []
  if (!detail) return { en: en + code, zh: rest }
  const inner = splitPair(detail) ?? { en: detail, zh: detail }
  return { en: `${en}${code}: ${inner.en}`, zh: `${zh}${code}: ${inner.zh}` }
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
 * Returns the requested side of `raw`, or null when it is not bilingual. Only a list that
 * starts with "field: " is split into clauses, so semicolons in prose and details stay
 * intact; clauses that carry a single language are kept as they are.
 */
export function pickBilingualClauses(raw: string, side: BilingualSide): string[] | null {
  const clauses = FIELD_PREFIX.test(raw) ? raw.split(CLAUSE_BOUNDARY) : [raw]
  const picked = clauses.map((clause) => pickClause(clause, side))
  if (picked.every((text) => text === null)) return null
  return picked.map((text, i) => text ?? clauses[i])
}
