/// <reference types="@types/node" />
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { pickBilingualClauses } from './bilingual'

describe('pickBilingualClauses', () => {
  it('has the same code as the Hub consoles', () => {
    // Read by path: vite serves nothing outside this project.
    const code = (path: string) => {
      const s = readFileSync(resolve(__dirname, path), 'utf8')
      return s.slice(s.indexOf('export type BilingualSide'))
    }
    expect(code('bilingual.ts')).toBe(code('../../web-kit/src/i18n/bilingual.ts'))
  })

  it.each([
    ['plain single-language error', null, null],
    ['Account not found / 账号不存在', ['Account not found'], ['账号不存在']],
    ['mode must be a / b / 模式必须是 a / b', ['mode must be a / b'], ['模式必须是 a / b']],
    ['usage failed / 查询失败: EOF', ['usage failed: EOF'], ['查询失败: EOF']],
    ['name: bad / 无效; size: too big / 过大', ['name: bad', 'size: too big'], ['name: 无效', 'size: 过大']]
  ])('splits %s', (raw, en, zh) => {
    expect(pickBilingualClauses(raw, 'en')).toEqual(en)
    expect(pickBilingualClauses(raw, 'zh')).toEqual(zh)
  })
})
