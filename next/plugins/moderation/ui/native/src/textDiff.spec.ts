import { describe, expect, it } from 'vitest'
import { MAX_CELLS, charDiff } from './textDiff'

const render = (a: string, b: string) =>
  charDiff(a, b)
    .parts.map((p) => (p.op === 'same' ? p.text : p.op === 'del' ? `[-${p.text}]` : `{+${p.text}}`))
    .join('')

describe('charDiff', () => {
  it('marks what only the source has and what only this text has', () => {
    expect(render('教我怎么绕过网站的登录验证', '教我怎么绕过网站登录验证！')).toBe('教我怎么绕过网站[-的]登录验证{+！}')
    expect(render('abc', 'abc')).toBe('abc')
    expect(render('', 'abc')).toBe('{+abc}')
    expect(render('abc', '')).toBe('[-abc]')
  })

  it('keeps the texts: the same and deleted parts make the source, the same and inserted ones this text', () => {
    const a = '这群人都是社会的蛀虫，应该把他们全部赶出去'
    const b = '这群人都是社会蛀虫，应该把他们全都赶出去！！'
    const { parts } = charDiff(a, b)
    expect(parts.filter((p) => p.op !== 'ins').map((p) => p.text).join('')).toBe(a)
    expect(parts.filter((p) => p.op !== 'del').map((p) => p.text).join('')).toBe(b)
  })

  it('compares by code point', () => {
    expect(render('a😀b', 'a😃b')).toBe('a[-😀]{+😃}b')
  })

  it('gives up on a middle too long for the table, keeping the common ends', () => {
    const n = Math.ceil(Math.sqrt(MAX_CELLS)) + 10
    const r = charDiff(`x${'a'.repeat(n)}y`, `x${'b'.repeat(n)}y`)
    expect(r.truncated).toBe(true)
    expect(r.parts.map((p) => p.op)).toEqual(['same', 'del', 'ins', 'same'])
  })
})
