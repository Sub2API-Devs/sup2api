import { describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { createSummaryCache } from './summaryCache'

// The summary routes answer 503 when the plugin cannot read its cache
// (PLUGIN-CODEX §57): a failed request must keep what the rows show, and
// only a successful answer may forget an account.
describe('createSummaryCache', () => {
  it('keeps the shown values when a request fails and forgets only on an answer', async () => {
    const fetch = vi
      .fn<(ids: number[]) => Promise<{ accounts: Record<string, string> }>>()
      .mockResolvedValueOnce({ accounts: { '1': 'plus', '2': 'pro' } })
      .mockRejectedValueOnce(Object.assign(new Error('unavailable'), { status: 503 }))
      .mockResolvedValueOnce({ accounts: { '1': 'team' } })
    const cache = createSummaryCache(fetch)

    cache.request(1)
    cache.request(2)
    await flushPromises()
    expect(fetch).toHaveBeenCalledTimes(1)
    expect([cache.get(1), cache.get(2)]).toEqual(['plus', 'pro'])

    cache.request(1)
    cache.request(2)
    await flushPromises()
    expect(fetch).toHaveBeenCalledTimes(2)
    expect([cache.get(1), cache.get(2)]).toEqual(['plus', 'pro'])
    expect(cache.answered(1) && cache.answered(2)).toBe(true)

    cache.request(1)
    cache.request(2)
    await flushPromises()
    expect([cache.get(1), cache.get(2)]).toEqual(['team', undefined])
  })

  it('does not mark accounts answered when the first request fails', async () => {
    const cache = createSummaryCache(() => Promise.reject(new Error('unavailable')))
    cache.request(3)
    await flushPromises()
    expect(cache.answered(3)).toBe(false)
    expect(cache.get(3)).toBeUndefined()
  })

  it('invalidates a single account or the entire cache', () => {
    const cache = createSummaryCache(async () => ({ accounts: {} }))
    cache.set(1, 'plus')
    cache.set(2, 'pro')
    cache.invalidate(1)
    expect(cache.answered(1)).toBe(false)
    expect(cache.get(1)).toBeUndefined()
    expect(cache.get(2)).toBe('pro')
    cache.invalidate()
    expect(cache.answered(2)).toBe(false)
    expect(cache.get(2)).toBeUndefined()
  })
})
