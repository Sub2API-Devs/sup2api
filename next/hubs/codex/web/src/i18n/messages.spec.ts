import { baseMessages } from '@subhub/web-kit'
import { describe, expect, it } from 'vitest'
import { listShippedSources, readWebFile } from '@/testing/sources'
import { codexMessages, messages } from './messages'

const MESSAGES_DIR = 'src/i18n/'

// Han characters plus CJK and full-width punctuation.
const CJK_TEXT = /[\p{Script=Han}\u3000-\u303f\uff00-\uffef]/u

const FORBIDDEN_COPY = [
  /遥测|仿真|伪装|官方客户端/,
  /telemetry|simulat|emulat|official (codex )?client/i,
  /statsig|otlp|codex_turn_event|environment_context/i,
  /sub2api-codex-cli|rustls|aws-lc-rs|zstd|\bTLS\b/i,
  /\(\w+_\w+\)|\b\w+_enabled\b/
]

function flatten(dict: object, prefix = ''): [string, string][] {
  return Object.entries(dict).flatMap(([key, value]) =>
    typeof value === 'string' ? [[prefix + key, value] as [string, string]] : flatten(value, `${prefix}${key}.`)
  )
}

const zh = new Map(flatten(messages.zh))
const en = new Map(flatten(messages.en))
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

  it('describes features in session terms without internal names', () => {
    const copy = [...zh, ...en, ['index.html', readWebFile('index.html')] as [string, string]]
    const hits = copy.filter(([, text]) => FORBIDDEN_COPY.some((pattern) => pattern.test(text)))
    expect(hits).toEqual([])
  })

  it('uses only keys that exist', () => {
    const used = listShippedSources().flatMap((file) => [...file.code.matchAll(/\bt\(\s*'([\w.]+)'/g)].map((m) => m[1]))
    expect(used.length).toBeGreaterThan(150)
    expect(used.filter((key) => !zh.has(key))).toEqual([])
  })

  it('keeps the wording of the deployed console where the shared copy is more general', () => {
    const texts = (key: string) => [zh.get(key), en.get(key)]
    expect(texts('app.serviceBadge')).toEqual(['Codex Hub · 单客户端会话中心', 'Codex Hub · Single-Client Session Hub'])
    expect(texts('app.brandSub')).toEqual(['单客户端会话中心', 'Single-Client Session Hub'])
    expect(texts('nav.settings')).toEqual(['全局客户端与会话设置', 'Client & Session Settings'])
    expect(texts('login.subtitle')).toEqual([
      '统一会话链路 · 账号独立代理 · 双层密钥隔离',
      'Unified session path · Per-account proxies · Two-tier key isolation'
    ])
    expect(zh.get('apiKeys.subtitle')).toContain('cxh_adm_...')
  })

  it('defines no unused keys', () => {
    const shared = new Set(flatten(baseMessages.zh).map(([key]) => key))
    const own = flatten(codexMessages.zh).map(([key]) => key)
    const code = listShippedSources()
      .filter((file) => !file.path.startsWith(MESSAGES_DIR))
      .map((file) => file.code)
      .join('\n')
    expect(own.filter((key) => !shared.has(key) && !code.includes(`'${key}'`))).toEqual([])
  })

  it('leaves no hard-coded Chinese outside the message catalog', () => {
    const offenders = listShippedSources()
      .filter((file) => !file.path.startsWith(MESSAGES_DIR))
      .flatMap((file) =>
        file.code
          .split('\n')
          .filter((line) => CJK_TEXT.test(line))
          .map((line) => `${file.path}: ${line.trim()}`)
      )
    expect(offenders).toEqual([])
  })

  it('names import fields the way their labels do', () => {
    expect(zh.get('authDialog.importRequiredWarn')).not.toMatch(/[a-z]_[a-z]/)
    expect(en.get('authDialog.importRequiredWarn')).not.toMatch(/[a-z]_[a-z]/)
  })
})
