import { describe, expect, it, vi } from 'vitest'
import { SECRET_MASK } from '@sub2api/ui'
import { callbackShape } from './callback'
import { hubRules } from './hubRules'
import { useLatest } from './latest'
import { postWithProxyTicket, PROXY_TICKET_HEADER } from './proxyTicket'

const rules = hubRules({ adminPrefix: 'ach_adm_', accountPrefix: 'ach_ak_' })

describe('hubRules', () => {
  it.each(['', '  ', undefined, 'hub:18900', '203.0.113.10:18900', 'http://hub', ' https://hub.example.com/sub/ '])('takes the address %j', (raw) => {
    expect(rules.isBaseUrl(raw)).toBe(true)
  })

  it.each([
    'ftp://hub',
    'http://u:p@hub',
    'http://hub?x=1',
    'http://hub#f',
    'hub:70000',
    'hub:0',
    'http://hub /',
    'http://hub/a/../b',
    'http://hub/%2e%2E/b',
    `http://${'a'.repeat(512)}`,
    18900
  ])('refuses the address %j', (raw) => {
    expect(rules.isBaseUrl(raw)).toBe(false)
  })

  it('takes neither key for the other', () => {
    for (const key of ['', SECRET_MASK, 'ach_adm_1', 'custom']) expect(rules.isAdminKey(key), key).toBe(true)
    for (const key of ['', SECRET_MASK, 'ach_ak_1', 'custom']) expect(rules.isAccountKey(key), key).toBe(true)
    for (const key of ['ach_ak_1', 'ach_adm_1 2', 'ach_adm_1\n2', 5]) expect(rules.isAdminKey(key), String(key)).toBe(false)
    expect(rules.isAccountKey('ach_adm_1')).toBe(false)
  })
})

describe('callbackShape', () => {
  it.each([
    ['', 'empty'],
    ['http://localhost/cb?code=c&state=s', 'ok'],
    ['"http://localhost/cb?code=c&amp;state=s"', 'ok'],
    ['http://localhost/cb#code=c&state=s', 'ok'],
    ['code=c&state=s', 'ok'],
    ['http://localhost/cb?error=access_denied', 'denied'],
    ['http://localhost/cb', 'no_code'],
    ['http://localhost/cb?code=%zz', 'invalid'],
    ['4/0AbCd', 'no_code']
  ])('%j is %s', (raw, shape) => {
    expect(callbackShape(raw)).toBe(shape)
  })

  it('takes the code alone when the plugin says so', () => {
    expect(callbackShape('4/0AbCd', { bareCode: true })).toBe('ok')
    expect(callbackShape('two words', { bareCode: true })).toBe('invalid')
    expect(callbackShape('http://localhost/cb?error=x', { bareCode: true })).toBe('denied')
  })
})

describe('useLatest', () => {
  it('keeps only the last of the calls current, and none after a cancel', () => {
    const latest = useLatest()
    const first = latest.next()
    expect(first()).toBe(true)
    const second = latest.next()
    expect([first(), second()]).toEqual([false, true])
    latest.cancel()
    expect(second()).toBe(false)
  })
})

describe('postWithProxyTicket', () => {
  it('sends the ticket in the header, and no header without one', async () => {
    const post = vi.fn(async () => 'ok')
    const api = { post } as unknown as Parameters<typeof postWithProxyTicket>[0]
    await postWithProxyTicket(api, '/a', { x: 1 }, ' t1 ')
    await postWithProxyTicket(api, '/a', { x: 1 }, async () => 't2')
    await postWithProxyTicket(api, '/a', { x: 1 }, async () => '')
    await postWithProxyTicket(api, '/a', { x: 1 })
    const header = (ticket: string) => ({ headers: { [PROXY_TICKET_HEADER]: ticket } })
    expect(post.mock.calls).toEqual([
      ['/a', { x: 1 }, header('t1')],
      ['/a', { x: 1 }, header('t2')],
      ['/a', { x: 1 }],
      ['/a', { x: 1 }]
    ])
  })
})
