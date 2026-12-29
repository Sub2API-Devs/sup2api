import { baseMessages } from '@subhub/web-kit'
import { describe, expect, it } from 'vitest'
import { listShippedSources, readWebFile } from '@/testing/sources'
import { antigravityMessages, messages } from './messages'

const MESSAGES_PATH = 'src/i18n/messages.ts'

// Han characters plus CJK and full-width punctuation.
const CJK_TEXT = /[\p{Script=Han}\u3000-\u303f\uff00-\uffef]/u

/** The console speaks of sessions only; these words must not reach it, not even as identifiers. */
const FORBIDDEN_WORDS = /遥测|伪装|telemetry|disguise|stealth/i

function flatten(dict: object, prefix = ''): [string, string][] {
  return Object.entries(dict).flatMap(([key, value]) =>
    typeof value === 'string' ? [[prefix + key, value] as [string, string]] : flatten(value, `${prefix}${key}.`)
  )
}

const zh = new Map(flatten(messages.zh))
const en = new Map(flatten(messages.en))
const placeholders = (text = '') => [...new Set([...text.matchAll(/\{(\w+)\}/g)].map((m) => m[1]))].sort()

describe('wording', () => {
  it.each(['遥测', '伪装', 'Telemetry', 'disguise', 'isStealthMode'])('recognizes %s as forbidden', (word) => {
    expect(FORBIDDEN_WORDS.test(word)).toBe(true)
  })

  it('has no forbidden word in any zh or en message, key names included', () => {
    expect(zh.size).toBeGreaterThan(200)
    const hits = [...zh, ...en].filter(([key, text]) => FORBIDDEN_WORDS.test(key) || FORBIDDEN_WORDS.test(text))
    expect(hits).toEqual([])
  })

  it('has no forbidden word in any source file or in index.html, comments included', () => {
    const paths = [...listShippedSources().map((file) => file.path), 'index.html']
    expect(paths.filter((path) => path.endsWith('.vue')).length).toBeGreaterThan(10)
    expect(paths.filter((path) => FORBIDDEN_WORDS.test(path) || FORBIDDEN_WORDS.test(readWebFile(path)))).toEqual([])
  })
})

describe('message catalog', () => {
  it('keeps zh and en on the same keys and placeholders', () => {
    expect([...en.keys()].sort()).toEqual([...zh.keys()].sort())
    for (const [key, text] of zh) expect(placeholders(en.get(key)), key).toEqual(placeholders(text))
  })

  it('has no Chinese text in the English copy except the language switch label', () => {
    const mixed = [...en].filter(([, text]) => CJK_TEXT.test(text)).map(([key]) => key)
    expect(mixed).toEqual(['app.langToggleLabel', 'app.langToggleTip'])
  })

  it('uses only keys that exist', () => {
    const used = listShippedSources().flatMap((file) => [...file.code.matchAll(/\bt\(\s*'([\w.]+)'/g)].map((m) => m[1]))
    expect(used.length).toBeGreaterThan(150)
    expect(used.filter((key) => !zh.has(key))).toEqual([])
  })

  it('defines no unused keys', () => {
    const shared = new Set(flatten(baseMessages.zh).map(([key]) => key))
    const code = listShippedSources()
      .filter((file) => file.path !== MESSAGES_PATH)
      .map((file) => file.code)
      .join('\n')
    const own = flatten(antigravityMessages.zh).map(([key]) => key)
    expect(own.filter((key) => !shared.has(key) && !code.includes(`'${key}'`))).toEqual([])
  })

  it('leaves no hard-coded Chinese outside the message catalog', () => {
    const offenders = listShippedSources()
      .filter((file) => file.path !== MESSAGES_PATH && CJK_TEXT.test(file.code))
      .map((file) => file.path)
    expect(offenders).toEqual([])
  })
})
