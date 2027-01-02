import { describe, expect, it } from 'vitest'
import { validateCallbackUrl } from './callback'

describe('validateCallbackUrl', () => {
  it.each([
    ['', 'empty'],
    ['http://127.0.0.1:56121/callback?code=c&state=s', 'ok'],
    [' "http://127.0.0.1:56121/callback?code=c&amp;state=s" ', 'ok'],
    ['code=c&state=s', 'ok'],
    ['http://127.0.0.1:56121/callback#code=c', 'ok'],
    ['127.0.0.1:56121/callback#code=c', 'ok'],
    ['http://127.0.0.1:56121/callback#code=%zz', 'no_code'],
    ['http://127.0.0.1:56121/callback#code=c;state=s', 'no_code'],
    ['http://127.0.0.1:56121/callback?error=access_denied', 'denied'],
    ['http://127.0.0.1:56121/callback', 'no_code'],
    ['/callback', 'no_code'],
    ['/callback%zz', 'no_code'],
    ['http://127.0.0.1:56121/callback?code=%zz', 'invalid'],
    ['code=bad;param=1', 'invalid']
  ])('%s is %s', (url, expected) => {
    expect(validateCallbackUrl(url)).toBe(expected)
  })
})
