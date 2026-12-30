import { expect, it } from 'vitest'
import { localizedHalf } from './bilingual'

it.each([
  ['proxy refused / 代理拒绝连接', 'proxy refused', '代理拒绝连接'],
  ['cannot reach the Hub / 无法连接 Hub: HTTP 407', 'cannot reach the Hub: HTTP 407', '无法连接 Hub: HTTP 407'],
  ['refused / 被拒绝: 密码错误', 'refused', '被拒绝: 密码错误'],
  ['only English / with a slash', 'only English / with a slash', 'only English / with a slash'],
  ['plain', 'plain', 'plain'],
  ['', '', '']
])('%s', (message, en, zh) => {
  expect(localizedHalf(message, 'en')).toBe(en)
  expect(localizedHalf(message, 'zh')).toBe(zh)
})
