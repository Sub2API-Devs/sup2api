import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { ref } from 'vue'
import { ApiError, type PluginHost } from '@sub2api/host'
import { errorMessage, localizedError, setHost } from './host'

const locale = ref('en')
beforeEach(() => {
  locale.value = 'en'
  setHost({ i18n: { locale }, t: (k: string) => (k === 'error.separator' ? '; ' : k) } as unknown as PluginHost)
})
afterEach(() => setHost(null))

describe('errorMessage', () => {
  it('shows the field messages of an invalid_argument error (pluginsdk.BadRequest)', () => {
    const e = new ApiError(400, {
      code: 'invalid_argument',
      message: 'invalid request / 请求参数不正确',
      details: { fields: [{ field: 'session_id', code: 'required', message: 'session_id is required / 缺少 session_id' }] }
    })
    expect(errorMessage(e, 'fallback')).toBe('session_id is required')
    locale.value = 'zh'
    expect(errorMessage(e, 'fallback')).toBe('缺少 session_id')
  })

  it('shows the message of a flow refusal as given', () => {
    const e = new ApiError(400, { code: 'state_mismatch', message: 'state mismatch / state 不一致' })
    expect(errorMessage(e, 'fallback')).toBe('state mismatch')
    locale.value = 'zh'
    expect(errorMessage(e, 'fallback')).toBe('state 不一致')
  })

  it('falls back when there is no message', () => {
    expect(errorMessage(new Error('boom'), 'fallback')).toBe('boom')
    expect(errorMessage('retrying / 正在重试', 'fallback')).toBe('retrying')
    for (const none of [null, undefined, '', '  ', {}]) expect(errorMessage(none, 'fallback')).toBe('fallback')
    expect(errorMessage(new Error(''), 'fallback')).toBe('fallback')
  })

  it('localizes every field on its own and keeps the codes for shared components', () => {
    const e = new ApiError(400, {
      code: 'invalid_argument',
      message: 'invalid request / 请求参数不正确',
      details: {
        fields: [
          { field: 'a', code: 'range', message: 'a is too big / a 过大' },
          { field: 'b', code: 'required', message: 'b is required / 缺少 b' }
        ]
      }
    })
    expect(errorMessage(e, 'fallback')).toBe('a is too big; b is required')
    locale.value = 'zh'
    expect(localizedError(e)).toMatchObject({
      status: 400,
      code: 'invalid_argument',
      message: '请求参数不正确',
      fields: { a: 'a 过大', b: '缺少 b' },
      fieldCodes: { a: 'range', b: 'required' }
    })
  })
})
