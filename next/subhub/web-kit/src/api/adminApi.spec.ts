import { describe, expect, it, vi } from 'vitest'
import { createAdminApi } from './adminApi'

describe('testProxy', () => {
  const test = async (answer: unknown) => {
    const apiRequest = vi.fn().mockResolvedValue(answer)
    const result = await createAdminApi({ apiRequest }).testProxy({ proxy_url: 'http://h:1' })
    // The box shows a failure itself: no toast on top.
    expect(apiRequest).toHaveBeenCalledWith('/api/v1/proxies/test', { method: 'POST', body: { proxy_url: 'http://h:1' }, silent: true })
    return result
  }

  it('returns what the Hub found', async () => {
    expect(await test({ ok: true, verdict: 'reachable', helper: 'cli', target: 'https://u', status_code: 401, latency_ms: 9 })).toMatchObject({
      ok: true, verdict: 'reachable', helper: 'cli', target: 'https://u', status_code: 401, latency_ms: 9
    })
    expect(await test({ ok: false, verdict: 'edge_blocked', status_code: 403, latency_ms: 9, message: 'm', error_code: 'c' })).toMatchObject({
      ok: false, verdict: 'edge_blocked', message: 'm', error_code: 'c'
    })
  })

  it('takes nothing it does not know for a success', async () => {
    for (const answer of [null, {}, { ok: true }, { ok: true, verdict: 'new' }, { ok: true, verdict: 'proxy_error' }]) {
      expect((await test(answer)).ok).toBe(false)
    }
  })
})
