import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { maskApiKey } from '@/kit'
import {
  formatAuthType,
  formatPlanLabel,
  formatStatusMeta,
  formatSubscriptionExpiry,
  parseAuthJsonInput,
  planTagType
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
    expect(formatStatusMeta('active')).toEqual({ label: '正常', type: 'success' })
    expect(formatStatusMeta('rate_limited')).toEqual({ label: '限流中', type: 'warning' })
    expect(formatStatusMeta('auth_expired')).toEqual({ label: '凭证失效', type: 'danger' })
    expect(formatStatusMeta('error')).toEqual({ label: '异常', type: 'danger' })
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

  it('formats subscription expiry tones', () => {
    expect(formatSubscriptionExpiry('2027-02-01T00:00:00Z').tone).toBe('ok')
    expect(formatSubscriptionExpiry('2026-12-30T12:00:00Z')).toMatchObject({
      tone: 'soon'
    })
    expect(formatSubscriptionExpiry('2026-12-30T12:00:00Z').text).toContain('剩 3 天')
    expect(formatSubscriptionExpiry('2026-12-20T00:00:00Z').text).toContain('待续期核验')
    expect(formatSubscriptionExpiry(null)).toEqual({ text: '', tone: 'none' })
  })

  it('masks account/admin API keys and reads auth.json payloads', () => {
    expect(maskApiKey('cxh_ak_1234567890abcdef9876', '')).toBe('cxh_ak_123456••••9876')
    expect(maskApiKey('', 'cxh_adm_ab12')).toBe('cxh_adm_ab12••••')
    expect(maskApiKey('', '')).toBe('未签发')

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
