import { describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { createSummaryCache } from './summaryCache'

// The summary routes answer 503 when the plugin cannot read its cache: a failed request must keep what the rows
// show, and only a successful answer may forget an account.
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
    cache.clear()
    expect(cache.answered(2)).toBe(false)
    expect(cache.get(2)).toBeUndefined()
  })

  describe('with an answer on its way', () => {
    function slow() {
      const answers: Array<(accounts: Record<string, string>) => Promise<void>> = []
      const cache = createSummaryCache<string>(
        () =>
          new Promise((resolve) =>
            answers.push(async (accounts) => {
              resolve({ accounts })
              await flushPromises()
            })
          )
      )
      const ask = async (...ids: number[]) => {
        ids.forEach(cache.request)
        await flushPromises()
      }
      return { cache, answers, ask }
    }

    it('drops it for the accounts set or invalidated meanwhile, not for the others', async () => {
      const { cache, answers, ask } = slow()
      await ask(1, 2, 3)
      cache.set(1, 'new')
      cache.invalidate(2)
      await answers[0]({ '1': 'old', '2': 'old', '3': 'fine' })
      expect([cache.get(1), cache.get(2), cache.get(3)]).toEqual(['new', undefined, 'fine'])
      expect(cache.answered(2)).toBe(false)
    })

    it('drops it after a clear, also when the account was asked for again', async () => {
      const { cache, answers, ask } = slow()
      await ask(1)
      cache.clear()
      await ask(1)
      await answers[0]({ '1': 'old' })
      expect(cache.answered(1)).toBe(false)
      await answers[1]({ '1': 'new' })
      expect(cache.get(1)).toBe('new')
    })

    it('drops an earlier answer that arrives after a later one', async () => {
      const { cache, answers, ask } = slow()
      await ask(1)
      await ask(1)
      await answers[1]({ '1': 'new' })
      await answers[0]({})
      expect(cache.get(1)).toBe('new')
    })
  })
})
