import { baseMessages } from '@subhub/web-kit'
import { describe, expect, it } from 'vitest'
import { listShippedSources, readWebFile } from '@/testing/sources'
import { grokMessages, messages } from './messages'

const MESSAGES_PATH = 'src/i18n/messages.ts'

// Han characters plus CJK and full-width punctuation.
const CJK_TEXT = /[\p{Script=Han}\u3000-\u303f\uff00-\uffef]/u

/** Words that tell how the Hub works inside; the console speaks of sessions and the client identity. */
const FORBIDDEN_WORDS = [
  /遥测|伪装|仿真|模拟|冒充/,
  /telemetry|disguis|impersonat|spoof|simulat|emulat|masquerad/i
]
const FORBIDDEN_COPY = [
  ...FORBIDDEN_WORDS,
  /官方客户端|official (grok )?client/i,
  /sub2api-grok-cli|rustls|zstd|\bTLS\b|fingerprint|指纹/i,
  /已禁用|停用|\bdisabled account/i
]

function flatten(dict: object, prefix = ''): [string, string][] {
  return Object.entries(dict).flatMap(([key, value]) =>
    typeof value === 'string' ? [[prefix + key, value] as [string, string]] : flatten(value, `${prefix}${key}.`)
  )
}

const zh = new Map(flatten(messages.zh))
const en = new Map(flatten(messages.en))
const placeholders = (text = '') => new Set([...text.matchAll(/\{(\w+)\}/g)].map((m) => m[1]))

describe('i18n/messages', () => {
  it('keeps zh and en on the same keys and placeholders', () => {
    expect([...en.keys()].sort()).toEqual([...zh.keys()].sort())
    for (const [key, text] of zh) expect(placeholders(en.get(key)), key).toEqual(placeholders(text))
  })

  it('has no Chinese text in the English copy except the language switch label', () => {
    const mixed = [...en].filter(([, text]) => CJK_TEXT.test(text)).map(([key]) => key)
    expect(mixed).toEqual(['app.langToggleLabel', 'app.langToggleTip'])
  })

  it('speaks of sessions and the client identity, never of how they work inside', () => {
    const copy = [...zh, ...en]
    expect(copy.filter(([, text]) => FORBIDDEN_COPY.some((pattern) => pattern.test(text)))).toEqual([])
    expect(zh.get('identity.label')).toBe('客户端身份')
    expect(en.get('identity.label')).toBe('Client Identity')
  })

  it('keeps those words out of everything that is shipped, not only the catalog', () => {
    const files = [
      ...listShippedSources(),
      ...['index.html', 'public/favicon.svg'].map((path) => ({ path, code: readWebFile(path) }))
    ]
    const hits = files.filter((file) => FORBIDDEN_WORDS.some((pattern) => pattern.test(file.code)))
    expect(hits.map((file) => file.path)).toEqual([])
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
    const own = flatten(grokMessages.zh).map(([key]) => key)
    expect(own.filter((key) => !shared.has(key) && !code.includes(`'${key}'`))).toEqual([])
  })

  it('leaves no hard-coded Chinese outside the message catalog', () => {
    const offenders = listShippedSources()
      .filter((file) => file.path !== MESSAGES_PATH && CJK_TEXT.test(file.code))
      .map((file) => file.path)
    expect(offenders).toEqual([])
  })
})

describe('index.html', () => {
  it('has no inline script and loads nothing from another host', () => {
    const html = readWebFile('index.html')
    const scripts = [...html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/g)]
    expect(scripts).toHaveLength(1)
    expect(scripts[0][1]).toContain('src="/src/main.ts"')
    expect(scripts[0][2].trim()).toBe('')
    expect(html).not.toMatch(/(?:src|href)="(?:https?:)?\/\/|\son\w+=|javascript:/i)
  })
})
