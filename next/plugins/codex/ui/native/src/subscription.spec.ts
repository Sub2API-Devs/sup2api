import { describe, expect, it } from 'vitest'
import messages from './messages'
import { expiryOf, expiryText, expiryTone, subscriptionTitle } from './subscription'

const tOf = (dict: Record<string, any>) => (key: string, params?: Record<string, unknown>) => {
  const val = key.split('.').reduce<any>((acc, k) => acc?.[k], dict)
  if (typeof val !== 'string') return key
  return val.replace(/\{(\w+)\}/g, (_, k) => String(params?.[k] ?? `{${k}}`))
}

describe('subscription active vs unverified vs ended split', () => {
  const tZh = tOf(messages.zh)
  const tEn = tOf(messages.en)
  const fmt = (ms: number) => new Date(ms).toISOString().slice(0, 16).replace('T', ' ')

  it('returns active (plain gray, no warning tone) for paid account #69 verified after active_until', () => {
    // Real #69 case: active_until = 2026-12-20T09:04:31Z, fresh token/usage verified at 2026-12-22T11:19:33Z
    const sub = {
      plan: 'pro',
      active_until: '2026-12-20T09:04:31Z',
      verified_at: Math.floor(Date.parse('2026-12-22T11:19:33Z') / 1000)
    }
    const now = Date.parse('2026-12-22T11:50:00Z')
    const view = expiryOf(sub, now)

    expect(view.state).toBe('active')
    expect(expiryTone(view.state)).toBeNull()
    expect(expiryText(tZh, view)).toBe('生效中')
    expect(expiryText(tEn, view)).toBe('Active')

    const titleZh = subscriptionTitle(tZh, fmt, sub, view)
    expect(titleZh).toContain('ChatGPT Pro')
    expect(titleZh).toContain('2026-12-20 09:04')
    expect(titleZh).toContain('上游已确认付费套餐仍在生效')

    const titleEn = subscriptionTitle(tEn, fmt, sub, view)
    expect(titleEn).toContain('Billing date 2026-12-20 09:04 passed, but upstream verified the paid plan is still active')
  })

  it('treats verified_at exactly equal to active_until as active, and older/missing verified_at as unverified', () => {
    const untilIso = '2026-12-20T09:04:31Z'
    const untilSec = Math.floor(Date.parse(untilIso) / 1000)
    const now = Date.parse('2026-12-22T11:50:00Z')

    expect(expiryOf({ plan: 'pro', active_until: untilIso, verified_at: untilSec }, now).state).toBe('active')
    expect(expiryOf({ plan: 'pro', active_until: untilIso, verified_at: untilSec - 1 }, now).state).toBe('unverified')
    expect(expiryOf({ plan: 'pro', active_until: untilIso, verified_at: 0 }, now).state).toBe('unverified')
    expect(expiryOf({ plan: 'pro', active_until: untilIso }, now).state).toBe('unverified')
    expect(expiryTone('unverified')).toBe('warning')
  })

  it('returns ended (danger) once upstream reports a free plan after a passed billing date even if verified_at is fresh', () => {
    const untilIso = '2026-12-20T09:04:31Z'
    const freshSec = Math.floor(Date.parse('2026-12-22T11:19:33Z') / 1000)
    const now = Date.parse('2026-12-22T11:50:00Z')

    for (const freePlan of ['free', 'free_workspace', 'guest']) {
      const v = expiryOf({ plan: freePlan, active_until: untilIso, verified_at: freshSec }, now)
      expect(v.state).toBe('ended')
      expect(expiryTone(v.state)).toBe('danger')
    }
  })
})
