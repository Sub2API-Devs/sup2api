import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  formatAuthType,
  formatCents,
  formatPlanLabel,
  formatQuotaWindow,
  formatResetCountdown,
  formatStatusMeta,
  openExternal,
  planTagType
} from './format'
import { runPool } from './pool'

describe('utils/format', () => {
  afterEach(() => vi.useRealTimers())

  it('labels plans, sign-in types and states', () => {
    expect(['SuperGrok', 'supergrok heavy', '', 'free_tier'].map(formatPlanLabel)).toEqual(['SuperGrok', 'SuperGrok Heavy', '未知', 'Free Tier'])
    expect(['SuperGrok', 'SuperGrok Heavy', ''].map(planTagType)).toEqual(['primary', 'danger', 'info'])
    expect(['grok_oauth', 'grok_device', 'grok_sso', 'import'].map((v) => formatAuthType(v).label)).toEqual(['OAuth', '设备码', 'Web SSO', '导入'])
    expect(['active', 'rate_limited', 'auth_expired', 'error'].map((v) => formatStatusMeta(v).label)).toEqual(['正常', '限流中', '授权过期', '异常'])
    expect(['weekly', 'monthly', 'daily', 'period', ''].map(formatQuotaWindow)).toEqual(['周额度', '月额度', '日额度', '本期额度', '本期额度'])
  })

  it('formats money and the time to a reset', () => {
    expect([0, 1234, -50].map(formatCents)).toEqual(['$0.00', '$12.34', '-$0.50'])
    vi.useFakeTimers({ now: Date.parse('2026-12-29T00:00:00Z') })
    expect(formatResetCountdown('2026-12-31T05:30:00Z')).toBe('2d 5h')
    expect(formatResetCountdown('2026-12-29T03:05:00Z')).toBe('3h 5m')
    expect(formatResetCountdown('2026-12-29T00:00:20Z')).toBe('1m')
    expect(formatResetCountdown('2026-12-28T00:00:00Z')).toBe('即将重置')
    expect(formatResetCountdown(null)).toBe('')
  })

  it('opens only web addresses', () => {
    const open = vi.spyOn(window, 'open').mockReturnValue(null)
    openExternal('javascript:alert(1)')
    openExternal('')
    openExternal('http://auth.x.ai/')
    openExternal('/https://auth.x.ai/')
    expect(open).not.toHaveBeenCalled()
    openExternal('https://auth.x.ai/')
    expect(open).toHaveBeenCalledWith('https://auth.x.ai/', '_blank', 'noopener,noreferrer')
  })
})

describe('utils/pool', () => {
  it('runs every item without exceeding the limit', async () => {
    let running = 0
    let peak = 0
    const seen: number[] = []
    await runPool([0, 1, 2, 3, 4], 2, async (item) => {
      peak = Math.max(peak, ++running)
      await Promise.resolve()
      seen.push(item)
      running -= 1
    })
    expect(seen.sort()).toEqual([0, 1, 2, 3, 4])
    expect(peak).toBe(2)
  })
})
