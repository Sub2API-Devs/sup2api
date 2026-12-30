import { describe, expect, it } from 'vitest'
import { listShippedSources } from '../testing/sources'
import { baseMessages, mergeMessages } from './messages'

const MESSAGES_PATH = 'src/i18n/messages.ts'

// Han characters plus CJK and full-width punctuation.
const CJK_TEXT = /[\p{Script=Han}\u3000-\u303f\uff00-\uffef]/u

const FORBIDDEN_COPY = [
  /遥测|仿真|伪装|官方客户端/,
  /telemetry|simulat|emulat|official (codex )?client/i,
  /statsig|otlp|codex_turn_event|environment_context/i,
  /codex|openai|chatgpt|grok|gemini|cxh_/i,
  /rustls|aws-lc-rs|zstd|\bTLS\b/i,
  /\(\w+_\w+\)|\b\w+_enabled\b/
]

function flatten(dict: object, prefix = ''): [string, string][] {
  return Object.entries(dict).flatMap(([key, value]) =>
    typeof value === 'string' ? [[prefix + key, value] as [string, string]] : flatten(value, `${prefix}${key}.`)
  )
}

const zh = new Map(flatten(baseMessages.zh))
const en = new Map(flatten(baseMessages.en))
const placeholders = (text = '') => [...text.matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort()

describe('i18n/messages', () => {
  it('keeps zh and en on the same keys and the same set of placeholders', () => {
    expect([...en.keys()].sort()).toEqual([...zh.keys()].sort())
    for (const [key, text] of zh) {
      expect(new Set(placeholders(en.get(key))), key).toEqual(new Set(placeholders(text)))
    }
  })

  it('has no Chinese text in the English copy except the language switch label', () => {
    const mixed = [...en].filter(([, text]) => CJK_TEXT.test(text)).map(([key]) => key)
    expect(mixed).toEqual(['app.langToggleLabel', 'app.langToggleTip'])
  })

  it('describes features in session terms without internal or platform names', () => {
    const copy = [...zh, ...en]
    const hits = copy.filter(([, text]) => FORBIDDEN_COPY.some((pattern) => pattern.test(text)))
    expect(hits).toEqual([])
  })

  it('uses only keys that exist', () => {
    const code = listShippedSources()
      .map((file) => file.code)
      .join('\n')
    const used = [...code.matchAll(/\b(?:t|translate)\(\s*'([\w.]+)'/g)].map((m) => m[1])
    expect(used.length).toBeGreaterThan(50)
    expect(used.filter((key) => !zh.has(key))).toEqual([])
  })

  it('merges a Hub catalog without touching the shared one', () => {
    const merged = mergeMessages({
      zh: { app: { brandSub: '甲' }, own: { a: '乙' } },
      en: { app: { brandSub: 'A' }, own: { a: 'B' } }
    })
    expect([merged.zh.app.brandSub, merged.zh.app.logout, merged.en.own.a]).toEqual(['甲', '退出', 'B'])
    expect(baseMessages.zh.app.brandSub).not.toBe('甲')
  })

  it('leaves no hard-coded Chinese outside the message catalog', () => {
    const offenders = listShippedSources()
      .filter((file) => file.path !== MESSAGES_PATH)
      .flatMap((file) =>
        file.code
          .split('\n')
          .filter((line) => CJK_TEXT.test(line))
          .map((line) => `${file.path}: ${line.trim()}`)
      )
    expect(offenders).toEqual([])
  })
})
