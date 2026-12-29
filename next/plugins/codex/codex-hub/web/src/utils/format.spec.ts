import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  formatAuthType,
  formatPlanLabel,
  formatResetCountdown,
  formatSecondsClock,
  formatStatusMeta,
  formatSubscriptionExpiry,
  maskApiKey,
  parseAuthJsonInput,
  parseTimestampMs,
  planTagType,
  quotaColor,
  validateOAuthCallbackUrl
} from './format'

describe('utils/format', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-27T12:00:00Z'))
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('maps account status codes to status labels and Element Plus tag types', () => {
    expect(formatStatusMeta('active')).toEqual({ label: '启用', type: 'success' })
    expect(formatStatusMeta('rate_limited')).toEqual({ label: '限流中', type: 'warning' })
    expect(formatStatusMeta('auth_expired')).toEqual({ label: '凭证失效', type: 'danger' })
    expect(formatStatusMeta('error')).toEqual({ label: '异常', type: 'danger' })
    expect(formatStatusMeta('disabled')).toEqual({ label: '已禁用', type: 'info' })
    expect(formatStatusMeta('custom_state')).toEqual({ label: 'custom_state', type: 'info' })
    expect(formatStatusMeta('')).toEqual({ label: '未知', type: 'info' })
  })

  it('formats ChatGPT subscription plans, plan tag colors, and auth types', () => {
    expect(formatPlanLabel('promax')).toBe('Pro Max')
    expect(formatPlanLabel('pro_lite')).toBe('Pro 5x')
    expect(formatPlanLabel('plus')).toBe('Plus')
    expect(formatPlanLabel('ent26')).toBe('Enterprise')
    expect(formatPlanLabel('team_custom')).toBe('Team Custom')
    expect(formatPlanLabel(null)).toBe('未知')

    expect(planTagType('promax')).toBe('danger')
    expect(planTagType('team')).toBe('warning')
    expect(planTagType('edu_plus')).toBe('primary')
    expect(planTagType('free')).toBe('info')

    expect(formatAuthType('codex_device')).toEqual({ label: '设备码', type: 'warning' })
    expect(formatAuthType('token_import')).toEqual({ label: '导入', type: 'info' })
    expect(formatAuthType('oauth')).toEqual({ label: 'OAuth', type: 'primary' })
  })

  it('parses timestamps and formats remaining quota reset countdowns and device clocks', () => {
    const baseMs = Date.parse('2026-12-27T12:00:00Z')
    expect(parseTimestampMs(Math.floor(baseMs / 1000))).toBe(baseMs)
    expect(parseTimestampMs(baseMs)).toBe(baseMs)
    expect(parseTimestampMs(String(Math.floor(baseMs / 1000)))).toBe(baseMs)
    expect(parseTimestampMs('2026-12-27T12:00:00Z')).toBe(baseMs)
    expect(parseTimestampMs('')).toBeNull()
    expect(parseTimestampMs(0)).toBeNull()

    // 2 days + 5 hours ahead
    expect(formatResetCountdown(baseMs + (2 * 86400 + 5 * 3600) * 1000)).toBe('2d 5h')
    // 3 hours + 25 minutes ahead
    expect(formatResetCountdown(baseMs + (3 * 3600 + 25 * 60) * 1000)).toBe('3h 25m')
    // 30 seconds ahead clamps to 1m
    expect(formatResetCountdown(baseMs + 30 * 1000)).toBe('1m')
    // Past or equal timestamp
    expect(formatResetCountdown(baseMs - 1000)).toBe('即将重置')
    expect(formatResetCountdown(null)).toBe('—')

    expect(formatSecondsClock(900)).toBe('15:00')
    expect(formatSecondsClock(65)).toBe('1:05')
    expect(formatSecondsClock(-5)).toBe('0:00')
  })

  it('formats subscription expiry tones and quota progress bar colors', () => {
    expect(formatSubscriptionExpiry('2027-02-01T00:00:00Z').tone).toBe('ok')
    expect(formatSubscriptionExpiry('2026-12-30T12:00:00Z')).toMatchObject({
      tone: 'soon'
    })
    expect(formatSubscriptionExpiry('2026-12-30T12:00:00Z').text).toContain('剩 3 天')
    expect(formatSubscriptionExpiry('2026-12-20T00:00:00Z').text).toContain('待续期核验')
    expect(formatSubscriptionExpiry(null)).toEqual({ text: '', tone: 'none' })

    expect(quotaColor(42)).toBe('var(--cxh-quota-ok)')
    expect(quotaColor(80)).toBe('var(--cxh-quota-warn)')
    expect(quotaColor(95)).toBe('var(--cxh-quota-danger)')
    expect(quotaColor(null)).toBe('var(--cxh-quota-ok)')
  })

  it('masks account/admin API keys and validates OAuth callbacks & auth.json payloads', () => {
    expect(maskApiKey('cxh_ak_1234567890abcdef9876', '')).toBe('cxh_ak_123456••••9876')
    expect(maskApiKey('', 'cxh_adm_ab12')).toBe('cxh_adm_ab12••••')
    expect(maskApiKey('', '')).toBe('未签发')

    expect(validateOAuthCallbackUrl('')).toBe('empty')
    expect(validateOAuthCallbackUrl('http://localhost:1455/auth/callback?code=abc_123&state=s1')).toBe('ok')
    expect(validateOAuthCallbackUrl('http://localhost:1455/auth/callback?error=access_denied')).toBe('denied')
    expect(validateOAuthCallbackUrl('http://localhost:1455/auth/callback?state=only')).toBe('no_code')
    expect(validateOAuthCallbackUrl('code=bad;param=1')).toBe('invalid')

    expect(
      parseAuthJsonInput(
        JSON.stringify({
          tokens: {
            access_token: ' at_1 ',
            refresh_token: ' rt_2 ',
            id_token: ' id_3 '
          }
        })
      )
    ).toEqual({
      access_token: 'at_1',
      refresh_token: 'rt_2',
      id_token: 'id_3'
    })
    expect(parseAuthJsonInput('not-json')).toBeNull()
  })
})
